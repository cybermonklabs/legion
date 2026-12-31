package proxy

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countedConn counts the bytes that a service reads inside a connection's TLS, and tells ended once the
// connection has none left.
type countedConn struct {
	net.Conn
	read  *atomic.Int64
	ended chan<- struct{}
	once  sync.Once
}

func (c *countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	if err != nil {
		c.once.Do(func() { c.ended <- struct{}{} })
	}
	return n, err
}

// TestNothingOfACallRefusedAtItsSendLeaves: the rig's service keeps a call once its whole body has arrived, so
// it cannot show a part of one. The service here counts from a call's first byte on HTTP/1.1, and from its
// headers on HTTP/2, where the connection has bytes of its own. The next call goes, and shows that the counts
// work.
func TestNothingOfACallRefusedAtItsSendLeaves(t *testing.T) {
	for _, protocol := range []string{protocolHTTP1, protocolH2} {
		t.Run("a service that speaks "+protocol, func(t *testing.T) {
			r := newRuledRig(t, slackRules(), Options{})
			certificate, _, err := r.service.Authority().Leaf([]string{boundHost})
			if err != nil {
				t.Fatal(err)
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			var service net.Listener = tls.NewListener(listener, &tls.Config{
				Certificates: []tls.Certificate{*certificate}, MinVersion: tls.VersionTLS12, NextProtos: []string{protocol},
			})
			var read, calls atomic.Int64
			ended := make(chan struct{}, 8)
			if protocol == protocolHTTP1 {
				service = &wrapListener{Listener: service, wrap: []func(net.Conn) net.Conn{func(conn net.Conn) net.Conn {
					return &countedConn{Conn: conn, read: &read, ended: ended}
				}}}
			}
			server := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, call *http.Request) {
				calls.Add(1)
				_, _ = io.Copy(io.Discard, call.Body)
			})}
			go func() { _ = server.Serve(service) }()
			t.Cleanup(func() { _ = server.Close() })
			r.dialTo[net.JoinHostPort(boundHost, "443")] = listener.Addr().String()

			grantUnder(r, requests.ChannelLimit{}, requests.ChannelLimit{})
			var once sync.Once
			r.holdDial = func(ctx context.Context) context.Context {
				once.Do(func() { limitTo(r, requests.ChannelLimit{Limited: true, Channels: []string{channelA}}) })
				return ctx
			}
			// The body is longer than the buffer that net/http writes a request through, so a call that is written
			// before its check reaches the service.
			client, post := r.client(unlimitedPlaceholder), jsonPost(postTo(unlisted)+strings.Repeat(" ", 64<<10))
			send := func() (*http.Response, string) {
				return r.do(client, post.method, "https://"+boundHost+post.path, post.body,
					"Authorization", "Bearer "+unlimitedPlaceholder, "Content-Type", slackJSON)
			}
			if answer, body := send(); answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codeChannelNotAllowed {
				t.Fatalf("the call limited while the proxy dialled answered %d %q; want 403 %s", answer.StatusCode, body, codeChannelNotAllowed)
			}
			if protocol == protocolHTTP1 {
				testwait.Receive(t, "the refused call's connection to end", ended)
				if got := read.Load(); got != 0 {
					t.Errorf("the service read %d bytes of the refused call; want none", got)
				}
			}

			limitTo(r, requests.ChannelLimit{})
			if answer, body := send(); answer.StatusCode != http.StatusOK {
				t.Fatalf("the next call answered %d %q; want 200", answer.StatusCode, body)
			}
			if got := calls.Load(); got != 1 {
				t.Errorf("the headers of %d calls arrived; want those of the second call alone", got)
			}
			if protocol == protocolHTTP1 && read.Load() == 0 {
				t.Error("the service read no byte of the call that went; want its count to see one")
			}
			// On one connection the refused call's headers would have come before the second call's.
			if dials := r.dials.Load(); protocol == protocolH2 && dials != 1 {
				t.Errorf("the proxy dialled %d times; want both calls on one connection", dials)
			}
		})
	}
}
