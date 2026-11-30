// broker_moved_test.go holds what Create does with a pending request whose record is signed for
// another broker address. A session asks a broker of another BROKER_PUBLIC_URL that shares this
// database, moves to this broker, and asks again here. No person and no judge here can decide the
// request it left waiting, since this broker lists that record for nobody, so Create ends it, as
// the broker that moved, and then applies its one-pending-request rule to what is left.
//
// A request of that other broker is planted as that broker writes one: m.Audience is set to
// anotherBroker around its Create, as TestPendingForApproverLeavesOutARecordThatDoesNotVerify
// does, so its request object and its record name the other address. This file names only what
// the package's tests named before Create ended such a request, and reads the ended request's
// detail for its two phrases rather than its whole text, so the same file compiles and runs
// against the code from before the change: there every case of a request signed for another
// broker address fails, and the three cases that read what today's rule already did pass: the one
// of a request signed for this broker, the one of an ask refused before a request is written, and
// the one of a reuse with no request signed for another broker address, which takes no lock.
package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func askOfAnotherBroker(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, names ...string) Request {
	t.Helper()
	m.Audience = anotherBroker
	req, err := m.Create(context.Background(), enr, signRequest(t, m, key, "asked of the other broker", names...), "")
	m.Audience = testAudience
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create(%v) on %s = %+v, %v; want a pending request with a record", names, anotherBroker, req, err)
	}
	return req
}

// stripeKey is a second human-tier secret of the fixture's operator, which retagStripeKey puts
// into the policy, so an ask for it beside DEEL_API_KEY waits on the one approver both have.
const stripeKey = "STRIPE_KEY"

func retagStripeKey(t *testing.T, m *Machine) {
	t.Helper()
	retag(t, m, policytest.Secret(stripeKey, fixtureOperator, policy.TierHuman, "stripe-v1"))
}

func saysTheBrokerMoved(detail string) bool {
	return strings.Contains(detail, "broker moved") && strings.Contains(detail, "another broker address")
}

func requireEndedAsBrokerMoved(t *testing.T, m *Machine, req Request) {
	t.Helper()
	ctx := context.Background()
	var state string
	var decidedBy, detail *string
	if err := m.Store.Pool.QueryRow(ctx, `select state, decided_by, decision_detail from requests where id=$1`, req.ID).
		Scan(&state, &decidedBy, &detail); err != nil {
		t.Fatalf("read request %s: %v", req.ID, err)
	}
	if state != "cancelled" || deref(decidedBy) != "broker" || !saysTheBrokerMoved(deref(detail)) {
		t.Fatalf("request %s is %s, decided by %q, with the detail %q; want it cancelled by the broker, saying the broker moved and it was signed for another broker address",
			req.ID, state, deref(decidedBy), deref(detail))
	}
	var audits int
	var actor, reason string
	if err := m.Store.Pool.QueryRow(ctx, `select count(*), coalesce(min(actor), ''), coalesce(min(detail->>'reason'), '')
		from audit where request_id=$1 and kind='request.cancelled'`, req.ID).Scan(&audits, &actor, &reason); err != nil {
		t.Fatalf("read request %s's request.cancelled audit row: %v", req.ID, err)
	}
	if audits != 1 || actor != "broker" || reason != *detail {
		t.Fatalf("request %s has %d request.cancelled audit rows, by %q, with the reason %q; want one, by the broker, whose reason is the request's detail %q",
			req.ID, audits, actor, reason, *detail)
	}
	var events int
	var eventActor, eventDetail string
	if err := m.Store.Pool.QueryRow(ctx, `select count(*), coalesce(min(actor), ''), coalesce(min(detail), '')
		from credential_request_events where record_id=$1 and event='cancelled'`, *req.RecordID).Scan(&events, &eventActor, &eventDetail); err != nil {
		t.Fatalf("read record %s's cancelled event: %v", *req.RecordID, err)
	}
	if events != 1 || eventActor != "broker" || eventDetail != *detail {
		t.Fatalf("record %s has %d cancelled events, by %q, with the detail %q; want one, by the broker, carrying the request's detail %q",
			*req.RecordID, events, eventActor, eventDetail, *detail)
	}
}

