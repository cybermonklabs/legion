package main

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// silentPostgres listens on a loopback port in place of a Postgres server and answers nothing. It
// accepts one connection: accepted closes when it does, and hungUp once the client has closed that
// connection. The listener closes when the test ends.
func silentPostgres(t *testing.T) (url string, accepted, hungUp <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen in place of Postgres: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	accept, hangUp := make(chan struct{}), make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		close(accept)
		_, _ = io.Copy(io.Discard, conn)
		_ = conn.Close()
		close(hangUp)
	}()
	return "postgres://seed@" + listener.Addr().String() + "/dispatch?sslmode=disable", accept, hangUp
}

// startSeed starts the seed's binary on the database url names, in an empty environment, with its
// standard error written to stderr, and returns its process and the channel its exit comes on. It
// is killed and reaped when the test ends.
func startSeed(t *testing.T, url string, stderr io.Writer) (*os.Process, chan error) {
	t.Helper()
	cmd := exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed"}), "--database-url", url)
	cmd.Env, cmd.Stderr = []string{}, stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the seed: %v", err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		testwait.Returns(t, "the seed to be reaped", func() { <-waited })
	})
	return cmd.Process, waited
}

// A signal while the seed dials a Postgres server that never answers cancels the dial: the seed
// reports its failed open of the database and exits 1, as it does for any other failure.
func TestASignalWhileTheSeedDialsEndsItWithExitOne(t *testing.T) {
	t.Parallel()
	url, accepted, _ := silentPostgres(t)
	var stderr bytes.Buffer
	seed, waited := startSeed(t, url, &stderr)
	testwait.Receive(t, "the seed to dial Postgres", accepted)
	if err := seed.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal the seed: %v", err)
	}
	err := testwait.Receive(t, "the seed to end after the signal", waited)
	waited <- err // The cleanup also reaps a seed already reaped.
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.HasPrefix(stderr.String(), "dispatch-seed: open database: ") {
		t.Fatalf("the seed ended with %v and wrote %q; want exit 1 and its failed open of the database", err, stderr.String())
	}
}

// Once the first signal has cancelled the dial, a second ends the seed at once, by the signal's own
// action, rather than wait for it to report the cancelled dial. The seed's stderr is a pipe whose
// buffer is full (cmdtest.FullPipe), so the seed is held at that report, still running after the
// cancellation that hung the dial up, when the second signal comes.
func TestASecondSignalWhileTheSeedDialsEndsItAtOnce(t *testing.T) {
	t.Parallel()
	url, accepted, hungUp := silentPostgres(t)
	_, stderr := cmdtest.FullPipe(t)
	seed, waited := startSeed(t, url, stderr)
	testwait.Receive(t, "the seed to dial Postgres", accepted)
	if err := seed.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal the seed: %v", err)
	}
	testwait.Receive(t, "the first signal to cancel the seed's dial", hungUp)
	signalled := time.Now()
	if err := seed.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal the seed again: %v", err)
	}
	err := testwait.Receive(t, "the second signal to end the seed", waited)
	waited <- err // The cleanup also reaps a seed already reaped.
	took := time.Since(signalled)
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("after the second signal the seed ended with %v; want it ended by SIGTERM", err)
	}
	if status := exit.Sys().(syscall.WaitStatus); !status.Signaled() || status.Signal() != syscall.SIGTERM || took > time.Second {
		t.Fatalf("after the second signal the seed ended with %v after %s; want it ended by SIGTERM within 1s", err, took)
	}
}
