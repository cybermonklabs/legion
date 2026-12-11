package requests

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func TestOneRefusalEndsTheRequest(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
	late := keyClaim(t, m, r, secondJudgeKey)
	no := keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "deny")
	if no.State != "denied" || no.GrantID != "" || !strings.Contains(no.Detail, "This request will not be granted.") || !strings.Contains(no.Detail, "Tell whoever gave you this work.") {
		t.Fatalf("refusal = %+v", no)
	}
	got := readDecided(t, m, *r.RecordID)
	if got.events != 1 || got.actor != record.JudgeActor(judgeModel) || got.decidedBy != record.JudgeActor(judgeModel) || got.login != nil || len(got.approvers) != 0 {
		t.Fatalf("refusal's parent event = %+v", got)
	}
	var detail string
	if err := m.Store.Pool.QueryRow(t.Context(), `select decision_detail from requests where id=$1`, r.ID).Scan(&detail); err != nil || detail != no.Detail {
		t.Fatalf("persisted final text = %q,%v; want %q", detail, err, no.Detail)
	}
	before := keyState(t, m, r)
	audit := auditKinds(t, m, *r.RecordID)
	for _, word := range []string{"grant", "deny"} {
		if _, err := m.ApplyJudgeKeyResult(t.Context(), late, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: word}); !errors.Is(err, ErrTerminal) {
			t.Fatalf("late %s = %v", word, err)
		}
		if _, err := m.SaveJudgeKeyEvidence(t.Context(), late, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: word}, "late answer"); !errors.Is(err, ErrTerminal) {
			t.Fatalf("late %s evidence = %v", word, err)
		}
	}
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{secondJudgeKey}, "calls settled", false); !errors.Is(err, ErrTerminal) {
		t.Fatalf("terminal handover = %v", err)
	}
	if !reflect.DeepEqual(before, keyState(t, m, r)) || !reflect.DeepEqual(audit, auditKinds(t, m, *r.RecordID)) {
		t.Fatal("terminal refusal accepted a later result or notice")
	}
	if g, e, a := terminalCounts(t, m, r); g != 0 || e != 1 || a != 1 {
		t.Fatalf("refusal counts = %d/%d/%d", g, e, a)
	}
}

