package bus

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The witness of a connection's loss, the close of a socket the bus's dialer handed out
// (severableDialer), is prompt only on plain TCP: under TLS it sits below tls.Conn, so a close can
// lag a drop by close_notify's write, whose deadline is 5 s (crypto/tls conn.go). These rows check
// that every connection the bus makes is plain TCP when it dials the URLs a first-party deployment
// writes, and that the check reads the transport nats.go actually uses, so it would see TLS
// wherever TLS comes from. They ban nothing: a deployment that supplies a tls:// or wss:// URL, or
// a server that requires TLS, gets a TLS transport, and the bus serves it.

// transportKinds are the bus's connection kinds the transport row must inspect, each by the name a
// failure gives it: the client Connect returns once it has connected; a client
// WithConnectInBackground returns before nats.go connects it, read once nats.go has; the owning
// client a shared listener opens; the connection a client dials in place of one that closed
// (ensureConnWithContext); and the role lane's client. The credential probe, the sixth kind, is
// read in package natscred, whose seam hands its connection over before the probe closes it
// (TestTheCredentialProbeConnectsOverPlainTCP).
var transportKinds = []string{
	"foreground Connect",
	"background start (WithConnectInBackground)",
	"ConnectOwningStream",
	"a closed connection's replacement (ensureConnWithContext)",
	"the role lane (ConnectRoleLane)",
}

// TestEveryBusConnectionKindConnectsOverPlainTCP: each of transportKinds, made against a plain
// nats:// server as every first-party deployment's URL names one, connects over plain TCP, read
// where nats.go keeps the transport it uses (testnats.TransportNotTLS: TLSConnectionState answers
// exactly nats.ErrConnectionNotTLS). The background start and the replacement are read from the
// client after their event, Connected and ensureConnWithContext's return, never from a connection
// built beside the client: the replacement must be a connection other than the closed one, which
// still answers ErrDisconnected, no verdict. ErrDisconnected, or any other error, is no verdict
// and fails the row. The row names every listed kind that was not created, connected and read to
// the plain verdict, so a kind that never connects, or one dropped from the row, fails it rather
// than passing unseen.
//
// It passes on main and on the loss epoch alike: neither changes how the bus dials. It fails on a
// bus that dials any kind over TLS, a URL's scheme, the server's INFO or a websocket handshake
// having turned TLS on; the controls (TestTheTransportCheckSeesTLSOnEachControl) show the check
// sees each of those.
func TestEveryBusConnectionKindConnectsOverPlainTCP(t *testing.T) {
	t.Parallel()
	urls := []string{testnats.URL(t)}
	quiet := WithLogger(slog.New(slog.DiscardHandler))
	inspected := map[string]bool{}
	defer func() {
		var missing []string
		for _, kind := range transportKinds {
			if !inspected[kind] {
				missing = append(missing, kind)
			}
		}
		if len(missing) > 0 {
			t.Errorf("%d of the %d listed connection kinds were not created, connected and read as plain TCP: %s",
				len(missing), len(transportKinds), strings.Join(missing, "; "))
		}
	}()
	inspect := func(kind string, conn *nats.Conn) {
		t.Helper()
		if conn == nil {
			t.Errorf("%s: the client holds no connection", kind)
			return
		}
		if !conn.IsConnected() {
			t.Errorf("%s: the connection read is %v, not connected, so its transport has no verdict", kind, conn.Status())
			return
		}
		if err := testnats.TransportNotTLS(conn); err != nil {
			t.Errorf("%s: %v", kind, err)
			return
		}
		inspected[kind] = true
	}

	foreground, err := Connect(urls, quiet)
	if err != nil {
		t.Errorf("%s: %v", transportKinds[0], err)
	} else {
		t.Cleanup(foreground.Close)
		inspect(transportKinds[0], foreground.Connection())
	}

	background, err := Connect(urls, quiet, WithConnectInBackground())
	if err != nil {
		t.Errorf("%s: %v", transportKinds[1], err)
	} else {
		t.Cleanup(background.Close)
		testwait.Until(t, "the background start's first connection", func() (string, bool) {
			return "not connected yet", background.Connected()
		})
		inspect(transportKinds[1], background.Connection())
	}

	owning, err := ConnectOwningStream(urls, quiet)
	if err != nil {
		t.Errorf("%s: %v", transportKinds[2], err)
	} else {
		t.Cleanup(owning.Close)
		inspect(transportKinds[2], owning.Connection())
	}

	replacing, err := Connect(urls, quiet)
	if err != nil {
		t.Errorf("%s: connect the client whose connection closes: %v", transportKinds[3], err)
	} else {
		t.Cleanup(replacing.Close)
		closed := replacing.Connection()
		closed.Close()
		if err := replacing.ensureConnWithContext(testwait.Context(t)); err != nil {
			t.Errorf("%s: ensureConnWithContext after the close: %v", transportKinds[3], err)
		} else if replacement := replacing.Connection(); replacement == closed {
			t.Errorf("%s: the client still holds its closed connection after ensureConnWithContext returned", transportKinds[3])
		} else {
			inspect(transportKinds[3], replacement)
		}
	}

	lane, _, err := ConnectRoleLane(urls, "transport-row", func(*nats.Msg) {}, quiet)
	if err != nil {
		t.Errorf("%s: %v", transportKinds[4], err)
	} else {
		t.Cleanup(lane.Close)
		inspect(transportKinds[4], lane.Connection())
	}
}

