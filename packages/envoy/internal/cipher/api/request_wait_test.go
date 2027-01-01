package api_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func newHoldServer(t *testing.T) (*testServer, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.New(time.Now())
	return newTestServerOf(t, "", fake, testwait.BoundArm(t), func(*api.Deps) {}), fake
}

func (ts *testServer) otherBroker(t *testing.T) *requests.Machine {
	t.Helper()
	st, err := store.Open(context.Background(), ts.Store.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open a second store on the test schema: %v", err)
	}
	t.Cleanup(st.Close)
	return &requests.Machine{
		Store: st, Policy: ts.machine.Policy, Secrets: ts.machine.Secrets, PendingTTL: ts.machine.PendingTTL,
		Audience: ts.URL, Skew: time.Minute,
	}
}

func (ts *testServer) pendingRequest(t *testing.T) (enrollmentID string, key *ecdsa.PrivateKey, asked approverAnswer) {
	t.Helper()
	enrollmentID, key = ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	asked = ts.ask(t, key, enrollmentID, "DEEL_API_KEY")
	if asked.State != "pending" || asked.RecordID == nil {
		t.Fatalf("POST /v1/requests = %+v, want a pending request with a record", asked)
	}
	return enrollmentID, key, asked
}

func (ts *testServer) decideOnThePage(t *testing.T, machine *requests.Machine, recordID string, approve bool) error {
	t.Helper()
	secret := "decides " + t.Name()
	ts.pageSession(t, testApprover, secret, &store.IssuerSubject{Issuer: "https://accounts.google.com", Subject: "sub-" + testApprover})
	_, digest, err := machine.RecordScope(t.Context(), recordID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = machine.ApplyPageDecision(context.Background(), recordID, approve, store.BrowserSessionRef{Hash: sha256.Sum256([]byte(secret)), Login: testApprover}, digest)
	return err
}

type heldRead struct {
	answered <-chan heldAnswer
	cut      context.CancelFunc
}

type heldAnswer struct {
	status int
	body   []byte
	err    error
}

func (ts *testServer) startRead(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, path, query string) heldRead {
	t.Helper()
	p, err := proof.Sign(key, enrollmentID, http.MethodGet, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	target := ts.URL + path
	if query != "" {
		target += "?" + query
	}
	ctx, cut := context.WithCancel(testwait.Context(t))
	t.Cleanup(cut)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Proof", p)
	answered := make(chan heldAnswer, 1)
	go func() {
		resp, err := http.DefaultClient.Do(request)
		if err != nil {
			answered <- heldAnswer{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		answered <- heldAnswer{status: resp.StatusCode, body: body, err: err}
	}()
	return heldRead{answered: answered, cut: cut}
}

func answerAtStep(t *testing.T, fake *clocktest.Fake, read heldRead, what string) heldAnswer {
	t.Helper()
	next := nextOf(t, fake, read)
	switch {
	case next.answer == nil:
		t.Fatalf("%s: the read armed another step, at %s, want its answer", what, next.step)
	case next.answer.err != nil:
		t.Fatalf("%s: the read ended with %v, want the broker's answer", what, next.answer.err)
	}
	return *next.answer
}

func (r heldRead) gaveUp(t *testing.T, what string) {
	t.Helper()
	r.cut()
	if got := testwait.Receive(t, what+" to end with its caller", r.answered); got.status != 0 {
		t.Fatalf("%s answered %d %s before its caller went away, want the read still running", what, got.status, got.body)
	}
}

type stepOrAnswer struct {
	step   time.Time
	answer *heldAnswer
}

func nextOf(t *testing.T, fake *clocktest.Fake, read heldRead) stepOrAnswer {
	t.Helper()
	return testwait.Until(t, "the held read to arm its next step or answer", func() (stepOrAnswer, bool) {
		select {
		case got := <-read.answered:
			return stepOrAnswer{answer: &got}, true
		default:
		}
		if armed := fake.Armed(); len(armed) > 0 {
			return stepOrAnswer{step: armed[0]}, true
		}
		return stepOrAnswer{}, false
	})
}

func heldStep(t *testing.T, fake *clocktest.Fake, read heldRead) time.Time {
	t.Helper()
	next := nextOf(t, fake, read)
	if next.answer != nil {
		t.Fatalf("the read answered %d %s (%v) while its request was pending, want it held with a step armed",
			next.answer.status, next.answer.body, next.answer.err)
	}
	return next.step
}

func heldToTheEnd(t *testing.T, fake *clocktest.Fake, read heldRead) ([]time.Time, heldAnswer) {
	t.Helper()
	var steps []time.Time
	for {
		next := nextOf(t, fake, read)
		if next.answer != nil {
			if next.answer.err != nil {
				t.Fatalf("the held read ended with %v after steps %v, want the broker's answer", next.answer.err, steps)
			}
			return steps, *next.answer
		}
		steps = append(steps, next.step)
		fake.Set(next.step)
	}
}

func endsAt(t *testing.T, steps []time.Time, end time.Time, why string) {
	t.Helper()
	if len(steps) == 0 || !steps[len(steps)-1].Equal(end) || slices.ContainsFunc(steps, end.Before) {
		t.Fatalf("the held read armed steps %v, want its last at %s and none past it: %s", steps, end, why)
	}
}

func TestReadRequestWaitsForTheDecision(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		approve bool
		state   string
	}{
		{name: "approved", approve: true, state: "granted"},
		{name: "denied", approve: false, state: "denied"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ts, fake := newHoldServer(t)
			enrollmentID, key, asked := ts.pendingRequest(t)
			other := ts.otherBroker(t)

			read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait=10")
			step := heldStep(t, fake, read)
			decided := fake.Now()
			if err := ts.decideOnThePage(t, other, *asked.RecordID, row.approve); err != nil {
				t.Fatalf("the other broker's decision: %v", err)
			}
			if lag := step.Sub(decided); lag >= time.Second {
				t.Fatalf("GET /v1/requests/{id}?wait=10 reads again %s after the decision, want under 1 s", lag)
			}
			fake.Set(step)
			got := answerAtStep(t, fake, read, "GET /v1/requests/{id}?wait=10 to answer the decision at its next step")
			if got.status != http.StatusOK {
				t.Fatalf("GET /v1/requests/{id}?wait=10 = %d: %s", got.status, got.body)
			}
			status := decode[wireRequestStatus](t, got.body)
			if status.State != row.state || (row.state == "granted") != (status.GrantID != nil) {
				t.Fatalf("GET /v1/requests/{id}?wait=10 = %s, want state %q (a grant_id only once granted): held until the decision", got.body, row.state)
			}
		})
	}
}

func TestReadRequestWaitEndsPending(t *testing.T) {
	t.Parallel()
	ts, fake := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)
	arrived := fake.Now()
	read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait=2")
	steps, got := heldToTheEnd(t, fake, read)
	if got.status != http.StatusOK {
		t.Fatalf("GET /v1/requests/{id}?wait=2 = %d: %s", got.status, got.body)
	}
	if status := decode[wireRequestStatus](t, got.body); status.State != "pending" {
		t.Fatalf("GET /v1/requests/{id}?wait=2 = %s, want pending: nobody decided it", got.body)
	}
	endsAt(t, steps, arrived.Add(2*time.Second), "a read that asked two seconds is held two seconds from its arrival")
}

// If this test fails because it is brittle, delete it.
func TestReadRequestWaitEndsAtTheJudgesHandOver(t *testing.T) {
	t.Parallel()
	ts, fake := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)
	if _, err := ts.Store.Pool.Exec(context.Background(), `update requests set judge_until = now() + interval '1 hour' where id=$1`, asked.RequestID); err != nil {
		t.Fatalf("hold the request for the judge: %v", err)
	}
	arrived := fake.Now()
	read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait=4")
	step := heldStep(t, fake, read)
	if _, err := ts.Store.Pool.Exec(context.Background(), `update requests set judge_until = now() - interval '1 second' where id=$1`, asked.RequestID); err != nil {
		t.Fatalf("end the judge's hold: %v", err)
	}
	fake.Set(step)
	got := answerAtStep(t, fake, read, "GET /v1/requests/{id}?wait=4 to answer at the step after the judge's hold ran out")
	if got.status != http.StatusOK {
		t.Fatalf("GET /v1/requests/{id}?wait=4 = %d: %s", got.status, got.body)
	}
	if status := decode[wireRequestStatus](t, got.body); status.State != "pending" || strings.Contains(string(got.body), `"judge_deciding":true`) {
		t.Fatalf("GET /v1/requests/{id}?wait=4 = %s, want pending and no longer judge_deciding: the judge's hold ran out", got.body)
	}
	if end := arrived.Add(4 * time.Second); !step.Before(end) {
		t.Fatalf("GET /v1/requests/{id}?wait=4 read again at %s, want the step after the hand-over, before the wait's end at %s", step, end)
	}
}

