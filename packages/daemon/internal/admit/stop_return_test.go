package admit

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// srMove is Dispatch's event of key moving to status at sequence seq, a person's.
func srMove(key, status string, seq int64) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status,
		Title: key, Rank: key, HandedOver: true}
}

// srMoveUnder is srMove of key standing under parent ("" for none), carrying the legion label
// where labelled says so.
func srMoveUnder(key, parent, status string, seq int64, labelled bool) intake.DispatchIssue {
	move := srMove(key, status, seq)
	move.Parent, move.HandedOver = parent, labelled
	return move
}

// mergedGateHolder is the record of key under parent ("" for a root), done at generation 1 after
// its run stood in its phases, holding its own gate and carrying the legion label where labelled
// says so: under a parent, an issue that ran as a root before it got that parent.
func mergedGateHolder(key, parent string, labelled bool) record.Issue {
	issue := chainRecord(key, parent, phase.Done, "done")
	issue.HandedOver, issue.LastDispatchSeq, issue.HoldsGate, issue.TakenBack = labelled, 1, true, true
	return issue
}

// An issue Dispatch shows out of Legion's work stops where it stands and, moved back into work,
// returns to the phase it stood in at a new phase entry (R20 of dispatch://INFRA-3320, decision 9
// of dispatch://INFRA-4730): the same generation, the same sessions, the phase's worker started at
// the next entry with the phase's resume task, among the work that came back, and every other claim
// that has run started again in its own session. A parent in awaiting_children keeps the start it
// holds through the stop and the return, and starts no worker on its return (R13); nor does the
// return of an issue above a waiting parent start any role of that parent (R11).
func TestAnIssueBackInWorkResumesItsPhaseAtANewEntry(t *testing.T) {
	t.Run("an issue in implementing", func(t *testing.T) {
		const key = "LEGION-500"
		pool := migratedPool(t)
		admission := quiet(t, 2)
		spSeedParent(t, pool, key, phase.Implementing, true, func(issue *record.Issue) { issue.LastDispatchSeq = 1 })
		raised := fixedNow.Add(-time.Hour)
		spSeedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implementer", Entry: 3,
			EntryTask: "Continue " + key + ".", EntryRaisedAt: raised})
		putWorkerClaim(t, pool, key, key, claim.RoleImplementer, 1, supervise.StateIdle, "")
		putWorkerClaim(t, pool, key, key, claim.RoleArchitect, 1, supervise.StateIdle, "")

		apply(t, pool, admission, "to-backlog", srMove(key, "backlog", 2), admission.engine)

		stopped := issue(t, pool, key)
		if stopped.Phase != phase.Implementing || stopped.Generation != 1 || stopped.Status != "backlog" {
			t.Fatalf("the stopped issue = %#v, want it in implementing at generation 1, backlog", stopped)
		}
		if holdsSlot(t, pool, key) {
			t.Fatalf("the stopped issue still holds its slot")
		}
		if suspended := superviseOps(t, pool, key, "suspend"); suspended < 2 {
			t.Fatalf("the stop queued %d suspends, want one for each claim that has run", suspended)
		}
		startsBefore := len(pwWorkerStarts(t, pool, key))

		apply(t, pool, admission, "back-to-todo", srMove(key, "todo", 3), admission.engine)

		back := issue(t, pool, key)
		if back.Phase != phase.Implementing || back.Generation != 1 {
			t.Fatalf("the returned issue = %#v, want it back in implementing at generation 1", back)
		}
		if row := spPhaseRow(t, pool, key, claim.RoleImplementer); row.Entry != 4 {
			t.Fatalf("the implementer's entry after the return = %d, want 4: the return raises the phase's entry", row.Entry)
		}
		starts := pwWorkerStarts(t, pool, key)
		if len(starts) != startsBefore+1 || starts[len(starts)-1].role != claim.RoleImplementer {
			t.Fatalf("the worker starts after the return = %+v, want one more, the implementer's", starts)
		}
		// The start carries the task of the new entry, which names the return, and is no resume of
		// a task the claim holds (record.SuperviseRequest.ResumeTask): the entry the stop ended is
		// refused where it commits, so the claim is handed this entry's work.
		start := pnWorkerStart(t, pool, key, claim.RoleImplementer)
		if start.Entry != 4 || start.Generation != 1 || start.Phase != phase.Implementing || start.ResumeTask ||
			!strings.Contains(start.Task, "came back into Legion's work after a stop") {
			t.Fatalf("the implementer's start = %+v, want entry 4 of generation 1 in implementing on the return's task", start)
		}
		// The architect's claim comes back by a plain start of the phase the issue stands in, with
		// no task (workflow's reviveClaims), which the effects reader passes over, so the row is
		// counted where it stands.
		var revived int
		if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start' and payload->>'role' = 'architect'`, key).Scan(&revived); err != nil {
			t.Fatal(err)
		}
		if revived != 1 {
			t.Fatalf("the return started %d architect claims, want the architect's session brought back once", revived)
		}
		if !holdsSlot(t, pool, key) {
			t.Fatalf("the returned issue holds no slot, want the one the line gives the work that came back")
		}
	})
	t.Run("a parent in awaiting_children keeps the start it holds", func(t *testing.T) {
		const key = "LEGION-510"
		pool := migratedPool(t)
		admission := quiet(t, 2)
		held := "Continue " + key + ". Issue: " + key + ". Phase: implementing."
		spWaiting(t, pool, key, phase.Implementing, held, "children of "+key+" were open", func(issue *record.Issue) { issue.LastDispatchSeq = 1 })
		seedMirrorChild(t, pool, "LEGION-511", "todo", key)

		apply(t, pool, admission, "to-backlog", srMove(key, "backlog", 2), admission.engine)
		apply(t, pool, admission, "back-to-todo", srMove(key, "todo", 3), admission.engine)

		back := issue(t, pool, key)
		if back.Phase != phase.AwaitingChildren || back.ChildrenWait == nil || back.ChildrenWait.Start != phase.Implementing || back.ChildrenWait.Task != held {
			t.Fatalf("the returned parent = phase %s, held start %+v; want awaiting_children holding the implementing start", back.Phase, back.ChildrenWait)
		}
		if starts := pwWorkerStarts(t, pool, key); len(starts) != 0 {
			t.Fatalf("the returned parent's worker starts = %+v, want none while its child is open", starts)
		}
	})
	t.Run("the return of an issue above a waiting parent starts no role of it", func(t *testing.T) {
		const above, key = "LEGION-530", "LEGION-531"
		pool := migratedPool(t)
		admission := quiet(t, 2)
		spSeedParent(t, pool, above, phase.Implementing, true, func(issue *record.Issue) { issue.LastDispatchSeq = 1 })
		held := "Continue " + key + ". Issue: " + key + ". Phase: implementing."
		spWaiting(t, pool, key, phase.Implementing, held, "children of "+key+" were open", func(issue *record.Issue) {
			issue.Tree, issue.Parent, issue.LastDispatchSeq = above, new(above), 1
		})
		seedMirrorChild(t, pool, "LEGION-532", "todo", key)

		apply(t, pool, admission, "above-to-backlog", srMove(above, "backlog", 2), admission.engine)
		apply(t, pool, admission, "above-back-to-todo", srMove(above, "todo", 3), admission.engine)

		// The issue above came back into work at the phase it stood in; its own open child, the
		// waiting parent, holds its start (R9), which is no part of this case.
		if back := issue(t, pool, above); !record.InLegionsWork(back) || back.Generation != 1 {
			t.Fatalf("the issue above after its return = phase %s, status %s, generation %d; want it back in Legion's work at generation 1: the case's premise",
				back.Phase, back.Status, back.Generation)
		}
		waiting := issue(t, pool, key)
		if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Task != held {
			t.Fatalf("the waiting parent = phase %s, held start %+v; want awaiting_children holding its start", waiting.Phase, waiting.ChildrenWait)
		}
		if starts := pwWorkerStarts(t, pool, key); len(starts) != 0 {
			t.Fatalf("the waiting parent's worker starts after the return above it = %+v, want none while its child is open", starts)
		}
	})
}

