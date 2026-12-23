package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// servedEntry is the phase entry the role's worker is still on when the return lands: the entry
// before it, whose task its turn may outlive, since the daemon ends no turn when a phase ends.
const servedEntry = 1

// returnIssue is the issue every return of the table below stands on, which the package's own
// readers (issuePhase, startTask) name.
const returnIssue = "LEGION-208"

// seedReturningWorker records the claim of role as a worker between turns is left: live, holding
// no task, and still serving the phase entry it last worked. A claim in that state is what the
// return's start row finds, and what a completion of the earlier entry would be weighed against
// (rule 8 of the workflow core's report).
func seedReturningWorker(t *testing.T, pool *pgxpool.Pool, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, returnIssue, role)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, serving_generation, given_entry, served_entry, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, $4, 1, 'ses', '/sessions/ses.jsonl', 'idle', 1, $5, $5, 0, 0, 0, 0)`,
		string(token), project, returnIssue, string(role), servedEntry); err != nil {
		t.Fatalf("seed the %s between turns: %v", role, err)
	}
	return token
}

// startRow is one supervise start row of the issue, as the one row a start is written as leaves
// it (StartOrOwe): it carries the task, the entry that task is of, and waits for the issue's
// slot.
type startRow struct {
	id        int64
	role      claim.Role
	task      string
	entry     int64
	needsSlot bool
	claimable bool
}

// startRowsOf is every supervise start row the issue holds, oldest first, each marked with
// whether a lane may run it now (record.Store.DueRows, the one predicate the outbox claims by).
func startRowsOf(t *testing.T, pool *pgxpool.Pool, issue string, now time.Time) []startRow {
	t.Helper()
	var rows []startRow
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		due, err := store.DueRows(t.Context(), tx, "LEGION", issue, []record.OutboxKind{record.OutboxKindSupervise}, now)
		if err != nil {
			return err
		}
		runnable := make(map[int64]struct{}, len(due))
		for _, row := range due {
			runnable[row.ID] = struct{}{}
		}
		all, err := tx.Query(t.Context(), `select id, coalesce(payload->>'role', ''), coalesce(payload->>'task', ''),
			coalesce((payload->>'entry')::bigint, 0), coalesce(payload->>'needsSlot', '') = 'true'
			from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue)
		if err != nil {
			return err
		}
		defer all.Close()
		for all.Next() {
			var row startRow
			if err := all.Scan(&row.id, &row.role, &row.task, &row.entry, &row.needsSlot); err != nil {
				return err
			}
			_, row.claimable = runnable[row.id]
			rows = append(rows, row)
		}
		return all.Err()
	})
	return rows
}

// assertTransitionApplied is A3's first assertion: the issue's phase, the role's phase entry on
// the run its start opened and the Dispatch status write are all there the moment the fact's
// transaction commits, whatever the admission cap is. ApplyFact commits one transaction and
// nothing else has run, so what is readable here was written in the fact's own.
//
// A start that hands the role work it was not already on raises that role's entry (enter); a held
// phase's retry hands back the work its worker already has, so it raises none and the role keeps
// the entry its worker is on.
func assertTransitionApplied(t *testing.T, pool *pgxpool.Pool, want phase.Phase, role claim.Role, status string, keeps bool) int64 {
	t.Helper()
	if got := issuePhase(t, pool); got != want {
		t.Fatalf("the issue is in %s, want %s: the transition applies in the fact's own transaction", got, want)
	}
	entry := entryOf(t, pool, returnIssue, role).Entry.Entry
	switch {
	case keeps && entry != servedEntry:
		t.Fatalf("the %s's run is at entry %d, want the %d its worker is still on: a retry hands back the work it has", role, entry, servedEntry)
	case !keeps && entry <= servedEntry:
		t.Fatalf("the %s's run is at entry %d, want one above the %d its worker is on: the transition hands it work it was not on", role, entry, servedEntry)
	}
	var written string
	if err := pool.QueryRow(context.Background(), `select coalesce((select payload->>'status' from outbox
		where kind = 'dispatch_status' and issue = $1 order by id desc limit 1), '')`, returnIssue).Scan(&written); err != nil {
		t.Fatalf("read the Dispatch status write: %v", err)
	}
	if written != status {
		t.Fatalf("the Dispatch status write says %q, want %q", written, status)
	}
	return entry
}

