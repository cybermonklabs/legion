package admit

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The started parent most cases here drive, the Dispatch child that holds it, and an issue of
// another tree that holds the cap's one slot where a case needs the cap full.
const (
	spParent = "LEGION-300"
	spChild  = "LEGION-301"
	spFiller = "LEGION-390"
)

// spMergeLine is the line that asks the implementer to end its forward-merge comment with the full
// test round it owes, which no task of a parent carries: the return asks for no forward merge
// (dispatch://INFRA-3320 R12).
const spMergeLine = "`children merged: full test round`"

// spPass runs one admission pass over the stored state in a transaction of its own, which settles
// the runs its moves end and whose commit runs the pass's commit hooks, as the pass every fact runs
// does (intake.ApplyFact).
func spPass(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	spPassBeforeRank(t, pool, admission)
	drainRank(t, pool, admission)
}

func spPassBeforeRank(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), countedFixturePool(pool), func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, _, err := (&operation{Admission: admission}).promote(ctx, tx); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("the admission pass: %v", err)
	}
}

// spSeedParent records key as the root of a running tree standing in at, at the status that
// phase shows, holding an admission slot where slotted, with shape for whatever else the record
// carries.
func spSeedParent(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, slotted bool, shape func(*record.Issue)) {
	t.Helper()
	status := cmp.Or(workflow.PhaseStatus(at), "in_progress")
	if slotted {
		seedStarted(t, pool, key, at, func(issue *record.Issue) {
			issue.Status = status
			if shape != nil {
				shape(issue)
			}
		})
		return
	}
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: key, Tree: key, Phase: at, Generation: 1, Status: status, Rank: key, HandedOver: true}
	if shape != nil {
		shape(&issue)
	}
	putIssue(t, pool, issue)
	seedLifecycle(t, pool, key)
}

// spWaiting records key as the root of a running tree waiting in awaiting_children, holding no
// slot, with the start it held, its task and its reason, and the moment the wait began, as the
// move leaves a parent.
func spWaiting(t *testing.T, pool *pgxpool.Pool, key string, start phase.Phase, task, reason string, shape func(*record.Issue)) time.Time {
	t.Helper()
	waited := fixedNow.Add(-2 * time.Hour)
	spSeedParent(t, pool, key, phase.AwaitingChildren, false, func(issue *record.Issue) {
		issue.ChildrenWait = &record.ChildrenWait{Start: start, Task: task, Reason: reason, Since: waited}
		issue.ChildrenWaitedAt = &waited
		if shape != nil {
			shape(issue)
		}
	})
	return waited
}

// spMirror writes what Dispatch says of key now — its status, its parent and the keys it waits
// on — at sequence seq, which a later write must pass to replace it: seedMirrorChild's row at a
// later sequence, for a test that changes what Dispatch shows.
func spMirror(t *testing.T, pool *pgxpool.Pool, key, status, parent string, seq int64, waits ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		reading := record.DispatchReading{Key: key, Project: testProject, Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry(waits)}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("write the mirror of %s: %v", key, err)
		}
	})
}

// spSeedPhase records one phases row.
func spSeedPhase(t *testing.T, pool *pgxpool.Pool, row record.PhaseRow) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx, row); err != nil {
			t.Fatalf("record the %s's phases row of %s: %v", row.Role, row.Issue, err)
		}
	})
}

// spNotices is every awaiting-children notice queued for key, in outbox order.
func spNotices(t *testing.T, pool *pgxpool.Pool, key string) []record.Notice {
	t.Helper()
	return gateNotices(t, pool, key, workflow.AwaitingChildrenNoticeKind)
}

// spLine is the project's waiting line as the pass judges it (blockers.JudgeLine over the stored
// state), entry by entry, with the kind and the part each stands in.
func spLine(t *testing.T, pool *pgxpool.Pool) []record.LineEntry {
	t.Helper()
	var line []record.LineEntry
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		issues, err := records.LiveIssues(ctx, tx, testProject)
		if err != nil {
			t.Fatalf("list issues: %v", err)
		}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			t.Fatalf("list slots: %v", err)
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, nil)
		if err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		if _, _, line, _, err = blockers.JudgeLine(ctx, tx, records, testProject, issues, slots, facts, nil, fixedNow); err != nil {
			t.Fatalf("judge the waiting line: %v", err)
		}
	})
	return line
}

// spEntry is key's entry of line, nil where it stands in none.
func spEntry(line []record.LineEntry, key string) *record.LineEntry {
	for i := range line {
		if line[i].Issue.Key == key {
			return &line[i]
		}
	}
	return nil
}

