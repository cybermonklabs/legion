// Package clikit locates and replaces a command with its sibling executable.
package clikit

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// Sibling finds an executable beside this binary, then searches PATH.
func Sibling(name string) (string, error) {
	self, selfErr := os.Executable()
	var beside string
	if selfErr == nil {
		beside = filepath.Join(filepath.Dir(self), name)
		if info, err := os.Stat(beside); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return beside, nil
		}
	}
	path, err := exec.LookPath(name)
	if err == nil {
		return path, nil
	}
	if selfErr != nil {
		return "", fmt.Errorf("find %s beside this executable (%v) or on PATH: %w", name, selfErr, err)
	}
	return "", fmt.Errorf("find %s at %s or on PATH: %w", name, beside, err)
}

// ExecSibling replaces this process, preserving its invocation name, environment and streams.
func ExecSibling(name string, args ...string) error {
	path, err := Sibling(name)
	if err != nil {
		return err
	}
	return syscall.Exec(path, append([]string{os.Args[0]}, args...), os.Environ())
}
