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
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		// An admission pass runs under the project barrier held exclusive, as the daemon's does.
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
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

// spRetired is every task retirement queued for key (a `retire_task` supervise row), in outbox
// order.
func spRetired(t *testing.T, pool *pgxpool.Pool, key string) []record.SuperviseRequest {
	t.Helper()
	var retired []record.SuperviseRequest
	for _, request := range pwPayloads[record.SuperviseRequest](t, pool, key) {
		if request.Op == "retire_task" {
			retired = append(retired, request)
		}
	}
	return retired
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

// The admission pass moves a started parent an open Dispatch child holds into awaiting_children in
// the three cases no transition meets (dispatch://INFRA-3320 R9): a parent in accepting, one whose
// start is written and not delivered, and one whose worker is in the middle of its phase. Each
// move goes through the engine's one move, so the parent shows in_progress and carries the moment
// of the wait, its architect is told once, and no children-first notice is sent, since a started
// parent's children are no children-first wait.
func TestTheAdmissionPassStopsAStartedParentAnOpenChildHolds(t *testing.T) {
	t.Parallel()
	t.Run("a parent in accepting holds accepting", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		spSeedParent(t, pool, spParent, phase.Accepting, false, nil)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		got := issue(t, pool, spParent)
		wait := got.ChildrenWait
		if got.Phase != phase.AwaitingChildren || wait == nil || wait.Start != phase.Accepting || !wait.Since.Equal(fixedNow) {
			t.Fatalf("the parent = phase %s, held start %+v; want awaiting_children holding accepting since %s", got.Phase, wait, fixedNow)
		}
		if !strings.Contains(wait.Task, "Phase: accepting.") || !strings.Contains(wait.Reason, "the head the step before accepting passed waited in accepting") ||
			!strings.Contains(wait.Reason, spChild+" (todo)") {
			t.Fatalf("the held start = %+v, want accepting's task and a reason naming the wait and %s", wait, spChild)
		}
		if got.Status != "in_progress" || got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(fixedNow) {
			t.Fatalf("the parent = status %s, waited at %v; want in_progress, %s", got.Status, got.ChildrenWaitedAt, fixedNow)
		}
		if told := spNotices(t, pool, spParent); len(told) != 1 || !strings.Contains(told[0].Reason, spChild+" (todo)") {
			t.Fatalf("awaiting-children notices = %+v, want one naming %s", told, spChild)
		}
		if ended := pwPayloads[record.PhaseEnded](t, pool, spParent); len(ended) != 0 {
			t.Fatalf("phase-ended messages = %+v, want none: no worker runs in accepting", ended)
		}
		if retired := spRetired(t, pool, spParent); len(retired) != 0 {
			t.Fatalf("task retirements = %+v, want none: no worker's phase stopped", retired)
		}
		if told := childrenFirstNotices(t, pool, spParent); len(told) != 0 {
			t.Fatalf("children-first notices = %+v, want none for a started parent", told)
		}
	})

	t.Run("a parent whose start is written and not delivered holds that start", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		const retried = "Continue LEGION-300. Issue: LEGION-300. Phase: testing. Reason: retry held phase."
		spSeedParent(t, pool, spParent, phase.Testing, false, nil)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
		// The retry of a held testing whose worker's start waits for the slot the parent no
		// longer holds: the retry writes its own task on the tester's run as the task the tester
		// was given for entry 2 in generation 1 (workflow's restart, record.Store.GiveRunTask), and
		// its start carries it.
		spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleTester, Claim: "tester"})
		seedEntryRun(t, pool, spParent, claim.RoleTester, record.RunEntry{Entry: 2,
			Task: "Continue LEGION-300. Issue: LEGION-300. Phase: testing.", Given: retried}, fixedNow.Add(-time.Hour))
		inTx(t, pool, func(tx pgx.Tx) {
			if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), spParent, record.SuperviseRequest{Op: "start",
				Tree: spParent, Role: claim.RoleTester, Task: retried, Generation: 1, Phase: phase.Testing, Entry: 2, ResendEntry: true}, fixedNow); err != nil {
				t.Fatalf("owe the tester's start: %v", err)
			}
		})
		seedMirrorChild(t, pool, spChild, "backlog", spParent)

		spPass(t, pool, admission)

		got := issue(t, pool, spParent)
		if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != phase.Testing || got.ChildrenWait.Task != retried {
			t.Fatalf("the parent = phase %s, held start %+v; want awaiting_children holding testing with the task the tester's run keeps as given for entry 2", got.Phase,
				got.ChildrenWait)
		}
		if !strings.Contains(got.ChildrenWait.Reason, "its start of testing was written and had not reached the tester") {
			t.Fatalf("the held reason = %q, want it to say the start had not been delivered", got.ChildrenWait.Reason)
		}
		if starts := startsOf(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("starts of %s = %+v, want none: the owed start is finished so it never delivers", spParent, starts)
		}
		if ended := pwPayloads[record.PhaseEnded](t, pool, spParent); len(ended) != 0 {
			t.Fatalf("phase-ended messages = %+v, want none: no worker had the phase", ended)
		}
		if retired := spRetired(t, pool, spParent); len(retired) != 0 {
			t.Fatalf("task retirements = %+v, want none: no worker had the phase", retired)
		}
		if told := spNotices(t, pool, spParent); len(told) != 1 {
			t.Fatalf("awaiting-children notices = %+v, want one", told)
		}
	})

	t.Run("a parent whose worker is mid-phase holds that phase, frees its slot and tells its worker", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		const given = "Continue LEGION-300. Issue: LEGION-300. Phase: implementing. Reason: a review asked for changes."
		spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
		seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer"}, 3, given, fixedNow.Add(-time.Hour))
		seedMirrorChild(t, pool, spChild, "backlog", spParent)

		spPass(t, pool, admission)

		got := issue(t, pool, spParent)
		if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != phase.Implementing || got.ChildrenWait.Task != given {
			t.Fatalf("the parent = phase %s, held start %+v; want awaiting_children holding implementing with the entry's task", got.Phase, got.ChildrenWait)
		}
		ended := pwPayloads[record.PhaseEnded](t, pool, spParent)
		if len(ended) != 1 || ended[0].Role != claim.RoleImplementer || ended[0].From != phase.Implementing ||
			ended[0].To != phase.AwaitingChildren || !strings.Contains(ended[0].Reason, spChild+" (backlog)") ||
			!strings.Contains(ended[0].Reason, "the admission pass stopped the implementer's implementing phase") {
			t.Fatalf("phase-ended messages = %+v, want one to the implementer out of implementing naming %s", ended, spChild)
		}
		// The phase stops at this pass and the slot goes with it: awaiting_children keeps none.
		assertSlots(t, pool, nil)
		if starts := startsOf(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("starts of %s = %+v, want none", spParent, starts)
		}
		// The stopped worker's task of the phase goes with it, bounded by the entry the phase stood
		// on, so the return's own start is never taken.
		retired := spRetired(t, pool, spParent)
		if want := []record.SuperviseRequest{{Op: "retire_task", Tree: spParent, Role: claim.RoleImplementer, Generation: 1,
			Phase: phase.Implementing, Entry: 3}}; !reflect.DeepEqual(retired, want) {
			t.Fatalf("task retirements = %+v, want %+v", retired, want)
		}
		var held []record.HeldIssue
		inTx(t, pool, func(tx pgx.Tx) {
			reading, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
				return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
			})
			if err != nil {
				t.Fatalf("read what is held: %v", err)
			}
			held = reading.held
		})
		want := record.HeldIssue{Issue: spParent, Reason: record.HeldAwaitingChildren, HeldBy: []string{spChild}}
		if !slices.ContainsFunc(held, func(row record.HeldIssue) bool { return reflect.DeepEqual(row, want) }) {
			t.Fatalf("the held list = %+v, want %+v: the held word names the open children", held, want)
		}
	})

	// The worker of the implementer's step is the agent of a key, `…-tester`, whose claim the
	// implementer's open run names on the step: the stopped phase's task retires from that claim,
	// which the retirement names since it is not the implementer's own token. A retirement naming
	// none would reach the implementer's own claim, which holds no task of the phase.
	t.Run("a keyed agent mid-phase has its task retired from its own claim", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		keyed := roleToken(t, spParent, claim.RoleTester)
		spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
		seedEntryRun(t, pool, spParent, claim.RoleImplementer, record.RunEntry{Entry: 3,
			Task: "Continue LEGION-300. Issue: LEGION-300. Phase: implementing."}, fixedNow.Add(-time.Hour))
		tag, err := pool.Exec(t.Context(), `update step_starts set claim = $1
			where issue = $2 and run = 'open' and role = 'implementer'`, string(keyed), spParent)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("name the keyed agent on the implementer's open run: %d rows, %v; want one", tag.RowsAffected(), err)
		}
		seedMirrorChild(t, pool, spChild, "backlog", spParent)

		spPass(t, pool, admission)

		retired := spRetired(t, pool, spParent)
		if want := []record.SuperviseRequest{{Op: "retire_task", Tree: spParent, Role: claim.RoleImplementer, Claim: keyed, Generation: 1,
			Phase: phase.Implementing, Entry: 3}}; !reflect.DeepEqual(retired, want) {
			t.Fatalf("task retirements = %+v, want %+v: the retirement names the claim that works the step", retired, want)
		}
	})
}