// assertOwesOneStart is A3's second and third assertions: the issue owes its worker exactly one
// start, however many transitions wrote one, and that row waits for the issue's slot and is
// runnable by nobody until it comes. The claim is left as a worker between turns is — ready or
// idle, holding no task — because nothing of the start runs before the slot.
func assertOwesOneStart(t *testing.T, pool *pgxpool.Pool, role claim.Role, entry int64, task string, now time.Time) {
	t.Helper()
	rows := startRowsOf(t, pool, returnIssue, now)
	if len(rows) != 1 {
		t.Fatalf("the issue holds the start rows %+v, want exactly one: a start is one row that carries the task", rows)
	}
	owed := rows[0]
	if !owed.needsSlot {
		t.Fatalf("the start row is %+v, want it marked for the issue's slot: the cap counts the issues at work", owed)
	}
	if owed.role != role || owed.entry != entry || owed.task != task || owed.claimable {
		t.Fatalf("the owed start is %+v, want the %s's, of entry %d carrying task %q, runnable by nobody while the issue holds no slot",
			owed, role, entry, task)
	}
	var state string
	var pending int
	if err := pool.QueryRow(context.Background(), `select c.state, (select count(*) from pending_task_deliveries d where d.claim_token = c.token)
		from claims c where c.issue = $1 and c.role = $2`, returnIssue, string(role)).Scan(&state, &pending); err != nil {
		t.Fatalf("read the %s's claim: %v", role, err)
	}
	if (state != string(supervise.StateReady) && state != string(supervise.StateIdle)) || pending != 0 {
		t.Fatalf("the %s's claim is %s with %d pending deliveries, want it ready or idle with none: its task waits in the outbox, not on the claim", role, state, pending)
	}
}

// assertNotStranded is A3's fourth assertion: nothing reports the worker whose task waits for a
// slot as a claim nothing will wake. A claim between turns is no candidate of Stranded at all,
// and the rule that carries the case is the one for a suspended worker: the start it waits for is
// queued, unclaimable until the slot comes, and StartFor counts that queued row, so the worker is
// covered whatever suspends it next.
func assertNotStranded(t *testing.T, pool *pgxpool.Pool, role claim.Role, token claim.Token, stands phase.Phase) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	live := supervise.Claim{Token: token, Project: project, Tree: returnIssue, Issue: returnIssue, Role: role, Generation: 1, State: supervise.StateIdle}
	suspended := live
	suspended.State = supervise.StateSuspended
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		for _, c := range []supervise.Claim{live, suspended} {
			stranded, err := Stranded(t.Context(), tx, store, "LEGION", nil, []supervise.Claim{c}, nil, time.Now().UTC())
			if err != nil {
				return err
			}
			if len(stranded) != 0 {
				t.Fatalf("Stranded names %+v for the %s claim, want nothing: its start is queued, held for the issue's slot", stranded, c.State)
			}
		}
		root, err := store.Issue(t.Context(), tx, returnIssue)
		if err != nil {
			return err
		}
		runs, err := store.RoleRuns(t.Context(), tx, []record.RoleRunKey{record.RunKey(token, *root, role)})
		if err != nil {
			return err
		}
		if StartFor(runs[token], *root, 1, stands) {
			t.Fatalf("StartFor says the %s needs a start, want the queued one the slot holds counted", role)
		}
		return nil
	})
}

// assertTheSlotDeliversOnce is A3's fifth assertion: the slot's grant makes the owed row runnable
// and nothing else of the issue, so one task is delivered however many transitions wrote it, and
// that task is the last transition's. The row that carries it is of the later entry while the
// claim has served only the earlier one, which is the pair rule 8 of the workflow core's report
// refuses a completion on (internal/api's TestAStaleEntrysCompletionDoesNotTakeTheNextTestingPhases
// drives that refusal through the route).
func assertTheSlotDeliversOnce(t *testing.T, pool *pgxpool.Pool, role claim.Role, entry int64, task string, now time.Time) {
	t.Helper()
	seedSlot(t, pool, record.Slot{Issue: returnIssue, Index: 0, AdmittedAt: now})
	var runnable []startRow
	for _, row := range startRowsOf(t, pool, returnIssue, now) {
		if row.claimable && row.task != "" {
			runnable = append(runnable, row)
		}
	}
	if len(runnable) != 1 || runnable[0].role != role || runnable[0].task != task || runnable[0].entry != entry {
		t.Fatalf("the slot made %+v deliverable, want the one task %q of the %s, of entry %d", runnable, task, role, entry)
	}
	var served int64
	if err := pool.QueryRow(context.Background(), `select served_entry from claims where issue = $1 and role = $2`,
		returnIssue, string(role)).Scan(&served); err != nil {
		t.Fatalf("read what the %s has served: %v", role, err)
	}
	if served != servedEntry {
		t.Fatalf("the %s has served entry %d, want the earlier %d it was given", role, served, servedEntry)
	}
}

