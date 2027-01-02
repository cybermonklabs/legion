package bus

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/sjawhar/envoy/natsversion"
)

// ServerBuildAt is the name and the build of the NATS server at address, a host:port, as the INFO says that a server sends
// first on each connection. It comes before any login, so the question needs no right there.
func ServerBuildAt(ctx context.Context, address string) (string, natsversion.HubBuild, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return "", natsversion.HubBuild{}, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Unix(1, 0)) })
	defer stop()
	var first firstLine
	read := make([]byte, 4<<10)
	for !first.done {
		n, err := conn.Read(read)
		if info := first.add(read[:n]); info != nil {
			return info.Name, natsversion.HubBuild{Version: info.Version, GitCommit: info.GitCommit}, nil
		}
		if err != nil {
			return "", natsversion.HubBuild{}, fmt.Errorf("%s sent no INFO of a NATS server: %w", address, err)
		}
	}
	return "", natsversion.HubBuild{}, fmt.Errorf("what answers at %s is no NATS server", address)
}
