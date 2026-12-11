package control

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

func TestStopRefusesAnIdentityThatDiffers(t *testing.T) {
	dir := testtmp.Dir(t, SocketName)
	identity := Identity{Project: "ONE", PID: os.Getpid(), ProcessStart: "start", StateDir: dir, Revision: "rev"}
	stopped := make(chan struct{}, 1)
	server, err := Listen(dir, identity, func() { stopped <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	for _, change := range []struct {
		name   string
		mutate func(*Identity)
	}{
		{"project", func(i *Identity) { i.Project = "TWO" }},
		{"pid", func(i *Identity) { i.PID++ }},
		{"start", func(i *Identity) { i.ProcessStart = "other" }},
		{"state directory", func(i *Identity) { i.StateDir = "/other" }},
		{"revision", func(i *Identity) { i.Revision = "other" }},
	} {
		bad := identity
		change.mutate(&bad)
		err = Stop(context.Background(), filepath.Join(dir, SocketName), bad)
		var mismatch *MismatchError
		if !errors.As(err, &mismatch) || mismatch.Want != bad || mismatch.Got != identity {
			t.Fatalf("%s mismatch: %v", change.name, err)
		}
		select {
		case <-stopped:
			t.Fatalf("%s mismatch stopped daemon", change.name)
		default:
		}
	}
	if err := Stop(context.Background(), filepath.Join(dir, SocketName), identity); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("matching stop did not reach server")
	}
}

func TestAStaleSocketOfACrashedDaemonIsReplacedOnlyUnderTheLock(t *testing.T) {
	dir := testtmp.Dir(t, SocketName)
	path := filepath.Join(dir, SocketName)
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	id := Identity{Project: "ONE", PID: os.Getpid(), StateDir: dir}
	server, err := Listen(dir, id, func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	got, err := Ask(context.Background(), path)
	if err != nil || got != id {
		t.Fatalf("identity = %#v, %v", got, err)
	}
}

func TestAPeerOfAnotherUIDIsRefused(t *testing.T) {
	dir := testtmp.Dir(t, SocketName)
	path := filepath.Join(dir, SocketName)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	guarded := checkedListener{UnixListener: listener, uid: uint32(os.Geteuid()) + 1}
	done := make(chan error, 1)
	go func() {
		conn, err := guarded.Accept()
		if conn != nil {
			_ = conn.Close()
		}
		done <- err
	}()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if _, err := client.Read(b[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("foreign peer read = %v, want closed connection", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("listener accepted the foreign peer")
	}
}

func TestAControlPathThatIsNotASocketIsNotRemoved(t *testing.T) {
	dir := testtmp.Dir(t, SocketName)
	path := filepath.Join(dir, SocketName)
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := Listen(dir, Identity{}, func() {}); err == nil {
		_ = s.Close()
		t.Fatal("a regular file was replaced")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
		t.Fatalf("file after refusal = %q, %v", data, err)
	}
}
