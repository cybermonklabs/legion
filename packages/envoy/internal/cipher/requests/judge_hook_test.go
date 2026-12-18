// packages/envoy/internal/cipher/requests/judge_hook_test.go
// The two seams the model judge, cipher-judge, reaches the request machine through, against the
// real database: Machine.JudgeRemote, the switch under which Create holds a request it has just
// written pending for the judge, which then reads it in the held answer (JudgeHeld), and
// Machine.JudgePolicy, the policy question a run asks again before it decides.
package requests

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// heldRecords is the first page of GET /v1/judge/held as the machine answers it now: each
// request the judge holds, which a test here makes fewer of than one page holds (JudgeHeldPage).
func heldRecords(t *testing.T, m *Machine) []wire.JudgeHeldRecord {
	t.Helper()
	held, err := m.JudgeHeld(t.Context(), "", "")
	if err != nil {
		t.Fatalf("JudgeHeld: %v", err)
	}
	return held.Records
}

// decidedOf is the names of held the judge decides, in the held answer's order: the names whose
// checks say they need a decision, which a key the session gets at once beside them does not.
func decidedOf(held wire.JudgeHeldRecord) []string {
	var decided []string
	for _, check := range held.Checks {
		if check.Decided {
			decided = append(decided, check.Name)
		}
	}
	return decided
}

// judgedSession is the Envoy session the enrollment of these tests records, as agentbox's
// --session-id writes one, so the held answer's session is read rather than empty either way.
const judgedSession = "legion-1353"

// TestAHeldRequestIsInTheHeldAnswerOnce: on a broker beside which the judge runs (JudgeRemote),
// the one request for a judge key Create wrote pending is in the held answer exactly once, and
// every member of it is the one the request it just wrote carries — the record and request ids it
// returned, the enrollment that asked and the session that enrollment recorded, the names in the
// request's own order, the lifetime the requester signed, that requester's signed reason, and the
// approver the record names.
func TestAHeldRequestIsInTheHeldAnswerOnce(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	approver := fixtureOperator
	nameTheSession(t, m, enr, judgedSession, fixtureOperator)

	const reason = "Rotating the Deel key for INFRA-1353"
	req, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, reason, 900, "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil || !req.JudgeDeciding {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want a pending request the judge holds", req, err)
	}
	held := heldRecords(t, m)
	if len(held) != 1 {
		t.Fatalf("the held answer names %d requests; want exactly the one Create wrote pending", len(held))
	}
	got := held[0]
	if got.RecordID != *req.RecordID || got.RequestID != req.ID || got.Requester.EnrollmentID != enr ||
		got.Requester.SessionID != judgedSession || !slices.Equal(got.Names, []string{"DEEL_API_KEY"}) || got.Reason != reason ||
		got.Approver != approver || got.LifetimeSeconds == nil || *got.LifetimeSeconds != 900 {
		t.Fatalf("the held answer names %+v (lifetime %v); want record %s, request %s, enrollment %s, session %s, DEEL_API_KEY, %q, approver %s and 900 seconds",
			got, got.LifetimeSeconds, *req.RecordID, req.ID, enr, judgedSession, reason, approver)
	}
}

// TestTheHeldAnswerNamesAnAnyoneApproverRecord: a shared human-tier secret's record waits on
// anyone, and that sentinel is what the held answer carries, since it is who the judge decides
// in the place of.
func TestTheHeldAnswerNamesAnAnyoneApproverRecord(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	if req, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "Reading the shared key for INFRA-1353", 900, "SHARED_KEY"), ""); err != nil || req.State != "pending" {
		t.Fatalf("Create(SHARED_KEY) = %+v, %v; want a pending request", req, err)
	}
	if held := heldRecords(t, m); len(held) != 1 || held[0].Approver != record.AnyoneApprover {
		t.Fatalf("the held answer names %+v; want one request whose approver is %s", held, record.AnyoneApprover)
	}
}

// TestACoalescedRequestIsHeldOnce: a second ask for the same names and the same lifetime joins the
// pending request already there rather than opening a second card, and the held answer names no
// second request for it — so one record is judged once however many times its session asks.
func TestACoalescedRequestIsHeldOnce(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	const reason = "Rotating the Deel key for INFRA-1353"
	first, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, reason, 900, "DEEL_API_KEY"), "")
	if err != nil || first.State != "pending" {
		t.Fatalf("the first Create = %+v, %v; want a pending request", first, err)
	}
	again, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, reason, 900, "DEEL_API_KEY"), "")
	if err != nil || !again.Coalesced || again.ID != first.ID {
		t.Fatalf("the second Create = %+v, %v; want it coalesced onto request %s", again, err, first.ID)
	}
	if held := heldRecords(t, m); len(held) != 1 || held[0].RequestID != first.ID {
		t.Fatalf("the held answer names %+v; want the first request alone", held)
	}
}

