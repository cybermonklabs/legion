// packages/envoy/cmd/cipher/pending_join_linux_test.go
//
// Two sessions share a person's sign-in and enrollment. Each session's use commands join only its
// own notes. The tests run the built agent-secrets against the broker and Postgres. Linux-only:
// the sign-in rig finds the renewers its commands start through /proc.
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

// startUse starts session A's use command. The test's end kills it if still running.
func (r *pendingRig) startUse(wait string) *waitingUse {
	r.t.Helper()
	r.machine.env["OMP_SESSION_ID"] = "session-a"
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

// joinedLine is what a use command says when it joins its session's pending request.
const joinedLine = ", made earlier on this sign-in, already asks for these secrets, so this command waits on it and asks nothing again"

func TestTwoSessionsOnOneSignInUseOnlyTheirOwnPendingNotes(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	before := rig.asks.Load()
	code, stdout, stderr := rig.as("session-a", useB("0s")...)
	if code != exitPending || !strings.Contains(stderr, rig.first.RequestID+" to ") || !strings.Contains(stderr, joinedLine) || rig.asks.Load() != before {
		t.Fatalf("session A's use: exit %d, stdout %q, stderr %q; want A's request joined without another ask", code, stdout, stderr)
	}
	args := useB("0s")
	args[2] = "review the invoice"
	code, stdout, stderr = rig.as("session-b", args...)
	rows := rig.requests()
	if code != exitPending || len(rows) != 2 || rows[1].State != "pending" || strings.Contains(stderr, rig.first.RequestID) || rig.asks.Load() != before+1 {
		t.Fatalf("session B's use: exit %d, stdout %q, stderr %q, %d new asks, %d request rows; want one new ask and B's own pending request",
			code, stdout, stderr, rig.asks.Load()-before, len(rows))
	}
	code, stdout, stderr = rig.as("session-b", args...)
	if code != exitPending || !strings.Contains(stderr, rows[1].ID+" to ") || !strings.Contains(stderr, joinedLine) || rig.asks.Load() != before+1 {
		t.Fatalf("session B's second use: exit %d, stdout %q, stderr %q; want B's request joined without another ask", code, stdout, stderr)
	}
	code, stdout, stderr = rig.as("session-b", "self", "--json")
	var self SelfResult
	if err := json.Unmarshal([]byte(stdout), &self); code != 0 || err != nil || len(self.PendingRequests) != 2 ||
		self.PendingRequests[0].SessionID == nil || *self.PendingRequests[0].SessionID != "session-a" || self.PendingRequests[0].Reason != "read the invoices" ||
		self.PendingRequests[1].SessionID == nil || *self.PendingRequests[1].SessionID != "session-b" || self.PendingRequests[1].Reason != "review the invoice" {
		t.Fatalf("self --json: exit %d, stdout %q, stderr %q; want both requests with their sessions and reasons", code, stdout, stderr)
	}
	code, stdout, stderr = rig.as("session-b", "self")
	for _, want := range []string{
		"pending request: " + rows[0].ID + " (session session-a)\n  reason: read the invoices",
		"pending request: " + rows[1].ID + " (session session-b)\n  reason: review the invoice",
	} {
		if code != 0 || !strings.Contains(stdout, want) {
			t.Fatalf("self: exit %d, stdout %q, stderr %q; missing %q", code, stdout, stderr, want)
		}
	}
	code, stdout, stderr = rig.as("session-b", "cancel", rig.first.RequestID)
	if code == 0 || !strings.Contains(stderr, "NOT_YOURS") {
		t.Fatalf("session B cancelling A: exit %d, stdout %q, stderr %q; want NOT_YOURS", code, stdout, stderr)
	}
	code, stdout, stderr = rig.as("session-a", "cancel", rig.first.RequestID)
	rows = rig.requests()
	if code != 0 || len(rows) != 2 || rows[0].State != "cancelled" || rows[1].State != "pending" {
		t.Fatalf("session A cancelling A: exit %d, stdout %q, stderr %q, requests %+v; want only A's request cancelled", code, stdout, stderr, rows)
	}
}

// A command joins its own pending request even if it asks for another lifetime.
func TestAUseCommandOfASignInWaitsOnItsPendingRequestAndAsksNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// decide is the person's answer while the use command waits, nil for a --wait 0s row.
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
					code, stdout, stderr := rig.as("session-a", useB("0s")...)
					if code != exitPending || !strings.Contains(stderr, rig.first.RequestID+" to ") || !strings.Contains(stderr, joinedLine) ||
						!strings.Contains(stderr, "is still waiting for approval; nothing was run") || strings.Contains(stderr, "REQUEST_PENDING") {
						t.Fatalf("session A's use command: exit %d, stdout %q, stderr %q; want %d, waiting on A's request %s", code, stdout, stderr, exitPending, rig.first.RequestID)
					}
				}
			} else {
				use := rig.startUse("1m")
				use.says(t, joinedLine)
				rig.broker.Decide(t, *rig.first.RecordID, *row.decide)
				code := use.end(t)
				ran := strings.TrimSpace(use.stdout.String()) == strconv.Itoa(len(renewalSecretValue))
				if code != row.exit || ran != (row.exit == 0) {
					t.Fatalf("session A's use command: exit %d, stdout %q, stderr %q; want %d, child ran %t", code, use.stdout.String(), use.stderr.String(), row.exit, row.exit == 0)
				}
			}
			if asked := rig.asks.Load() - before; asked != 0 {
				t.Errorf("session A's use commands asked the broker %d times; want none", asked)
			}
			if got := rig.requests(); len(got) != 1 || got[0].ID != rig.first.RequestID {
				t.Errorf("the sign-in's requests are %+v; want A's request %s alone", got, rig.first.RequestID)
			}
		})
	}
}

