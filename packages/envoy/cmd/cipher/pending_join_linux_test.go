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

const firstTTL, otherTTL = "10m", "20m"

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

func (r *pendingRig) releasedGrants() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.released)
}

func (r *pendingRig) as(session string, args ...string) (int, string, string) {
	r.t.Helper()
	r.machine.env["OMP_SESSION_ID"] = session
	return r.machine.run(args...)
}

func useTestSecret(ttl, wait string) []string {
	return []string{"TEST_SECRET", "--reason", "read the invoices", "--ttl", ttl, "--wait", wait, "--", "sh", "-c", "echo ${#TEST_SECRET}"}
}

func ranWithTheValue(stdout string) bool {
	return strings.TrimSpace(stdout) == strconv.Itoa(len(renewalSecretValue))
}

const (
	joinedLine      = "the broker joined this command to pending request"
	behindLine      = "this command asks for its own once it is decided"
	stillBehindLine = ", which holds one or more of these secrets, is still waiting for approval; no new request was made and nothing was run"
)

func TestExplicitGrantExec(t *testing.T) {
	t.Parallel()
	const reason = "check the named owner proxy grant"
	t.Run("same grant before and after revocation", func(t *testing.T) {
		rig := newPendingRig(t)
		rig.broker.Decide(t, *rig.first.RecordID, true)
		grant, _, live := rig.grantOf(rig.first.RequestID)
		if !live {
			t.Fatal("the synthetic broker did not issue the fixture grant")
		}
		requestsBefore := rig.asks.Load()
		code, stdout, stderr := rig.as("session-a", "--grant", grant, "TEST_SECRET=PROBE_VALUE", "--reason", reason,
			"--", "sh", "-c", `test -n "$PROBE_VALUE" && printf ran`)
		if code != 0 || stdout != "ran" || strings.Contains(stderr, renewalSecretValue) {
			t.Fatalf("live grant: exit %d, stdout %q, stderr %q; want only the child marker", code, redactSecrets(stdout), redactSecrets(stderr))
		}
		binding, _ := rig.machine.requireBindingReport(rig.broker.URL, "sign-in", rig.enrollmentID)
		code, stdout, stderr = rig.as("session-a", "--grant", grant, "--identity-binding", binding, "TEST_SECRET=PROBE_VALUE",
			"--", "sh", "-c", `test -n "$PROBE_VALUE" && printf ran`)
		if code != exitUsageError || stdout != "" || !strings.Contains(stderr, "--grant cannot be combined with --identity-binding") {
			t.Errorf("bound existing grant: exit %d, stdout %q, stderr %q; want a usage error and no child", code, redactSecrets(stdout), redactSecrets(stderr))
		}
		if got := rig.releasedGrants(); !slices.Equal(got, []string{grant}) {
			t.Errorf("values POSTs = %q, want only the initial unbound release", got)
		}
		if code, _, stderr := rig.as("session-a", "revoke", grant); code != 0 {
			t.Fatalf("revoke fixture grant: exit %d: %s", code, stderr)
		}
		if _, _, stillLive := rig.grantOf(rig.first.RequestID); stillLive {
			t.Fatal("the synthetic broker still holds the revoked grant live")
		}
		code, stdout, stderr = rig.as("session-a", "--grant", grant, "TEST_SECRET=PROBE_VALUE", "--reason", reason,
			"--", "sh", "-c", `printf ran`)
		if code != 78 || stdout != "" || !strings.Contains(stderr, grant) || !strings.Contains(stderr, "TEST_SECRET") ||
			!strings.Contains(stderr, "GRANT_NOT_LIVE") {
			t.Errorf("revoked grant: exit %d, stdout %q, stderr %q; want exit 78, grant and secret, no child", code, stdout, stderr)
		}
		if delta := rig.asks.Load() - requestsBefore; delta != 0 {
			t.Errorf("POST /v1/requests count increased by %d across live and revoked releases", delta)
		}
		if got := rig.releasedGrants(); !slices.Equal(got, []string{grant, grant}) {
			t.Errorf("values POSTs = %q, want the same grant twice", got)
		}
	})

	const grant = "6ccb4e29-1247-46fd-8901-b35558d40b82"
	for _, tc := range []struct {
		name, statusBody string
		httpStatus, exit int
	}{
		{"provider unavailable", `{"code":"MINT_FAILED","error":"the provider did not answer"}`, 502, 1},
		{"unreadable receipt", `null`, 200, 1},
		{"different secret", `{"values":{"OTHER_SECRET":"fixture-private-value"}}`, 200, 78},
		{"additional secret", `{"values":{"TEST_SECRET":"fixture-private-value","OTHER_SECRET":"fixture-other-value"}}`, 200, 78},
		{"empty value", `{"values":{"TEST_SECRET":""}}`, 200, 78},
		{"legacy broker refuses the audit", `{"code":"INVALID_NARROWING","error":"unknown field \"command\""}`, 400, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var releases atomic.Int32
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/settings":
					writeJSON(w, map[string]string{"store": "memory"})
				case "POST /v1/grants/" + grant + "/values":
					releases.Add(1)
					var audit releaseCall
					if err := json.NewDecoder(r.Body).Decode(&audit); err != nil {
						t.Errorf("release without its audit: %v", err)
					} else if audit.Reason != reason || !slices.Equal(audit.Command, []string{"/bin/true"}) {
						t.Errorf("wrong release audit: %+v", audit)
					}
					w.WriteHeader(tc.httpStatus)
					_, _ = w.Write([]byte(tc.statusBody))
				default:
					t.Errorf("unexpected broker call %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(broker.Close)
			stdout, stderr, code := runAgentSecrets(t, buildAgentSecrets(t), broker.URL, newKeyDir(t), nil,
				"--grant", grant, "TEST_SECRET=PROBE_VALUE", "--reason", reason, "--", "/bin/true")
			if code != tc.exit || stdout != "" || !strings.Contains(stderr, grant) ||
				!strings.Contains(stderr, "TEST_SECRET") || strings.Contains(stderr, "fixture-private-value") {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d and a value-free diagnostic", code, stdout, stderr, tc.exit)
			}
			if got := releases.Load(); got != 1 {
				t.Errorf("values POSTs = %d, want one audited release", got)
			}
		})
	}
}

