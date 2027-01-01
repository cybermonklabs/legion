//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func AsUser(login string) http.Header { return http.Header{"X-Dispatch-User": {login}} }

func WithBearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

func DialLive(t *testing.T, dialer *gws.Dialer, url string, header http.Header) (*gws.Conn, *http.Response, error) {
	t.Helper()
	if dialer.NetDial != nil && dialer.NetDialContext == nil {
		t.Fatalf("dialLive dials %s with a dialer whose connect takes no context (NetDial), which no cleanup can end; give it NetDialContext", url)
	}
	ctx, stop := context.WithCancel(context.Background())
	unbounded := *dialer
	unbounded.HandshakeTimeout = 0
	connect := (&net.Dialer{}).DialContext
	if dialer.NetDialContext != nil {
		connect = dialer.NetDialContext
	}
	var release func() bool
	unbounded.NetDial = nil
	unbounded.NetDialContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
		conn, err := connect(dialCtx, network, address)
		if err == nil {
			release = context.AfterFunc(ctx, func() { _ = conn.Close() })
		}
		return conn, err
	}
	type dialed struct {
		conn     *gws.Conn
		response *http.Response
		err      error
	}
	answered := make(chan dialed, 1)
	worked := make(chan struct{})
	var mu sync.Mutex
	abandoned := false
	go func() {
		defer close(worked)
		conn, response, err := unbounded.DialContext(ctx, url, header)
		if release != nil {
			release()
		}
		mu.Lock()
		defer mu.Unlock()
		if abandoned && conn != nil {
			_ = conn.Close()
			conn = nil
		}
		answered <- dialed{conn: conn, response: response, err: err}
	}()
	testcleanup.Add(t, func() {
		stop()
		mu.Lock()
		abandoned = true
		select {
		case got := <-answered:
			if got.conn != nil {
				_ = got.conn.Close()
			}
		default:
		}
		mu.Unlock()
		testwait.Receive(t, "the dial's goroutine to return once its context ended", worked)
	})
	got := testwait.Receive(t, "the server's answer to the upgrade of "+url, answered)
	return got.conn, got.response, got.err
}

type SocketArrival struct {
	Data  []byte
	Ended bool
	Err   error
}

func DecodeSocketFrameAs[T any](t *testing.T, data []byte) T {
	t.Helper()
	var frame T
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&frame); err != nil {
		t.Fatalf("decode %T from %.200s: %v", frame, data, err)
	}
	return frame
}

func MintAgentToken(t *testing.T, handler http.Handler) AgentTokenResponse {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "delivery-probe"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("mint an agent token: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[AgentTokenResponse](t, response)
}
