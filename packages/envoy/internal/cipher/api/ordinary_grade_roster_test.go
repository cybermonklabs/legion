package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

const (
	rosterInstalls  = "/v1/linux/ordinary/installs"
	rosterPublicURL = "https://broker.example"
	rosterIssuer    = "https://issuer.example"
	rosterService   = "fixture-grade-writer"
	rosterAccount   = "system:serviceaccount:example:grade-writer"
	rosterRefURI    = "/repos/example/grades/git/ref/heads/sample"
)

// rosterFixture serves the ordinary grade routes over a fresh store for the configured writer.
// upstream answers each GitHub request after latency on clock, the roster's clock, or fails it
// when the request's context ends first, as a real transport does. calls records the requests in
// the order they reach the transport, and maxInFlight the most that were in it at once; mu guards
// both while a request runs. The token source names repository 42 example/grades and repository 43
// example/second (rosterRepository).
type rosterFixture struct {
	st          *store.Store
	mux         *http.ServeMux
	sign        func(method, target string) string
	clock       clock.Clock
	upstream    func(uri string) (int, string)
	latency     time.Duration
	mu          sync.Mutex
	calls       []string
	inFlight    int
	maxInFlight int
}

// rosterRepository is the full name the fixture's token source reports for a repository ID.
func rosterRepository(repositoryID int64) string {
	return map[int64]string{42: "example/grades", 43: "example/second"}[repositoryID]
}

