package stores

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// Conns are the storage connections of one replica, one for each set of NATS servers. Where one set holds all streams,
// both fields hold the same connection.
type Conns struct {
	// Log reaches the servers that topology calls LogServers.
	Log *nats.Conn
	// Native reaches the servers that topology calls NativeServers.
	Native *nats.Conn
}

type reconnects struct{ log, native uint64 }

// To is the connection to the servers that hold stream.
func (c Conns) To(stream string) (*nats.Conn, error) {
	side, err := topology.ServersOf(stream)
	if err != nil {
		return nil, err
	}
	if side == topology.NativeServers {
		return c.Native, nil
	}
	return c.Log, nil
}

func (c Conns) toStreamOf(subject string) (*nats.Conn, error) {
	for _, call := range []string{"$JS.API" + infoRequest, "$JS.API.STREAM.MSG.GET."} {
		if stream, names := strings.CutPrefix(subject, call); names {
			return c.To(stream)
		}
	}
	return nil, fmt.Errorf("stores: the request %q names no stream", subject)
}

func (c Conns) check() error {
	for _, conn := range []*nats.Conn{c.Log, c.Native} {
		if conn == nil || conn.Opts.ReconnectBufSize >= 0 {
			return errors.New("stores: use connections with nats.ReconnectBufSize(-1)")
		}
	}
	return nil
}

func (c Conns) reconnects() reconnects {
	return reconnects{log: reconnectsOf(c.Log), native: reconnectsOf(c.Native)}
}

func reconnectsOf(conn *nats.Conn) uint64 {
	if conn == nil {
		return 0
	}
	return conn.Stats().Reconnects
}

func (c Conns) lost() bool { return isLost(c.Log) || isLost(c.Native) }

func isLost(conn *nats.Conn) bool { return conn != nil && !conn.IsConnected() }
