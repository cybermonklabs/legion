package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// appendOnlyIssue is the issue whose two transitions land before its slot does.
const appendOnlyIssue = "LEGION-208"

// owedStart is one supervise start row of an issue as the transition that wrote it left the
// table: the row's own identity, when it entered the outbox, and what it asks for.
type owedStart struct {
	id        int64
	createdAt time.Time
	role      claim.Role
	task      string
	entry     int64
}

// owedStartsOf is every supervise start row of issue, oldest first by the pair the waiting line
// orders them on (record.OwedStart). It reads the table directly, so what it reports is the rows
// as the transitions left them.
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

// seedAppendOnlyRoot records a root of its own standing in planning (seedAt) whose planner has
// finished, so the fact below moves it into implementing, with the pull request its implementing
// round ends over: the implementer's completion moves the issue on only while its change is open on
// GitHub (record.LetsImplementationMove).
func seedAppendOnlyRoot(t *testing.T, pool *pgxpool.Pool, key string, number int) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: key, Project: "LEGION", Title: "root " + key, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedTreeLifecycle(t, pool, key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: number,
		Branch: "legion/" + key, HeadSHA: "head", CheckedHead: "head", Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RolePlanner, Claim: wakeTokenOf(t, key, claim.RolePlanner)})
}

// plannerDone is the planner's completion of key, under the claim of the planner's run (seedAt),
// which starts the implementer.
func plannerDone(t *testing.T, key string) intake.HandoffComplete {
	t.Helper()
	return intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RolePlanner, Claim: wakeTokenOf(t, key, claim.RolePlanner),
		HandoffRecord: "plan-" + key, HandoffVersion: 1}
}

// Two transitions before the issue's admission slot leave one start row, and the later one is a
// row of its own: the earlier row is deleted and a new row written carrying its creation time,
// never the earlier row's payload rewritten in place (record.Store.EnqueueStart).
//
// One outbox row is one task, which is what a claim's record of the rows it has already taken a
// task from rests on (supervise.Claim.DeliveredRows). A row rewritten in place could be one whose
// earlier payload had already reached the claim, and the lane running it would then recognise the
// row, drop the later task and finish clean: a phase with no task, no error and no row behind it
// (dispatch://INFRA-2800).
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

	// The implementer completes before the slot comes, which sends the issue to testing and
	// writes the tester's start over the one the issue owes.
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

// The twin of a run with plan rows: two transitions of one task before the issue's admission slot
// leave one start row, the later one, carrying the earlier row's creation time, though its two
// steps are two roles' and two agents'. The one task a of the run walks `implementer reviewer`:
// the gate's opening owes the implementer's agent its start, and the implementer's step passes
// before the slot comes, which owes the reviewer's agent its start in its place, since a pending
// start is matched by its plan task (record.Store.EnqueueStart, record.SuperviseRequest.PlanTask).
// So a run of one task keeps one start and its place in the waiting line. Each start stands for
// the claim of its own step's agent, its role's own (startClaim), which it names none of
// (record.SuperviseClaimNamed).
//
// The fault it catches is a pending start replaced only for its own claim (its control: a
// condition on the claim each start stands for, its role's own where it names none, in place of
// the plan task's, which leaves the implementer's start beside the reviewer's, each with a creation
// time of its own).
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

// The issue's place in the admission waiting line is the same before the second transition and
// after it: the start written over the one it owed carries that row's creation time, and the line
// orders the issues whose work came back on that time (record.Waiting over record.OwedStarts). An
// issue that took a new creation time would go to the back of the line for finishing a phase,
// behind issues that came to wait after it.
func TestASecondTransitionBeforeTheSlotKeepsTheIssuesPlaceInTheWaitingLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	const ahead, behind = "LEGION-100", "LEGION-300"
	for i, key := range []string{ahead, appendOnlyIssue, behind} {
		seedAppendOnlyRoot(t, pool, key, 40+i)
	}

	// Each issue comes to wait in its own transaction, so the three creation times run in the
	// order their work came back.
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

// waitingLine is the keys of the admission waiting line, built by record.Waiting over
// record.ReadLineFactsUnder from the stored state. The real pass judges the line through
// blockers.JudgeLine, which also fills the held set and the waits (record.LineFacts.Held,
// ChildWaits and Waits); this leaves them empty.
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
		facts, err := record.ReadLineFactsUnder(t.Context(), tx, store, "LEGION", issues, engine.cfg.Steps, record.SlotRule{}, ghrepo.Renames{})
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