// TestARequestThePolicyDecidedIsNotHeld: a request the policy grants at once and one it denies at
// once are both answered without a person, so there is nothing for the judge to decide and the
// held answer names neither, though the judge runs beside the broker.
func TestARequestThePolicyDecidedIsNotHeld(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ secret, state string }{
		"granted at once": {"AUTO_TOKEN", "granted"},
		"denied at once":  {"SERVICE_KEY", "denied"},
	} {
		t.Run(name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			m.JudgeRemote = true
			req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "need it for INFRA-1353", c.secret), "")
			if err != nil || req.State != c.state {
				t.Fatalf("Create(%s) = %+v, %v; want %s", c.secret, req, err, c.state)
			}
			if held := heldRecords(t, m); len(held) != 0 {
				t.Fatalf("the held answer names %+v for a %s request; want nothing", held, c.state)
			}
		})
	}
}

// TestABrokerWithNoJudgeHoldsNothing: with JudgeRemote off, as on every broker whose
// BROKER_API_ACCOUNTS names no judge, a request for a judge key is written pending for its person
// with its record and no hold, so the held answer names nothing.
func TestABrokerWithNoJudgeHoldsNothing(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	m.JudgeRemote = false
	req, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "Rotating the Deel key for INFRA-1353", 900, "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil || req.Approver == nil || *req.Approver != fixtureOperator || req.JudgeDeciding {
		t.Fatalf("Create with no judge = %+v, %v; want the pending request %s waits for, held for no judge", req, err, fixtureOperator)
	}
	if _, holds := judgeHold(t, m, req.ID); holds {
		t.Fatal("the request holds a judge_until on a broker with no judge; want none")
	}
	if held := heldRecords(t, m); len(held) != 0 {
		t.Fatalf("the held answer names %+v on a broker with no judge; want nothing", held)
	}
}

// TestTheInProcessJudgeIsHandedEachRequestItHolds: on a broker whose in-process judge is on
// (Machine.Judge set, JudgeRemote off, as cmd/cipherd's wireJudge leaves a broker with the legacy
// settings), Create holds a request for a judge key as it does for cipher-judge, and calls the hook
// once, after the commit, with the request's record id, which the held answer then names; a
// request the policy decided calls it not at all.
func TestTheInProcessJudgeIsHandedEachRequestItHolds(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	m.JudgeRemote = false
	var handed []string
	m.Judge = func(recordID string) { handed = append(handed, recordID) }
	req, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "Rotating the Deel key for INFRA-1353", 900, "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil || !req.JudgeDeciding {
		t.Fatalf("Create(DEEL_API_KEY) beside the in-process judge = %+v, %v; want a pending request the judge holds", req, err)
	}
	if !slices.Equal(handed, []string{*req.RecordID}) {
		t.Fatalf("the in-process judge was handed %q; want the record %s once", handed, *req.RecordID)
	}
	if held := heldRecords(t, m); len(held) != 1 || held[0].RecordID != *req.RecordID {
		t.Fatalf("the held answer names %+v; want the record the hook was handed", held)
	}
}

// TestJudgePolicyAnswersTheLivePolicy: the decision the judge's third check reads is the one the
// policy makes for the enrollment that asked, right now — an approval for a human-tier secret
// that is still the operator's, and the deny the policy gives a service's secret to a session
// that is not that service's.
func TestJudgePolicyAnswersTheLivePolicy(t *testing.T) {
	t.Parallel()
	m, enr, _, approver := newFixture(t)
	decision, withheld, admin, err := m.JudgePolicy(t.Context(), enr, "DEEL_API_KEY")
	if err != nil || decision.Outcome != policy.Approval || decision.Approver != approver || withheld || admin {
		t.Fatalf("JudgePolicy(DEEL_API_KEY) = %+v, withheld %v, admin %v, %v; want an approval by %s, neither withheld nor an administrator's", decision, withheld, admin, err, approver)
	}
	// The requester is read from the database and not from the request: this session proves no
	// service, so the service's own secret is denied it.
	if decision, withheld, admin, err := m.JudgePolicy(t.Context(), enr, "SERVICE_KEY"); err != nil || decision.Outcome != policy.Deny || withheld || admin {
		t.Fatalf("JudgePolicy(SERVICE_KEY) for a person's session = %+v, withheld %v, admin %v, %v; want a deny", decision, withheld, admin, err)
	}
}

