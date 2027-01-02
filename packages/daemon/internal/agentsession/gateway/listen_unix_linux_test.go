//go:build linux

package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"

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
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(t.TempDir(), "acp.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		defer ln.Close()
		_ = r.g.ServeUnix(r.ctx, ln)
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
		t.Fatal("a token listener with no callers was served")
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(t.TempDir(), "acp.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := (&Gateway{opts: Options{Logger: slog.Default()}}).ServeUnix(t.Context(), ln); err == nil {
		t.Fatal("a local socket with no peer users was served")
	}
}

// The bound a connection is judged by is read in the same attempt as the accept4 that took it:
// after any wait, and before the call.
func TestTheBoundIsReadRightBeforeTheAcceptThatTakesTheConnection(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "acp.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a, err := newUnixAcceptor(ln)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	var (
		mu      sync.Mutex
		calls   []string
		reads   int64
		accepts int
	)
	waiting := make(chan struct{})
	a.now = func() (unix.Timespec, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		calls = append(calls, "clock")
		return unix.Timespec{Sec: reads}, nil
	}
	inner := a.accept
	a.accept = func(fd int) (int, error) {
		nfd, err := inner(fd)
		mu.Lock()
		calls = append(calls, "accept")
		accepts++
		first := accepts == 1
		mu.Unlock()
		if first {
			if !errors.Is(err, unix.EAGAIN) {
				t.Errorf("the first accept4 returned %d, %v; want EAGAIN before any connection", nfd, err)
			}
			close(waiting)
		}
		return nfd, err
	}
	type result struct {
		conn  *net.UnixConn
		bound unix.Timespec
		err   error
	}
	done := make(chan result, 1)
	go func() {
		conn, bound, err := a.next()
		done <- result{conn, bound, err}
	}()
	select {
	case <-waiting:
	case <-time.After(10 * time.Second):
		t.Fatal("the acceptor never called accept4")
	}
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var got result
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the acceptor never took the connection")
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	defer got.conn.Close()
	mu.Lock()
	defer mu.Unlock()
	for i := 0; i < len(calls); i += 2 {
		if calls[i] != "clock" || i+1 >= len(calls) || calls[i+1] != "accept" {
			t.Fatalf("calls = %v; want the clock read before each accept4", calls)
		}
	}
	if len(calls) < 4 || got.bound.Sec != reads {
		t.Fatalf("bound %d after calls %v; want the clock read of the attempt that took the connection (%d)", got.bound.Sec, calls, reads)
	}
}
