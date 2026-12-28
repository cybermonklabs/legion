package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func upgradedPair(t *testing.T) (served, client *gws.Conn) {
	t.Helper()
	upgraded := make(chan *gws.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		upgraded <- conn
	}))
	testcleanup.Add(t, server.Close)
	client, response, err := dialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial the test server: %v", err)
	}
	_ = response.Body.Close()
	testcleanup.Add(t, func() { _ = client.Close() })
	served = testwait.Receive(t, "the server's end of the upgraded connection", upgraded)
	testcleanup.Add(t, func() { _ = served.Close() })
	return served, client
}

func TestARenewedLiveSocketReadDeadlineLiftsTheOneItsTimerApplied(t *testing.T) {
	t.Parallel()
	served, client := upgradedPair(t)
	deadlines := clocktest.New(time.Now())
	socket := newLiveSocket(t.Context(), served, nil, deadlines)
	testcleanup.Add(t, socket.stopReadDeadline)

	const wait = time.Second
	socket.awaitPong(wait)
	deadlines.Advance(wait)
	socket.awaitPong(wait)

	if err := client.WriteMessage(gws.TextMessage, []byte("after the renewal")); err != nil {
		t.Fatalf("the client's write: %v", err)
	}
	type read struct {
		data []byte
		err  error
	}
	reads := make(chan read, 1)
	go func() {
		_, data, err := served.ReadMessage()
		reads <- read{data, err}
	}()
	got := testwait.Receive(t, "the server's read after the renewal", reads)
	if got.err != nil {
		t.Fatalf("the read after the renewed deadline failed (%v): the renewal left the deadline its timer had set on the connection, so a page that answered in time was cut off", got.err)
	}
	if string(got.data) != "after the renewal" {
		t.Fatalf("the read after the renewal got %q, want the client's message", got.data)
	}
}

func TestASocketWhoseAccessCannotBeReadClosesForARetry(t *testing.T) {
	t.Parallel()
	served := &server{}
	expired, end := context.WithCancelCause(context.Background())
	end(errCredentialExpired)
	for name, write := range map[string]func(*liveSocket, context.Context) bool{
		"an agent's frame": func(socket *liveSocket, ctx context.Context) bool {
			return socket.writeUnreadAgentFrame(ctx, queuedAgentFrame{server: served})
		},
		"a delivery frame": func(socket *liveSocket, ctx context.Context) bool {
			return socket.writeUnreadDeliveryFrame(ctx, queuedDeliveryFrame{hub: &deliveryHub{server: served}})
		},
	} {
		for _, tc := range []struct {
			name string
			ctx  context.Context
			code int
		}{
			{"while its credential stands", context.Background(), gws.CloseTryAgainLater},
			{"after its credential expired", expired, contracts.LiveSocketMaxAgeClose},
		} {
			t.Run(name+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				conn, client := upgradedPair(t)
				socket := newLiveSocket(tc.ctx, conn, nil, clocktest.New(time.Now()))
				testcleanup.Add(t, socket.stopReadDeadline)
				if write(socket, tc.ctx) {
					t.Error("the writer goes on after a frame whose access it could not read, want it to end")
				}
				if _, _, err := client.ReadMessage(); !gws.IsCloseError(err, tc.code) {
					t.Errorf("the page reads %v, want the close code %d", err, tc.code)
				}
			})
		}
	}
}
