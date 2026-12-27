package winguest

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func account() Account {
	return Account{User: "cage", Password: "Pass<&>word-123", ComputerName: "CAGE-WIN", Locale: "zh-CN"}
}

func TestAutounattendIsValidXMLAndEscapesValues(t *testing.T) {
	data, err := Autounattend(account())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ XMLName xml.Name }
	if err := xml.Unmarshal(data, &doc); err != nil || doc.XMLName.Local != "unattend" {
		t.Fatalf("not valid XML: %v", err)
	}
	s := string(data)
	for _, want := range []string{"Pass&lt;&amp;&gt;word-123", "BypassTPMCheck", "BypassSecureBootCheck", "<UILanguage>zh-CN</UILanguage>", "cage-guest.marker", "<ComputerName>CAGE-WIN</ComputerName>"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(s, "<ProductKey>") {
		t.Error("evaluation media takes no product key")
	}
}

func TestAccountValidation(t *testing.T) {
	for _, bad := range []Account{
		{User: "1x", Password: "long-enough-pw", ComputerName: "PC", Locale: "en-US"},
		{User: "cage", Password: "short", ComputerName: "PC", Locale: "en-US"},
		{User: "cage", Password: "long-enough-pw", ComputerName: "THIS-NAME-IS-TOO-LONG", Locale: "en-US"},
		{User: "cage", Password: "long-enough-pw", ComputerName: "PC", Locale: "english"},
		{User: "cage", Password: "long-enough-pw", ComputerName: "PC", Locale: "en-US", ProductKey: "nope"},
	} {
		if _, err := Autounattend(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestMediaWritesConfigurationDrive(t *testing.T) {
	dir := t.TempDir()
	zip := filepath.Join(t.TempDir(), "OpenSSH-Win64.zip")
	os.WriteFile(zip, []byte("PK"), 0o600)
	m := Media{Account: account(), AuthorizedKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample cage", OpenSSHZip: zip}
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"autounattend.xml", "setup.ps1", "authorized_keys", "OpenSSH-Win64.zip", "cage-guest.marker"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("missing %s", name)
		}
	}
	script, _ := os.ReadFile(filepath.Join(dir, "setup.ps1"))
	if !strings.Contains(string(script), "\r\n") || !strings.Contains(string(script), "PasswordAuthentication no") {
		t.Error("setup.ps1 must use CRLF and disable password logins")
	}
	m.AuthorizedKey = "ssh-rsa AAAA"
	if err := m.Write(t.TempDir()); err == nil {
		t.Error("only ed25519 or ecdsa keys are accepted")
	}
}

func TestMachineArgs(t *testing.T) {
	m := Machine{Firmware: "/fw/code.fd", Vars: "/vm/vars.fd", Disk: "/vm/system.qcow2", MemoryMiB: 6144, CPUs: 4, SSHPort: 2222, QMPPort: 4444, Accel: "whpx"}
	args, err := m.Args()
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"q35,accel=whpx", "-cpu max,-vmx,-svm", "nvme,drive=system", "e1000e", "hostfwd=tcp:127.0.0.1:2222-:22", "tcp:127.0.0.1:4444,server=on,wait=off", "readonly=on,file=/fw/code.fd"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if slices.Contains(args, "ide-cd,drive=install,bus=ide.0,bootindex=0") {
		t.Error("no installer after install")
	}
	m.InstallISO, m.ConfigDir = "/iso/win.iso", "/vm/config"
	args, _ = m.Args()
	joined = strings.Join(args, " ")
	if !strings.Contains(joined, "fat:rw:/vm/config") || !strings.Contains(joined, "usb-storage,drive=config") {
		t.Errorf("installer drives missing: %s", joined)
	}
	m.Accel = "kvm"
	args, _ = m.Args()
	if !strings.Contains(strings.Join(args, " "), "-cpu host,-vmx,-svm") {
		t.Error("KVM uses the host CPU model")
	}
	for _, bad := range []Machine{
		{Firmware: "/a", Vars: "/b", Disk: "/c", MemoryMiB: 2048, CPUs: 2, SSHPort: 1, QMPPort: 2},
		{Firmware: "/a", Vars: "/b", Disk: "/c,format=raw", MemoryMiB: 4096, CPUs: 2, SSHPort: 1, QMPPort: 2},
		{Firmware: "/a", Vars: "/b", Disk: "/c", MemoryMiB: 4096, CPUs: 2, SSHPort: 1, QMPPort: 2, InstallISO: "/iso"},
	} {
		if _, err := bad.Args(); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestPowerShellCommandIsEncoded(t *testing.T) {
	got := strings.TrimPrefix(PowerShellCommand("$PSVersionTable"), "powershell -NoProfile -NonInteractive -EncodedCommand ")
	raw, err := base64.StdEncoding.DecodeString(got)
	if err != nil || len(raw)%2 != 0 {
		t.Fatal(got, err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	if s := string(utf16.Decode(u)); !strings.HasSuffix(s, "; $PSVersionTable") || !strings.Contains(s, "$ProgressPreference='SilentlyContinue'") {
		t.Fatal(s)
	}
}
