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
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// firstTTL is the lifetime session A's request asks for, and otherTTL another lifetime.
const firstTTL, otherTTL = "10m", "20m"

// pendingRig is a sign-in's rig whose broker counts the asks it takes (POST /v1/requests) and
// records the grant of each release (POST /v1/grants/{id}/values), and in which session A's
// request for a human-tier secret, of firstTTL, waits for its person: TEST_SECRET, unless the rig
// was made for another (newPendingRigOf).
type pendingRig struct {
	*renewalRig
	asks     *atomic.Int32
	mu       sync.Mutex
	released []string
	first    RequestResult
}

func newPendingRig(t *testing.T) *pendingRig {
	t.Helper()
	return newPendingRigOf(t, "TEST_SECRET", nil)
}

// newPendingRigOf is newPendingRig for session A's request of secret, with the broker's options
// given, and setup run on the rig before A asks.
func newPendingRigOf(t *testing.T, secret string, setup func(*renewalRig), options ...ciphertest.Option) *pendingRig {
	t.Helper()
	asks := &atomic.Int32{}
	r := &pendingRig{asks: asks}
	r.renewalRig = newRenewalRig(t, time.Hour, append(options, ciphertest.WithObserver(func(call *http.Request) {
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
	}))...)
	if setup != nil {
		setup(r.renewalRig)
	}
	code, stdout, stderr := r.as("session-a", "request", secret, "--reason", "read the invoices", "--ttl", firstTTL, "--json")
	if code != exitPending {
		t.Fatalf("session A's request: exit %d, stdout %q, stderr %q; want %d", code, stdout, stderr, exitPending)
	}
	if err := json.Unmarshal([]byte(stdout), &r.first); err != nil || r.first.RecordID == nil {
		t.Fatalf("session A's request --json printed %q (%v); want the pending request with its record", stdout, err)
	}
	return r
}

