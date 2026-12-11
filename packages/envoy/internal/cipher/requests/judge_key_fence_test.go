package requests

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestJudgeKeyEvidenceAndDecisionBindTheirOwnScopes(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
	claim := keyClaim(t, m, r, "DEEL_API_KEY")
	before := keyState(t, m, r)
	answer := JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Error: "the model timed out", Reason: "unfinished reasoning"}
	if _, err := m.ApplyJudgeKeyResult(t.Context(), claim, answer); err != nil {
		t.Fatal(err)
	}
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{claim.Name}, "model timeout", false); err != nil {
		t.Fatal(err)
	}
	// The person's fresh page shows a different profile scope. It cannot change
	// what the spent model attempt saw or the parent's accepted lifetime.
	m.Policy = policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, policytest.KindsFile(`{"name":"DEEL_API_KEY","proxy":"example"}`), fixtureService)
	printed := personScopes(t, m, r, claim.Name)
	if printed[0].ScopeDigest == claim.Scope.Digest {
		t.Fatal("the profile change did not change the person's shown scope")
	}
	session, err := m.signInToThePage(t.Context(), fixtureOperator)
	if err != nil {
		t.Fatal(err)
	}
	d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, printed, true, session)
	if err != nil || d.Key.Result != "granted" || d.GrantID != "" {
		t.Fatalf("independent person decision = %+v,%v", d, err)
	}
	k := d.Key
	if k.ModelScopeDigest != claim.Scope.Digest || k.ModelPolicyRevision == nil || *k.ModelPolicyRevision != claim.Scope.Revision || k.ScopeDigest != printed[0].ScopeDigest || k.PolicyRevision == nil || *k.PolicyRevision != m.Policy.Get().Head.Revision || k.Model != answer.Model || k.Reason != answer.Reason || k.Error != answer.Error || k.Verdict != "none" || k.Attempt != "claimed" {
		t.Fatalf("the person's authority replaced model evidence: %+v", k)
	}
	if got := keyState(t, m, r); got.Parent.LifetimeSeconds != before.Parent.LifetimeSeconds || !got.JudgeUntil.Equal(*before.JudgeUntil) || got.ExpiresAt != before.ExpiresAt {
		t.Fatal("the fresh scope extended accepted time")
	}
	last := keyResult(t, m, keyClaim(t, m, r, secondJudgeKey), "grant")
	if last.GrantID == "" || last.FinalizeError != nil {
		t.Fatalf("assembly of independently approved scopes = %+v", last)
	}
	fresh := restartedScoped(m)
	if got := keyState(t, fresh, r).Keys[0]; !reflect.DeepEqual(got, k) {
		t.Fatalf("restart replaced per-key scope facts: before=%+v after=%+v", k, got)
	}
}

func TestJudgeKeyScopeAndPolicyFailuresKeepAttemptsSpent(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"scope", "policy"} {
		t.Run(failure, func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
			claim := keyClaim(t, m, r, "DEEL_API_KEY")
			old := m.Policy
			next := policytest.Roll(t, old, fixtureStore(m), m.Store, policytest.KindsFile(`{"name":"DEEL_API_KEY","proxy":"example"}`), fixtureService)
			want := ErrScopeChanged
			if failure == "scope" {
				m.Policy = next
			} else {
				// A different profile generation cannot be reached by catching up
				// this process's immutable file. No unbound-policy bypass is used.
				want = policy.ErrPolicyStale
			}
			result := JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant", Reason: "the paid answer"}
			before := committedOf(t, m)
			if _, err := m.ApplyJudgeKeyResult(t.Context(), claim, result); !errors.Is(err, want) {
				t.Fatalf("authority failure = %v; want %v", err, want)
			} else {
				if after := committedOf(t, m); after != before {
					t.Fatalf("the rejected authority transaction wrote rows: before=%+v after=%+v", before, after)
				}
				saveRejectedKeyAnswer(t, m, claim, result, err)
			}
			k := keyState(t, m, r).Keys[0]
			if k.Attempt != "claimed" || k.ModelScopeDigest != claim.Scope.Digest || k.ModelPolicyRevision == nil || *k.ModelPolicyRevision != claim.Scope.Revision || k.ScopeDigest != "" || k.PolicyRevision != nil || k.Verdict != "grant" || k.Result != "pending" || k.RecordID != "" {
				t.Fatalf("failed authority lost or rebound paid evidence: %+v", k)
			}
			var auditScope, auditRevision string
			var fenced bool
			if err := m.Store.Pool.QueryRow(t.Context(), `select detail->>'model_scope_digest',detail->>'model_policy_revision',detail ? 'policy_revision' from audit where request_id=$1 and kind='request.judged'`, r.ID).Scan(&auditScope, &auditRevision, &fenced); err != nil {
				t.Fatal(err)
			}
			if auditScope != claim.Scope.Digest || auditRevision != revisionText(claim.Scope.Revision) || fenced {
				t.Fatal("evidence-only audit invented a successful revision fence")
			}
			if _, err := m.ClaimJudgeKey(t.Context(), *r.RecordID, claim.Name, claim.Scope); !errors.Is(err, ErrTerminal) {
				t.Fatalf("reclaimed a spent answer: %v", err)
			}
			before = committedOf(t, m)
			if _, err := m.SaveJudgeKeyEvidence(t.Context(), claim, result, "again"); !errors.Is(err, ErrTerminal) {
				t.Fatalf("duplicate evidence = %v", err)
			}
			if after := committedOf(t, m); after != before {
				t.Fatal("duplicate evidence wrote another row")
			}
		})
	}
}

