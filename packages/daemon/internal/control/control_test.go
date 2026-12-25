package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
	info, err := os.Stat(filepath.Join(dir, SocketName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("socket mode = %04o, want 0600", info.Mode().Perm())
	}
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

func TestStopEndpointChecksTheIdentityAgain(t *testing.T) {
	dir := testtmp.Dir(t, SocketName)
	id := Identity{Project: "ONE", PID: os.Getpid(), ProcessStart: "start", StateDir: dir, Revision: "rev"}
	stopped := make(chan struct{}, 1)
	server, err := Listen(dir, id, func() { stopped <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	path := filepath.Join(dir, SocketName)
	post := func(want Identity) int {
		t.Helper()
		body, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client(path).Post("http://unix/v1/stop", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}
	for _, mutate := range []func(*Identity){
		func(i *Identity) { i.Project = "TWO" },
		func(i *Identity) { i.PID++ },
		func(i *Identity) { i.ProcessStart = "other" },
		func(i *Identity) { i.StateDir = "/other" },
		func(i *Identity) { i.Revision = "other" },
	} {
		bad := id
		mutate(&bad)
		if code := post(bad); code != http.StatusConflict {
			t.Fatalf("mismatched identity %#v: HTTP %d", bad, code)
		}
		select {
		case <-stopped:
			t.Fatal("mismatched request stopped server")
		default:
		}
	}
	if code := post(id); code != http.StatusAccepted {
		t.Fatalf("matching identity: HTTP %d", code)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("matching stop not delivered")
	}
}

func TestControlSocketPathBound(t *testing.T) {
	root := testtmp.Dir(t, strings.Repeat("x", 60)+"/"+SocketName)
	limit := testtmp.MaxSocketPath
	padding := limit - len(filepath.Join(root, SocketName)) - 1
	if padding <= 0 {
		t.Fatalf("temporary root %s leaves no padding", root)
	}
	dir := filepath.Join(root, strings.Repeat("x", padding))
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if got := len(filepath.Join(dir, SocketName)); got != limit {
		t.Fatalf("path length = %d, want %d", got, limit)
	}
	server, err := Listen(dir, Identity{}, func() {})
	if err != nil {
		t.Fatalf("maximum-length path: %v", err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Listen(dir+"x", Identity{}, func() {})
	if err == nil || !strings.Contains(err.Error(), fmt.Sprint(limit)) {
		t.Fatalf("over-limit path: %v", err)
	}
}

func TestListenRejectsAPeerOutsideTheOwnerUID(t *testing.T) {
	dir := testtmp.Dir(t, SocketName)
	server, err := listenWithUID(dir, Identity{}, func() {}, uint32(os.Geteuid())+1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	if _, err := Ask(context.Background(), filepath.Join(dir, SocketName)); !errors.Is(err, ErrNotAnswering) {
		t.Fatalf("foreign peer: %v", err)
	}
}

func TestReportDowngradeCannotReopenDuringTheVerifiedStop(t *testing.T) {
	t.Parallel()
	dir := testtmp.Dir(t, SocketName)
	socket := filepath.Join(dir, SocketName)
	id := Identity{Project: "ONE", PID: os.Getpid(), StateDir: dir}
	stopped := make(chan struct{})
	server, err := Listen(dir, id, func() { close(stopped) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	entered, verified := make(chan struct{}), make(chan struct{})
	reopened := make(chan struct{}, 1)
	server.SetReportDowngrade(func(ctx context.Context) error {
		close(entered)
		select {
		case <-verified:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, func(context.Context) error {
		reopened <- struct{}{}
		return nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	restart := make(chan error, 1)
	go func() { restart <- StopForDowngrade(ctx, socket, id) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the stop never reached preparation")
	}
	if err := CancelDowngrade(ctx, socket, id); err == nil {
		t.Fatal("the daemon reopened admission during drain verification")
	}
	close(verified)
	if err := <-restart; err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("the verified drain did not initiate shutdown")
	}
	if err := CancelDowngrade(ctx, socket, id); err == nil {
		t.Fatal("the daemon reopened admission after initiating downgrade shutdown")
	}
	if len(reopened) != 0 {
		t.Fatal("a refused cancellation reached the report admission callback")
	}
}
