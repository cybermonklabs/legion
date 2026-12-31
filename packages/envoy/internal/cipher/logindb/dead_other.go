//go:build !linux

package logindb

import "syscall"

func endUnacknowledged(string, string, syscall.RawConn) error { return nil }