func TestJudgeKeyCatchUpKeepsShownAndCommittedRevisionsDistinct(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	s := newBehindScene(t, m, "")
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
	claim := keyClaim(t, m, r, "DEEL_API_KEY")
	head := moveHead(t, m, s.ahead, func() { unrelated(s.local, "UNRELATED_SCOPE") })
	lists := s.view.ListCount.Load()
	d := keyResult(t, m, claim, "grant")
	if d.Key.ModelScopeDigest != claim.Scope.Digest || d.Key.ScopeDigest != claim.Scope.Digest || d.Key.ModelPolicyRevision == nil || *d.Key.ModelPolicyRevision != claim.Scope.Revision || d.Key.PolicyRevision == nil || *d.Key.PolicyRevision != head.Revision || claim.Scope.Revision == head.Revision {
		t.Fatalf("shown revision was rebound to the fence: %+v", d.Key)
	}
	if got := s.view.ListCount.Load() - lists; got != 1 {
		t.Fatalf("catch-up loads = %d; want one", got)
	}
	requireRevision(t, m, r.ID, head.Revision)
}

func TestKeyedGuardMissRollsBackItsRecordAndAudit(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
	claim := keyClaim(t, m, r, "DEEL_API_KEY")
	if _, err := m.Store.Pool.Exec(t.Context(), `create function skip_key_decision() returns trigger language plpgsql as $$ begin return null; end $$;
		create trigger skip_key_decision before update of key_result on request_secrets for each row execute function skip_key_decision()`); err != nil {
		t.Fatal(err)
	}
	before := committedOf(t, m)
	if _, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"}); !errors.Is(err, ErrTerminal) {
		t.Fatalf("guarded no-row key update = %v", err)
	}
	if after := committedOf(t, m); after != before {
		t.Fatalf("guard miss leaked a record, event, grant or audit: before=%+v after=%+v", before, after)
	}
	k := keyState(t, m, r).Keys[0]
	if k.Attempt != "claimed" || k.Result != "pending" || k.RecordID != "" || k.Verdict != "" || k.PolicyRevision != nil {
		t.Fatalf("guard miss changed the key or released its claim: %+v", k)
	}
}

func TestKeyedFinalizationRechecksPriorProfileAuthority(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
	first := keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "grant").Key
	m.Policy = policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, policytest.KindsFile(`{"name":"DEEL_API_KEY","proxy":"example"}`), fixtureService)
	// This key's own scope is unchanged. It may persist, but it cannot rebind
	// the first key's old fingerprint or assemble authority the first never gave:
	// the first key's changed profile ends its decision, as it ends a grant of it
	// at a release, so the final grant denies the request.
	last := keyClaim(t, m, r, secondJudgeKey)
	d, err := m.ApplyJudgeKeyResult(t.Context(), last, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
	const want = "the decision on DEEL_API_KEY no longer stands: DEEL_API_KEY's profile changed since this grant was decided: its entry in the profiles file, or the tier or max-grant tag of its source key DEEL_API_KEY"
	if err != nil || d.Key.Result != "granted" || d.GrantID != "" || d.FinalizeError != nil || d.AggregateRecordID != "" || d.State != "denied" || d.Detail != want {
		t.Fatalf("finalization accepted stale prior profile authority: %+v,%v; want the request denied with %q", d, err, want)
	}
	if got := keyState(t, m, r).Keys[0]; !reflect.DeepEqual(got, first) {
		t.Fatal("the final actor rebound a prior scoped decision")
	}
	if g, e, a := terminalCounts(t, m, r); g != 0 || e != 1 || a != 1 {
		t.Fatalf("failed assembly wrote terminal rows %d/%d/%d; want one denial and no grant", g, e, a)
	}
}

func TestKeyedDispatchFactsThatAgeWhileWaitingForTheHeadDecideNothing(t *testing.T) {
	t.Parallel()
	for _, visibility := range []string{"public", "private"} {
		t.Run(visibility, func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, bound(), publicTeam)
			policytest.JudgeTags(t, fixtureStore(m), m.Policy, "TEAM_TOKEN", 900, "ordinary")
			m.Judge = func(PendingRequest) {}
			r := scopedPending(t, m, enr, key, "TEAM_TOKEN")
			claim := keyClaim(t, m, r, "TEAM_TOKEN")
			if visibility == "private" {
				dispatch.SetRow(teamProject, privateTeam(otherPerson))
			}
			fake := clocktest.New(time.Now())
			client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
			client.UseClock(fake.Now)
			m.Projects = client
			holder, waiting := heldHead(t, m)
			before := committedOf(t, m)
			answer := onItsOwn(func() (KeyDecision, error) {
				return m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
			})
			waiting()
			fake.Advance(projectaccess.CacheTTL)
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the key result held behind the policy head", answer)
			if !errors.Is(got.err, ErrProjectAccessUnavailable) || got.value.GrantID != "" {
				t.Fatalf("aged %s Dispatch facts = %+v,%v", visibility, got.value, got.err)
			}
			if after := committedOf(t, m); after != before {
				t.Fatal("aged facts decided a key, wrote an audit or ended the parent")
			}
			if k := keyState(t, m, r).Keys[0]; k.Attempt != "claimed" || k.Result != "pending" || k.Verdict != "" {
				t.Fatalf("aged facts lost the claim or invented a decision: %+v", k)
			}
		})
	}
}
