package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestALooksLifeReachesTheClaimThatWorkedTheStep pins that the whole life of a production check's
// look reaches the one claim that works the checking role's step. The checking role's step is worked
// by a second agent of the role (tester-2), so the role's phases row names that claim. The look's
// start (lookStart), its retirement (retireLook, driven here by the check's close) and the check's
// close (closeCheck's issue_close) each name that claim, and the issue's close at the merge
// (linger.go) spares it, so the look runs on the agent that did the step and the check's own close,
// not the merge, ends it. Where the role's own claim works the step, every row names none
// (record.SuperviseClaimNamed) and the executor reads each as the role's own token (ClaimOf), so the
// same assertions hold on that token.
func TestALooksLifeReachesTheClaimThatWorkedTheStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		second bool
	}{
		{name: "a second agent works the checking role's step", second: true},
		{name: "the role's own claim works the step", second: false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckRig(t)
			seedMergingChild(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
			want, err := claim.NewToken("legion", "LEGION-209", claim.RoleTester)
			if err != nil {
				t.Fatalf("the tester's own token of LEGION-209: %v", err)
			}
			if tc.second {
				want = walkSecondAgent(t, "LEGION-209", claim.RoleTester)
			}
			seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: want,
				StepTask: "test", StepPlace: 2, Entry: 2, EntryTask: "Test the change."})
			rig.apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})

			// The look's start runs on the claim that works the step.
			if !rowNamesClaim(t, rig.pool, "LEGION-209", "start", want) {
				t.Fatalf("look 1's start does not reach %s: lookStart must name the claim that works the check's step", want)
			}
			// The issue's close at the merge spares that claim so the look can run: the check's own
			// close, below, is the one that ends it.
			if rowNamesClaim(t, rig.pool, "LEGION-209", "issue_close", want) {
				t.Fatalf("the issue's close at the merge reaches %s; it must spare the claim the look runs on", want)
			}

			// A pass closes the check (closeCheck) and retires the open look (markCheckClosed,
			// retireLook); both reach the claim the look ran on.
			if res := rig.apply("pass", intake.CheckReport{Issue: "LEGION-209", Claim: want, Look: 1, Verdict: "pass", Summary: "driven in production"}); res.Refusal != nil {
				t.Fatalf("the pass report = %+v, want it closes the check", res.Refusal)
			}
			if !rowNamesClaim(t, rig.pool, "LEGION-209", "retire_look", want) {
				t.Fatalf("the look's retirement does not reach %s: retireLook must name the claim that works the check's step", want)
			}
			if !rowNamesClaim(t, rig.pool, "LEGION-209", "issue_close", want) {
				t.Fatalf("the check's close does not reach %s: closeCheck's issue_close must name the claim that works the check's step", want)
			}
		})
	}
}
