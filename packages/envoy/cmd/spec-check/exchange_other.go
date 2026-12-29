//go:build !linux && !darwin

package main

import (
	"errors"
	"syscall"
)

var errNoExchange = errors.New(noExchange)

func (osFileSystem) exchange(_, _ string) error { return errNoExchange }

func (osFileSystem) moveNoReplace(_, _ string) error { return syscall.ENOSYS }
