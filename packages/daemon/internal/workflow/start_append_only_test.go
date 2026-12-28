package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const appendOnlyIssue = "LEGION-208"

type owedStart struct {
	id        int64
	createdAt time.Time
	role      claim.Role
	task      string
	entry     int64
}

func owedStartsOf(t *testing.T, pool *pgxpool.Pool, issue string) []owedStart {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select id, created_at, coalesce(payload->>'role', ''), coalesce(payload->>'task', ''),
		coalesce((payload->>'entry')::bigint, 0)
		from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by created_at, id`, issue)
	if err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var starts []owedStart
	for rows.Next() {
		var start owedStart
		if err := rows.Scan(&start.id, &start.createdAt, &start.role, &start.task, &start.entry); err != nil {
			t.Fatalf("scan a start row of %s: %v", issue, err)
		}
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	return starts
}

func seedAppendOnlyRoot(t *testing.T, pool *pgxpool.Pool, key string, number int) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: key, Project: "LEGION", Title: "root " + key, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedTreeLifecycle(t, pool, key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: number,
		Branch: "legion/" + key, HeadSHA: "head", CheckedHead: "head", Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RolePlanner, Claim: wakeTokenOf(t, key, claim.RolePlanner)})
}

func plannerDone(t *testing.T, key string) intake.HandoffComplete {
	t.Helper()
	return intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RolePlanner, Claim: wakeTokenOf(t, key, claim.RolePlanner),
		HandoffRecord: "plan-" + key, HandoffVersion: 1}
}

func TestTwoTransitionsBeforeTheSlotLeaveTheLaterStartAppendOnly(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAppendOnlyRoot(t, pool, appendOnlyIssue, 42)
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyRefusingNothing(t, pool, engine, plannerDone(t, appendOnlyIssue))
	first := owedStartsOf(t, pool, appendOnlyIssue)
	if len(first) != 1 || first[0].role != claim.RoleImplementer {
		t.Fatalf("the start rows after the planner's completion = %+v, want the one the implementer is owed", first)
	}

	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: appendOnlyIssue, Role: claim.RoleImplementer,
		Claim: wakeTokenOf(t, appendOnlyIssue, claim.RoleImplementer), Commit: "fix-1", HandoffRecord: "implement-1", HandoffVersion: 1})

	second := owedStartsOf(t, pool, appendOnlyIssue)
	if len(second) != 1 {
		t.Fatalf("the start rows after the second transition = %+v, want the one start the issue owes: two transitions before the slot start the worker once", second)
	}
	later := second[0]
	if later.role != claim.RoleTester || later.task == first[0].task {
		t.Fatalf("the owed start = %+v, want the tester's, carrying the later transition's task rather than the %q the implementer was given",
			later, first[0].task)
	}
	if later.id == first[0].id {
		t.Fatalf("the later task rides on row %d, the row the earlier task was written in: one outbox row is one task, so the later start is a row of its own", later.id)
	}
	if !later.createdAt.Equal(first[0].createdAt) {
		t.Fatalf("the later start entered the outbox at %s, want the %s the earlier row carried: the creation time holds the issue's place in the waiting line",
			later.createdAt, first[0].createdAt)
	}
	var left int
	if err := pool.QueryRow(t.Context(), "select count(*) from outbox where id = $1", first[0].id).Scan(&left); err != nil {
		t.Fatalf("read what became of row %d: %v", first[0].id, err)
	}
	if left != 0 {
		t.Fatalf("row %d is still in the outbox, want it deleted with the start it carried: the issue owes one start", first[0].id)
	}
}

func TestTwoTransitionsOfOneTasksAgentsBeforeTheSlotLeaveOneStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")

	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	first := owedStartsOf(t, pool, root.Key)
	implementer := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(first) != 1 || first[0].role != claim.RoleImplementer || len(implementer) != 1 ||
		startClaim(t, root.Key, implementer[0]) != agentClaim(t, root.Key, "implementer") || implementer[0].PlanTask != "a" {
		t.Fatalf("the start rows after the gate's opening = %+v (the implementer's: %+v), want the one the implementer's agent is owed, of task a", first, implementer)
	}

	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})

	second := owedStartsOf(t, pool, root.Key)
	reviewer := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
	if len(second) != 1 || second[0].role != claim.RoleReviewer || len(reviewer) != 1 || reviewer[0].PlanTask != "a" {
		t.Fatalf("the start rows after the implementer's step passed = %+v (the reviewer's: %+v), want the reviewer's alone, of task a: two transitions of one task before the slot start its worker once",
			second, reviewer)
	}
	if got, want := startClaim(t, root.Key, reviewer[0]), agentClaim(t, root.Key, "reviewer"); got != want {
		t.Fatalf("the reviewer's start stands for the claim %s, want %s, the claim of the reviewer's own agent: the case's own premise", got, want)
	}
	if second[0].id == first[0].id {
		t.Fatalf("the later task rides on row %d, the row the earlier task was written in: one outbox row is one task", first[0].id)
	}
	if !second[0].createdAt.Equal(first[0].createdAt) {
		t.Fatalf("the later start entered the outbox at %s, want the %s the earlier row carried: the creation time holds the issue's place in the waiting line",
			second[0].createdAt, first[0].createdAt)
	}
}

func TestASecondTransitionBeforeTheSlotKeepsTheIssuesPlaceInTheWaitingLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	const ahead, behind = "LEGION-100", "LEGION-300"
	for i, key := range []string{ahead, appendOnlyIssue, behind} {
		seedAppendOnlyRoot(t, pool, key, 40+i)
	}

	applyRefusingNothing(t, pool, engine, plannerDone(t, ahead))
	applyRefusingNothing(t, pool, engine, plannerDone(t, appendOnlyIssue))
	applyRefusingNothing(t, pool, engine, plannerDone(t, behind))

	want := []string{ahead, appendOnlyIssue, behind}
	if got := waitingLine(t, pool, engine); !slices.Equal(got, want) {
		t.Fatalf("the waiting line is %q, want %q: each issue stands where its work came back", got, want)
	}

	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: appendOnlyIssue, Role: claim.RoleImplementer,
		Claim: wakeTokenOf(t, appendOnlyIssue, claim.RoleImplementer), Commit: "fix-1", HandoffRecord: "implement-1", HandoffVersion: 1})

	if got := waitingLine(t, pool, engine); !slices.Equal(got, want) {
		t.Fatalf("the waiting line after the second transition is %q, want the %q it was: a second transition is the same wait carrying a newer task",
			got, want)
	}
}

func waitingLine(t *testing.T, pool *pgxpool.Pool, engine *Engine) []string {
	t.Helper()
	var keys []string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		issues, err := store.Issues(t.Context(), tx)
		if err != nil {
			return err
		}
		slots, err := store.Slots(t.Context(), tx)
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(t.Context(), tx, store, "LEGION", issues, engine.cfg.Steps)
		if err != nil {
			return err
		}
		line, _ := record.Waiting(issues, slots, facts)
		for _, entry := range line {
			keys = append(keys, entry.Issue.Key)
		}
		return nil
	})
	return keys
}
