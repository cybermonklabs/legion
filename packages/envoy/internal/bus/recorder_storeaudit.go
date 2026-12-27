//go:build storeaudit

package bus

import (
	"net"
	"sync/atomic"
	"weak"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/siterecord"
)

func init() { siterecord.UseTransports(recorderTransport) }

// ObservePublications supplies the recorder's native enqueue observation hook.
func (*severableDialer) ObservePublications() func(*nats.Conn, string) *atomic.Pointer[net.Conn] {
	return siterecord.ObservePublications()
}

func recorderTransport(conn *nats.Conn) siterecord.Transport {
	dialer, _ := conn.Opts.CustomDialer.(*severableDialer)
	if dialer == nil {
		return siterecord.Transport{}
	}
	resolve := func(socket net.Conn) siterecord.Source {
		dialed, ok := socket.(*severableConn)
		if !ok || dialed == nil {
			return siterecord.Source{}
		}
		dialed.mu.Lock()
		failed, closed := dialed.writeFailed, dialed.closed
		dialed.mu.Unlock()
		return siterecord.Source{Socket: dialed, LocalAddr: dialed.socket.LocalAddr().String(), RemoteAddr: dialed.socket.RemoteAddr().String(),
			WriteFailed: failed, Closed: closed}
	}
	return siterecord.Transport{Timeout: connectTimeout, Resolve: resolve, Snapshot: func() siterecord.Source {
		dialer.mu.Lock()
		dialed, severed := dialer.newest, dialer.severed
		dialer.mu.Unlock()
		newest := dialed.Value()
		if newest == nil {
			return siterecord.Source{Closed: severed || dialed != weak.Pointer[severableConn]{}}
		}
		source := resolve(newest)
		source.Closed = source.Closed || severed
		return source
	}}
}

func recorderTypedOptions(conn *nats.Conn, opts []jetstream.JetStreamOpt) []jetstream.JetStreamOpt {
	return siterecord.TypedTrace(conn, opts)
}

func recorderClosing(c *Client) { siterecord.Closing(c.Connection()) }

func recorderReturned(recorded siterecord.Request, err error) {
	recorded.Returned(err)
}
