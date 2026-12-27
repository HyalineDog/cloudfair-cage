package winguest

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"golang.org/x/crypto/ssh"
)

// DefaultISOURL is Microsoft's Evaluation Center link for Windows 11
// Enterprise (90-day evaluation, English, x64). Users who own a licence can
// enter their key later; Cage never ships Windows itself.
const DefaultISOURL = "https://go.microsoft.com/fwlink/?linkid=2289031&clcid=0x409&culture=en-us&country=us"

// The Win32-OpenSSH package installed into the guest: the same release Cage
// bundles for the host (packaging/windows/dependencies.json).
const (
	openSSHURL    = "https://github.com/PowerShell/Win32-OpenSSH/releases/download/10.4.0.0p1-Preview/OpenSSH-Win64.zip"
	openSSHSHA256 = "b67ff8becd203502190ec42ac7787c24c2cd3325ed7700485fe7a1c83d2a7957"
)

// Tools are the host programs and firmware the guest needs. On Windows they
// come from the QEMU Cage bundles; on Linux and Intel Macs from the system.
type Tools struct {
	QEMU, QEMUImg  string
	Firmware, Vars string
	OpenSSHZip     string
	ISOURL         string
}

// Phase is where the guest is in its life.
type Phase string

const (
	PhaseAbsent      Phase = "absent"
	PhaseDownloading Phase = "downloading"
	PhaseInstalling  Phase = "installing"
	PhaseStopped     Phase = "stopped"
	PhaseStarting    Phase = "starting"
	PhaseRunning     Phase = "running"
	PhaseFailed      Phase = "failed"
)

// Status is what the workbench shows.
type Status struct {
	Phase    Phase  `json:"phase"`
	Progress int    `json:"progress,omitempty"` // download percent
	Message  string `json:"message,omitempty"`
	Error    string `json:"error,omitempty"`
	// Installed is true once an install finished, whatever the phase.
	Installed bool `json:"installed"`
}

type record struct {
	Installed bool   `json:"installed"`
	User      string `json:"user"`
	MemoryMiB int    `json:"memory_mib"`
	CPUs      int    `json:"cpus"`
	// Share is the host folder shared as drive Z:, "" for none.
	Share string `json:"share,omitempty"`
}

// Manager owns one Windows guest under Dir.
type Manager struct {
	Dir   string
	Tools Tools
	HTTP  *http.Client
	// Upstream is Cage's proxy; every guest connection goes through it.
	Upstream Upstream

	mu      sync.Mutex
	status  Status
	cmd     *exec.Cmd
	sshPort int
	qmpPort int
	signer  ssh.Signer
	egress  context.CancelFunc
}

// startEgress opens the guest's only way out once SSH answers.
func (m *Manager) startEgress() {
	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	if m.egress != nil {
		m.egress()
	}
	m.egress = cancel
	m.mu.Unlock()
	go m.runEgress(ctx)
	go m.runShare(ctx)
}

func (m *Manager) stopEgress() {
	m.mu.Lock()
	if m.egress != nil {
		m.egress()
		m.egress = nil
	}
	m.mu.Unlock()
}

func (m *Manager) path(name string) string { return filepath.Join(m.Dir, name) }

func (m *Manager) load() (record, bool) {
	var r record
	data, err := os.ReadFile(m.path("guest.json"))
	if err != nil || json.Unmarshal(data, &r) != nil {
		return record{}, false
	}
	return r, true
}

func (m *Manager) save(r record) error {
	data, _ := json.MarshalIndent(r, "", "  ")
	return os.WriteFile(m.path("guest.json"), data, 0o600)
}

// Status reports the current phase.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.load()
	installed := ok && r.Installed
	st := m.status
	if st.Phase == "" {
		st = Status{Phase: PhaseAbsent}
		if installed {
			st.Phase = PhaseStopped
		}
	}
	st.Installed = installed
	return st
}

// Note replaces the status message without changing the phase.
func (m *Manager) Note(message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.Message = message
}

