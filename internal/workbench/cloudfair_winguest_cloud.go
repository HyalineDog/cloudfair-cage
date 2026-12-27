//go:build cage_cloud

package workbench

import (
	"errors"

	"github.com/Lee-xeo/Claude-Cage/internal/winguest"
)

// The cloud server has no local VMs, so it ships without QEMU and Lima.
func windowsTools() (winguest.Tools, error) {
	return winguest.Tools{}, errors.New("云端版本不支持 Windows 虚拟机")
}
