package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// otherPersonsSecret is an agent-tier secret another person than the fixture's operator owns, so
// the operator's session would have to have that person approve it.
const otherPersonsSecret = "OTHER_PERSON_KEY"

// TestASignInOffBrokerDeniesAtOnceEveryNameThatWouldWait: each way a name comes to need a
// person's approval — the secret's own human tier, another person's agent-tier secret, a shared
// human-tier secret, a name the session's operator withheld from it — is denied at once on a
// broker that signs nobody in, with a reason or without one: no record for anyone's page, no
// grant, no hand-over to the judge, and a detail naming the secret and the setting, so the
// session is not told to ask again with a reason that would change nothing. The same request on
// a broker that signs people in waits for its approver, which is what makes the denial the
// switch's doing and not the name's.
// If this test fails because it is brittle, delete it.
func TestASignInOffBrokerDeniesAtOnceEveryNameThatWouldWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, secret, reason string
		withheld             bool
	}{
		{name: "a human-tier credential", secret: "DEEL_API_KEY", reason: "rotating the key"},
		{name: "a human-tier credential asked for with no reason", secret: "DEEL_API_KEY"},
		{name: "another person's agent-tier credential", secret: otherPersonsSecret, reason: "reading the other person's key"},
		{name: "a shared human-tier credential", secret: "SHARED_KEY", reason: "reading the shared key"},
		{name: "a name the session's operator withheld from it", secret: "AUTO_TOKEN", reason: "taking it back", withheld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			m, enr, key, _ := newFixture(t)
			retag(t, m, policytest.Secret(otherPersonsSecret, otherPerson, policy.TierAgent, "other-person-v1"))
			if tc.withheld {
				withholdFromSession(t, m, enr, key, tc.secret)
			}
			var judged []PendingRequest
			m.Judge = func(p PendingRequest) { judged = append(judged, p) }
			setSignIn(t, m, false)

			req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, tc.reason, tc.secret), "")
			if err != nil {
				t.Fatalf("Create(%s): %v", tc.secret, err)
			}
			want := tc.secret + ": " + policy.ReasonSignInOff
			if req.State != "denied" || req.GrantID != nil || req.RecordID != nil || req.Detail == nil || *req.Detail != want {
				t.Fatalf("Create(%s) = %+v (detail %v); want it denied with no grant and no record, reading %q", tc.secret, req, req.Detail, want)
			}
			if len(req.Secrets) != 1 || req.Secrets[0].Decision != policy.Deny {
				t.Fatalf("decisions = %+v; want %s decided %s", req.Secrets, tc.secret, policy.Deny)
			}
			if rows := recordRows(t, m); rows != 0 {
				t.Fatalf("credential_requests rows = %d, want 0: a broker nobody signs in to opens no card", rows)
			}
			if len(judged) != 0 {
				t.Fatalf("the judge was handed %+v; want nothing, since nothing waits", judged)
			}
			if state, _, _ := createdAudit(t, m, req.ID); state != "denied" {
				t.Fatalf("request.created audit state = %q, want denied", state)
			}

			setSignIn(t, m, true)
			reason := tc.reason
			if reason == "" {
				reason = "with a reason this time"
			}
			waiting, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, reason, tc.secret), "")
			if err != nil || waiting.State != "pending" || waiting.RecordID == nil {
				t.Fatalf("Create(%s) with sign-in on = %+v, %v; want it to wait for its approver", tc.secret, waiting, err)
			}
		})
	}
}