// A root stopped with the issues under it and brought back with them marks none of them as holding
// a gate of its own (R15 of dispatch://INFRA-3320): none ran as a root, and a pass marks no issue out
// of Legion's work (readPass), though nothing above it is in work while the root is stopped. R24
// makes include_children the only stop of a root with a child at work, and Dispatch writes its
// backlog deepest first and its todo highest first, each an event that runs a pass. Back in work in
// the phase it stood in, each member's gate root is the root again, and the merge of the root's
// child waits for the root's design gate, which stands open, not for a gate of its own that no
// architect designed (classify.MergeHold, over the rows the daemon's merger reads: those of the
// issue's tree on the Dispatch chain, record.Chains.StateTree).
func TestAStopAndReturnOfARootMarksNoIssueUnderItAsHoldingItsOwnGate(t *testing.T) {
	rig := seedOwnerTree(t, nil)
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	members := []string{ownerChild, ownerGrandchild, ownerSibling, ownerNephew}
	stood := make(map[string]phase.Phase, len(members))
	for _, key := range members {
		stood[key] = issue(t, rig.pool, key).Phase
	}
	for _, key := range []string{ownerGrandchild, ownerNephew, ownerChild, ownerSibling, ownerRoot} {
		rig.write(key, "backlog", "")
	}
	for _, key := range []string{ownerRoot, ownerChild, ownerSibling, ownerGrandchild, ownerNephew} {
		rig.write(key, "todo", "")
	}

	var child record.Issue
	for _, key := range members {
		back := issue(t, rig.pool, key)
		if !record.InLegionsWork(back) || back.Phase != stood[key] {
			t.Fatalf("%s after the return = phase %s, status %s, want it back at work in %s, where it stood: the case's premise",
				key, back.Phase, back.Status, stood[key])
		}
		if back.HoldsGate {
			t.Errorf("%s after the stop and return of %s holds its own gate, want no mark: it never ran as a root", key, ownerRoot)
		}
		if key == ownerChild {
			child = back
		}
	}
	inTx(t, rig.pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		chains, err := record.ReadChainsOf(ctx, tx, records, testProject, []string{ownerChild, ownerGrandchild})
		if err != nil {
			t.Fatalf("read the chains of %s and %s: %v", ownerChild, ownerGrandchild, err)
		}
		for _, key := range []string{ownerChild, ownerGrandchild} {
			if chains.HoldsOwnGate(key) || chains.GateRoot(key) != ownerRoot {
				t.Errorf("%s holds its own gate %t under gate root %q, want no gate of its own under %s", key, chains.HoldsOwnGate(key), chains.GateRoot(key), ownerRoot)
			}
		}
		root := chains.StateTree(ownerChild)
		rows, err := records.GatesOf(ctx, tx, root)
		if err != nil {
			t.Fatalf("read the gate of %s: %v", root, err)
		}
		if step, _, held := classify.MergeHold(rig.engine.GatedSteps(), rows, root == ownerChild && chains.HoldsOwnGate(ownerChild), child); held {
			t.Errorf("the merge of %s is held on step %q of %s's gate, want it held on no step: %s's gate stands open", ownerChild, step, root, ownerRoot)
		}
	})
}