func (m *Manager) set(s Status) {
	m.mu.Lock()
	m.status = s
	m.mu.Unlock()
}

// key returns the workbench's SSH key for this guest, creating it once.
func (m *Manager) key() (ssh.Signer, error) {
	if m.signer != nil {
		return m.signer, nil
	}
	file := m.path("ssh_key")
	if data, err := os.ReadFile(file); err == nil {
		signer, err := ssh.ParsePrivateKey(data)
		if err == nil {
			m.signer = signer
		}
		return signer, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, "cage windows guest")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(file, pem.EncodeToMemory(block), 0o600); err != nil {
		return nil, err
	}
	m.signer, err = ssh.NewSignerFromKey(priv)
	return m.signer, err
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// download fetches Microsoft's ISO into the guest folder, reporting progress.
func (m *Manager) download(ctx context.Context) (string, error) {
	iso := m.path("windows11.iso")
	if info, err := os.Stat(iso); err == nil && info.Size() > 3<<30 {
		return iso, nil
	}
	url := m.Tools.ISOURL
	if url == "" {
		url = DefaultISOURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	client := m.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载 Windows 镜像失败：%w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载 Windows 镜像失败：HTTP %d", res.StatusCode)
	}
	tmp := iso + ".part"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	total := res.ContentLength
	var got int64
	buf := make([]byte, 1<<20)
	last := time.Time{}
	for {
		n, rerr := res.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				out.Close()
				return "", werr
			}
			got += int64(n)
			if total > 0 && time.Since(last) > time.Second {
				last = time.Now()
				m.set(Status{Phase: PhaseDownloading, Progress: int(got * 100 / total), Message: "正在从微软下载 Windows 11 评估版镜像"})
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			return "", fmt.Errorf("下载 Windows 镜像中断：%w", rerr)
		}
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	if got < 3<<30 || (total > 0 && got != total) {
		return "", errors.New("下载的 Windows 镜像不完整，请重试")
	}
	return iso, os.Rename(tmp, iso)
}

func (m *Manager) machine(r record, install bool, iso string) Machine {
	mach := Machine{Firmware: m.Tools.Firmware, Vars: m.path("vars.fd"), Disk: m.path("system.qcow2"),
		MemoryMiB: r.MemoryMiB, CPUs: r.CPUs, SSHPort: m.sshPort, QMPPort: m.qmpPort}
	if install {
		mach.InstallISO, mach.ConfigDir = iso, m.path("config")
	}
	return mach
}

func (m *Manager) launch(ctx context.Context, mach Machine) error {
	args, err := mach.Args()
	if err != nil {
		return err
	}
	cmd := exec.Command(m.Tools.QEMU, args...)
	log, err := os.OpenFile(m.path("qemu.log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cmd.Stdout, cmd.Stderr = log, log
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		log.Close()
		return fmt.Errorf("启动 QEMU 失败：%w", err)
	}
	m.mu.Lock()
	m.cmd = cmd
	m.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		log.Close()
		m.mu.Lock()
		if m.cmd == cmd {
			m.cmd = nil
			if m.status.Phase == PhaseRunning || m.status.Phase == PhaseStarting {
				m.status = Status{Phase: PhaseStopped}
			}
		}
		m.mu.Unlock()
	}()
	return nil
}

func (m *Manager) running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cmd != nil
}

// InstallOptions picks the installation media. Without ISO, Cage downloads
// Microsoft's 90-day Windows 11 Enterprise evaluation. An evaluation cannot be
// activated with a product key later, so a user with a licence installs from
// their own Windows 11 ISO and key; the key then selects the edition.
type InstallOptions struct {
	ISO        string
	ProductKey string
}

