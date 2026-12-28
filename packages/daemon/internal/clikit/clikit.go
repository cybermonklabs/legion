// Package clikit holds what the commands share: finding and replacing a command with its sibling
// executable, and reading which signal ended a context.
package clikit

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// EndedBy reports whether sig ended the context whose cause is cause. signal.NotifyContext names the
// signal only in the cause's text.
func EndedBy(cause error, sig syscall.Signal) bool {
	return cause != nil && cause.Error() == sig.String()+" signal received"
}

// Sibling finds an executable beside this binary, without accepting another release on PATH.
func Sibling(name string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find %s beside this executable: %w", name, err)
	}
	return siblingOf(self, name)
}

func siblingOf(self, name string) (string, error) {
	resolved, err := filepath.EvalSymlinks(self)
	if err != nil {
		return "", fmt.Errorf("resolve this executable for %s: %w", name, err)
	}
	path := filepath.Join(filepath.Dir(resolved), name)
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("find %s at %s: %w", name, path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", fmt.Errorf("find %s at %s: not an executable regular file", name, path)
	}
	return path, nil
}

// ExecSibling replaces this process, preserving its invocation name, environment and streams.
func ExecSibling(name string, args ...string) error {
	path, err := Sibling(name)
	if err != nil {
		return err
	}
	return Exec(path, args...)
}

// Exec replaces this process with the already resolved executable.
func Exec(path string, args ...string) error {
	return syscall.Exec(path, append([]string{os.Args[0]}, args...), os.Environ())
}