// An unusable note cannot join its own session's request. The broker's same-session refusal
// lets the command wait behind it, and the next invocation uses the new blocking note.
func TestAUseCommandAsksOnceBesideARequestItHasNoNoteOf(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// note is what A's note holds instead of what A's command wrote, nil for the id alone.
		note func(pendingNote) *pendingNote
	}{
		{name: "the id alone", note: func(pendingNote) *pendingNote { return nil }},
		{name: "a note without a session id", note: func(n pendingNote) *pendingNote { n.SessionID = nil; return &n }},
		{name: "a note of another enrollment", note: func(n pendingNote) *pendingNote { n.Enrollment = "enr-before-the-last-login"; return &n }},
		{name: "a note of another broker address", note: func(n pendingNote) *pendingNote { n.Broker = strings.Repeat("0", 64); return &n }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPendingRig(t)
			rig.rewriteNote(row.note)
			before := rig.asks.Load()
			for run := 1; run <= 2; run++ {
				code, stdout, stderr := rig.as("session-a", useB("0s")...)
				if code != exitPending || !strings.Contains(stderr, rig.first.RequestID+" to ") ||
					!strings.Contains(stderr, "which holds one or more of these secrets, is still waiting for approval; nothing was asked and nothing was run") {
					t.Fatalf("session A's use command, run %d: exit %d, stdout %q, stderr %q; want %d, waiting behind its request %s", run, code, stdout, stderr, exitPending, rig.first.RequestID)
				}
				if asked := rig.asks.Load() - before; asked != 1 {
					t.Fatalf("after run %d the use commands asked the broker %d times; want once, refused over A's request", run, asked)
				}
			}
		})
	}
}