func TestAUseCommandIsServedByItsLiveGrantBeforeAnotherLifetimesPendingRequest(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	rig.broker.Decide(t, *rig.first.RecordID, true)
	grant, _, live := rig.grantOf(rig.first.RequestID)
	if !live {
		t.Fatalf("session A's approved grant %q is not live", grant)
	}
	code, stdout, stderr := rig.as("session-a", useTestSecret(otherTTL, "0s")...)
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

func TestAUseCommandJoinsAPendingRequestOfItsLifetime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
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
					code, stdout, stderr := rig.as("session-a", useTestSecret(firstTTL, "0s")...)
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

func TestAUseCommandOfAnotherLifetimeWaitsBehindAPendingRequestAndAsksForItsOwn(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	before := rig.asks.Load()
	for run := int32(1); run <= 21; run++ {
		code, stdout, stderr := rig.as("session-a", useTestSecret(otherTTL, "0s")...)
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

func TestALiveGrantThatAppearsAfterARefusalServesTheNextRun(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	if code, stdout, stderr := rig.as("session-a", useTestSecret(otherTTL, "0s")...); code != exitPending || !strings.Contains(stderr, stillBehindLine) {
		t.Fatalf("session B's first use command: exit %d, stdout %q, stderr %q; want %d, refused over A's request %s", code, stdout, stderr, exitPending, rig.first.RequestID)
	}
	rig.broker.Decide(t, *rig.first.RecordID, true)
	code, stdout, stderr := rig.as("session-a", "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", otherTTL, "--json")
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
	code, stdout, stderr = rig.as("session-a", useTestSecret(otherTTL, "0s")...)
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

func TestAnAskIsSentWhileARefusalRecordNamesAPendingRequest(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	rig.broker.Decide(t, *rig.first.RecordID, true)
	grant, _, live := rig.grantOf(rig.first.RequestID)
	if !live {
		t.Fatalf("session A's approved grant %q is not live", grant)
	}
	code, stdout, stderr := rig.as("session-b", "request", "TEST_SECRET", "--reason", "read the receipts", "--ttl", otherTTL, "--json")
	var blocker RequestResult
	if code != exitPending || json.Unmarshal([]byte(stdout), &blocker) != nil || blocker.RecordID == nil || blocker.RequestID == rig.first.RequestID {
		t.Fatalf("session B's request for another lifetime: exit %d, stdout %q, stderr %q; want %d, pending with its record", code, stdout, stderr, exitPending)
	}
	writeRefusalRecord(t, rig, "session-a", firstTTL, blocker.RequestID)
	before := rig.asks.Load()
	code, stdout, stderr = rig.as("session-a", useTestSecret(firstTTL, "0s")...)
	if code != 0 || !ranWithTheValue(stdout) || strings.Contains(stderr, blocker.RequestID) {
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

type waitingUse struct {
	cmd            *exec.Cmd
	stdout, stderr lockedBuffer
	ended          chan struct{}
}

func (r *pendingRig) startB(ttl, wait string) *waitingUse {
	r.t.Helper()
	return r.start("session-a", useTestSecret(ttl, wait)...)
}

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

func (u *waitingUse) exited() bool {
	select {
	case <-u.ended:
		return true
	default:
		return false
	}
}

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

func (u *waitingUse) end(t *testing.T) int {
	t.Helper()
	testwait.Until(t, "session B's use command to exit", func() (struct{}, bool) { return struct{}{}, u.exited() })
	return u.cmd.ProcessState.ExitCode()
}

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

type heldGitHub struct {
	server  *httptest.Server
	tokens  atomic.Int32
	hold    atomic.Bool
	entered chan struct{}
	release chan struct{}
	freed   sync.Once
}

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

func newAppPendingRig(t *testing.T, g *heldGitHub) *pendingRig {
	t.Helper()
	app := secrets.GitHubApp{Base: g.server.URL, HTTP: g.server.Client()}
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
		ciphertest.WithMinters(map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: app.Mint, Metadata: app.Metadata}}),
	)
}

func TestAnIdenticalAskBesideAPendingRequestRunsOnItsGrant(t *testing.T) {
	t.Parallel()
	g := newHeldGitHub(t)
	rig := newAppPendingRig(t, g)
	before := g.tokens.Load()
	g.hold.Store(true)
	b := rig.start("session-a", "APP_KEY", "--reason", "read the invoices", "--ttl", firstTTL, "--wait", "1m", "--", "sh", "-c", "echo ran")
	checked := testwait.Until(t, "the second command to join, get checked at GitHub, or exit", func() (bool, bool) {
		select {
		case <-g.entered:
			return true, true
		default:
			return false, b.exited() || strings.Contains(b.stderr.String(), joinedLine)
		}
	})
	if checked || b.exited() {
		t.Fatalf("second ask beside the pending request: checked at GitHub %t, exited %t, stdout %q, stderr %q; want it joined without a check", checked, b.exited(), b.stdout.String(), b.stderr.String())
	}
	if minted := g.tokens.Load() - before; minted != 0 {
		t.Fatalf("GitHub minted %d tokens for the second ask; want none", minted)
	}
	g.free()
	rig.broker.Decide(t, *rig.first.RecordID, true)
	if code := b.end(t); code != 0 || strings.TrimSpace(b.stdout.String()) != "ran" {
		t.Fatalf("second command: exit %d, stdout %q, stderr %q; want its child to use the first request's grant", code, b.stdout.String(), b.stderr.String())
	}
	if got := rig.requests(); len(got) != 1 || got[0].ID != rig.first.RequestID {
		t.Errorf("the sign-in's requests are %+v; want just the original request %s", got, rig.first.RequestID)
	}
	grant, _, _ := rig.grantOf(rig.first.RequestID)
	if released := rig.releasedGrants(); len(released) == 0 || slices.ContainsFunc(released, func(id string) bool { return id != grant }) {
		t.Errorf("the sign-in's commands released grants %q; want only %s", released, grant)
	}
}

func TestRerunsBehindAPendingRequestMintNothingAtGitHub(t *testing.T) {
	t.Parallel()
	g := newHeldGitHub(t)
	rig := newAppPendingRig(t, g)
	useApp := []string{"APP_KEY", "--reason", "read the invoices", "--ttl", otherTTL, "--wait", "0s", "--", "sh", "-c", "echo ran"}
	before, asksBefore := g.tokens.Load(), rig.asks.Load()
	for run := 1; run <= 21; run++ {
		if code, stdout, stderr := rig.as("session-a", useApp...); code != exitPending || stdout != "" ||
			!strings.Contains(stderr, rig.first.RequestID+" to ") || !strings.Contains(stderr, stillBehindLine) {
			t.Fatalf("APP_KEY use command, run %d: exit %d, stdout %q, stderr %q; want %d, waiting behind the first request %s", run, code, stdout, stderr, exitPending, rig.first.RequestID)
		}
	}
	if minted, asked := g.tokens.Load()-before, rig.asks.Load()-asksBefore; minted != 0 || asked != 21 {
		t.Fatalf("GitHub minted %d tokens over 21 runs behind the first request, with %d broker asks; want no mints and 21 asks", minted, asked)
	}
	if code, stdout, stderr := rig.as("session-a", "cancel", rig.first.RequestID); code != 0 {
		t.Fatalf("cancel the first request: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
	}
	code, stdout, stderr := rig.as("session-a", useApp...)
	got := rig.requests()
	own := firstOr(got[min(1, len(got)):])
	if code != exitPending || len(got) != 2 || own.State != "pending" || !strings.Contains(stderr, own.ID+" to ") {
		t.Fatalf("use command after the first request was cancelled: exit %d, stdout %q, stderr %q, requests %+v; want %d, its own request pending", code, stdout, stderr, got, exitPending)
	}
	if minted := g.tokens.Load() - before; minted != 1 {
		t.Errorf("GitHub minted %d tokens; want one for the only new request", minted)
	}
}
