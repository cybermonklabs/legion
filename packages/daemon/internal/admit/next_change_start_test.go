package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// changeGeneration is the generation the next change of every fixture here runs at: a check that
// failed after the issue's first generation merged started it (workflow's StartNextChange), which
// raised the issue's own generation to this one.
const changeGeneration = 2

// changeBase is the branch the merge the issue's next change starts from went into (the newest
// merge of the run in the issue's own repository), as that merge records it
// (record.Issue.NextChangeStart.Base). It is not the issue's default branch, so a start that names
// it names that merge's base and not the default branch a start merge without one falls back to
// (workflow's nextChangeStartAt).
const changeBase = "release"

// firstEntryTask is the task the next change's first start handed key's worker, which that start
// wrote on the run it started as the work of the entry it raised and as the task given for that
// entry in the change's generation (record.RunEntry.Task and Given, workflow's enter).
func firstEntryTask(key string) string { return "Take on the next change of " + key + "." }

// laterEntryTask is the task of the second entry of the same role in key's next change, which the
// issue's move back into that role's phase raised after the first entry ran (laterEntry).
func laterEntryTask(key string) string {
	return "Fix what the review of " + key + "'s next change found."
}

// branchStart is where the working copy of key's next change starts (record.StartAt): the issue's
// branch, legion/<KEY>, from changeBase.
func branchStart(key string) record.StartAt {
	return record.StartAt{Bookmark: claim.IssueBranch(key), Base: changeBase}
}

// nextChangeRecord gives key's record the next change it stands on (record.OnNextChange: the next
// change it names is its own generation, changeGeneration), the merge the change starts its branch
// from, the issue's own #41 into changeBase with no head recorded, which the change's start keeps
// on the issue (record.Issue.NextChangeStart, workflow's StartNextChange), and the merge snapshot
// the change follows, the same merge, writes role's phases row, and stands role on seededEntry, the
// entry the change's first start raised, on the run of its step (recordtest.SeedEntry), holding
// that start's task as the work of the entry and as the task given for it, which is what the start
// writes (workflow's enter). The change's start emptied every other run's given task with the rest
// of the generation it cleared (record.Store.ClearChangeGeneration), so no other run holds one.
// token is the claim the row names, "" for none.
func nextChangeRecord(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, token claim.Token) {
	t.Helper()
	recorded := issue(t, pool, key)
	recorded.NextChange, recorded.NextChanges = changeGeneration, 1
	putIssue(t, pool, recorded)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		store := record.NewStore()
		// PutStanding leaves the start merge of a recorded issue as it stands, so the fixture writes it
		// as the change's start does (record.Store.PutNextChangeStart).
		if err := store.PutNextChangeStart(ctx, tx, key, record.Merge{Number: 41, Base: changeBase}); err != nil {
			t.Fatalf("record the merge %s's next change starts from: %v", key, err)
		}
		if written, err := store.PutMergeSnapshot(ctx, tx, key, record.Merge{Number: 41, Base: changeBase, Repo: "acme/widgets"}); err != nil || !written {
			t.Fatalf("record the merge %s's next change follows = %t, %v; want it written", key, written, err)
		}
		if err := store.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Claim: token}); err != nil {
			t.Fatalf("record the %s's phases row of %s: %v", role, key, err)
		}
	})
	seedEntryRun(t, pool, key, role, record.RunEntry{Entry: seededEntry, Task: firstEntryTask(key), Given: firstEntryTask(key)}, fixedNow)
	if got := issue(t, pool, key); !record.OnNextChange(got) || got.Generation != changeGeneration || got.Merge.Base != changeBase ||
		got.NextChangeStart.Base != changeBase || got.BranchStartedGeneration != 0 {
		t.Fatalf("%s stands on next change %d of generation %d with the merge base %q, the start merge base %q and the branch start of generation %d, want its next change %d open from %s with no start at the branch run: the fixture's own premise",
			key, got.NextChange, got.Generation, got.Merge.Base, got.NextChangeStart.Base, got.BranchStartedGeneration, changeGeneration, changeBase)
	}
}

