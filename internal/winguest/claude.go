package winguest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

// ClaudeSettingsFile is the Claude Code managed-settings drop-in that points
// the guest's Claude Code at Cloud Fair. Only an administrator can change it.
const ClaudeSettingsFile = `C:\Program Files\ClaudeCode\managed-settings.d\cloudfair.json`

// SetClaudeSettings writes the managed-settings drop-in, or removes it when
// data is nil.
func (m *Manager) SetClaudeSettings(ctx context.Context, data []byte) error {
	if data == nil {
		out, err := m.Run(ctx, "Remove-Item -Force -ErrorAction SilentlyContinue -LiteralPath '"+ClaudeSettingsFile+"'", nil)
		if err != nil {
			return fmt.Errorf("删除 Claude Code 设置失败：%v %s", err, tail(out, 400))
		}
		return nil
	}
	script := `$ErrorActionPreference='Stop'; $t=[Console]::In.ReadToEnd(); ` +
		`New-Item -ItemType Directory -Force -Path (Split-Path -LiteralPath '` + ClaudeSettingsFile + `') | Out-Null; ` +
		`[IO.File]::WriteAllText('` + ClaudeSettingsFile + `', $t)`
	out, err := m.Run(ctx, script, data)
	if err != nil {
		return fmt.Errorf("写入 Claude Code 设置失败：%v %s", err, tail(out, 400))
	}
	return nil
}

// EnsureClaudeCode installs Claude Code with Anthropic's official Windows
// installer when the guest does not have it yet.
func (m *Manager) EnsureClaudeCode(ctx context.Context) error {
	script := `$ErrorActionPreference='Stop'; ` +
		`if (-not (Test-Path "$env:USERPROFILE\.local\bin\claude.exe")) { irm https://claude.ai/install.ps1 | iex }; ` +
		`if (-not (Test-Path "$env:USERPROFILE\.local\bin\claude.exe")) { throw 'Claude Code 安装后仍找不到 claude.exe' }`
	out, err := m.Run(ctx, script, nil)
	if err != nil {
		return fmt.Errorf("安装 Claude Code 失败：%v %s", err, tail(out, 600))
	}
	return nil
}

// sshArgs is the host ssh command line that opens PowerShell in the guest.
func (m *Manager) sshArgs() ([]string, error) {
	m.mu.Lock()
	port := m.sshPort
	m.mu.Unlock()
	if port == 0 || !m.running() {
		return nil, errors.New("Windows 虚拟机没有在运行")
	}
	if _, err := m.key(); err != nil {
		return nil, err
	}
	r, _ := m.load()
	user := r.User
	if user == "" {
		user = "cage"
	}
	return []string{"ssh", "-t", "-i", m.path("ssh_key"), "-p", strconv.Itoa(port),
		"-o", "StrictHostKeyChecking=accept-new", "-o", "UserKnownHostsFile=" + m.path("known_hosts"),
		user + "@127.0.0.1"}, nil
}

// OpenTerminal opens a terminal window on the host with PowerShell in the
// guest. Claude Code is started there by typing claude.
func (m *Manager) OpenTerminal() error {
	args, err := m.sshArgs()
	if err != nil {
		return err
	}
	switch runtime.GOOS {
	case "windows":
		quoted := make([]string, len(args))
		for i, a := range args {
			quoted[i] = `"` + a + `"`
		}
		file := m.path("terminal.cmd")
		body := "@echo off\r\ntitle Windows 虚拟机\r\n" + strings.Join(quoted, " ") + "\r\n"
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			return err
		}
		cmd := exec.Command("cmd.exe", "/c", "start", "", file)
		hideWindow(cmd)
		return cmd.Start()
	case "darwin":
		file := m.path("terminal.command")
		if err := os.WriteFile(file, []byte("#!/bin/sh\nexec "+shellJoin(args)+"\n"), 0o700); err != nil {
			return err
		}
		return exec.Command("open", file).Start()
	default:
		for _, term := range [][]string{{"x-terminal-emulator", "-e"}, {"gnome-terminal", "--"}, {"konsole", "-e"}, {"xterm", "-e"}} {
			if _, err := exec.LookPath(term[0]); err == nil {
				return exec.Command(term[0], append(term[1:], args...)...).Start()
			}
		}
		return errors.New("找不到终端程序，请手动运行：" + shellJoin(args))
	}
}

func shellJoin(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}

// License is the guest's Windows licence as the workbench shows it.
type License struct {
	Evaluation bool `json:"evaluation"`
	Activated  bool `json:"activated"`
	// DaysLeft is the evaluation or grace period left; 0 when activated.
	DaysLeft int `json:"days_left"`
}

// License reads the Windows licence state from the guest.
func (m *Manager) License(ctx context.Context) (License, error) {
	script := `$p = Get-CimInstance SoftwareLicensingProduct -Filter "PartialProductKey IS NOT NULL" | Where-Object { $_.Name -like 'Windows*' } | Select-Object -First 1; ` +
		`if (-not $p) { throw 'no licence' }; '{0}|{1}|{2}' -f $p.Description, $p.LicenseStatus, $p.GracePeriodRemaining`
	out, err := m.Run(ctx, script, nil)
	if err != nil {
		return License{}, err
	}
	parts := strings.Split(strings.TrimSpace(string(out)), "|")
	if len(parts) != 3 {
		return License{}, errors.New("无法读取 Windows 授权状态")
	}
	status, _ := strconv.Atoi(parts[1])
	minutes, _ := strconv.Atoi(parts[2])
	l := License{Evaluation: strings.Contains(strings.ToLower(parts[0]), "timebased_eval") || strings.Contains(strings.ToLower(parts[0]), "eval"), Activated: status == 1}
	if !l.Activated || l.Evaluation {
		l.DaysLeft = (minutes + 1439) / 1440
	}
	return l, nil
}

// Remove stops the guest and deletes its disk, firmware variables and keys,
// so a different Windows can be installed.
func (m *Manager) Remove(ctx context.Context) error {
	m.Stop(ctx)
	if m.running() {
		return errors.New("Windows 虚拟机还在运行，无法删除")
	}
	m.mu.Lock()
	m.status, m.signer = Status{}, nil
	m.mu.Unlock()
	return os.RemoveAll(m.Dir)
}