// If this test fails because it is brittle, delete it.
func TestReadRequestWaitRefusesBadInput(t *testing.T) {
	t.Parallel()
	ts, fake := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)
	for _, wait := range []string{strconv.Itoa(record.MaxRequestWaitSeconds + 1), "x", "0", "-1", "1.5"} {
		read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait="+wait)
		got := answerAtStep(t, fake, read, "GET /v1/requests/{id}?wait="+wait+" to be refused")
		if got.status != http.StatusBadRequest || decode[wireError](t, got.body).Code != "REQUEST_WAIT_INPUT" {
			t.Errorf("GET /v1/requests/{id}?wait=%s = %d %s, want 400 REQUEST_WAIT_INPUT", wait, got.status, got.body)
		}
		if armed := fake.Armed(); len(armed) != 0 {
			t.Errorf("GET /v1/requests/{id}?wait=%s left steps %v armed, want the refusal before any read", wait, armed)
		}
	}
}

func TestReadRequestWaitAnswersAFailedStoreUnavailable(t *testing.T) {
	t.Parallel()
	ts, fake := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)
	ctx := context.Background()
	path := "/v1/requests/" + asked.RequestID

	read := ts.startRead(t, key, enrollmentID, path, "wait=10")
	step := heldStep(t, fake, read)
	if _, err := ts.Store.Pool.Exec(ctx, `alter table requests rename to requests_away`); err != nil {
		t.Fatalf("rename the requests table away: %v", err)
	}
	fake.Set(step)
	got := answerAtStep(t, fake, read, "GET /v1/requests/{id}?wait=10 to answer the store's failure at its next step")
	if got.status != http.StatusServiceUnavailable || decode[wireError](t, got.body).Code != "DATABASE_UNAVAILABLE" {
		t.Fatalf("GET /v1/requests/{id}?wait=10 while the store fails = %d %s, want 503 DATABASE_UNAVAILABLE", got.status, got.body)
	}

	if _, err := ts.Store.Pool.Exec(ctx, `alter table requests_away rename to requests`); err != nil {
		t.Fatalf("rename the requests table back: %v", err)
	}
	read = ts.startRead(t, key, enrollmentID, path, "wait=10")
	step = heldStep(t, fake, read)
	if err := ts.decideOnThePage(t, ts.machine, *asked.RecordID, true); err != nil {
		t.Fatalf("approve the request once the store is back: %v", err)
	}
	fake.Set(step)
	got = answerAtStep(t, fake, read, "GET /v1/requests/{id}?wait=10 to answer the approval once the store is back")
	if got.status != http.StatusOK || decode[wireRequestStatus](t, got.body).State != "granted" {
		t.Fatalf("GET /v1/requests/{id}?wait=10 once the store is back = %d %s, want 200 granted", got.status, got.body)
	}
}