// nextChangeMember records key as the one member of root's tree, standing in stands on the first
// worker entry of its next change (nextChangeRecord), with the claim of the role that works it in
// state. given is the entry the claim was last queued a task of (markGivenEntry), 0 for none: one
// below seededEntry is a claim the change's first start never reached, since the claim was last
// given an entry of the generation before. It answers the claim's token.
func nextChangeMember(t *testing.T, pool *pgxpool.Pool, root, key string, stands phase.Phase, state supervise.ClaimState,
	given int64,
) claim.Token {
	t.Helper()
	seedTreeAndMember(t, pool, root, key, stands, changeGeneration, false)
	role := recordtest.LineRole(stands)
	token := putWorkerClaim(t, pool, root, key, role, changeGeneration, state)
	nextChangeRecord(t, pool, key, role, token)
	if given != 0 {
		markGivenEntry(t, pool, token, given)
	}
	return token
}

// nextChangeParent records key as the root of a running tree, standing in stands on the first
// worker entry of its next change (nextChangeRecord), which raised the root's own generation and
// not its tree's, holding the admission slot that phase keeps where slotted.
func nextChangeParent(t *testing.T, pool *pgxpool.Pool, key string, stands phase.Phase, slotted bool) {
	t.Helper()
	spSeedParent(t, pool, key, stands, slotted, func(issue *record.Issue) {
		issue.Generation, issue.TreeGeneration = changeGeneration, 1
	})
	nextChangeRecord(t, pool, key, recordtest.LineRole(stands), "")
}

// markBranchStarted records the start of key's working copy at its branch as run in generation,
// as the supervisor marks it once the shim has started it (record.Store.MarkBranchStarted).
func markBranchStarted(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().MarkBranchStarted(context.Background(), tx, key, generation); err != nil {
			t.Fatalf("mark the start of %s's working copy at its branch in generation %d: %v", key, generation, err)
		}
	})
	if got := issue(t, pool, key).BranchStartedGeneration; got != generation {
		t.Fatalf("%s's branch start stands at generation %d after the mark, want %d", key, got, generation)
	}
}

// laterEntry stands role of key on the entry after seededEntry, as the issue's move back into
// role's phase raises a second entry of the same role on the run it starts: its work and the task
// given for it are laterEntryTask (workflow's enter).
func laterEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, token claim.Token) {
	t.Helper()
	spSeedPhase(t, pool, record.PhaseRow{Issue: key, Role: role, Claim: token})
	seedEntryRun(t, pool, key, role, record.RunEntry{Entry: seededEntry + 1, Task: laterEntryTask(key), Given: laterEntryTask(key), MovedBack: true}, fixedNow)
}

// taskedStarts is every start row of key's issue that carries a task, oldest first, each as the
// request the outbox holds (record.SuperviseRequest): the row a worker's delivery is made from,
// and so where its working copy starts (record.SuperviseRequest.StartAt).
func taskedStarts(t *testing.T, pool *pgxpool.Pool, key string) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, request := range pwPayloads[record.SuperviseRequest](t, pool, key) {
		if request.Op == "start" && request.Task != "" {
			starts = append(starts, request)
		}
	}
	return starts
}

// endFirstStart takes key's one start row out of the outbox, as the outbox's lane finishes a row
// it has run (record.Store.FinishOutbox): the start has left the outbox, and what it began is the
// claim's.
func endFirstStart(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		var id int64
		if err := tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
			key).Scan(&id); err != nil {
			t.Fatalf("read the one start row of %s: %v", key, err)
		}
		if err := record.NewStore().FinishOutbox(ctx, tx, id, ""); err != nil {
			t.Fatalf("finish the start row %d of %s: %v", id, key, err)
		}
	})
}

// nextChangeRetryRow is one row of the operator's retry of a next change's first worker, stopped
// before the start at the branch ran. Every row is the same fixture — a member on the first worker
// entry of its next change, whose first start, written by the change's own writer, names the
// branch (record.StartAt), with the worker's claim stopped, which keeps it queued, and never given
// that entry — and each row changes the one thing it is about, which why names.
type nextChangeRetryRow struct {
	name string
	// root and key are the tree's root and the member on its next change.
	root, key string
	// waits keeps the change's first start in the outbox, waiting for a slot, when the operator
	// stops the worker; otherwise the start has left the outbox (endFirstStart) and its launch
	// was stopped before its send ran the start at the branch.
	waits bool
	// marked records the start at the branch as run in the change's generation
	// (markBranchStarted).
	marked bool
	// startsAtBranch is whether the retry's start starts the working copy at the branch
	// (branchStart), and nowhere where it is false.
	startsAtBranch bool
	// why is what this row reads, and for a row whose start names no place, the one field it
	// changes.
	why string
}

