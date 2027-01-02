package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type ownerCaptureLog struct {
	Log
	mu    sync.Mutex
	users map[uuid.UUID]string
}

func (l *ownerCaptureLog) CreateWithOpts(ctx context.Context, actor event.Actor, spec sessionlog.SessionSpec, opts sessionlog.CreateOpts) (uuid.UUID, error) {
	sid, err := l.Log.CreateWithOpts(ctx, actor, spec, opts)
	if err == nil {
		l.mu.Lock()
		l.users[sid] = opts.ToolUser
		l.mu.Unlock()
	}
	return sid, err
}

func TestTokenCallerToolUserFollowsToken(t *testing.T) {
	t.Parallel()
	var capture *ownerCaptureLog
	opts := Options{Agent: "default", Executor: "local", RequireToolUser: true, ToolUsers: map[string]bool{"alice": true, "bob": true}}
	r := newRigWith(t, opts, sessionlog.Config{}, func(_ *rig, log Log) Log {
		capture = &ownerCaptureLog{Log: log, users: map[uuid.UUID]string{}}
		return capture
	})
	actor := event.Service("registrar")
	addr := r.listen([]access.Caller{{Actor: actor, Token: []byte("token-one"), ToolUser: "alice"}, {Actor: actor, Token: []byte("token-two"), ToolUser: "bob"}})
	for _, tc := range []struct{ token, want string }{{"token-one", "alice"}, {"token-two", "bob"}} {
		c := r.dial(addr)
		c.token = tc.token
		c.initialize()
		spoofed := acp.NewSessionRequest{Cwd: "/work", McpServers: []acp.McpServer{}}
		if err := spoofed.Meta.Set(legionacp.Namespace+"/toolUser", "mallory"); err != nil {
			t.Fatal(err)
		}
		// The connection's token names its tool user, so a request that names one at all is refused.
		if _, err := c.conn.NewSession(c.ctx, spoofed); err == nil {
			t.Fatalf("token %q created a session naming its own tool user", tc.token)
		}
		result, err := c.conn.NewSession(c.ctx, acp.NewSessionRequest{Cwd: "/work", McpServers: []acp.McpServer{}})
		if err != nil {
			t.Fatal(err)
		}
		capture.mu.Lock()
		got := capture.users[uuid.MustParse(string(result.SessionId))]
		capture.mu.Unlock()
		if got != tc.want {
			t.Errorf("token %q created session for %q; want %q", tc.token, got, tc.want)
		}
	}
}

func TestAuthenticatedTokensBindToolUser(t *testing.T) {
	t.Parallel()
	actor := event.Service("registrar")
	callers := []tokenCaller{
		{actor: actor, digest: sha256.Sum256([]byte("first")), toolUser: "alice"},
		{actor: actor, digest: sha256.Sum256([]byte("second")), toolUser: "bob"},
	}
	for _, tc := range []struct{ token, want string }{{"first", "alice"}, {"second", "bob"}} {
		c := newConn(context.Background(), &Gateway{}, callers, event.Actor{})
		request := acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken}
		if err := request.Meta.Set(legionacp.KeyToken, tc.token); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Authenticate(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		if c.actor != actor || c.toolUser != tc.want {
			t.Errorf("token %q authenticated as %s with user %q; want %s with %q", tc.token, c.actor, c.toolUser, actor, tc.want)
		}
		c.close()
	}
}

type refuseCreateLog struct{ Log }

func (refuseCreateLog) CreateWithOpts(context.Context, event.Actor, sessionlog.SessionSpec, sessionlog.CreateOpts) (uuid.UUID, error) {
	return uuid.Nil, errors.New("create reached the log")
}

func TestClientToolUserOverrideRefused(t *testing.T) {
	t.Parallel()
	g := &Gateway{log: refuseCreateLog{}, opts: Options{RequireToolUser: true, ToolUsers: map[string]bool{"alice": true}}}
	c := newConn(context.Background(), g, nil, event.Person("owner@example.com"))
	c.toolUser = "alice"
	defer c.close()
	request := acp.NewSessionRequest{Cwd: "/work", McpServers: []acp.McpServer{}}
	if err := request.Meta.Set(legionacp.Namespace+"/toolUser", "mallory"); err != nil {
		t.Fatal(err)
	}
	_, err := c.NewSession(context.Background(), request)
	if _, data := errorData(t, err); data.Code != legionacp.ErrInvalidParams {
		t.Fatalf("client-selected tool user returned %v; want invalid_params", err)
	}
}