func TestReadRequestWaitEndsWhenTheRequestMoves(t *testing.T) {
	t.Parallel()
	ts, fake := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)
	successor, _ := ts.newSessionEnrollment(t, "successor-"+t.Name(), testApprover)

	arrived := fake.Now()
	read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait=5")
	step := heldStep(t, fake, read)
	if _, err := ts.Store.Pool.Exec(context.Background(), `update requests set enrollment_id=$1 where id=$2`, successor, asked.RequestID); err != nil {
		t.Fatalf("move the request to the successor: %v", err)
	}
	fake.Set(step)
	got := answerAtStep(t, fake, read, "GET /v1/requests/{id}?wait=5 to answer at the step after the move")
	if got.status != http.StatusForbidden || decode[wireError](t, got.body).Code != "NOT_YOURS" {
		t.Fatalf("GET /v1/requests/{id}?wait=5 of a request moved away = %d %s, want 403 NOT_YOURS", got.status, got.body)
	}
	if end := arrived.Add(5 * time.Second); !step.Before(end) {
		t.Fatalf("GET /v1/requests/{id}?wait=5 read again at %s, want the step after the move, before the wait's end at %s", step, end)
	}
}

// failsOnce is a store that answers each read of the counts of losses but the one that fails names.
type failsOnce struct {
	*store.Store
	reads, fails atomic.Int64
}

