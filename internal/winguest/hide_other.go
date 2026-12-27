//go:build !windows

package winguest

import "os/exec"

func hideWindow(*exec.Cmd) {}
