package admit

import (
	"cmp"
	"context"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	spParent = "LEGION-300"
	spChild  = "LEGION-301"
	spFiller = "LEGION-390"
)

const spMergeLine = "`children merged: full test round`"

func spPass(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	spPassBeforeRank(t, pool, admission)
	drainRank(t, pool, admission)
}

func spPassBeforeRank(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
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

func spSeedPhase(t *testing.T, pool *pgxpool.Pool, row record.PhaseRow) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx, row); err != nil {
			t.Fatalf("record the %s's phases row of %s: %v", row.Role, row.Issue, err)
		}
	})
}

func spNotices(t *testing.T, pool *pgxpool.Pool, key string) []record.Notice {
	t.Helper()
	return gateNotices(t, pool, key, workflow.AwaitingChildrenNoticeKind)
}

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

func spEntry(line []record.LineEntry, key string) *record.LineEntry {
	for i := range line {
		if line[i].Issue.Key == key {
			return &line[i]
		}
	}
	return nil
}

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
		assertSlots(t, pool, nil)
		if starts := startsOf(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("starts of %s = %+v, want none", spParent, starts)
		}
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

func TestTheAdmissionPassLeavesTheseParentsWhereTheyStand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		slotted bool
		queued  bool
		shape   func(*record.Issue)
		pr      record.PullRequestState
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
			pwSeedCounts(t, pool, spParent, record.ReturnCounts{Pass: 3})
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
			if counts := pwCounts(t, pool, spParent); counts.Pass != 3 || len(counts.BackwardMoves) != 0 {
				t.Fatalf("the task's counts after the return = %+v, want pass 3 as it was, no move back counted", counts)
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

	applyMirrored(t, pool, admission, "child-backlog", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets",
		Seq: 3, Type: "issue.updated", Status: "backlog", Title: spChild, Parent: spParent, Rank: spChild, PersonActor: "a-person"}, admission.engine)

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

const (
	dnSibling = "LEGION-302"
	dnGiven   = "Continue LEGION-300. Issue: LEGION-300. Phase: implementing. Reason: a review asked for changes."
	dnHeld    = "Continue LEGION-300. Issue: LEGION-300. Phase: implementing. Handoff commit: head. Pull request: #42."
	dnReason  = "the start of implementing waited while LEGION-301 (todo) was open"
)

func dnWorkingParent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer"}, 3, dnGiven, fixedNow.Add(-time.Hour))
}

func dnWaitingParent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedStarted(t, pool, spFiller, phase.Implementing, nil)
	waited := spWaiting(t, pool, spParent, phase.Implementing, dnHeld, dnReason, nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer", Entry: 1,
		EntryTask: dnHeld, EntryRaisedAt: waited.Add(-time.Hour)})
}

func dnClosedMember(t *testing.T, pool *pgxpool.Pool, key string, number int, shape func(*record.Issue)) {
	t.Helper()
	member := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: key, Tree: spParent, Parent: record.ParentOf(spParent), Phase: phase.Done, Generation: 1, Status: "done",
		DispatchStatus: "done", Rank: key, LastDispatchSeq: 1}
	if shape != nil {
		shape(&member)
	}
	putIssue(t, pool, member)
	seedPullRequest(t, pool, key, number, record.PullRequestMerged)
	spMirror(t, pool, key, "done", spParent, member.LastDispatchSeq)
}

func dnNextChange(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	if err := store.TransactScoped(admission.engine.OpenFact(t.Context()), testpg.ForProject(pool), "the next change of "+key, treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			member, err := record.NewStore().Issue(ctx, tx, key)
			if err != nil || member == nil {
				return fmt.Errorf("read %s: %v", key, err)
			}
			started, err := admission.engine.StartNextChange(ctx, tx, *member, nil, workflow.ChangeInPlace(*member))
			if err != nil || started == nil {
				return fmt.Errorf("StartNextChange of %s started %v: %v", key, started, err)
			}
			return admission.engine.SettleFact(ctx, tx)
		}); err != nil {
		t.Fatalf("the next change of %s: %v", key, err)
	}
}

func dnTodoEvent(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, key string, seq int64, actor func(*intake.DispatchIssue)) {
	t.Helper()
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: "todo", Title: key,
		Parent: spParent, Rank: key}
	if actor != nil {
		actor(&fact)
	}
	applyMirrored(t, pool, admission, id, fact, admission.engine)
}