// rewriteNote replaces the note of session A's request with what edit makes of it, and with the
// request's id alone where edit answers nil.
func (r *pendingRig) rewriteNote(edit func(pendingNote) *pendingNote) {
	r.t.Helper()
	path := filepath.Join(r.renewalDir(), renewalPendingDir, r.first.RequestID)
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

// Without a usable note a command asks once its session's earlier overlapping request is decided.
func TestAUseCommandAsksForItsOwnOnceTheRequestItWaitedBehindIsDecided(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	rig.rewriteNote(func(pendingNote) *pendingNote { return nil })
	before := rig.asks.Load()
	use := rig.startUse("1m")
	use.says(t, "asks for them once it is decided")
	rig.broker.Decide(t, *rig.first.RecordID, true)
	rig.approveNext(use)
	if asked := rig.asks.Load() - before; asked != 2 {
		t.Errorf("the use command asked the broker %d times; want twice: the refused ask and a new one after the earlier decision", asked)
	}
}

// approveNext approves the new request and checks the command runs with its value.
func (r *pendingRig) approveNext(use *waitingUse) {
	r.t.Helper()
	own := testwait.Until(r.t, "the second request to wait for its person", func() (requestRow, bool) {
		got := r.requests()
		return firstOr(got[min(1, len(got)):]), len(got) == 2 && got[1].State == "pending"
	})
	r.broker.Decide(r.t, own.RecordID, true)
	if code := use.end(r.t); code != 0 || strings.TrimSpace(use.stdout.String()) != strconv.Itoa(len(renewalSecretValue)) {
		r.t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want the value once its new request was approved", code, use.stdout.String(), use.stderr.String())
	}
}

// A command joined to its session's request asks again if that request expires or is cancelled.
func TestAUseCommandAsksOnceWhenTheRequestItJoinedEndsUndecided(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(t *testing.T, rig *pendingRig)
	}{
		{name: "expired by the sweep", end: func(t *testing.T, rig *pendingRig) {
			if _, err := rig.broker.Store.Pool.Exec(rig.ctx, `update requests set pending_expires_at = now() - interval '1 second' where id = $1`, rig.first.RequestID); err != nil {
				t.Fatal(err)
			}
			if expired, err := (&requests.Machine{Store: rig.broker.Store}).ExpirePending(rig.ctx, time.Now()); err != nil || expired != 1 {
				t.Fatalf("the broker's sweep expired %d requests (%v); want session A's", expired, err)
			}
		}},
		{name: "cancelled by its session", end: func(t *testing.T, rig *pendingRig) {
			if code, stdout, stderr := rig.as("session-a", "cancel", rig.first.RequestID); code != 0 {
				t.Fatalf("session A cancelling its request: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPendingRig(t)
			before := rig.asks.Load()
			use := rig.startUse("1m")
			use.says(t, joinedLine)
			row.end(t, rig)
			use.says(t, "asking for these secrets now")
			rig.approveNext(use)
			if asked := rig.asks.Load() - before; asked != 1 {
				t.Errorf("the use command asked the broker %d times; want once, after the joined request ended", asked)
			}
		})
	}
}

func TestTheEnrollmentSessionTakesPrecedenceOverTheCLISession(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	if _, err := rig.broker.Store.Pool.Exec(rig.ctx, `update enrollments set session_id=$2 where id=$1`,
		rig.enrollmentID, "enrolled-session"); err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"", "different-omp-session"} {
		code, stdout, stderr := rig.as(session, "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", "10m", "--json")
		var answer RequestResult
		if err := json.Unmarshal([]byte(stdout), &answer); code != exitPending || err != nil || answer.RequestID != rig.first.RequestID {
			t.Fatalf("request with session %q: exit %d, stdout %q, stderr %q; want the enrollment's pending request", session, code, stdout, stderr)
		}
	}
	if code, stdout, stderr := rig.as("malformed session", "cancel", rig.first.RequestID); code != 0 {
		t.Fatalf("cancel using the enrolled session: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr := rig.as("", "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", "10m", "--json")
	var next RequestResult
	if err := json.Unmarshal([]byte(stdout), &next); code != exitPending || err != nil || next.RecordID == nil {
		t.Fatalf("replacement request: exit %d, stdout %q, stderr %q; want a new pending request", code, stdout, stderr)
	}
	rig.broker.Decide(t, *next.RecordID, true)
	grant, _, live := rig.grantOf(next.RequestID)
	if !live {
		t.Fatal("approval did not create a live grant")
	}
	code, stdout, stderr = rig.as("different-omp-session", "self")
	if code != 0 || !strings.Contains(stdout, "grant: "+grant) ||
		!strings.Contains(stdout, "  session: enrolled-session\n  reason: read the invoices") {
		t.Fatalf("self: exit %d, stdout %q, stderr %q; want the live grant with its session and reason", code, stdout, stderr)
	}
	if code, stdout, stderr := rig.as("malformed session", "revoke", grant); code != 0 {
		t.Fatalf("revoke using the enrolled session: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, _, live = rig.grantOf(next.RequestID); live {
		t.Fatal("the revoked grant is still live")
	}
}

func TestAnEnrollmentCapDoesNotWaitOnOrRewriteAnotherSessionsNote(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	note := filepath.Join(rig.renewalDir(), renewalPendingDir, rig.first.RequestID)
	before, err := os.ReadFile(note)
	if err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 16; i++ {
		code, stdout, stderr := rig.as("session-"+strconv.Itoa(i), "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", "10m")
		if code != exitPending {
			t.Fatalf("session %d: exit %d, stdout %q, stderr %q; want a pending request", i, code, stdout, stderr)
		}
	}
	code, stdout, stderr := rig.as("session-17", useB("0s")...)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "PENDING_REQUEST_LIMIT") || strings.Contains(stderr, "waiting for approval") {
		t.Fatalf("session 17: exit %d, stdout %q, stderr %q; want the cap refusal without joining or waiting", code, stdout, stderr)
	}
	after, err := os.ReadFile(note)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("session 17 changed session A's note: %v", err)
	}
}
