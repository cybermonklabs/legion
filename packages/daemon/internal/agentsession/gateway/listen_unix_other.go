//go:build !linux

package gateway

import (
	"context"
	"errors"
	"net"
)

// ServeUnix refuses: the peer's pidfd and cgroup that name a local connection exist only on Linux.
func (g *Gateway) ServeUnix(context.Context, *net.UnixListener) error {
	return errors.New("gateway: a local socket names its peers only on Linux")
}

// SelfCgroup refuses: cgroups exist only on Linux.
func SelfCgroup() (string, error) {
	return "", errors.New("gateway: cgroups exist only on Linux")
}

// WaitPastStartTick returns at once: only Linux's local socket judges a peer by its start.
func WaitPastStartTick(context.Context) error { return nil }