func (f *failsOnce) AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error) {
	if f.reads.Add(1) == f.fails.Load() {
		return nil, errors.New("the store failed once")
	}
	return f.Store.AccessCounts(ctx, names)
}

// heldReadRig is the copy of the broker that is not told of a loss. It has Dispatch's answers in its memory,
// by the clock that its held reads step on. holder and sibling are two sessions of testApprover whose
// credentials name PRIV, and request is holder's, for a reason of PRIV.
type heldReadRig struct {
	ts              *testServer
	fake            *clocktest.Fake
	stand           *projectaccesstest.Server
	kept            *failsOnce
	holder, sibling enrolled
	request         string
}

func newHeldReadRig(t *testing.T) *heldReadRig {
	t.Helper()
	r := &heldReadRig{
		fake:  clocktest.New(time.Now()),
		stand: projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"PRIV": privateTo(testApprover, hiddenInsider)}, nil),
	}
	r.ts = newTestServerOf(t, "", heldReadsOnFake{r.fake}, testwait.BoundArm(t), func(d *api.Deps) {
		client := projectaccess.New(r.stand.URL, r.stand.Account, nil)
		client.UseClock(r.fake.Now)
		r.kept = &failsOnce{Store: d.Machine.Store}
		client.Keep(r.kept, nil, nil)
		d.Machine.Projects = client
	})
	r.holder, r.sibling = r.ts.sessionAs(t, "holder", testApprover, "PRIV"), r.ts.sessionAs(t, "sibling", testApprover, "PRIV")
	r.request = r.ts.askWith(t, r.holder, privReason, "SHARED_KEY", "pending").RequestID
	return r
}

func privateTo(people ...string) projectaccesstest.Row {
	return projectaccesstest.Row{Visibility: "private", Owner: "owner@example.com", Listed: people}
}

// loses has Dispatch take person off the list of PRIV, and stores the loss.
func (r *heldReadRig) loses(t *testing.T, person string) {
	t.Helper()
	r.stand.SetRow("PRIV", privateTo(slices.DeleteFunc([]string{testApprover, hiddenInsider}, func(listed string) bool { return listed == person })...))
	r.ts.loses(t, newLoss(person, "PRIV"))
}

// requireUnknown wants got to be the answer that reader gets for an id no request has.
func (r *heldReadRig) requireUnknown(t *testing.T, reader enrolled, got answerRead) {
	t.Helper()
	answers := map[string]answerRead{
		"the read":                      got,
		"a read of an id of no request": r.ts.as(t, reader, http.MethodGet, "/v1/requests/"+uuid.NewString()),
	}
	requireSameAnswers(t, "a read after the loss", answers)
	requireAnswered(t, "the read", got, http.StatusNotFound, "NOT_FOUND")
}

func TestAHeldReadIsCheckedAgainWhenItsWaitEnds(t *testing.T) {
	t.Parallel()
	const wait = 12 * time.Second
	for _, row := range []struct {
		name   string
		loses  string
		hidden bool
	}{
		{name: "the person of a session that does not hold the request loses the project", loses: testApprover, hidden: true},
		{name: "somebody else loses the project", loses: hiddenInsider},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldReadRig(t)
			ends := r.fake.Now().Add(wait)
			read := r.ts.startRead(t, r.sibling.key, r.sibling.id, "/v1/requests/"+r.request, "wait="+strconv.Itoa(int(wait/time.Second)))
			heldStep(t, r.fake, read)
			asked := r.stand.Calls()
			r.loses(t, row.loses)
			steps, got := heldToTheEnd(t, r.fake, read)
			endsAt(t, steps, ends, "the request stays pending, so the read is held for its whole wait")
			if row.hidden {
				r.requireUnknown(t, r.sibling, answerOf(t, got.status, got.body))
				return
			}
			if status := decode[wireRequestStatus](t, got.body); got.status != http.StatusOK || status.State != "pending" || status.RecordID == nil {
				t.Errorf("the held read after the loss = %d %s; want 200 with the pending request", got.status, got.body)
			}
			if calls := r.stand.Calls(); calls != asked {
				t.Errorf("Dispatch was asked %d times at the end of the wait; want 0, since the copy remembers the answers", calls-asked)
			}
		})
	}
}

