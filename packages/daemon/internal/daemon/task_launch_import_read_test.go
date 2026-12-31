package daemon

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	bootStoreImportID       = "0b1f8d2e-6c3a-4f57-9e41-2a7d5c8b9f60"
	bootStoreQueuedDelivery = "c2a9e4b7-3d58-4f1a-8b6e-91f0d7a3c5e2"
)

// TestTaskLaunchReadsTheImportThroughTheBootStore builds the runtime as the task launch tests build it: a
// boot store and no other pool. A booted daemon holds one store for both, so the launch reads the issue's
// task workflow import through that store. The earlier release queued this attempt's start for its own
// claim, so the launch is reserved for that claim. Without the import the same launch goes to the task
// agent's claim.
func TestTaskLaunchReadsTheImportThroughTheBootStore(t *testing.T) {
	t.Parallel()
	queued := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	t.Run("imported queued start", func(t *testing.T) {
		t.Parallel()
		st, launch := launchOnTheBootStoreAlone(t, queued, true)
		if launch.Claim != queued {
			t.Fatalf("the launch was reserved for claim %s, want %s, whose start the imported task workflow queued", launch.Claim, queued)
		}
		if _, found, err := st.ReadClaim(t.Context(), queued); err != nil || !found {
			t.Fatalf("the queued claim %s was not admitted for the launch: found %t, %v", queued, found, err)
		}
	})
	t.Run("no import", func(t *testing.T) {
		t.Parallel()
		st, launch := launchOnTheBootStoreAlone(t, queued, false)
		// The attempt names no agent, so the task agent is "task-" and the first 12 bytes of the
		// SHA-256 of the task key in hex. That name is a valid role name, so the claim uses it as is.
		sum := sha256.Sum256([]byte("build"))
		want, err := claim.AgentToken("legion", custodyTestIssue, claim.Agent(fmt.Sprintf("task-%x", sum[:12])))
		if err != nil {
			t.Fatal(err)
		}
		if launch.Claim != want || launch.Claim == queued {
			t.Fatalf("without an import the launch was reserved for claim %s, want the task agent's claim %s", launch.Claim, want)
		}
		if _, found, err := st.ReadClaim(t.Context(), queued); err != nil || found {
			t.Fatalf("without an import the launch admitted claim %s: found %t, %v", queued, found, err)
		}
	})
}

func TestAnImportedUncountedStartKeepsItsQueuedDelivery(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	ctx := t.Context()
	worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	attempt := workflow.StepID(custodyTestIssue, 1, record.StepPlace{Task: "build", Kind: record.PlaceStep, Place: 1}, 0)
	queuedAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	const steps = `[{"generation":1,"legacy_task":"build","legacy_place":1,"role":"implementer"}]`
	legacy := fmt.Sprintf(`{
		"tasks":[{"generation":1,"task":"build","state":"running","running_kind":"step","position":1}],
		"phases":[{"step_task":"build","step_place":1,"entry":7,"role":"implementer","claim":%q}],
		"deliveries":[{"claim_token":%q,"delivery_id":%q,"generation":1,"entry":7,"role":"implementer","plan_task":"build","queued_at":%q}]
	}`, worker, worker, bootStoreQueuedDelivery, queuedAt)
	payload := fmt.Sprintf(`{"import_id":%q,"attempts":[{"id":%q,"task":"build","current":true}]}`, bootStoreImportID, attempt)
	if _, err := st.Pool().Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
		values ($1, 'LEGION', $2, 1, $3::jsonb, $4::jsonb, $5::jsonb, now())`, custodyTestIssue, bootStoreImportID, steps, legacy, payload); err != nil {
		t.Fatalf("record the predecessor's uncounted queued start: %v", err)
	}
	w := &workflowRuntime{bootStore: st}
	delivery, _, err := w.importedTaskStart(ctx, custodyTestIssue, attempt, true)
	if err != nil || delivery.ID != bootStoreQueuedDelivery || delivery.Claim != string(worker) {
		t.Fatalf("the reconstructed attempt %s has queued delivery %+v (%v), want delivery %s of %s",
			attempt, delivery, err, bootStoreQueuedDelivery, worker)
	}
}

func launchOnTheBootStoreAlone(t *testing.T, queued claim.Token, imported bool) (*store.Store, store.SavedTaskLaunch) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	if imported {
		recordImportedQueuedStart(t, st, queued, claim.RoleImplementer, take.TeamRun)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun}
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("the launch on a runtime that holds only the boot store panicked: %v", p)
			}
		}()
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("launch the selected task: %v", err)
		}
	}()
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || launch.Launch != 1 || launch.TeamRun != take.TeamRun || launch.BindingID == "" || launch.ProcessGeneration != 0 {
		t.Fatalf("the launch reservation = %+v, found %t, %v; want launch 1 of team run %s with a binding and no process", launch, found, err, take.TeamRun)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); client.confirmations != 0 || spawns != 0 {
		t.Fatalf("the refused confirmation counted %d confirmations and started %d processes, want none", client.confirmations, spawns)
	}
	admitted, found, err := st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || admitted.Token != launch.Claim || admitted.Issue != custodyTestIssue || admitted.Role != claim.RoleImplementer {
		t.Fatalf("the admitted claim of the launch = %+v, found %t, %v; want %s of %s as the implementer", admitted, found, err, launch.Claim, custodyTestIssue)
	}
	return st, launch
}

func recordImportedQueuedStart(t *testing.T, st *store.Store, queued claim.Token, role claim.Role, team string) {
	t.Helper()
	queuedAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	legacy := fmt.Sprintf(`{"runs":[{"generation":1,"task":"build","kind":"step","place":1,"starts":1,"entry":7,"claim":%q,`+
		`"role":%q,"run":"open","record":{"id":%q}}],"claims":[{"token":%q,"role":%q,"state":"queued","generation":1}],`+
		`"deliveries":[{"claim_token":%q,"delivery_id":%q,"generation":1,"entry":7,"role":%q,"plan_task":"build","queued_at":%q}]}`,
		queued, role, custodyTestAttempt, queued, role, queued, bootStoreQueuedDelivery, role, queuedAt)
	payload := fmt.Sprintf(`{"import_id":%q,"attempts":[{"id":%q,"task":"build","team_run":%q,"current":true}]}`,
		bootStoreImportID, custodyTestAttempt, team)
	tag, err := st.Pool().Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
		values ($1, 'LEGION', $2, 1, '[]', $3::jsonb, $4::jsonb, now())`, custodyTestIssue, bootStoreImportID, legacy, payload)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the imported task workflow that queued %s's start: %v", queued, err)
	}
	var source store.LegacyTaskSource
	stage, err := store.ReadTaskWorkflowImport(t.Context(), st.Pool(), custodyTestIssue)
	if err == nil && stage.Imported {
		err = json.Unmarshal(stage.Legacy, &source)
	}
	if err != nil || !stage.Imported {
		t.Fatalf("read back the recorded import: imported %t, %v", stage.Imported, err)
	}
	starts, err := source.QueuedTaskRuns(custodyTestIssue)
	if got := starts[custodyTestAttempt]; err != nil || len(starts) != 1 || got.ID != bootStoreQueuedDelivery || got.Claim != string(queued) {
		t.Fatalf("the recorded import queues %+v, %v; want delivery %s of %s for attempt %s", starts, err, bootStoreQueuedDelivery, queued, custodyTestAttempt)
	}
}