func dnParentWorks(t *testing.T, pool *pgxpool.Pool, when string) {
	t.Helper()
	if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil || got.Status != "in_progress" {
		t.Fatalf("the parent %s = phase %s, status %s, held start %+v; want it working in implementing at in_progress with no children wait",
			when, got.Phase, got.Status, got.ChildrenWait)
	}
	if retired := spRetired(t, pool, spParent); len(retired) != 0 {
		t.Fatalf("task retirements of the parent %s = %+v, want none", when, retired)
	}
	if ended := pwPayloads[record.PhaseEnded](t, pool, spParent); len(ended) != 0 {
		t.Fatalf("phase-ended messages of the parent %s = %+v, want none", when, ended)
	}
	if told := spNotices(t, pool, spParent); len(told) != 0 {
		t.Fatalf("awaiting-children notices of the parent %s = %+v, want none", when, told)
	}
	if !holdsSlot(t, pool, spParent) {
		t.Fatalf("the parent %s holds no slot, want the slot it worked in", when)
	}
}

func dnParentReturned(t *testing.T, pool *pgxpool.Pool, when string) {
	t.Helper()
	if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil || got.Status != "in_progress" {
		t.Fatalf("the waiting parent %s = phase %s, status %s, held start %+v; want it back in implementing at in_progress with no children wait",
			when, got.Phase, got.Status, got.ChildrenWait)
	}
	if got := startsOf(t, pool, spParent); len(got) != 1 || got[0].role != claim.RoleImplementer || got[0].task != dnHeld || !got[0].needsSlot {
		t.Fatalf("the parent's starts %s = %+v, want one start of implementing's held task waiting for a slot", when, got)
	}
	if retired := spRetired(t, pool, spParent); len(retired) != 0 {
		t.Fatalf("task retirements of the parent %s = %+v, want none", when, retired)
	}
	if told := spNotices(t, pool, spParent); len(told) != 0 {
		t.Fatalf("awaiting-children notices of the parent %s = %+v, want none", when, told)
	}
}

func TestADeliveredChildsNextChangeReleasesTheAutomaticChildrenHoldInEitherOrder(t *testing.T) {
	t.Parallel()
	t.Run("the next change applies before the admission pass reaches the working parent", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		dnWorkingParent(t, pool)
		dnClosedMember(t, pool, spChild, 43, nil)
		dnNextChange(t, pool, admission, spChild)
		dnTodoEvent(t, pool, admission, "child-next-change-echo", spChild, 2, func(f *intake.DispatchIssue) { f.DaemonActor = true })
		spPass(t, pool, admission)
		dnParentWorks(t, pool, "after its delivered child entered its next change")
	})

	t.Run("the parent's wait stands before the next change applies", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		dnWaitingParent(t, pool)
		dnClosedMember(t, pool, spChild, 43, nil)
		spMirror(t, pool, spChild, "todo", spParent, 2)
		dnNextChange(t, pool, admission, spChild)
		spPass(t, pool, admission)
		dnParentReturned(t, pool, "after its delivered child entered its next change")
	})

	t.Run("a duplicate of the child's todo event and a repeated reading re-hold nothing and repeat no start", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		dnWaitingParent(t, pool)
		dnClosedMember(t, pool, spChild, 43, nil)
		spMirror(t, pool, spChild, "todo", spParent, 2)
		dnNextChange(t, pool, admission, spChild)
		spPass(t, pool, admission)
		dnParentReturned(t, pool, "after its delivered child entered its next change")

		dnTodoEvent(t, pool, admission, "child-todo-again", spChild, 2, func(f *intake.DispatchIssue) { f.PersonActor = "a-person" })
		spMirror(t, pool, spChild, "todo", spParent, 2)
		spPass(t, pool, admission)
		spPass(t, pool, admission)
		dnParentReturned(t, pool, "after the child's earlier todo came again")
	})

	t.Run("the next change's Dispatch event names no actor", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		dnWorkingParent(t, pool)
		dnClosedMember(t, pool, spChild, 43, nil)
		dnNextChange(t, pool, admission, spChild)
		dnTodoEvent(t, pool, admission, "child-todo-no-actor", spChild, 2, nil)
		spPass(t, pool, admission)
		dnParentWorks(t, pool, "after an actorless event of its delivered child's next change")
	})

	t.Run("a listing shows a todo of a child whose next change ended and closed before the record applies it", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		dnWorkingParent(t, pool)
		dnClosedMember(t, pool, spChild, 43, func(member *record.Issue) {
			member.Generation, member.NextChanges, member.LastDispatchSeq = 2, 1, 5
		})
		spMirror(t, pool, spChild, "todo", spParent, 6)
		spPass(t, pool, admission)
		dnParentWorks(t, pool, "after a listing of its delivered child's later todo")
	})
}

