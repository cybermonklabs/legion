package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const lifecycleFixtureEvent = `{"event":"turn-started"}` + "\n"

func codexLifecycleFixture(t *testing.T, script string, stderr io.Writer) (io.WriteCloser, string, error) {
	t.Helper()
	dir := t.TempDir()
	entry := filepath.Join(dir, "lifecycle.sh")
	if err := os.WriteFile(entry, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	bun := filepath.Join(dir, "bun")
	if err := os.WriteFile(bun, []byte(`#!/bin/sh
[ "$1" = "--no-env-file" ] && [ "$2" = "--config=/dev/null" ] || exit 2
shift 2
exec /bin/sh "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(dir, "consumed")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	cfg, err := codexBridgeConfig([]string{seen, "app-server"}, []string{
		"LEGION_CODEX_ROLE_ENTRY=" + entry, "LEGION_CODEX_BUN=" + bun,
	}, stderr)
	if err != nil {
		t.Fatal(err)
	}
	input, err := cfg.Lifecycle(ctx, nil)
	if input != nil {
		t.Cleanup(func() { _ = input.Close() })
	}
	return input, seen, err
}

func TestCodexLifecycleRefusesStartupWithoutReadiness(t *testing.T) {
	input, _, err := codexLifecycleFixture(t, "exit 0\n", io.Discard)
	if input != nil || !errors.Is(err, io.EOF) {
		t.Fatalf("lifecycle startup = %v, %v, want EOF after a clean exit before readiness", input, err)
	}
}

func TestCodexLifecycleRequiresAckForOneConsumedEvent(t *testing.T) {
	input, seen, err := codexLifecycleFixture(t, `printf 'ready\n'
IFS= read -r event || exit 1
printf '%s\n' "$event" > "$2"
while IFS= read -r event; do :; done
`, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	role, ok := input.(*codexRoleInput)
	if !ok {
		t.Fatalf("the lifecycle input is a %T, want the Codex role input", input)
	}
	if role.receiptTimeout != codexLifecycleReceiptTimeout {
		t.Fatalf("the lifecycle waits %s for a receipt, want codexLifecycleReceiptTimeout, %s", role.receiptTimeout, codexLifecycleReceiptTimeout)
	}
	// The wiring check above holds production's bound; the missed receipt
	// needs only a shorter one. It differs from Write's 2 s write deadline, so
	// a receipt read bounded by that deadline fails the deadline check below.
	role.receiptTimeout = 3 * time.Second
	// Write must derive its receipt deadline from that field. Observe the
	// deadline it asks for and when it asks; production still sets the read
	// deadline itself. A watchdog ends any receipt read still pending well past
	// the configured bound, so a Write that keeps the 30 s constant, sets no
	// deadline, clears it, or bypasses awaitReceipt fails here instead of
	// waiting out its own deadline. The receipt deadline, not the watchdog, has
	// to end the read.
	type receiptDue struct{ due, at time.Time }
	dues := make(chan receiptDue, 1)
	role.sawReceiptDue = func(due time.Time) {
		select {
		case dues <- receiptDue{due: due, at: time.Now()}:
		default:
		}
	}
	output, watchdogAt := role.output, role.receiptTimeout+10*time.Second
	start := time.Now()
	watchdog := time.AfterFunc(watchdogAt, func() { _ = output.SetReadDeadline(time.Now()) })
	n, err := io.WriteString(input, lifecycleFixtureEvent)
	elapsed := time.Since(start)
	// Stop reports false once the timer has expired, so this holds whether or
	// not the watchdog's goroutine has run yet; the elapsed time catches a
	// Write that ran as long while the runtime had not yet fired the timer.
	if !watchdog.Stop() || elapsed >= watchdogAt {
		t.Fatalf("the unacknowledged lifecycle event's write returned after %s, at or past %s, the configured receipt bound, %s, and a margin: the receipt deadline did not end it (Write returned %d bytes, %v)",
			elapsed, watchdogAt, role.receiptTimeout, n, err)
	}
	if n != len(lifecycleFixtureEvent) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("unacknowledged lifecycle event wrote %d bytes and returned %v, want a receipt deadline", n, err)
	}
	select {
	case got := <-dues:
		// Write reads its clock after start and before it asks for the
		// deadline, so a deadline receiptTimeout after Write began lies in
		// [start+receiptTimeout, got.at+receiptTimeout].
		if got.due.Before(start.Add(role.receiptTimeout)) || got.due.After(got.at.Add(role.receiptTimeout)) {
			t.Fatalf("the lifecycle write waits for its receipt until %s after the write, asked for at %s, want receiptTimeout, %s, after Write began",
				got.due.Sub(start), got.at.Sub(start), role.receiptTimeout)
		}
	default:
		t.Fatal("the lifecycle write asked for no receipt deadline, want one bounded by receiptTimeout")
	}
	if got, err := os.ReadFile(seen); string(got) != lifecycleFixtureEvent || err != nil {
		t.Fatalf("the child consumed %q, %v, want the event before it missed the receipt deadline", got, err)
	}
}

func TestCodexLifecycleAcceptsAckAndObservesExit(t *testing.T) {
	input, seen, err := codexLifecycleFixture(t, `printf 'ready\n'
IFS= read -r event || exit 1
printf '%s\n' "$event" > "$2"
printf 'handled\n'
`, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := io.WriteString(input, lifecycleFixtureEvent); n != len(lifecycleFixtureEvent) || err != nil {
		t.Fatalf("acknowledged lifecycle event wrote %d bytes and returned %v", n, err)
	}
	if got, err := os.ReadFile(seen); string(got) != lifecycleFixtureEvent || err != nil {
		t.Fatalf("the child consumed %q, %v, want the event before it sent its receipt", got, err)
	}
	process, ok := input.(interface{ Done() <-chan struct{} })
	if !ok {
		t.Fatal("the lifecycle input cannot report process exit")
	}
	select {
	case <-process.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the recording lifecycle fixture failed to exit")
	}
}

func TestCodexLifecycleErrorOutputReachesTheBridges(t *testing.T) {
	const cause = "legion: the role program stopped: a fixture cause\n"
	var stderr syncBuffer
	input, _, err := codexLifecycleFixture(t, `printf 'ready\n'
IFS= read -r event || exit 1
printf '`+strings.TrimSuffix(cause, "\n")+`\n' >&2
exit 1
`, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(input, lifecycleFixtureEvent); !errors.Is(err, io.EOF) {
		t.Fatalf("the event that ended the role program returned %v, want EOF", err)
	}
	if err := input.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if got := stderr.String(); got != cause {
		t.Fatalf("the bridge's error output holds %q, want %q", got, cause)
	}
}

func TestCodexBridgeReportsItsOwnStopWhenCodexEndsFirst(t *testing.T) {
	// Not parallel: each case changes the working directory, and signal.Notify the signals, of the whole process.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	for _, tc := range []struct {
		name, status string
		stopped      bool
	}{
		{name: "stopped", stopped: true, status: "exit status 143"},
		{name: "not stopped", status: "exit status 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			const codex = `trap 'echo interrupted > said; read -r _ < release; exit 0' INT
echo "$2" > said
ticks=0
while [ "$ticks" -lt 3000 ]; do sleep 0.01; ticks=$((ticks+1)); done
`
			if err := os.WriteFile("app-server", []byte(codex), 0o600); err != nil {
				t.Fatal(err)
			}
			pipes := map[string]*os.File{}
			for _, name := range []string{"said", "release"} {
				if err := syscall.Mkfifo(name, 0o600); err != nil {
					t.Fatal(err)
				}
				pipe, err := os.OpenFile(name, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = pipe.Close() })
				if err := pipe.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
					t.Fatal(err)
				}
				pipes[name] = pipe
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var diagnostic bytes.Buffer
			cmd := newCodexBridgeCommand(io.Discard, &diagnostic)
			cmd.SetArgs([]string{"--", "/bin/sh", "app-server"})
			done := make(chan error, 1)
			go func() { done <- cmd.ExecuteContext(ctx) }()

			said := bufio.NewReader(pipes["said"])
			remote, err := said.ReadString('\n')
			if err != nil {
				t.Fatalf("the stand-in for Codex did not start: %v", err)
			}
			listener, err := net.Listen("unix", strings.TrimPrefix(strings.TrimSpace(remote), "unix://"))
			if err != nil {
				t.Fatal(err)
			}
			refusing := &http.Server{Handler: http.NotFoundHandler()}
			t.Cleanup(func() { _ = refusing.Close() })
			go func() { _ = refusing.Serve(listener) }()

			asked := time.Now()
			if got, err := said.ReadString('\n'); got != "interrupted\n" || err != nil {
				t.Fatalf("the bridge did not end Codex after the refused connection: %q, %v", got, err)
			}
			if tc.stopped {
				stop()
			}
			held := time.Since(asked)
			if _, err := io.WriteString(pipes["release"], "\n"); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil || err.Error() != tc.status {
				t.Fatalf("the bridge returned %v, want %s; it kills the stand-in 3s after its interrupt, and the test let it go after at most %v: %s",
					err, tc.status, held, &diagnostic)
			}
			if reported := strings.Contains(diagnostic.String(), "refused the Unix socket handshake"); reported == tc.stopped {
				t.Fatalf("the bridge reported a failure of Codex: %v, want %v: %s", reported, !tc.stopped, &diagnostic)
			}
		})
	}
}
