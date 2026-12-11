package requests

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func TestJudgeKeyRecordsKeepEachApproverAndActor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, approver string }{{"DEEL_API_KEY", fixtureOperator}, {"SHARED_KEY", record.AnyoneApprover}} {
		t.Run(row.name, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, row.name)
			d := keyResult(t, m, keyClaim(t, m, r, row.name), "grant")
			s := keyState(t, m, r)
			if d.State != "granted" || d.GrantID == "" || s.Keys[0].Approver != row.approver || s.Parent.Keys[0].Approver != row.approver || s.Keys[0].Actor != record.JudgeActor(judgeModel) {
				t.Fatalf("scoped authority = %+v", s)
			}
			var count int
			var actor, approver string
			var login *string
			if err := m.Store.Pool.QueryRow(t.Context(), `select count(*),min(actor),min(login) from credential_request_events where record_id=$1`, s.Keys[0].RecordID).Scan(&count, &actor, &login); err != nil {
				t.Fatal(err)
			}
			if count != 1 || actor != record.JudgeActor(judgeModel) || login != nil {
				t.Fatalf("scoped event = %d/%q/%v", count, actor, login)
			}
			if err := m.Store.Pool.QueryRow(t.Context(), `select approver from credential_requests where id=$1`, s.Keys[0].RecordID).Scan(&approver); err != nil || approver != row.approver {
				t.Fatalf("scoped record approver = %q,%v", approver, err)
			}
			if err := m.Store.Pool.QueryRow(t.Context(), `select approver from grants where id=$1`, d.GrantID).Scan(&approver); err != nil || approver != record.AggregateApprover {
				t.Fatalf("aggregate display approver = %q,%v", approver, err)
			}
			if err := m.VerifyChain(t.Context(), d.GrantID); err != nil {
				t.Fatal(err)
			}
			if g, e, a := terminalCounts(t, m, r); g != 1 || e != 1 || a != 1 {
				t.Fatalf("aggregate counts = %d/%d/%d", g, e, a)
			}
		})
	}
}

func personOnlyRequest(t *testing.T, kind string) {
	t.Helper()
	m, enr, key := newJudgeFixture(t)
	name := "DEEL_API_KEY"
	switch kind {
	case "admin":
		retag(t, m, adminSecret())
		name = adminSecretName
	case "federation":
		retag(t, m, federationSecret())
		name = federationSecretName
	case "human":
		retag(t, m, policytest.Secret(name, fixtureOperator, policy.TierHuman, "deel-v1"))
	}
	watch := watchJudge(m)
	if kind == "no-judge" {
		m.Judge = nil
	}
	r, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "ordinary person-approved work", 600, name), "")
	if err != nil || r.RecordID == nil || r.State != "pending" || r.JudgeDeciding || len(watch.handed) != 0 {
		t.Fatalf("person-only creation = %+v,%v", r, err)
	}
	if _, err := tryKeyClaim(t, m, r, name); !errors.Is(err, record.ErrNotApprover) {
		t.Fatalf("person-only model claim = %v", err)
	}
	if got := readDecided(t, m, *r.RecordID); got.events != 0 || got.state != "pending" || len(got.approvers) != 0 {
		t.Fatalf("refused claim wrote a decision: %+v", got)
	}
	if judged := readJudged(t, m, *r.RecordID); len(judged) != 0 {
		t.Fatalf("refused claim wrote audit: %+v", judged)
	}
	if d, err := m.ApplyDecision(t.Context(), *r.RecordID, true, fixtureOperator); err != nil || d.State != "granted" || d.GrantID == "" {
		t.Fatalf("person positive control = %+v,%v", d, err)
	}
}

func TestTheJudgeSettlesNoAdminSecret(t *testing.T) {
	t.Parallel()
	personOnlyRequest(t, "admin")
}

func TestTheJudgeDecidesNoFederationSecret(t *testing.T) {
	t.Parallel()
	personOnlyRequest(t, "federation")
}

func TestTheJudgeDeniesNothingAPersonDecides(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"human", "no-judge"} {
		t.Run(kind, func(t *testing.T) { personOnlyRequest(t, kind) })
	}
}

func TestTheJudgeSettlesNoWithheldName(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
	claim := keyClaim(t, m, r, "DEEL_API_KEY")
	if _, err := m.Store.Pool.Exec(t.Context(), `insert into withheld_secrets(enrollment_id,name) values($1,'DEEL_API_KEY')`, enr); err != nil {
		t.Fatal(err)
	}
	result := JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"}
	d, err := m.ApplyJudgeKeyResult(t.Context(), claim, result)
	if !errors.Is(err, record.ErrNotApprover) || d.GrantID != "" {
		t.Fatalf("judge approval of a withheld name = %+v,%v", d, err)
	}
	d = saveRejectedKeyAnswer(t, m, claim, result, err)
	if d.State != "pending" || d.Key.Result != "pending" || d.GrantID != "" {
		t.Fatalf("unapplied withheld answer = %+v", d)
	}
	if got := readDecided(t, m, *r.RecordID); got.events != 0 || got.state != "pending" || got.decidedBy != "" || len(got.approvers) != 0 {
		t.Fatalf("withheld authority was settled: %+v", got)
	}
	if rows := readJudged(t, m, *r.RecordID); len(rows) != 1 || rows[0].applied != "false" {
		t.Fatalf("unapplied answer was not kept: %+v", rows)
	}
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{claim.Name}, "withheld", false); err != nil {
		t.Fatal(err)
	}
	session, err := m.signInToThePage(t.Context(), fixtureOperator)
	if err != nil {
		t.Fatal(err)
	}
	person, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "DEEL_API_KEY"), true, session)
	if err != nil || person.State != "granted" || person.GrantID == "" {
		t.Fatalf("owner's positive control for the same withheld name = %+v,%v", person, err)
	}
}
