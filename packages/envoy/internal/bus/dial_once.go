package bus

import (
	"net"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
)

// DialOnce is nats.Connect on the bus's dialer, so that a HubGate can read the build of the connection's
// server. The connection ends at its first loss, for a caller that uses what a server said only on the
// connection that it came on.
func DialOnce(urls []string, options ...nats.Option) (*nats.Conn, error) {
	opts := nats.GetDefaultOptions()
	opts.Servers = urls
	if err := allOf(options...)(&opts); err != nil {
		return nil, err
	}
	dialer := newSeverableDialer(natsconn.WithHandshakeDeadline((&net.Dialer{Timeout: opts.Timeout}).DialContext, opts.Timeout))
	opts.CustomDialer, opts.SkipHostLookup, opts.AllowReconnect = dialer, true, false
	conn, err := opts.Connect()
	if err != nil {
		dialer.CloseLast()
	}
	return conn, err
}