func TestABareDoneChildStillHoldsTheParentThatItsDeliveredSiblingReleases(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	dnWorkingParent(t, pool)
	dnClosedMember(t, pool, spChild, 43, nil)
	dnNextChange(t, pool, admission, spChild)
	dnTodoEvent(t, pool, admission, "child-next-change-echo", spChild, 2, func(f *intake.DispatchIssue) { f.DaemonActor = true })
	dnClosedMember(t, pool, dnSibling, 44, nil)
	spMirror(t, pool, dnSibling, "todo", spParent, 2)

	spPass(t, pool, admission)

	got := issue(t, pool, spParent)
	if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || !slices.Equal(got.ChildrenWait.Children, []string{dnSibling}) ||
		!strings.Contains(got.ChildrenWait.Reason, dnSibling+" (todo)") || strings.Contains(got.ChildrenWait.Reason, spChild) {
		t.Fatalf("the parent = phase %s, held start %+v; want awaiting_children on the bare done %s alone, not on the delivered %s",
			got.Phase, got.ChildrenWait, dnSibling, spChild)
	}
	retired := spRetired(t, pool, spParent)
	if want := []record.SuperviseRequest{{Op: "retire_task", Tree: spParent, Role: claim.RoleImplementer, Generation: 1,
		Phase: phase.Implementing, Entry: 3}}; !reflect.DeepEqual(retired, want) {
		t.Fatalf("task retirements = %+v, want %+v", retired, want)
	}
}

func TestAChildCancelledAfterAPassingAttestationIsNoDeliveryAndHoldsItsParentWhenItReopens(t *testing.T) {
	t.Parallel()
	const ruling = "neither a bare done nor a set of passing attestations proves delivery (the owner's ruling of 2026-12-27 19:58:01Z)"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	dnWorkingParent(t, pool)
	putIssue(t, pool, record.Issue{Key: spChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: spChild, Tree: spParent, Parent: record.ParentOf(spParent), Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: spChild, LastDispatchSeq: 2})
	spMirror(t, pool, spChild, "in_progress", spParent, 2)
	seedOwnersPlan(t, pool, spChild, spParent, 1, record.PlanTask{State: record.TaskPassed})
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		if err := records.SetPassedHead(ctx, tx, spChild, 1, "a", "head-a"); err != nil {
			t.Fatalf("seed the passed head of %s's task: %v", spChild, err)
		}
		if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: spChild, Generation: 1, Task: "a", Attester: "a", Position: 2,
			Entry: 1, Attempt: 1, SourceHead: "head-a", ReadHead: "head-a", Verdict: "pass"}); err != nil {
			t.Fatalf("seed the passing attestation of %s's task: %v", spChild, err)
		}
	})

	applyMirrored(t, pool, admission, "child-cancelled", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets", Seq: 3,
		Type: "issue.closed", Status: record.DoneStatus, Title: spChild, Parent: spParent, Rank: spChild, PersonActor: "a-person",
		StatusChanged: true}, admission.engine)
	if got := issue(t, pool, spChild); got.Phase != phase.Done || got.Status != record.DoneStatus {
		t.Fatalf("%s after a person closed it = phase %s, status %s; want done in phase done: the premise that a cancellation ends where a "+
			"delivery does", spChild, got.Phase, got.Status)
	}
	spPass(t, pool, admission)
	if got := issue(t, pool, spParent); got.Phase != phase.Implementing {
		t.Fatalf("the parent once its child closed = %s, want implementing", got.Phase)
	}

	confirmNeverMerged(t, pool, spChild)
	applyMirrored(t, pool, admission, "child-reopened", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets", Seq: 4,
		Type: "issue.updated", Status: "todo", Title: spChild, Parent: spParent, Rank: spChild, PersonActor: "a-person", StatusChanged: true},
		admission.engine)
	spPass(t, pool, admission)

	if got := issue(t, pool, spChild); got.Generation != 2 || got.NextChange != 0 || got.NextChanges != 0 {
		t.Fatalf("%s reopened after its cancellation = generation %d, next change %d of %d; want generation 2 and no next change: %s",
			spChild, got.Generation, got.NextChange, got.NextChanges, ruling)
	}
	if got := issue(t, pool, spParent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != phase.Implementing {
		t.Fatalf("the parent beside its reopened cancelled child = phase %s, held start %+v; want awaiting_children holding implementing: "+
			"a child that never delivered is a plain open child, and the children-first rule acts on it; %s", got.Phase, got.ChildrenWait, ruling)
	}
}