func requireStillPending(t *testing.T, m *Machine, req Request) {
	t.Helper()
	ctx := context.Background()
	var state string
	var ends, events int
	if err := m.Store.Pool.QueryRow(ctx, `select state,
		(select count(*) from audit where request_id=$1 and kind <> 'request.created'),
		(select count(*) from credential_request_events where record_id=$2)
		from requests where id=$1`, req.ID, *req.RecordID).Scan(&state, &ends, &events); err != nil {
		t.Fatalf("read request %s: %v", req.ID, err)
	}
	if state != "pending" || ends != 0 || events != 0 {
		t.Fatalf("request %s is %s, with %d audit rows past its creation and %d record events; want it pending and untouched", req.ID, state, ends, events)
	}
}

func requireJudgedAlone(t *testing.T, watched *judged, id string) {
	t.Helper()
	if len(watched.handed) != 1 || watched.handed[0].RequestID != id {
		t.Fatalf("the judge was handed %+v; want request %s alone, once", watched.handed, id)
	}
}

// watchJudgeOf makes each of names a key the model judge decides on m — a judge tag of 900
// seconds, as its owner's retag writes it — and watches the judge. Create hands the judge only a
// request whose every key needing a decision is such a key (judgeDecides); every other pending
// request is a person's from the start, so a test that reads whether the new request was judged
// names its keys here. A request m wrote before the call, while m ran no judge, is a person's.
func watchJudgeOf(t *testing.T, m *Machine, names ...string) *judged {
	t.Helper()
	local := m.Secrets.(*memory.Store)
	for _, name := range names {
		policytest.JudgeTags(t, local, m.Policy, name, 900, "")
	}
	return watchJudge(m)
}

func pendingOf(t *testing.T, m *Machine, enr string) []string {
	t.Helper()
	var ids []string
	if err := m.Store.Pool.QueryRow(context.Background(), `select coalesce(array_agg(id::text order by created_at), '{}')
		from requests where enrollment_id=$1 and state='pending'`, enr).Scan(&ids); err != nil {
		t.Fatalf("read the requests %s holds pending: %v", enr, err)
	}
	return ids
}

func TestAskingAgainWithTheSameNamesEndsARequestSignedForAnotherBroker(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	stale := askOfAnotherBroker(t, m, enr, key, "DEEL_API_KEY")
	watched := watchJudgeOf(t, m, "DEEL_API_KEY")

	again, err := m.Create(ctx, enr, signRequest(t, m, key, "asked again on this broker", "DEEL_API_KEY"), "")
	if err != nil || again.ID == stale.ID || again.Coalesced || again.State != "pending" || again.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) again = %+v, %v; want a new pending request, not coalesced onto %s", again, err, stale.ID)
	}
	requireEndedAsBrokerMoved(t, m, stale)
	requireJudgedAlone(t, watched, again.ID)
	// The judge holds the new request, and no person's list shows a request the judge holds. End
	// the hold as one that runs out does, and the list shows the new request's record alone.
	endHold(t, m, again.ID)
	listed, err := m.PendingForApprover(ctx, approver, PendingStates{})
	if err != nil || len(listed) != 1 || listed[0].RecordID != *again.RecordID {
		t.Fatalf("PendingForApprover(%s) = %+v, %v; want the new request's record %s alone", approver, listed, err, *again.RecordID)
	}
}

func TestAskingAgainWithOverlappingNamesEndsARequestSignedForAnotherBroker(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		names []string
		ask   func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string
	}{
		{"another lifetime", []string{"DEEL_API_KEY"}, func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
			return signRequestFor(t, m, key, 600, "DEEL_API_KEY")
		}},
		{"more names", []string{"DEEL_API_KEY", stripeKey}, func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
			return signRequest(t, m, key, "asked again for more", "DEEL_API_KEY", stripeKey)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			retagStripeKey(t, m)
			stale := askOfAnotherBroker(t, m, enr, key, "DEEL_API_KEY")
			watched := watchJudgeOf(t, m, "DEEL_API_KEY", stripeKey)

			again, err := m.Create(context.Background(), enr, c.ask(t, m, key), "")
			if err != nil || again.ID == stale.ID || again.Coalesced || again.State != "pending" || again.RecordID == nil {
				t.Fatalf("Create(%v) with %s = %+v, %v; want a new pending request, not refused for %s", c.names, c.name, again, err, stale.ID)
			}
			if len(again.Secrets) != len(c.names) {
				t.Fatalf("the new request names %+v; want %v", again.Secrets, c.names)
			}
			requireEndedAsBrokerMoved(t, m, stale)
			requireJudgedAlone(t, watched, again.ID)
		})
	}
}

