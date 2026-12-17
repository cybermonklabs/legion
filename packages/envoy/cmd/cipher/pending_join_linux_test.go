// packages/envoy/cmd/cipher/pending_join_linux_test.go
//
// Two agent sessions that sign as one person's sign-in on one machine, through the built
// agent-secrets against the real broker (ciphertest.NewRig: real handlers, real Postgres). Both
// sign with the sign-in's one key, so the broker holds one enrollment for them, and it keeps one
// pending request for each name of an enrollment: while session A's request waits for its person,
// it refuses session B's ask for the same secret for another lifetime REQUEST_PENDING. Session B's
// use command waits on A's request rather than ask. It skips without BROKER_TEST_DATABASE_URL, as
// every rig test does. Linux-only: the sign-in rig finds the renewers its commands start through
// /proc.
package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pendingRig is a sign-in's rig whose broker counts the asks it takes (POST /v1/requests), and in
// which session A's request for the human-tier TEST_SECRET, of ten minutes, waits for its person.
type pendingRig struct {
	*renewalRig
	asks  *atomic.Int32
	first RequestResult
}

func newPendingRig(t *testing.T) *pendingRig {
	t.Helper()
	asks := &atomic.Int32{}
	r := &pendingRig{asks: asks}
	r.renewalRig = newRenewalRig(t, time.Hour, ciphertest.WithObserver(func(call *http.Request) {
		if call.Method == http.MethodPost && call.URL.Path == "/v1/requests" {
			asks.Add(1)
		}
	}))
	code, stdout, stderr := r.as("session-a", "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", "10m", "--json")
	if code != exitPending {
		t.Fatalf("session A's request: exit %d, stdout %q, stderr %q; want %d", code, stdout, stderr, exitPending)
	}
	if err := json.Unmarshal([]byte(stdout), &r.first); err != nil || r.first.RecordID == nil {
		t.Fatalf("session A's request --json printed %q (%v); want the pending request with its record", stdout, err)
	}
	return r
}

// as runs the binary with args as session.
func (r *pendingRig) as(session string, args ...string) (int, string, string) {
	r.t.Helper()
	r.machine.env["OMP_SESSION_ID"] = session
	return r.machine.run(args...)
}

// useB is session B's use command for TEST_SECRET, for twenty minutes, with the wait given; its
// child prints the length of the value it got.
func useB(wait string) []string {
	return []string{"TEST_SECRET", "--reason", "read the invoices", "--ttl", "20m", "--wait", wait, "--", "sh", "-c", "echo ${#TEST_SECRET}"}
}

// lockedBuffer is a command's output, which its copying goroutine writes while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.String()
}

// waitingUse is session B's use command started, and not yet waited for.
type waitingUse struct {
	cmd            *exec.Cmd
	stdout, stderr lockedBuffer
	ended          chan struct{}
}

// startB starts session B's use command with the wait given; the test's end kills one still
// running.
func (r *pendingRig) startB(wait string) *waitingUse {
	r.t.Helper()
	r.machine.env["OMP_SESSION_ID"] = "session-b"
	use := &waitingUse{cmd: r.machine.command(useB(wait)...), ended: make(chan struct{})}
	use.cmd.Stdout, use.cmd.Stderr = &use.stdout, &use.stderr
	if err := use.cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	go func() { _ = use.cmd.Wait(); close(use.ended) }()
	cmd, ended := use.cmd, use.ended
	r.t.Cleanup(func() { _ = cmd.Process.Kill(); <-ended })
	return use
}

// says waits until the command's stderr carries want.
func (u *waitingUse) says(t *testing.T, want string) {
	t.Helper()
	testwait.Until(t, "session B's use command to say "+strconv.Quote(want), func() (string, bool) {
		said := u.stderr.String()
		return said, strings.Contains(said, want)
	})
}