// An operator's `legion claims stop` of a next change's first worker before its start at the
// branch ran, then an admission pass, then the operator's `legion claims retry`, leaves the
// worker's start naming the issue's branch for its working copy (record.StartAt), as the start the
// stop cost it did.
//
// The stop releases the claim and keeps it queued (supervise's onStop row), and no rule ends a
// waiting start because its worker was stopped, so the stop reaches the change's first start in
// one of two places. Where the start has left the outbox, its launch stopped before its send ran
// the start at the branch, the issue owes no row when the retry comes, and the retry's start is no
// replacement of the first one that could carry its place over (record.Store.EnqueueStart): it is
// a row of its own, which the retry (workflow's restart) built. Built naming no place, it would
// start the worker on whatever working copy it held — the generation that merged — though nothing
// had ever moved that working copy to the branch the merge moved, since the one start that would
// have never ran. Where the start still waits for a slot, the pass leaves it, and the retry's start
// is written in its place and still names the branch.
//
// The marked row is the rule's control. The rule reads the issue's mark of the generation whose
// start at the branch ran (record.Issue.BranchStartedGeneration, workflow's started), and not the
// entry the claim was given or the tasks the other runs were given: so the control is the first
// row's fixture with the mark standing at the change's generation, whose retry names no place. It
// is the case's own fixture but for the one field its why names.
//
// Every row is one pool, one capped slot another tree holds, so the pass promotes none of these
// issues and each start stays in the outbox where this reads it, and one pass, the controller
// tick, between the fixture and the retries.
func TestTheRetryOfANextChangesStoppedFirstWorkerStartsAtTheBranch(t *testing.T) {
	t.Parallel()
	rows := []nextChangeRetryRow{
		{name: "a retry after the first start left the outbox and its launch was stopped", root: "LEGION-910", key: "LEGION-911", startsAtBranch: true,
			why: "the change's first start left the outbox but its start at the branch never ran, so the retry's start is the change's first start to run and must move the working copy to the branch the merge moved"},
		{name: "a retry once the start at the branch ran", root: "LEGION-920", key: "LEGION-921", marked: true,
			why: "this row marks the start at the branch as run in the change's generation alone: the working copy already stands on the branch"},
		{name: "a retry while the first start still waits for a slot", root: "LEGION-930", key: "LEGION-931", waits: true, startsAtBranch: true,
			why: "the change's first start never ran and the retry's start takes its place, so it must still move the working copy to the branch the merge moved"},
	}
	pool := migratedPool(t)
	admission := quiet(t, 1)
	// One slot, taken, so the pass promotes none of these issues: each owes a start and would
	// otherwise take the slot, and its worker's start would leave the outbox.
	capFiller(t, pool, "LEGION-900", "LEGION-901")
	role := recordtest.LineRole(phase.Implementing)
	for _, row := range rows {
		nextChangeMember(t, pool, row.root, row.key, phase.Implementing, supervise.StateQueued, seededEntry-1)
		if row.marked {
			markBranchStarted(t, pool, row.key, changeGeneration)
		}
		// The change's first start, as the gate's opening wrote it (workflow's started): of the
		// entry the role's run stands on, carrying the task given for it, held for the slot, and
		// starting the working copy at the branch.
		place := branchStart(row.key)
		first := record.SuperviseRequest{Op: "start", Tree: row.root, Role: role, Generation: changeGeneration, Phase: phase.Implementing,
			Task: firstEntryTask(row.key), Entry: seededEntry, StartAt: &place}
		inTx(t, pool, func(tx pgx.Tx) {
			if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), row.key, first, fixedNow); err != nil {
				t.Fatalf("owe %s the change's first start through the workflow's own writer: %v", row.key, err)
			}
		})
		if !row.waits {
			endFirstStart(t, pool, row.key)
		}
	}

	tick(t, pool, admission, "tick")

	for _, row := range rows {
		want := 0
		if row.waits {
			want = 1
		}
		if owed := owedStarts(t, pool, row.key); len(owed) != want {
			t.Fatalf("the starts %s owes after the pass = %+v, want %d: the row's own premise", row.key, owed, want)
		}
		retry := intake.RestartPhase{Issue: row.key, Role: role}
		result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "retry-"+row.key, retry, admission.engine, admission)
		if err != nil || result.Refusal != nil {
			t.Fatalf("the operator's retry of %s's %s = %+v, %v; want it applied", row.key, retry.Role, result.Refusal, err)
		}
		settleOwedPasses(t, pool, admission)
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			starts := taskedStarts(t, pool, row.key)
			// The retry's start is the one start of a phase worker that hands the entry its run
			// already stands on, at a person's request (workflow's restart): marked a resend.
			if len(starts) != 1 || !starts[0].ResendEntry ||
				starts[0].Entry != seededEntry || starts[0].Generation != changeGeneration {
				t.Fatalf("the worker starts of %s after the retry = %+v, want the one the retry wrote, a resend of the entry %d its run stands on in generation %d",
					row.key, starts, seededEntry, changeGeneration)
			}
			got := starts[0].StartAt
			if !row.startsAtBranch {
				if got != nil {
					t.Fatalf("the retry's start of %s starts its working copy at %+v, want nowhere: %s", row.key, *got, row.why)
				}
				return
			}
			if want := branchStart(row.key); got == nil || *got != want {
				t.Fatalf("the retry's start of %s starts its working copy at %+v, want %+v: %s", row.key, got, want, row.why)
			}
		})
	}
}