// A merged issue the daemon closed opens a new run when a person reopens it into work (decision 8
// of dispatch://INFRA-4730, gap F16): its generation goes up by one from the first phase, and the
// facts of the run that ended are cleared. A move of an issue the daemon closed from another status
// than done into work, such as R25's fix moving an issue from the backlog to in_progress, opens
// nothing, and a reopen of a closed issue whose pull request did not merge opens nothing either.
// The issue stands at its third run and its pull request at the fortieth CI settlement, as a real
// one does: the pull request's Generation counts settlements, not runs, so nothing may read it as
// the run's.
func TestAMergeClosedIssueReopenedOpensANewRun(t *testing.T) {
	seed := func(t *testing.T, status string, merged bool) (*Admission, func() record.Issue) {
		t.Helper()
		const key = "LEGION-520"
		pool := migratedPool(t)
		admission := quiet(t, 2)
		putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
			Title: key, Tree: key, Phase: phase.Done, Generation: 3, Status: status, DispatchStatus: status, Rank: key, HandedOver: true,
			LastDispatchSeq: 1, HoldsGate: true, TakenBack: true})
		state := record.PullRequestClosed
		if merged {
			state = record.PullRequestMerged
		}
		inTx(t, pool, func(tx pgx.Tx) {
			pr := record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, HeadSHA: "head-42",
				Generation: 40, State: state, Base: "main", Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
			if err := record.NewStore().PutPullRequest(context.Background(), tx, pr); err != nil {
				t.Fatalf("record the pull request of %s: %v", key, err)
			}
		})
		apply(t, pool, admission, "reopened", srMove(key, "in_progress", 2), admission.engine)
		return admission, func() record.Issue { return issue(t, pool, key) }
	}
	t.Run("reopened from done with its pull request merged", func(t *testing.T) {
		_, got := seed(t, "done", true)
		again := got()
		if again.Generation != 4 || again.Phase != phase.Admitted || again.TakenBack {
			t.Fatalf("the reopened issue = %#v, want a new run: generation 4 at admitted with its run's mark cleared", again)
		}
	})
	t.Run("moved from the backlog into work", func(t *testing.T) {
		_, got := seed(t, "backlog", true)
		if again := got(); again.Generation != 3 || again.Phase != phase.Done {
			t.Fatalf("the issue moved from the backlog = %#v, want it left at phase done at generation 3", again)
		}
	})
	t.Run("reopened from done with its pull request not merged", func(t *testing.T) {
		_, got := seed(t, "done", false)
		if again := got(); again.Generation != 3 || again.Phase != phase.Done {
			t.Fatalf("the reopened issue = %#v, want it left at phase done at generation 3", again)
		}
	})
}

