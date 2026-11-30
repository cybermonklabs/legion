package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// quietRunningByDefault is quiet for a project whose default_steps are defaults
// (workflow.Config.DefaultSteps, which the daemon wires from config.Project.RunsByDefault), nil
// for those of a project that names none.
func quietRunningByDefault(t *testing.T, cap int, defaults []plan.Step) *Admission {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGate("").Steps(),
		DefaultSteps: defaults, Clock: func() time.Time { return fixedNow }}, log)
	admission := New(record.NewStore(), engine, cap, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	return admission
}

// seedPlanOf records version 1 of an owner's plan of key at generation, given by givenBy, its one
// task a waiting at no act with the steps roles, each with the type of its role among Legion's
// own: a plan the store holds before key's first step, as the rows register_plan's give writes.
func seedPlanOf(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, givenBy claim.Token, roles ...string) {
	t.Helper()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: pathsArtifact, Source: record.PlanSourceOwner,
		GivenBy: givenBy, GivenAt: fixedNow.Add(-time.Hour)}
	task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Read the widget.", State: record.TaskWaiting}
	builtin := plan.BuiltinRoles()
	steps := make([]record.PlanStep, len(roles))
	for i, role := range roles {
		steps[i] = record.PlanStep{Issue: key, Generation: generation, Task: "a", Position: i + 1, Role: role, Type: builtin[role].Type}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPlan(context.Background(), tx, version, []record.PlanTask{task}, steps); err != nil {
			t.Fatalf("seed the plan of %s at generation %d: %v", key, generation, err)
		}
	})
}

// rootWhoseWaitEnded records key as a root of its own running tree, standing at admitted under its
// open design gate, as the pass left it that gave its row back while it waited on blocker
// (record.Store.ReleaseSlotForWait), with Dispatch now showing blocker done: its wait has ended,
// and its first step waits in the line.
func rootWhoseWaitEnded(t *testing.T, pool *pgxpool.Pool, key, blocker string) {
	t.Helper()
	seedSlotted(t, pool, key, "A")
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: "artifact-" + key, LatestVersion: 1, ApprovedVersion: new(1)})
	seedMirror(t, pool, key, "in_progress", blocker)
	seedMirror(t, pool, blocker, "done")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ReleaseSlotForWait(context.Background(), tx, key, fixedNow); err != nil {
			t.Fatalf("give back the row of %s for its wait: %v", key, err)
		}
	})
}

// releasedChild records child at admitted, released under root, whose design gate is open and
// which stands in accepting, where it holds no row (record.KeepsSlot): the child holds none until
// the daemon starts it, and its first step waits in the line.
func releasedChild(t *testing.T, pool *pgxpool.Pool, root, child string) {
	t.Helper()
	seedSlotted(t, pool, root, "A")
	seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "artifact-" + root, LatestVersion: 1, ApprovedVersion: new(1)})
	acceptingRoot(t, pool, root)
	capMember(t, pool, root, child, phase.Admitted, "todo", "A1")
}