// TestTheTransportCheckSeesTLSOnEachControl: the check every transport row reads
// (testnats.TransportNotTLS, and TransportOverTLS for the other verdict) sees TLS wherever nats.go
// takes it up, each against a server of its own with a certificate made for it
// (testnats.TransportStartTLS), dialed with a trust of that certificate alone:
//
//   - a tls:// URL, which turns Secure on from the scheme (nats.go setupServerPool);
//   - a nats:// URL to a server whose INFO sets tls_required, where the connection's options never
//     ask for TLS (Opts.Secure stays false, read below) and the INFO alone turns it on
//     (checkForSecure), which a check of the options would miss;
//   - a wss:// URL to the server's websocket listener with TLS, whose handshake wraps the socket
//     before the websocket upgrade (nats.go ws.go wsInitHandshake).
//
// On each the TLS verdict must hold, a nil error and a completed handshake, and the plain verdict
// the bus's rows require must fail, its text logged: that failure is what each row would report on
// a bus that dialed that way. A dial that fails, a certificate the client refuses, or a server that
// does not start fails the control; none is skipped.
//
// It passes on main and on the loss epoch alike. It fails on a check that reads the URL or the
// options in place of the transport (the nats:// control), and on one that takes any error of
// TLSConnectionState as plain (each control, whose connection answers a TLS state).
func TestTheTransportCheckSeesTLSOnEachControl(t *testing.T) {
	t.Parallel()
	for _, control := range []struct {
		name     string
		listener testnats.TransportTLSListener
		scheme   string
		// secure is what the control's options say of TLS once it has connected: true where the
		// URL's scheme set it, false where nothing but the server's INFO asked for TLS.
		secure bool
	}{
		{"a tls URL", testnats.TransportTLSClientPort, "tls", true},
		{"a nats URL to a server whose INFO sets tls_required", testnats.TransportTLSClientPort, "nats", false},
		{"a wss URL to the websocket listener with TLS", testnats.TransportTLSWebsocket, "wss", true},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			server := testnats.TransportStartTLS(t, control.listener)
			url := control.scheme + "://" + server.Address
			conn, err := nats.Connect(url, server.Trust(), nats.NoReconnect(), nats.Timeout(transportDialTimeout(t)), nats.Name("transport-control"))
			if err != nil {
				t.Fatalf("dial %s, the control's own server: %v; a control that does not connect over TLS shows nothing", url, err)
			}
			defer conn.Close()
			if conn.Opts.Secure != control.secure {
				t.Fatalf("the control's options say Secure %t, want %t: the control is not the case it names", conn.Opts.Secure, control.secure)
			}
			if err := testnats.TransportOverTLS(conn); err != nil {
				t.Fatalf("the check reads no TLS on %s: %v", url, err)
			}
			verdict := testnats.TransportNotTLS(conn)
			if verdict == nil {
				t.Fatalf("the plain verdict passed %s, whose transport is TLS", url)
			}
			t.Logf("the plain verdict the rows require, pointed at %s (%s), fails: %v", url, control.listener, verdict)
		})
	}
}

// transportDialTimeout is a control's bound on its dial and TLS handshake: half of what is left
// before the shared waits give up (testwait.GiveUpAt), or nats.go's own when the binary has no
// deadline.
func transportDialTimeout(t *testing.T) time.Duration {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return nats.DefaultTimeout
	}
	return max(time.Until(end)/2, nats.DefaultTimeout)
}