// An admission pass that sends a claim behind its entry the work of the first worker entry of its
// issue's next change starts the worker's working copy at the issue's branch (record.StartAt), as
// the change's first start does.
//
// The claim the fixture holds was last given an entry of the generation before and holds a task of
// it alone, and the issue holds its slot with no start queued, so the pass's repair of a slot
// whose worker has no task sends the role the work of the entry its run stands on (workflow's
// SendOwedEntry). No start at the branch has run in the change's generation, so no start that
// named the branch ever reached the worker, and the working copy it would work on is the
// generation that merged.
func TestTheOwedFirstEntryOfANextChangeStartsAtTheBranch(t *testing.T) {
	t.Parallel()
	const root, key = "LEGION-940", "LEGION-941"
	pool := migratedPool(t)
	token := nextChangeMember(t, pool, root, key, phase.Implementing, supervise.StateQueued, seededEntry-1)
	takeSlot(t, pool, key)
	putWorkerTask(t, pool, token, changeGeneration-1, phase.Implementing, true)
	if starts := taskedStarts(t, pool, key); len(starts) != 0 {
		t.Fatalf("the worker starts of %s before the pass = %+v, want none: the fixture's own premise", key, starts)
	}

	// The cap is the one slot the member holds, so the pass promotes nothing and the start it
	// writes is the repair's own.
	tick(t, pool, quiet(t, 1), "tick")

	starts := taskedStarts(t, pool, key)
	if len(starts) != 1 || starts[0].Task != firstEntryTask(key) || starts[0].Entry != seededEntry {
		t.Fatalf("the worker starts of %s after the pass = %+v, want the one the repair wrote, carrying the work %q of the entry %d its run stands on",
			key, starts, firstEntryTask(key), seededEntry)
	}
	if got, want := starts[0].StartAt, branchStart(key); got == nil || *got != want {
		t.Fatalf("the owed entry's start of %s starts its working copy at %+v, want %+v: no start that names the branch ever reached the claim", key, got, want)
	}
}