// TestASignInOffBrokerGrantsWhatThePolicyGrantsAtOnce: the operator's own agent-tier secret for
// the operator's session, and a service's own secret for a pod of that service, are granted and
// released on a broker that signs nobody in exactly as on one that does, and a request naming
// one of them beside a name that would wait is denied whole, naming the waiting one alone.
// If this test fails because it is brittle, delete it.
func TestASignInOffBrokerGrantsWhatThePolicyGrantsAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, enr, key, _ := newFixture(t)
	setSignIn(t, m, false)
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-"+t.Name())

	for name, ask := range map[string]struct {
		enrollment    string
		key           *ecdsa.PrivateKey
		secret, value string
	}{
		"the operator's own agent-tier secret": {enr, key, "AUTO_TOKEN", "auto-v1"},
		"a service's own secret for its pod":   {pod, podKey, "SERVICE_KEY", "service-v1"},
	} {
		granted, err := m.Create(ctx, fixturePrincipal(t, m, ask.enrollment), signRequest(t, m, ask.key, "", ask.secret), "")
		if err != nil || granted.State != "granted" || granted.GrantID == nil || granted.Detail != nil {
			t.Fatalf("%s: Create(%s) = %+v, %v; want it granted at once", name, ask.secret, granted, err)
		}
		if released, err := m.Values(ctx, *granted.GrantID, ask.enrollment, ReleaseCall{}); err != nil || released.Values[ask.secret] != ask.value {
			t.Fatalf("%s: Values = %v, %v; want %s=%s", name, released.Values, err, ask.secret, ask.value)
		}
	}

	both, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "both of them", "AUTO_TOKEN", "DEEL_API_KEY"), "")
	if err != nil {
		t.Fatalf("Create(AUTO_TOKEN, DEEL_API_KEY): %v", err)
	}
	want := "DEEL_API_KEY: " + policy.ReasonSignInOff
	if both.State != "denied" || both.GrantID != nil || both.Detail == nil || *both.Detail != want {
		t.Fatalf("Create(AUTO_TOKEN, DEEL_API_KEY) = %+v (detail %v); want it denied whole, reading %q", both, both.Detail, want)
	}
	if len(both.Secrets) != 2 || both.Secrets[0].Decision != policy.Automatic || both.Secrets[1].Decision != policy.Deny {
		t.Fatalf("decisions = %+v; want AUTO_TOKEN %s and DEEL_API_KEY %s", both.Secrets, policy.Automatic, policy.Deny)
	}
}

// anotherBroker is the public URL of a second broker sharing the fixture's database.
const anotherBroker = "https://another-broker.internal.example"