// A candidate of the waiting line standing at admitted, holding no row, whose promotion moves it
// into the first step of its plan, takes a row only where the phase that step runs as keeps one
// (record.PhaseKeepsSlot): the first step of the plan that step walks (workflow's planFirstStep) —
// the plan in force of its own generation, unless an earlier owner gave it, else the newest plan
// its owner gave, else the project's default steps. Where that first step is an acceptance, the
// promotion starts it on no row and the cap's one row goes to the root waiting behind it in the
// same pass; the pass after it gives nothing back and takes nothing, since the issue in accepting
// holds none. Read from the phase the candidate's record carries, admitted, the promotion gave the
// row to the acceptance and the next pass took it back.
//
// Each case is one shape of such a candidate: a root whose row a wait on another issue took, now
// that the wait has ended; a child its architect released; a child whose owner gave its plan before
// the daemon recorded it (generation 0); a child whose owner gave none, in a project whose default
// steps start with the owner's acceptance; and a child drawn into an experiment's group that runs
// the project's default steps, which start so, whatever plan its owner gave. Its controls are a
// first step that keeps a slot — the owner's `implementer reviewer`, a plan of the child's own
// generation an earlier owner gave, which the first step passes over for the default steps, an
// owner's acceptance that a child of that group passes over for the default steps, and a child
// drawn into the group owner-alone, whose first step is its owner's implementer step
// (plan.OwnerAloneSteps), not the default steps' acceptance: each of those takes the row, and the
// root behind it waits. The last control catches a read of the first phase that judges an
// owner-alone child by the project's default steps, which starts its implementer step on no row.
func TestAFirstStepThatKeepsNoSlotStartsOnNoRow(t *testing.T) {
	t.Parallel()
	const second, blocker = "LEGION-300", "LEGION-BLOCKER"
	for _, tc := range []struct {
		name string
		key  string
		seed func(*testing.T, *pgxpool.Pool)
		// defaults is the project's default_steps, nil for those of a project that names none.
		defaults []plan.Step
		// stands is the phase key's first step moves it into, and takes whether that step takes
		// the cap's one row, which leaves second waiting.
		stands phase.Phase
		takes  bool
	}{
		{name: "a root whose wait on another issue has ended", key: pathsRoot, stands: phase.Accepting,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				rootWhoseWaitEnded(t, pool, pathsRoot, blocker)
				seedPlanOf(t, pool, pathsRoot, 1, architectClaim(t, pathsRoot), "acceptance")
			}},
		{name: "a child its architect released", key: pathsChild, stands: phase.Accepting,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				releasedChild(t, pool, pathsRoot, pathsChild)
				seedPlanOf(t, pool, pathsChild, 1, architectClaim(t, pathsRoot), "acceptance")
			}},
		{name: "a child whose owner gave its plan before the daemon recorded it", key: pathsChild, stands: phase.Accepting,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				seedPlanOf(t, pool, pathsChild, 0, architectClaim(t, pathsRoot), "acceptance")
				releasedChild(t, pool, pathsRoot, pathsChild)
			}},
		{name: "a child on default steps that start with the owner's acceptance", key: pathsChild, stands: phase.Accepting,
			defaults: []plan.Step{{Role: "acceptance", Key: "owner"}, {Role: "implementer"}},
			seed:     func(t *testing.T, pool *pgxpool.Pool) { releasedChild(t, pool, pathsRoot, pathsChild) }},
		{name: "control: a root whose first step keeps a slot", key: pathsRoot, stands: phase.Implementing, takes: true,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				rootWhoseWaitEnded(t, pool, pathsRoot, blocker)
				seedPlanOf(t, pool, pathsRoot, 1, architectClaim(t, pathsRoot), "implementer", "reviewer")
			}},
		{name: "control: a child whose own generation holds an earlier owner's acceptance", key: pathsChild, stands: phase.Planning, takes: true,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				releasedChild(t, pool, pathsRoot, pathsChild)
				seedPlanOf(t, pool, pathsChild, 1, architectClaim(t, "LEGION-900"), "acceptance")
			}},
		{name: "a child whose group runs the default steps, which start with the owner's acceptance", key: pathsChild, stands: phase.Accepting,
			defaults: []plan.Step{{Role: "acceptance", Key: "owner"}, {Role: "implementer"}},
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				releasedChild(t, pool, pathsRoot, pathsChild)
				seedPlanOf(t, pool, pathsChild, 1, architectClaim(t, pathsRoot), "implementer", "reviewer")
				drawnIntoGroup(t, pool, pathsChild, "b", config.PlanGroupDefault)
			}},
		{name: "control: a child whose group runs the default steps passes over its owner's acceptance", key: pathsChild, stands: phase.Planning, takes: true,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				releasedChild(t, pool, pathsRoot, pathsChild)
				seedPlanOf(t, pool, pathsChild, 1, architectClaim(t, pathsRoot), "acceptance")
				drawnIntoGroup(t, pool, pathsChild, "b", config.PlanGroupDefault)
			}},
		{name: "control: a child of the group owner-alone starts its implementer step, though the default steps start with the owner's acceptance", key: pathsChild, stands: phase.Implementing, takes: true,
			defaults: []plan.Step{{Role: "acceptance", Key: "owner"}, {Role: "implementer"}},
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				releasedChild(t, pool, pathsRoot, pathsChild)
				drawnIntoGroup(t, pool, pathsChild, "c", config.PlanGroupOwnerAlone)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quietRunningByDefault(t, 1, tc.defaults)
			tc.seed(t, pool)
			seedWaiting(t, pool, second, "B")

			tick(t, pool, admission, "first")
			assertFirstStepOnItsRow(t, pool, tc.key, second, tc.stands, tc.takes, "after the pass that starts it")

			before := slots(t, pool)
			tick(t, pool, admission, "again")
			assertFirstStepOnItsRow(t, pool, tc.key, second, tc.stands, tc.takes, "after the pass after it")
			assertSlots(t, pool, before)
		})
	}
}

// drawnIntoGroup records key as drawn into variant of an experiment of unit issue whose arm's plan
// is group, as the draw at the issue's first record writes it: for config.PlanGroupDefault and
// config.PlanGroupOwnerAlone its first step takes no plan its owner gave (workflow's takesNoPlan).
func drawnIntoGroup(t *testing.T, pool *pgxpool.Pool, key, variant string, group config.PlanGroup) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := record.NewStore().PutAssignments(context.Background(), tx, key, []record.Assignment{
			{Experiment: "planning", Unit: "issue", Variant: variant, Mode: "random", DrawnAt: &fixedNow, Plan: string(group)}}); err != nil {
			t.Fatalf("draw %s into the group %s: %v", key, group, err)
		}
	})
}

// assertFirstStepOnItsRow fails unless key stands in stands with no hold, and the cap's one row is
// key's where takes says its first step takes it, with second waiting in the line, and second's
// otherwise, second promoted and nothing waiting.
func assertFirstStepOnItsRow(t *testing.T, pool *pgxpool.Pool, key, second string, stands phase.Phase, takes bool, when string) {
	t.Helper()
	if got := issue(t, pool, key); got.Phase != stands || got.Hold != nil {
		t.Fatalf("%s %s stands in %s (hold %+v), want %s, the first step of its plan", key, when, got.Phase, got.Hold, stands)
	}
	if takes {
		assertRowHolders(t, pool, key)
		assertWaiting(t, pool, []string{second})
		return
	}
	assertRowHolders(t, pool, second)
	if got := issue(t, pool, second); got.Status != "in_progress" {
		t.Fatalf("%s %s shows %q, want in_progress: the row its first step left free promotes it", second, when, got.Status)
	}
	assertWaiting(t, pool, nil)
}