// A merged gate holder under a parent at work that a person reopens straight to todo opens its new
// run (decision 8 of dispatch://INFRA-4730), which starts as a root's does
// (record.Chains.StartsAsRoot): the todo queues it, and its promotion starts its own architect at
// the new generation to design its gate again. It stands under a parent at work, so it starts so
// with the label and without it (R19 of dispatch://INFRA-3320: "a label on it changes nothing").
func TestAMergeClosedGateHolderUnderAParentReopenedToTodoStartsItsArchitect(t *testing.T) {
	const parent, key = "LEGION-550", "LEGION-551"
	for _, tc := range []struct {
		name     string
		labelled bool
	}{{"with the label", true}, {"without the label", false}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			seedRunning(t, pool, parent, "")
			putIssue(t, pool, mergedGateHolder(key, parent, tc.labelled))
			pwPullRequest(t, pool, key, record.PullRequestMerged)

			apply(t, pool, admission, "reopened", srMoveUnder(key, parent, "todo", 2, tc.labelled), admission.engine)

			if got := issue(t, pool, key); got.Generation != 2 || got.Phase != phase.Admitted {
				t.Fatalf("the reopened %s = generation %d in %s, want its new run, generation 2 at admitted", key, got.Generation, got.Phase)
			}
			if starts := roleStarts(t, pool, key, claim.RoleArchitect); len(starts) != 1 || starts[0].Generation != 2 || !holdsSlot(t, pool, key) {
				t.Fatalf("architect starts of %s = %+v (slot %t), want its promotion's one at generation 2 on a slot of its own",
					key, starts, holdsSlot(t, pool, key))
			}
		})
	}
}

