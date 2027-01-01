package daemon

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// The implementer of a root's plan finishes task a and its reviewer starts the review that needs a.
// A person moves the root to Backlog, then back to todo. The review continues at its own task under
// a new attempt of the same team that reviews a's finished attempt, and task a gets no new attempt:
// no implementer starts.
func TestAResumedRootContinuesItsStoppedReviewAndDoesNotRunItsFinishedImplementationAgain(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	root := r.key
	if status, body := r.registerPlan(r.document("plan.md", implementedThenReviewed(root)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's task-form plan = %d %s, want 200", root, status, body)
	}
	approveTypedPlan(r)
	implementer, start := takeTypedPlanTask(r, "a")
	head := r.repo.Commit(t, claim.IssueBranch(root), map[string]string{"a.txt": "implemented a\n"}, "implement a")
	submitTypedPlanReport(t, client, implementer, start, report.Facts{Summary: "Implemented a.", Commit: head, Body: `{"summary":"Implemented a."}`})
	reviewer := r.taskLaunchOf(root, claim.RoleReviewer, 0)
	before := readTypedPlan(t, client, root)
	finished, review := typedPlanSlot(t, before, "a"), typedPlanSlot(t, before, "review")
	if finished.Attempt != start.Run || finished.Ready || finished.LaunchReady || review.Attempt == "" {
		t.Fatalf("premise: task a must hold its finished attempt %s and the review a current attempt: a %+v, review %+v", start.Run, finished, review)
	}
	stopped, found := taskAttemptOf(before, review.Attempt)
	if !found || stopped.TaskKey != review.Key {
		t.Fatalf("premise: the review's attempt %s must be in the workflow of %s: %+v", review.Attempt, root, before.Attempts)
	}

	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	testwait.Eventually(t, "the release of "+string(reviewer), func() bool {
		_, releases := processEnds(r.rt, reviewer)
		return releases > 0
	})
	r.waitPhaseOf(root, phase.Done)
	from := len(r.rt.Calls())

	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "todo"}, http.StatusOK, nil)
	testwait.Eventually(t, "the re-admission of "+root+" on its person's todo", func() bool {
		got, ok := r.d.state().Issues[root]
		return ok && got.Phase != phase.Done
	})
	architect := r.worker(claim.RoleArchitect)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the launch of "+string(architect.token)+" on its issue's todo", func() bool {
		return len(launchesSince(r.rt, architect.token, from)) > 0
	})
	architect.attach(lastLaunch(t, r.rt, architect.token))
	r.openTaskGate()
	launchOf := func(role claim.Role) *claim.Token {
		for _, call := range r.rt.Calls()[from:] {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == root && call.Spec.Role == role {
				return &call.Spec.Claim
			}
		}
		return nil
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the launch of the reviewer or the implementer of "+root+" after its todo", func() bool {
		return launchOf(claim.RoleImplementer) != nil || launchOf(claim.RoleReviewer) != nil
	})

	finishedOnly := func() bool {
		if token := launchOf(claim.RoleImplementer); token != nil {
			t.Fatalf("the todo launched %s's implementer %s again; want its finished task a left alone", root, *token)
		}
		view := readTypedPlan(t, client, root)
		slot := typedPlanSlot(t, view, "a")
		var attempts []string
		for _, attempt := range view.Attempts {
			if attempt.TaskKey == finished.Key && (attempt.ID != start.Run || attempt.Report != nil) {
				attempts = append(attempts, attempt.ID)
			}
		}
		if slot.Key != finished.Key || slot.Ready || slot.LaunchReady || slot.Cancelled || slot.ClosedAt != nil ||
			!slices.Equal(attempts, []string{start.Run}) {
			t.Fatalf("%s's finished task a after the todo = slot %+v with reported attempts %v; want it not ready, with only its reported attempt %s",
				root, slot, attempts, start.Run)
		}
		return true
	}
	finishedOnly()
	after := readTypedPlan(t, client, root)
	continued := typedPlanSlot(t, after, "review")
	resumed, found := taskAttemptOf(after, continued.Attempt)
	if continued.Key != review.Key || continued.ClosedAt != nil || continued.Attempt == "" || continued.Attempt == review.Attempt ||
		!found || resumed.TaskKey != review.Key || resumed.TeamRun != stopped.TeamRun ||
		!slices.Contains(resumed.Inputs, dispatch.WorkflowInput{Attempt: start.Run, Attests: true}) {
		t.Fatalf("%s's review after the todo = slot %+v, attempt %+v; want task %s open again under a new attempt of team %s, not %s, "+
			"that reviews task a's finished attempt %s", root, continued, resumed, review.Key, stopped.TeamRun, review.Attempt, start.Run)
	}
	if !testwait.Holds(3*time.Second, 100*time.Millisecond, finishedOnly) {
		t.Fatalf("%s's finished task a changed after the todo", root)
	}
}
