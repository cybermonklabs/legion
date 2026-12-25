//go:build storeaudit

package bus

import (
	"errors"
	"os"
	"weak"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/siterecord"
)

func init() {
	siterecord.UseTransports(recorderTransport)
	if os.Getenv("ENVOY_STOREAUDIT_SITES") != "" {
		os.Exit(1)
	}
}

// recorderTransport reads conn's newest socket from the bus's dialer under the dialer's own lock.
// A connection the bus did not dial has no source, so none of its requests is confirmed.
func recorderTransport(conn *nats.Conn) siterecord.Transport {
	dialer, _ := conn.Opts.CustomDialer.(*severableDialer)
	if dialer == nil {
		return siterecord.Transport{}
	}
	return siterecord.Transport{Timeout: connectTimeout, Snapshot: func() siterecord.Source {
		dialer.mu.Lock()
		dialed, severed := dialer.newest, dialer.severed
		dialer.mu.Unlock()
		newest := dialed.Value()
		if newest == nil {
			return siterecord.Source{Closed: severed || dialed != weak.Pointer[severableConn]{}}
		}
		newest.mu.Lock()
		failed, closed := newest.writeFailed, newest.closed
		newest.mu.Unlock()
		return siterecord.Source{Socket: newest, LocalAddr: newest.socket.LocalAddr().String(), RemoteAddr: newest.socket.RemoteAddr().String(),
			WriteFailed: failed, Closed: closed || severed}
	}}
}

func recorderTypedOptions(conn *nats.Conn, opts []jetstream.JetStreamOpt) []jetstream.JetStreamOpt {
	return siterecord.TypedTrace(conn, opts)
}

func recorderClosing(c *Client) { siterecord.Closing(c.Connection()) }

// recorderReturned drops a raw request that the bus refused before its publish, and otherwise
// leaves it to the fence.
func recorderReturned(recorded siterecord.Request, err error) {
	var tooLarge *MessageTooLargeError
	var lost *connectionLost
	if errors.Is(err, ErrWindowEndedBeforePublish) || errors.As(err, &tooLarge) || errors.As(err, &lost) && lost.unsent {
		recorded.Dropped()
		return
	}
	recorded.Returned(err)
}
