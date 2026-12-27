package winguest

import (
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
)

// Machine describes one Windows guest for QEMU.
type Machine struct {
	// Firmware is the read-only UEFI code image (edk2-x86_64-code.fd);
	// Vars is this guest's own writable copy of the UEFI variable store.
	Firmware, Vars string
	// Disk is the qcow2 system disk.
	Disk string
	// InstallISO and ConfigDir are only set while installing: Microsoft's
	// ISO and the directory Media.Write filled.
	InstallISO, ConfigDir string
	MemoryMiB, CPUs       int
	// SSHPort and QMPPort are host ports on 127.0.0.1 forwarded to the
	// guest's port 22 and to QEMU's control socket.
	SSHPort, QMPPort int
	// Accel is whpx, kvm, hvf or tcg; empty picks the host's.
	Accel string
}

// HostAccel is the accelerator QEMU uses on this host. WHPX is the Windows
// Hypervisor Platform, available on every Windows 10/11 edition, Home too.
func HostAccel() string {
	switch runtime.GOOS {
	case "windows":
		return "whpx"
	case "linux":
		return "kvm"
	case "darwin":
		if runtime.GOARCH == "amd64" {
			return "hvf"
		}
	}
	return "tcg"
}

// Supported says whether this host can run the Windows guest at a usable
// speed. Apple Silicon would have to emulate x86, which is far too slow.
func Supported() error {
	if runtime.GOARCH != "amd64" {
		return errors.New("Windows 虚拟机需要 x86_64（Intel 或 AMD）电脑；Apple 芯片的 Mac 请使用 Debian 环境")
	}
	return nil
}

func (m Machine) validate() error {
	switch {
	case m.Firmware == "" || m.Vars == "" || m.Disk == "":
		return errors.New("缺少固件或磁盘")
	case m.MemoryMiB < 4096:
		return errors.New("Windows 虚拟机至少需要 4 GiB 内存")
	case m.CPUs < 2:
		return errors.New("Windows 虚拟机至少需要 2 个 CPU")
	case m.SSHPort <= 0 || m.SSHPort > 65535 || m.QMPPort <= 0 || m.QMPPort > 65535:
		return errors.New("端口无效")
	case (m.InstallISO == "") != (m.ConfigDir == ""):
		return errors.New("安装时需要同时提供安装镜像和配置目录")
	}
	for _, p := range []string{m.Firmware, m.Vars, m.Disk, m.InstallISO, m.ConfigDir} {
		// QEMU splits -drive options at commas; a path with one cannot be passed safely.
		if strings.Contains(p, ",") {
			return fmt.Errorf("路径不能包含逗号：%s", p)
		}
	}
	return nil
}

// Args is the QEMU command line, without the executable.
func (m Machine) Args() ([]string, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	accel := m.Accel
	if accel == "" {
		accel = HostAccel()
	}
	// Hiding VT-x/AMD-V keeps Windows 11 from turning on VBS, which starts
	// Hyper-V inside the guest: nested that way the installed system hung on
	// its first boot from disk. The Hyper-V enlightenments make Windows run
	// well on KVM; WHPX does not offer -cpu host, max exposes what it supports.
	cpu := "host,-vmx,-svm,hv_relaxed,hv_vapic,hv_spinlocks=0x1fff,hv_time"
	if accel == "whpx" || accel == "tcg" {
		cpu = "max,-vmx,-svm"
	}
	args := []string{
		"-name", "cage-windows",
		"-machine", "q35,accel=" + accel,
		"-cpu", cpu,
		"-smp", strconv.Itoa(m.CPUs),
		"-m", strconv.Itoa(m.MemoryMiB),
		"-drive", "if=pflash,format=raw,unit=0,readonly=on,file=" + m.Firmware,
		"-drive", "if=pflash,format=raw,unit=1,file=" + m.Vars,
		"-drive", "if=none,id=system,format=qcow2,discard=unmap,file=" + m.Disk,
		// bootindex keeps the disk in OVMF's boot order: with only the CD
		// numbered, the Windows Boot Manager entry was dropped after Setup's
		// first reboot and the VM never booted from disk.
		"-device", "nvme,drive=system,serial=cage-system,bootindex=1",
		"-netdev", fmt.Sprintf("user,id=net0,restrict=on,hostfwd=tcp:127.0.0.1:%d-:22", m.SSHPort),
		// No option ROM: a PXE attempt only delays every boot.
		"-device", "e1000e,netdev=net0,romfile=",
		"-device", "qemu-xhci,id=xhci",
		"-device", "usb-tablet,bus=xhci.0",
		"-rtc", "base=localtime,clock=host",
		"-qmp", fmt.Sprintf("tcp:127.0.0.1:%d,server=on,wait=off", m.QMPPort),
		"-display", "none",
		"-serial", "none",
		"-no-user-config",
		"-nodefaults",
		"-vga", "std",
	}
	if m.InstallISO != "" {
		args = append(args,
			"-drive", "if=none,id=install,media=cdrom,readonly=on,file="+m.InstallISO,
			"-device", "ide-cd,drive=install,bus=ide.0,bootindex=0",
			// Windows Setup looks for autounattend.xml at the root of removable drives.
			"-drive", "if=none,id=config,format=raw,file=fat:rw:"+m.ConfigDir,
			"-device", "usb-storage,drive=config,bus=xhci.0,removable=on",
		)
	}
	return args, nil
}
