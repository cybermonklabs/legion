package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const seededEntry = 3

func seededEntryTask(issue string) string { return "Carry the work of " + issue + " on." }

func putWorkerClaim(t *testing.T, pool *pgxpool.Pool, root, key string, role claim.Role, generation uint64,
	state supervise.ClaimState, by supervise.SuspendSource,
) claim.Token {
	t.Helper()
	return putWorkerClaimForProject(t, pool, testProject, root, key, role, generation, state, by)
}

func putWorkerClaimForProject(t *testing.T, pool *pgxpool.Pool, dispatchProject, root, key string, role claim.Role,
	generation uint64, state supervise.ClaimState, by supervise.SuspendSource,
) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", dispatchProject, err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		t.Fatalf("claim token of the %s of %s: %v", role, key, err)
	}
	putWorkerClaimAs(t, pool, project, root, key, token, role, generation, state, by)
	return token
}

func putWorkerClaimAs(t *testing.T, pool *pgxpool.Pool, project, root, key string, token claim.Token, role claim.Role, generation uint64,
	state supervise.ClaimState, by supervise.SuspendSource,
) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		serving_generation, last_start_row, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, $2, $3, $4, $5, $6, 'ses_worker', '/sessions/ses_worker.jsonl', $7, $6, 0, 0, 0, 0, 0, $8)`,
		string(token), project, root, key, string(role), int64(generation), string(state), string(by)); err != nil {
		t.Fatalf("record the %s %s claim %s of %s: %v", state, role, token, key, err)
	}
}

func putWorkerTask(t *testing.T, pool *pgxpool.Pool, token claim.Token, generation uint64, stands phase.Phase, confirmed bool) {
	t.Helper()
	var at *time.Time
	if confirmed {
		at = &fixedNow
	}
	if _, err := pool.Exec(context.Background(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase, confirmed_at)
		values ($1, 'outbox:11', 'Carry on.', $2, $3, $4, $5)`,
		string(token), fixedNow, int64(generation), string(stands), at); err != nil {
		t.Fatalf("record the task the claim %s holds: %v", token, err)
	}
}

func markStopAfterTheRow(t *testing.T, pool *pgxpool.Pool, issue string, token claim.Token) {
	t.Helper()
	ctx := context.Background()
	var owed int64
	if err := pool.QueryRow(ctx, `select coalesce(max(write_mark), 0) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, issue).Scan(&owed); err != nil {
		t.Fatalf("read the write mark of the start %s owes: %v", issue, err)
	}
	var mark int64
	if err := pool.QueryRow(ctx, `update claims set retired_at_write_mark = nextval('outbox_write_mark_seq')
		where token = $1 returning retired_at_write_mark`, string(token)).Scan(&mark); err != nil {
		t.Fatalf("stamp %s with the write mark the stop of %s took: %v", token, issue, err)
	}
	if owed == 0 || mark <= owed {
		t.Fatalf("the claim %s is marked at write %d with the start %s owes written at %d, want the mark above it: the row was written before the stop was recorded",
			token, mark, issue, owed)
	}
}

func markGivenEntry(t *testing.T, pool *pgxpool.Pool, token claim.Token, entry int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set given_entry = $2 where token = $1`,
		string(token), entry); err != nil {
		t.Fatalf("record the entry %d the claim %s was given: %v", entry, token, err)
	}
}