// A worker in the middle of its parent's phase keeps working when a Dispatch child of the parent
// opens: the pass moves nothing and keeps the slot. The parent's next start, out of that phase,
// waits for the child, since the parent's plan has one task.
func TestAnOpenChildStopsNoWorkerMidPhaseAndHoldsTheParentsNextStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := pwAdmission(t, 2)
	token := pwMidPhase(t, pool, spParent, phase.Implementing, supervise.StateWorking, "")
	seedMirrorChild(t, pool, spChild, "todo", spParent)

	spPass(t, pool, admission)

	if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
		t.Fatalf("the parent after the pass = phase %s, held start %+v; want implementing, its worker still at work", got.Phase, got.ChildrenWait)
	}
	if told := spNotices(t, pool, spParent); len(told) != 0 {
		t.Fatalf("awaiting-children notices = %+v, want none", told)
	}
	if !holdsSlot(t, pool, spParent) {
		t.Fatalf("%s holds no slot after the pass, want the slot its implementing keeps", spParent)
	}
	if state, _ := pwClaimState(t, pool, token); state != supervise.StateWorking {
		t.Fatalf("the implementer's claim = %s, want working still", state)
	}

	pwApplied(t, pool, admission, "api", "implemented", intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleImplementer,
		Claim: token, Summary: "implemented", Commit: "head-42", HandoffRecord: "implement-1", HandoffVersion: 1})

	pwHeld(t, pool, spParent, phase.Testing, "the implementer completed implementing", spChild+" (todo)")
}

// When no open child is left the pass takes the parent back with nobody acting
// (dispatch://INFRA-3320 R12): a held planning or implementing starts that phase with the task it
// held, and a held testing, reviewing or accepting starts testing with a task that names the held
// start and its reason and, since the parent has a Dispatch child, asks for the round on the head
// merged with its base's tip once (pnBaseMerge). No task asks for a forward merge. The start
// raises a new phase entry, marked a move back's, clears the starting role's handoff, counts no
// pass and no round, and reads no design gate (none is registered here). The parent holds no
// slot, so with the cap full its start waits in the line among the issues whose work came back.
// The seeded wait records no children (record.ChildrenWait.Children), so no task names one.
func TestTheReturnStartsTheHeldPhaseOrTesting(t *testing.T) {
	t.Parallel()
	const reason = "the tester completed testing, while these Dispatch children of LEGION-300 were open: LEGION-301 (todo)"
	for _, tc := range []struct {
		held phase.Phase
		to   phase.Phase
	}{
		{held: phase.Planning, to: phase.Planning},
		{held: phase.Implementing, to: phase.Implementing},
		{held: phase.Testing, to: phase.Testing},
		{held: phase.Reviewing, to: phase.Testing},
		{held: phase.Accepting, to: phase.Testing},
	} {
		t.Run(string(tc.held), func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			seedStarted(t, pool, spFiller, phase.Implementing, nil)
			heldTask := "Continue LEGION-300. Issue: LEGION-300. Phase: " + string(tc.held) + ". Handoff commit: head. Pull request: acme/widgets#42."
			waited := spWaiting(t, pool, spParent, tc.held, heldTask, reason, nil)
			seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
			seedMirrorChild(t, pool, spChild, "done", spParent)
			role := recordtest.LineRole(tc.to)
			spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: role, Claim: "worker", HandoffCommit: "before", Summary: "before"})
			// The counts of returns behind the parent, on its task, where the workflow keeps them for
			// an issue with plan rows (record.Store.ReturnCounts).
			pwSeedCounts(t, pool, spParent, record.ReturnCounts{Pass: 3, Rounds: 1})
			seedEntryRun(t, pool, spParent, role, record.RunEntry{Entry: 2, Task: "before the wait"}, waited.Add(-time.Hour))

			spPass(t, pool, admission)

			got := issue(t, pool, spParent)
			if got.Phase != tc.to || got.ChildrenWait != nil || got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waited) || got.Status != workflow.PhaseStatus(tc.to) {
				t.Fatalf("the parent = phase %s, held start %+v, waited at %v, status %s; want %s with no held start, the wait's moment kept, %s",
					got.Phase, got.ChildrenWait, got.ChildrenWaitedAt, got.Status, tc.to, workflow.PhaseStatus(tc.to))
			}
			starts := startsOf(t, pool, spParent)
			if len(starts) != 1 || starts[0].role != role || !starts[0].needsSlot || starts[0].claimable {
				t.Fatalf("starts of %s = %+v, want one %s start waiting for a slot", spParent, starts, role)
			}
			work := starts[0].task
			pnAsksNoForwardMerge(t, "the "+string(role)+"'s task", work)
			if tc.to != phase.Testing && work != heldTask {
				t.Fatalf("the %s's task = %q, want the held task %q", role, work, heldTask)
			}
			if tc.to == phase.Testing {
				for _, want := range []string{"Phase: testing.", "start of " + string(tc.held), reason} {
					if !strings.Contains(work, want) {
						t.Fatalf("the tester's task = %q, want it to name %q", work, want)
					}
				}
				pnBaseMergeTimes(t, "the tester's task", work, 1)
			}
			row, run := phaseRow(t, pool, spParent, role), entryRun(t, pool, spParent, role)
			if run.Entry.Entry != 3 || run.Entry.Task != work || !run.Entry.MovedBack || run.Entry.From != phase.AwaitingChildren ||
				row.HandoffCommit != "" || row.Summary != "" {
				t.Fatalf("the %s's run = %+v and phases row = %+v, want entry 3 raised on this task and marked a move back out of awaiting_children, the handoff cleared", role, run.Entry, row)
			}
			if counts := pwCounts(t, pool, spParent); counts.Pass != 3 || counts.Rounds != 1 || len(counts.BackwardMoves) != 0 {
				t.Fatalf("the task's counts after the return = %+v, want pass 3 and round 1 as they were, no move back counted", counts)
			}
			entry := spEntry(spLine(t, pool), spParent)
			if entry == nil || entry.Kind != record.LineReturning || entry.Part != record.PartReturned {
				t.Fatalf("the parent's place in the line = %+v, want a returning entry among the issues whose work came back", entry)
			}
			if told := spNotices(t, pool, spParent); len(told) != 0 {
				t.Fatalf("awaiting-children notices = %+v, want none: the return tells no move into the wait", told)
			}
		})
	}
}