// A later entry of the same role in a next change starts its worker on the working copy it holds,
// naming no place (record.StartAt), once the change's start at the branch has run.
//
// The fixture is a walk that has given the implementer alone a task in the change's generation:
// the change's first entry ran — its claim was given that entry and took its task, and the
// supervisor marked the start at the branch as run in the change's generation
// (record.Store.MarkBranchStarted) — and the issue then moved back into implementing, which raised
// a second entry of the same role (laterEntry). The start of that entry, whether an admission
// pass's send of it to the claim behind it (workflow's SendOwedEntry) or the operator's retry
// (workflow's restart), names no place: the working copy already stands on the branch and holds
// the first entry's work. The rule it replaced named the branch here, since no other worker's row
// held a task of the generation and the claim was never given the second entry.
//
// Both rows are one pool and one admission pass, the controller tick: the send's claim is queued
// in a slot its issue holds, so the pass's repair sends it the entry; the retry's claim is queued
// with no slot, as an operator's stop leaves it, so the pass sends it nothing, and the operator's
// retry follows the pass.
func TestALaterEntryOfTheSameRoleStartsNowhereOnceTheBranchStartRan(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		root, key string
		// retried is the operator's retry of the entry; the others are the pass's send of it.
		retried bool
	}{
		{name: "an admission pass's send of the entry", root: "LEGION-950", key: "LEGION-951"},
		{name: "the operator's retry of the entry", root: "LEGION-960", key: "LEGION-961", retried: true},
	}
	pool := migratedPool(t)
	// The cap is the one slot the send's issue holds, so the pass promotes nothing.
	admission := quiet(t, 1)
	role := recordtest.LineRole(phase.Implementing)
	for _, row := range rows {
		token := nextChangeMember(t, pool, row.root, row.key, phase.Implementing, supervise.StateQueued, seededEntry)
		putWorkerTask(t, pool, token, changeGeneration, phase.Implementing, true)
		markBranchStarted(t, pool, row.key, changeGeneration)
		laterEntry(t, pool, row.key, role, token)
		if !row.retried {
			takeSlot(t, pool, row.key)
		}
		if starts := taskedStarts(t, pool, row.key); len(starts) != 0 {
			t.Fatalf("the worker starts of %s before the pass = %+v, want none: the row's own premise", row.key, starts)
		}
	}

	tick(t, pool, admission, "tick")

	for _, row := range rows {
		if !row.retried {
			continue
		}
		retry := intake.RestartPhase{Issue: row.key, Role: role}
		result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "retry-"+row.key, retry, admission.engine, admission)
		if err != nil || result.Refusal != nil {
			t.Fatalf("the operator's retry of %s's %s = %+v, %v; want it applied", row.key, retry.Role, result.Refusal, err)
		}
		settleOwedPasses(t, pool, admission)
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			starts := taskedStarts(t, pool, row.key)
			if len(starts) != 1 || starts[0].Entry != seededEntry+1 || starts[0].Generation != changeGeneration ||
				starts[0].ResendEntry != row.retried {
				t.Fatalf("the worker starts of %s = %+v, want one of the second entry %d in generation %d, a resend %t",
					row.key, starts, seededEntry+1, changeGeneration, row.retried)
			}
			if !row.retried && starts[0].Task != laterEntryTask(row.key) {
				t.Fatalf("the send's start of %s carries %q, want the work %q of the entry its run stands on", row.key, starts[0].Task, laterEntryTask(row.key))
			}
			if got := starts[0].StartAt; got != nil {
				t.Fatalf("the start of %s's second entry starts its working copy at %+v, want nowhere: the start at the branch ran in generation %d",
					row.key, *got, changeGeneration)
			}
		})
	}
}