// releasedGrants is the grant of each release the broker took, in order.
func (r *pendingRig) releasedGrants() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.released)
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
// decision, asking nothing more meanwhile. With --wait 0s, run 21 times in a row as a session
// that must not block reruns it, each run asks the broker once, exits 75 naming A's request and
// makes no request: no run holds back its ask. Once A's request is approved, B asks for its own,
// of its own lifetime, and runs its child only once a person approves that one: A's grant never
// runs B's command.
func TestAUseCommandOfAnotherLifetimeWaitsBehindAPendingRequestAndAsksForItsOwn(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	before := rig.asks.Load()
	for run := int32(1); run <= 21; run++ {
		code, stdout, stderr := rig.as("session-b", useTestSecret(otherTTL, "0s")...)
		if code != exitPending || stdout != "" || !strings.Contains(stderr, rig.first.RequestID+" to ") || !strings.Contains(stderr, stillBehindLine) || strings.Contains(stderr, joinedLine) ||
			strings.Contains(stderr, "(REQUEST_PENDING)") {
			t.Fatalf("session B's use command for another lifetime, run %d: exit %d, stdout %q, stderr %q; want %d, waiting behind A's request %s, not joined to it", run, code, stdout, stderr, exitPending, rig.first.RequestID)
		}
		if asked := rig.asks.Load() - before; asked != run {
			t.Fatalf("after session B's run %d its use commands asked the broker %d times; want %d, one ask a run", run, asked, run)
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

// TestALiveGrantThatAppearsAfterARefusalServesTheNextRun: session B's use command for another
// lifetime is refused over session A's pending request and exits 75. Then A's request is approved,
// and session C's own request for B's names and lifetime is approved too, so a grant of exactly
// B's ask is live. B's very next run, at once, asks the broker once and runs its child on C's
// grant: nothing an earlier refusal left on the machine holds it back.
func TestALiveGrantThatAppearsAfterARefusalServesTheNextRun(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	if code, stdout, stderr := rig.as("session-b", useTestSecret(otherTTL, "0s")...); code != exitPending || !strings.Contains(stderr, stillBehindLine) {
		t.Fatalf("session B's first use command: exit %d, stdout %q, stderr %q; want %d, refused over A's request %s", code, stdout, stderr, exitPending, rig.first.RequestID)
	}
	rig.broker.Decide(t, *rig.first.RecordID, true)
	code, stdout, stderr := rig.as("session-c", "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", otherTTL, "--json")
	var own RequestResult
	if code != exitPending || json.Unmarshal([]byte(stdout), &own) != nil || own.RecordID == nil {
		t.Fatalf("session C's request for B's lifetime: exit %d, stdout %q, stderr %q; want %d, pending with its record", code, stdout, stderr, exitPending)
	}
	rig.broker.Decide(t, *own.RecordID, true)
	grant, _, live := rig.grantOf(own.RequestID)
	if !live {
		t.Fatalf("session C's approved grant %q is not live", grant)
	}
	before := rig.asks.Load()
	code, stdout, stderr = rig.as("session-b", useTestSecret(otherTTL, "0s")...)
	if code != 0 || !ranWithTheValue(stdout) {
		t.Fatalf("session B's next use command beside the live grant %s of its exact ask: exit %d, stdout %q, stderr %q; want its child run on that grant", grant, code, stdout, stderr)
	}
	if asked := rig.asks.Load() - before; asked != 1 {
		t.Errorf("session B's next use command asked the broker %d times; want once, answered by the live grant", asked)
	}
	if released := rig.releasedGrants(); len(released) == 0 || released[len(released)-1] != grant {
		t.Errorf("the sign-in's commands released grants %q; want the last to be the live grant %s of B's ask", released, grant)
	}
}

// TestAnAskIsSentWhileARefusalRecordNamesAPendingRequest: session A holds a live grant of its
// lifetime, session B's request for another lifetime waits for its person, and the machine's state
// holds the record an earlier agent-secrets kept after a REQUEST_PENDING refusal of A's exact ask
// over B's request, its wait an hour off (the fixture writes it, in that client's format). A's next
// use command with --wait 0s still asks the broker once and runs its child on A's live grant: no
// state on the machine holds back an ask, even while the request it names is pending. A client
// that waited out such a record would exit 75 without asking.
func TestAnAskIsSentWhileARefusalRecordNamesAPendingRequest(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	rig.broker.Decide(t, *rig.first.RecordID, true)
	grant, _, live := rig.grantOf(rig.first.RequestID)
	if !live {
		t.Fatalf("session A's approved grant %q is not live", grant)
	}
	code, stdout, stderr := rig.as("session-b", "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", otherTTL, "--json")
	var blocker RequestResult
	if code != exitPending || json.Unmarshal([]byte(stdout), &blocker) != nil || blocker.RecordID == nil {
		t.Fatalf("session B's request for another lifetime: exit %d, stdout %q, stderr %q; want %d, pending with its record", code, stdout, stderr, exitPending)
	}
	writeRefusalRecord(t, rig, "session-a", firstTTL, blocker.RequestID)
	before := rig.asks.Load()
	code, stdout, stderr = rig.as("session-a", useTestSecret(firstTTL, "0s")...)
	if code != 0 || !ranWithTheValue(stdout) {
		t.Fatalf("session A's use command beside its live grant %s and a refusal record naming B's pending request %s: exit %d, stdout %q, stderr %q; want its child run on its grant", grant, blocker.RequestID, code, stdout, stderr)
	}
	if asked := rig.asks.Load() - before; asked != 1 {
		t.Errorf("session A's use command asked the broker %d times; want once", asked)
	}
	if released := rig.releasedGrants(); len(released) == 0 || released[len(released)-1] != grant {
		t.Errorf("the sign-in's commands released grants %q; want the last to be A's grant %s", released, grant)
	}
	if got := rig.requests(); len(got) != 2 || got[1].ID != blocker.RequestID || got[1].State != "pending" {
		t.Errorf("the sign-in's requests are %+v; want B's request %s still pending", got, blocker.RequestID)
	}
}

// writeRefusalRecord writes, in the rig's state directory, the record the agent-secrets of
// cybermonklabs/legion 3f95cc2d kept after a REQUEST_PENDING refusal of session's ask for
// TEST_SECRET under ttl over request: ${XDG_STATE_HOME}/agent-secrets/backoff/<key>, where key is
// the SHA-256 of the broker's address, the session, the sorted names, the sorted locations (none)
// and the --ttl seconds, and the record's wait ends an hour from now.
func writeRefusalRecord(t *testing.T, rig *pendingRig, session, ttl, request string) {
	t.Helper()
	lifetime, err := time.ParseDuration(ttl)
	if err != nil {
		t.Fatal(err)
	}
	ask, err := json.Marshal([]any{rig.broker.URL, session, []string{"TEST_SECRET"}, []string(nil), strconv.Itoa(int(lifetime / time.Second))})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(ask)
	record, err := json.Marshal(map[string]any{"request": request, "delay": int64(8 * time.Second), "next": time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(rig.machine.env["XDG_STATE_HOME"], "agent-secrets", "backoff")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, hex.EncodeToString(sum[:])), record, 0o600); err != nil {
		t.Fatal(err)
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

// startB starts session B's use command for TEST_SECRET for the lifetime and with the wait given.
func (r *pendingRig) startB(ttl, wait string) *waitingUse {
	r.t.Helper()
	return r.start("session-b", useTestSecret(ttl, wait)...)
}

// start starts the binary with args as session; the test's end kills one still running.
func (r *pendingRig) start(session string, args ...string) *waitingUse {
	r.t.Helper()
	r.machine.env["OMP_SESSION_ID"] = session
	use := &waitingUse{cmd: r.machine.command(args...), ended: make(chan struct{})}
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

// heldGitHub is a stand-in GitHub for one App installed on acme. It counts the installation
// tokens it mints, and while hold is set it holds each mint until free is called, saying so on
// entered. The test's end frees any mint still held before the server closes, which waits for it.
type heldGitHub struct {
	server  *httptest.Server
	tokens  atomic.Int32
	hold    atomic.Bool
	entered chan struct{}
	release chan struct{}
	freed   sync.Once
}

// free lets every held mint, and every later one, go on.
func (g *heldGitHub) free() {
	g.hold.Store(false)
	g.freed.Do(func() { close(g.release) })
}

func newHeldGitHub(t *testing.T) *heldGitHub {
	t.Helper()
	g := &heldGitHub{entered: make(chan struct{}, 16), release: make(chan struct{})}
	held := map[string]string{"contents": "write", "metadata": "read", "pull_requests": "write"}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 7, "account": map[string]string{"login": "acme"}, "permissions": held}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			g.tokens.Add(1)
			if g.hold.Load() {
				g.entered <- struct{}{}
				<-g.release
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": "ghs-stand-in", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				"permissions": map[string]string{"metadata": "read"}, "repository_selection": "all",
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(g.server.Close)
	t.Cleanup(g.free)
	return g
}

// newAppPendingRig is a pendingRig whose broker serves the human-tier GitHub App profile APP_KEY
// through g, and in which session A's request for APP_KEY, of firstTTL, waits for its person.
func newAppPendingRig(t *testing.T, g *heldGitHub) *pendingRig {
	t.Helper()
	return newPendingRigOf(t, "APP_KEY", func(rig *renewalRig) {
		_, appKey := githubtest.Key(t)
		value, err := json.Marshal(map[string]string{"app_id": "123456", "private_key": appKey})
		if err != nil {
			t.Fatal(err)
		}
		rig.broker.Secrets.Put(policytest.TypeSecret("APP_KEY", rig.broker.Operator, policy.TierHuman, policy.TypeGitHubApp, string(value)))
		if status, body := rig.broker.Reread(t, "APP_KEY"); status != http.StatusOK {
			t.Fatalf("reread APP_KEY = %d %s", status, body)
		}
	},
		ciphertest.WithProfiles(policytest.ProfilesFile(policytest.AppProfile("APP_KEY"))),
		ciphertest.WithMinters(map[string]requests.Minter{policy.TypeGitHubApp: secrets.GitHubApp{Base: g.server.URL, HTTP: g.server.Client()}.Mint}),
	)
}

// TestAnIdenticalAskBesideAPendingRequestRunsOnItsGrant: session A's request for the GitHub App
// profile APP_KEY, of firstTTL, waits for its person, and session B's use command asks for the
// same while the person decides, the shape in which an approval landing mid-ask once left the
// person a second request for the same thing. B's ask is joined to A's request without a check at
// GitHub, since A's request already waits for the person; the approval runs B's command on A's
// grant, and the sign-in holds A's request alone. The broker's own interleavings of that approval
// and the ask are pinned in the requests package (TestAnApprovalWaitsForTheNamesLockOfItsRequest,
// TestAnIdenticalAskGetsTheGrantAnApprovalMadeBeforeItsLocks).
func TestAnIdenticalAskBesideAPendingRequestRunsOnItsGrant(t *testing.T) {
	t.Parallel()
	g := newHeldGitHub(t)
	rig := newAppPendingRig(t, g)
	before := g.tokens.Load()
	g.hold.Store(true)
	b := rig.start("session-b", "APP_KEY", "--reason", "read the invoices", "--ttl", firstTTL, "--wait", "1m", "--", "sh", "-c", "echo ran")
	checked := testwait.Until(t, "session B's use command to be joined to A's request, to be checked at GitHub, or to exit", func() (bool, bool) {
		select {
		case <-g.entered:
			return true, true
		default:
			return false, b.exited() || strings.Contains(b.stderr.String(), joinedLine)
		}
	})
	if checked || b.exited() {
		t.Fatalf("session B's ask beside A's pending request: checked at GitHub %t, exited %t, stdout %q, stderr %q; want it joined to A's request, unchecked", checked, b.exited(), b.stdout.String(), b.stderr.String())
	}
	if minted := g.tokens.Load() - before; minted != 0 {
		t.Fatalf("GitHub minted %d tokens for session B's ask; want none", minted)
	}
	g.free()
	rig.broker.Decide(t, *rig.first.RecordID, true)
	if code := b.end(t); code != 0 || strings.TrimSpace(b.stdout.String()) != "ran" {
		t.Fatalf("session B's use command: exit %d, stdout %q, stderr %q; want its child run on A's grant", code, b.stdout.String(), b.stderr.String())
	}
	if got := rig.requests(); len(got) != 1 || got[0].ID != rig.first.RequestID {
		t.Errorf("the sign-in's requests are %+v; want A's request %s alone", got, rig.first.RequestID)
	}
	grant, _, _ := rig.grantOf(rig.first.RequestID)
	if released := rig.releasedGrants(); len(released) == 0 || slices.ContainsFunc(released, func(id string) bool { return id != grant }) {
		t.Errorf("the sign-in's commands released grants %q; want A's grant %s alone", released, grant)
	}
}

// TestRerunsBehindAPendingRequestMintNothingAtGitHub: session A's request for the GitHub App
// profile APP_KEY, of firstTTL, waits for its person. Session B runs the use command for APP_KEY
// for otherTTL with --wait 0s 21 times, as a session that must not block reruns it. Each run is
// refused over A's request and waits behind it, and none puts a request to a person, so the
// broker's check before a person is asked mints nothing at GitHub for any of them. Once A cancels
// its request, B's next run makes a request of its own, checked with one mint: the reruns spent
// none of the enrollment's checks, which allow five at once.
func TestRerunsBehindAPendingRequestMintNothingAtGitHub(t *testing.T) {
	t.Parallel()
	g := newHeldGitHub(t)
	rig := newAppPendingRig(t, g)
	useApp := []string{"APP_KEY", "--reason", "read the invoices", "--ttl", otherTTL, "--wait", "0s", "--", "sh", "-c", "echo ran"}
	before, asksBefore := g.tokens.Load(), rig.asks.Load()
	for run := 1; run <= 21; run++ {
		if code, stdout, stderr := rig.as("session-b", useApp...); code != exitPending || stdout != "" ||
			!strings.Contains(stderr, rig.first.RequestID+" to ") || !strings.Contains(stderr, stillBehindLine) {
			t.Fatalf("session B's use command for APP_KEY, run %d: exit %d, stdout %q, stderr %q; want %d, waiting behind A's request %s", run, code, stdout, stderr, exitPending, rig.first.RequestID)
		}
	}
	if minted, asked := g.tokens.Load()-before, rig.asks.Load()-asksBefore; minted != 0 || asked != 21 {
		t.Fatalf("GitHub minted %d tokens over session B's 21 runs behind A's request, which asked the broker %d times; want none, over 21 asks: each run asks, and none puts a request to a person", minted, asked)
	}
	if code, stdout, stderr := rig.as("session-a", "cancel", rig.first.RequestID); code != 0 {
		t.Fatalf("session A cancelling its request: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
	}
	code, stdout, stderr := rig.as("session-b", useApp...)
	got := rig.requests()
	own := firstOr(got[min(1, len(got)):])
	if code != exitPending || len(got) != 2 || own.State != "pending" || !strings.Contains(stderr, own.ID+" to ") {
		t.Fatalf("session B's use command once A's request was cancelled: exit %d, stdout %q, stderr %q, requests %+v; want %d, its own request pending", code, stdout, stderr, got, exitPending)
	}
	if minted := g.tokens.Load() - before; minted != 1 {
		t.Errorf("GitHub minted %d tokens in all; want one, the check of B's own request, which the reruns left the enrollment's checks for", minted)
	}
}