// TestTheSweepOfASignInOffBrokerDeniesWhatAnEarlierRunLeftPending: a database a broker with
// sign-in on wrote can hold requests still waiting for a person when the broker restarts with
// sign-in off, or while one replica of a rolling change still has it on. Nobody can sign in to
// decide them on this pod, so its sweep, at the committed policy head, denies each of them at once,
// naming the setting, closes its record with a denied event, writes its request.denied audit row
// and wakes its session, rather than leaving a link to a page that is gone in the approver's Inbox
// until the deadline.
// It does so whatever the database's clock says the request was written at, and for one written
// after a later generation turned sign-in on again and the next one off. A grant a person approved before is left as it
// was, and so is a request signed for another broker sharing the database, which that broker
// still lists. The control is the same sweep with sign-in on, which leaves every request pending.
// If this test fails because it is brittle, delete it.
func TestTheSweepOfASignInOffBrokerDeniesWhatAnEarlierRunLeftPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, enr, key, approver := newFixture(t)
	other, otherKey := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)
	owned, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "rotating the key", "DEEL_API_KEY"), "")
	if err != nil || owned.State != "pending" || owned.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want it pending", owned, err)
	}
	shared, err := m.Create(ctx, fixturePrincipal(t, m, other), signRequest(t, m, otherKey, "reading the shared key", "SHARED_KEY"), "")
	if err != nil || shared.State != "pending" || shared.RecordID == nil {
		t.Fatalf("Create(SHARED_KEY) = %+v, %v; want it pending", shared, err)
	}
	approved, err := m.Create(ctx, fixturePrincipal(t, m, other), signRequest(t, m, otherKey, "already approved", "DEEL_API_KEY"), "")
	if err != nil || approved.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY for the other box) = %+v, %v; want it pending", approved, err)
	}
	decided, err := m.ApplyDecision(ctx, *approved.RecordID, true, approver)
	if err != nil || decided.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v; want a grant", decided, err)
	}
	third, thirdKey := newEnrollment(t, m.Store, "session", "box-c-"+t.Name(), new(fixtureOperator), nil)
	m.Audience = anotherBroker
	foreign, err := m.Create(ctx, fixturePrincipal(t, m, third), signRequest(t, m, thirdKey, "asked of the other broker", "DEEL_API_KEY"), "")
	m.Audience = testAudience
	if err != nil || foreign.State != "pending" || foreign.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) for another broker = %+v, %v; want it pending", foreign, err)
	}

	var woken []wakeCall
	sweeper := &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool), Interval: time.Hour,
		Wake: func(_ context.Context, enrollmentID, requestID, state string) {
			woken = append(woken, wakeCall{enrollmentID, requestID, state})
		}}
	sweeper.Tick(ctx)
	for _, req := range []Request{owned, shared, foreign} {
		if got, err := m.Get(ctx, req.ID); err != nil || got.State != "pending" {
			t.Fatalf("with sign-in on, request %s after a sweep = %+v, %v; want still pending", req.ID, got, err)
		}
	}
	if len(woken) != 0 {
		t.Fatalf("with sign-in on, the sweep woke %+v; want no one", woken)
	}

	if _, err := m.Store.Pool.Exec(ctx, `update requests set created_at = now() + interval '1 hour' where id = $1`, owned.ID); err != nil {
		t.Fatalf("move %s's created_at ahead: %v", owned.ID, err)
	}
	setSignIn(t, m, false)
	sweeper.Tick(ctx)
	for _, req := range []Request{owned, shared} {
		got, err := m.Get(ctx, req.ID)
		if err != nil || got.State != "denied" || got.GrantID != nil || got.Detail == nil || *got.Detail != policy.ReasonSignInOff {
			t.Fatalf("with sign-in off, request %s after a sweep = %+v (detail %v), %v; want denied, reading %q", req.ID, got, got.Detail, err, policy.ReasonSignInOff)
		}
		var event string
		if err := m.Store.Pool.QueryRow(ctx, `select event from credential_request_events where record_id=$1`, *req.RecordID).Scan(&event); err != nil || event != "denied" {
			t.Fatalf("record %s's event = %q, %v; want denied", *req.RecordID, event, err)
		}
		if state, _, _ := createdAudit(t, m, req.ID); state != "pending" {
			t.Fatalf("request.created audit state = %q, want pending: the sweep adds a row, it rewrites none", state)
		}
		var audits int
		if err := m.Store.Pool.QueryRow(ctx, `select count(*) from audit where request_id=$1 and kind='request.denied'`, req.ID).Scan(&audits); err != nil || audits != 1 {
			t.Fatalf("request %s's request.denied audit rows = %d, %v; want 1", req.ID, audits, err)
		}
	}
	wantWoken := map[string]string{owned.ID: enr, shared.ID: other}
	for _, w := range woken {
		if want, ok := wantWoken[w.requestID]; !ok || w.state != "denied" || w.enrollmentID != want {
			t.Fatalf("the sweep woke %+v; want each of %v once, denied, and nothing else", woken, map[string]string{owned.ID: enr, shared.ID: other})
		}
		delete(wantWoken, w.requestID)
	}
	if len(wantWoken) != 0 {
		t.Fatalf("the sweep woke %+v; it never woke %v", woken, wantWoken)
	}
	if got, err := m.Get(ctx, foreign.ID); err != nil || got.State != "pending" {
		t.Fatalf("the request signed for another broker on this database = %+v, %v; want it left pending for that broker", got, err)
	}
	m.Audience = anotherBroker
	listed, err := m.PendingForApprover(ctx, approver, PendingStates{})
	m.Audience = testAudience
	if err != nil || len(listed) != 1 || listed[0].RecordID != *foreign.RecordID {
		t.Fatalf("the other broker's list for %s = %+v, %v; want its own record %s still there to decide", approver, listed, err, *foreign.RecordID)
	}
	if pending, err := m.PendingForApprover(ctx, approver, PendingStates{}); err != nil || len(pending) != 0 {
		t.Fatalf("PendingForApprover(%s) = %+v, %v; want nothing left to decide", approver, pending, err)
	}
	if released, err := m.Values(ctx, decided.GrantID, other, ReleaseCall{}); err != nil || released.Values["DEEL_API_KEY"] != "deel-v1" {
		t.Fatalf("Values of the grant approved before = %v, %v; want DEEL_API_KEY=deel-v1", released.Values, err)
	}
	woken = nil
	sweeper.Tick(ctx)
	if len(woken) != 0 {
		t.Fatalf("a second sweep woke %+v; want no one, nothing being pending", woken)
	}

	setSignIn(t, m, true)
	fresh, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "asked of a pod with sign-in on", "DEEL_API_KEY"), "")
	setSignIn(t, m, false)
	if err != nil || fresh.State != "pending" || fresh.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) on a pod with sign-in on = %+v, %v; want it pending", fresh, err)
	}
	sweeper.Tick(ctx)
	if got, err := m.Get(ctx, fresh.ID); err != nil || got.State != "denied" || len(woken) != 1 || woken[0].requestID != fresh.ID || woken[0].state != "denied" {
		t.Fatalf("the request a pod with sign-in on wrote while this pod runs = %+v, %v (woken %+v); want it denied at the next sweep, its session woken denied", got, err, woken)
	}
}

