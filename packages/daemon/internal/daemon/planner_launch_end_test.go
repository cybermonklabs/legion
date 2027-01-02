package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const plannerlessPlan = `:::plan_task{#work role="implementer" merges="false" workspace="worktree"}
Implement the change.
:::
`

const plannerOnlyPlan = `:::plan_task{#planner role="planner" workspace="worktree"}
Plan the change.
:::
`

type plannerLaunch struct {
	task, attempt string
	launch        uint64
	claim         claim.Token
}

func TestAPlanWithoutThePlannerEndsThePlannerLaunchThatHadNoSession(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	approveTypedPlan(r)
	planner := awaitPlannerLaunch(r, client, "default", true)
	if status, body := r.registerPlan(r.document("plan.md", plannerlessPlan), 1); status != http.StatusOK {
		t.Fatalf("register the plan without the planner = %d %s, want 200", status, body)
	}
	ended := awaitPlannerLaunchEnd(r, client, planner)
	saved := savedPlannerLaunch(r, planner)
	if ended.Retired || ended.ScopeEndedAt != nil || ended.Session != "" || ended.EndedAt == nil ||
		saved.ExecutionEndedAt == nil || !ended.EndedAt.Equal(*saved.ExecutionEndedAt) {
		t.Fatalf("Dispatch holds the planner's launch as %+v, the daemon as %+v, want the observed end of its process", ended, saved)
	}
}

func TestAPlanWithoutThePlannerEndsThePlannerLaunchWhoseProcessNeverStarted(t *testing.T) {
	t.Parallel()
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		refuse := func(ctx context.Context) error {
			if task, ok := taskLaunchFrom(ctx); ok && task.Definition.Role == string(claim.RolePlanner) {
				return runtime.ErrNoProcessStarted
			}
			return nil
		}
		r.spawnHold.Store(&refuse)
	})
	approveTypedPlan(r)
	planner := awaitPlannerLaunch(r, client, "default", false)
	if status, body := r.registerPlan(r.document("plan.md", plannerlessPlan), 1); status != http.StatusOK {
		t.Fatalf("register the plan without the planner = %d %s, want 200", status, body)
	}
	ended := awaitPlannerLaunchEnd(r, client, planner)
	saved := savedPlannerLaunch(r, planner)
	if ended.Retired || ended.ScopeEndedAt == nil || ended.EndedAt == nil || !ended.EndedAt.Equal(*ended.ScopeEndedAt) ||
		saved.ScopeEnd == nil || saved.ScopeEnd.Kind != "not_started" || !saved.ScopeEnd.At.Equal(*ended.ScopeEndedAt) ||
		saved.ExecutionEndedAt != nil {
		t.Fatalf("Dispatch holds the planner's launch as %+v, the daemon as %+v, want the no-start the daemon recorded", ended, saved)
	}
}

func TestAPlannerTheDaemonCannotStopKeepsItsLaunchOpenUntilItsProcessEnds(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	artifact := r.document("plan.md", plannerOnlyPlan)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the planner's plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	planner := awaitPlannerLaunch(r, client, "", true)
	r.rt.FailStop(errors.New("the runtime cannot reach the planner's process"))
	updateTypedPlan(r, artifact, 2, plannerlessPlan, http.StatusOK)
	testwait.Until(t, "the daemon's refused stop of the planner", func() ([]fake.Call, bool) {
		stops := r.rt.CallsOf("Stop")
		return stops, slices.ContainsFunc(stops, func(call fake.Call) bool { return call.Locator.Claim == planner.claim })
	})
	if held := plannerLaunchIn(readTypedPlan(t, client, r.key), planner); held.Retired || held.EndedAt != nil || held.ScopeEndedAt != nil {
		t.Fatalf("Dispatch ended the planner's launch, whose process the daemon could not stop: %+v", held)
	}
	if saved := savedPlannerLaunch(r, planner); saved.EndedAt != nil || saved.ExecutionEndedAt != nil || saved.ScopeEnd != nil {
		t.Fatalf("the daemon ended the planner's launch, whose process it could not stop: %+v", saved)
	}
	again := r.upload("plan.md", plannerOnlyPlan+"\n"+plannerlessPlan, r.live(artifact).Token)
	if status, body := r.registerPlan(artifact, again.version); status == http.StatusOK || !strings.Contains(body, "cannot be re-added") {
		t.Fatalf("re-adding the planner while its launch runs = %d %s, want a refusal", status, body)
	}
	r.rt.FailStop(nil)
	ended := awaitPlannerLaunchEnd(r, client, planner)
	saved := savedPlannerLaunch(r, planner)
	if ended.Retired || ended.ScopeEndedAt != nil || ended.EndedAt == nil ||
		saved.ExecutionEndedAt == nil || !ended.EndedAt.Equal(*saved.ExecutionEndedAt) {
		t.Fatalf("Dispatch holds the planner's launch as %+v, the daemon as %+v, want the observed end of its stopped process", ended, saved)
	}
	updateTypedPlan(r, artifact, again.version+1, plannerOnlyPlan+"\n"+plannerlessPlan, http.StatusOK)
}

