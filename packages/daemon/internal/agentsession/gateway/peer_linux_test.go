//go:build linux

package gateway

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type lookupFunc func(context.Context, string) (uuid.UUID, bool, error)

func (f lookupFunc) SessionForCgroup(ctx context.Context, path string) (uuid.UUID, bool, error) {
	return f(ctx, path)
}

func TestSocketAuthorityByCgroup(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "acp.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	var accepted unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &accepted); err != nil {
		t.Fatal(err)
	}
	session := uuid.New()
	tool, err := inspectUnixPeer(context.Background(), server.(*net.UnixConn), accepted, "/", lookupFunc(func(context.Context, string) (uuid.UUID, bool, error) {
		return session, true, nil
	}), false)
	if err != nil || !tool.IsTool || tool.Session != session || tool.UID != uint32(os.Getuid()) {
		t.Fatalf("registered session peer = %+v, %v", tool, err)
	}
	if _, err := inspectUnixPeer(context.Background(), server.(*net.UnixConn), accepted, "/", lookupFunc(func(context.Context, string) (uuid.UUID, bool, error) {
		return uuid.Nil, false, nil
	}), false); err == nil {
		t.Fatal("a process inside the service subtree with no registered session was accepted")
	}
	person, err := inspectUnixPeer(context.Background(), server.(*net.UnixConn), accepted, "/not-a-real-delegated-unit", lookupFunc(func(context.Context, string) (uuid.UUID, bool, error) {
		t.Fatal("outside peer reached the session lookup")
		return uuid.Nil, false, nil
	}), false)
	if err != nil || person.IsTool || person.UID != uint32(os.Getuid()) {
		t.Fatalf("outside peer = %+v, %v", person, err)
	}
	if _, err := inspectUnixPeer(context.Background(), server.(*net.UnixConn), unix.Timespec{}, "/", lookupFunc(func(context.Context, string) (uuid.UUID, bool, error) {
		return session, true, nil
	}), true); err == nil {
		t.Fatal("pidfd_open fallback accepted a process started after accept")
	}
}
