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

func quietRunningByDefault(t *testing.T, cap int, defaults []plan.Step) *Admission {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGate("").Steps(), DefaultSteps: defaults, Clock: func() time.Time { return fixedNow }}, log)
	admission := New(record.NewStore(), engine, cap, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	return admission
}

func seedPlanOf(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, givenBy claim.Token, roles ...string) {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: pathsArtifact, Source: record.PlanSourceOwner, GivenBy: givenBy, GivenAt: fixedNow.Add(-time.Hour)}
	task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Read the widget.", State: record.TaskWaiting}
	builtin := plan.BuiltinRoles()
	steps := make([]record.PlanStep, len(roles))
	for i, role := range roles {
		steps[i] = record.PlanStep{Issue: key, Generation: generation, Task: "a", Position: i + 1, Role: role, Type: builtin[role].Type}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.DeletePlan(t.Context(), tx, key, generation); err != nil {
			t.Fatal(err)
		}
		if err := records.PutPlan(t.Context(), tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			t.Fatal(err)
		}
	})
}

func rootWhoseWaitEnded(t *testing.T, pool *pgxpool.Pool, key, blocker string) {
	t.Helper()
	seedSlotted(t, pool, key, "A")
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: "artifact-" + key, LatestVersion: 1, ApprovedVersion: new(1)})
	seedMirror(t, pool, key, "in_progress", blocker)
	seedMirror(t, pool, blocker, "done")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ReleaseSlotForWait(context.Background(), tx, key, fixedNow); err != nil {
			t.Fatal(err)
		}
	})
}

func releasedChild(t *testing.T, pool *pgxpool.Pool, root, child string) {
	t.Helper()
	seedSlotted(t, pool, root, "A")
	seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "artifact-" + root, LatestVersion: 1, ApprovedVersion: new(1)})
	acceptingRoot(t, pool, root)
	capMember(t, pool, root, child, phase.Admitted, "todo", "A1")
}

func drawnIntoGroup(t *testing.T, pool *pgxpool.Pool, key, variant string, group config.PlanGroup) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := record.NewStore().PutAssignments(t.Context(), tx, key, []record.Assignment{{Experiment: "planning", Unit: "issue", Variant: variant, Mode: "random", DrawnAt: &fixedNow, Plan: string(group)}}); err != nil {
			t.Fatal(err)
		}
	})
}

func assertFirstStepOnItsRow(t *testing.T, pool *pgxpool.Pool, key, second string, stands phase.Phase, takes bool, when string) {
	t.Helper()
	if got := issue(t, pool, key); got.Phase != stands || got.Hold != nil {
		t.Fatalf("%s %s = %s, hold %+v; want %s", key, when, got.Phase, got.Hold, stands)
	}
	if takes {
		assertRowHolders(t, pool, key)
		assertWaiting(t, pool, []string{second})
		return
	}
	assertRowHolders(t, pool, second)
	if got := issue(t, pool, second); got.Status != "in_progress" {
		t.Fatalf("%s shows %s, want promoted in_progress", second, got.Status)
	}
	assertWaiting(t, pool, nil)
}

func TestAFirstStepThatKeepsNoSlotStartsOnNoRow(t *testing.T) {
	t.Parallel()
	const second, blocker = "LEGION-300", "LEGION-BLOCKER"
	acceptanceFirst := []plan.Step{{Role: "acceptance", Key: "owner"}, {Role: "implementer"}}
	for _, tc := range []struct {
		name, key string
		seed      func(*testing.T, *pgxpool.Pool)
		defaults  []plan.Step
		stands    phase.Phase
		takes     bool
	}{
		{"root whose wait ended", pathsRoot, func(t *testing.T, pool *pgxpool.Pool) {
			rootWhoseWaitEnded(t, pool, pathsRoot, blocker)
			seedPlanOf(t, pool, pathsRoot, 1, architectClaim(t, pathsRoot), "acceptance")
		}, nil, phase.Accepting, false},
		{"released child", pathsChild, func(t *testing.T, pool *pgxpool.Pool) {
			releasedChild(t, pool, pathsRoot, pathsChild)
			seedPlanOf(t, pool, pathsChild, 1, architectClaim(t, pathsRoot), "acceptance")
		}, nil, phase.Accepting, false},
		{"plan given before the child's record", pathsChild, func(t *testing.T, pool *pgxpool.Pool) {
			seedPlanOf(t, pool, pathsChild, 0, architectClaim(t, pathsRoot), "acceptance")
			releasedChild(t, pool, pathsRoot, pathsChild)
		}, nil, phase.Accepting, false},
		{"default owner acceptance first", pathsChild, func(t *testing.T, pool *pgxpool.Pool) { releasedChild(t, pool, pathsRoot, pathsChild) }, acceptanceFirst, phase.Accepting, false},
		{"control: implementation keeps a slot", pathsRoot, func(t *testing.T, pool *pgxpool.Pool) {
			rootWhoseWaitEnded(t, pool, pathsRoot, blocker)
			seedPlanOf(t, pool, pathsRoot, 1, architectClaim(t, pathsRoot), "implementer", "reviewer")
		}, nil, phase.Implementing, true},
		{"control: an earlier owner's acceptance is passed over", pathsChild, func(t *testing.T, pool *pgxpool.Pool) {
			releasedChild(t, pool, pathsRoot, pathsChild)
			seedPlanOf(t, pool, pathsChild, 1, architectClaim(t, "LEGION-900"), "acceptance")
		}, nil, phase.Planning, true},
		{"default group chooses the project's acceptance", pathsChild, func(t *testing.T, pool *pgxpool.Pool) {
			releasedChild(t, pool, pathsRoot, pathsChild)
			seedPlanOf(t, pool, pathsChild, 1, architectClaim(t, pathsRoot), "implementer", "reviewer")
			drawnIntoGroup(t, pool, pathsChild, "b", config.PlanGroupDefault)
		}, acceptanceFirst, phase.Accepting, false},
		{"control: default group passes over the owner's acceptance", pathsChild, func(t *testing.T, pool *pgxpool.Pool) {
			releasedChild(t, pool, pathsRoot, pathsChild)
			seedPlanOf(t, pool, pathsChild, 1, architectClaim(t, pathsRoot), "acceptance")
			drawnIntoGroup(t, pool, pathsChild, "b", config.PlanGroupDefault)
		}, nil, phase.Planning, true},
		{"control: owner-alone starts implementation, not the default acceptance", pathsChild, func(t *testing.T, pool *pgxpool.Pool) {
			releasedChild(t, pool, pathsRoot, pathsChild)
			drawnIntoGroup(t, pool, pathsChild, "c", config.PlanGroupOwnerAlone)
		}, acceptanceFirst, phase.Implementing, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quietRunningByDefault(t, 1, tc.defaults)
			tc.seed(t, pool)
			seedWaiting(t, pool, second, "B")
			tick(t, pool, admission, "first")
			assertFirstStepOnItsRow(t, pool, tc.key, second, tc.stands, tc.takes, "after its start")
			before := slots(t, pool)
			tick(t, pool, admission, "again")
			assertFirstStepOnItsRow(t, pool, tc.key, second, tc.stands, tc.takes, "after the next pass")
			assertSlots(t, pool, before)
		})
	}
}
