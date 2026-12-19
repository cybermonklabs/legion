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
	"github.com/sjawhar/envoy/internal/cipher/requests"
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
					if code != exitPending || !strings.Contains(stderr, rig.first.RequestID.String()+" to ") || !strings.Contains(stderr, joinedLine) ||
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
			if got := rig.requests(); len(got) != 1 || !rig.first.RequestID.Equal(got[0].ID) {
				t.Errorf("the sign-in's requests are %+v; want A's request %s alone", got, rig.first.RequestID)
			}
		})
	}
}

// TestAUseCommandAsksOnceBesideARequestItHasNoNoteOf: session A's note of its request is one
// session B's use command cannot take as said of its own source: the id alone, as an earlier
// release writes it; a note of another enrollment, as a sign-in's note of the enrollment before
// its last `agent-secrets login` is; or a note of another broker address, as one written before the
// broker moved is. So B's first use command asks, and the broker refuses it REQUEST_PENDING naming
// A's request. The command waits on that request and asks no more: with --wait 0s it exits 75
// naming it, and its next run, which reads the note it left, asks nothing.
func TestAUseCommandAsksOnceBesideARequestItHasNoNoteOf(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// note is what A's note holds instead of what A's command wrote, nil for the id alone.
		note func(pendingNote) *pendingNote
	}{
		{name: "the id alone", note: func(pendingNote) *pendingNote { return nil }},
		{name: "a note of another enrollment", note: func(n pendingNote) *pendingNote { n.Enrollment = "enr-before-the-last-login"; return &n }},
		{name: "a note of another broker address", note: func(n pendingNote) *pendingNote { n.Broker = strings.Repeat("0", 64); return &n }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPendingRig(t)
			rig.rewriteNote(row.note)
			before := rig.asks.Load()
			for run := 1; run <= 2; run++ {
				code, stdout, stderr := rig.as("session-b", useB("0s")...)
				if code != exitPending || !strings.Contains(stderr, rig.first.RequestID.String()+" to ") ||
					!strings.Contains(stderr, "which holds one or more of these secrets, is still waiting for approval; nothing was asked and nothing was run") {
					t.Fatalf("session B's use command, run %d: exit %d, stdout %q, stderr %q; want %d, waiting on A's request %s", run, code, stdout, stderr, exitPending, rig.first.RequestID)
				}
				if asked := rig.asks.Load() - before; asked != 1 {
					t.Fatalf("after session B's run %d its use commands asked the broker %d times; want once, refused over A's request", run, asked)
				}
			}
		})
	}
}

// rewriteNote replaces the note of session A's request with what edit makes of it, and with the
// request's id alone where edit answers nil.
func (r *pendingRig) rewriteNote(edit func(pendingNote) *pendingNote) {
	r.t.Helper()
	path := filepath.Join(r.renewalDir(), renewalPendingDir, r.first.RequestID.String())
	note, ok := readPendingNote(path)
	if !ok || !note.asked() {
		r.t.Fatalf("the note of session A's request reads %+v (%t); want what A asked for", note, ok)
	}
	var body []byte
	if edited := edit(note); edited != nil {
		var err error
		if body, err = json.Marshal(edited); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// TestAUseCommandAsksForItsOwnOnceTheRequestItWaitedBehindIsDecided: session B's use command waits
// behind session A's request, which A's note names by its id alone, and asks for its own only once
// A's request is decided, since it does not know what A asked for. Its own request, of another
// lifetime, then waits for its person, who approves it.
func TestAUseCommandAsksForItsOwnOnceTheRequestItWaitedBehindIsDecided(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	rig.rewriteNote(func(pendingNote) *pendingNote { return nil })
	before := rig.asks.Load()
	use := rig.startB("1m")
	use.says(t, "asks for them once it is decided")
	rig.broker.Decide(t, *rig.first.RecordID, true)
	rig.approveB(use)
	if asked := rig.asks.Load() - before; asked != 2 {
		t.Errorf("session B's use command asked the broker %d times; want twice: the ask refused over A's request, and its own once A's was decided", asked)
	}
}

// approveB approves session B's own request, the sign-in's second, once it waits for its person,
// and requires that B's use command then runs its child with the value.
func (r *pendingRig) approveB(use *waitingUse) {
	r.t.Helper()
	own := testwait.Until(r.t, "session B's own request to wait for its person", func() (requestRow, bool) {
		got := r.requests()
		return firstOr(got[min(1, len(got)):]), len(got) == 2 && got[1].State == "pending"
	})
	r.broker.Decide(r.t, own.RecordID, true)
	if code := use.end(r.t); code != 0 || strings.TrimSpace(use.stdout.String()) != strconv.Itoa(len(renewalSecretValue)) {
		r.t.Fatalf("session B's use command: exit %d, stdout %q, stderr %q; want the value once its own request was approved", code, use.stdout.String(), use.stderr.String())
	}
}

// TestAUseCommandAsksOnceWhenTheRequestItJoinedEndsUndecided: session B's use command joins
// session A's request, which then ends with nobody's decision: the broker's sweep expires it once
// its deadline has passed (a request past its deadline reads as pending until then), or A cancels
// it. B then asks once for its own request, which waits for its person, who approves it.
func TestAUseCommandAsksOnceWhenTheRequestItJoinedEndsUndecided(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(t *testing.T, rig *pendingRig)
	}{
		{name: "expired by the sweep", end: func(t *testing.T, rig *pendingRig) {
			if _, err := rig.broker.Store.Pool.Exec(rig.ctx, `update requests set pending_expires_at = now() - interval '1 second' where id = $1`, rig.first.RequestID.String()); err != nil {
				t.Fatal(err)
			}
			if expired, err := (&requests.Machine{Store: rig.broker.Store}).ExpirePending(rig.ctx, time.Now()); err != nil || expired != 1 {
				t.Fatalf("the broker's sweep expired %d requests (%v); want session A's", expired, err)
			}
		}},
		{name: "cancelled by its session", end: func(t *testing.T, rig *pendingRig) {
			if code, stdout, stderr := rig.as("session-a", "cancel", rig.first.RequestID.String()); code != 0 {
				t.Fatalf("session A cancelling its request: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPendingRig(t)
			before := rig.asks.Load()
			use := rig.startB("1m")
			use.says(t, joinedLine)
			row.end(t, rig)
			use.says(t, "asking for these secrets now")
			rig.approveB(use)
			if asked := rig.asks.Load() - before; asked != 1 {
				t.Errorf("session B's use command asked the broker %d times; want once, for its own request after A's ended", asked)
			}
		})
	}
}
