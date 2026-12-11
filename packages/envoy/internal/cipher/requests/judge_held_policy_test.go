package requests

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// refreshingMemberKind publishes a new policy during a held answer's first Dispatch read,
// after the answer captured the set its scope digest and key metadata name.
type refreshingMemberKind struct {
	base   projectaccess.Access
	once   sync.Once
	change func()
}

func (r *refreshingMemberKind) MemberKind(ctx context.Context, person string) (string, error) {
	r.once.Do(r.change)
	return r.base.MemberKind(ctx, person)
}

func (r *refreshingMemberKind) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	return r.base.Access(ctx, project, person)
}

func (r *refreshingMemberKind) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return r.base.States(ctx, projects)
}

// TestTheHeldAnswerUsesOneCapturedPolicySet holds the posted judge's input to the same snapshot
// rule as its decision: a policy refresh during the first Dispatch read must not mix a later
// requesters list, administrator tag or project tag into facts certified by the earlier scope
// digest and revision. The later key is human tier, which the administrator tag demands
// (policy.ReasonAdminTier). The next read sees the new set, so this is no frozen-policy fixture.
func TestTheHeldAnswerUsesOneCapturedPolicySet(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 900, "original guidance")
	m.JudgeRemote = true
	req := pendingJudgeable(t, m, enr, key, "read the release report", 600, "DEEL_API_KEY")
	captured := m.Policy.Get()
	digest := m.scopeForDecision(t.Context(), *req.RecordID)
	changed := false
	m.Projects = &refreshingMemberKind{base: m.Projects, change: func() {
		changed = true
		s := retagged(t, fixtureStore(m), "DEEL_API_KEY", policy.TagRequesters, otherPerson)
		s.Tags[policy.TagTier] = policy.TierHuman
		s.Tags[policy.TagAdmin] = policy.AdminTrue
		s.Tags[policy.TagMaxGrant] = "15m"
		s.Tags[policy.TagProject] = privProject
		s.Tags[policy.TagGuidance] = "guidance published during the read"
		retag(t, m, s)
	}}
	answer, err := m.JudgeHeld(t.Context(), "", *req.RecordID)
	if err != nil || len(answer.Records) != 1 {
		t.Fatalf("JudgeHeld=%+v, %v; want the one held record", answer, err)
	}
	if !changed || m.Policy.Get().Head.Revision == captured.Head.Revision {
		t.Fatal("the read published no later revision, so it crossed no policy change")
	}
	got := answer.Records[0]
	if got.ScopeDigest != digest || got.PolicyRevision != captured.Head.Revision || len(got.Keys) != 1 || got.Keys[0].Guidance != "original guidance" {
		t.Fatalf("held answer=%+v; want its captured scope, revision %d and original guidance", got, captured.Head.Revision)
	}
	if len(got.Checks) != 1 || got.Checks[0].PolicyError != "" || got.Checks[0].ProjectError != "" || got.Checks[0].Outcome != policy.Approval || got.Checks[0].Admin || got.Checks[0].Private {
		t.Fatalf("held facts=%+v; want the captured policy's approval, non-administrator and no private project", got.Checks)
	}
	next, err := m.JudgeHeld(t.Context(), "", *req.RecordID)
	if err != nil || len(next.Records) != 1 || len(next.Records[0].Checks) != 1 {
		t.Fatalf("next JudgeHeld=%+v, %v; want the record under the later policy", next, err)
	}
	now := next.Records[0]
	if now.PolicyRevision == captured.Head.Revision || now.Checks[0].Outcome != policy.Deny || !now.Checks[0].Admin || !now.Checks[0].Private {
		t.Fatalf("next held answer=%+v; want the later policy's denial, administrator tag and private project", now)
	}
}
