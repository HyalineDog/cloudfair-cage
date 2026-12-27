// Command cage-winguest-smoke installs a Windows 11 guest from Microsoft's ISO
// with internal/winguest, waits until OpenSSH answers with the generated key,
// and runs a PowerShell check. CI runs it on a Linux runner with KVM; it is
// not shipped.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Lee-xeo/Claude-Cage/internal/winguest"
)

func main() {
	var (
		qemu     = flag.String("qemu", "qemu-system-x86_64", "QEMU executable")
		qemuImg  = flag.String("qemu-img", "qemu-img", "qemu-img executable")
		firmware = flag.String("firmware", "/usr/share/OVMF/OVMF_CODE_4M.fd", "UEFI code image")
		varsTpl  = flag.String("vars", "/usr/share/OVMF/OVMF_VARS_4M.fd", "UEFI variable store template")
		iso      = flag.String("iso", "", "Windows 11 ISO")
		openssh  = flag.String("openssh-zip", "", "OpenSSH-Win64.zip")
		work     = flag.String("work", "", "empty working directory")
		accel    = flag.String("accel", "", "QEMU accelerator")
		memory   = flag.Int("memory", 6144, "MiB")
		cpus     = flag.Int("cpus", 4, "CPUs")
		timeout  = flag.Duration("timeout", 100*time.Minute, "overall limit")
	)
	flag.Parse()
	if err := run(*qemu, *qemuImg, *firmware, *varsTpl, *iso, *openssh, *work, *accel, *memory, *cpus, *timeout); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		os.Exit(1)
	}
	fmt.Println("PASS")
}

func freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func run(qemu, qemuImg, firmware, varsTpl, iso, openssh, work, accel string, memory, cpus int, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return err
	}
	pw := make([]byte, 12)
	_, _ = rand.Read(pw)
	account := winguest.Account{User: "cage", Password: "Cg-" + hex.EncodeToString(pw), ComputerName: "CAGE-WIN", Locale: "en-US"}
	config := filepath.Join(work, "config")
	if err := os.MkdirAll(config, 0o700); err != nil {
		return err
	}
	media := winguest.Media{Account: account, AuthorizedKey: string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(sshPub))), OpenSSHZip: openssh}
	if err := media.Write(config); err != nil {
		return err
	}
	disk := filepath.Join(work, "system.qcow2")
	if out, err := exec.CommandContext(ctx, qemuImg, "create", "-f", "qcow2", disk, "64G").CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img: %v %s", err, out)
	}
	vars := filepath.Join(work, "vars.fd")
	if err := copyFile(varsTpl, vars); err != nil {
		return err
	}
	m := winguest.Machine{Firmware: firmware, Vars: vars, Disk: disk, InstallISO: iso, ConfigDir: config,
		MemoryMiB: memory, CPUs: cpus, SSHPort: freePort(), QMPPort: freePort(), Accel: accel}
	args, err := m.Args()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, qemu, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	fmt.Println("qemu", args)
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer func() { _ = cmd.Process.Kill() }()
	start := time.Now()
	go func() { _ = winguest.PressThroughBootPrompt(ctx, m.QMPPort, winguest.BootPromptWindow) }()
	// A screenshot every three minutes shows where an install stalls.
	shots := filepath.Join(work, "screens")
	_ = os.MkdirAll(shots, 0o755)
	go func() {
		for i := 0; ; i++ {
			if q, err := winguest.DialQMP(ctx, m.QMPPort); err == nil {
				_ = q.Screendump(filepath.Join(shots, fmt.Sprintf("shot-%03d.ppm", i)))
				q.Close()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Minute):
			}
		}
	}()

	clientConfig := &ssh.ClientConfig{User: account.User, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 10 * time.Second}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(m.SSHPort))
	for {
		select {
		case err := <-exited:
			return fmt.Errorf("QEMU exited after %s: %v", time.Since(start).Round(time.Second), err)
		case <-ctx.Done():
			return fmt.Errorf("SSH did not answer within %s", timeout)
		case <-time.After(20 * time.Second):
		}
		client, err := ssh.Dial("tcp", addr, clientConfig)
		if err != nil {
			fmt.Printf("%s waiting for SSH: %v\n", time.Since(start).Round(time.Second), err)
			continue
		}
		session, err := client.NewSession()
		if err != nil {
			client.Close()
			continue
		}
		out, err := session.CombinedOutput(`powershell -NoProfile -Command "$PSVersionTable.PSVersion.ToString(); (Get-CimInstance Win32_OperatingSystem).Caption; Test-Path 'C:\ProgramData\Cage\ready'"`)
		client.Close()
		fmt.Printf("%s SSH answered after setup:\n%s\n", time.Since(start).Round(time.Second), out)
		if err != nil {
			return err
		}
		if !bytes.Contains(out, []byte("True")) {
			continue
		}
		if q, err := winguest.DialQMP(ctx, m.QMPPort); err == nil {
			_ = q.Powerdown()
			q.Close()
		}
		select {
		case <-exited:
		case <-time.After(3 * time.Minute):
		}
		return nil
	}
}