func newRosterFixture(t *testing.T, configure func(*OrdinaryGradeSources)) *rosterFixture {
	t.Helper()
	ctx := t.Context()
	f := &rosterFixture{st: storetest.Open(t)}
	sources := OrdinaryGradeSources{
		Writer:         OrdinaryGradeWriter{Service: rosterService, Issuer: rosterIssuer, Subject: rosterAccount},
		InstallationID: 123, PublicationBucket: "example-copies",
		AllowsRead: func(ordinarygrade.InstallAdmission) bool { return true },
		RepositoryToken: func(_ context.Context, _, repositoryID int64) (string, string, error) {
			return transportToken, rosterRepository(repositoryID), nil
		},
	}
	if configure != nil {
		configure(&sources)
	}
	f.clock = sources.Clock
	if f.clock == nil {
		f.clock = clock.Real()
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	var launcher, enrollment string
	if err := f.st.Pool.QueryRow(ctx, `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, expires_at)
		values (gen_random_uuid(), $1, 'fixture', $2, '{}', now() + interval '1 hour') returning id::text`, rosterService, thumbprint).Scan(&launcher); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer)
		values (gen_random_uuid(), 'pod', 'fixture', $1, $2, now() + interval '1 hour', $3, $4) returning id::text`, thumbprint, launcher, rosterAccount, rosterIssuer).Scan(&enrollment); err != nil {
		t.Fatal(err)
	}
	f.sign = func(method, target string) string {
		signed, err := proof.Sign(key, enrollment, method, rosterPublicURL+target, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	transport := roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		f.mu.Lock()
		f.calls = append(f.calls, req.URL.RequestURI())
		f.inFlight++
		f.maxInFlight = max(f.maxInFlight, f.inFlight)
		latency, upstream := f.latency, f.upstream
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			f.inFlight--
			f.mu.Unlock()
		}()
		if latency > 0 {
			answer := f.clock.NewTimer(latency)
			defer answer.Stop()
			select {
			case <-answer.C():
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		}
		status, body := http.StatusNotFound, ""
		if upstream != nil {
			status, body = upstream(req.URL.RequestURI())
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
	})
	enroller := &enroll.Service{Store: f.st}
	f.mux = http.NewServeMux()
	Register(f.mux, Deps{PublicURL: rosterPublicURL, OrdinaryGrades: newOrdinaryGrades(f.st, sources, transport),
		Proof:   &proof.Verifier{Skew: time.Minute, Lookup: enroller.Lookup, Replay: enroller.Replay},
		Machine: &requests.Machine{ServicesByAccount: map[string]string{rosterAccount: rosterService}},
	})
	return f
}

func (f *rosterFixture) do(t *testing.T, method, target string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader(body)).WithContext(t.Context())
	req.Header.Set("Proof", f.sign(method, req.URL.EscapedPath()))
	out := httptest.NewRecorder()
	f.mux.ServeHTTP(out, req)
	return out
}

func (f *rosterFixture) roster(t *testing.T) (OrdinaryGradeRoster, map[string]json.RawMessage) {
	t.Helper()
	out := f.do(t, http.MethodGet, rosterInstalls, nil)
	var roster OrdinaryGradeRoster
	var raw map[string]json.RawMessage
	if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &roster) != nil || json.Unmarshal(out.Body.Bytes(), &raw) != nil {
		t.Fatalf("roster = %d %s", out.Code, out.Body)
	}
	return roster, raw
}

// rosterRequest is a roster request under a request deadline on the fixture's clock, as the
// broker's listener sets one on every request.
func (f *rosterFixture) rosterRequest(t *testing.T, deadline time.Duration) (*http.Request, context.CancelFunc) {
	t.Helper()
	ctx, cancel := f.clock.WithTimeout(t.Context(), deadline)
	return f.rosterRequestUnder(t, ctx), cancel
}

// rosterRequestUnder is a signed roster request under ctx.
func (f *rosterFixture) rosterRequestUnder(t *testing.T, ctx context.Context) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, rosterInstalls, nil).WithContext(ctx)
	req.Header.Set("Proof", f.sign(http.MethodGet, req.URL.EscapedPath()))
	return req
}

// decodeRoster decodes a roster answer when it is 200.
func decodeRoster(t *testing.T, out *httptest.ResponseRecorder) OrdinaryGradeRoster {
	t.Helper()
	var roster OrdinaryGradeRoster
	if out.Code == http.StatusOK {
		if err := json.Unmarshal(out.Body.Bytes(), &roster); err != nil {
			t.Fatalf("roster body %s: %v", out.Body, err)
		}
	}
	return roster
}

// rosterTurning asks for a roster under a request deadline on the fixture's clock, as the broker's
// listener sets one on every request, on a fixture whose clock is fake, and turns the fake while
// the roster runs. With first set, it first moves the fake to the first timer armed within first
// of its present, as the rate read's. Then, each time four timers are armed within the fixture's
// latency, as the four tip reads' waits on their replies, it moves the fake to the earliest of
// them, until the roster answers.
func (f *rosterFixture) rosterTurning(t *testing.T, fake *clocktest.Fake, deadline, first time.Duration) (OrdinaryGradeRoster, *httptest.ResponseRecorder) {
	t.Helper()
	req, cancel := f.rosterRequest(t, deadline)
	defer cancel()
	return f.serveTurning(t, fake, req, first, fmt.Sprintf("%d timers armed", ordinaryGradeRosterReaders), armedAtLeast(ordinaryGradeRosterReaders))
}

// serveTurning serves req, a roster request, on a fixture whose clock is fake, and turns the fake
// while the roster runs. With first set, it first moves the fake to the first timer armed within
// first of its present. Then, each time ready holds for the timers armed within the fixture's
// latency, it moves the fake to the earliest of them, until the roster answers. what names the
// state ready waits for. It decodes the answer when it is 200.
func (f *rosterFixture) serveTurning(t *testing.T, fake *clocktest.Fake, req *http.Request, first time.Duration, what string, ready func(armed []time.Time) bool) (OrdinaryGradeRoster, *httptest.ResponseRecorder) {
	t.Helper()
	out := httptest.NewRecorder()
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		f.mux.ServeHTTP(out, req)
	}()
	if first > 0 {
		turnRosterClock(t, fake, answered, first, "a timer armed", armedAtLeast(1))
	}
	for turnRosterClock(t, fake, answered, f.latency, what, ready) {
	}
	return decodeRoster(t, out), out
}

// armedAtLeast is the turning rule that waits until n timers are armed.
func armedAtLeast(n int) func(armed []time.Time) bool {
	return func(armed []time.Time) bool { return len(armed) >= n }
}

// turnRosterClock waits until ready holds for the timers armed within step after the fake's
// present, earliest first, and then moves the fake to the earliest of them. A timer armed off the
// step, as a retry of a lease the in-flight limit refused, still counts, so a roster whose reads
// fall out of step keeps turning. It reports false, and moves nothing, once the roster has
// answered.
func turnRosterClock(t *testing.T, fake *clocktest.Fake, answered <-chan struct{}, step time.Duration, what string, ready func(armed []time.Time) bool) bool {
	t.Helper()
	now := fake.Now()
	end := now.Add(step)
	var next time.Time
	done := testwait.Until(t, fmt.Sprintf("%s within %s of %s, or the roster's answer", what, step, now.Format(time.RFC3339Nano)), func() (bool, bool) {
		select {
		case <-answered:
			return true, true
		default:
		}
		var armed []time.Time
		for _, due := range fake.Armed() {
			if due.After(now) && !due.After(end) {
				armed = append(armed, due)
			}
		}
		if len(armed) == 0 || !ready(armed) {
			return false, false
		}
		next = armed[0]
		return false, true
	})
	if done {
		return false
	}
	fake.Advance(next.Sub(now))
	return true
}

// callsSince copies the GitHub requests after the first n.
func (f *rosterFixture) callsSince(n int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls[n:])
}

func (f *rosterFixture) admit(t *testing.T, at time.Time, run int) ordinarygrade.InstallAdmission {
	t.Helper()
	claim := ordinaryGradeTestInstallClaim(at)
	if run > 0 {
		claim.Install.RunUUID = fmt.Sprintf("%032x", run)
		claim.Install.Ref = fmt.Sprintf("refs/heads/sample-%d", run)
		claim.Install.Push.EventID += int64(run)
	}
	admission, err := f.st.ClaimOrdinaryGradeInstall(t.Context(), claim)
	if err != nil {
		t.Fatal(err)
	}
	return admission
}

// admitAcross admits runs 1 to count, odd runs in example/grades (repository 42) and even runs in
// example/second (repository 43). Each has a pending grade that completed run seconds after at,
// so run 1 is the oldest, and each ref's tip is its admitted push. It returns each run's ref read,
// in run order.
func (f *rosterFixture) admitAcross(t *testing.T, at time.Time, count int) []string {
	t.Helper()
	refs := make([]string, count)
	answers := make(map[string]string, count)
	for run := 1; run <= count; run++ {
		claim := ordinaryGradeTestInstallClaim(at)
		claim.Install.RunUUID = fmt.Sprintf("%032x", run)
		claim.Install.Ref = fmt.Sprintf("refs/heads/sample-%d", run)
		claim.Install.Push.EventID += int64(run)
		if run%2 == 0 {
			claim.Install.Repository, claim.Install.RepositoryID = "example/second", 43
		}
		admission, err := f.st.ClaimOrdinaryGradeInstall(t.Context(), claim)
		if err != nil {
			t.Fatal(err)
		}
		f.recordProducer(t, admission, ordinarygrade.PendingGrade{RunID: int64(1000 + run), ProducerAttempt: 1,
			JobID: int64(2000 + run), Push: claim.Install.Push.After, CompletedAt: at.Add(time.Duration(run) * time.Second)})
		refs[run-1] = "/repos/" + claim.Install.Repository + "/git/ref/heads/" + strings.TrimPrefix(claim.Install.Ref, "refs/heads/")
		answers[refs[run-1]] = fmt.Sprintf(`{"ref":"%s","object":{"type":"commit","sha":"%s"}}`, claim.Install.Ref, claim.Install.Push.After)
	}
	f.upstream = func(uri string) (int, string) {
		if body, ok := answers[uri]; ok {
			return http.StatusOK, body
		}
		return http.StatusNotFound, ""
	}
	return refs
}

// rosterTokens counts the installation token requests for each repository ID.
type rosterTokens struct {
	mu    sync.Mutex
	count map[int64]int
}

func (c *rosterTokens) source(_ context.Context, _, repositoryID int64) (string, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.count == nil {
		c.count = make(map[int64]int)
	}
	c.count[repositoryID]++
	return transportToken, rosterRepository(repositoryID), nil
}

// take returns the counts so far and starts new ones.
func (c *rosterTokens) take() map[int64]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := c.count
	c.count = nil
	return count
}

func (f *rosterFixture) seedBudget(t *testing.T, remaining int) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	if err := f.st.SeedOrdinaryGradeBudget(t.Context(), store.OrdinaryGradeRateReading{
		InstallationID: 123, ObservedAt: now.Add(-time.Second), ResetAt: now.Add(10 * time.Minute), Remaining: remaining,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *rosterFixture) recordProducer(t *testing.T, admission ordinarygrade.InstallAdmission, grade ordinarygrade.PendingGrade) {
	t.Helper()
	if _, err := f.st.Pool.Exec(t.Context(), `insert into ordinary_grade_producers
		(admission_id, run_id, job_id, producer_attempt, push, completed_at) values ($1, $2, $3, $4, $5, $6)`,
		admission.AdmissionID, grade.RunID, grade.JobID, grade.ProducerAttempt, grade.Push, grade.CompletedAt); err != nil {
		t.Fatal(err)
	}
}

// ledger reads the window's writer forwards and roster tip reads.
func (f *rosterFixture) ledger(t *testing.T) (forwards, rosterReads int) {
	t.Helper()
	if err := f.st.Pool.QueryRow(t.Context(), `select forwards, roster_reads from ordinary_grade_budgets where installation_id = 123`).Scan(&forwards, &rosterReads); err != nil {
		t.Fatal(err)
	}
	return forwards, rosterReads
}

// leases counts the installation's budget leases in flight, held admission leases among them.
func (f *rosterFixture) leases(t *testing.T) int {
	t.Helper()
	var leases int
	if err := f.st.Pool.QueryRow(t.Context(), `select count(*) from ordinary_grade_budget_leases where installation_id = 123`).Scan(&leases); err != nil {
		t.Fatal(err)
	}
	return leases
}

func rosterRef(sha string) string {
	return fmt.Sprintf(`{"ref":"refs/heads/sample","object":{"type":"commit","sha":"%s"}}`, sha)
}

// A store read with no current admission is a verified empty population: 200 with an empty
// list of rows and no unavailable evidence. Only a failed read of the broker's own store is 503
// population_unknown.
func TestOrdinaryGradeEmptyPopulationIsAVerifiedEmptyRoster(t *testing.T) {
	t.Parallel()
	f := newRosterFixture(t, nil)
	roster, raw := f.roster(t)
	if string(raw["rows"]) != "[]" || roster.PendingEvidenceUnavailable || raw["oldest_deferred"] != nil || len(f.calls) != 0 {
		t.Fatalf("roster of an empty population = %v, GitHub calls %v; want rows [] and pending_evidence_unavailable false", raw, f.calls)
	}
	if _, err := f.st.Pool.Exec(t.Context(), `alter table ordinary_grade_installs rename to ordinary_grade_installs_unreadable`); err != nil {
		t.Fatal(err)
	}
	out := f.do(t, http.MethodGet, rosterInstalls, nil)
	var body map[string]string
	if out.Code != http.StatusServiceUnavailable || json.Unmarshal(out.Body.Bytes(), &body) != nil || body["code"] != "population_unknown" {
		t.Fatalf("roster when the broker cannot read its store = %d %s; want 503 population_unknown", out.Code, out.Body)
	}
}

// A fresh admission has a row and a ticket, no pending grade and no unavailable evidence. The
// cutoff is the broker's clock in whole seconds. The tip read is one leased request when the tip
// is the installation push, and two when it moved: the moved tip's caller joins the row. Tip
// reads spend the installation's allowance and not the writer's forward ceiling.
func TestOrdinaryGradeRosterReadsTheTipUnderTheBudget(t *testing.T) {
	t.Parallel()
	f := newRosterFixture(t, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	admission := f.admit(t, at, 0)
	f.seedBudget(t, 6000)
	head, caller := admission.Install.Push.After, admission.Install.CallerBlob
	tip, tipCaller := strings.Repeat("7", 40), strings.Repeat("8", 40)
	f.upstream = func(uri string) (int, string) {
		if uri == rosterRefURI {
			return http.StatusOK, rosterRef(head)
		}
		return http.StatusNotFound, ""
	}
	before := time.Now()
	roster, raw := f.roster(t)
	if len(roster.Rows) != 1 || roster.PendingEvidenceUnavailable {
		t.Fatalf("fresh admission roster = %+v", roster)
	}
	row := roster.Rows[0]
	if row.ReadID == "" || row.PendingGrade != nil || strings.Contains(string(raw["rows"]), "pending_grade") ||
		row.PublicationBucket != "example-copies" || row.PublicationLayout != "ordinary-v1" ||
		len(row.CallerBlobs) != 1 || row.CallerBlobs[head] != caller {
		t.Fatalf("fresh admission row = %+v (%s)", row, raw["rows"])
	}
	if row.Cutoff.Nanosecond() != 0 || row.Cutoff.Before(before.Truncate(time.Second)) || row.Cutoff.After(time.Now()) {
		t.Fatalf("cutoff %v is not the roster's clock in whole seconds (roster started at %v)", row.Cutoff, before)
	}
	if roster.Remaining != 5999 || roster.WriterRemaining != 2000 {
		t.Fatalf("after one tip read remaining = %d, writer_remaining = %d; want 5999 and 2000: a tip read spends the installation allowance, not the writer's forwards", roster.Remaining, roster.WriterRemaining)
	}
	if forwards, reads := f.ledger(t); len(f.calls) != 1 || f.calls[0] != rosterRefURI || forwards != 0 || reads != 1 {
		t.Fatalf("tip read: calls %v, ledger forwards %d and roster reads %d; want one leased ref read", f.calls, forwards, reads)
	}
	contents := "/repos/example/grades/contents/.github/workflows/example.yml?ref=" + tip
	f.upstream = func(uri string) (int, string) {
		switch uri {
		case rosterRefURI:
			return http.StatusOK, rosterRef(tip)
		case contents:
			return http.StatusOK, fmt.Sprintf(`{"type":"file","path":".github/workflows/example.yml","sha":"%s"}`, tipCaller)
		}
		return http.StatusNotFound, ""
	}
	roster, _ = f.roster(t)
	forwards, reads := f.ledger(t)
	if len(roster.Rows) != 1 || roster.Rows[0].CallerBlobs[tip] != tipCaller || roster.Rows[0].CallerBlobs[head] != caller ||
		len(f.calls) != 3 || f.calls[2] != contents || forwards != 0 || reads != 3 || roster.WriterRemaining != 2000 {
		t.Fatalf("moved tip: roster %+v, calls %v, ledger forwards %d and roster reads %d", roster, f.calls, forwards, reads)
	}
}

// The configured shared layout repository, compared without regard to case, is the one whose
// rows name the shared layout; every other repository's rows name the ordinary layout.
func TestOrdinaryGradeRosterNamesTheSharedLayoutOfTheConfiguredRepository(t *testing.T) {
	t.Parallel()
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) { sources.SharedLayoutRepository = "Example/Second" })
	f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), 2)
	f.seedBudget(t, 6000)
	roster, _ := f.roster(t)
	layouts := map[string]string{}
	for _, row := range roster.Rows {
		layouts[row.Install.Repository] = row.PublicationLayout
	}
	if len(roster.Rows) != 2 || layouts["example/grades"] != "ordinary-v1" || layouts["example/second"] != "shared-v1" {
		t.Fatalf("roster of %d rows, layouts by repository %v; want example/grades ordinary-v1 and example/second shared-v1", len(roster.Rows), layouts)
	}
}

// When the budget refuses the tip read, the admission is deferred: no row, no GitHub request,
// and no unavailable-evidence signal. The admission the budget allowed keeps its row. A
// deferred admission with a pending grade is the roster's oldest_deferred, so the writer still
// sees the age of the grade it waits on.
func TestOrdinaryGradeRosterDefersAnAdmissionTheBudgetRefuses(t *testing.T) {
	t.Parallel()
	f := newRosterFixture(t, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	first, second := f.admit(t, at, 1), f.admit(t, at, 2)
	older := ordinarygrade.PendingGrade{RunID: 71, JobID: 72, ProducerAttempt: 1, Push: first.Install.Push.After, CompletedAt: at.Add(10 * time.Second)}
	newer := ordinarygrade.PendingGrade{RunID: 81, JobID: 82, ProducerAttempt: 1, Push: second.Install.Push.After, CompletedAt: at.Add(20 * time.Second)}
	f.recordProducer(t, first, older)
	f.recordProducer(t, second, newer)
	// One lease above the reserve floor: the first tip read spends it, the second is refused.
	f.seedBudget(t, 5001)
	f.upstream = func(uri string) (int, string) {
		for _, a := range []ordinarygrade.InstallAdmission{first, second} {
			if uri == "/repos/example/grades/git/ref/heads/"+strings.TrimPrefix(a.Install.Ref, "refs/heads/") {
				return http.StatusOK, strings.Replace(rosterRef(a.Install.Push.After), "refs/heads/sample", a.Install.Ref, 1)
			}
		}
		return http.StatusNotFound, ""
	}
	roster, _ := f.roster(t)
	if len(roster.Rows) != 1 || roster.Rows[0].AdmissionID != first.AdmissionID || roster.PendingEvidenceUnavailable || len(f.calls) != 1 {
		t.Fatalf("roster with one lease = %+v, calls %v; want the first row alone and no signal", roster, f.calls)
	}
	if deferred := roster.OldestDeferred; deferred == nil || deferred.RunUUID != second.Install.RunUUID || !deferred.PendingGrade.SameJob(newer) {
		t.Fatalf("oldest_deferred = %+v; want the budget-deferred run %s and its pending grade", deferred, second.Install.RunUUID)
	}
	if forwards, reads := f.ledger(t); forwards != 0 || reads != 1 {
		t.Fatalf("ledger forwards %d and roster reads %d; want one roster read", forwards, reads)
	}
}

// The pending grade is the newest producer an observation recorded without an import receipt.
// The same receipt again is 204; another journal reference is 409 import_conflict.
func TestOrdinaryGradeRosterPendingProducerAndImportConflict(t *testing.T) {
	t.Parallel()
	f := newRosterFixture(t, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	admission := f.admit(t, at, 0)
	f.seedBudget(t, 6000)
	head := admission.Install.Push.After
	f.upstream = func(uri string) (int, string) { return http.StatusOK, rosterRef(head) }
	older := ordinarygrade.PendingGrade{RunID: 90, JobID: 900, ProducerAttempt: 1, Push: head, CompletedAt: at.Add(time.Minute)}
	newer := ordinarygrade.PendingGrade{RunID: 90, JobID: 901, ProducerAttempt: 2, Push: head, CompletedAt: at.Add(2 * time.Minute)}
	f.recordProducer(t, admission, older)
	f.recordProducer(t, admission, newer)
	roster, _ := f.roster(t)
	if len(roster.Rows) != 1 || roster.Rows[0].PendingGrade == nil || !roster.Rows[0].PendingGrade.SameJob(newer) ||
		!roster.Rows[0].PendingGrade.CompletedAt.Equal(newer.CompletedAt) {
		t.Fatalf("pending grade = %+v, want the newest producer %+v", roster.Rows, newer)
	}
	importPath := rosterInstalls + "/" + admission.AdmissionID + "/observations/" + roster.Rows[0].ReadID + "/import"
	receipt := ordinarygrade.GradeImportReceipt{PendingGrade: newer, JournalSequence: 7, JournalGeneration: 20, JournalDigest: strings.Repeat("d", 64)}
	send := func(receipt ordinarygrade.GradeImportReceipt) *httptest.ResponseRecorder {
		wire, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		return f.do(t, http.MethodPost, importPath, wire)
	}
	if out := send(receipt); out.Code != http.StatusNoContent {
		t.Fatalf("import = %d %s", out.Code, out.Body)
	}
	if out := send(receipt); out.Code != http.StatusNoContent {
		t.Fatalf("same import again = %d %s", out.Code, out.Body)
	}
	conflict := receipt
	conflict.JournalSequence++
	out := send(conflict)
	var body map[string]string
	if out.Code != http.StatusConflict || json.Unmarshal(out.Body.Bytes(), &body) != nil || body["code"] != "import_conflict" {
		t.Fatalf("conflicting import = %d %s; want 409 import_conflict", out.Code, out.Body)
	}
	roster, _ = f.roster(t)
	if len(roster.Rows) != 1 || roster.Rows[0].PendingGrade != nil || roster.PendingEvidenceUnavailable {
		t.Fatalf("roster after the newest producer's import = %+v", roster)
	}
}

// Retirement is the writer's alone, takes no query or body, answers 204 every time for a stored
// admission and 403 for an unknown one. A retired admission has no row and no resume, and a newer
// admission of the same run is listed. The removed activation route is the router's 404.
func TestOrdinaryGradeRetireInstall(t *testing.T) {
	t.Parallel()
	f := newRosterFixture(t, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	admission := f.admit(t, at, 0)
	f.seedBudget(t, 6000)
	f.upstream = func(uri string) (int, string) { return http.StatusOK, rosterRef(admission.Install.Push.After) }
	roster, _ := f.roster(t)
	if len(roster.Rows) != 1 {
		t.Fatalf("roster before retirement = %+v", roster)
	}
	ticket := roster.Rows[0].ReadID
	if out := f.do(t, http.MethodGet, rosterInstalls+"/"+admission.AdmissionID+"/observations/"+ticket+"/activation", nil); out.Code != http.StatusNotFound ||
		out.Body.String() != "404 page not found\n" {
		t.Fatalf("removed activation route = %d %q; want the router's 404", out.Code, out.Body)
	}
	retire := rosterInstalls + "/" + admission.AdmissionID + "/retire"
	for _, tc := range []struct {
		target string
		body   []byte
		want   int
		code   string
	}{
		{target: retire + "?now=1", want: http.StatusBadRequest, code: "invalid_install_request"},
		{target: retire, body: []byte("{}"), want: http.StatusBadRequest, code: "invalid_install_request"},
		{target: rosterInstalls + "/" + strings.Repeat("f", 32) + "/retire", want: http.StatusForbidden, code: "install_unverified"},
		{target: retire, want: http.StatusNoContent},
		{target: retire, want: http.StatusNoContent},
	} {
		out := f.do(t, http.MethodPost, tc.target, tc.body)
		var body map[string]string
		if out.Code != tc.want || (tc.code != "" && (json.Unmarshal(out.Body.Bytes(), &body) != nil || body["code"] != tc.code)) {
			t.Fatalf("POST %s with %q = %d %s; want %d %s", tc.target, tc.body, out.Code, out.Body, tc.want, tc.code)
		}
	}
	roster, _ = f.roster(t)
	if len(roster.Rows) != 0 || roster.PendingEvidenceUnavailable {
		t.Fatalf("roster after retirement = %+v; want no row and no signal", roster)
	}
	newer := ordinaryGradeTestInstallClaim(at.Add(time.Second))
	newer.Install.OperationID, newer.Install.Push.EventID = "migration-two", 101
	successor, err := f.st.ClaimOrdinaryGradeInstall(t.Context(), newer)
	if err != nil {
		t.Fatal(err)
	}
	roster, _ = f.roster(t)
	if len(roster.Rows) != 1 || roster.Rows[0].AdmissionID != successor.AdmissionID {
		t.Fatalf("roster after a newer admission = %+v; want the newer admission", roster)
	}
}

// A roster's GitHub reads end at its time budget, 15 seconds under the broker's 45-second request
// deadline. A row whose read the budget cut or never started is unreached: it has no row and sets
// pending_evidence_unavailable, the oldest unreached row with a pending grade is oldest_deferred,
// and the answer is still 200. The next roster reads first the rows the last one did not reach,
// oldest pending grade first, and then the others by their newest ticket, oldest first. Admission
// reads hold three of the four in-flight slots, so the roster's reads wait for the one slot left
// and run one at a time, in the roster's order. Each read takes 1.025 seconds, and the next row,
// which asks for the slot again every 50 milliseconds, takes it 1.05 seconds after the row before
// took it. So 14 reads answer inside the 15 seconds, the 14th at 14.675 seconds, and the 15th
// starts at 14.7 seconds and is cut. A roster asks for one installation token per repository. The
// roster runs on a fake clock, which the test turns each time the roster waits on it alone.
func TestOrdinaryGradeRosterTimeBudgetReportsUnreachedRowsAndReadsThemFirstNext(t *testing.T) {
	t.Parallel()
	const admissions = 20
	tokens := &rosterTokens{}
	fake := clocktest.New(time.Now().Round(0))
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
		sources.RepositoryToken = tokens.source
		sources.Clock = fake
	})
	refs := f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), admissions)
	f.seedBudget(t, 6000)
	for range 3 {
		lease, err := f.st.ReserveOrdinaryGradeAdmissionBudget(t.Context(), 123)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := f.st.FinishOrdinaryGradeBudget(context.Background(), lease, nil); err != nil {
				t.Error(err)
			}
		})
	}
	// The reply comes 25 milliseconds before a retry of the next row, never with one: two timers
	// due at one instant would race for the slot.
	f.latency = 1025 * time.Millisecond
	uuids := func(runs ...int) []string {
		ids := make([]string, len(runs))
		for i, run := range runs {
			ids[i] = fmt.Sprintf("%032x", run)
		}
		return ids
	}
	reads := func(runs ...int) []string {
		targets := make([]string, len(runs))
		for i, run := range runs {
			targets[i] = refs[run-1]
		}
		return targets
	}
	listed := func(roster OrdinaryGradeRoster) []string {
		var runs []string
		for _, row := range roster.Rows {
			if row.ReadID == "" {
				t.Errorf("listed run %s has no ticket", row.Install.RunUUID)
			}
			runs = append(runs, row.Install.RunUUID)
		}
		return runs
	}
	// roster asks for a roster under a real 45-second request deadline: the roster cannot read a
	// deadline on the fake clock, whose contexts report their parent's. One read runs at a time.
	// While it waits on its reply, two timers are armed: the reply's and the next row's retry for
	// the slot; the later rows wait on the rows before them with no timer. From the reply until the
	// read gives the slot back, only the retry is armed, so the fake moves on that one timer only
	// once the store holds no lease but the three admission leases, and the retry finds the slot
	// free. The roster's own timer at the end of its read budget, 15 seconds after its start, is no
	// read's and is not counted, though the fake still moves to it. Once the fake is there, it
	// moves no more: the budget has ended every read, and the roster answers without another turn.
	// A read the budget cut stops its reply timer only as it leaves the transport, after the
	// timers the turn holds were read, so a turn that counted the leases once that read gave its
	// lease back would move the fake to a reply that never comes. It returns the answer, its
	// status, and how long the roster took on its clock.
	roster := func() (OrdinaryGradeRoster, int, time.Duration) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		started := fake.Now()
		budgetEnd := started.Add(15 * time.Second)
		answer, out := f.serveTurning(t, fake, f.rosterRequestUnder(t, ctx), 0,
			"a read's reply and the next row's retry, or the retry and a free slot,", func(armed []time.Time) bool {
				if !fake.Now().Before(budgetEnd) {
					return false
				}
				waits := len(armed)
				if slices.ContainsFunc(armed, budgetEnd.Equal) {
					waits--
				}
				return waits >= 2 || waits == 1 && f.leases(t) == 3
			})
		return answer, out.Code, fake.Now().Sub(started)
	}

	first, code, took := roster()
	if code != http.StatusOK || took != 15*time.Second {
		t.Fatalf("first roster answered %d after %v on its clock; want 200 once its reads end at 15 seconds", code, took)
	}
	if got, want := listed(first), uuids(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14); !slices.Equal(got, want) || !first.PendingEvidenceUnavailable {
		t.Fatalf("first roster listed runs %v, pending_evidence_unavailable %t; want runs %v, read first because none has a ticket and their pending grades are the oldest, and the flag set",
			got, first.PendingEvidenceUnavailable, want)
	}
	if d := first.OldestDeferred; d == nil || d.RunUUID != "0000000000000000000000000000000f" || d.PendingGrade.JobID != 2015 {
		t.Fatalf("first roster's oldest_deferred = %+v; want the oldest unreached run 15 and its pending grade, job 2015", d)
	}
	if got := tokens.take(); len(got) != 2 || got[42] != 1 || got[43] != 1 {
		t.Fatalf("first roster's installation token requests by repository = %v; want one for 42 and one for 43", got)
	}
	firstCalls := f.callsSince(0)
	if want := reads(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15); !slices.Equal(firstCalls, want) {
		t.Fatalf("first roster read %v; want the refs of runs 1 to 14 in order, and run 15's, cut: %v", firstCalls, want)
	}

	// The runs the first roster did not reach come first, oldest first, then runs 1 to 14 by their
	// tickets, oldest first.
	second, code, took := roster()
	if code != http.StatusOK || took != 15*time.Second {
		t.Fatalf("second roster answered %d after %v on its clock; want 200 once its reads end at 15 seconds", code, took)
	}
	if want := reads(15, 16, 17, 18, 19, 20, 1, 2, 3, 4, 5, 6, 7, 8, 9); !slices.Equal(f.callsSince(len(firstCalls)), want) {
		t.Fatalf("second roster read %v; want first the refs of the runs the first roster did not reach, oldest first, then the others by their tickets, run 9's cut: %v",
			f.callsSince(len(firstCalls)), want)
	}
	if got, want := listed(second), uuids(1, 2, 3, 4, 5, 6, 7, 8, 15, 16, 17, 18, 19, 20); !slices.Equal(got, want) || !second.PendingEvidenceUnavailable {
		t.Fatalf("second roster listed runs %v, pending_evidence_unavailable %t; want runs %v in pending grade order and the flag set",
			got, second.PendingEvidenceUnavailable, want)
	}
	if d := second.OldestDeferred; d == nil || d.RunUUID != "00000000000000000000000000000009" || d.PendingGrade.JobID != 2009 {
		t.Fatalf("second roster's oldest_deferred = %+v; want the oldest unreached run 9 and its pending grade, job 2009", d)
	}
	if got := tokens.take(); len(got) != 2 || got[42] != 1 || got[43] != 1 {
		t.Fatalf("second roster's installation token requests by repository = %v; want one for 42 and one for 43", got)
	}
	f.mu.Lock()
	most := f.maxInFlight
	f.mu.Unlock()
	if most != 1 {
		t.Fatalf("tip reads in flight at once = %d; want 1, the one in-flight slot the admission leases leave", most)
	}
}

// A roster's reads end 15 seconds after its start, or two thirds of the way to the request's
// deadline when that is sooner.
func TestOrdinaryGradeRosterReadsEndAtTwoThirdsOfTheTimeToTheDeadlineAndAtMostFifteenSeconds(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for _, tc := range []struct {
		name string
		// deadline is the request's deadline after started, or 0 for none.
		deadline time.Duration
		want     time.Duration
	}{
		{name: "a deadline 1.5 seconds away", deadline: 1500 * time.Millisecond, want: time.Second},
		{name: "a deadline 21 seconds away", deadline: 21 * time.Second, want: 14 * time.Second},
		{name: "a deadline 45 seconds away", deadline: 45 * time.Second, want: 15 * time.Second},
		{name: "no deadline", want: 15 * time.Second},
	} {
		ctx, cancel := t.Context(), context.CancelFunc(func() {})
		if tc.deadline > 0 {
			ctx, cancel = context.WithDeadline(ctx, started.Add(tc.deadline))
		}
		got := rosterReadsEnd(ctx, started)
		cancel()
		if want := started.Add(tc.want); !got.Equal(want) {
			t.Errorf("%s: the reads end %v after the start; want %v", tc.name, got.Sub(started), tc.want)
		}
	}
}

// The writer reads the roster with a 25-second timeout, and the broker writes the answer only
// once the roster is done. Under the broker's 45-second request deadline, with tip reads that take
// 1 second each and more rows than the reads can reach, the roster answers 200 within 20 seconds
// and reports the rows it did not reach: no row, pending_evidence_unavailable, and the oldest of
// them as oldest_deferred. The reads still use their time: at least 40 of the 80 rows are listed.
// The roster runs on a fake clock, which the test turns each time the four tip reads wait on their
// replies, so the 15 seconds of reads pass in far less real time.
func TestOrdinaryGradeRosterAnswersWellInsideTheWritersTimeout(t *testing.T) {
	t.Parallel()
	const admissions = 80
	fake := clocktest.New(time.Now().Round(0))
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) { sources.Clock = fake })
	f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), admissions)
	f.seedBudget(t, 6000)
	f.latency = time.Second
	started := fake.Now()
	roster, out := f.rosterTurning(t, fake, 45*time.Second, 0)
	took := fake.Now().Sub(started)
	if out.Code != http.StatusOK || took > 20*time.Second {
		t.Fatalf("roster under a 45-second request deadline answered %d after %v on its clock (%d rows); want 200 within 20 seconds, well inside the writer's 25-second timeout",
			out.Code, took, len(roster.Rows))
	}
	listed := make(map[string]bool, len(roster.Rows))
	for _, row := range roster.Rows {
		if row.ReadID == "" {
			t.Fatalf("listed run %s has no ticket", row.Install.RunUUID)
		}
		listed[row.Install.RunUUID] = true
	}
	if len(roster.Rows) < 40 || len(roster.Rows) >= admissions || !roster.PendingEvidenceUnavailable {
		t.Fatalf("roster after %v: %d of %d rows, pending_evidence_unavailable %t; want at least 40 rows, some unreached, and the flag set",
			took, len(roster.Rows), admissions, roster.PendingEvidenceUnavailable)
	}
	oldest := 0
	for run := 1; run <= admissions && oldest == 0; run++ {
		if !listed[fmt.Sprintf("%032x", run)] {
			oldest = run
		}
	}
	if d := roster.OldestDeferred; d == nil || d.RunUUID != fmt.Sprintf("%032x", oldest) || d.PendingGrade.JobID != int64(2000+oldest) {
		t.Fatalf("oldest_deferred = %+v; want the oldest unreached run %032x and its pending grade, job %d", d, oldest, 2000+oldest)
	}
}

// When the stored budget is unverified, the roster reads GitHub's rate limit before its tip reads,
// under the request's context and not the tip reads' budget. That budget counts from the roster's
// start, so a slow rate read leaves less time for the tip reads, and the answer still comes within
// 20 seconds, well inside the writer's 25-second timeout. Here the rate read takes 12 seconds and
// each tip read 1 second, so the 3 seconds left cannot reach all 40 admissions. The roster runs on
// a fake clock, which the test turns to the rate read's answer and then each time the four tip
// reads wait on their replies.
func TestOrdinaryGradeRosterCountsASlowRateReadAgainstItsReadBudget(t *testing.T) {
	t.Parallel()
	const admissions = 40
	var rateReads atomic.Int32
	fake := clocktest.New(time.Now().Round(0))
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
		sources.Clock = fake
		sources.ReadRate = func(ctx context.Context, installationID, _ int64) (store.OrdinaryGradeRateReading, error) {
			rateReads.Add(1)
			wait := fake.NewTimer(12 * time.Second)
			defer wait.Stop()
			select {
			case <-wait.C():
			case <-ctx.Done():
				return store.OrdinaryGradeRateReading{}, ctx.Err()
			}
			now := time.Now().UTC().Truncate(time.Second)
			return store.OrdinaryGradeRateReading{InstallationID: installationID, ObservedAt: now.Add(-time.Second),
				ResetAt: now.Add(10 * time.Minute), Remaining: 6000}, nil
		}
	})
	f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), admissions)
	f.latency = time.Second
	started := fake.Now()
	roster, out := f.rosterTurning(t, fake, 45*time.Second, 12*time.Second)
	took := fake.Now().Sub(started)
	if out.Code != http.StatusOK || took > 20*time.Second {
		t.Fatalf("roster with a 12-second rate read answered %d after %v on its clock (%d rows); want 200 within 20 seconds, well inside the writer's 25-second timeout",
			out.Code, took, len(roster.Rows))
	}
	if got := rateReads.Load(); got != 1 {
		t.Errorf("rate reads = %d; want 1, since the stored budget was unverified", got)
	}
	if len(roster.Rows) == 0 || len(roster.Rows) >= admissions || !roster.PendingEvidenceUnavailable || roster.OldestDeferred == nil {
		t.Errorf("roster after %v: %d of %d rows, pending_evidence_unavailable %t, oldest_deferred %+v; want some rows read, the rest unreached and reported",
			took, len(roster.Rows), admissions, roster.PendingEvidenceUnavailable, roster.OldestDeferred)
	}
	for _, row := range roster.Rows {
		if row.ReadID == "" {
			t.Errorf("listed run %s has no ticket", row.Install.RunUUID)
		}
	}
}

// Without writer forwards in flight, a roster reads up to four tips at a time, the durable
// budget's in-flight limit, and never more. One installation token per repository serves every row,
// and the rows stay in pending grade order.
func TestOrdinaryGradeRosterReadsUpToFourTipsAtOnce(t *testing.T) {
	t.Parallel()
	const admissions = 12
	tokens := &rosterTokens{}
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) { sources.RepositoryToken = tokens.source })
	f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), admissions)
	f.seedBudget(t, 6000)
	f.latency = 150 * time.Millisecond
	roster, _ := f.roster(t)
	if len(roster.Rows) != admissions || roster.PendingEvidenceUnavailable || roster.OldestDeferred != nil {
		t.Fatalf("roster = %d of %d rows, flag %t, oldest_deferred %+v; want every row", len(roster.Rows), admissions,
			roster.PendingEvidenceUnavailable, roster.OldestDeferred)
	}
	f.mu.Lock()
	most := f.maxInFlight
	f.mu.Unlock()
	if most != 4 {
		t.Fatalf("tip reads in flight at once = %d; want 4, the durable budget's in-flight limit", most)
	}
	if got := tokens.take(); len(got) != 2 || got[42] != 1 || got[43] != 1 {
		t.Fatalf("installation token requests by repository = %v; want one for 42 and one for 43", got)
	}
	if forwards, reads := f.ledger(t); forwards != 0 || reads != admissions {
		t.Fatalf("ledger forwards %d and roster reads %d; want %d roster reads", forwards, reads, admissions)
	}
	for i, row := range roster.Rows {
		if row.Install.RunUUID != fmt.Sprintf("%032x", i+1) || row.ReadID == "" {
			t.Fatalf("row %d = run %s, ticket %q; want run %d with a ticket", i, row.Install.RunUUID, row.ReadID, i+1)
		}
	}
}

// A roster asks for one installation token for each repository, and that repository's rows share
// the answer, a failure included. When the token request for one repository fails, the roster
// still answers 200: that repository's rows are absent and set pending_evidence_unavailable, the
// other repository's rows are listed with tickets, the failed token is asked for once, and no
// GitHub read is made for the repository without a token.
func TestOrdinaryGradeRosterTokenFailureDropsThatRepository(t *testing.T) {
	t.Parallel()
	const admissions = 6
	var mu sync.Mutex
	asked := map[int64]int{}
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
		sources.RepositoryToken = func(_ context.Context, _, repositoryID int64) (string, string, error) {
			mu.Lock()
			defer mu.Unlock()
			asked[repositoryID]++
			if repositoryID == 42 {
				return "", "", errors.New("installation token request failed")
			}
			return transportToken, rosterRepository(repositoryID), nil
		}
	})
	f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), admissions)
	f.seedBudget(t, 6000)
	roster, _ := f.roster(t)
	if !roster.PendingEvidenceUnavailable {
		t.Errorf("roster with a failed token for repository 42: pending_evidence_unavailable false; want true")
	}
	if len(roster.Rows) != admissions/2 {
		t.Errorf("roster with a failed token for repository 42 lists %d rows; want the %d rows of repository 43", len(roster.Rows), admissions/2)
	}
	for _, row := range roster.Rows {
		if row.Install.RepositoryID != 43 || row.ReadID == "" {
			t.Errorf("row of run %s in repository %d, ticket %q; want only repository 43's rows, each with a ticket",
				row.Install.RunUUID, row.Install.RepositoryID, row.ReadID)
		}
	}
	mu.Lock()
	first, second := asked[42], asked[43]
	mu.Unlock()
	if first != 1 || second != 1 {
		t.Errorf("installation token requests: %d for repository 42 and %d for repository 43; want one each, the failure shared by its rows", first, second)
	}
	for _, call := range f.callsSince(0) {
		if strings.HasPrefix(call, "/repos/example/grades/") {
			t.Errorf("GitHub read %s for repository 42, whose token request failed", call)
		}
	}
}

// More than 1,000 current admissions take turns: the roster selects at most 1,000, first each
// admission with no ticket, then the others by their newest ticket, oldest first, so an admission
// past the first 1,000 by run UUID still gets its ticket in its turn. Here runs 1 to 1,000 hold
// tickets of earlier rosters in the reverse of their rank order, run 1,000's the oldest and run 1's
// the newest, run 1,001 has none, and the budget allows two tip reads: they go to run 1,001 and
// then run 1,000, while run 1, first in rank order, waits for its turn. The admissions and the
// earlier tickets are written to the store directly, so the test stays fast.
func TestOrdinaryGradeRosterTurnsOverMoreThanAThousandAdmissions(t *testing.T) {
	t.Parallel()
	const admissions = 1001
	f := newRosterFixture(t, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	batch := &pgx.Batch{}
	for run := 1; run <= admissions; run++ {
		claim := ordinaryGradeTestInstallClaim(at)
		install := claim.Install
		install.RunUUID = fmt.Sprintf("%032x", run)
		install.Ref = fmt.Sprintf("refs/heads/sample-%d", run)
		install.Push.EventID += int64(run)
		batch.Queue(`insert into ordinary_grade_install_bindings (run_uuid, experiment_id, mlflow_experiment_id, repository, repository_id, ref)
			values ($1, $2, $3, $4, $5, $6)`, install.RunUUID, install.ExperimentID, install.MLflowExperimentID, install.Repository,
			install.RepositoryID, install.Ref)
		batch.Queue(`insert into ordinary_grade_installs (run_uuid, operation_id, mode, repository_id, event_id, pushed_at, actor, install,
			installation_id, protected_workflow, protected_workflow_ref, event_type) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			install.RunUUID, install.OperationKey(), string(install.Mode), install.RepositoryID, install.Push.EventID, install.Push.At(),
			claim.Actor, install, claim.InstallationID, claim.ProtectedWorkflow, claim.ProtectedWorkflowRef, claim.EventType)
	}
	if err := f.st.Pool.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatal(err)
	}
	last := fmt.Sprintf("%032x", admissions)
	// The roster reads only an earlier ticket's expiry.
	if _, err := f.st.Pool.Exec(t.Context(), `insert into ordinary_grade_observations (observation_id, admission_id, scope, envelope, expires_at)
		select gen_random_uuid()::text, admission_id, '\x01'::bytea, '\x01'::bytea,
			now() + interval '10 minutes' + row_number() over (order by run_uuid desc) * interval '1 millisecond'
		from ordinary_grade_installs where run_uuid <> $1`, last); err != nil {
		t.Fatal(err)
	}
	f.seedBudget(t, 5002)
	head := ordinaryGradeTestInstallClaim(at).Install.Push.After
	f.upstream = func(uri string) (int, string) {
		branch, ok := strings.CutPrefix(uri, "/repos/example/grades/git/ref/heads/")
		if !ok {
			return http.StatusNotFound, ""
		}
		return http.StatusOK, fmt.Sprintf(`{"ref":"refs/heads/%s","object":{"type":"commit","sha":"%s"}}`, branch, head)
	}
	roster, _ := f.roster(t)
	var runs []string
	for _, row := range roster.Rows {
		runs = append(runs, row.Install.RunUUID)
		if row.ReadID == "" {
			t.Errorf("listed run %s has no ticket", row.Install.RunUUID)
		}
	}
	if want := []string{"000000000000000000000000000003e8", "000000000000000000000000000003e9"}; !slices.Equal(runs, want) {
		t.Errorf("roster over %d admissions with two tip reads listed runs %v; want %v: run 1,001 has no ticket yet, and run 1,000's is the oldest",
			admissions, runs, want)
	}
	if roster.PendingEvidenceUnavailable || roster.OldestDeferred != nil {
		t.Errorf("roster flag %t, oldest_deferred %+v; want neither: the budget deferred the rest", roster.PendingEvidenceUnavailable, roster.OldestDeferred)
	}
	calls := f.callsSince(0)
	slices.Sort(calls)
	if want := []string{"/repos/example/grades/git/ref/heads/sample-1000", "/repos/example/grades/git/ref/heads/sample-1001"}; !slices.Equal(calls, want) {
		t.Errorf("roster read %v; want the tips of runs 1,000 and 1,001: %v", calls, want)
	}
}