// TestAHeldReadAfterALossDoesNotSayThatTheRequestMoved is the loss and then the request's move to a session
// of somebody else, both while the read waits.
func TestAHeldReadAfterALossDoesNotSayThatTheRequestMoved(t *testing.T) {
	t.Parallel()
	r := newHeldReadRig(t)
	successor := r.ts.sessionAs(t, "successor", hiddenInsider, "PRIV")
	read := r.ts.startRead(t, r.sibling.key, r.sibling.id, "/v1/requests/"+r.request, "wait=5")
	step := heldStep(t, r.fake, read)
	r.loses(t, testApprover)
	if _, err := r.ts.Store.Pool.Exec(t.Context(), `update requests set enrollment_id=$1 where id=$2`, successor.id, r.request); err != nil {
		t.Fatalf("move the request to the successor: %v", err)
	}
	r.fake.Set(step)
	got := answerAtStep(t, r.fake, read, "the held read to answer at the step after the move")
	r.requireUnknown(t, r.sibling, answerOf(t, got.status, got.body))
}

// TestALossDuringTheCheckOfARequestLeavesItUnknown is a read by a session of somebody else, whose person
// has a loss of access stored while Dispatch's answer is on its way. The store fails at the second look at
// the counts after that.
func TestALossDuringTheCheckOfARequestLeavesItUnknown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, person string
		status       int
		code         string
	}{
		{name: "a request that is hidden from the session all along", person: hiddenOutsider, status: http.StatusNotFound, code: "NOT_FOUND"},
		{name: "a request that the session is told is not its own", person: hiddenInsider, status: http.StatusForbidden, code: "NOT_YOURS"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldReadRig(t)
			reader, path := r.ts.sessionAs(t, "reader", row.person, "PRIV"), "/v1/requests/"+r.request
			requireAnswered(t, "the read before the loss", r.ts.as(t, reader, http.MethodGet, path), row.status, row.code)
			r.fake.Advance(projectaccess.CacheTTL)
			r.stand.WhileOnItsWay("PRIV", func() {
				r.loses(t, row.person)
				r.kept.fails.Store(r.kept.reads.Load() + 2)
			})
			got := r.ts.as(t, reader, http.MethodGet, path)
			if r.kept.fails.Load() == 0 {
				t.Error("the read asked Dispatch nothing about PRIV, so no loss came")
			}
			r.requireUnknown(t, reader, got)
		})
	}
}

// TestAHeldReadLeftDuringTheCheckAfterItsWaitIsNoFailure is a caller that goes away while Dispatch is
// asked, after the wait, whether the session still sees the request.
func TestAHeldReadLeftDuringTheCheckAfterItsWaitIsNoFailure(t *testing.T) {
	t.Parallel()
	r := newHeldReadRig(t)
	read := r.ts.startRead(t, r.sibling.key, r.sibling.id, "/v1/requests/"+r.request, "wait=1")
	heldStep(t, r.fake, read)
	r.loses(t, testApprover)
	r.stand.SetStall(24 * time.Hour)
	asked := r.stand.Calls()
	testwait.Until(t, "the check after the wait to ask Dispatch", func() (int, bool) {
		if armed := r.fake.Armed(); len(armed) > 0 {
			r.fake.Set(armed[0])
		}
		calls := r.stand.Calls()
		return calls, calls > asked
	})
	read.gaveUp(t, "GET /v1/requests/{id}?wait=1")
	if n := r.ts.counted(t, readCancelled); n != 1 {
		t.Errorf("broker_answers_total{%s} = %d, want 1: the read its caller ended", readCancelled, n)
	}
	if n := r.ts.answersCounted(t, readFailed); n != 0 {
		t.Errorf("broker_answers_total{%s} = %d, want 0: a caller that went away is no failure", readFailed, n)
	}
}