// TestAPageOpenedBeforeSignInWentOffDecidesNothing: a person has a request's page open when the
// policy that signs nobody in takes over. Their approval and their denial find no such record, as on
// a broker started into that policy, and the request stays as it was. The control is the next
// generation, with sign-in on, under which the same person approves it.
func TestAPageOpenedBeforeSignInWentOffDecidesNothing(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "rotating the key", "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want it pending", req, err)
	}
	setSignIn(t, m, false)
	for _, approve := range []bool{true, false} {
		if decision, err := m.ApplyDecision(t.Context(), *req.RecordID, approve, approver); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("ApplyDecision(approve=%t) with sign-in off = %+v, %v; want pgx.ErrNoRows", approve, decision, err)
		}
	}
	requireUndecided(t, m, req.ID)
	setSignIn(t, m, true)
	if decision, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver); err != nil || decision.GrantID == "" {
		t.Fatalf("ApplyDecision once sign-in is on again = %+v, %v; want a grant", decision, err)
	}
}

// setSignIn moves m to the next profile generation, with BROKER_SIGNIN on or off (configure).
func setSignIn(t *testing.T, m *Machine, on bool) policy.Loader {
	t.Helper()
	return configure(t, m, policytest.ProfilesFile(), func(c *policy.Configuration) { c.SignInOff = !on })
}

// sweeperOf is a Sweeper over m's database whose lines go to m's logger, recording each session
// it wakes in woken.
func sweeperOf(t *testing.T, m *Machine, woken *[]wakeCall) *Sweeper {
	t.Helper()
	return &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool),
		Interval: time.Hour, Log: m.Log, Wake: func(_ context.Context, enrollmentID, requestID, state string) {
			*woken = append(*woken, wakeCall{enrollmentID, requestID, state})
		}}
}

