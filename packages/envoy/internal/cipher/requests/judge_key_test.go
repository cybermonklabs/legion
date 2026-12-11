// packages/envoy/internal/cipher/requests/judge_key_test.go
// Behavioral inventory of every per-key request consumer: claim, result, handover (explicit and
// sweep), finalization, pending/expired/dismiss/record views, scoped owner revoke,
// release/reuse/proxy verification, and terminal-parent refusal.
package requests

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func TestJudgeKeyConsumerInventory(t *testing.T) {
	t.Parallel()

	t.Run("claim-result-handover-finalization-and-views", func(t *testing.T) {
		m, _, _ := newScopedFixture(t)
		enr, key := newEnrollment(t, m.Store, "session", "requester-"+t.Name(), new(outsider), nil)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
		c1 := keyClaim(t, m, r, "DEEL_API_KEY")
		if _, err := tryKeyClaim(t, m, r, "DEEL_API_KEY"); !errors.Is(err, ErrTerminal) {
			t.Fatalf("duplicate claim = %v; want ErrTerminal", err)
		}

		// Completing K1 persists its scoped decision while the parent stays pending.
		d1 := keyResult(t, m, c1, "grant")
		if d1.State != "pending" || d1.GrantID != "" || d1.Key.Result != "granted" || d1.Key.RecordID == "" {
			t.Fatalf("partial result = %+v; want granted key with pending parent", d1)
		}

		// Handover moves only unresolved K2 to person control; K1 stays judge-granted.
		moved, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{secondJudgeKey}, "model unavailable", false)
		if err != nil || len(moved) != 1 || moved[0].Name != secondJudgeKey {
			t.Fatalf("HandOverJudgeKeys = %+v, %v", moved, err)
		}
		if rows, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{Pending: true}); err != nil || len(rows) != 0 {
			t.Fatalf("completed owner pending list = %+v, %v; want empty", rows, err)
		}
		if rows, err := m.PendingForApprover(t.Context(), otherPerson, PendingStates{Pending: true}); err != nil || len(rows) != 1 || !slices.Equal(rows[0].Identifiers, []string{secondJudgeKey}) {
			t.Fatalf("unresolved owner pending list = %+v, %v; want %s only", rows, err, secondJudgeKey)
		}
		detail, err := m.ReadRecordFor(t.Context(), *r.RecordID, otherPerson)
		if err != nil || len(detail.Keys) != 1 || detail.Keys[0].Name != secondJudgeKey || !detail.Keys[0].Actionable {
			t.Fatalf("ReadRecordFor(unresolved owner) = %+v, %v", detail, err)
		}

		// Completing K2 as its owner finalizes the aggregate grant with both actors.
		session, err := m.signInToThePage(t.Context(), otherPerson)
		if err != nil {
			t.Fatal(err)
		}
		final, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, secondJudgeKey), true, session)
		if err != nil || final.State != "granted" || final.GrantID == "" || final.AggregateRecordID == "" {
			t.Fatalf("ApplyPersonKeyDecision finalization = %+v, %v", final, err)
		}

		// Scoped owner list and revoke: each owner-only viewer sees only their own key with
		// RevokeWhole=false; the session operator sees both with RevokeWhole=true; revoking one
		// owner's key stops the aggregate grant without mutating the other owner's key row.
		g1, err := m.GrantsForApprover(t.Context(), fixtureOperator)
		if err != nil || len(g1) != 1 || !slices.Equal(g1[0].Names, []string{"DEEL_API_KEY"}) || g1[0].RevokeWhole {
			t.Fatalf("GrantsForApprover(owner1) = %+v, %v", g1, err)
		}
		g2, err := m.GrantsForApprover(t.Context(), otherPerson)
		if err != nil || len(g2) != 1 || !slices.Equal(g2[0].Names, []string{secondJudgeKey}) || g2[0].RevokeWhole {
			t.Fatalf("GrantsForApprover(owner2) = %+v, %v", g2, err)
		}
		opGrants, err := m.GrantsForApprover(t.Context(), outsider)
		if err != nil || len(opGrants) != 1 || len(opGrants[0].Names) != 2 || !opGrants[0].RevokeWhole {
			t.Fatalf("GrantsForApprover(operator) = %+v, %v", opGrants, err)
		}
		if err := m.RevokeByApprover(t.Context(), final.GrantID, otherPerson, record.HumanActor(otherPerson)); err != nil {
			t.Fatalf("RevokeByApprover(owner2) = %v", err)
		}
		afterRevoke := keyState(t, m, r)
		if afterRevoke.Keys[keyIndex(afterRevoke, "DEEL_API_KEY")].RevokedAt != nil {
			t.Fatal("revoking owner2's key mutated owner1's key row")
		}
		if afterRevoke.Keys[keyIndex(afterRevoke, secondJudgeKey)].RevokedAt == nil {
			t.Fatal("revoking owner2's key did not stamp key_revoked_at")
		}
		if _, err := m.Values(t.Context(), final.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
			t.Fatalf("Values after scoped revoke = %v; want ErrGrantNotLive", err)
		}
	})

	t.Run("sweep-handover-expired-and-dismiss", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
		endHold(t, m, r.ID)
		sw := &Sweeper{
			Enrollments:   enrollments(t, m.Store),
			Machine:       m,
			MachineLogins: machineLogins(t, m),
			OAuth:         oauthstore.New(m.Store.Pool),
			Interval:      time.Hour,
			Log:           m.Log,
		}
		sw.Tick(t.Context())
		afterHold := keyState(t, m, r)
		if afterHold.Keys[0].Controller != "person" || afterHold.Keys[0].HandedOverAt == nil {
			t.Fatalf("after judge-hold sweep: key = %+v; want person-controlled handover", afterHold.Keys[0])
		}
		if _, err := m.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at=now()-interval '1 second' where id=$1`, r.ID); err != nil {
			t.Fatal(err)
		}
		expiredCount, err := m.ExpirePending(t.Context(), time.Now())
		if err != nil || expiredCount != 1 {
			t.Fatalf("ExpirePending = %d, %v; want 1", expiredCount, err)
		}
		expiredRows, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{Expired: true})
		if err != nil || len(expiredRows) != 1 || expiredRows[0].RecordID != *r.RecordID {
			t.Fatalf("expired pending list = %+v, %v", expiredRows, err)
		}
		if _, err := m.Dismiss(t.Context(), *r.RecordID, fixtureOperator); err != nil {
			t.Fatalf("Dismiss(owner) = %v", err)
		}
		if rows, err := m.PendingForApprover(t.Context(), fixtureOperator, PendingStates{Expired: true}); err != nil || len(rows) != 0 {
			t.Fatalf("after Dismiss expired list = %+v, %v; want empty", rows, err)
		}
	})

	t.Run("release-reuse-and-proxy", func(t *testing.T) {
		m, enr, key, _ := newPlaceholderFixture(t, bound(rule("DEEL_API_KEY", "example")))
		judged := policytest.Proxied(policytest.Judged(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierJudge, "deel-proxy-v1"), 600, "ordinary work"), "example")
		retag(t, m, judged)
		m.Judge = func(PendingRequest) {}
		_, grantID := scopedGrant(t, m, enr, key, "DEEL_API_KEY")

		rel, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
		if err != nil || rel.Airlock == nil || rel.Airlock.ProxyPassword == "" {
			t.Fatalf("Values = %+v, %v", rel, err)
		}
		airlockVals, _, err := m.AirlockValues(t.Context(), grantID)
		if err != nil || airlockVals["DEEL_API_KEY"].Slots["value"] != "deel-proxy-v1" {
			t.Fatalf("AirlockValues = %+v, %v", airlockVals, err)
		}
		conn, err := m.AirlockConnection(t.Context(), rel.Airlock.ProxyPassword)
		if err != nil || conn.GrantID != grantID {
			t.Fatalf("AirlockConnection = %+v, %v", conn, err)
		}
		list, err := m.ProxyGrantsOfEnrollment(t.Context(), enr, "", []string{"DEEL_API_KEY"})
		if err != nil || len(list) != 1 || list[0].GrantID != grantID {
			t.Fatalf("ProxyGrantsOfEnrollment = %+v, %v", list, err)
		}
		reused, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "reuse same key", 600, "DEEL_API_KEY"), "")
		if err != nil || reused.State != "granted" || reused.GrantID == nil || *reused.GrantID != grantID {
			t.Fatalf("reuse Create = %+v, %v; want grant %s", reused, err, grantID)
		}

		// Demoting off judge tier ends the grant across release, proxy, and reuse.
		retag(t, m, policytest.Proxied(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-proxy-v1"), "example"))
		if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err == nil {
			t.Fatal("Values succeeded after judge tier removed")
		}
		if _, _, err := m.AirlockValues(t.Context(), grantID); err == nil {
			t.Fatal("AirlockValues succeeded after judge tier removed")
		}
		if _, err := m.AirlockConnection(t.Context(), rel.Airlock.ProxyPassword); err == nil {
			t.Fatal("AirlockConnection succeeded after judge tier removed")
		}
	})

	t.Run("terminal-parent-refuses-later-writes", func(t *testing.T) {
		m, enr, key := newScopedFixture(t)
		r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
		late := keyClaim(t, m, r, "DEEL_API_KEY")
		if err := m.Cancel(t.Context(), r.ID, enr); err != nil {
			t.Fatalf("Cancel = %v", err)
		}
		if _, err := m.ApplyJudgeKeyResult(t.Context(), late, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"}); !errors.Is(err, ErrTerminal) {
			t.Fatalf("ApplyJudgeKeyResult after cancel = %v; want ErrTerminal", err)
		}
		if _, err := m.SaveJudgeKeyEvidence(t.Context(), late, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"}, "late"); !errors.Is(err, ErrTerminal) {
			t.Fatalf("SaveJudgeKeyEvidence after cancel = %v; want ErrTerminal", err)
		}
		if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "late", false); !errors.Is(err, ErrTerminal) {
			t.Fatalf("HandOverJudgeKeys after cancel = %v; want ErrTerminal", err)
		}
		session, err := m.signInToThePage(t.Context(), fixtureOperator)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, "DEEL_API_KEY"), true, session); !errors.Is(err, ErrTerminal) {
			t.Fatalf("ApplyPersonKeyDecision after cancel = %v; want ErrTerminal", err)
		}
		if g, e, a := terminalCounts(t, m, r); g != 0 || e != 1 || a != 1 {
			t.Fatalf("terminal counts after cancelled parent = %d/%d/%d; want 0/1/1", g, e, a)
		}
	})
}
