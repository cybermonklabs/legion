package control

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestCloseWaitsForTheServingGoroutineBeforeReleasingTheSocket(t *testing.T) {
	dir := testtmp.Dir(t, SocketName)
	path := filepath.Join(dir, SocketName)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	var opened sync.Once
	open := func() { opened.Do(func() { close(gate) }) }
	t.Cleanup(func() { _ = listener.Close(); open() })
	done := make(chan struct{})
	s := &Server{server: &http.Server{}, listener: listener, done: done}
	go func() { <-gate; _ = s.server.Serve(listener); close(done) }()
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "Close to remove the socket", func() bool {
		_, err := os.Lstat(path)
		return os.IsNotExist(err)
	})
	select {
	case err := <-closed:
		t.Fatalf("Close returned before Serve finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	open()
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	next, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = next.Close() }()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("replacement socket was removed: %v", err)
	}
}

type delayedCloseListener struct {
	*net.UnixListener
	accepting   chan struct{}
	secondClose chan struct{}
	release     chan struct{}
	once        sync.Once
}

func (l *delayedCloseListener) Accept() (net.Conn, error) {
	close(l.accepting)
	conn, err := l.UnixListener.Accept()
	<-l.release
	return conn, err
}

func (l *delayedCloseListener) Close() error {
	err := l.UnixListener.Close()
	l.once.Do(func() { close(l.secondClose) })
	return err
}

func TestCloseDoesNotReportAnAlreadyClosedListener(t *testing.T) {
	dir := testtmp.Dir(t, SocketName)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, SocketName), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &delayedCloseListener{UnixListener: listener, accepting: make(chan struct{}), secondClose: make(chan struct{}), release: make(chan struct{})}
	s := &Server{server: &http.Server{}, listener: listener, done: make(chan struct{})}
	go func() { defer close(s.done); _ = s.server.Serve(wrapped) }()
	<-wrapped.accepting
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	<-wrapped.secondClose
	close(wrapped.release)
	if err := <-closed; err != nil {
		t.Fatalf("close an already closed listener: %v", err)
	}
}
