package winguest

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ReadyFile is written inside the guest once setup.ps1 has finished, so a
// later start can tell an installed guest from one still being set up.
const ReadyFile = `C:\ProgramData\Cage\ready`

var authorizedKeyPattern = regexp.MustCompile(`^(ssh-ed25519|ecdsa-sha2-nistp256) [A-Za-z0-9+/=]+( [^\r\n]*)?$`)

// Media is the content of the small configuration drive the guest sees as a
// USB disk during install: the answer file, the first-logon script, and the
// Win32-OpenSSH package Cage already ships for the host.
type Media struct {
	Account Account
	// AuthorizedKey is the workbench's public SSH key, one line.
	AuthorizedKey string
	// OpenSSHZip is the path of OpenSSH-Win64.zip.
	OpenSSHZip string
}

// Write fills dir, which must be empty, with the configuration drive.
func (m Media) Write(dir string) error {
	if !authorizedKeyPattern.MatchString(strings.TrimSpace(m.AuthorizedKey)) {
		return errors.New("SSH 公钥无效")
	}
	answer, err := Autounattend(m.Account)
	if err != nil {
		return err
	}
	zip, err := os.ReadFile(m.OpenSSHZip)
	if err != nil {
		return err
	}
	files := map[string][]byte{
		"autounattend.xml":  answer,
		"setup.ps1":         []byte(strings.ReplaceAll(setupScript, "\n", "\r\n")),
		"authorized_keys":   []byte(strings.TrimSpace(m.AuthorizedKey) + "\r\n"),
		"OpenSSH-Win64.zip": zip,
		"cage-guest.marker": []byte("cage\r\n"),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// setupScript runs once at the first logon, as the administrator the answer
// file created. It installs OpenSSH as a service, trusts only the workbench
// key, keeps the VM awake, and marks the guest ready. Errors are logged to
// C:\ProgramData\Cage\setup.log, which the workbench reads over SSH.
const setupScript = `param([string]$Media)
$ErrorActionPreference = 'Stop'
$state = 'C:\ProgramData\Cage'
New-Item -ItemType Directory -Force -Path $state | Out-Null
Start-Transcript -Path (Join-Path $state 'setup.log') -Append | Out-Null
try {
  # OpenSSH from the package on the configuration drive: no Windows Update needed.
  $target = 'C:\Program Files\OpenSSH'
  if (-not (Test-Path (Join-Path $target 'sshd.exe'))) {
    Expand-Archive -Path (Join-Path $Media 'OpenSSH-Win64.zip') -DestinationPath $env:TEMP -Force
    New-Item -ItemType Directory -Force -Path $target | Out-Null
    Copy-Item -Path (Join-Path $env:TEMP 'OpenSSH-Win64\*') -Destination $target -Recurse -Force
  }
  & powershell.exe -NoProfile -ExecutionPolicy Bypass -File (Join-Path $target 'install-sshd.ps1')
  # Administrators read keys from this file; only SYSTEM and Administrators may access it.
  $keys = 'C:\ProgramData\ssh\administrators_authorized_keys'
  New-Item -ItemType Directory -Force -Path 'C:\ProgramData\ssh' | Out-Null
  Copy-Item -Path (Join-Path $Media 'authorized_keys') -Destination $keys -Force
  icacls.exe $keys /inheritance:r /grant 'SYSTEM:F' /grant '*S-1-5-32-544:F' | Out-Null
  $config = 'C:\ProgramData\ssh\sshd_config'
  if (-not (Test-Path $config)) { Copy-Item (Join-Path $target 'sshd_config_default') $config }
  $text = Get-Content $config -Raw
  $text = $text -replace '(?m)^#?PasswordAuthentication .*$', 'PasswordAuthentication no'
  Set-Content -Path $config -Value $text -Encoding ascii
  New-ItemProperty -Path 'HKLM:\SOFTWARE\OpenSSH' -Name DefaultShell -Value 'C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe' -PropertyType String -Force | Out-Null
  if (-not (Get-NetFirewallRule -Name 'Cage-SSH' -ErrorAction SilentlyContinue)) {
    New-NetFirewallRule -Name 'Cage-SSH' -DisplayName 'Cage SSH' -Direction Inbound -Protocol TCP -LocalPort 22 -Action Allow | Out-Null
  }
  Set-Service sshd -StartupType Automatic
  Start-Service sshd
  # The guest has no network of its own (QEMU restrict=on): its only way out
  # is the Cage proxy forwarded to 127.0.0.1:7890 over SSH.
  $proxy = 'http://127.0.0.1:7890'
  foreach ($name in 'HTTP_PROXY','HTTPS_PROXY','http_proxy','https_proxy') { [Environment]::SetEnvironmentVariable($name, $proxy, 'Machine') }
  [Environment]::SetEnvironmentVariable('NO_PROXY', 'localhost,127.0.0.1', 'Machine')
  netsh.exe winhttp set proxy proxy-server="127.0.0.1:7890" bypass-list="localhost;127.0.0.1" | Out-Null
  $inet = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
  Set-ItemProperty -Path $inet -Name ProxyEnable -Value 1 -Type DWord
  Set-ItemProperty -Path $inet -Name ProxyServer -Value '127.0.0.1:7890'
  Set-ItemProperty -Path $inet -Name ProxyOverride -Value 'localhost;127.0.0.1;<local>'
  # SSH sessions started from here on see the proxy variables.
  Restart-Service sshd
  # A VM that sleeps or hibernates looks hung to the workbench.
  powercfg.exe /change standby-timeout-ac 0
  powercfg.exe /change monitor-timeout-ac 0
  powercfg.exe /hibernate off
  # The automatic logon was only for this script.
  Remove-ItemProperty -Path 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon' -Name DefaultPassword -ErrorAction SilentlyContinue
  Set-ItemProperty -Path 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon' -Name AutoAdminLogon -Value '0'
  Set-Content -Path (Join-Path $state 'ready') -Value (Get-Date -Format o)
} catch {
  Write-Output ('setup failed: ' + $_)
  throw
} finally {
  Stop-Transcript | Out-Null
}
`