func TestAskingAgainLeavesARequestSignedForThisBrokerAsItIs(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	retagStripeKey(t, m)
	watched := watchJudgeOf(t, m, "DEEL_API_KEY", stripeKey)
	own, err := m.Create(ctx, enr, signRequest(t, m, key, "asked of this broker", "DEEL_API_KEY"), "")
	if err != nil || own.State != "pending" || own.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want a pending request with a record", own, err)
	}

	same, err := m.Create(ctx, enr, signRequest(t, m, key, "asked again", "DEEL_API_KEY"), "")
	if err != nil || !same.Coalesced || same.ID != own.ID {
		t.Fatalf("Create(DEEL_API_KEY) again = %+v, %v; want it coalesced onto %s", same, err, own.ID)
	}
	for name, overlapping := range map[string]string{
		"another lifetime": signRequestFor(t, m, key, 600, "DEEL_API_KEY"),
		"more names":       signRequest(t, m, key, "asked again for more", "DEEL_API_KEY", stripeKey),
	} {
		if req, err := m.Create(ctx, enr, overlapping, ""); !errors.Is(err, ErrRequestPending) || !strings.Contains(err.Error(), own.ID) {
			t.Fatalf("Create with %s = %+v, %v; want ErrRequestPending naming %s", name, req, err, own.ID)
		}
	}
	requireStillPending(t, m, own)
	requireJudgedAlone(t, watched, own.ID)
}

func TestAskingAgainEndsEveryStaleRequestItOverlaps(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	retagStripeKey(t, m)
	first := askOfAnotherBroker(t, m, enr, key, "DEEL_API_KEY")
	earlier, earlierKey := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)
	second := askOfAnotherBroker(t, m, earlier, earlierKey, stripeKey)
	moveSession(t, m, earlier, enr)
	watched := watchJudgeOf(t, m, "DEEL_API_KEY", stripeKey)

	again, err := m.Create(context.Background(), enr, signRequest(t, m, key, "asked again for both", "DEEL_API_KEY", stripeKey), "")
	if err != nil || again.Coalesced || again.State != "pending" || again.ID == first.ID || again.ID == second.ID {
		t.Fatalf("Create(DEEL_API_KEY, %s) = %+v, %v; want one new pending request, not refused for %s or %s", stripeKey, again, err, first.ID, second.ID)
	}
	requireEndedAsBrokerMoved(t, m, first)
	requireEndedAsBrokerMoved(t, m, second)
	if pending := pendingOf(t, m, enr); len(pending) != 1 || pending[0] != again.ID {
		t.Fatalf("the enrollment holds %v pending; want the new request %s alone", pending, again.ID)
	}
	requireJudgedAlone(t, watched, again.ID)
}

func TestAStaleRequestBeforeOneThatVerifies(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		coalesces bool
		ask       func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string
	}{
		{"the same names and lifetime as the request that verifies", true, func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
			return signRequest(t, m, key, "asked again", "DEEL_API_KEY")
		}},
		{"another lifetime", false, func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
			return signRequestFor(t, m, key, 600, "DEEL_API_KEY")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			ctx := context.Background()
			stale := askOfAnotherBroker(t, m, enr, key, "DEEL_API_KEY")
			earlier, earlierKey := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)
			verifies, err := m.Create(ctx, earlier, signRequest(t, m, earlierKey, "asked of this broker", "DEEL_API_KEY"), "")
			if err != nil || verifies.State != "pending" || verifies.RecordID == nil {
				t.Fatalf("Create(DEEL_API_KEY) on the earlier box = %+v, %v; want a pending request with a record", verifies, err)
			}
			moveSession(t, m, earlier, enr)
			watched := watchJudgeOf(t, m, "DEEL_API_KEY")

			got, err := m.Create(ctx, enr, c.ask(t, m, key), "")
			if c.coalesces {
				if err != nil || !got.Coalesced || got.ID != verifies.ID {
					t.Fatalf("Create = %+v, %v; want it coalesced onto %s, the request that verifies, and not onto %s", got, err, verifies.ID, stale.ID)
				}
			} else if !errors.Is(err, ErrRequestPending) || !strings.Contains(err.Error(), verifies.ID) {
				t.Fatalf("Create = %+v, %v; want ErrRequestPending naming %s, the request that verifies, and not %s", got, err, verifies.ID, stale.ID)
			}
			requireEndedAsBrokerMoved(t, m, stale)
			requireStillPending(t, m, verifies)
			if len(watched.handed) != 0 {
				t.Fatalf("the judge was handed %+v; want nothing, no request having been written", watched.handed)
			}
		})
	}
}