// A same-tree child's recorded close ends a started parent's wait even while the mirror still
// shows testing: the daemon's own close changes neither the record's Dispatch status nor its
// sequence. The close is the daemon's at the pass of the last step of a task that does not merge,
// a tester's step, which takes the child from testing to done and needs no merge, so the record
// holds no proof that the child's work merged. The active child is the control. A newer mirror
// reading with the same status keeps the parent released, and the reopen's event restores the
// child's workflow record in the next generation.
//
// Work that never merged runs again as today, but with no proof of a merge a todo on the closed
// child starts nothing until a person confirms that the work never merged, which is a person's
// backlog, then the todo (the workflow's closedHistoryMove and RouteRequest). So a person's backlog
// of the child stands before the reopen, applied as the daemon applies an event, mirror first. A
// child its record holds closed that Dispatch shows in backlog is not open (record.ChildOpen), so
// the backlog holds the parent no more than the close did, and each assertion of the parent and of
// the reopened child reads as it would without it.
func TestARecordedClosedChildReleasesAStartedParent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedStarted(t, pool, spFiller, phase.Implementing, nil)
	const heldTask = "Continue LEGION-300. Issue: LEGION-300. Phase: implementing. Handoff commit: head. Pull request: #42."
	const reason = "the start of implementing waited while LEGION-301 (testing) was open"
	waited := spWaiting(t, pool, spParent, phase.Implementing, heldTask, reason, nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer", Entry: 1,
		EntryTask: heldTask, EntryRaisedAt: waited.Add(-time.Hour)})
	putIssue(t, pool, record.Issue{Key: spChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: spChild, Tree: spParent, Parent: record.ParentOf(spParent), Phase: phase.Testing,
		Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: spChild, LastDispatchSeq: 1})
	seedMirrorChild(t, pool, spChild, "testing", spParent)

	spPass(t, pool, admission)

	if got := issue(t, pool, spParent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil ||
		got.ChildrenWait.Start != phase.Implementing || got.ChildrenWait.Task != heldTask {
		t.Fatalf("the parent while its same-tree child works = phase %s, held start %+v; want awaiting_children holding implementing's task", got.Phase, got.ChildrenWait)
	}
	if got := startsOf(t, pool, spParent); len(got) != 0 {
		t.Fatalf("the parent's starts while its child works = %+v, want none", got)
	}

	closed := issue(t, pool, spChild)
	closed.Phase, closed.Status = phase.Done, "done"
	putIssue(t, pool, closed)
	// The daemon's own close keeps the record's Dispatch status (testing) and sequence (1), and
	// the mirror still shows testing.
	spPass(t, pool, admission)

	if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil ||
		got.Status != "in_progress" || got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waited) {
		t.Fatalf("the parent after its child's recorded close = phase %s, held start %+v, status %s, waited at %v; want implementing, no held start, in_progress and the wait's moment kept",
			got.Phase, got.ChildrenWait, got.Status, got.ChildrenWaitedAt)
	}
	if got := startsOf(t, pool, spParent); len(got) != 1 || got[0].role != claim.RoleImplementer ||
		got[0].task != heldTask || !got[0].needsSlot {
		t.Fatalf("the parent's starts after its child's recorded close = %+v, want implementing's held task waiting for a slot", got)
	}

	// Dispatch moved on with the same status, as a comment moves it.
	spMirror(t, pool, spChild, "testing", spParent, 2)
	spPass(t, pool, admission)

	if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
		t.Fatalf("the parent after a newer mirror reading of the same status = phase %s, held start %+v; want implementing and no held start",
			got.Phase, got.ChildrenWait)
	}
	if got := startsOf(t, pool, spParent); len(got) != 1 || got[0].role != claim.RoleImplementer ||
		got[0].task != heldTask || !got[0].needsSlot {
		t.Fatalf("the parent's starts after a newer mirror reading of the same status = %+v, want implementing's one held task waiting for a slot", got)
	}

	// A person confirms that the closed child's work never merged: their own backlog, which leaves
	// the child closed and the parent released.
	applyMirrored(t, pool, admission, "child-backlog", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets",
		Seq: 3, Type: "issue.updated", Status: "backlog", Title: spChild, Parent: spParent, Rank: spChild, PersonActor: "a-person"}, admission.engine)

	// A read of Dispatch writes the reopen to the mirror before intake applies its event.
	spMirror(t, pool, spChild, "todo", spParent, 4)
	apply(t, pool, admission, "child-reopened", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets",
		Seq: 4, Type: "issue.updated", Status: "todo", Title: spChild, Parent: spParent, Rank: spChild}, admission.engine)

	if got := issue(t, pool, spChild); got.Tree != spParent || got.Generation != closed.Generation+1 ||
		got.Phase != phase.Admitted || got.Status != "todo" || !record.InWorkflow(got) {
		t.Fatalf("the reopened child = tree %s, generation %d, phase %s, status %s; want generation %d admitted at todo in %s's workflow",
			got.Tree, got.Generation, got.Phase, got.Status, closed.Generation+1, spParent)
	}
}