func taskedStartEntries(t *testing.T, pool *pgxpool.Pool, issue string) []int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select coalesce((payload->>'entry')::bigint, 0) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and coalesce(payload->>'task', '') <> ''
		order by id`, issue)
	if err != nil {
		t.Fatalf("list the entries the starts of %s are of: %v", issue, err)
	}
	defer rows.Close()
	var named []int64
	for rows.Next() {
		var entry int64
		if err := rows.Scan(&entry); err != nil {
			t.Fatalf("read an entry a start of %s is of: %v", issue, err)
		}
		named = append(named, entry)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the entries the starts of %s are of: %v", issue, err)
	}
	return named
}

func owedStarts(t *testing.T, pool *pgxpool.Pool, issue string) []midPhaseStart {
	t.Helper()
	var owed []midPhaseStart
	for _, start := range startsOf(t, pool, issue) {
		if start.needsSlot {
			owed = append(owed, start)
		}
	}
	return owed
}

func seedTreeAndMember(t *testing.T, pool *pgxpool.Pool, root, key string, stands phase.Phase, generation uint64, lingers bool) {
	t.Helper()
	seedTreeAndMemberForProject(t, pool, testProject, root, key, stands, generation, lingers)
}

func seedTreeAndMemberForProject(t *testing.T, pool *pgxpool.Pool, project, root, key string, stands phase.Phase,
	generation uint64, lingers bool,
) {
	t.Helper()
	tree := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: project, Title: "the root of " + key, Tree: root, Phase: phase.Accepting,
		Generation: generation, Status: "needs_review", DispatchStatus: "needs_review", Rank: root,
		HandedOver: true, LastDispatchSeq: 1}
	if lingers {
		until := fixedNow.Add(time.Hour)
		tree.Phase, tree.Status, tree.DispatchStatus, tree.LingerUntil = phase.Done, "in_progress", "in_progress", &until
	}
	putIssue(t, pool, tree)
	seedLifecycleForProject(t, pool, project, root)
	parent := root
	putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: project, Title: "the member " + key, Tree: root, Parent: &parent, Phase: stands,
		Generation: generation, Status: "in_progress", DispatchStatus: "in_progress", Rank: key, LastDispatchSeq: 2})
}

type slotRepairRow struct {
	name           string
	root, key      string
	stands         phase.Phase
	generation     uint64
	lingers        bool
	state          supervise.ClaimState
	suspendedBy    supervise.SuspendSource
	taskGeneration uint64
	confirmed      bool
	given          int64
	queuedStart    bool
	repaired       bool
	slotGivenBack  bool
	why            string
}

func seedSlotRepairRow(t *testing.T, pool *pgxpool.Pool, row slotRepairRow) {
	t.Helper()
	seedTreeAndMember(t, pool, row.root, row.key, row.stands, row.generation, row.lingers)
	takeSlot(t, pool, row.key)
	role := recordtest.LineRole(row.stands)
	token := putWorkerClaim(t, pool, row.root, row.key, role, row.generation, row.state, row.suspendedBy)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: row.key, Role: role, Claim: token}, seededEntry, seededEntryTask(row.key), fixedNow)
	if row.given != 0 {
		markGivenEntry(t, pool, token, row.given)
	}
	if row.taskGeneration != 0 {
		putWorkerTask(t, pool, token, row.taskGeneration, row.stands, row.confirmed)
	}
	if row.queuedStart {
		inTx(t, pool, func(tx pgx.Tx) {
			if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), row.key, record.SuperviseRequest{
				Op: "start", Tree: row.root, Role: role, Generation: row.generation, Phase: row.stands,
				Task: "Carry on.", Entry: seededEntry}, fixedNow); err != nil {
				t.Fatalf("queue the start %s already has: %v", row.key, err)
			}
		})
	}
}

type owedRepairRow struct {
	name               string
	root, key          string
	stands             phase.Phase
	state              supervise.ClaimState
	suspendedBy        supervise.SuspendSource
	stoppedAfterTheRow bool
	holdsTask          bool
	kept               bool
	why                string
}

func seedOwedRepairRow(t *testing.T, pool *pgxpool.Pool, row owedRepairRow) {
	t.Helper()
	seedTreeAndMember(t, pool, row.root, row.key, row.stands, 1, false)
	role := recordtest.LineRole(row.stands)
	token := putWorkerClaim(t, pool, row.root, row.key, role, 1, row.state, row.suspendedBy)
	if row.holdsTask {
		putWorkerTask(t, pool, token, 1, row.stands, false)
	}
	request := record.SuperviseRequest{Op: "start", Tree: row.root, Role: role, Generation: 1, Phase: row.stands,
		Task: "Carry on.", Entry: seededEntry}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), row.key, request, fixedNow); err != nil {
			t.Fatalf("owe %s its start through the workflow's own writer: %v", row.key, err)
		}
	})
	if row.stoppedAfterTheRow {
		markStopAfterTheRow(t, pool, row.key, token)
	}
	if owed := owedStarts(t, pool, row.key); len(owed) != 1 {
		t.Fatalf("the starts %s owes before the pass = %+v, want the one its fixture wrote: the row's own premise", row.key, owed)
	}
}

func capFiller(t *testing.T, pool *pgxpool.Pool, root, key string) {
	t.Helper()
	seedTreeAndMember(t, pool, root, key, phase.Testing, 1, false)
	takeSlot(t, pool, key)
	putWorkerClaim(t, pool, root, key, claim.RoleTester, 1, supervise.StateWorking, "")
}

func TestASlotWhoseWorkerHasNoTaskIsStartedAgain(t *testing.T) {
	t.Parallel()
	t.Run("the repair of a slot whose worker has no task", func(t *testing.T) {
		rows := []slotRepairRow{
			{name: "a claim the daemon suspended", root: "LEGION-510", key: "LEGION-511", stands: phase.Testing,
				generation: 1, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByDaemon,
				taskGeneration: 1, confirmed: true, repaired: true,
				why: "the daemon's own suspend leaves a worker with no task and nothing else to start it, which is what this repair exists for"},
			{name: "a failed claim", root: "LEGION-520", key: "LEGION-521", stands: phase.Testing,
				generation: 1, state: supervise.StateFailed, taskGeneration: 1, confirmed: true, repaired: true,
				why: "a claim that spent its launch budget runs nothing, so its slot holds a worker with no task"},
			{name: "a queued claim", root: "LEGION-530", key: "LEGION-531", stands: phase.Testing,
				generation: 1, state: supervise.StateQueued, taskGeneration: 1, confirmed: true, repaired: true,
				why: "nothing was ever launched for a queued claim, so its slot holds a worker with no task"},
			{name: "a claim holding a task of an older generation", root: "LEGION-540", key: "LEGION-541", stands: phase.Testing,
				generation: 2, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByDaemon,
				taskGeneration: 1, repaired: true,
				why: "the task the claim holds is of the run before this one, which no claim still works whatever its state (supervise.Delivery.StillWorked)"},
			{name: "a claim the idle rule released, level with its entry", root: "LEGION-550", key: "LEGION-551", stands: phase.Testing,
				generation: 1, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased,
				taskGeneration: 1, confirmed: true, given: seededEntry,
				why: "this row changes suspended_by and the entry the claim was given together, to the idle rule's release of a pod that holds its row's own entry: the wake gives the role the one task that says its pod came back, so a start here would be a second task for work it already holds. A released claim below that entry is sent it, which converge_entry_test.go reads"},
			{name: "an architect's role", root: "LEGION-560", key: "LEGION-561", stands: phase.Accepting,
				generation: 1, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByDaemon,
				taskGeneration: 1, confirmed: true, slotGivenBack: true,
				why: "this row changes the phase alone, to the one an architect works: the repair starts phase workers, and an architect is started by its tree's own admission. Accepting keeps no row, so the release takes the member's row back (record.KeepsSlot) and the repair reaches it on no row at all; the skip of the role is what answers it"},
			{name: "a slot whose root lingers", root: "LEGION-570", key: "LEGION-571", stands: phase.Testing,
				generation: 1, lingers: true, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByDaemon,
				taskGeneration: 1, confirmed: true, slotGivenBack: true,
				why: "this row changes the root's own record alone, to the one a park left: nothing of a tree that has left the workflow is started again until its re-admission. The pass answers before the repair reads the slots — a member of a lingering tree is at work for nothing — so what this row reads is the pass's whole answer rather than the repair's own skip of the root"},
			{name: "a role with a start already queued", root: "LEGION-580", key: "LEGION-581", stands: phase.Testing,
				generation: 1, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByDaemon,
				taskGeneration: 1, confirmed: true, queuedStart: true,
				why: "this row changes the queued rows alone, adding the start the workflow has already written for this very entry: the worker is started by that row when its slot comes, and a second start would give the phase two tasks (workflow.OwedEntry)"},
		}
		pool := migratedPool(t)
		before := make(map[string][]midPhaseStart, len(rows))
		for _, row := range rows {
			seedSlotRepairRow(t, pool, row)
			seeded := startsOf(t, pool, row.key)
			want := 0
			if row.queuedStart {
				want = 1
			}
			if len(seeded) != want {
				t.Fatalf("the start rows of %s before the pass = %+v, want %d: the row's own premise", row.key, seeded, want)
			}
			before[row.key] = seeded
		}
		tick(t, pool, quiet(t, len(rows)), "tick")

		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				if held := holdsSlot(t, pool, row.key); held == row.slotGivenBack {
					t.Fatalf("after the pass %s holds one of the cap's rows = %t, want %t: an issue holds its row from the moment the daemon starts it while it stands in a phase that keeps one, except while it waits on another issue there; accepting, retro and merging keep none (record.KeepsSlot), and the pass deletes it when the tree it belongs to has left (record.NeedsSlot), which the repair neither does nor undoes: %s",
						row.key, held, !row.slotGivenBack, row.why)
				}
				got := startsOf(t, pool, row.key)
				if !row.repaired {
					if !slices.Equal(got, before[row.key]) {
						t.Fatalf("the start rows of %s after the pass = %+v, want the %+v its fixture left and nothing more: %s",
							row.key, got, before[row.key], row.why)
					}
					return
				}
				if len(got) != 1 {
					t.Fatalf("the start rows of %s after the pass = %+v, want the one row that carries the task (workflow.StartOrOwe): %s",
						row.key, got, row.why)
				}
				tasked := got
				role := recordtest.LineRole(row.stands)
				if tasked[0].role != role || !tasked[0].needsSlot {
					t.Fatalf("the start %s carries a task on after the pass = %+v, want the %s's, held for the issue's own slot: the repair starts the worker of the phase the issue stands in, and its task waits for the slot, as the start of a worker in a phase that keeps one does (record.SlotRule.PhaseKeepsSlot)",
						row.key, tasked[0], role)
				}
				if want := seededEntryTask(row.key); tasked[0].task != want {
					t.Fatalf("the task the start of %s carries = %q, want the %q its phase entry names: the repair sends the work the record holds for that entry, so the worker is given the task it is owed rather than one composed again",
						row.key, tasked[0].task, want)
				}
				named := taskedStartEntries(t, pool, row.key)
				onRow, work := entryOf(t, pool, row.key, role)
				if onRow != seededEntry || work != seededEntryTask(row.key) {
					t.Fatalf("the entry the %s of %s stands on after the pass is %d naming %q, want the entry %d and work %q it already stood on: the repair raises none, so a completion still in flight is never refused for an entry nothing delivered",
						role, row.key, onRow, work, seededEntry, seededEntryTask(row.key))
				}
				if len(named) != 1 || named[0] != onRow {
					t.Fatalf("the entries the starts of %s are of = %d, want the one %d its role stands on: %s",
						row.key, named, onRow, row.why)
				}
			})
		}
	})

	t.Run("a claim that is not retired keeps its owed start", func(t *testing.T) {
		rows := []owedRepairRow{
			{name: "a live claim", root: "LEGION-610", key: "LEGION-611", stands: phase.Implementing,
				state: supervise.StateWorking, stoppedAfterTheRow: true, kept: true,
				why: "the claim's state alone tells this row from one the stop rule ends: a worker that runs is under no stop, whatever older one its mark records, and its start acts the moment its slot comes"},
			{name: "a claim the daemon suspended", root: "LEGION-620", key: "LEGION-621", stands: phase.Implementing,
				state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByDaemon, stoppedAfterTheRow: true, kept: true,
				why: "the claim's state alone tells this row from one the stop rule ends: the daemon's suspend is undone by the start itself, which resumes the session it kept"},
			{name: "a claim an operator suspended", root: "LEGION-630", key: "LEGION-631", stands: phase.Implementing,
				state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByOperator, stoppedAfterTheRow: true, kept: true,
				why: "the claim's state alone tells this row from one the stop rule ends: a suspend is not a stop, and the operator's resume puts the worker back on the work this row carries"},
		}
		pool := migratedPool(t)
		capFiller(t, pool, "LEGION-600", "LEGION-601")
		for _, row := range rows {
			seedOwedRepairRow(t, pool, row)
		}
		tick(t, pool, quiet(t, 1), "tick")

		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				assertOwedAfterThePass(t, pool, row)
			})
		}
	})

	t.Run("the stop that ends a start owed a worker the operator stopped", func(t *testing.T) {
		rows := []owedRepairRow{
			{name: "a retired claim stopped before its owed row was written", root: "LEGION-710", key: "LEGION-711",
				stands: phase.Implementing, state: supervise.StateRetired, kept: true,
				why: "this row changes the claim's mark alone, leaving it below the owed row: a row written after the stop is the workflow's next start of this worker — the re-admission's, the held phase's retry — and ending it would take the issue out of the waiting line with nothing left to start its phase"},
			{name: "a retired claim holding an unconfirmed task of the row's own run", root: "LEGION-720", key: "LEGION-721",
				stands: phase.Implementing, state: supervise.StateRetired, stoppedAfterTheRow: true, holdsTask: true, kept: true,
				why: "this row changes the task the claim holds alone, giving it this row's own generation and phase unconfirmed: the claim kept the work of this very row, so the row is not a start the stop outlived"},
			{name: "a retired claim whose owed row stood in the outbox when it was stopped", root: "LEGION-730", key: "LEGION-731",
				stands: phase.Implementing, state: supervise.StateRetired, stoppedAfterTheRow: true,
				why: "all three terms hold: the operator stopped the worker, the row was already in the outbox when they did, and the claim works no task of this row, so the row's only effect when a slot came would be to start the stopped worker"},
		}
		pool := migratedPool(t)
		capFiller(t, pool, "LEGION-700", "LEGION-701")
		for _, row := range rows {
			seedOwedRepairRow(t, pool, row)
		}
		tick(t, pool, quiet(t, 1), "tick")

		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				assertOwedAfterThePass(t, pool, row)
			})
		}
	})
}

func assertOwedAfterThePass(t *testing.T, pool *pgxpool.Pool, row owedRepairRow) {
	t.Helper()
	owed := owedStarts(t, pool, row.key)
	line := waitingLine(t, pool, testProject, nil)
	if row.kept {
		if len(owed) != 1 {
			t.Fatalf("the starts %s owes after the pass = %+v, want the one its fixture wrote: %s", row.key, owed, row.why)
		}
		if !slices.Contains(line, row.key) {
			t.Fatalf("the waiting line after the pass = %v, want %s in it: it holds no slot and owes its worker a start: %s", line, row.key, row.why)
		}
		return
	}
	if len(owed) != 0 {
		t.Fatalf("the starts %s owes after the pass = %+v, want none: %s", row.key, owed, row.why)
	}
	if slices.Contains(line, row.key) {
		t.Fatalf("the waiting line after the pass = %v, want %s out of it: the repair ended the row that put it there: %s", line, row.key, row.why)
	}
}

const retriedTask = "Carry on with the phase. The operator retried this phase's worker."

func theOwedStart(t *testing.T, pool *pgxpool.Pool, key string) record.OwedStart {
	t.Helper()
	var found []record.OwedStart
	inTx(t, pool, func(tx pgx.Tx) {
		owed, err := record.NewStore().OwedStarts(context.Background(), tx, testProject)
		if err != nil {
			t.Fatalf("list the starts %s owes its workers: %v", testProject, err)
		}
		for _, start := range owed {
			if start.Issue == key {
				found = append(found, start)
			}
		}
	})
	if len(found) != 1 {
		t.Fatalf("the starts %s owes = %+v, want the one its fixture wrote", key, found)
	}
	return found[0]
}

func TestTheRetryOfAStoppedWorkerKeepsTheStartItWrote(t *testing.T) {
	t.Parallel()
	row := owedRepairRow{root: "LEGION-810", key: "LEGION-811", stands: phase.Implementing,
		state: supervise.StateRetired, stoppedAfterTheRow: true, kept: true,
		why: "the retry wrote this row after the stop, through the row the issue already owed, so it is the workflow's own next start of this worker"}
	pool := migratedPool(t)
	capFiller(t, pool, "LEGION-800", "LEGION-801")
	seedOwedRepairRow(t, pool, row)
	stopped := theOwedStart(t, pool, row.key)

	retry := record.SuperviseRequest{Op: "start", Tree: row.root, Role: recordtest.LineRole(row.stands),
		Generation: 1, Phase: row.stands, Task: retriedTask, Entry: seededEntry}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), row.key, retry, fixedNow); err != nil {
			t.Fatalf("write the operator's retry of %s through the workflow's own writer: %v", row.key, err)
		}
	})
	rewritten := theOwedStart(t, pool, row.key)
	if !rewritten.CreatedAt.Equal(stopped.CreatedAt) {
		t.Fatalf("after the retry %s owes a row created at %s, want the %s the row it already owed was created at: the replacement keeps the issue its place in the waiting line",
			row.key, rewritten.CreatedAt, stopped.CreatedAt)
	}
	if rewritten.WriteMark <= stopped.WriteMark {
		t.Errorf("the retry's rewrite of %s's row is marked at write %d, want one above the %d it carried when the stop was marked above it: the rewrite is a write of its own",
			row.key, rewritten.WriteMark, stopped.WriteMark)
	}
	if owed := owedStarts(t, pool, row.key); len(owed) != 1 || owed[0].task != retriedTask {
		t.Fatalf("the starts %s owes after the retry = %+v, want the one row carrying the retry's task: the retry replaces the payload of the row the issue owes", row.key, owed)
	}

	tick(t, pool, quiet(t, 1), "tick")

	assertOwedAfterThePass(t, pool, row)
	if owed := owedStarts(t, pool, row.key); len(owed) != 1 || owed[0].task != retriedTask {
		t.Fatalf("the starts %s owes after the pass = %+v, want the retry's own row, task and all: %s", row.key, owed, row.why)
	}
}

// writeWorkerClaim writes the claim token of role on key, in root's tree, at state through the
// store's claim write, as a machine writes it (putWorkerClaim's columns). noStop marks a move into
// retired as no stop (supervise.Claim.RetireNoStop), as the wait on the issue's open children
// marks its retirement.
func writeWorkerClaim(t *testing.T, st *store.Store, root, key string, token claim.Token, role claim.Role, state supervise.ClaimState, noStop bool) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutClaim(context.Background(), supervise.Claim{Token: token, Project: project, Tree: root, Issue: key, Role: role,
		Generation: 1, ServingGeneration: 1, State: state, Session: "ses_worker", SessionFile: "/sessions/ses_worker.jsonl",
		RetireNoStop: noStop}); err != nil {
		t.Fatalf("write the %s claim %s: %v", state, token, err)
	}
}

// seedReturningParent records the started parent spParent waiting on its children with its one
// child closed, so the next pass takes it back (workflow.Engine.ReturnFromChildren), the cap's one
// slot held by another issue so the return's start stays owed, and the parent's implementer live
// and idle. It answers the implementer's token.
func seedReturningParent(t *testing.T, pool *pgxpool.Pool) claim.Token {
	t.Helper()
	seedStarted(t, pool, spFiller, phase.Implementing, nil)
	spWaiting(t, pool, spParent, phase.Implementing, "Continue LEGION-300. Issue: LEGION-300. Phase: implementing.", "a review asked for changes", nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	seedMirrorChild(t, pool, spChild, "done", spParent)
	return putWorkerClaim(t, pool, spParent, spParent, claim.RoleImplementer, 1, supervise.StateIdle, "")
}

// The wait on an issue's open children retires its worker with no stop mark
// (supervise.Claim.RetireNoStop, the store's upsertClaim), so the stop rule ends no start of that
// worker the issue owes, whichever of the two was written first, while an operator's stop still
// ends such a start. Every claim write here is the store's own.
//
// The negative controls are the wait's retirement taking a mark (the start written first is then
// ended), the stop of a claim the wait retired stamping none (the return's start then survives the
// stop), and the stop rule exempting the return's start (the stop of a live claim then loses).
func TestTheWaitsRetirementIsNoStop(t *testing.T) {
	t.Parallel()
	t.Run("the wait retires the claim, then the return writes its start", func(t *testing.T) {
		pool := migratedPool(t)
		admission, st := quiet(t, 1), claimStore(t, pool)
		token := seedReturningParent(t, pool)
		writeWorkerClaim(t, st, spParent, spParent, token, claim.RoleImplementer, supervise.StateRetired, true)

		spPass(t, pool, admission)
		spPass(t, pool, admission)

		assertOwedAfterThePass(t, pool, owedRepairRow{key: spParent, kept: true,
			why: "the return's start is the next start of the worker the wait retired, which no stop ended"})
	})
	t.Run("the return writes its start, then the wait retires the claim", func(t *testing.T) {
		pool := migratedPool(t)
		admission, st := quiet(t, 1), claimStore(t, pool)
		token := seedReturningParent(t, pool)
		spPass(t, pool, admission)
		if owed := owedStarts(t, pool, spParent); len(owed) != 1 {
			t.Fatalf("the starts %s owes after the return = %+v, want the return's one", spParent, owed)
		}
		writeWorkerClaim(t, st, spParent, spParent, token, claim.RoleImplementer, supervise.StateRetired, true)

		spPass(t, pool, admission)

		assertOwedAfterThePass(t, pool, owedRepairRow{key: spParent, kept: true,
			why: "the wait's retirement after the return's start was written is no stop, so the start still reaches the worker"})
	})
	t.Run("another start of the claim, written before the wait retires it", func(t *testing.T) {
		pool := migratedPool(t)
		st := claimStore(t, pool)
		capFiller(t, pool, "LEGION-900", "LEGION-901")
		row := owedRepairRow{root: "LEGION-910", key: "LEGION-911", stands: phase.Implementing, state: supervise.StateIdle, kept: true,
			why: "a start the issue owes from before the wait's retirement still reaches the worker, since that retirement is no stop"}
		seedOwedRepairRow(t, pool, row)
		project, err := claim.ProjectToken(testProject)
		if err != nil {
			t.Fatal(err)
		}
		token, err := claim.NewToken(project, row.key, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		writeWorkerClaim(t, st, row.root, row.key, token, claim.RoleImplementer, supervise.StateRetired, true)

		tick(t, pool, quiet(t, 1), "tick")

		assertOwedAfterThePass(t, pool, row)
	})
	t.Run("an operator's stop after the wait's retirement ends the return's start", func(t *testing.T) {
		pool := migratedPool(t)
		admission, st := quiet(t, 1), claimStore(t, pool)
		token := seedReturningParent(t, pool)
		spPass(t, pool, admission)
		writeWorkerClaim(t, st, spParent, spParent, token, claim.RoleImplementer, supervise.StateRetired, true)
		if stamped, err := st.StampStop(context.Background(), token); err != nil || !stamped {
			t.Fatalf("the stop of the retired %s stamped %t, %v; want it stamped: the wait's retirement left no mark", token, stamped, err)
		}

		spPass(t, pool, admission)

		assertOwedAfterThePass(t, pool, owedRepairRow{key: spParent,
			why: "the operator stopped the worker after the return's start was written, and the stop wins"})
	})
	t.Run("an operator's stop of the live claim after the return's start ends it", func(t *testing.T) {
		pool := migratedPool(t)
		admission, st := quiet(t, 1), claimStore(t, pool)
		token := seedReturningParent(t, pool)
		spPass(t, pool, admission)
		writeWorkerClaim(t, st, spParent, spParent, token, claim.RoleImplementer, supervise.StateRetired, false)

		spPass(t, pool, admission)

		assertOwedAfterThePass(t, pool, owedRepairRow{key: spParent,
			why: "the operator stopped the worker after the return's start was written, and the stop wins over the return as over any start"})
	})
	t.Run("a stop after the wait's retirement and a start that brought the claim back is a stop", func(t *testing.T) {
		pool := migratedPool(t)
		admission, st := quiet(t, 1), claimStore(t, pool)
		token := seedReturningParent(t, pool)
		writeWorkerClaim(t, st, spParent, spParent, token, claim.RoleImplementer, supervise.StateRetired, true)
		writeWorkerClaim(t, st, spParent, spParent, token, claim.RoleImplementer, supervise.StateIdle, false)
		spPass(t, pool, admission)
		writeWorkerClaim(t, st, spParent, spParent, token, claim.RoleImplementer, supervise.StateRetired, false)

		spPass(t, pool, admission)

		assertOwedAfterThePass(t, pool, owedRepairRow{key: spParent,
			why: "the claim left the wait's retirement, so its next retirement is a stop with a mark of its own"})
	})
}