func TestAStaleRequestDecidedOnTheOtherBrokerMeanwhile(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	stale := askOfAnotherBroker(t, m, enr, key, "DEEL_API_KEY")
	watched := watchJudgeOf(t, m, "DEEL_API_KEY")

	decision, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer decision.Rollback(ctx)
	if _, err := decision.Exec(ctx, `select 1 from requests where id=$1 for update`, stale.ID); err != nil {
		t.Fatalf("hold the request's row as the other broker's decision does: %v", err)
	}
	type result struct {
		req Request
		err error
	}
	done := make(chan result, 1)
	again := signRequest(t, m, key, "asked again on this broker", "DEEL_API_KEY")
	go func() {
		req, err := m.Create(ctx, enr, again, "")
		done <- result{req, err}
	}()
	storetest.AwaitLockWaiters(t, m.Store.Pool, decision, 1)
	if _, err := decision.Exec(ctx, `update requests set state='granted', decided_at=now(), decided_by=$2 where id=$1`, stale.ID, approver); err != nil {
		t.Fatalf("decide the request as the other broker: %v", err)
	}
	if err := decision.Commit(ctx); err != nil {
		t.Fatalf("commit the other broker's decision: %v", err)
	}

	got := <-done
	if got.err != nil || got.req.ID == stale.ID || got.req.Coalesced || got.req.State != "pending" {
		t.Fatalf("Create(DEEL_API_KEY) again = %+v, %v; want a new pending request", got.req, got.err)
	}
	var state string
	var ends, events int
	if err := m.Store.Pool.QueryRow(ctx, `select state,
		(select count(*) from audit where request_id=$1 and kind='request.cancelled'),
		(select count(*) from credential_request_events where record_id=$2)
		from requests where id=$1`, stale.ID, *stale.RecordID).Scan(&state, &ends, &events); err != nil {
		t.Fatalf("read request %s: %v", stale.ID, err)
	}
	if state != "granted" || ends != 0 || events != 0 {
		t.Fatalf("request %s is %s, with %d request.cancelled audit rows and %d record events; want it granted by the other broker and ended by nobody", stale.ID, state, ends, events)
	}
	requireJudgedAlone(t, watched, got.req.ID)
}

func staleAfterOneThatVerifies(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) (verifies, stale Request) {
	t.Helper()
	earlier, earlierKey := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)
	verifies, err := m.Create(context.Background(), earlier, signRequest(t, m, earlierKey, "asked of this broker", "DEEL_API_KEY"), "")
	if err != nil || verifies.State != "pending" || verifies.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) on the earlier box = %+v, %v; want a pending request with a record", verifies, err)
	}
	stale = askOfAnotherBroker(t, m, enr, key, "DEEL_API_KEY")
	moveSession(t, m, earlier, enr)
	if pending := pendingOf(t, m, enr); len(pending) != 2 || pending[0] != verifies.ID || pending[1] != stale.ID {
		t.Fatalf("the enrollment holds %v pending; want %s, the request that verifies, and after it %s, the stale one", pending, verifies.ID, stale.ID)
	}
	return verifies, stale
}