// Install downloads Windows, installs it unattended and waits until the
// guest answers over SSH. It runs for 30–60 minutes; Status reports progress.
func (m *Manager) Install(ctx context.Context, memoryMiB, cpus int, opts InstallOptions) error {
	if err := Supported(); err != nil {
		return err
	}
	if m.running() {
		return errors.New("Windows 虚拟机正在运行")
	}
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return err
	}
	fail := func(err error) error {
		m.set(Status{Phase: PhaseFailed, Error: err.Error()})
		return err
	}
	if (opts.ISO == "") != (opts.ProductKey == "") {
		return fail(errors.New("使用自己的 Windows 授权时，请同时提供安装镜像和产品密钥"))
	}
	iso := opts.ISO
	var err error
	if iso != "" {
		if info, err := os.Stat(iso); err != nil || !info.Mode().IsRegular() || info.Size() < 3<<30 {
			return fail(errors.New("找不到有效的 Windows 11 安装镜像（.iso，至少 3 GB）"))
		}
	} else {
		m.set(Status{Phase: PhaseDownloading, Message: "正在从微软下载 Windows 11 评估版镜像"})
		if iso, err = m.download(ctx); err != nil {
			return fail(err)
		}
	}
	m.set(Status{Phase: PhaseInstalling, Message: "正在准备安装"})
	signer, err := m.key()
	if err != nil {
		return fail(err)
	}
	pw := make([]byte, 12)
	if _, err := rand.Read(pw); err != nil {
		return fail(err)
	}
	r := record{User: "cage", MemoryMiB: memoryMiB, CPUs: cpus}
	config := m.path("config")
	_ = os.RemoveAll(config)
	if err := os.MkdirAll(config, 0o700); err != nil {
		return fail(err)
	}
	media := Media{
		Account:       Account{User: r.User, Password: "Cg-" + hex.EncodeToString(pw), ComputerName: "CAGE-WIN", Locale: "en-US", ProductKey: strings.ToUpper(strings.TrimSpace(opts.ProductKey))},
		AuthorizedKey: string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(signer.PublicKey()))),
		OpenSSHZip:    m.Tools.OpenSSHZip,
	}
	if media.OpenSSHZip == "" {
		if media.OpenSSHZip, err = m.fetchOpenSSH(ctx); err != nil {
			return fail(err)
		}
	}
	if err := media.Write(config); err != nil {
		return fail(err)
	}
	disk := m.path("system.qcow2")
	_ = os.Remove(disk)
	cmd := exec.CommandContext(ctx, m.Tools.QEMUImg, "create", "-f", "qcow2", disk, "64G")
	hideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fail(fmt.Errorf("创建虚拟磁盘失败：%v %s", err, bytes.TrimSpace(out)))
	}
	if err := copyFile(m.Tools.Vars, m.path("vars.fd")); err != nil {
		return fail(err)
	}
	if m.sshPort, err = freePort(); err != nil {
		return fail(err)
	}
	if m.qmpPort, err = freePort(); err != nil {
		return fail(err)
	}
	if err := m.launch(ctx, m.machine(r, true, iso)); err != nil {
		return fail(err)
	}
	m.set(Status{Phase: PhaseInstalling, Message: "正在安装 Windows（约 30–60 分钟，期间会自动重启几次）"})
	go func() { _ = PressThroughBootPrompt(ctx, m.qmpPort, BootPromptWindow) }()
	if err := m.waitReady(ctx, 120*time.Minute); err != nil {
		m.Stop(context.Background())
		return fail(err)
	}
	r.Installed = true
	if err := m.save(r); err != nil {
		return fail(err)
	}
	// The configuration drive held the first-logon password; it is no longer needed.
	_ = os.RemoveAll(config)
	m.startEgress()
	m.set(Status{Phase: PhaseRunning})
	return nil
}