type ownerAndStateTracer struct {
	armed       atomic.Bool
	seen        atomic.Int32
	second      chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
}

func (tr *ownerAndStateTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if tr.armed.Load() && strings.Contains(data.SQL, "r.state = 'pending' and r.judge_until > now()") {
		if tr.seen.Add(1) == 2 {
			select {
			case tr.second <- struct{}{}:
			default:
			}
			select {
			case <-tr.release:
			case <-ctx.Done():
			}
		}
	}
	return ctx
}

func (*ownerAndStateTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *ownerAndStateTracer) unblock() { tr.releaseOnce.Do(func() { close(tr.release) }) }

// If this test fails because it is brittle, delete it.
func TestAHeldReadStepsOnTheDefaultClock(t *testing.T) {
	t.Parallel()
	tracer := &ownerAndStateTracer{second: make(chan struct{}, 1), release: make(chan struct{})}
	ts := newTestServerOf(t, "", nil, nil, func(d *api.Deps) {
		traced, err := store.Open(testwait.Context(t), d.Machine.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = tracer })
		if err != nil {
			t.Fatalf("open a traced store on the test schema: %v", err)
		}
		t.Cleanup(traced.Close)
		d.Machine.Store = traced
	})
	t.Cleanup(tracer.unblock)
	enrollmentID, key, asked := ts.pendingRequest(t)

	tracer.armed.Store(true)
	read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait="+strconv.Itoa(record.MaxRequestWaitSeconds))
	select {
	case <-tracer.second:
	case got := <-read.answered:
		t.Fatalf("GET /v1/requests/{id}?wait=%d answered %d %s (%v) before it read its request a second time, want it held and stepping on the default clock",
			record.MaxRequestWaitSeconds, got.status, got.body, got.err)
	case <-testwait.Context(t).Done():
		t.Fatalf("gave up waiting for GET /v1/requests/{id}?wait=%d to read its request a second time on the default clock", record.MaxRequestWaitSeconds)
	}
	if err := ts.decideOnThePage(t, ts.machine, *asked.RecordID, false); err != nil {
		t.Fatalf("deny the request while its read is held: %v", err)
	}
	tracer.unblock()
	got := testwait.Receive(t, "GET /v1/requests/{id}?wait=20 to answer denied after stepping on the default clock", read.answered)
	if got.err != nil || got.status != http.StatusOK || decode[wireRequestStatus](t, got.body).State != "denied" {
		t.Fatalf("GET /v1/requests/{id}?wait=%d = %d %s (%v), want 200 denied: the decision made while it stepped", record.MaxRequestWaitSeconds, got.status, got.body, got.err)
	}
}

func (ts *testServer) counted(t *testing.T, labels string) int {
	t.Helper()
	return testwait.Until(t, "broker_answers_total{"+labels+"} to count the answer", func() (int, bool) {
		n := ts.answersCounted(t, labels)
		return n, n > 0
	})
}

func (ts *testServer) lockHeld(t *testing.T, table string) (holder pgx.Tx, release func()) {
	t.Helper()
	tx, err := ts.Store.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatalf("begin the lock of the %s table: %v", table, err)
	}
	release = sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
	t.Cleanup(release)
	if _, err := tx.Exec(testwait.Context(t), "lock table "+table+" in access exclusive mode"); err != nil {
		t.Fatalf("lock the %s table: %v", table, err)
	}
	return tx, release
}

const (
	readCancelled        = `outcome="cancelled",code="HTTP_503",caller_class="session"`
	readFailed           = `outcome="failed",code="HTTP_503",caller_class="session"`
	proofCheckFailed     = `outcome="failed",code="HTTP_503",caller_class="unauthenticated"`
	readFailedLine       = "broker: read request failed"
	proofCheckFailedLine = "broker: verify proof failed"
)