// The return of a parent on its next change out of awaiting_children (workflow's
// ReturnFromChildren) starts its worker's working copy at the issue's branch (record.StartAt)
// where no start at the branch has run in the change's generation, whichever way the parent came
// to wait. The rule it replaced named the branch at the gate's opening alone, so the return's
// start, a start of its own on an entry of its own, named none, and the worker worked on the
// generation that merged.
//
// Each row is a root on the first worker entry of its next change and a Dispatch child of it,
// filed after the gate opened and open, which takes the parent into awaiting_children in its own
// way:
//   - the admission pass finds the change's first start written and waiting for a slot, and ends
//     it undelivered (workflow's StopForChildren);
//   - the admission pass finds the worker in the middle of its phase, its task queued to its claim
//     and its start at the branch refused by the shim, so no mark stands, and retires that task
//     (StopForChildren's retire_task);
//   - the operator's retry of the stopped worker meets the open child, and the retry holds the
//     phase for it (workflow's retryPhase).
//
// Then the child closes, and the next pass takes the parent back to implementing, whose start it
// writes on the entry after the one the wait stopped.
func TestAReturnFromAwaitingChildrenStartsTheNextChangeAtTheBranch(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-970", "LEGION-971"
	role := recordtest.LineRole(phase.Implementing)
	for _, row := range []struct {
		name string
		// wait takes the parent into awaiting_children, after the fixture wrote it and its open
		// child, and answers the admission pass the case runs under.
		wait func(t *testing.T, pool *pgxpool.Pool) *Admission
	}{
		{name: "the pass ended the change's first start, which waited for a slot", wait: func(t *testing.T, pool *pgxpool.Pool) *Admission {
			// The cap's one slot is another tree's, so the change's first start waits for it.
			admission := quiet(t, 1)
			capFiller(t, pool, "LEGION-980", "LEGION-981")
			nextChangeParent(t, pool, parent, phase.Implementing, false)
			place := branchStart(parent)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), parent, record.SuperviseRequest{Op: "start",
					Tree: parent, Role: role, Generation: changeGeneration, Phase: phase.Implementing, Task: firstEntryTask(parent),
					Entry: seededEntry, StartAt: &place}, fixedNow); err != nil {
					t.Fatalf("owe %s the change's first start through the workflow's own writer: %v", parent, err)
				}
			})
			seedMirrorChild(t, pool, child, "backlog", parent)
			spPass(t, pool, admission)
			return admission
		}},
		{name: "the pass retired a task whose start at the branch the shim refused", wait: func(t *testing.T, pool *pgxpool.Pool) *Admission {
			admission := quiet(t, 1)
			nextChangeParent(t, pool, parent, phase.Implementing, true)
			token := putWorkerClaim(t, pool, parent, parent, role, changeGeneration, supervise.StateIdle)
			markGivenEntry(t, pool, token, seededEntry)
			// The change's first task, queued to the claim and held there, since the shim refused
			// its start at the branch: the owning architect was told, and nothing marked the start.
			if _, err := pool.Exec(context.Background(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at,
				generation, phase, entry, start_at) values ($1, 'outbox:21', $2, $3, $4, $5, $6, $7)`,
				string(token), firstEntryTask(parent), fixedNow, int64(changeGeneration), string(phase.Implementing), int64(seededEntry),
				`{"bookmark": "`+claim.IssueBranch(parent)+`", "base": "`+changeBase+`", "told": true}`); err != nil {
				t.Fatalf("record the task the claim %s holds: %v", token, err)
			}
			seedMirrorChild(t, pool, child, "backlog", parent)
			spPass(t, pool, admission)
			retired := spRetired(t, pool, parent)
			if len(retired) != 1 || retired[0].Role != role || retired[0].Entry != seededEntry || retired[0].Generation != changeGeneration {
				t.Fatalf("task retirements of %s = %+v, want the %s's task of entry %d in generation %d: the row's own premise",
					parent, retired, role, seededEntry, changeGeneration)
			}
			return admission
		}},
		{name: "the operator's retry met the open child", wait: func(t *testing.T, pool *pgxpool.Pool) *Admission {
			admission := quiet(t, 1)
			nextChangeParent(t, pool, parent, phase.Implementing, true)
			token := putWorkerClaim(t, pool, parent, parent, role, changeGeneration, supervise.StateQueued)
			markGivenEntry(t, pool, token, seededEntry-1)
			seedMirrorChild(t, pool, child, "backlog", parent)
			pwApplied(t, pool, admission, "api", "retry", intake.RestartPhase{Issue: parent, Role: role})
			return admission
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := row.wait(t, pool)
			waiting := issue(t, pool, parent)
			if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Implementing {
				t.Fatalf("%s = phase %s, held start %+v; want awaiting_children holding implementing: the row's own premise",
					parent, waiting.Phase, waiting.ChildrenWait)
			}
			if starts := taskedStarts(t, pool, parent); len(starts) != 0 {
				t.Fatalf("the worker starts of %s while it waits = %+v, want none: the row's own premise", parent, starts)
			}

			spMirror(t, pool, child, "done", parent, 2)
			spPass(t, pool, admission)

			if got := issue(t, pool, parent); got.Phase != phase.Implementing || got.ChildrenWait != nil || got.BranchStartedGeneration != 0 {
				t.Fatalf("%s after its child closed = phase %s, held start %+v, branch start of generation %d; want implementing, nothing held, no start at the branch run",
					parent, got.Phase, got.ChildrenWait, got.BranchStartedGeneration)
			}
			starts := taskedStarts(t, pool, parent)
			if len(starts) != 1 || starts[0].Role != role || starts[0].Entry != seededEntry+1 || starts[0].Generation != changeGeneration {
				t.Fatalf("the worker starts of %s after the return = %+v, want the return's own start of the %s, of entry %d in generation %d",
					parent, starts, role, seededEntry+1, changeGeneration)
			}
			if got, want := starts[0].StartAt, branchStart(parent); got == nil || *got != want {
				t.Fatalf("the return's start of %s starts its working copy at %+v, want %+v: no start at the branch has run in generation %d",
					parent, got, want, changeGeneration)
			}
		})
	}
}