// A parent whose pull request merged during the wait goes back to the very start it held, with
// the task it held and no forward merge. A held testing goes back as testing, its tester started
// on the held task, which as the testing task of a parent ends with the base-merge sentence once,
// and its architect is told nothing of the return. A held accepting goes back as accepting, where
// no worker starts, so its architect is told once, under the wait's own notice kind, that the issue
// waits on its sign_off; the notice that moved the issue into accepting was replaced by the wait's.
func TestAParentWhosePullRequestMergedGoesBackToTheStartItHeld(t *testing.T) {
	t.Parallel()
	t.Run("a held testing starts its tester", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		const heldTask = "Continue LEGION-300. Issue: LEGION-300. Phase: testing. Handoff commit: head. Pull request: acme/widgets#42."
		spWaiting(t, pool, spParent, phase.Testing, heldTask, "the implementer completed implementing", nil)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestMerged)
		seedMirrorChild(t, pool, spChild, "done", spParent)

		spPass(t, pool, admission)

		got := issue(t, pool, spParent)
		if got.Phase != phase.Testing || got.ChildrenWait != nil || got.Status != "testing" {
			t.Fatalf("the parent = phase %s, held start %+v, status %s; want testing as it was held", got.Phase, got.ChildrenWait, got.Status)
		}
		starts := startsOf(t, pool, spParent)
		if len(starts) != 1 || starts[0].role != claim.RoleTester || starts[0].task != heldTask+" "+pnBaseMerge {
			t.Fatalf("starts of %s = %+v, want one tester start on the held task ending with the base-merge sentence once: %q", spParent,
				starts, heldTask+" "+pnBaseMerge)
		}
		if told := spNotices(t, pool, spParent); len(told) != 0 {
			t.Fatalf("awaiting-children notices = %+v, want none: the tester's start is what the return gives", told)
		}
	})

	t.Run("a held accepting tells its architect", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		spWaiting(t, pool, spParent, phase.Accepting, "Continue LEGION-300. Issue: LEGION-300. Phase: accepting. Pull request: acme/widgets#42.",
			"a review approved the head", nil)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestMerged)
		seedMirrorChild(t, pool, spChild, "done", spParent)

		spPass(t, pool, admission)

		got := issue(t, pool, spParent)
		if got.Phase != phase.Accepting || got.ChildrenWait != nil || got.Status != "needs_review" {
			t.Fatalf("the parent = phase %s, held start %+v, status %s; want accepting as it was held", got.Phase, got.ChildrenWait, got.Status)
		}
		if starts := startsOf(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("starts of %s = %+v, want none: no worker starts in accepting", spParent, starts)
		}
		want := record.Notice{Kind: workflow.AwaitingChildrenNoticeKind, Role: claim.RoleArchitect, Phase: phase.AwaitingChildren,
			Reason: "LEGION-300 left awaiting_children: no Dispatch child of it is open now, and its pull request merged during the wait, so it is back in accepting with no forward merge. It waits on your sign_off, as an issue in accepting does."}
		if told := spNotices(t, pool, spParent); len(told) != 1 || !reflect.DeepEqual(told[0], want) {
			t.Fatalf("awaiting-children notices = %+v, want the one %+v", told, want)
		}
	})
}

