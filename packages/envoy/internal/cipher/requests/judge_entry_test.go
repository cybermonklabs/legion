// packages/envoy/internal/cipher/requests/judge_entry_test.go
// The judge entry decides who holds a request, and nothing the judge reads on its own side does:
// a key the judge's admitted-keys file names (R8) is still its person's when the policy gives the
// judge no entry for it.
package requests

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// TestAnEligibleKeyWithNoJudgeEntryReachesItsPerson: a human-tier key that carries guidance but no
// judge tag, the judge entry that makes a key the judge's, is one an admitted-keys file could name
// by that guidance's digest; on a broker beside which the judge runs (JudgeRemote), its request is
// all the same written pending for its person, with no hold, listed on that person's page, and in
// no held answer, so cipher-judge, which asks its model only about a record the held answer names,
// makes no model call for it; and the scopes route refuses the name (ErrNoJudgeScope), so no replay
// reads it as the judge's either. The control, a key with a judge tag asked for beside it, is held
// and is the held answer's one record.
func TestAnEligibleKeyWithNoJudgeEntryReachesItsPerson(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	const guidance = "grant for the release job"
	guided := policytest.Secret("GUIDED_KEY", fixtureOperator, policy.TierHuman, "guided-v1")
	guided.Tags[policy.TagGuidance] = guidance
	retag(t, m, guided)
	if got := m.Policy.Get().Secrets["GUIDED_KEY"].Guidance; got != guidance {
		t.Fatalf("the policy serves GUIDED_KEY with guidance %q; want %q, which an admitted-keys file names by its digest (GuidanceDigest)", got, guidance)
	}

	req := pendingJudgeable(t, m, enr, key, "post the release notes for INFRA-1353", 600, "GUIDED_KEY")
	if req.JudgeDeciding || req.Approver == nil || *req.Approver != fixtureOperator {
		t.Fatalf("the request for GUIDED_KEY = %+v; want it pending for %s and not the judge's", req, fixtureOperator)
	}
	if _, holds := judgeHold(t, m, req.ID); holds {
		t.Fatal("the request for GUIDED_KEY holds a judge_until; want none, a key with no judge entry being its person's")
	}
	if !slices.Contains(listedFor(t, m, fixtureOperator), *req.RecordID) {
		t.Errorf("GET /v1/pending for %s does not list the record; want its person's card", fixtureOperator)
	}
	if held := heldRecords(t, m); len(held) != 0 {
		t.Fatalf("the held answer names %+v; want nothing, so the judge asks its model about nothing", held)
	}
	if scope, err := m.JudgeScope(t.Context(), "GUIDED_KEY"); !errors.Is(err, ErrNoJudgeScope) {
		t.Errorf("JudgeScope(GUIDED_KEY) = %+v, %v; want ErrNoJudgeScope", scope, err)
	}

	judged := pendingJudgeable(t, m, enr, key, "post the release notes for INFRA-1353", 600, "DEEL_API_KEY")
	if held := heldRecords(t, m); !judged.JudgeDeciding || len(held) != 1 || held[0].RequestID != judged.ID {
		t.Fatalf("control: the request for DEEL_API_KEY, a key with a judge tag, = %+v, the held answer %+v; want it held and the answer's one record", judged, held)
	}
}
