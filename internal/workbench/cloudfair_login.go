package workbench

// Cloud Fair account login. Pairing works like signing in on a TV: Cage asks
// the platform for a pairing code, the user approves it in their own browser
// where they are already signed in to cloudfair.stream, and Cage receives a
// device token that only the platform's metered /cage-api accepts. The token
// is written into the guest as a Claude Code managed-settings drop-in, so
// every Claude Code session in the environment sends its requests through
// the platform under the user's account, with no Claude sign-in.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// cloudFairOrigin is a variable only so tests can point it at a fake server.
var cloudFairOrigin = "https://cloudfair.stream"

const (
	// Claude Code merges every JSON file in this directory into its managed
	// settings; nothing in the user's own settings can override them.
	cloudFairGuestDir  = "/etc/claude-code/managed-settings.d"
	cloudFairGuestFile = cloudFairGuestDir + "/cloudfair.json"
)

var (
	cloudFairTokenPattern = regexp.MustCompile(`^ccd_[A-Za-z0-9_-]{20,90}$`)
	cloudFairCodePattern  = regexp.MustCompile(`^[A-Z2-9]{4}-[A-Z2-9]{4}$`)
)

type cloudFairCredential struct {
	Token    string `json:"token"`
	BaseURL  string `json:"base_url"`
	Account  string `json:"account"`
	DeviceID string `json:"device_id"`
}

type cloudFairPending struct {
	UserCode  string    `json:"user_code"`
	VerifyURL string    `json:"verify_url"`
	Expires   time.Time `json:"expires_at"`
	cancel    context.CancelFunc
}

type cloudFairState struct {
	mu      sync.Mutex
	pending *cloudFairPending
	err     string
	// applied remembers that the drop-in was written since this controller
	// started, so status reads do not write into the guest every time.
	applied bool
	// lineNote says why the Cloud Fair line was removed (cloudfair_line.go).
	lineNote string
	lineLoop bool
}

var cloudFairHTTP = &http.Client{Timeout: 20 * time.Second}

func (s *Server) cloudFairPath() string {
	return filepath.Join(filepath.Dir(s.configPath), "cloudfair-login.json")
}

func (s *Server) loadCloudFair() (cloudFairCredential, bool) {
	var c cloudFairCredential
	data, err := os.ReadFile(s.cloudFairPath())
	if err != nil || json.Unmarshal(data, &c) != nil || !cloudFairTokenPattern.MatchString(c.Token) || !validCloudFairBase(c.BaseURL) {
		return cloudFairCredential{}, false
	}
	return c, true
}

// validCloudFairBase only accepts the platform's own API address, so a
// tampered response cannot send the token anywhere else.
func validCloudFairBase(base string) bool {
	return base == cloudFairOrigin+"/cage-api"
}

func cloudFairSettings(c cloudFairCredential) ([]byte, error) {
	return json.MarshalIndent(map[string]any{
		"env": map[string]string{
			"ANTHROPIC_BASE_URL":                       c.BaseURL,
			"ANTHROPIC_AUTH_TOKEN":                     c.Token,
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		},
	}, "", "  ")
}

// applyCloudFair writes (or, with no credential, removes) the guest drop-in.
func (s *Server) applyCloudFair(ctx context.Context, c *cloudFairCredential) error {
	// The Windows guest gets the same settings when it is running; it is
	// configured again on every start.
	s.applyCloudFairWindows(ctx, c)
	if !s.vmRunning() {
		return errors.New("环境未运行")
	}
	if c == nil {
		_, err := s.guest(ctx, "sudo -n rm -f -- "+cloudFairGuestFile)
		return err
	}
	data, err := cloudFairSettings(*c)
	if err != nil {
		return err
	}
	script := "set -e; sudo -n install -d -m 0755 " + cloudFairGuestDir +
		"; tmp=$(mktemp); cat > \"$tmp\"; sudo -n install -m 0644 \"$tmp\" " + cloudFairGuestFile + "; rm -f \"$tmp\""
	_, stderr, err := s.guestSharedInput(ctx, script, data, 4096)
	if err != nil {
		return fmt.Errorf("写入 Claude Code 设置失败：%v %s", err, strings.TrimSpace(stderr))
	}
	return nil
}

func cloudFairPost(ctx context.Context, path string, body any) (int, []byte, error) {
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cloudFairOrigin+path, bytes.NewReader(data))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "claude-platform")
	res, err := cloudFairHTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	return res.StatusCode, out, err
}

// openBrowser opens the pairing page in the user's own browser, where they
// are signed in to the platform. A variable so tests do not open a browser.
var openBrowser = func(address string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", address).Start()
	case "darwin":
		return exec.Command("open", address).Start()
	default:
		return exec.Command("xdg-open", address).Start()
	}
}

