//go:build !cage_cloud

package workbench

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/lima-vm/lima/v2/pkg/limatype"

	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/Lee-xeo/Claude-Cage/internal/winguest"
)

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