// TestASignInOffSweepBehindTheHeadDeniesNothing: the sweep's denial on a broker with sign-in off
// is a decision of the policy's, and BROKER_SIGNIN is one of the configuration inputs the
// committed head certifies, so the denial commits only under that head (fence). A pod with
// sign-in off whose published set is behind the head sweeps a request left pending while sign-in
// was on: one revision behind (behind_one_revision), or under a head of the next profile
// generation, which no load of this pod's profile file and configuration reaches, as after a
// deployment turned sign-in back on (head_of_a_higher_generation). The sweep writes
// nothing, no denial, no record event and no audit row, so the request stays pending for its
// approver; it wakes no session, counts no failure of the pending-requests sweep, takes no
// catch-up load, publishes the set it had, and says so once, at INFO
// (SignInOffSweepBehindMessage).
//
// Control: drop the fence from the denial's transaction, and each row denies the request.
func TestASignInOffSweepBehindTheHeadDeniesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// scene turns m's sign-in off, puts m's policy behind the head and answers the request ask
		// left pending on a pod with sign-in on, and the count of m's store listings so far (none to
		// count where m's policy lists through no view).
		scene func(t *testing.T, m *Machine, ask func(on *Machine) Request) (req Request, listings func() int64)
	}{
		{"behind_one_revision", func(t *testing.T, m *Machine, ask func(on *Machine) Request) (Request, func() int64) {
			req := ask(m)
			ahead, view := behind(t, m, setSignIn(t, m, false))
			moveHead(t, m, ahead, func() { unrelated(fixtureStore(m), "ANOTHER_KEY") })
			return req, view.ListCount.Load
		}},
		{"head_of_a_higher_generation", func(t *testing.T, m *Machine, ask func(on *Machine) Request) (Request, func() int64) {
			setSignIn(t, m, false)
			atHead := twoGenerations(t, m, policytest.ProfilesFile(), false, nil)
			return ask(atHead), func() int64 { return 0 }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key, _ := newFixture(t)
			capture := captureRecords(m)
			req, listings := row.scene(t, m, func(on *Machine) Request {
				req, err := on.Create(t.Context(), fixturePrincipal(t, on, enr), signRequest(t, on, key, "rotating the key", "DEEL_API_KEY"), "")
				if err != nil || req.State != "pending" || req.RecordID == nil {
					t.Fatalf("Create(DEEL_API_KEY) on a pod with sign-in on = %+v, %v; want it pending", req, err)
				}
				return req
			})
			if published, head := m.Policy.Get().Head.Revision, headOf(t, m).Revision; published == head {
				t.Fatalf("the pod publishes revision %d, the head's; want it behind", head)
			}
			published, listed, before := m.Policy.Get(), listings(), committedOf(t, m)
			var woken []wakeCall
			sweeperOf(t, m, &woken).Tick(t.Context())

			requireUndecided(t, m, req.ID)
			var denials int
			if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from audit where request_id=$1 and kind='request.denied'`, req.ID).Scan(&denials); err != nil || denials != 0 {
				t.Fatalf("request %s's request.denied audit rows = %d, %v; want none", req.ID, denials, err)
			}
			if after := committedOf(t, m); after != before {
				t.Fatalf("the sweep behind the head committed rows: %+v before, %+v after; want none", before, after)
			}
			if len(woken) != 0 {
				t.Fatalf("the sweep behind the head woke %+v; want no one", woken)
			}
			if got := listings() - listed; got != 0 {
				t.Fatalf("the sweep behind the head listed the store %d times; want no catch-up load", got)
			}
			if m.Policy.Get() != published {
				t.Fatalf("the pod publishes revision %d after its sweep; want the set it had, revision %d", m.Policy.Get().Head.Revision, published.Head.Revision)
			}
			if failed := sweepLines(capture.Records()); len(failed) != 0 {
				t.Fatalf("the sweep behind the head logged %q; want no sweep's failure", failed)
			}
			var behind int
			for _, r := range capture.Records() {
				if r.Message == SignInOffSweepBehindMessage && r.Level == slog.LevelInfo {
					behind++
				}
			}
			if behind != 1 {
				t.Fatalf("the sweep behind the head logged %d INFO %q lines; want one", behind, SignInOffSweepBehindMessage)
			}
		})
	}
}

// TestTheSignInOffSweepRecordsTheRevisionItDeniedUnder: a pod at the head with sign-in off denies
// at its sweep a request asked for under an earlier revision, and the denial records, as every
// other decision of the policy's does, the revision of the set the sweep captured and fenced: on
// the request row (policy_revision), on its request.denied audit row and on that row's grant-log
// line, which says what the grant-log route's read of the row says. The request.created row keeps
// the revision the request was asked under.
//
// Control: deny without the revision, and the request row keeps the revision it was asked under.
// If this test fails because it is brittle, delete it.
func TestTheSignInOffSweepRecordsTheRevisionItDeniedUnder(t *testing.T) {
	t.Parallel()
	capture, m, enr, key, _ := newGrantLogFixture(t, "sess-signin-off")
	since := time.Now().Add(-time.Hour)
	req, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "rotating the key", "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want it pending", req, err)
	}
	asked := m.Policy.Get().Head
	setSignIn(t, m, false)
	head := headOf(t, m)
	if head.Revision == asked.Revision || m.Policy.Get().Head.Revision != head.Revision {
		t.Fatalf("the pod publishes revision %d, the head is %d and the request was asked under %d; want the pod at a head past the request's",
			m.Policy.Get().Head.Revision, head.Revision, asked.Revision)
	}
	var woken []wakeCall
	sweeperOf(t, m, &woken).Tick(t.Context())
	if got, err := m.Get(t.Context(), req.ID); err != nil || got.State != "denied" || len(woken) != 1 {
		t.Fatalf("request %s after the sweep = %+v, %v (woken %+v); want it denied, its session woken", req.ID, got, err, woken)
	}

	requireRevision(t, m, req.ID, head.Revision)
	for kind, want := range map[string]string{"request.created": asked.RevisionString(), "request.denied": head.RevisionString()} {
		var revision *string
		if err := m.Store.Pool.QueryRow(t.Context(), `select detail->>'policy_revision' from audit where request_id=$1 and kind=$2`, req.ID, kind).Scan(&revision); err != nil {
			t.Fatalf("read request %s's %s row: %v", req.ID, kind, err)
		}
		if revision == nil || *revision != want {
			t.Fatalf("request %s's %s row records policy revision %q; want %s", req.ID, kind, deref(revision), want)
		}
	}
	line := lineFor(t, loggedLines(t, capture, store.GrantLogMessage), "request.denied", req.ID)
	if line.attrs["policy_revision"] != head.RevisionString() {
		t.Fatalf("the request.denied grant-log line carries policy_revision %v; want %s: %v", line.attrs["policy_revision"], head.RevisionString(), line.attrs)
	}
	route := routeLine(t, capture, eventFor(t, readGrantLog(t, m, since), "request.denied", req.ID))
	for key, got := range line.attrs {
		if want, ok := route.attrs[key]; !ok || !sameAttr(got, want) {
			t.Fatalf("the line carries %s=%v and the route's event %v for the same audit row", key, got, want)
		}
	}
}