// A parent a blocked_by link still holds when its children are finished goes back to its start
// all the same, and that start waits as an issue waiting on another issue (#3715's
// record.LineWaitingOnIssue), placed by the moment its wait on the children ended: the start's own
// row is written at the return. Two parents whose waits end in two passes stand in the order the
// waits ended, whatever their keys.
func TestABlockedByLinkHoldsAReturnedParentByTheMomentItsWaitEnded(t *testing.T) {
	t.Parallel()
	const (
		blocker    = "LEGION-900"
		early      = "LEGION-360"
		earlyChild = "LEGION-361"
		late       = "LEGION-350"
		lateChild  = "LEGION-351"
	)
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedMirror(t, pool, blocker, "todo")
	for parent, child := range map[string]string{early: earlyChild, late: lateChild} {
		spWaiting(t, pool, parent, phase.Implementing, "Continue "+parent+". Issue: "+parent+". Phase: implementing.", "a review asked for changes", nil)
		seedMirror(t, pool, parent, "in_progress", blocker)
		seedMirrorChild(t, pool, child, "todo", parent)
	}

	spPass(t, pool, admission)
	for _, key := range []string{early, late} {
		if got := issue(t, pool, key).Phase; got != phase.AwaitingChildren {
			t.Fatalf("%s while its child is open = %s, want awaiting_children", key, got)
		}
	}

	spMirror(t, pool, earlyChild, "done", early, 2)
	spPass(t, pool, admission)
	if entry := spEntry(spLine(t, pool), early); entry == nil || entry.Kind != record.LineWaitingOnIssue || !slices.Equal(entry.Waits, []string{blocker}) {
		t.Fatalf("%s after its return = %+v, want it waiting on %s in the line", early, entry, blocker)
	}

	spMirror(t, pool, lateChild, "done", late, 2)
	spPass(t, pool, admission)

	line := spLine(t, pool)
	var order []string
	for _, entry := range line {
		if entry.Kind != record.LineWaitingOnIssue {
			t.Fatalf("the line = %+v, want every returned parent waiting on %s", line, blocker)
		}
		order = append(order, entry.Issue.Key)
	}
	if want := []string{early, late}; !slices.Equal(order, want) {
		t.Fatalf("the line = %v, want %v: ordered by the moment each wait on the children ended", order, want)
	}
	assertSlots(t, pool, nil)
	for _, key := range []string{early, late} {
		if starts := startsOf(t, pool, key); len(starts) != 1 || starts[0].claimable {
			t.Fatalf("starts of %s = %+v, want one held start that no slot releases while %s is open", key, starts, blocker)
		}
	}
}

