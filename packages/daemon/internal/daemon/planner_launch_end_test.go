package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const plannerlessPlan = `:::plan_task{#work role="implementer" merges="false" workspace="worktree"}
Implement the change.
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
	planner := awaitPlannerLaunch(r, client, "default/planner", "default", true)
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
		tune := r.tune
		r.tune = func(o *overrides) {
			if tune != nil {
				tune(o)
			}
			r.rt.OnSpawn = func(ctx context.Context) error {
				if _, task := taskLaunchFrom(ctx); task {
					return runtime.ErrNoProcessStarted
				}
				return nil
			}
		}
	})
	approveTypedPlan(r)
	planner := awaitPlannerLaunch(r, client, "default/planner", "default", false)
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

func TestAPlanWithoutThePlannerRetiresThePlannerLaunchAnOlderDaemonEndedWithNoObservedTime(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	approveTypedPlan(r)
	planner := awaitPlannerLaunch(r, client, "default/planner", "default", true)
	binding := savedPlannerLaunch(r, planner).BindingID
	r.rt.FailStop(errors.New("the runtime cannot reach the planner's process"))
	if status, body := r.registerPlan(r.document("plan.md", plannerlessPlan), 1); status != http.StatusOK {
		t.Fatalf("register the plan without the planner = %d %s, want 200", status, body)
	}
	testwait.Until(t, "the daemon's refused stop of the planner", func() ([]fake.Call, bool) {
		stops := r.rt.CallsOf("Stop")
		return stops, slices.ContainsFunc(stops, func(call fake.Call) bool { return call.Locator.Claim == planner.claim })
	})
	if held := plannerLaunchIn(readTypedPlan(t, client, r.key), planner); held.Retired || held.EndedAt != nil || held.ScopeEndedAt != nil {
		t.Fatalf("Dispatch ended the planner's launch, whose process the daemon could not stop: %+v", held)
	}
	tag, err := r.st.Pool().Exec(t.Context(), `update task_agent_launches
		set ended_at = statement_timestamp(), process_generation = 0, process_locator = null, prepared_pod = null
		where binding_id = $1::uuid and session = '' and ended_at is null and execution_ended_at is null and scope_end is null`, binding)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("end the planner's launch as an older daemon did at a checkout mismatch: %d rows, %v", tag.RowsAffected(), err)
	}
	ended := awaitPlannerLaunchEnd(r, client, planner)
	if !ended.Retired || ended.EndResult != "" || ended.EndedAt != nil || ended.ScopeEndedAt != nil {
		t.Fatalf("Dispatch holds the planner's launch as %+v, want it retired with no end", ended)
	}
	var queued int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind = $1 and payload->'execution'->>'binding_id' = $2`,
		string(record.OutboxKindTaskLaunchExecution), binding).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("the daemon queued %d ends of the planner's launch (%v), want none: it has no observed end time", queued, err)
	}
}

func TestAPlannerTheDaemonCannotStopKeepsItsLaunchOpenUntilItsProcessEnds(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	approveTypedPlan(r)
	planner := awaitPlannerLaunch(r, client, "default/planner", "default", true)
	r.rt.FailStop(errors.New("the runtime cannot reach the planner's process"))
	if status, body := r.registerPlan(r.document("plan.md", plannerlessPlan), 1); status != http.StatusOK {
		t.Fatalf("register the plan without the planner = %d %s, want 200", status, body)
	}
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
	r.rt.FailStop(nil)
	ended := awaitPlannerLaunchEnd(r, client, planner)
	saved := savedPlannerLaunch(r, planner)
	if ended.Retired || ended.ScopeEndedAt != nil || ended.EndedAt == nil ||
		saved.ExecutionEndedAt == nil || !ended.EndedAt.Equal(*saved.ExecutionEndedAt) {
		t.Fatalf("Dispatch holds the planner's launch as %+v, the daemon as %+v, want the observed end of its stopped process", ended, saved)
	}
}

func awaitPlannerLaunch(r *tasksRig, client *dispatch.HTTPClient, key, source string, spawned bool) plannerLaunch {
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
		i := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == key && !slot.Cancelled })
		if view.Plan == nil || source != "" && view.Plan.Source != source || i < 0 || view.Tasks[i].Attempt == "" {
			return fmt.Sprintf("%s slots %+v", seen, view.Tasks), false
		}
		slot := view.Tasks[i]
		attempt, found := taskAttemptOf(view, slot.Attempt)
		saved, stored, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, slot.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		seen += fmt.Sprintf(" slot %s %s attempt %s launches %+v; saved %t %+v", slot.Key, slot.State, slot.Attempt, attempt.Launches, stored, saved)
		if !found || len(attempt.Launches) == 0 || !stored {
			return seen, false
		}
		latest := attempt.Launches[len(attempt.Launches)-1]
		if latest.Session != "" || latest.EndedAt != nil || saved.Launch != latest.Number || saved.Session != "" || saved.EndedAt != nil {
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