func awaitPlannerLaunch(r *tasksRig, client *dispatch.HTTPClient, source string, spawned bool) plannerLaunch {
	t := r.t
	t.Helper()
	var planner plannerLaunch
	testwait.Until(t, "the planner's launch", func() (string, bool) {
		view := readTypedPlan(t, client, r.key)
		spawns := r.rt.CallsOf("Spawn")
		seen := fmt.Sprintf("%d spawns;", len(spawns))
		if view.Plan != nil {
			seen += " plan source " + view.Plan.Source + ";"
		}
		i := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "planner" })
		if view.Plan == nil || source != "" && view.Plan.Source != source || i < 0 || view.Tasks[i].Attempt == "" {
			return fmt.Sprintf("%s slots %+v", seen, view.Tasks), false
		}
		slot := view.Tasks[i]
		attempt, found := taskAttemptOf(view, slot.Attempt)
		seen += fmt.Sprintf(" slot %s %s attempt %s launches %+v;", slot.Key, slot.State, slot.Attempt, attempt.Launches)
		if !found || len(attempt.Launches) != 1 || attempt.Launches[0].Session != "" || attempt.Launches[0].EndedAt != nil {
			return seen, false
		}
		saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, slot.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		seen += fmt.Sprintf(" saved %t %+v", found, saved)
		if !found || saved.Launch != attempt.Launches[0].Number || saved.Session != "" || saved.EndedAt != nil {
			return seen, false
		}
		tried := slices.ContainsFunc(spawns, func(call fake.Call) bool { return call.Spec.Claim == saved.Claim })
		if !tried || spawned != (saved.ProcessLocator != nil) {
			return seen, false
		}
		planner = plannerLaunch{task: slot.Key, attempt: slot.Attempt, launch: saved.Launch, claim: saved.Claim}
		return seen, true
	})
	return planner
}

func awaitPlannerLaunchEnd(r *tasksRig, client *dispatch.HTTPClient, planner plannerLaunch) dispatch.WorkflowLaunch {
	t := r.t
	t.Helper()
	return testwait.Until(t, "Dispatch to end the dropped planner's launch", func() (dispatch.WorkflowLaunch, bool) {
		ended := plannerLaunchIn(readTypedPlan(t, client, r.key), planner)
		return ended, ended.Retired || ended.EndedAt != nil || ended.ScopeEndedAt != nil
	})
}

func plannerLaunchIn(view dispatch.WorkflowSnapshot, planner plannerLaunch) dispatch.WorkflowLaunch {
	attempt, _ := taskAttemptOf(view, planner.attempt)
	for _, launch := range attempt.Launches {
		if launch.Number == planner.launch {
			return launch
		}
	}
	return dispatch.WorkflowLaunch{}
}

func savedPlannerLaunch(r *tasksRig, planner plannerLaunch) store.SavedTaskLaunch {
	r.t.Helper()
	saved, found, err := r.st.LatestTaskLaunch(r.t.Context(), r.key, planner.task, planner.attempt)
	if err != nil || !found || saved.Launch != planner.launch {
		r.t.Fatalf("read the daemon's planner launch %+v = %+v, %t, %v", planner, saved, found, err)
	}
	return saved
}
