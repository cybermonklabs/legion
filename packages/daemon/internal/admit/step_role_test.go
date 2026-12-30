package admit

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const checker claim.Role = "checker"

func runAtCheckerStep(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		project, err := claim.ProjectToken(claim.ProjectOfKey(key))
		if err != nil {
			t.Fatal(err)
		}
		architect, err := claim.NewToken(project, key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: fixedNow}
		task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: generation, Task: "a", Position: 2, Role: string(checker), Type: "testing"},
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			t.Fatalf("seed the checker's plan of %s: %v", key, err)
		}
	})
}

func standInFinishingTree(t *testing.T, pool *pgxpool.Pool, key string, held bool) {
	t.Helper()
	member := issue(t, pool, key)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().DeletePlan(t.Context(), tx, key, member.Generation); err != nil {
			t.Fatalf("replace the plan of %s: %v", key, err)
		}
	})
	runAtCheckerStep(t, pool, key, member.Generation)
	member.Phase, member.Hold, member.Status, member.DispatchStatus = phase.Step, nil, "in_progress", "in_progress"
	if held {
		member.Phase, member.Hold = phase.Held, &record.Hold{From: phase.Step}
	}
	putIssue(t, pool, member)
}

func TestTheAdmissionReadsTheRunningPlanRole(t *testing.T) {
	t.Parallel()
	t.Run("a promotion rereads the returning member", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		const atStep = planning
		closeFinishingTree(t, pool, admission, engine)
		standInFinishingTree(t, pool, atStep, false)
		before := convergeStarts(t, pool, atStep)
		var reads []string
		admission.UseTaskReader(func(key string) { reads = append(reads, key) })
		confirmNeverMerged(t, pool, finishedRoot)
		reopened := rootTodo(finishedRoot, 4, "acme/widgets")
		reopened.StatusChanged = true
		apply(t, pool, admission, "root-reopened", reopened, engine)

		if root := issue(t, pool, finishedRoot); root.Generation != 2 || root.Lingers() {
			t.Fatalf("the reopened root = %#v, want generation 2, no longer lingering: the promotion this case reads did not run", root)
		}
		got := issue(t, pool, atStep)
		var runs []record.Run
		inTx(t, pool, func(tx pgx.Tx) {
			var err error
			if runs, err = record.NewStore().OpenRuns(t.Context(), tx, []string{atStep}); err != nil {
				t.Fatal(err)
			}
		})
		if got.Phase != phase.Step || got.RunWorkerAt(runs, "a", phase.Step) != checker {
			t.Fatalf("%s after the promotion = %s with runs %+v, want step with checker", atStep, got.Phase, runs)
		}
		if !slices.Contains(reads, atStep) {
			t.Errorf("the promotion requested task reads for %v, want a fresh read for %s", reads, atStep)
		}
		for _, start := range convergeStarts(t, pool, atStep) {
			if start.role != claim.RoleArchitect && !slices.Contains(before, start) {
				t.Errorf("the promotion queued a positional worker start for %s: %+v", atStep, start)
			}
		}
	})

	t.Run("the entry repair sends the checker its entry's work", func(t *testing.T) {
		pool := migratedPool(t)
		const root, key = "LEGION-740", "LEGION-741"
		runAtCheckerStep(t, pool, key, 1)
		seedTreeAndMember(t, pool, root, key, phase.Step, 1, false)
		takeSlot(t, pool, key)
		project, err := claim.ProjectToken(testProject)
		if err != nil {
			t.Fatal(err)
		}
		token, err := claim.NewToken(project, key, checker)
		if err != nil {
			t.Fatal(err)
		}
		seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: checker, Claim: token}, seededEntry, seededEntryTask(key), fixedNow)

		applyPlannedFactPass(t, pool, quiet(t, 1), "converge-pass-1")

		starts := convergeStarts(t, pool, key)
		if want := (convergeStart{role: checker, task: seededEntryTask(key), entry: seededEntry}); len(starts) != 1 ||
			(convergeStart{role: starts[0].role, task: starts[0].task, entry: starts[0].entry}) != want {
			t.Fatalf("the start rows of %s = %+v, want the one start of its checker carrying the work of entry %d: the checker holds no claim, so it was given nothing", key, starts, seededEntry)
		}
	})
}

func memberStartRequests(t *testing.T, pool *pgxpool.Pool, member string) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = 'supervise'`, member)
	if err != nil {
		t.Fatalf("read the outbox of %s: %v", member, err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan an outbox row of %s: %v", member, err)
		}
		var req record.SuperviseRequest
		if err := json.Unmarshal(payload, &req); err != nil || req.Op != "start" {
			continue
		}
		starts = append(starts, req)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox of %s: %v", member, err)
	}
	return starts
}
