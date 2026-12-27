package winguest

// A host folder shared into the Windows guest. The guest has no network, so
// the folder is served over WebDAV through a second reverse SSH forward at
// 127.0.0.1:SharePort and mapped as drive Z: by the PowerShell profile.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/net/webdav"
)

// SharePort is the guest-side WebDAV port for the shared folder.
const SharePort = 7891

// ShareDrive is the drive letter the shared folder appears as.
const ShareDrive = "Z:"

// shareProfile maps the shared folder in every PowerShell session; each SSH
// session is its own logon, so a mapping made once would not be seen.
const shareProfile = `# Cloud Fair Cage: the shared host folder
if ((Test-Path 'C:\ProgramData\Cage\share') -and -not (Test-Path 'Z:\')) {
  net.exe use Z: http://127.0.0.1:7891/ /persistent:no 2>&1 | Out-Null
}
if (Test-Path 'Z:\') { Set-Location 'Z:\' }
`

// SetShare shares dir into the guest as drive Z:, or stops sharing when dir
// is empty. The choice is kept and applied again on every start.
func (m *Manager) SetShare(ctx context.Context, dir string) error {
	if dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		if info, err := os.Stat(abs); err != nil || !info.IsDir() {
			return errors.New("找不到这个文件夹")
		}
		dir = abs
	}
	r, _ := m.load()
	r.Share = dir
	if err := m.save(r); err != nil {
		return err
	}
	if !m.running() {
		return nil
	}
	return m.applyShare(ctx, dir)
}

// applyShare prepares the guest side: the WebDAV client service, a larger
// file size limit, the PowerShell profile and the marker it checks.
func (m *Manager) applyShare(ctx context.Context, dir string) error {
	script := `$ErrorActionPreference='Stop'; $state='C:\ProgramData\Cage'; New-Item -ItemType Directory -Force -Path $state | Out-Null; `
	if dir == "" {
		script += `Remove-Item -Force -ErrorAction SilentlyContinue (Join-Path $state 'share')`
	} else {
		script += `Set-ExecutionPolicy RemoteSigned -Scope LocalMachine -Force; ` +
			`Set-ItemProperty -Path 'HKLM:\SYSTEM\CurrentControlSet\Services\WebClient\Parameters' -Name FileSizeLimitInBytes -Value 4294967295 -Type DWord; ` +
			`Set-Service WebClient -StartupType Automatic; Start-Service WebClient; ` +
			`$t=[Console]::In.ReadToEnd(); [IO.File]::WriteAllText($PROFILE.AllUsersAllHosts, $t); ` +
			`Set-Content -Path (Join-Path $state 'share') -Value 'on'`
	}
	var stdin []byte
	if dir != "" {
		stdin = []byte(shareProfile)
	}
	out, err := m.Run(ctx, script, stdin)
	if err != nil {
		return fmt.Errorf("共享文件夹失败：%v %s", err, tail(out, 400))
	}
	return nil
}

// Share reports the shared host folder, "" when none.
func (m *Manager) Share() string {
	r, _ := m.load()
	return r.Share
}

// runShare serves the shared folder while the guest runs.
func (m *Manager) runShare(ctx context.Context) {
	for ctx.Err() == nil {
		if dir := m.Share(); dir != "" {
			if client, err := m.dial(); err == nil {
				if ln, err := client.Listen("tcp", "127.0.0.1:"+strconv.Itoa(SharePort)); err == nil {
					srv := &http.Server{Handler: shareHandler(m), ReadHeaderTimeout: 30 * time.Second}
					go func() { <-ctx.Done(); client.Close() }()
					_ = srv.Serve(ln)
				}
				client.Close()
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
}

// shareHandler always serves the folder chosen now, so a change applies
// without reconnecting.
func shareHandler(m *Manager) http.Handler {
	locks := webdav.NewMemLS()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dir := m.Share()
		if dir == "" {
			http.Error(w, "没有共享文件夹", http.StatusNotFound)
			return
		}
		(&webdav.Handler{FileSystem: webdav.Dir(dir), LockSystem: locks}).ServeHTTP(w, r)
	})
}