// TestJudgePolicyReportsAnAdminSecret: the admin tag reaches the judge beside the decision, and
// it is the only way it could reach it — the policy answers an administrator's secret with the
// ordinary approval its owner makes, exactly as it answers the human-tier secret beside it, so
// nothing in the outcome tells the two apart. The judge decides none of the first sort, whatever
// seconds a rules file gives it for the name, and this is the reading its admin check makes.
func TestJudgePolicyReportsAnAdminSecret(t *testing.T) {
	t.Parallel()
	m, enr, _, approver := newFixture(t)
	retag(t, m, adminSecret())
	decision, withheld, admin, err := m.JudgePolicy(t.Context(), enr, adminSecretName)
	if err != nil || decision.Outcome != policy.Approval || decision.Approver != approver || withheld || !admin {
		t.Fatalf("JudgePolicy(%s) = %+v, withheld %v, admin %v, %v; want an approval by %s that says the secret is an administrator's", adminSecretName, decision, withheld, admin, err, approver)
	}
	// The flag is the secret's own: the human-tier secret the fixture has always served, whose
	// decision reads the same, is not an administrator's.
	if decision, _, admin, err := m.JudgePolicy(t.Context(), enr, "DEEL_API_KEY"); err != nil || decision.Outcome != policy.Approval || admin {
		t.Fatalf("JudgePolicy(DEEL_API_KEY) beside an admin secret = %+v, admin %v, %v; want the same approval and admin false", decision, admin, err)
	}
	// A name the policy does not serve is no administrator's secret either, and says so rather
	// than reading the zero value of a secret that is not there as anything else.
	if _, _, admin, err := m.JudgePolicy(t.Context(), enr, "NO_SUCH_KEY"); !errors.Is(err, policy.ErrUnknownSecret) || admin {
		t.Fatalf("JudgePolicy(NO_SUCH_KEY) = admin %v, %v; want policy.ErrUnknownSecret and admin false", admin, err)
	}
}

// TestJudgePolicyReportsAFederationSecret: JudgePolicy's third answer is whether a person approves
// every release of the secret, and an Anthropic federation secret with no admin tag is one, so the
// judge's own check refuses it as it refuses an administrator's.
func TestJudgePolicyReportsAFederationSecret(t *testing.T) {
	t.Parallel()
	m, enr, _, approver := newFixture(t)
	retag(t, m, federationSecret())
	decision, withheld, personOnly, err := m.JudgePolicy(t.Context(), enr, federationSecretName)
	if err != nil || decision.Outcome != policy.Approval || decision.Approver != approver || withheld || !personOnly {
		t.Fatalf("JudgePolicy(%s) = %+v, withheld %v, a person's alone %v, %v; want an approval by %s that a person approves every release of", federationSecretName, decision, withheld, personOnly, err, approver)
	}
}

// TestJudgePolicyReportsAWithheldName: the operator's revoke of an automatic grant withholds that
// name from the session, and JudgePolicy says so beside the decision — the policy answers the
// withheld name with an approval, which is exactly why the judge needs the flag as well as the
// outcome: a name its owner took back is not one the judge hands straight back.
func TestJudgePolicyReportsAWithheldName(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	auto, err := m.Create(t.Context(), enr, signRequest(t, m, key, "need it for INFRA-1353", "AUTO_TOKEN"), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want an automatic grant", auto, err)
	}
	if decision, withheld, _, err := m.JudgePolicy(t.Context(), enr, "AUTO_TOKEN"); err != nil || decision.Outcome != policy.Automatic || withheld {
		t.Fatalf("JudgePolicy(AUTO_TOKEN) before the withhold = %+v, withheld %v, %v; want automatic and not withheld", decision, withheld, err)
	}
	if err := m.RevokeByApprover(t.Context(), *auto.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	decision, withheld, _, err := m.JudgePolicy(t.Context(), enr, "AUTO_TOKEN")
	if err != nil || !withheld || decision.Outcome != policy.Approval {
		t.Fatalf("JudgePolicy(AUTO_TOKEN) after the operator took it back = %+v, withheld %v, %v; want withheld, and an approval", decision, withheld, err)
	}
	// Another name of the same session is untouched: the flag is per name, not per session.
	if _, withheld, _, err := m.JudgePolicy(t.Context(), enr, "DEEL_API_KEY"); err != nil || withheld {
		t.Fatalf("JudgePolicy(DEEL_API_KEY) after AUTO_TOKEN was withheld = withheld %v, %v; want it not withheld", withheld, err)
	}
}

// TestJudgePolicyRefusesAnEnrollmentThatIsNotLive: a revoked enrollment, and one that was never
// there, are each an error rather than a decision. A judge that read silence as approval would
// grant a credential to a box that has gone.
func TestJudgePolicyRefusesAnEnrollmentThatIsNotLive(t *testing.T) {
	t.Parallel()
	m, enr, _, _ := newFixture(t)
	if _, err := m.Store.Pool.Exec(context.Background(), `update enrollments set revoked_at=now() where id=$1`, enr); err != nil {
		t.Fatalf("revoke the enrollment: %v", err)
	}
	decision, withheld, admin, err := m.JudgePolicy(t.Context(), enr, "DEEL_API_KEY")
	if !errors.Is(err, pgx.ErrNoRows) || decision.Outcome != "" || withheld || admin {
		t.Fatalf("JudgePolicy on a revoked enrollment = %+v, withheld %v, admin %v, %v; want an error carrying pgx.ErrNoRows and no decision", decision, withheld, admin, err)
	}
	if _, _, _, err := m.JudgePolicy(t.Context(), "00000000-0000-0000-0000-000000000000", "DEEL_API_KEY"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("JudgePolicy on an enrollment that was never there = %v; want an error carrying pgx.ErrNoRows", err)
	}
}