func TestAStaleRequestAfterOneThatVerifies(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		coalesces bool
		ask       func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string
	}{
		{"the same names and lifetime as the request that verifies", true, func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
			return signRequest(t, m, key, "asked again", "DEEL_API_KEY")
		}},
		{"another lifetime", false, func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
			return signRequestFor(t, m, key, 600, "DEEL_API_KEY")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			verifies, stale := staleAfterOneThatVerifies(t, m, enr, key)
			watched := watchJudgeOf(t, m, "DEEL_API_KEY")

			got, err := m.Create(context.Background(), enr, c.ask(t, m, key), "")
			if c.coalesces {
				if err != nil || !got.Coalesced || got.ID != verifies.ID {
					t.Fatalf("Create = %+v, %v; want it coalesced onto %s, the request that verifies, and not onto %s", got, err, verifies.ID, stale.ID)
				}
			} else if !errors.Is(err, ErrRequestPending) || !strings.Contains(err.Error(), verifies.ID) {
				t.Fatalf("Create = %+v, %v; want ErrRequestPending naming %s, the request that verifies, and not %s", got, err, verifies.ID, stale.ID)
			}
			requireEndedAsBrokerMoved(t, m, stale)
			requireStillPending(t, m, verifies)
			if len(watched.handed) != 0 {
				t.Fatalf("the judge was handed %+v; want nothing, no request having been written", watched.handed)
			}
		})
	}
}

// askDecidedAtOnce is R5 v9's fifth case's two asks, each overlapping a stale request for
// DEEL_API_KEY and each one the policy decides at once: granted, once the operator has lowered
// DEEL_API_KEY to the agent tier, and denied, beside SERVICE_KEY, which the fixture's session may
// not hold (TestDenyOpensNoRecord).
var askDecidedAtOnce = []struct {
	name    string
	state   string
	prepare func(t *testing.T, m *Machine)
	names   []string
}{
	{"granted", "granted", func(t *testing.T, m *Machine) {
		retag(t, m, policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierAgent, "deel-v2"))
	}, []string{"DEEL_API_KEY"}},
	{"denied", "denied", func(*testing.T, *Machine) {}, []string{"DEEL_API_KEY", "SERVICE_KEY"}},
}

func TestAStaleRequestEndsWhenTheAskIsDecidedAtOnce(t *testing.T) {
	t.Parallel()
	for _, c := range askDecidedAtOnce {
		t.Run(c.name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			stale := askOfAnotherBroker(t, m, enr, key, "DEEL_API_KEY")
			c.prepare(t, m)
			watched := watchJudgeOf(t, m, "DEEL_API_KEY")

			got, err := m.Create(context.Background(), enr, signRequest(t, m, key, "asked again on this broker", c.names...), "")
			if err != nil || got.ID == stale.ID || got.Coalesced || got.State != c.state {
				t.Fatalf("Create(%v) again = %+v, %v; want a new request %s at once", c.names, got, err, c.state)
			}
			requireEndedAsBrokerMoved(t, m, stale)
			if pending := pendingOf(t, m, enr); len(pending) != 0 {
				t.Fatalf("the enrollment holds %v pending; want nothing, the stale request %s ended and the new ask decided at once", pending, stale.ID)
			}
			if len(watched.handed) != 0 {
				t.Fatalf("the judge was handed %+v; want nothing, the new request decided at once", watched.handed)
			}
		})
	}
}

func liveGrantBesideAStaleRequest(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, approver string) (granted Request, grantID string, stale Request) {
	t.Helper()
	ctx := context.Background()
	granted, err := m.Create(ctx, enr, signRequest(t, m, key, "asked of this broker", "DEEL_API_KEY"), "")
	if err != nil || granted.State != "pending" || granted.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want a pending request with a record", granted, err)
	}
	dec, err := m.ApplyDecision(ctx, *granted.RecordID, true, approver)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want a grant", *granted.RecordID, dec, err)
	}
	retagStripeKey(t, m)
	stale = askOfAnotherBroker(t, m, enr, key, "DEEL_API_KEY", stripeKey)
	return granted, dec.GrantID, stale
}