// A grandparent waits while its child waits, comes back while its child's children work and
// returns: the child stays open in the workflow until it closes (record.ChildOpen reads a released
// child by its Dispatch status), so the grandparent comes back only after the child has come back
// and closed. Each waits as its own move into awaiting_children leaves it, holding implementing.
func TestAGrandparentComesBackAfterItsChildHasComeBackAndClosed(t *testing.T) {
	t.Parallel()
	const (
		grandparent = "LEGION-370"
		parent      = "LEGION-371"
		grandchild  = "LEGION-372"
	)
	pool := migratedPool(t)
	admission := quiet(t, 3)
	held := func(key, child string) string {
		return "the implementer completed implementing, while these Dispatch children of " + key + " were open: " + child + " (todo)"
	}
	waited := spWaiting(t, pool, grandparent, phase.Implementing, "Continue "+grandparent+". Issue: "+grandparent+". Phase: implementing.",
		held(grandparent, parent), nil)
	putIssue(t, pool, record.Issue{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: parent, Tree: grandparent, Parent: record.ParentOf(grandparent), Phase: phase.AwaitingChildren,
		Generation: 1, Status: "in_progress", Rank: parent,
		ChildrenWait: &record.ChildrenWait{Start: phase.Implementing, Task: "Continue " + parent + ". Issue: " + parent + ". Phase: implementing.",
			Reason: held(parent, grandchild), Since: waited, Children: []string{grandchild}},
		ChildrenWaitedAt: &waited})
	for _, key := range []string{grandparent, parent} {
		seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implementer"}, 1,
			"Continue "+key+". Issue: "+key+". Phase: implementing.", waited.Add(-time.Hour))
	}
	seedMirrorChild(t, pool, parent, "in_progress", grandparent)
	seedMirrorChild(t, pool, grandchild, "todo", parent)

	spPass(t, pool, admission)
	for _, key := range []string{grandparent, parent} {
		if got := issue(t, pool, key).Phase; got != phase.AwaitingChildren {
			t.Fatalf("%s while %s is open = %s, want awaiting_children", key, grandchild, got)
		}
	}

	spMirror(t, pool, grandchild, "done", parent, 2)
	spPass(t, pool, admission)
	if got := issue(t, pool, parent).Phase; got != phase.Implementing {
		t.Fatalf("%s once its child is done = %s, want implementing", parent, got)
	}
	if got := issue(t, pool, grandparent).Phase; got != phase.AwaitingChildren {
		t.Fatalf("%s while %s works after its return = %s, want awaiting_children still", grandparent, parent, got)
	}

	closed := issue(t, pool, parent)
	closed.Phase, closed.Status = phase.Done, "done"
	putIssue(t, pool, closed)
	spMirror(t, pool, parent, "done", grandparent, 2)
	spPass(t, pool, admission)
	if got := issue(t, pool, grandparent).Phase; got != phase.Implementing {
		t.Fatalf("%s once %s closed = %s, want implementing", grandparent, parent, got)
	}
}

// The return takes no slot it does not have: under a full cap the returned parent's start waits
// in the line, among the issues whose work came back and so ahead of a root whose first phase has
// never started, and the first slot that comes free is the parent's.
func TestAReturnedParentWaitsForASlotAheadOfWorkThatNeverStarted(t *testing.T) {
	t.Parallel()
	const unstarted = "LEGION-395"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedStarted(t, pool, spFiller, phase.Implementing, nil)
	seedWaiting(t, pool, unstarted, "A")
	spWaiting(t, pool, spParent, phase.Implementing, "Continue LEGION-300. Issue: LEGION-300. Phase: implementing.", "a review asked for changes", nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	seedMirrorChild(t, pool, spChild, "done", spParent)

	spPass(t, pool, admission)

	assertSlots(t, pool, []record.Slot{{Issue: spFiller, Index: 0, AdmittedAt: fixedNow}})
	if got := waitingLine(t, pool, testProject, nil); !slices.Equal(got, []string{spParent, unstarted}) {
		t.Fatalf("the waiting line = %v, want the returned parent ahead of the root that never started", got)
	}
	if starts := startsOf(t, pool, spParent); len(starts) != 1 || !starts[0].needsSlot || starts[0].claimable {
		t.Fatalf("starts of %s = %+v, want one waiting for a slot", spParent, starts)
	}

	// The filler's work passes its review, so its slot comes free.
	moved := issue(t, pool, spFiller)
	moved.Phase, moved.Status = phase.Accepting, "needs_review"
	putIssue(t, pool, moved)
	spPass(t, pool, admission)

	if got := slots(t, pool); len(got) != 1 || got[0].Issue != spParent {
		t.Fatalf("slots = %+v, want the returned parent's alone", got)
	}
	if starts := startsOf(t, pool, spParent); len(starts) != 1 || !starts[0].claimable {
		t.Fatalf("starts of %s = %+v, want its start released by the slot", spParent, starts)
	}
	if got := issue(t, pool, unstarted); got.Phase != phase.Admitted {
		t.Fatalf("%s = %s, want it still waiting at admitted", unstarted, got.Phase)
	}
}