// end waits for the command to exit, and answers its status.
func (u *waitingUse) end(t *testing.T) int {
	t.Helper()
	testwait.Until(t, "session B's use command to exit", func() (struct{}, bool) {
		select {
		case <-u.ended:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	return u.cmd.ProcessState.ExitCode()
}

// joinedLine is what session B's use command says when it waits on session A's request.
const joinedLine = ", made earlier on this sign-in, already asks for these secrets, so this command waits on it and asks nothing again"

// TestAUseCommandOfASignInWaitsOnItsPendingRequestAndAsksNothing: while session A's request for
// TEST_SECRET waits for its person, session B's use command for it, for another lifetime, asks the
// broker nothing: it finds A's request in the note A's command left, and waits on it. With --wait
// 0s it exits 75 naming A's request, each time it runs; while it waits, its person's approval runs
// its command with the value, and a denial exits 77. The enrollment holds A's request alone.
func TestAUseCommandOfASignInWaitsOnItsPendingRequestAndAsksNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// decide is the person's answer to A's request while B waits, nil for a --wait 0s row.
		decide *bool
		exit   int
	}{
		{name: "--wait 0s, twice", exit: exitPending},
		{name: "approved while it waits", decide: new(true), exit: 0},
		{name: "denied while it waits", decide: new(false), exit: exitDenied},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPendingRig(t)
			before := rig.asks.Load()
			if row.decide == nil {
				for range 2 {
					code, stdout, stderr := rig.as("session-b", useB("0s")...)
					if code != exitPending || !strings.Contains(stderr, rig.first.RequestID+" to ") || !strings.Contains(stderr, joinedLine) ||
						!strings.Contains(stderr, "is still waiting for approval; nothing was run") || strings.Contains(stderr, "REQUEST_PENDING") {
						t.Fatalf("session B's use command: exit %d, stdout %q, stderr %q; want %d, waiting on A's request %s", code, stdout, stderr, exitPending, rig.first.RequestID)
					}
				}
			} else {
				use := rig.startB("1m")
				use.says(t, joinedLine)
				rig.broker.Decide(t, *rig.first.RecordID, *row.decide)
				code := use.end(t)
				ran := strings.TrimSpace(use.stdout.String()) == strconv.Itoa(len(renewalSecretValue))
				if code != row.exit || ran != (row.exit == 0) {
					t.Fatalf("session B's use command: exit %d, stdout %q, stderr %q; want %d, child ran %t", code, use.stdout.String(), use.stderr.String(), row.exit, row.exit == 0)
				}
			}
			if asked := rig.asks.Load() - before; asked != 0 {
				t.Errorf("session B's use commands asked the broker %d times; want none", asked)
			}
			if got := rig.requests(); len(got) != 1 || got[0].ID != rig.first.RequestID {
				t.Errorf("the sign-in's requests are %+v; want A's request %s alone", got, rig.first.RequestID)
			}
		})
	}
}

// TestAUseCommandAsksOnceBesideARequestItHasNoNoteOf: session A's request was left by a release
// that noted its id alone, so session B's first use command asks, and the broker refuses it
// REQUEST_PENDING naming A's request. The command waits on that request and asks no more: with
// --wait 0s it exits 75 naming it, and its next run asks nothing. A run that waits longer asks for
// its own only once A's request is decided, since it does not know what A asked for, and its own
// request, of another lifetime, then waits for its person, who approves it.
func TestAUseCommandAsksOnceBesideARequestItHasNoNoteOf(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	if err := os.WriteFile(filepath.Join(rig.renewalDir(), "pending", rig.first.RequestID), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := rig.asks.Load()
	for run := 1; run <= 2; run++ {
		code, stdout, stderr := rig.as("session-b", useB("0s")...)
		if code != exitPending || !strings.Contains(stderr, rig.first.RequestID+" to ") ||
			!strings.Contains(stderr, "which holds one or more of these secrets, is still waiting for approval; nothing was asked and nothing was run") {
			t.Fatalf("session B's use command, run %d: exit %d, stdout %q, stderr %q; want %d, waiting on A's request %s", run, code, stdout, stderr, exitPending, rig.first.RequestID)
		}
		if asked := rig.asks.Load() - before; asked != 1 {
			t.Fatalf("after session B's run %d its use commands asked the broker %d times; want once, refused over A's request", run, asked)
		}
	}

	use := rig.startB("1m")
	use.says(t, "asks for them once it is decided")
	rig.broker.Decide(t, *rig.first.RecordID, true)
	own := testwait.Until(t, "session B's own request to wait for its person", func() (requestRow, bool) {
		got := rig.requests()
		return firstOr(got[min(1, len(got)):]), len(got) == 2 && got[1].State == "pending"
	})
	rig.broker.Decide(t, own.RecordID, true)
	if code := use.end(t); code != 0 || strings.TrimSpace(use.stdout.String()) != strconv.Itoa(len(renewalSecretValue)) {
		t.Fatalf("session B's use command: exit %d, stdout %q, stderr %q; want the value once its own request was approved", code, use.stdout.String(), use.stderr.String())
	}
	if asked := rig.asks.Load() - before; asked != 2 {
		t.Errorf("session B's use commands asked the broker %d times; want twice: the ask refused over A's request, and its own once A's was decided", asked)
	}
}