// The roster reads a repository by the name its admission stored only while GitHub, answering the
// token request for the admission's repository ID, still names that repository so, compared without
// regard to case, as an admission compares it. A repository renamed since its admission, whose old
// name another repository can hold now, gets no row and sets pending_evidence_unavailable, and the
// roster reads nothing under the old name. A token answer that names no repository is the same
// unknown evidence. The other repository's row keeps its ticket.
func TestOrdinaryGradeRosterRefusesARenamedRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// named is the name the token source reports for repository 42.
		named string
	}{
		{name: "renamed", named: "example/renamed"},
		{name: "token names no repository", named: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
				sources.RepositoryToken = func(_ context.Context, _, repositoryID int64) (string, string, error) {
					if repositoryID == 42 {
						return transportToken, tc.named, nil
					}
					return transportToken, "Example/Second", nil
				}
			})
			refs := f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), 2)
			upstream := f.upstream
			f.upstream = func(uri string) (int, string) {
				if uri == refs[0] {
					// Another repository holds example/grades now, at a tip of its own.
					return http.StatusOK, fmt.Sprintf(`{"ref":"refs/heads/sample-1","object":{"type":"commit","sha":"%s"}}`, strings.Repeat("9", 40))
				}
				return upstream(uri)
			}
			f.seedBudget(t, 6000)
			roster, _ := f.roster(t)
			if len(roster.Rows) != 1 || roster.Rows[0].Install.RepositoryID != 43 || roster.Rows[0].ReadID == "" || !roster.PendingEvidenceUnavailable {
				t.Errorf("roster with repository 42 named %q = %d rows %+v, flag %t; want only repository 43's row, with a ticket, and the flag",
					tc.named, len(roster.Rows), roster.Rows, roster.PendingEvidenceUnavailable)
			}
			if calls, want := f.callsSince(0), []string{"/repos/example/second/git/ref/heads/sample-2"}; !slices.Equal(calls, want) {
				t.Errorf("roster read %v; want only %v, nothing under the name example/grades", calls, want)
			}
		})
	}
}
