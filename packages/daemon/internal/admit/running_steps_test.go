package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// putThreeTasks writes key's plan at generation 1 of three tasks, each with the steps `implementer
// reviewer tester` of agents of its own: a running at the implementer's step 1, b running at the
// reviewer's step 2, and c stopped at the tester's step 3, so the store reads the implementer's and
// the reviewer's steps as running and the tester's as no running step (a stopped task's step is
// none).
func putThreeTasks(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		project, err := claim.ProjectToken(testProject)
		if err != nil {
			t.Fatal(err)
		}
		architect, err := claim.NewToken(project, key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: fixedNow}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for i, task := range []string{"a", "b", "c"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}})
			for position, role := range []string{"implementer", "reviewer", "tester"} {
				steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task, Position: position + 1, Role: role,
					Type: plan.BuiltinRoles()[role].Type, Agent: claim.Agent(role + "-" + task)})
			}
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", key, err)
		}
		if err := records.StopTask(ctx, tx, key, generation, "c", "the owner stopped it"); err != nil {
			t.Fatalf("stop task c of %s: %v", key, err)
		}
	})
}

// A promotion reads every open step of the carried issue. A stopped task, a held issue and
// an architect's acceptance do not contribute a worker.
//
// The fault it catches is a promotion that starts one running step of several (its control: the
// owners read as the single role of the member's phase, which brings back the implementer alone).
func TestAPromotionStartsEachRunningStepOfAMember(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx, records := context.Background(), record.NewStore()
	member := func(key string, p phase.Phase) record.Issue {
		return record.Issue{Key: key, Tree: "LEGION-700", Project: testProject, Title: key, Phase: p, Generation: 1,
			Status: "in_progress", Rank: "A", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	}
	held := member("LEGION-703", phase.Held)
	held.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
	seeded := []record.Issue{member("LEGION-701", phase.Implementing), member("LEGION-702", phase.Testing), held, member("LEGION-704", phase.Accepting)}
	inTx(t, pool, func(tx pgx.Tx) {
		for _, issue := range seeded {
			if err := records.PutIssue(ctx, tx, issue); err != nil {
				t.Fatalf("seed %s: %v", issue.Key, err)
			}
		}
	})
	putThreeTasks(t, pool, "LEGION-701", 1)

	for key, want := range map[string][]claim.Role{
		"LEGION-701": {claim.RoleImplementer, claim.RoleReviewer},
		"LEGION-702": {claim.RoleTester},
		"LEGION-703": nil,
		"LEGION-704": nil,
	} {
		if got := workflow.OpenWorkers(issue(t, pool, key)); !slices.Equal(got, want) {
			t.Errorf("the promotion's owners of %s = %v, want %v", key, got, want)
		}
	}
}

// A carried issue's own promotion starts both running roles, not just the role of its aggregate
// phase. Seed the tasks directly because registration still refuses parallel plans.
func TestAPromotionStartsBothOwnersOfAMemberOfTwoRunningSteps(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	plans := record.NewStore()
	engine := workflow.New(plans, workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }}, log)
	admission := New(plans, engine, 1, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	const member = "LEGION-306"
	carriedRoot(t, pool, member, phase.Implementing, "B6")
	putThreeTasks(t, pool, member, 2)
	tick(t, pool, admission, "promote the carried issue")
	// Each task's start raises its role's entry.
	var rows []record.PhaseRow
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if rows, err = record.NewStore().Phases(context.Background(), tx, member); err != nil {
			t.Fatalf("read the phases rows of %s: %v", member, err)
		}
	})
	var got []string
	for _, row := range rows {
		if row.Entry > 0 && row.Role != claim.RoleArchitect {
			got = append(got, string(row.Role))
		}
	}
	slices.Sort(got)
	if want := []string{string(claim.RoleImplementer), string(claim.RoleReviewer)}; !slices.Equal(got, want) {
		t.Fatalf("the promotion of %s raised entries for %v, want %v: the worker of each running step", member, got, want)
	}
}

func TestTheEntryRepairResumesAStepOnItsTasksCopy(t *testing.T) {
	pool := migratedPool(t)
	const root, key = "LEGION-750", "LEGION-751"
	seedTreeAndMember(t, pool, root, key, phase.Implementing, 1)
	takeSlot(t, pool, key)
	putThreeTasks(t, pool, key, 1)
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.AgentToken(project, key, "reviewer-b")
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := t.Context(), record.NewStore()
		if _, err := records.AssignTaskBranch(ctx, tx, key, 1, "b"); err != nil {
			t.Fatal(err)
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: token,
			StepTask: "b", StepPlace: 2, Entry: seededEntry, EntryRaisedAt: fixedNow}); err != nil {
			t.Fatal(err)
		}
	})

	tick(t, pool, quiet(t, 1), "converge-pass-1")
	starts := roleStarts(t, pool, key, claim.RoleReviewer)
	if len(starts) != 1 || starts[0].Phase != phase.Reviewing || starts[0].Entry != seededEntry ||
		starts[0].PlanTask != "b" || starts[0].Branch != "legion/LEGION-751.b" ||
		!strings.Contains(starts[0].Task, "Task: b. Step 2 of 3: reviewer.") ||
		!strings.Contains(starts[0].Task, "Resume the existing phase work.") {
		t.Fatalf("entry repair queued %+v, want one resume of b's step 2 on its own branch at entry %d", starts, seededEntry)
	}
	if starts := roleStarts(t, pool, key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("entry repair queued %+v for the implementer, which is owed no entry", starts)
	}
}
