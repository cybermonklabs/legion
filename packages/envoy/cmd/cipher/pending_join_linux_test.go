// packages/envoy/cmd/cipher/pending_join_linux_test.go
//
// Two agent sessions that sign as one person's sign-in on one machine, through the built
// agent-secrets against the real broker (ciphertest.NewRig: real handlers, real Postgres). Both
// sign with the sign-in's one key, so the broker holds one enrollment for them. The broker answers
// an ask with a live grant of the same names, target and lifetime first; else it joins the ask to a
// pending request of the same names, target and lifetime; else, while a pending request holds one
// of the ask's names, it refuses the ask REQUEST_PENDING naming that request. The use command asks
// first and goes on from that answer, so a live grant serves it before any pending request, and it
// waits as on its own only on a request of its own lifetime. It skips without
// BROKER_TEST_DATABASE_URL, as every rig test does. Linux-only: the sign-in rig finds the renewers
// its commands start through /proc.
package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"os/exec"
	"slices"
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

// firstTTL is the lifetime session A's request asks for, and otherTTL another lifetime.
const firstTTL, otherTTL = "10m", "20m"

// pendingRig is a sign-in's rig whose broker counts the asks it takes (POST /v1/requests) and
// records the grant of each release (POST /v1/grants/{id}/values), and in which session A's
// request for the human-tier TEST_SECRET, of firstTTL, waits for its person.
type pendingRig struct {
	*renewalRig
	asks     *atomic.Int32
	mu       sync.Mutex
	released []string
	first    RequestResult
}

func newPendingRig(t *testing.T) *pendingRig {
	t.Helper()
	asks := &atomic.Int32{}
	r := &pendingRig{asks: asks}
	r.renewalRig = newRenewalRig(t, time.Hour, ciphertest.WithObserver(func(call *http.Request) {
		if call.Method != http.MethodPost {
			return
		}
		if call.URL.Path == "/v1/requests" {
			asks.Add(1)
		}
		if grant, ok := strings.CutPrefix(call.URL.Path, "/v1/grants/"); ok && strings.HasSuffix(grant, "/values") {
			r.mu.Lock()
			r.released = append(r.released, strings.TrimSuffix(grant, "/values"))
			r.mu.Unlock()
		}
	}))
	code, stdout, stderr := r.as("session-a", "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", firstTTL, "--json")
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

// useTestSecret is a use command for TEST_SECRET for the lifetime and with the wait given; its
// child prints the length of the value it got.
func useTestSecret(ttl, wait string) []string {
	return []string{"TEST_SECRET", "--reason", "read the invoices", "--ttl", ttl, "--wait", wait, "--", "sh", "-c", "echo ${#TEST_SECRET}"}
}

// ranWithTheValue reports whether a use command's child printed the length of TEST_SECRET's value.
func ranWithTheValue(stdout string) bool {
	return strings.TrimSpace(stdout) == strconv.Itoa(len(renewalSecretValue))
}

// The lines a use command says about a request it did not make: joinedLine where the broker joined
// it to that request, behindLine and stillBehindLine where it waits behind it.
const (
	joinedLine      = ", made earlier under this broker identity, asks for the same secrets, --target and --ttl, so the broker joined this command to it"
	behindLine      = "this command asks for its own once it is decided"
	stillBehindLine = ", which holds one or more of these secrets, is still waiting for approval; no new request was made and nothing was run"
)

// TestAUseCommandIsServedByItsLiveGrantBeforeAnotherLifetimesPendingRequest: session A holds a
// live grant of its lifetime when session B's use command, for another lifetime, leaves a request
// of its own waiting for its person. A's next use command for its lifetime runs its child on A's
// live grant, on its one ask, and leaves B's request as it was: B's request is no request of A's,
// and its wait is no wait of A's.
func TestAUseCommandIsServedByItsLiveGrantBeforeAnotherLifetimesPendingRequest(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	rig.broker.Decide(t, *rig.first.RecordID, true)
	grant, _, live := rig.grantOf(rig.first.RequestID)
	if !live {
		t.Fatalf("session A's approved grant %q is not live", grant)
	}
	code, stdout, stderr := rig.as("session-b", useTestSecret(otherTTL, "0s")...)
	got := rig.requests()
	other := firstOr(got[min(1, len(got)):])
	if code != exitPending || stdout != "" || len(got) != 2 || other.State != "pending" || !strings.Contains(stderr, other.ID+" to ") {
		t.Fatalf("session B's use command for another lifetime: exit %d, stdout %q, stderr %q, requests %+v; want %d, its own request pending", code, stdout, stderr, got, exitPending)
	}
	before := rig.asks.Load()
	code, stdout, stderr = rig.as("session-a", useTestSecret(firstTTL, "0s")...)
	if code != 0 || !ranWithTheValue(stdout) || strings.Contains(stderr, other.ID) {
		t.Fatalf("session A's use command beside B's pending request %s: exit %d, stdout %q, stderr %q; want its child run on its live grant %s, with no word of B's request", other.ID, code, stdout, stderr, grant)
	}
	if asked := rig.asks.Load() - before; asked != 1 {
		t.Errorf("session A's use command asked the broker %d times; want once, answered by its live grant", asked)
	}
	if now, _, stillLive := rig.grantOf(rig.first.RequestID); now != grant || !stillLive {
		t.Errorf("session A's grant is %q, live %t; want %s, still live", now, stillLive, grant)
	}
	if got := rig.requests(); len(got) != 2 || got[1].ID != other.ID || got[1].State != "pending" {
		t.Errorf("the sign-in's requests are %+v; want B's request %s still pending beside A's", got, other.ID)
	}
}

// TestAUseCommandJoinsAPendingRequestOfItsLifetime: while session A's request waits for its person
// and no grant is live, session B's use command for A's names, target and lifetime asks once, and
// the broker joins it to A's request. With --wait 0s it exits 75 naming A's request, each time it
// runs; while it waits, the person's approval runs its child with the value, and a denial exits
// 77. The enrollment holds A's request alone.
func TestAUseCommandJoinsAPendingRequestOfItsLifetime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// decide is the person's answer to A's request while B waits, nil for a --wait 0s row.
		decide *bool
		exit   int
		asks   int32
	}{
		{name: "--wait 0s, twice", exit: exitPending, asks: 2},
		{name: "approved while it waits", decide: new(true), exit: 0, asks: 1},
		{name: "denied while it waits", decide: new(false), exit: exitDenied, asks: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPendingRig(t)
			before := rig.asks.Load()
			if row.decide == nil {
				for range 2 {
					code, stdout, stderr := rig.as("session-b", useTestSecret(firstTTL, "0s")...)
					if code != exitPending || stdout != "" || !strings.Contains(stderr, rig.first.RequestID+" to ") || !strings.Contains(stderr, joinedLine) ||
						!strings.Contains(stderr, "is still waiting for approval; nothing was run") || strings.Contains(stderr, "REQUEST_PENDING") {
						t.Fatalf("session B's use command: exit %d, stdout %q, stderr %q; want %d, joined to A's request %s", code, stdout, stderr, exitPending, rig.first.RequestID)
					}
				}
			} else {
				b := rig.startB(firstTTL, "1m")
				b.says(t, joinedLine)
				rig.broker.Decide(t, *rig.first.RecordID, *row.decide)
				code := b.end(t)
				if out := b.stdout.String(); code != row.exit || (row.exit == 0 && !ranWithTheValue(out)) || (row.exit != 0 && out != "") {
					t.Fatalf("session B's use command: exit %d, stdout %q, stderr %q; want %d, child ran %t", code, b.stdout.String(), b.stderr.String(), row.exit, row.exit == 0)
				}
			}
			if asked := rig.asks.Load() - before; asked != row.asks {
				t.Errorf("session B's use commands asked the broker %d times; want %d, once a run", asked, row.asks)
			}
			if got := rig.requests(); len(got) != 1 || got[0].ID != rig.first.RequestID {
				t.Errorf("the sign-in's requests are %+v; want A's request %s alone", got, rig.first.RequestID)
			}
		})
	}
}