func (s *Server) cloudFairStatus(w http.ResponseWriter, r *http.Request) {
	c, ok := s.loadCloudFair()
	st := &s.cloudFair
	st.mu.Lock()
	pending, lastErr, applied, lineNote := st.pending, st.err, st.applied, st.lineNote
	st.mu.Unlock()
	if ok && !applied && s.vmRunning() {
		// A recreated or newly started guest gets the drop-in again.
		if err := s.applyCloudFair(r.Context(), &c); err == nil {
			st.mu.Lock()
			st.applied = true
			st.mu.Unlock()
			applied = true
		}
	}
	if ok {
		// After a restart the first status read starts the line check.
		s.cloudFair.mu.Lock()
		loop := s.cloudFair.lineLoop
		s.cloudFair.mu.Unlock()
		if !loop {
			s.queueCloudFairLine()
		}
	}
	view := map[string]any{"logged_in": ok, "applied": ok && applied, "error": lastErr, "line_note": lineNote}
	if ok {
		view["account"] = c.Account
	}
	if pending != nil && time.Now().Before(pending.Expires) {
		view["pending"] = pending
	}
	jsonReply(w, view)
}

func (s *Server) cloudFairLogin(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	status, body, err := cloudFairPost(r.Context(), "/api/cage/pair/start", map[string]string{"name": host})
	if err != nil || status != http.StatusOK {
		http.Error(w, "连接 Cloud Fair 失败，请检查网络后重试", http.StatusBadGateway)
		return
	}
	var start struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		VerifyURL  string `json:"verify_url"`
		Interval   int    `json:"interval"`
		ExpiresIn  int    `json:"expires_in"`
	}
	if json.Unmarshal(body, &start) != nil || start.DeviceCode == "" || !cloudFairCodePattern.MatchString(start.UserCode) ||
		start.VerifyURL != cloudFairOrigin+"/#cage-pair="+start.UserCode {
		http.Error(w, "Cloud Fair 返回的数据无效", http.StatusBadGateway)
		return
	}
	interval := time.Duration(max(2, min(start.Interval, 10))) * time.Second
	expires := time.Now().Add(time.Duration(max(60, min(start.ExpiresIn, 900))) * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), expires)
	pending := &cloudFairPending{UserCode: start.UserCode, VerifyURL: start.VerifyURL, Expires: expires, cancel: cancel}
	st := &s.cloudFair
	st.mu.Lock()
	if st.pending != nil {
		st.pending.cancel()
	}
	st.pending, st.err = pending, ""
	st.mu.Unlock()
	go s.cloudFairPoll(ctx, pending, start.DeviceCode, interval)
	_ = openBrowser(start.VerifyURL)
	jsonReply(w, pending)
}

func (s *Server) cloudFairPoll(ctx context.Context, pending *cloudFairPending, device string, interval time.Duration) {
	st := &s.cloudFair
	finish := func(msg string) {
		st.mu.Lock()
		if st.pending == pending {
			st.pending, st.err = nil, msg
		}
		st.mu.Unlock()
		pending.cancel()
	}
	for {
		select {
		case <-ctx.Done():
			finish("登录已过期，请重新点击登录")
			return
		case <-time.After(interval):
		}
		status, body, err := cloudFairPost(ctx, "/api/cage/pair/poll", map[string]string{"device_code": device})
		switch {
		case err != nil || status == http.StatusPreconditionRequired || status == http.StatusTooManyRequests:
			continue
		case status == http.StatusGone:
			finish("登录已过期，请重新点击登录")
			return
		case status != http.StatusOK:
			finish("登录失败，请重新点击登录")
			return
		}
		var c cloudFairCredential
		if json.Unmarshal(body, &c) != nil || !cloudFairTokenPattern.MatchString(c.Token) || !validCloudFairBase(c.BaseURL) {
			finish("Cloud Fair 返回的数据无效")
			return
		}
		if err := writePrivate(s.cloudFairPath(), c); err != nil {
			finish("保存登录信息失败：" + err.Error())
			return
		}
		applyErr := s.applyCloudFair(context.Background(), &c)
		st.mu.Lock()
		st.applied = applyErr == nil
		st.mu.Unlock()
		s.queueCloudFairLine()
		finish("")
		return
	}
}

func (s *Server) cloudFairLogout(w http.ResponseWriter, r *http.Request) {
	st := &s.cloudFair
	st.mu.Lock()
	if st.pending != nil {
		st.pending.cancel()
		st.pending = nil
	}
	st.applied, st.err = false, ""
	st.mu.Unlock()
	if err := os.Remove(s.cloudFairPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		http.Error(w, "删除登录信息失败", http.StatusInternalServerError)
		return
	}
	if s.vmRunning() {
		_ = s.applyCloudFair(r.Context(), nil)
	}
	s.queueCloudFairLine()
	jsonReply(w, map[string]bool{"ok": true})
}

func (s *Server) registerCloudFair(mux interface {
	HandleFunc(string, func(http.ResponseWriter, *http.Request))
}) {
	mux.HandleFunc("GET /api/cloudfair", s.cloudFairStatus)
	mux.HandleFunc("POST /api/cloudfair/login", s.cloudFairLogin)
	mux.HandleFunc("POST /api/cloudfair/logout", s.cloudFairLogout)
}