// A started parent the pass may not move stays where it stands, an open child or not: a parent
// whose pull request has merged, a queued root whose tree has still to be opened, one held (its
// release is the retry's to read), and one in retro or merging, past its acceptance.
func TestTheAdmissionPassLeavesTheseParentsWhereTheyStand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		slotted bool
		// queued is a root that waits in the line for its tree to be opened: its record alone,
		// with no tree lifecycle.
		queued bool
		shape  func(*record.Issue)
		pr     record.PullRequestState
	}{
		{name: "a merged pull request", at: phase.Implementing, slotted: true, pr: record.PullRequestMerged},
		{name: "a queued root", at: phase.Implementing, queued: true},
		{name: "held from implementing", at: phase.Held, slotted: true, shape: func(issue *record.Issue) {
			issue.Hold = &record.Hold{From: phase.Implementing}
		}},
		{name: "retro", at: phase.Retro},
		{name: "merging", at: phase.Merging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			// The cap admits nothing, so the pass makes its moves and starts no queued root.
			admission := quiet(t, 0)
			if tc.queued {
				putIssue(t, pool, record.Issue{Key: spParent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: testProject, Title: spParent, Tree: spParent, Phase: tc.at, Generation: 1, Status: "todo", Rank: spParent,
					HandedOver: true, HandedOverFrom: "LEGION-299"})
			} else {
				spSeedParent(t, pool, spParent, tc.at, tc.slotted, tc.shape)
			}
			seedPullRequest(t, pool, spParent, 42, cmp.Or(tc.pr, record.PullRequestOpen))
			seedMirrorChild(t, pool, spChild, "todo", spParent)

			spPass(t, pool, admission)

			if got := issue(t, pool, spParent); got.Phase != tc.at || got.ChildrenWait != nil {
				t.Fatalf("the parent = phase %s, held start %+v; want it left in %s", got.Phase, got.ChildrenWait, tc.at)
			}
			if told := spNotices(t, pool, spParent); len(told) != 0 {
				t.Fatalf("awaiting-children notices = %+v, want none", told)
			}
			if ended := pwPayloads[record.PhaseEnded](t, pool, spParent); len(ended) != 0 {
				t.Fatalf("phase-ended messages = %+v, want none", ended)
			}
		})
	}
}