// TestAUseCommandOfAnotherLifetimeWaitsBehindAPendingRequestAndAsksForItsOwn: while session A's
// request waits for its person, session B's use command for another lifetime is not joined to it.
// The broker refuses B's ask REQUEST_PENDING naming A's request, and B waits for that request's
// decision, asking nothing more meanwhile: with --wait 0s it exits 75 naming A's request, each
// time on one refused ask, and makes no request. Once A's request is approved, B asks for its own,
// of its own lifetime, and runs its child only once a person approves that one: A's grant never
// runs B's command.
func TestAUseCommandOfAnotherLifetimeWaitsBehindAPendingRequestAndAsksForItsOwn(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	before := rig.asks.Load()
	for run := int32(1); run <= 2; run++ {
		code, stdout, stderr := rig.as("session-b", useTestSecret(otherTTL, "0s")...)
		if code != exitPending || stdout != "" || !strings.Contains(stderr, rig.first.RequestID+" to ") || !strings.Contains(stderr, stillBehindLine) || strings.Contains(stderr, joinedLine) ||
			strings.Contains(stderr, "(REQUEST_PENDING)") {
			t.Fatalf("session B's use command for another lifetime, run %d: exit %d, stdout %q, stderr %q; want %d, waiting behind A's request %s, not joined to it", run, code, stdout, stderr, exitPending, rig.first.RequestID)
		}
		if asked := rig.asks.Load() - before; asked != run {
			t.Fatalf("after session B's run %d its use commands asked the broker %d times; want %d, one refused ask a run", run, asked, run)
		}
	}
	if got := rig.requests(); len(got) != 1 || got[0].ID != rig.first.RequestID {
		t.Fatalf("the sign-in's requests are %+v; want A's request %s alone", got, rig.first.RequestID)
	}
	before = rig.asks.Load()
	b := rig.startB(otherTTL, "1m")
	b.says(t, behindLine)
	rig.broker.Decide(t, *rig.first.RecordID, true)
	rig.approveB(b, otherTTL)
	if asked := rig.asks.Load() - before; asked != 2 {
		t.Errorf("session B's use command asked the broker %d times; want twice: the ask refused over A's request, and its own once A's was decided", asked)
	}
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

// startB starts session B's use command for the lifetime and with the wait given; the test's end
// kills one still running.
func (r *pendingRig) startB(ttl, wait string) *waitingUse {
	r.t.Helper()
	r.machine.env["OMP_SESSION_ID"] = "session-b"
	use := &waitingUse{cmd: r.machine.command(useTestSecret(ttl, wait)...), ended: make(chan struct{})}
	use.cmd.Stdout, use.cmd.Stderr = &use.stdout, &use.stderr
	if err := use.cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	go func() { _ = use.cmd.Wait(); close(use.ended) }()
	cmd, ended := use.cmd, use.ended
	r.t.Cleanup(func() { _ = cmd.Process.Kill(); <-ended })
	return use
}

// exited reports whether the command has exited; once it has, its output is whole, since Wait
// returns only once the copying goroutines have ended.
func (u *waitingUse) exited() bool {
	select {
	case <-u.ended:
		return true
	default:
		return false
	}
}

// says waits until the command's stderr carries want, and fails at once, with its exit status and
// output, where it exits without saying it.
func (u *waitingUse) says(t *testing.T, want string) {
	t.Helper()
	said := testwait.Until(t, "session B's use command to say "+strconv.Quote(want)+" or exit", func() (string, bool) {
		exited := u.exited()
		said := u.stderr.String()
		return said, exited || strings.Contains(said, want)
	})
	if !strings.Contains(said, want) {
		t.Fatalf("session B's use command exited %d without saying %q: stdout %q, stderr %q", u.cmd.ProcessState.ExitCode(), want, u.stdout.String(), said)
	}
}

// end waits for the command to exit, and answers its status.
func (u *waitingUse) end(t *testing.T) int {
	t.Helper()
	testwait.Until(t, "session B's use command to exit", func() (struct{}, bool) { return struct{}{}, u.exited() })
	return u.cmd.ProcessState.ExitCode()
}

// approveB approves session B's own request, the sign-in's second, once it waits for its person,
// and requires that it asked for ttl and that B's use command then runs its child on that
// request's grant alone. It fails at once, with B's exit status and output, where B exits first.
func (r *pendingRig) approveB(use *waitingUse, ttl string) {
	r.t.Helper()
	own := testwait.Until(r.t, "session B's own request to wait for its person, or B's use command to exit", func() (requestRow, bool) {
		exited := use.exited()
		got := r.requests()
		return firstOr(got[min(1, len(got)):]), exited || len(got) == 2 && got[1].State == "pending"
	})
	if use.exited() {
		r.t.Fatalf("session B's use command exited %d before its own request waited for its person (%+v): stdout %q, stderr %q", use.cmd.ProcessState.ExitCode(), own, use.stdout.String(), use.stderr.String())
	}
	want, err := time.ParseDuration(ttl)
	if err != nil {
		r.t.Fatal(err)
	}
	var lifetime sql.NullInt64
	if err := r.broker.Store.Pool.QueryRow(r.ctx, `select lifetime_seconds from requests where id = $1`, own.ID).Scan(&lifetime); err != nil {
		r.t.Fatal(err)
	}
	if !lifetime.Valid || lifetime.Int64 != int64(want/time.Second) {
		r.t.Fatalf("session B's own request %s asks for a lifetime of %+v seconds; want %d, its --ttl %s", own.ID, lifetime, int64(want/time.Second), ttl)
	}
	r.broker.Decide(r.t, own.RecordID, true)
	if code := use.end(r.t); code != 0 || !ranWithTheValue(use.stdout.String()) {
		r.t.Fatalf("session B's use command: exit %d, stdout %q, stderr %q; want the value once its own request was approved", code, use.stdout.String(), use.stderr.String())
	}
	grant, _, _ := r.grantOf(own.ID)
	r.mu.Lock()
	released := slices.Clone(r.released)
	r.mu.Unlock()
	if len(released) == 0 || slices.ContainsFunc(released, func(id string) bool { return id != grant }) {
		r.t.Fatalf("the sign-in's commands released grants %q; want session B's own grant %s alone", released, grant)
	}
}

// TestAUseCommandAsksOnceWhenTheRequestItJoinedEndsUndecided: session B's use command is joined to
// session A's request of its lifetime, which then ends with nobody's decision: the broker's sweep
// expires it once its deadline has passed (a request past its deadline reads as pending until
// then), or A cancels it. B then asks once for its own request, which waits for its person, who
// approves it.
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
			b := rig.startB(firstTTL, "1m")
			b.says(t, joinedLine)
			row.end(t, rig)
			b.says(t, "asking for these secrets now")
			rig.approveB(b, firstTTL)
			if asked := rig.asks.Load() - before; asked != 2 {
				t.Errorf("session B's use command asked the broker %d times; want twice: the ask joined to A's request, and its own after A's ended", asked)
			}
		})
	}
}
