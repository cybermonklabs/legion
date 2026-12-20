package workflow

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The Lean copy's EngineWrite.clearHandoff assumes that the task whose role's row a clear of a
// handoff (Engine.clearHandoff) empties runs at the cleared step and does not wait for its
// attestation. Each test below drives one caller of clearHandoff through the fact or the engine
// entry point that reaches it, and reads the cleared row's task inside the transaction that writes
// the clear (clearWatch): startMove (engine_phase_start.go), startReady (tasks.go),
// startAtFirstStep (plan_stop.go), ReturnFromChildren (awaiting_children.go) and
// oweCutoverMerger (cutover_merger_repair.go). The sixth caller, startJoinedAgain (join.go), has no
// test: it runs only on a task at a join of steps, and no plan this release takes holds one
// (plan.Supported refuses every join, in a plan given and in a project's default steps alike). Each
// test's control points the same read and check at the cleared task once its step waits for its
// attestation, and the check reports it.

// clearSeen is one clear of a role's handoff as the record holds it inside the clear's transaction:
// the cleared row's issue, role, task and step place, and that task and its steps.
type clearSeen struct {
	issue      string
	generation uint64
	role       claim.Role
	stepTask   string
	stepPlace  int
	task       record.PlanTask
	found      bool
	steps      []record.PlanStep
}

// stands is nil where the cleared row's task runs at the cleared step and waits for no
// attestation: running, its step wait not attestation, and at the row's step place, or at the merge
// for the merger's row of the merge, or, for a row of no step, at a step of the row's role.
func (c clearSeen) stands() error {
	if !c.found {
		return fmt.Errorf("the record holds no task %q of %s for the cleared %s row", c.stepTask, c.issue, c.role)
	}
	at, task := c.task.Place, c.task.Task
	switch {
	case c.task.StepWait == record.StepWaitAttestation:
		return fmt.Errorf("task %s at %+v waits for its attestation at the clear of the %s's row", task, at, c.role)
	case c.task.State != record.TaskRunning:
		return fmt.Errorf("task %s at %+v is %s at the clear of the %s's row, not running", task, at, c.task.State, c.role)
	case c.stepPlace >= 1 && at != (record.TaskPlace{Kind: record.PlaceStep, Position: c.stepPlace}):
		return fmt.Errorf("task %s stands at %+v at the clear of the %s's row of step %d", task, at, c.role, c.stepPlace)
	case c.stepPlace < 1 && c.role == claim.RoleMerger && at.Kind != record.PlaceMerge:
		return fmt.Errorf("task %s stands at %+v at the clear of the merger's row of the merge", task, at)
	case c.stepPlace < 1 && c.role != claim.RoleMerger &&
		(at.Kind != record.PlaceStep || at.Position < 1 || at.Position > len(c.steps) || claim.Role(c.steps[at.Position-1].Role) != c.role):
		return fmt.Errorf("task %s stands at %+v, no step of the %s, at the clear of the %s's row of no step", task, at, c.role, c.role)
	}
	return nil
}

// readClear reads, in tx, the task of row, a cleared phases row: its step task, or the one task of
// the plan for a row of no step.
func readClear(ctx context.Context, tx pgx.Tx, store record.Store, row record.PhaseRow) (clearSeen, error) {
	seen := clearSeen{issue: row.Issue, role: row.Role, stepTask: row.StepTask, stepPlace: row.StepPlace}
	issue, err := store.Issue(ctx, tx, row.Issue)
	if err != nil || issue == nil {
		return seen, fmt.Errorf("read %s at a clear of the %s's row: %v", row.Issue, row.Role, err)
	}
	seen.generation = issue.Generation
	stored, err := store.Plan(ctx, tx, row.Issue, issue.Generation)
	if err != nil {
		return seen, err
	}
	id := row.StepTask
	if id == "" && stored != nil && len(stored.Tasks) == 1 {
		id = stored.Tasks[0].Task
	}
	if seen.task, seen.found = stored.TaskOf(id); seen.found {
		seen.steps = stored.Steps[id]
	}
	return seen, nil
}