func requireFailed(t *testing.T, ts *testServer, capture *logtest.Recorder, failed, line, why string) {
	t.Helper()
	if n := ts.counted(t, failed); n != 1 {
		t.Fatalf("broker_answers_total{%s} = %d, want 1: %s", failed, n, why)
	}
	logged := false
	for _, r := range capture.Records() {
		logged = logged || (r.Level == slog.LevelError && r.Message == line)
	}
	if !logged {
		t.Errorf("no `%s` line at ERROR; want one: %s", line, why)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestReadRequestWaitEndedByItsCallerIsNoFailure(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts, fake := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)

	arrived := fake.Now()
	read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait=10")
	for step := heldStep(t, fake, read); !step.After(arrived.Add(time.Second)); step = heldStep(t, fake, read) {
		fake.Set(step)
	}
	read.gaveUp(t, "GET /v1/requests/{id}?wait=10")
	if n := ts.counted(t, readCancelled); n != 1 {
		t.Fatalf("broker_answers_total{%s} = %d, want 1: the read its caller ended", readCancelled, n)
	}
	if n := ts.answersCounted(t, readFailed); n != 0 {
		t.Errorf("broker_answers_total{%s} = %d, want 0: a caller that went away is no failure", readFailed, n)
	}
	for _, r := range capture.Records() {
		if strings.Contains(r.Message, "read request") {
			t.Errorf("the read its caller ended logged %q at %s, want no line", r.Message, r.Level)
		}
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestReadRequestWaitStalledPastItsWaitIsAFailure(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts, fake := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)

	arrived := fake.Now()
	read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait=1")
	step := heldStep(t, fake, read)
	holder, _ := ts.lockHeld(t, "requests")
	fake.Set(step)
	storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1)
	fake.Set(arrived.Add(3 * time.Second))
	read.gaveUp(t, "GET /v1/requests/{id}?wait=1")
	requireFailed(t, ts, capture, readFailed, readFailedLine, "a store that stalled past the read's wait failed")
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestReadRequestWithNoWaitEndedByItsCallerIsAFailure(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts, _ := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)

	holder, _ := ts.lockHeld(t, "requests")
	read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "")
	storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1)
	read.gaveUp(t, "GET /v1/requests/{id}")
	requireFailed(t, ts, capture, readFailed, readFailedLine, "a read with no wait owed its answer at once")
}

func TestReadRequestWaitCountsFromItsArrival(t *testing.T) {
	t.Parallel()
	ts, fake := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)

	holder, release := ts.lockHeld(t, "enrollments")
	arrived := fake.Now()
	read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait=2")
	storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1)
	fake.Advance(time.Second)
	release()
	steps, got := heldToTheEnd(t, fake, read)
	if got.status != http.StatusOK || decode[wireRequestStatus](t, got.body).State != "pending" {
		t.Fatalf("GET /v1/requests/{id}?wait=2 = %d %s, want 200 pending", got.status, got.body)
	}
	endsAt(t, steps, arrived.Add(2*time.Second), "with its proof check stalled a second, the wait still counts from its arrival")
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestReadRequestOwedTimeCountsFromItsArrival(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts, fake := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)

	requestsHolder, _ := ts.lockHeld(t, "requests")
	enrollmentsHolder, releaseEnrollments := ts.lockHeld(t, "enrollments")
	arrived := fake.Now()
	read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait=1")
	storetest.AwaitLockWaiters(t, ts.Store.Pool, enrollmentsHolder, 1)
	fake.Advance(time.Second)
	releaseEnrollments()
	storetest.AwaitLockWaiters(t, ts.Store.Pool, requestsHolder, 1)
	fake.Set(arrived.Add(2 * time.Second))
	read.gaveUp(t, "GET /v1/requests/{id}?wait=1")
	requireFailed(t, ts, capture, readFailed, readFailedLine, "the caller gave up at 2 s, past the 1.5 s its read owed its answer by, counted from its arrival")
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestReadRequestWaitEndedDuringItsProofCheckIsAFailure(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts, _ := newHoldServer(t)
	enrollmentID, key, asked := ts.pendingRequest(t)

	holder, _ := ts.lockHeld(t, "enrollments")
	read := ts.startRead(t, key, enrollmentID, "/v1/requests/"+asked.RequestID, "wait=5")
	storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1)
	read.gaveUp(t, "GET /v1/requests/{id}?wait=5")
	requireFailed(t, ts, capture, proofCheckFailed, proofCheckFailedLine, "the caller left while its proof was being checked, inside its wait")
	for _, r := range capture.Records() {
		if r.Message == readFailedLine {
			t.Errorf("logged %q; want the proof check's line alone: the request did not reach the read", r.Message)
		}
	}
}
