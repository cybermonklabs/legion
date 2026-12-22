package admit

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// retroAdmission is the engine and the admission the tests of the retro after a close drive, on
// the clock now points at: the default steps with the design gate off and the tester as the role
// of the production check.
func retroAdmission(now *time.Time) (*workflow.Engine, *Admission) {
	clock := func() time.Time { return *now }
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateOff.Steps(),
		ProductionCheckRole: claim.RoleTester, Clock: clock}, nil, workflowtest.Core)
	admission := New(record.NewStore(), engine, 3, testProject, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.now = clock
	return engine, admission
}

// startFirstPhase starts key's first phase as the admission's promotion does, in a fact of its
// own, inside the fact's transaction and settle (Admission.OpenFact and SettleFact are the
// engine's): the start of the issue's run, and of the run of each issue above it.
func startFirstPhase(t *testing.T, pool *pgxpool.Pool, engine *workflow.Engine, admission *Admission, key string) {
	t.Helper()
	stored := issue(t, pool, key)
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = admission.OpenFact(ctx)
		if err := engine.StartFirstPhase(ctx, tx, stored, nil); err != nil {
			return err
		}
		return admission.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start the first phase of %s: %v", key, err)
	}
	if got := issue(t, pool, key); got.Phase != phase.Planning {
		t.Fatalf("%s after its first phase started stands in %s, want planning", key, got.Phase)
	}
}

// roleToken is the claim token of role on key in the test project.
func roleToken(t *testing.T, key string, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", testProject, err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		t.Fatalf("%s token of %s: %v", role, key, err)
	}
	return token
}

// seedWokenArchitect records root's architect claim working in its own tree at generation 1, as
// the start of a retro's wake leaves it once it has relaunched the architect the root's close
// suspended: nothing of the wake is queued any longer.
func seedWokenArchitect(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, 'architect', 1, 'ses-architect', '', 'working', '', 1, 0, 0, 0, 0)`,
		string(roleToken(t, root, claim.RoleArchitect)), root); err != nil {
		t.Fatalf("seed the woken architect of %s: %v", root, err)
	}
}

// outboxMark is the id of the newest outbox row, 0 for none: every row a later fact writes is
// newer.
func outboxMark(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return id
}

// architectSuspendsSince counts the supervise rows newer than mark that suspend key's architect.
func architectSuspendsSince(t *testing.T, pool *pgxpool.Pool, key string, mark int64) int {
	t.Helper()
	var suspends int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and id > $2 and kind = $3
		and payload->>'op' = 'suspend' and payload->>'role' = 'architect'`, key, mark, string(record.OutboxKindSupervise)).Scan(&suspends); err != nil {
		t.Fatalf("count the suspends of %s's architect: %v", key, err)
	}
	return suspends
}

// retrosEndedRow is a tree close row that names the end of a tree's last retro after a close
// (record.TreeClose with RetrosEnded), and when it is due.
type retrosEndedRow struct {
	due   time.Time
	close record.TreeClose
}

// retrosEndedRowsSince is key's tree close rows newer than mark that name the end of its tree's
// last retro after a close, oldest first: the close the workflow queues for the hour after that
// end.
func retrosEndedRowsSince(t *testing.T, pool *pgxpool.Pool, key string, mark int64) []retrosEndedRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select next_at, payload from outbox where issue = $1 and id > $2 and kind = $3 order by id`,
		key, mark, string(record.OutboxKindTreeClose))
	if err != nil {
		t.Fatalf("read the tree close rows of %s: %v", key, err)
	}
	defer rows.Close()
	var got []retrosEndedRow
	for rows.Next() {
		var row retrosEndedRow
		var payload []byte
		if err := rows.Scan(&row.due, &payload); err != nil {
			t.Fatalf("scan a tree close row of %s: %v", key, err)
		}
		if err := json.Unmarshal(payload, &row.close); err != nil {
			t.Fatalf("decode the tree close row %s of %s: %v", payload, key, err)
		}
		if row.close.RetrosEnded != nil {
			got = append(got, row)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tree close rows of %s: %v", key, err)
	}
	return got
}

// retroEnd is how the retro after the close of key's run generation ended, as run_retros holds it:
// when (nil while it is open), with what outcome, by what, and in which tree the retro ran.
func retroEnd(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) (ended *time.Time, outcome record.RetroOutcome, endedBy record.RetroEndCause, tree string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select ended_at, outcome, ended_by, tree from run_retros
		where issue = $1 and generation = $2 and opened_at is not null`, key, int64(generation)).Scan(&ended, &outcome, &endedBy, &tree); err != nil {
		t.Fatalf("read the retro after the close of %s run %d: %v", key, generation, err)
	}
	return ended, outcome, endedBy, tree
}