// clearWatch is the engine's store, whose every write is the store's own, that also reads, at each
// phases row a clear of a handoff writes, the cleared row's task in the same transaction. A write of
// a phases row is a clear's where Engine.clearHandoff is on the stack: the workflow core's adapter
// writes phases rows through the same store.
type clearWatch struct {
	record.Store
	mu   sync.Mutex
	seen []clearSeen
	errs []error
}

func (w *clearWatch) PutPhase(ctx context.Context, tx pgx.Tx, row record.PhaseRow) error {
	if inClearHandoff() {
		seen, err := readClear(ctx, tx, w.Store, row)
		w.mu.Lock()
		if err != nil {
			w.errs = append(w.errs, err)
		} else {
			w.seen = append(w.seen, seen)
		}
		w.mu.Unlock()
	}
	return w.Store.PutPhase(ctx, tx, row)
}

func inClearHandoff() bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, ".(*Engine).clearHandoff") {
			return true
		}
		if !more {
			return false
		}
	}
}

// watchClears puts a clearWatch over engine's store and answers it.
func watchClears(engine *Engine) *clearWatch {
	w := &clearWatch{Store: engine.store}
	engine.store = w
	return w
}

// requireStands fails the test unless a clear of role's row was written and each such clear's task
// stood as stands asks, and answers the last such clear.
func (w *clearWatch) requireStands(t *testing.T, role claim.Role) clearSeen {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, err := range w.errs {
		t.Fatalf("read the task of a clear: %v", err)
	}
	var found []clearSeen
	for _, seen := range w.seen {
		if seen.role == role {
			found = append(found, seen)
		}
	}
	if len(found) == 0 {
		t.Fatalf("no clear of the %s's handoff was written; the clears written: %+v", role, w.seen)
	}
	for _, seen := range found {
		t.Logf("the clear of the %s's row of task %q, step %d: task %s %s at %+v, step wait %q", seen.role, seen.stepTask, seen.stepPlace,
			seen.task.Task, seen.task.State, seen.task.Place, seen.task.StepWait)
		if err := seen.stands(); err != nil {
			t.Errorf("at the clear: %v", err)
		}
	}
	return found[len(found)-1]
}

// requireReportsAttestationWait is the control of requireStands on cleared: the same read and check
// of the cleared row's task, once the record has its step waiting for its attestation, must report
// that wait.
func requireReportsAttestationWait(t *testing.T, pool *pgxpool.Pool, cleared clearSeen) {
	t.Helper()
	var seen clearSeen
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		since := stepClock
		if err := store.SetStepWait(t.Context(), tx, cleared.issue, cleared.generation, cleared.task.Task, record.StepWaitAttestation, &since); err != nil {
			return err
		}
		var err error
		seen, err = readClear(t.Context(), tx, store, record.PhaseRow{Issue: cleared.issue, Role: cleared.role, StepTask: cleared.stepTask,
			StepPlace: cleared.stepPlace})
		return err
	})
	if err := seen.stands(); err == nil || !strings.Contains(err.Error(), "waits for its attestation") {
		t.Fatalf("control: the check of task %s with its step waiting for its attestation answered %v; want it to report the wait", seen.task.Task, err)
	}
}

// seedHandoff writes a handoff of an earlier round on role's row at place of task, so the start of
// that step has a handoff to clear: onto the row the record holds there, or a new row of agent's
// claim.
func seedHandoff(t *testing.T, pool *pgxpool.Pool, key, task string, place int, role claim.Role, agent claim.Agent) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		rows, err := store.Phases(t.Context(), tx, key)
		if err != nil {
			return err
		}
		row := record.PhaseRow{Issue: key, Role: role, Claim: agentClaim(t, key, agent), StepTask: task, StepPlace: place}
		for _, kept := range rows {
			if kept.Role == role && kept.StepTask == task && kept.StepPlace == place {
				row = kept
			}
		}
		row.HandoffCommit, row.HandoffRecord, row.HandoffVersion = "old-"+task, "old-"+string(role)+"-"+task, 1
		row.Verdict, row.Summary, row.CompletedAt = "pass", "an earlier round", stepClock
		return store.PutPhase(t.Context(), tx, row)
	})
}

