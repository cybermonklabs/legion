package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnUpgradeRunsNoStepAgainThatTheReleaseBeforeFinished(t *testing.T) {
	t.Parallel()
	reviewing, atTesting := leftInReviewing, defaultStepsAtTesting
	reviewing.finishedUncounted, atTesting.finishedUncounted = true, true
	for _, tc := range []struct {
		name string
		left leftIssue
	}{
		{"reviewing after the implementer of an owner's plan", reviewing},
		{"testing after the implementer of the default steps", atTesting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), tc.left)
			if runs := textRows(t, r.st.Pool(), `select concat_ws(' ', (attempt).place::text, (attempt).starts::text, run) from step_starts
				where issue = $1 and task = $2 and kind = 'step' and (attempt).place < $3`, r.key, tc.left.task, tc.left.place); len(runs) != 0 {
				t.Fatalf("the store the release before left holds the runs %q of %s at task %s before step %d, want none: the case is a release that counted no start of the steps it finished",
					runs, r.key, tc.left.task, tc.left.place)
			}
			r.boot()
			r.meet(claim.RoleArchitect)
			r.resumedInItsSession(claim.RoleArchitect)
			r.meet(tc.left.role())
			r.resumedInItsSession(tc.left.role())
			testwait.Eventually(t, "the boot of "+r.cfg.Project+" to finish its first task roster pass", func() bool {
				return len(textRows(t, r.st.Pool(), `select event_id from processed_events where source = 'daemon' and event_id = $1`,
					bootPassEvent(r.cfg.Project, 1))) == 1
			})
			resumed := []claim.Token{r.token(claim.RoleArchitect), r.token(tc.left.role())}
			if testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool { return len(r.launchedClaimsBut(resumed...)) > 0 }) {
				t.Fatalf("the upgrade of %s, which the release before left at its finished %s and its %s's step %d, launched %v beside the architect and the %s it resumed: want no step run again",
					r.key, tc.left.steps[0], tc.left.role(), tc.left.place, r.launchedClaimsBut(resumed...), tc.left.role())
			}
			if stage, err := store.ReadTaskWorkflowImport(t.Context(), r.st.Pool(), r.key); err != nil || !stage.Imported {
				t.Fatalf("the import of %s = %+v, %v: want it sealed by Dispatch's receipt", r.key, stage, err)
			}
			view := readTypedPlan(t, typedPlanDispatchClient(t, r.cfg), r.key)
			finished := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Role == tc.left.steps[0] })
			if finished < 0 || view.Tasks[finished].Ready || !slices.ContainsFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool {
				return a.ID == view.Tasks[finished].Attempt && a.Current && a.Report != nil && a.Report.Verdict == "pass"
			}) {
				t.Fatalf("Dispatch holds the tasks %+v and the attempts %+v of %s: want the finished %s's task taken by a current passed attempt",
					view.Tasks, view.Attempts, r.key, tc.left.steps[0])
			}
		})
	}
}

func (r *leftIssueRig) launchedClaimsBut(resumed ...claim.Token) []claim.Token {
	r.t.Helper()
	var launched []claim.Token
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && !slices.Contains(resumed, call.Spec.Claim) {
			launched = append(launched, call.Spec.Claim)
		}
	}
	return launched
}
