//go:build linux

package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// createRecord remembers who the log was asked to create a session for.
type createRecord struct {
	Log
	creators chan sessionlog.CreateOpts
	actors   chan event.Actor
}

func (l *createRecord) CreateWithOpts(ctx context.Context, creator event.Actor, s sessionlog.SessionSpec, opts sessionlog.CreateOpts) (uuid.UUID, error) {
	select {
	case l.actors <- creator:
		l.creators <- opts
	default:
	}
	return l.Log.CreateWithOpts(ctx, creator, s, opts)
}

func peerRig(t *testing.T, peers map[uint32]PeerUser) (*rig, *createRecord, net.Addr) {
	t.Helper()
	record := &createRecord{creators: make(chan sessionlog.CreateOpts, 1), actors: make(chan event.Actor, 1)}
	opts := Options{
		Agent: "default", Executor: "local", Version: "test",
		RequireToolUser: true,
		ToolUsers:       map[string]bool{"alice": true},
		PeerUsers:       peers,
		PeerSessions:    lookupFunc(func(context.Context, string) (uuid.UUID, bool, error) { return uuid.Nil, false, nil }),
		PeerCgroupRoot:  "/legion.slice/this-test-has-no-session",
	}
	r := newRigWith(t, opts, sessionlog.Config{}, func(_ *rig, log Log) Log {
		record.Log = log
		return record
	})
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "acp.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		defer ln.Close()
		_ = r.g.Serve(r.ctx, ln, nil)
	}()
	return r, record, ln.Addr()
}

func TestAUnixPeerActsAsTheUserItsUIDIsMappedTo(t *testing.T) {
	t.Parallel()
	me := uint32(os.Getuid())
	r, record, addr := peerRig(t, map[uint32]PeerUser{me: {Name: "alice", Actor: event.Person(testOwner)}})
	c := r.dial(addr)
	c.initialize()
	if _, err := c.conn.NewSession(c.ctx, acp.NewSessionRequest{Cwd: "/work", McpServers: []acp.McpServer{}}); err != nil {
		t.Fatalf("the mapped peer could not create a session: %v", err)
	}
	actor, opts := <-record.actors, <-record.creators
	if actor != event.Person(testOwner) || opts.ToolUser != "alice" {
		t.Fatalf("the session was created for %s as %q; want %s as %q", actor, opts.ToolUser, event.Person(testOwner), "alice")
	}
}

func TestAnUnmappedUnixPeerIsNotAdmitted(t *testing.T) {
	t.Parallel()
	me := uint32(os.Getuid())
	r, _, addr := peerRig(t, map[uint32]PeerUser{me + 1: {Name: "alice", Actor: event.Person(testOwner)}})
	nc, err := (&net.Dialer{}).DialContext(r.ctx, addr.Network(), addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	if err := nc.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// A read that times out proves nothing: the test waits for the end of the connection itself.
	if n, err := nc.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("the unmapped peer read %d bytes and got %v; want the connection closed", n, err)
	}
}

func TestAListenerWithNoIdentityIsRefused(t *testing.T) {
	t.Parallel()
	if err := (&Gateway{}).Serve(t.Context(), &countingListener{}, []access.Caller{}); err == nil {
		t.Fatal("a listener with neither callers nor peer users was served")
	}
}
