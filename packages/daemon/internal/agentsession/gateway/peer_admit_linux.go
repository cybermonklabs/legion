//go:build linux

package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// peerIdentity names a Unix connection by its peer alone. The timestamp is read as soon as the
// connection is accepted: the pidfd_open fallback refuses a process that started after it, so a
// recycled process id cannot take a live peer's place. A kernel with SO_PEERPIDFD needs no such
// comparison, and inspectUnixPeer uses it when it is there.
func (g *Gateway) peerIdentity(ctx context.Context, nc net.Conn) (event.Actor, string, error) {
	uc, ok := nc.(*net.UnixConn)
	if !ok {
		return event.Actor{}, "", errors.New("gateway: peer identity needs a Unix socket")
	}
	var accepted unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &accepted); err != nil {
		return event.Actor{}, "", fmt.Errorf("gateway: read the accept time: %w", err)
	}
	peer, err := inspectUnixPeer(ctx, uc, accepted, g.opts.PeerCgroupRoot, g.opts.PeerSessions, false)
	if err != nil {
		return event.Actor{}, "", err
	}
	return unixPeerActor(peer, g.opts.PeerUsers)
}