// A second pass over a parent the first one moved writes nothing again: the held start, the
// architect's notice and the worker's message are each the first pass's alone.
func TestASecondPassOverAMovedParentSendsNothingAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer"}, 3, "implement it", fixedNow.Add(-time.Hour))
	seedMirrorChild(t, pool, spChild, "todo", spParent)

	spPass(t, pool, admission)
	first := issue(t, pool, spParent)
	spPass(t, pool, admission)

	again := issue(t, pool, spParent)
	if again.Phase != phase.AwaitingChildren || !sameHeldStart(again.ChildrenWait, first.ChildrenWait) {
		t.Fatalf("the held start after a second pass = %+v, want the first pass's %+v", again.ChildrenWait, first.ChildrenWait)
	}
	if told := spNotices(t, pool, spParent); len(told) != 1 {
		t.Fatalf("awaiting-children notices = %+v, want still one", told)
	}
	if ended := pwPayloads[record.PhaseEnded](t, pool, spParent); len(ended) != 1 {
		t.Fatalf("phase-ended messages = %+v, want still one", ended)
	}
}

// When no open child is left the pass takes the parent back with nobody acting
// (dispatch://INFRA-3320 R12): a held planning or implementing starts that phase with the task it
// held, and a held testing, reviewing or accepting starts testing with a task that names the held
// start and its reason and, since the parent has a Dispatch child, asks for the round on the head
// merged with its base's tip once (pnBaseMerge). No task asks for a forward merge. The start
// raises a new phase entry, marked a move back's, clears the starting role's handoff, counts no
// pass and no round, and reads no design gate (none is registered here). The permitted parent
// takes its row back above the full ceiling, so its start is claimable in the return's commit.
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
			pwSeedCounts(t, pool, spParent, record.ReturnCounts{Pass: 3})
			seedEntryRun(t, pool, spParent, role, record.RunEntry{Entry: 2, Task: "before the wait"}, waited.Add(-time.Hour))

			spPass(t, pool, admission)

			got := issue(t, pool, spParent)
			if got.Phase != tc.to || got.ChildrenWait != nil || got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waited) || got.Status != workflow.PhaseStatus(tc.to) {
				t.Fatalf("the parent = phase %s, held start %+v, waited at %v, status %s; want %s with no held start, the wait's moment kept, %s",
					got.Phase, got.ChildrenWait, got.ChildrenWaitedAt, got.Status, tc.to, workflow.PhaseStatus(tc.to))
			}
			starts := startsOf(t, pool, spParent)
			if len(starts) != 1 || starts[0].role != role || !starts[0].needsSlot || !starts[0].claimable {
				t.Fatalf("starts of %s = %+v, want one %s start claimable on the continuation's restored row", spParent, starts, role)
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
			if counts := pwCounts(t, pool, spParent); counts.Pass != 3 || len(counts.BackwardMoves) != 0 {
				t.Fatalf("the task's counts after the return = %+v, want pass 3 as it was, no move back counted", counts)
			}
			if entry := spEntry(spLine(t, pool), spParent); entry != nil {
				t.Fatalf("the permitted parent's place in the line = %+v, want none after its immediate return", entry)
			}
			assertRowHolders(t, pool, spParent, spFiller)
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
// reading with the same status keeps the parent released. A mirror reading of the reopen holds the
// parent again before intake applies the reopen's event, and that event restores the child's
// workflow record in the next generation.
//
// Work that never merged runs again as today, but with no proof of a
// merge a todo on the closed child starts nothing until a person confirms that the work never
// merged, which is a person's backlog, then the todo (the workflow's closedHistoryMove and
// RouteRequest). So a person's backlog of the child stands before the reopen, applied as the
// daemon applies an event, mirror first. A child its record holds closed that Dispatch shows in
// backlog is not open (record.ChildOpen), so the backlog holds the parent no more than the close
// did, and each assertion of the parent and of the reopened child reads as it would without it.
func TestARecordedClosedChildReleasesAStartedParentUntilItReopens(t *testing.T) {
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
	spPass(t, pool, admission)

	if got := issue(t, pool, spParent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil ||
		got.ChildrenWait.Start != phase.Implementing || !strings.Contains(got.ChildrenWait.Reason, spChild+" (todo)") {
		t.Fatalf("the parent after the mirror showed its child reopened = phase %s, held start %+v; want awaiting_children holding implementing for %s (todo)",
			got.Phase, got.ChildrenWait, spChild)
	}

	apply(t, pool, admission, "child-reopened", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets",
		Seq: 4, Type: "issue.updated", Status: "todo", Title: spChild, Parent: spParent, Rank: spChild}, admission.engine)

	if got := issue(t, pool, spChild); got.Tree != spParent || got.Generation != closed.Generation+1 ||
		got.Phase != phase.Admitted || got.Status != "todo" || !record.InWorkflow(got) {
		t.Fatalf("the reopened child = tree %s, generation %d, phase %s, status %s; want generation %d admitted at todo in %s's workflow",
			got.Tree, got.Generation, got.Phase, got.Status, closed.Generation+1, spParent)
	}
	if got := issue(t, pool, spParent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil ||
		got.ChildrenWait.Start != phase.Implementing || !strings.Contains(got.ChildrenWait.Reason, spChild+" (todo)") {
		t.Fatalf("the parent after its child reopened = phase %s, held start %+v; want awaiting_children holding implementing for %s (todo)",
			got.Phase, got.ChildrenWait, spChild)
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
// and closed.
func TestAGrandparentComesBackAfterItsChildHasComeBackAndClosed(t *testing.T) {
	t.Parallel()
	const (
		grandparent = "LEGION-370"
		parent      = "LEGION-371"
		grandchild  = "LEGION-372"
	)
	pool := migratedPool(t)
	admission := quiet(t, 3)
	spSeedParent(t, pool, grandparent, phase.Implementing, true, nil)
	putIssue(t, pool, record.Issue{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: parent, Tree: grandparent, Parent: record.ParentOf(grandparent), Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: parent})
	for _, key := range []string{grandparent, parent} {
		seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implementer"}, 1,
			"Continue "+key+". Issue: "+key+". Phase: implementing.", fixedNow.Add(-time.Hour))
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

// A permitted parent returns before work that has never started, without waiting for capacity.
// Its row and next start return above a full ceiling, without changing the original holder.
// Accepting still counts that holder; only its actual end releases its row.
func TestAReturnedParentResumesAboveTheCeilingBeforeWorkThatNeverStarted(t *testing.T) {
	t.Parallel()
	const unstarted = "LEGION-395"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedStarted(t, pool, spFiller, phase.Implementing, nil)
	seedWaiting(t, pool, unstarted, "A")
	spWaiting(t, pool, spParent, phase.Implementing, "Continue LEGION-300. Issue: LEGION-300. Phase: implementing.", "a review asked for changes", nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	seedMirrorChild(t, pool, spChild, "done", spParent)
	original := slots(t, pool)[0]

	spPass(t, pool, admission)

	assertRowHolders(t, pool, spParent, spFiller)
	restored := slots(t, pool)
	if !slices.ContainsFunc(restored, func(slot record.Slot) bool {
		return slot.Issue == original.Issue && slot.Index == original.Index && slot.AdmittedAt.Equal(original.AdmittedAt)
	}) {
		t.Fatalf("slots = %+v, want the original holder's row %+v unchanged", restored, original)
	}
	assertWaiting(t, pool, []string{unstarted})
	unstartedAtCeiling(t, pool, unstarted)
	if starts := startsOf(t, pool, spParent); len(starts) != 1 || !starts[0].needsSlot || !starts[0].claimable {
		t.Fatalf("starts of %s = %+v, want one claimable immediately on its restored row", spParent, starts)
	}

	// Passing review changes no capacity: acceptance is runnable work too.
	moved := issue(t, pool, spFiller)
	moved.Phase, moved.Status = phase.Accepting, "needs_review"
	putIssue(t, pool, moved)
	spPass(t, pool, admission)

	assertSlots(t, pool, restored)
	if starts := startsOf(t, pool, spParent); len(starts) != 1 || !starts[0].claimable {
		t.Fatalf("starts of %s = %+v, want its start still claimable above the ceiling", spParent, starts)
	}
	unstartedAtCeiling(t, pool, unstarted)

	// The filler ends, taking its row with it. The parent's runnable row still fills the
	// ceiling, so the new run remains held rather than taking the parent's permission.
	ended := issue(t, pool, spFiller)
	ended.Phase, ended.Status = phase.Done, "done"
	putIssue(t, pool, ended)
	spPass(t, pool, admission)
	assertRowHolders(t, pool, spParent)
	onItsSlot(t, pool, spParent, claim.RoleImplementer, "the original holder's end does not change the continuation's start")
	unstartedAtCeiling(t, pool, unstarted)
}