func TestAStaleRequestEndsWhenALiveGrantAnswersTheAsk(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	granted, grantID, stale := liveGrantBesideAStaleRequest(t, m, enr, key, approver)
	watched := watchJudgeOf(t, m, "DEEL_API_KEY")

	got, err := m.Create(context.Background(), enr, signRequest(t, m, key, "asked again on this broker", "DEEL_API_KEY"), "")
	if err != nil || got.ID != granted.ID || got.GrantID == nil || *got.GrantID != grantID {
		t.Fatalf("Create(DEEL_API_KEY) again = %+v, %v; want the live grant %s of request %s handed back", got, err, grantID, granted.ID)
	}
	requireEndedAsBrokerMoved(t, m, stale)
	if pending := pendingOf(t, m, enr); len(pending) != 0 {
		t.Fatalf("the enrollment holds %v pending; want nothing, the stale request %s ended", pending, stale.ID)
	}
	if len(watched.handed) != 0 {
		t.Fatalf("the judge was handed %+v; want nothing, a live grant having answered the ask", watched.handed)
	}
}

// TestAReuseWithNoStaleRequestWaitsOnNoWriterOfTheEnrollment: an ask a live grant answers, with no
// request signed for another broker address beside it, opens no transaction and takes no lock, so
// it waits on no writer of the enrollment row. Every agent-secrets run asks again for names it
// holds, so this is the broker's hottest ask. Another transaction holds the enrollment row for
// update, as a renewal or an enrollment's end does while it runs, and the ask must still answer
// the live grant inside the bound: a reuse that took the enrollment's lock for share beside every
// such ask would wait for that writer's commit and run out of time.
func TestAReuseWithNoStaleRequestWaitsOnNoWriterOfTheEnrollment(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	own, err := m.Create(ctx, enr, signRequest(t, m, key, "asked of this broker", "DEEL_API_KEY"), "")
	if err != nil || own.State != "pending" || own.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want a pending request with a record", own, err)
	}
	if dec, err := m.ApplyDecision(ctx, *own.RecordID, true, approver); err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want a grant", *own.RecordID, dec, err)
	}
	writer, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `select 1 from enrollments where id=$1 for update`, enr); err != nil {
		t.Fatalf("hold the enrollment row as a writer of it does: %v", err)
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	got, err := m.Create(bounded, enr, signRequest(t, m, key, "asked again", "DEEL_API_KEY"), "")
	if err != nil || got.ID != own.ID || got.GrantID == nil {
		t.Fatalf("Create(DEEL_API_KEY) again beside a writer of the enrollment row = %+v, %v; want the live grant of request %s at once", got, err, own.ID)
	}
}

var askRefusedBeforeAnyWrite = []struct {
	name string
	ask  func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string
	want error
}{
	{"an unknown name", func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
		return signRequest(t, m, key, "asked again", "DEEL_API_KEY", "NO_SUCH_SECRET")
	}, nil},
	{"two approvers", func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
		return signRequest(t, m, key, "asked again", "DEEL_API_KEY", "SHARED_KEY")
	}, ErrMixedApprovers},
	{"a request object signed for another broker address", func(t *testing.T, m *Machine, key *ecdsa.PrivateKey) string {
		m.Audience = anotherBroker
		defer func() { m.Audience = testAudience }()
		return signRequest(t, m, key, "asked again", "DEEL_API_KEY")
	}, nil},
}

// TestAnAskRefusedBeforeAnythingIsWrittenEndsNothing: R5 v9's seventh case. An ask that Create
// refuses before it writes a request ends no stale request: no request of that ask exists for the
// end to name, and the session's next valid ask ends it.
func TestAnAskRefusedBeforeAnythingIsWrittenEndsNothing(t *testing.T) {
	t.Parallel()
	for _, c := range askRefusedBeforeAnyWrite {
		t.Run(c.name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			stale := askOfAnotherBroker(t, m, enr, key, "DEEL_API_KEY")

			got, err := m.Create(context.Background(), enr, c.ask(t, m, key), "")
			if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
				t.Fatalf("Create = %+v, %v; want it refused (%v)", got, err, c.want)
			}
			requireStillPending(t, m, stale)
			var written int
			if err := m.Store.Pool.QueryRow(context.Background(), `select count(*) from requests where enrollment_id=$1`, enr).Scan(&written); err != nil || written != 1 {
				t.Fatalf("the enrollment holds %d requests, %v; want the stale request alone", written, err)
			}
		})
	}
}