// A root whose merge closed it, reopened by a person straight to in_progress rather than to todo,
// opens its new run (R20 of dispatch://INFRA-3320) and waits for a person's todo, since a root's
// run starts only on the handover a todo makes (R19): the state lists it in admission.held as
// awaiting_todo, held by no issue and in neither active nor waiting (R21), and no architect of it
// starts. The person's todo then queues the run, and its promotion starts the root's architect at
// the new generation with the new run's task, and the root stands in active. A gate holder under a
// parent at work does the same without the label: under a parent at work the todo alone hands it
// over (R19: "a label on it changes nothing").
func TestAMergeClosedRootReopenedPastTodoWaitsForAPersonsTodo(t *testing.T) {
	for _, tc := range []struct {
		name, key, parent string
		labelled          bool
	}{
		{name: "a root", key: "LEGION-540", labelled: true},
		{name: "a gate holder under a parent at work, without the label", key: "LEGION-542", parent: "LEGION-541"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := tc.key
			pool := migratedPool(t)
			admission := quiet(t, 2)
			if tc.parent != "" {
				seedRunning(t, pool, tc.parent, "")
			}
			putIssue(t, pool, mergedGateHolder(key, tc.parent, tc.labelled))
			pwPullRequest(t, pool, key, record.PullRequestMerged)

			apply(t, pool, admission, "reopened", srMoveUnder(key, tc.parent, "in_progress", 2, tc.labelled), admission.engine)

			if got := issue(t, pool, key); got.Generation != 2 || got.Phase != phase.Admitted || got.Status != "in_progress" {
				t.Fatalf("the reopened %s = %#v, want a new run at generation 2, admitted at in_progress", key, got)
			}
			if starts := architectStarts(t, pool, key); starts != 0 {
				t.Fatalf("the reopen started %d architects of %s, want none before a person's todo", starts, key)
			}
			state := pnState(t, pool, admission)
			pnInNeitherList(t, state, key)
			if row, listed := pnHeldRow(state, key); !listed || row.Reason != record.HeldAwaitingTodo || row.HeldBy != nil {
				t.Fatalf("admission.held names %s as %+v (listed %t), want awaiting_todo held by no issue", key, row, listed)
			}

			apply(t, pool, admission, "person-todo", srMoveUnder(key, tc.parent, "todo", 3, tc.labelled), admission.engine)

			starts := roleStarts(t, pool, key, claim.RoleArchitect)
			if want := architectStart(t, pool, admission, key, ""); len(starts) != 1 || starts[0].Generation != 2 || starts[0].Task != want {
				t.Fatalf("architect starts of %s = %+v, want one at generation 2 whose task is the new run's %q", key, starts, want)
			}
			state = pnState(t, pool, admission)
			if row, listed := pnHeldRow(state, key); listed || !slices.Contains(state.Admission.Active, key) {
				t.Fatalf("after the todo admission.active = %v and %s's held row = %+v (listed %t), want it in active and in no held row",
					state.Admission.Active, key, row, listed)
			}
		})
	}
}

// An issue the release before left at phase done when it moved out of the workflow returns only on
// todo (decision 8 of dispatch://INFRA-4730): a move into any other status in work, R25's fix among
// them, leaves it out of Legion's work, and a todo opens a new run of it, which a handover queues
// and promotes as any root's first start.
func TestAnIssueTheOldReleaseLeftAtDoneReturnsOnlyOnTodo(t *testing.T) {
	const key = "LEGION-530"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: key, Tree: key, Phase: phase.Done, Generation: 3, Status: "backlog", DispatchStatus: "backlog", Rank: key, HandedOver: true,
		LastDispatchSeq: 1, HoldsGate: true})

	apply(t, pool, admission, "fix-in-progress", srMove(key, "in_progress", 2), admission.engine)

	if got := issue(t, pool, key); got.Generation != 3 || got.Phase != phase.Done || record.InLegionsWork(got) {
		t.Fatalf("the issue moved into in_progress = %#v, want it left at phase done, out of Legion's work", got)
	}
	if starts := startsOf(t, pool, key); len(starts) != 0 {
		t.Fatalf("starts of %s = %+v, want none", key, starts)
	}

	apply(t, pool, admission, "person-todo", srMove(key, "todo", 3), admission.engine)

	got := issue(t, pool, key)
	if got.Generation != 4 || got.Phase != phase.Admitted || got.Status != "in_progress" {
		t.Fatalf("the issue set to todo = %#v, want a new run at generation 4, admitted and promoted", got)
	}
	if starts := architectStarts(t, pool, key); starts != 1 {
		t.Fatalf("the new run started %d architects, want its promotion's one", starts)
	}
}
