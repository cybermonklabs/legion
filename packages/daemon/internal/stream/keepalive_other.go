//go:build !linux

package stream

import (
	"net"
	"time"
)

// Other kernels have no TCP_USER_TIMEOUT; they retain TCP keepalive alone.
func setUserTimeout(*net.TCPConn, time.Duration) error { return nil }