// A person's request for changes on Z's review sends Z back to its implementer (the core's return,
// carried out by the engine's startMove), whose row holds an earlier round's handoff.
func TestTheClearOfAMovesStartIsOfTheStepItsTaskRunsAt(t *testing.T) {
	t.Parallel()
	g := newUnstoodGate(t)
	seedHandoff(t, g.f.pool, g.f.issue.Key, "z", 1, claim.RoleImplementer, "impl-z")
	watch := watchClears(g.f.engine)
	mustTake(t, "a person's request for changes", g.personsReview(1, "changes_requested"))
	t.Logf("after the request for changes: Z = %s", unstoodStanding(g.z(t), g.row(t)))
	requireReportsAttestationWait(t, g.f.pool, watch.requireStands(t, claim.RoleImplementer))
}

// a passes its one step, so b, waiting on a, starts at its first step (startReady), whose tester's
// row holds an earlier round's handoff.
func TestTheClearOfAReadyTasksFirstStartIsOfTheStepItRunsAt(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"test-b"}, needs: []string{"a"}, state: record.TaskWaiting})
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	seedHandoff(t, f.pool, f.issue.Key, "b", 1, claim.RoleTester, "test-b")
	watch := watchClears(f.engine)
	mustTake(t, "a's implementer's completion", f.complete("a", claim.RoleImplementer, "impl-a", "", "impl-a-report"))
	requireReportsAttestationWait(t, f.pool, watch.requireStands(t, claim.RoleTester))
}

// A person's todo on a root held for its stopped task starts the task again at its first step
// (startAtFirstStep), whose implementer's row holds an earlier round's handoff.
func TestTheClearOfARestartAtTheFirstStepIsOfTheStepItRunsAt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stoppedAtTesting(t, pool, engine)
	seedHandoff(t, pool, root.Key, "a", 1, claim.RoleImplementer, "implementer")
	watch := watchClears(engine)
	if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
		t.Fatalf("the todo was refused: %+v", result.Refusal)
	}
	requireReportsAttestationWait(t, pool, watch.requireStands(t, claim.RoleImplementer))
}

// The parent's last open child is done, so the parent goes back from awaiting_children
// (ReturnFromChildren, which the admission pass calls) to the checker's step, whose row holds the
// handoff of its last round.
func TestTheClearOfAReturnFromChildrenIsOfTheStepItsTaskRunsAt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	cwSeedWaitingOn(t, pool, cwParent, phase.Reviewing, func() {
		seedStepsAt(t, pool, cwParent, 1, 3, map[string]string{string(deploymentChecker): "testing"}, "implementer", string(deploymentChecker), "reviewer")
	})
	seedPhase(t, pool, record.PhaseRow{Issue: cwParent, Role: deploymentChecker, Claim: "checker-claim", HandoffCommit: "head", Verdict: "pass", Summary: "All clear."})
	watch := watchClears(engine)
	returnsFromChildren(t, pool, engine, cwParent)
	requireReportsAttestationWait(t, pool, watch.requireStands(t, deploymentChecker))
}

// The cutover's repair (the boot's CutoverMergerRepair fact) owes the merger the `awaiting_merge`
// cutover left stopped its merging task, clearing the READY head its row of the merge holds.
func TestTheClearOfTheCutoversMergerIsOfTheMergeItsTaskStandsAt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, id, fact := seedCutoversReleasedMerge(t, pool)
	watch := watchClears(engine)
	if result := applyFactsRaw(t, pool, engine)(id, fact); result.Refusal != nil {
		t.Fatalf("the cutover's repair was refused: %+v", result.Refusal)
	}
	requireReportsAttestationWait(t, pool, watch.requireStands(t, claim.RoleMerger))
}