// retroAfterCloseDoors are the two doors a person's todo on a closed issue takes (D17 of the
// done-by-checks plan), a row each of the tests below, each set up on key's record before the
// todo. "never merged" records a person's confirmation that key's work never merged, so the todo
// re-admits key as today (readmit). "merged" records key's merge snapshot, so the todo starts key's
// next change (admission's continueChange, workflow's StartRequestedChange). Each door's cause is
// the one its transition records on the open retro: record.RetroEndTodo for the re-admission and
// record.RetroEndNextChange for the next change.
var retroAfterCloseDoors = []struct {
	name   string
	before func(t *testing.T, pool *pgxpool.Pool, key string)
	cause  record.RetroEndCause
}{
	{name: "never merged", before: func(t *testing.T, pool *pgxpool.Pool, key string) { confirmNeverMerged(t, pool, key) }, cause: record.RetroEndTodo},
	{name: "merged", before: mnwSnapshot, cause: record.RetroEndNextChange},
}

// A person's todo on a closed root whose retro after the close is still open takes the root into a
// new run at its next generation, and that retro ends there (P10, the readmit half of s7): its step
// row ends stopped with no rating, as a child's todo ends it (the workflow's
// TestATodoOnAClosedIssueEndsItsOpenRetro), and the run's record ends stopped by the re-admission's
// todo or by the next change's start. The root's run started at its first phase, which the
// admission's own start of it (workflow.Engine.StartFirstPhase) began, and its close owed that run
// its retro, which keeps the tree's close for its end. The todo takes either door
// (retroAfterCloseDoors), a row each: "never merged" re-admits the root (readmit), and "merged"
// starts its next change (continueChange). Either leaves the root at admitted at generation 2.
//
// The retro is its tree's last, and a retro's wake has brought the root architect back, so its end
// would stop that architect and queue the tree's close for the hour after, were the root still out
// of the workflow. Each door ends the retro once it has written the root's new generation, readmit
// the re-admitted root and StartNextChange the change's, so the end finds the tree running again
// and stops nothing of it: no suspend of the root architect and no tree close row for the hour
// after the end.
func TestAReadmissionEndsAnOpenRetroAfterAClose(t *testing.T) {
	t.Parallel()
	for _, door := range retroAfterCloseDoors {
		t.Run(door.name, func(t *testing.T) {
			pool := migratedPool(t)
			now := fixedNow
			engine, admission := retroAdmission(&now)
			const root = "LEGION-1"
			seedSlotted(t, pool, root, "A")
			startFirstPhase(t, pool, engine, admission, root)
			apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done",
				Title: root, Rank: "A", HandedOver: true}, engine)
			if got := issue(t, pool, root); got.Phase != phase.Done || !got.TreeClosedAt(1) {
				t.Fatalf("%s after a person's done = %#v; want it done, out of the workflow at generation 1", root, got)
			}
			seedWokenArchitect(t, pool, root)
			door.before(t, pool, root)

			before := len(stepWrites(t, pool, root))
			mark := outboxMark(t, pool)
			apply(t, pool, admission, "root-reopened", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo",
				Title: root, Rank: "A", HandedOver: true}, engine)
			if got := issue(t, pool, root); got.Generation != 2 || got.Phase != phase.Admitted {
				t.Fatalf("%s after a person's todo = generation %d in %s; want it at generation 2, at admitted", root, got.Generation, got.Phase)
			}

			var ends, rated []record.StepRecord
			for _, write := range stepWrites(t, pool, root)[before:] {
				switch {
				case write.PlanRating != nil:
					rated = append(rated, write)
				case write.Kind == "retro" && write.EndedAt != nil:
					ends = append(ends, write)
				}
			}
			if len(ends) != 1 || ends[0].Result == nil || *ends[0].Result != string(workflow.ResultStopped) || ends[0].Generation != 1 || len(rated) != 0 {
				t.Fatalf("the retro's step row at the todo: ends %+v, ratings %+v; want one end of run 1, stopped, and no rating", ends, rated)
			}
			if ended, outcome, endedBy, _ := retroEnd(t, pool, root, 1); ended == nil || outcome != record.RetroOutcomeStopped || endedBy != door.cause {
				t.Fatalf("the run_retros row of %s run 1 = ended %v, outcome %q, by %q; want it ended stopped by %q", root, ended, outcome, endedBy, door.cause)
			}
			if suspends := architectSuspendsSince(t, pool, root, mark); suspends != 0 {
				t.Fatalf("suspends of the root architect at the todo = %d, want none: the tree runs again", suspends)
			}
			if rows := retrosEndedRowsSince(t, pool, root, mark); len(rows) != 0 {
				t.Fatalf("tree close rows naming the retro's end at the todo = %+v, want none: the tree runs again", rows)
			}
		})
	}
}
