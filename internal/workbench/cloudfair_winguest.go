package workbench

// Cloud Fair: a Windows 11 guest next to the Debian environment. It runs on
// QEMU with the host's accelerator (WHPX on every Windows edition, KVM on
// Linux, HVF on Intel Macs); internal/winguest does the work.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/lima-vm/lima/v2/pkg/limatype"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/Lee-xeo/Claude-Cage/internal/winguest"
)

type windowsGuestState struct {
	once    sync.Once
	manager *winguest.Manager
	mu      sync.Mutex
	busy    bool
	license *winguest.License
}

// windowsTools finds QEMU, qemu-img and the UEFI firmware the same way Lima
// does for the Debian guest, so the bundled QEMU on Windows is used.
func windowsTools() (winguest.Tools, error) {
	var t winguest.Tools
	var err error
	if t.QEMU, err = exec.LookPath("qemu-system-x86_64"); err != nil {
		return t, errors.New("找不到 QEMU")
	}
	if t.QEMUImg, err = exec.LookPath("qemu-img"); err != nil {
		return t, errors.New("找不到 qemu-img")
	}
	if t.Firmware, err = vm.UEFIFirmware(limatype.X8664); err != nil {
		return t, errors.New("找不到 UEFI 固件")
	}
	dir, base := filepath.Dir(t.Firmware), filepath.Base(t.Firmware)
	for _, name := range []string{
		strings.Replace(base, "CODE", "VARS", 1),
		strings.Replace(base, "code", "vars", 1),
		"edk2-i386-vars.fd",
	} {
		candidate := filepath.Join(dir, name)
		if name != base {
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
				t.Vars = candidate
				return t, nil
			}
		}
	}
	return t, errors.New("找不到 UEFI 变量模板")
}

func (s *Server) windowsGuest() *winguest.Manager {
	st := &s.cfWindows
	st.once.Do(func() {
		st.manager = &winguest.Manager{Dir: filepath.Join(s.profile, "windows-guest"), Upstream: s.windowsUpstream}
	})
	return st.manager
}

func (s *Server) windowsGuestStatus(w http.ResponseWriter, r *http.Request) {
	st := s.windowsGuest().Status()
	view := map[string]any{"status": st, "share": s.windowsGuest().Share()}
	s.cfWindows.mu.Lock()
	if st.Phase == winguest.PhaseRunning && s.cfWindows.license != nil {
		view["license"] = *s.cfWindows.license
	}
	s.cfWindows.mu.Unlock()
	if err := winguest.Supported(); err != nil {
		view["unsupported"] = err.Error()
	}
	jsonReply(w, view)
}

// windowsGuestAction runs install, start or stop in the background; the UI
// polls the status.
func (s *Server) windowsGuestAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	m := s.windowsGuest()
	st := &s.cfWindows
	st.mu.Lock()
	if st.busy && action != "stop" {
		st.mu.Unlock()
		http.Error(w, "Windows 虚拟机正在处理上一个操作", http.StatusConflict)
		return
	}
	st.mu.Unlock()
	var run func(context.Context) error
	switch action {
	case "install":
		if err := winguest.Supported(); err != nil {
			requestError(w, err)
			return
		}
		tools, err := windowsTools()
		if err != nil {
			requestError(w, err)
			return
		}
		m.Tools = tools
		var opts struct {
			ISO        string `json:"iso"`
			ProductKey string `json:"product_key"`
		}
		if r.ContentLength > 0 {
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&opts); err != nil {
				requestError(w, errors.New("请求格式无效"))
				return
			}
		}
		run = func(ctx context.Context) error {
			return m.Install(ctx, 4096, 2, winguest.InstallOptions{ISO: strings.TrimSpace(opts.ISO), ProductKey: opts.ProductKey})
		}
	case "start":
		tools, err := windowsTools()
		if err != nil {
			requestError(w, err)
			return
		}
		m.Tools = tools
		run = m.Start
	case "terminal":
		if err := m.OpenTerminal(); err != nil {
			requestError(w, err)
			return
		}
		jsonReply(w, map[string]bool{"ok": true})
		return
	case "share":
		var body struct {
			Dir string `json:"dir"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
			requestError(w, errors.New("请求格式无效"))
			return
		}
		if err := m.SetShare(r.Context(), strings.TrimSpace(body.Dir)); err != nil {
			requestError(w, err)
			return
		}
		jsonReply(w, map[string]bool{"ok": true})
		return
	case "remove":
		run = func(ctx context.Context) error {
			s.cfWindows.mu.Lock()
			s.cfWindows.license = nil
			s.cfWindows.mu.Unlock()
			return m.Remove(ctx)
		}
	case "stop":
		go m.Stop(context.Background())
		jsonReply(w, map[string]bool{"ok": true})
		return
	default:
		http.NotFound(w, r)
		return
	}
	st.mu.Lock()
	st.busy = true
	st.mu.Unlock()
	go func() {
		defer func() { st.mu.Lock(); st.busy = false; st.mu.Unlock() }()
		if run(context.Background()) == nil && action != "remove" {
			s.windowsAfterBoot(context.Background())
		}
	}()
	jsonReply(w, map[string]bool{"ok": true})
}

func (s *Server) registerCloudFairWindows(mux interface {
	HandleFunc(string, func(http.ResponseWriter, *http.Request))
}) {
	mux.HandleFunc("GET /api/windows-guest", s.windowsGuestStatus)
	mux.HandleFunc("POST /api/windows-guest/{action}", s.windowsGuestAction)
}

// windowsAfterBoot installs Claude Code in the guest if needed and applies the
// Cloud Fair sign-in. Failures show in the status message; the guest stays up.
func (s *Server) windowsAfterBoot(ctx context.Context) {
	m := s.windowsGuest()
	m.Note("正在检查 Claude Code…")
	if err := m.EnsureClaudeCode(ctx); err != nil {
		m.Note(err.Error())
		return
	}
	if c, ok := s.loadCloudFair(); ok {
		s.applyCloudFairWindows(ctx, &c)
	}
	if err := m.SetShare(ctx, m.Share()); err != nil {
		m.Note(err.Error())
	}
	if l, err := m.License(ctx); err == nil {
		s.cfWindows.mu.Lock()
		s.cfWindows.license = &l
		s.cfWindows.mu.Unlock()
	}
	m.Note("")
}

func (s *Server) applyCloudFairWindows(ctx context.Context, c *cloudFairCredential) {
	m := s.windowsGuest()
	if m.Status().Phase != winguest.PhaseRunning {
		return
	}
	var data []byte
	if c != nil {
		var err error
		if data, err = cloudFairSettings(*c); err != nil {
			return
		}
	}
	if err := m.SetClaudeSettings(ctx, data); err != nil {
		m.Note(err.Error())
	}
}

// windowsUpstream is the only way out of the Windows guest: Cage's proxy, and
// only while it carries this account's Cloud Fair line.
func (s *Server) windowsUpstream() (string, error) {
	if _, ok := s.loadCloudFair(); !ok {
		return "", errors.New("请先在 Cage 里用 Cloud Fair 账号登录")
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return "", err
	}
	src := cloudFairSource(&p)
	if src == nil {
		return "", errors.New("还没有拿到 Cloud Fair 线路")
	}
	for _, n := range src.Nodes {
		if n.ID == p.Selected {
			return p.Endpoint(), nil
		}
	}
	return "", errors.New("当前没有使用 Cloud Fair 线路")
}