func TestJudgeKeyDecisionsSurvivePartialHandover(t *testing.T) {
	t.Parallel()
	for _, grantFirst := range []bool{false, true} {
		for _, expiry := range []bool{false, true} {
			t.Run(fmt.Sprintf("grant-first-%v/expiry-%v", grantFirst, expiry), func(t *testing.T) {
				m, enr, key := newScopedFixture(t)
				r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
				granted, unresolved := "DEEL_API_KEY", secondJudgeKey
				if !grantFirst {
					granted, unresolved = unresolved, granted
				}
				claim := keyClaim(t, m, r, unresolved)
				keyResult(t, m, keyClaim(t, m, r, granted), "grant")
				if _, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Error: "the model did not answer", Reason: "no verdict"}); err != nil {
					t.Fatal(err)
				}
				before := keyState(t, m, r)
				fresh := restartedScoped(m)
				if !reflect.DeepEqual(before, keyState(t, fresh, r)) {
					t.Fatal("restart changed partial decisions or original deadlines")
				}
				if _, err := tryKeyClaim(t, fresh, r, unresolved); !errors.Is(err, ErrTerminal) {
					t.Fatalf("spent attempt = %v", err)
				}
				if expiry {
					endHold(t, m, r.ID)
					if err := fresh.handOverDueJudgeKeys(t.Context()); err != nil {
						t.Fatal(err)
					}
					if err := fresh.handOverDueJudgeKeys(t.Context()); err != nil {
						t.Fatal(err)
					}
				} else {
					moved, err := fresh.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{unresolved}, "model failure", false)
					if err != nil || len(moved) != 1 || moved[0].Name != unresolved {
						t.Fatalf("partial handover = %+v,%v", moved, err)
					}
					if moved, err := fresh.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{unresolved}, "duplicate run", false); err != nil || len(moved) != 0 {
						t.Fatalf("duplicate move = %+v,%v", moved, err)
					}
				}
				after := keyState(t, fresh, r)
				g, u := after.Keys[keyIndex(after, granted)], after.Keys[keyIndex(after, unresolved)]
				if !reflect.DeepEqual(g, before.Keys[keyIndex(before, granted)]) || g.RecordID == "" {
					t.Fatal("handover changed a completed key")
				}
				if u.Controller != "person" || u.Result != "pending" || u.HandedOverAt == nil || u.Error != "the model did not answer" || u.AttemptID != claim.AttemptID {
					t.Fatalf("unresolved key = %+v", u)
				}
				if after.ExpiresAt != before.ExpiresAt || after.Parent.LifetimeSeconds != before.Parent.LifetimeSeconds || !expiry && !after.JudgeUntil.Equal(*before.JudgeUntil) {
					t.Fatal("handover extended accepted time")
				}
				var moves int
				if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from audit where request_id=$1 and kind='request.key-handed-over'`, r.ID).Scan(&moves); err != nil || moves != 1 {
					t.Fatalf("handover audits = %d,%v", moves, err)
				}
			})
		}
	}
	testPartialKeyViews(t)
}

func TestALateVerdictAfterHandoverIsRejected(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"grant", "deny"} {
		t.Run(word, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
			claim := keyClaim(t, m, r, "DEEL_API_KEY")
			if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{claim.Name}, "reserved purpose seed-approval", false); err != nil {
				t.Fatal(err)
			}
			before := keyState(t, m, r)
			audit := auditKinds(t, m, *r.RecordID)
			if _, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: word}); !errors.Is(err, ErrTerminal) {
				t.Fatalf("late verdict = %v", err)
			}
			if !reflect.DeepEqual(before, keyState(t, m, r)) || !reflect.DeepEqual(audit, auditKinds(t, m, *r.RecordID)) {
				t.Fatal("late result changed authority or audit")
			}
		})
	}
}

func TestJudgeKeyAuditFactsSurviveRestart(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"grant", "deny", "none"} {
		t.Run(word, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			const value = "fixture-credential-value-never-in-a-record"
			retag(t, m, policytest.Judged(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierJudge, value), 900, "ordinary work"))
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
			claim := keyClaim(t, m, r, "DEEL_API_KEY")
			result := JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: word, Reason: "the key's guidance was read", Detail: map[string]any{"priced": false, "tokens": map[string]int{"input": 1200, "output": 48}}}
			if word == "none" {
				result.Purpose = "seed-approval"
				result.Verdict = "grant"
			}
			if _, err := m.ApplyJudgeKeyResult(t.Context(), claim, result); err != nil {
				t.Fatal(err)
			}
			if word == "none" {
				if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{claim.Name}, "reserved purpose seed-approval", false); err != nil {
					t.Fatal(err)
				}
			}
			before := keyState(t, m, r)
			facts := auditKinds(t, m, *r.RecordID)
			fresh := restartedScoped(m)
			if !reflect.DeepEqual(before, keyState(t, fresh, r)) || !reflect.DeepEqual(facts, auditKinds(t, fresh, *r.RecordID)) {
				t.Fatal("restart changed key or audit facts")
			}
			k := before.Keys[0]
			if k.Model != judgeModel || k.Purpose != result.Purpose || k.Reason != result.Reason || k.Verdict != word || k.LifetimeSeconds == nil || *k.LifetimeSeconds != 600 {
				t.Fatalf("persisted facts = %+v", k)
			}
			if word == "none" {
				if k.HandedOverAt == nil || k.HandoverReason != "reserved purpose seed-approval" || k.Actor != "" {
					t.Fatalf("no-verdict provenance = %+v", k)
				}
			} else if k.Actor != record.JudgeActor(judgeModel) || k.RecordID == "" {
				t.Fatalf("decision provenance = %+v", k)
			}
			var persisted string
			if err := m.Store.Pool.QueryRow(t.Context(), `select jsonb_build_object('keys',(select jsonb_agg(to_jsonb(k)) from request_secrets k where k.request_id=$1),'audit',(select jsonb_agg(to_jsonb(a)) from audit a where a.request_id=$1),'records',(select jsonb_agg(to_jsonb(c)) from credential_requests c where c.enrollment_id=$2))::text`, r.ID, enr).Scan(&persisted); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(persisted, value) {
				t.Fatal("a credential value entered persisted decision evidence")
			}
		})
	}
}

func TestAJudgeKeyPolicyVetoIsATerminalDenial(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
	claim := keyClaim(t, m, r, "DEEL_API_KEY")
	retag(t, m, policytest.Judged(policytest.ListedSecret("DEEL_API_KEY", fixtureOperator, policy.TierJudge, otherPerson, "deel-v1"), 900, "ordinary"))
	d, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
	want := "DEEL_API_KEY: " + policy.ReasonRequesterNotListed
	if err != nil || d.State != "denied" || d.Detail != want || d.GrantID != "" {
		t.Fatalf("deterministic veto = %+v,%v", d, err)
	}
	if got := readDecided(t, m, *r.RecordID); got.events != 1 || got.actor != PolicyDeniedActor || got.decidedBy != PolicyDeniedActor || got.login != nil {
		t.Fatalf("policy event = %+v", got)
	}
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "settled", false); !errors.Is(err, ErrTerminal) {
		t.Fatalf("policy-denied notice = %v", err)
	}
}

func TestReservedPurposesHandOverRegardlessOfVerdict(t *testing.T) {
	t.Parallel()
	for _, purpose := range []string{"ordinary", "seed-approval", "root-pr-approval"} {
		for _, word := range []string{"grant", "deny"} {
			t.Run(purpose+"/"+word, func(t *testing.T) {
				m, enr, key := newScopedFixture(t)
				r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
				claim := keyClaim(t, m, r, "DEEL_API_KEY")
				d, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: purpose, Verdict: word, Reason: "permissive guidance"})
				if err != nil {
					t.Fatal(err)
				}
				s := keyState(t, m, r)
				if purpose == "ordinary" {
					if d.State != map[string]string{"grant": "granted", "deny": "denied"}[word] {
						t.Fatalf("ordinary control = %+v", d)
					}
					return
				}
				if d.State != "pending" || s.Keys[0].Purpose != purpose || s.Keys[0].Verdict != "none" || s.Keys[0].Result != "pending" {
					t.Fatalf("reserved purpose acquired model authority: %+v", s)
				}
				moved, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{claim.Name}, "reserved purpose "+purpose, false)
				if err != nil || len(moved) != 1 || moved[0].Purpose != purpose || moved[0].Controller != "person" {
					t.Fatalf("reserved handover = %+v,%v", moved, err)
				}
				if g, e, a := terminalCounts(t, m, r); g != 0 || e != 0 || a != 0 {
					t.Fatalf("reserved terminal counts = %d/%d/%d", g, e, a)
				}
			})
		}
	}
}

func TestCombineHandsAnUnknownWordToThePerson(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
	keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "grant")
	claim := keyClaim(t, m, r, secondJudgeKey)
	d, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "maybe", Reason: "an adapter returned an unknown word without an error"})
	if err != nil || d.State != "pending" || d.Key.Result != "pending" || d.Key.Verdict != "none" {
		t.Fatalf("unknown word = %+v,%v", d, err)
	}
	before := keyState(t, m, r)
	moved, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{secondJudgeKey}, "unknown verdict word", false)
	if err != nil || len(moved) != 1 || moved[0].Name != secondJudgeKey {
		t.Fatalf("unknown-word handover = %+v,%v", moved, err)
	}
	after := keyState(t, m, r)
	if !reflect.DeepEqual(before.Keys[0], after.Keys[0]) || after.Keys[0].Result != "granted" || after.State != "pending" {
		t.Fatal("unknown word changed a completed companion or refused the request")
	}
}
