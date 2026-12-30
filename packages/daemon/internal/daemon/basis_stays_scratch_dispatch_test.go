package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var smoke = dispatch.Actor{Kind: "user", ID: "smoke"}

func (r *personHandoverRig) restart() {
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	settled(r.t, r.d, "answer its state after the restart", func(api.State) bool { return true })
}

func (r *personHandoverRig) launches(token string) int {
	count := 0
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && string(call.Spec.Claim) == token {
			count++
		}
	}
	return count
}

func (r *personHandoverRig) basisWorkflow(key string) dispatch.WorkflowSnapshot {
	r.t.Helper()
	var snapshot dispatch.WorkflowSnapshot
	dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil, &snapshot, asPerson)
	if snapshot.Issue != key {
		r.t.Fatalf("Dispatch returned the workflow of %q for %s", snapshot.Issue, key)
	}
	return snapshot
}

func recordTaskAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	merging, _ := stored.MergingTask()
	task, ok := stored.TaskOf(merging)
	if !ok {
		return fmt.Errorf("the plan of %s at generation %d holds no one task that merges", issue.Key, issue.Generation)
	}
	place, state := record.TaskPlace{}, record.TaskRunning
	switch issue.Phase {
	case phase.Admitted:
		state = record.TaskWaiting
	case phase.Retro:
		place.Kind = record.PlaceRetro
	case phase.Merging:
		place.Kind = record.PlaceMerge
	default:
		steps := stored.Steps[task.Task]
		at := slices.IndexFunc(steps, func(step record.PlanStep) bool { return planwords.RunsAs(step.Role) == issue.Phase })
		if at < 0 {
			return fmt.Errorf("the task %s of %s runs no step as %s", task.Task, issue.Key, issue.Phase)
		}
		place = record.TaskPlace{Kind: record.PlaceStep, Position: steps[at].Position}
	}
	return records.MoveTask(ctx, tx, task.ID, place, state)
}

func seedTransact(ctx context.Context, pool *store.Pool, write func(ctx context.Context, tx pgx.Tx) error) error {
	return store.TransactScoped(ctx, pool, "a test's seed", treelock.Exclusive(), write)
}

func versionNewsPluginContract() int { return api.DaemonAPIVersion() }

func seedLineRole(p phase.Phase) claim.Role { return recordtest.LineRole(p) }

func (r *personHandoverRig) resolveAsk(ask string, identity scratchIdentity) {
	r.t.Helper()
	dispatchCallAs(r.t, r.baseURL, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{"kind": "resolved", "reason": "The request is withdrawn."}, nil, identity)
}

func (r *personHandoverRig) launchedArchitect(key string) storedTask {
	t := r.t
	t.Helper()
	settled(t, r.d, "admit "+key+" into a slot", func(s api.State) bool { return slices.Contains(s.Admission.Active, key) })
	token := r.architectToken(key)
	testwait.Eventually(t, "the daemon to launch the architect of "+key, func() bool { return r.launches(string(token)) > 0 })
	launch := lastLaunch(t, r.rt, token)
	session, secret := registerLaunch(t, r.d, launch)
	r.architects[key] = rigArchitect{launch: launch, session: session, secret: secret}
	return r.heldStartTask(key)
}

func newPendingBasisRig(t *testing.T, tune func(*overrides)) *personHandoverRig {
	t.Helper()
	r := newPersonHandoverRig(t, 80)
	r.tune = tune
	r.boot()
	recordOutboxWrites(t, r.pool)
	return r
}