// A3. Every return the daemon makes for a worker applies its transition at once and owes that
// worker one start, which waits for the issue's admission slot and for nothing else.
//
// StartOrOwe marks a start that requires a slot (record.SlotRule.KeepsSlotAt). The transition
// writes the phase, the role's entry and its work, the Dispatch status, the notices and the
// start in the fact's transaction. The outbox holds a marked start unclaimable until the
// issue has a slot (store.go's outboxInOrder), so the worker comes back with its work rather
// than ahead of it.
//
// The rows are the returns the spec names that start a worker on the change again, each of
// which starts a worker on an issue that held a slot before: a red head, the merge queue's
// failed_checks removal, a push past READY, a backward move and an operator's retry of the current
// entry. A head that conflicts with its base is no return: the issue keeps its phase and owes no
// start (TestAConflictKeepsPhaseAndAsksTheImplementerToMergeForward). The last, a re-admitted tree's
// mid-phase children, is admission's own start and is proven where it lives (internal/admit's
// TestAReadmittedTreesMidPhaseChildrenEachWaitForTheirOwnSlot). An issue in retro needs a slot
// only with a live binding (record.SlotRule.KeepsSlotAt). TestAcceptingRetroAndMergingRunWithNoSlot
// in internal/admit proves that a sign-off's retro start for an unbound issue does not wait.
// A later step whose start requires a slot waits if the issue holds none, as these returns do.
//
// Two transitions before the slot start the worker once: the second takes out the pending row
// and writes its own in its place (record.Store.EnqueueStart), carrying that row's creation time
// — the waiting line's ordering key — and the later task, so one task is delivered when the slot
// comes.
func TestEveryReturnAppliesAtOnceAndOwesItsWorkerOneStart(t *testing.T) {
	t.Parallel()
	readyRoot := func(t *testing.T, pool *pgxpool.Pool, at phase.Phase, status string) {
		t.Helper()
		seedAt(t, pool, record.Issue{Key: returnIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: returnIssue, Project: "LEGION", Title: "root", Phase: at, Generation: 1, Status: status, Rank: "U", HandedOver: true}, at)
		seedTreeLifecycle(t, pool, returnIssue)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: returnIssue, Repo: "sjawhar/legion",
			Number: 42, Branch: "legion/" + returnIssue, HeadSHA: "head"})
		seedPhase(t, pool, record.PhaseRow{Issue: returnIssue, Role: claim.RoleMerger, Claim: "merge-claim", HandoffCommit: "head", Summary: "READY #42 at head"})
	}
	for _, tc := range []struct {
		name string
		// seed records the issue as the return finds it, with the role the return starts standing
		// on the entry its worker is still on, on its run (seedEntry).
		seed func(t *testing.T, pool *pgxpool.Pool)
		// fact is the return, and second a transition that lands before the slot does.
		fact, second intake.Fact
		engine       func() *Engine
		role         claim.Role
		want         phase.Phase
		// status is the Dispatch status the transition writes, "" where the board already shows it.
		status string
		// keeps says the start hands the role back the work it already has, so it raises no
		// entry and the row keeps the one its worker is on.
		keeps bool
		// task is a phrase the delivered task carries, which tells the later transition's task
		// from the earlier one's.
		task string
	}{
		{
			// Two transitions before the slot, each into a phase that keeps a row, which is
			// what the coalescing is for. An unbound issue's retro start waits for no slot
			// and coalesces with nothing (internal/admit's TestAcceptingRetroAndMergingRunWithNoSlot).
			name: "a backward move, and a second one before the slot comes",
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				readyRoot(t, pool, phase.Merging, "retro")
				seedPhase(t, pool, record.PhaseRow{Issue: returnIssue, Role: claim.RoleReviewer, Claim: "review-claim",
					HandoffRecord: "review-1", HandoffVersion: 1, Summary: "reviewed"})
				seedEntry(t, pool, returnIssue, claim.RoleReviewer, record.RunEntry{Entry: servedEntry}, seededRaisedAt)
				seedPhase(t, pool, record.PhaseRow{Issue: returnIssue, Role: claim.RoleImplementer, Claim: "implement-claim"})
				seedEntry(t, pool, returnIssue, claim.RoleImplementer, record.RunEntry{Entry: servedEntry}, seededRaisedAt)
			},
			fact:   intake.BackwardMove{Issue: returnIssue, Requester: claim.RoleMerger, To: phase.Reviewing, Reason: "the packet names no migration"},
			second: intake.BackwardMove{Issue: returnIssue, Requester: claim.RoleReviewer, To: phase.Implementing, Reason: "the migration is still to be written"},
			engine: func() *Engine { return testEngine(config.DesignGateRootIssues, nil) },
			role:   claim.RoleImplementer, want: phase.Implementing, status: "in_progress", task: "the migration is still to be written",
		},
		{
			name: "a backward move",
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				readyRoot(t, pool, phase.Merging, "retro")
				seedPhase(t, pool, record.PhaseRow{Issue: returnIssue, Role: claim.RoleReviewer, Claim: "review-claim",
					HandoffRecord: "review-1", HandoffVersion: 1, Summary: "reviewed"})
				seedEntry(t, pool, returnIssue, claim.RoleReviewer, record.RunEntry{Entry: servedEntry}, seededRaisedAt)
			},
			fact:   intake.BackwardMove{Issue: returnIssue, Requester: claim.RoleMerger, To: phase.Reviewing, Reason: "the packet names no migration"},
			engine: func() *Engine { return testEngine(config.DesignGateRootIssues, nil) },
			role:   claim.RoleReviewer, want: phase.Reviewing, status: "needs_review", task: "the packet names no migration",
		},
		{
			name: "an operator's retry of the current entry",
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				seedAt(t, pool, record.Issue{Key: returnIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
					Tree: returnIssue, Project: "LEGION", Title: "root", Phase: phase.Testing,
					Generation: 1, Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
				seedTreeLifecycle(t, pool, returnIssue)
				token := wakeTokenOf(t, returnIssue, claim.RoleTester)
				seedPhase(t, pool, record.PhaseRow{Issue: returnIssue, Role: claim.RoleTester, Claim: token})
				run := seedEntry(t, pool, returnIssue, claim.RoleTester, record.RunEntry{Entry: servedEntry}, seededRaisedAt)
				if run.Mark != record.RunOpen || run.Claim != token {
					t.Fatalf("premise: tester's run = %+v, want it open on %s", run, token)
				}
			},
			fact:   intake.RestartPhase{Issue: returnIssue, Role: claim.RoleTester, Claim: wakeTokenOf(t, returnIssue, claim.RoleTester)},
			engine: func() *Engine { return testEngine(config.DesignGateRootIssues, nil) },
			role:   claim.RoleTester, want: phase.Testing, keeps: true, task: "Reason: the operator retried this phase's worker.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			tc.seed(t, pool)
			token := seedReturningWorker(t, pool, tc.role)
			engine := tc.engine()

			applyRefusingNothing(t, pool, engine, tc.fact)
			if tc.second != nil {
				first := entryOf(t, pool, returnIssue, tc.role).Entry.Entry
				applyRefusingNothing(t, pool, engine, tc.second)
				if again := entryOf(t, pool, returnIssue, tc.role).Entry.Entry; again <= first {
					t.Fatalf("the second transition left the %s's run at entry %d, want one of its own above it", tc.role, first)
				}
			}

			entry := assertTransitionApplied(t, pool, tc.want, tc.role, tc.status, tc.keeps)
			task := startTask(t, pool, tc.role)
			if task == "" || !strings.Contains(task, tc.task) {
				t.Fatalf("the %s's task %q, want the last transition's, naming %q", tc.role, task, tc.task)
			}
			assertOwesOneStart(t, pool, tc.role, entry, task, engine.now())
			assertNotStranded(t, pool, tc.role, token, tc.want)
			assertTheSlotDeliversOnce(t, pool, tc.role, entry, task, engine.now())
		})
	}
}