// Start boots an installed guest and waits for SSH.
func (m *Manager) Start(ctx context.Context) error {
	r, ok := m.load()
	if !ok || !r.Installed {
		return errors.New("Windows 虚拟机还没有安装")
	}
	if m.running() {
		return nil
	}
	var err error
	if m.sshPort, err = freePort(); err != nil {
		return err
	}
	if m.qmpPort, err = freePort(); err != nil {
		return err
	}
	m.set(Status{Phase: PhaseStarting, Message: "正在启动 Windows"})
	if err := m.launch(ctx, m.machine(r, false, "")); err != nil {
		m.set(Status{Phase: PhaseFailed, Error: err.Error()})
		return err
	}
	if err := m.waitReady(ctx, 10*time.Minute); err != nil {
		m.Stop(context.Background())
		m.set(Status{Phase: PhaseFailed, Error: err.Error()})
		return err
	}
	m.startEgress()
	m.set(Status{Phase: PhaseRunning})
	return nil
}

// Stop shuts the guest down, forcing it off after two minutes.
func (m *Manager) Stop(ctx context.Context) {
	m.mu.Lock()
	cmd, port := m.cmd, m.qmpPort
	m.mu.Unlock()
	m.stopEgress()
	if cmd == nil {
		return
	}
	if q, err := DialQMP(ctx, port); err == nil {
		_ = q.Powerdown()
		q.Close()
	}
	deadline := time.Now().Add(2 * time.Minute)
	for m.running() && time.Now().Before(deadline) {
		time.Sleep(time.Second)
	}
	if m.running() {
		_ = cmd.Process.Kill()
	}
	m.set(Status{Phase: PhaseStopped})
}

func (m *Manager) dial() (*ssh.Client, error) {
	signer, err := m.key()
	if err != nil {
		return nil, err
	}
	r, _ := m.load()
	user := r.User
	if user == "" {
		user = "cage"
	}
	return ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(m.sshPort)), &ssh.ClientConfig{
		User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		// The port is a local forward into a VM this Manager just started.
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 10 * time.Second,
	})
}

// Run executes a PowerShell command in the guest and returns its output.
func (m *Manager) Run(ctx context.Context, script string, stdin []byte) ([]byte, error) {
	client, err := m.dial()
	if err != nil {
		return nil, err
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	defer session.Close()
	if stdin != nil {
		session.Stdin = bytes.NewReader(stdin)
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			client.Close()
		case <-done:
		}
	}()
	defer close(done)
	return session.CombinedOutput(PowerShellCommand(script))
}

func (m *Manager) waitReady(ctx context.Context, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if !m.running() {
			data, _ := os.ReadFile(m.path("qemu.log"))
			return fmt.Errorf("QEMU 意外退出：%s", bytes.TrimSpace(tail(data, 400)))
		}
		out, err := m.Run(ctx, "Test-Path '"+ReadyFile+"'", nil)
		if err == nil && bytes.Contains(out, []byte("True")) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(15 * time.Second):
		}
	}
	return errors.New("等待 Windows 就绪超时")
}

// fetchOpenSSH downloads the pinned OpenSSH package and checks its digest.
func (m *Manager) fetchOpenSSH(ctx context.Context) (string, error) {
	file := m.path("OpenSSH-Win64.zip")
	if data, err := os.ReadFile(file); err == nil && sha256Hex(data) == openSSHSHA256 {
		return file, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openSSHURL, nil)
	if err != nil {
		return "", err
	}
	client := m.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载 OpenSSH 失败：%w", err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil || res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载 OpenSSH 失败：HTTP %d %v", res.StatusCode, err)
	}
	if sha256Hex(data) != openSSHSHA256 {
		return "", errors.New("OpenSSH 安装包校验失败")
	}
	return file, os.WriteFile(file, data, 0o600)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func tail(b []byte, n int) []byte {
	if len(b) > n {
		return b[len(b)-n:]
	}
	return b
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// PowerShellCommand is the SSH command line that runs script. The guest's SSH
// shell is PowerShell itself, which would expand $variables inside a quoted
// -Command; -EncodedCommand (Base64 of UTF-16LE) reaches the inner
// PowerShell untouched.
func PowerShellCommand(script string) string {
	// Progress records reach SSH as CLIXML on stderr and garble the output.
	script = "$ProgressPreference='SilentlyContinue'; " + script
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	return "powershell -NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(b)
}
