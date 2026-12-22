package workflow

// One rule says whether the merge of the head the pull request stands at is owed to a role
// (record.OwedMergeForward): the hold at each start, the completion fence, the landed message and the delivery of
// each row read it, so a worker is held exactly while the merge is owed, and is told to wait only
// if it was held. A merge owed at the head always has its one asked role: a move that ends the ask
// asks the role of the phase it enters where the merge is owed there, and an asked role whose
// claim ended keeps it, the ask sent again at the ready of that role's next launch.

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The plan `implementer reviewer planner`: a daemon before this one asked the implementer in
// reviewing (legacyRoundAsk), and a later read finds the head mergeable, which clears the record's
// confirmed conflict and leaves the ask, which the implementer can still act on. The approval then
// starts the planner, which is held, as the fence reads it: the owed ask decides, whatever GitHub
// last answered for the head.
func TestAPlannerStartedAfterAMergeableReadIsHeldWhileTheAskIsOwed(t *testing.T) {
	t.Parallel()
	why := record.ConflictCheckNotGreen
	pool := plannedConflictIssue(t, phase.Reviewing, settledGreen("lint"), "implementer", "reviewer", "planner")
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	legacyRoundAsk(t, pool, conflictConfirmWait, why)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main",
		HeadSHA: conflictHead, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != "" || pr.MergeForward == nil {
		t.Fatalf("after the mergeable read the record holds conflicting head %q and ask %+v, want none and the implementer's ask", pr.ConflictingHead, pr.MergeForward)
	}
	approvesAsTheReviewer(t, pool, readsAfter(3*time.Minute), 1, conflictHead, firstConflictRead.Add(3*time.Minute))
	if got := issuePhase(t, pool); got != phase.Planning {
		t.Fatalf("after the approval the issue is in %s, want planning", got)
	}
	want := []record.MergeForwardMessage{implementerAsked(phase.Reviewing, why), heldIn(claim.RoleReviewer, phase.Reviewing, why),
		heldIn(claim.RolePlanner, phase.Planning, why)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("the merge-forward messages are %+v, want %+v: the planner starts while the implementer's ask is owed", got, want)
	}
	issue := storedIssue(t, pool, "LEGION-208")
	if worker, held := heldWorker(issue, nil, recordedPR(t, pool, "LEGION-208"), record.StandsAt(issue)); !held || worker != claim.RolePlanner {
		t.Errorf("the fence's held rule names %q (held %t), want the planner", worker, held)
	}
}

// On the default steps the implementer, asked in implementing, moves back into planning, which
// stands before the implementer, where no merge forward stands: nobody is asked again, so the
// implementer is told once that the merge is no longer its work, its ask is delivered no more,
// the planner is not held, and the fence tells no worker to wait.
func TestAnAskOfImplementingThatNoPhaseAsksAgainIsWithdrawn(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	startsConflictImplementer(t, pool)
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleImplementer,
		To: phase.Planning, Reason: "the plan misses a case"})
	if got := issuePhase(t, pool); got != phase.Planning {
		t.Fatalf("after the move back the issue is in %s, want planning", got)
	}
	why := record.ConflictCheckNotGreen
	want := []record.MergeForwardMessage{withChecks(implementerAsked(phase.Implementing, why), "ci"), withdrawnIn(phase.Planning, why)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("the merge-forward messages are %+v, want %+v: the implementer is told once, and the planner is not held", got, want)
	}
	issue, pr := storedIssue(t, pool, "LEGION-208"), recordedPR(t, pool, "LEGION-208")
	engine := readsAfter(0)
	onStored(t, pool, engine, issue.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		if why := leftMergeForwardAt(issue, s.standsAt(), false, &pr, claim.RoleImplementer, record.MergeForwardAsk, conflictHead, withdrawnAt{}); why == "" {
			t.Errorf("the implementer's ask of %s is still delivered in planning, want it ended", conflictHead)
		}
		return nil
	})
	if worker, held := heldWorker(issue, nil, pr, record.StandsAt(issue)); held {
		t.Errorf("the fence's held rule names %q, want nobody: no worker was held", worker)
	}
}

// A conflict confirmed in merging, with a check the base requires not green, asks the merger. The
// merger's move back out of merging leaves the merger's ask owed by nobody
// (record.MergeForwardOwedAt). On the plan `implementer planner tester`, its move into the planning
// after the implementer asks the implementer there, for R0's reason with no rules read at the move
// (classify.ConflictNeedsMerge: record.ConflictRulesUnread), and holds the planner. On the default
// steps its move into testing asks nobody and holds nobody, since no conflict interrupts the
// tester's round (classify.ConflictDefersForRound), and the record keeps the merger's ask.
func TestTheMergersMoveBackAsksTheRoleOfThePhaseItEntersOutsideARound(t *testing.T) {
	t.Parallel()
	unread := record.ConflictRulesUnread
	for _, tc := range []struct {
		name  string
		steps []string
		to    phase.Phase
		want  []record.MergeForwardMessage
		// asked is the role the record's ask names after the move, and in the phase it was made in.
		asked claim.Role
		in    phase.Phase
	}{
		{name: "into the planning after the implementer", steps: []string{"implementer", "planner", "tester"}, to: phase.Planning,
			want:  []record.MergeForwardMessage{mergerAsked(), implementerAsked(phase.Planning, unread), heldIn(claim.RolePlanner, phase.Planning, unread)},
			asked: claim.RoleImplementer, in: phase.Planning},
		{name: "into testing", to: phase.Testing, want: []record.MergeForwardMessage{mergerAsked()},
			asked: claim.RoleMerger, in: phase.Merging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pool *pgxpool.Pool
			if len(tc.steps) == 0 {
				pool = seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			} else {
				pool = plannedConflictIssue(t, phase.Merging, settledGreen("lint"), tc.steps...)
			}
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger,
				To: tc.to, Reason: "the merge needs another look at the base's change"})
			if got := issuePhase(t, pool); got != tc.to {
				t.Fatalf("after the merger's move back the issue is in %s, want %s", got, tc.to)
			}
			if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the merge-forward messages are %+v, want %+v", got, tc.want)
			}
			if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.Asked() != tc.asked || mf.Phase != tc.in {
				t.Errorf("the record's merge forward = %+v, want the %s's ask made in %s", mf, tc.asked, tc.in)
			}
		})
	}
}

// implementerReady is the ready of the implementer's claim at launch, which the daemon applies once
// for each launch of the claim (intake.ClaimReady).
func implementerReady(launch uint64) intake.ClaimReady {
	return intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer, Launch: launch}
}

// asksDelivered is the daemon's executor delivering the record's ask of conflictHead to the
// asked role's launch: the ask's rows leave the outbox, as a delivered row does, and the record's
// ask keeps that launch (record.MergeForward.SentLaunch), as the row's end records it
// (MergeForwardAskEnded). It reads #42 by its number (seedConflictIssue's pull request), on
// whichever task's branch a plan put it.
func asksDelivered(t *testing.T, pool *pgxpool.Pool, launch uint64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = $1 and issue = 'LEGION-208' and payload->>'step' = $2`,
		string(record.OutboxKindMergeForward), string(record.MergeForwardAsk)); err != nil {
		t.Fatalf("deliver the ask's rows: %v", err)
	}
	pr := recordedPRNumbered(t, pool, "LEGION-208", 42)
	if pr.MergeForward == nil {
		t.Fatalf("the record holds no ask to deliver")
	}
	delivered := *pr.MergeForward
	delivered.SentLaunch = launch
	pr.MergeForward = &delivered
	seedPR(t, pool, pr)
}

// On the default steps a daemon before this one asked the implementer in testing and held the
// tester (legacyRoundAsk), and the ask's row is delivered to the implementer's launch 1. The
// implementer's claim fails: the merge is still owed to it, so the tester stays held, the failure
// sends no merge-forward message, and the architect is told once, in the worker-died notice its
// failure sends. The ready of the implementer's launch 2, which no row reaches, asks it again,
// once, and the tester stays held; a merge that lands then tells the tester the new head.
func TestAnAskOwedToAFailedClaimIsSentAgainAtItsNextLaunch(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
	confirmsConflict(t, pool, requiresCurrent)
	legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictRequiresCurrent)
	asksDelivered(t, pool, 1)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer})
	why := record.ConflictRequiresCurrent
	asked := []record.MergeForwardMessage{heldIn(claim.RoleTester, phase.Testing, why)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, asked) {
		t.Errorf("after the implementer's claim failed the merge-forward messages are %+v, want %+v: the failure sends none", got, asked)
	}
	issue, pr := storedIssue(t, pool, "LEGION-208"), recordedPR(t, pool, "LEGION-208")
	if issue.Phase != phase.Testing || pr.MergeForward == nil {
		t.Fatalf("after the implementer's claim failed the issue is in %s and the ask is %+v, want testing and the ask", issue.Phase, pr.MergeForward)
	}
	if worker, held := heldWorker(issue, nil, pr, record.StandsAt(issue)); !held || worker != claim.RoleTester {
		t.Errorf("after the failure the fence's held rule names %q (held %t), want the tester: the merge is still owed", worker, held)
	}
	// The notice is queued on the issue's row, which the outbox routes to the architect that owns
	// the issue, as every notice of the issue is routed; the issue is not held, so no held notice
	// reaches the controller.
	if died := noticesOfKind(t, pool, "LEGION-208", "worker-died"); len(died) != 1 || died[0].Role != claim.RoleImplementer {
		t.Errorf("the worker-died notices of LEGION-208 are %+v, want one, naming the implementer's failure", died)
	}
	if held := noticesOfKind(t, pool, "LEGION-208", "held"); len(held) != 0 {
		t.Errorf("the held notices of LEGION-208 are %+v, want none: the implementer does not work testing", held)
	}

	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), implementerReady(2))
	again := []record.MergeForwardMessage{heldIn(claim.RoleTester, phase.Testing, why), sentAgain(implementerAsked(phase.Testing, why), 2)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, again) {
		t.Errorf("after the ready of the implementer's launch 2 the merge-forward messages are %+v, want %+v: the ask once more", got, again)
	}
	issue, pr = storedIssue(t, pool, "LEGION-208"), recordedPR(t, pool, "LEGION-208")
	if pr.MergeForward == nil || pr.MergeForward.SentLaunch != 1 {
		t.Errorf("after the ready of launch 2 the record's ask is %+v, want it still told launch 1: launch 2 is recorded at its row's delivery", pr.MergeForward)
	}
	if worker, held := heldWorker(issue, nil, pr, record.StandsAt(issue)); !held || worker != claim.RoleTester {
		t.Errorf("after the ready the fence's held rule names %q (held %t), want the tester", worker, held)
	}
	landsMergeForward(t, pool)
	if got := toldWho(mergeForwardMessages(t, pool)[len(again):]); !reflect.DeepEqual(got, []string{"tester landed"}) {
		t.Errorf("the landing queued %v, want the tester told the new head", got)
	}
}

// The worker-died notice of a role whose claim failed outside its issue's phase, while the merge
// of the head is owed to it, names that merge after what main's notice says of the role
// (owedAskClause): that the role does not work the phase and that nothing is held, for a claim
// OpenAI's cyber-policy refusal failed as for any other, since the role starts again at the
// phase's next start whatever failed it. So each "it" of the role's own clauses still names the
// role, and the worker the merge holds is named last. The case is the implementer asked in testing,
// with the tester held for its merge, by a daemon before this one (legacyRoundAsk).
func TestTheWorkerDiedOfARoleTheMergeIsOwedToNamesTheMergeLast(t *testing.T) {
	t.Parallel()
	owed := ". The merge of main forward onto head " + conflictHead + " is owed to the implementer, and its ask is sent again " +
		"when the implementer starts again; the tester is held for it"
	for _, tc := range []struct {
		name  string
		cause supervise.FailureCause
		want  string
	}{
		{"a claim that died", supervise.CauseDied, "the implementer does not work LEGION-208's phase testing; nothing is held" + owed},
		{"a claim the cyber-policy refusal failed", supervise.CauseCyberPolicy,
			"the implementer does not work LEGION-208's phase testing; nothing is held" + owed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
			confirmsConflict(t, pool, requiresCurrent)
			legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictRequiresCurrent)
			asksDelivered(t, pool, 1)
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Cause: tc.cause})
			died := noticesOfKind(t, pool, "LEGION-208", "worker-died")
			if len(died) != 1 {
				t.Fatalf("the worker-died notices of LEGION-208 are %+v, want one", died)
			}
			if died[0].Reason != tc.want {
				t.Errorf("the worker-died reads %q, want %q", died[0].Reason, tc.want)
			}
		})
	}
}

// On the default steps the merger is asked in merging, its row is delivered to its launch 1, and
// the fixture seeds a stored hold for the merger's failed claim (heldByFailure). The architect's
// retry starts the merger again but sends no ask. When launch 2 reports ready, the merger
// receives the ask once.
func TestAMergersAskIsSentAgainAtTheReadyOfItsRetriedLaunch(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	asksDelivered(t, pool, 1)
	heldByFailure(t, pool, readsAfter(2*time.Minute), "LEGION-208", claim.RoleMerger, "")
	if got := issuePhase(t, pool); got != phase.Held {
		t.Fatalf("after the merger's claim failed the issue is in %s, want held", got)
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision, Reason: "go on"})
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Errorf("after the retry the merge-forward messages are %+v, want none: the retry's launch is not ready yet", got)
	}
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleMerger, Launch: 2})
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, []record.MergeForwardMessage{sentAgain(mergerAsked(), 2)}) {
		t.Errorf("after the ready of the merger's launch 2 the merge-forward messages are %+v, want the merger's ask sent again", got)
	}
	if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.SentLaunch != 1 {
		t.Errorf("after the ready of launch 2 the record's ask is %+v, want it still told launch 1: launch 2 is recorded at its row's delivery", mf)
	}
}

// mergingTaskOfTwo writes the plan of the issue seedConflictIssue left in merging, at
// generation 1: task b, `implementer tester`, done, and task a, `implementer tester`, which needs
// b, so a is the task that merges, standing at its merge on the branch of #42. Each step is its own
// agent's (seedTasks), and no task has a step of the merger's: the merger works a's merge, which no
// plan step names. The seed of today's plan left the task default at its merge on the issue's own
// branch; the owner's plan replaces it, so default leaves and #42 is a's (its branch is a's), and a
// alone owes the merger: no other task shares its claim (S7's shared-merger routing).
func mergingTaskOfTwo(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedTasks(t, pool, "LEGION-208", 1,
		planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "test-c"}, state: record.TaskWaiting})
	var branchOfA string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "default"), record.TaskPlace{}, record.TaskLeft); err != nil {
			return err
		}
		for _, task := range []string{"a", "b"} {
			branch, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, task))
			if err != nil {
				return err
			}
			if task == "a" {
				branchOfA = branch
			}
		}
		if err := records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "b"), stepPlace(2), record.TaskDone); err != nil {
			return err
		}
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	})
	pr := recordedPR(t, pool, "LEGION-208")
	pr.Branch = branchOfA
	seedPR(t, pool, pr)
	seedRunAt(t, pool, "LEGION-208", 1, record.StepPlace{Task: "a", Kind: record.PlaceMerge},
		wakeTokenOf(t, "LEGION-208", claim.RoleMerger), record.RunEntry{Entry: 1}, stepClock, true)
}

// The ready of the merger's later launch asks the merge owed to it again whatever the plan's count
// of tasks, as it does on an issue with no plan rows (TestAMergersAskIsSentAgainAtTheReadyOfItsRetriedLaunch):
// the issue stands in merging with the task that merges at its merge, a conflict two reads
// confirm with a check the base requires not green asks the merger, and the ask's row is delivered
// to the merger's launch 1. The ready of its launch 2 asks it again, once, on #42, the pull request
// of the task that merges, and holds nobody; the record's ask stays told launch 1. In the row of
// two tasks no task has a step of the merger's (mergingTaskOfTwo); in the twin the plan's one task,
// `implementer tester`, stands at its merge (plannedConflictIssue).
//
// The fault is rejecting a merger's ready because no plan_steps row names the merger. A
// readyStepOf-only rejection is not a sufficient control now: merging has its own stored run,
// and claimReady independently falls back to RunOfClaim when readyStepOf returns works false.
// Suppressing this ready would require changing that second reader too; no ineffective
// single-reader control is claimed here.
func TestAMergersReadyAsksTheOwedMergeAgainWhateverThePlansTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(t *testing.T) *pgxpool.Pool
	}{
		{"a plan of two tasks, neither with a step of the merger's", func(t *testing.T) *pgxpool.Pool {
			pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			mergingTaskOfTwo(t, pool)
			return pool
		}},
		{"the twin: a plan of one task", func(t *testing.T) *pgxpool.Pool {
			return plannedConflictIssue(t, phase.Merging, settledGreen("lint"), "implementer", "tester")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := tc.seed(t)
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			mergeForwardQueued(t, pool, "after the confirmed conflict", []record.MergeForwardMessage{mergerAsked()})
			asksDelivered(t, pool, 1)

			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), mergerReady(2))

			mergeForwardQueued(t, pool, "after the ready of the merger's launch 2", []record.MergeForwardMessage{sentAgain(mergerAsked(), 2)})
			mergerTold(t, pool, "after the ready of the merger's launch 2", 1)
		})
	}
}

// One launch is told an owed ask once: a second ready of the launch the ask was last sent at, and
// a ready of an earlier launch, send nothing. The daemon applies one ready for each launch, so this
// holds the row still queued for launch 2, which no second ready writes again.
func TestAReadyOfALaunchTheAskWasSentAtSendsItNoMore(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
	confirmsConflict(t, pool, requiresCurrent)
	legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictRequiresCurrent)
	asksDelivered(t, pool, 1)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), implementerReady(2))
	why := record.ConflictRequiresCurrent
	want := []record.MergeForwardMessage{heldIn(claim.RoleTester, phase.Testing, why), sentAgain(implementerAsked(phase.Testing, why), 2)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the ready of the implementer's launch 2 the merge-forward messages are %+v, want %+v", got, want)
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), implementerReady(2), implementerReady(1))
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("after a second ready of launch 2 and a ready of launch 1 the merge-forward messages are %+v, want %+v as before", got, want)
	}
}

// A daemon before this one asked the implementer in testing (legacyRoundAsk), and its claim fails
// before the ask's row is delivered: the row stays queued for the implementer, and its delivery
// reaches the next launch. So the ready of the implementer's launch 2 writes no second row, and the
// record keeps no launch it was sent at.
func TestAReadyWhileTheAsksRowIsQueuedWritesNoSecondAsk(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
	confirmsConflict(t, pool, requiresCurrent)
	legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictRequiresCurrent)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer})
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), implementerReady(2))
	why := record.ConflictRequiresCurrent
	want := []record.MergeForwardMessage{implementerAsked(phase.Testing, why), heldIn(claim.RoleTester, phase.Testing, why)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("after the ready of the implementer's launch 2 the merge-forward messages are %+v, want %+v: the queued row reaches that launch", got, want)
	}
	if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.SentLaunch != 0 {
		t.Errorf("after the ready the record's ask is %+v, want it sent at no launch's ready", mf)
	}
}

// A ready of the implementer's later launch asks it again only while the merge of the head is
// owed to it: an ask that was withdrawn, and one that landed, are sent nothing at that ready. The
// control's ask is owed, and is sent again.
// The asks made in testing are the round's, which a daemon before this one made (legacyRoundAsk).
func TestAReadyAsksAgainOnlyWhileTheMergeIsOwed(t *testing.T) {
	t.Parallel()
	why := record.ConflictRequiresCurrent
	for _, tc := range []struct {
		name  string
		seed  func(t *testing.T) *pgxpool.Pool
		again []record.MergeForwardMessage
	}{
		{name: "control: the implementer's ask made in testing", seed: func(t *testing.T) *pgxpool.Pool {
			pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
			confirmsConflict(t, pool, requiresCurrent)
			legacyRoundAsk(t, pool, conflictConfirmWait, why)
			return pool
		}, again: []record.MergeForwardMessage{sentAgain(implementerAsked(phase.Testing, why), 2)}},
		{name: "the ask of implementing, withdrawn by the move back into planning", seed: func(t *testing.T) *pgxpool.Pool {
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
			startsConflictImplementer(t, pool)
			confirmsConflict(t, pool, requiresCurrent)
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleImplementer,
				To: phase.Planning, Reason: "the plan misses a case"})
			if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || !mf.Withdrawn {
				t.Fatalf("after the move back the record's ask is %+v, want it withdrawn", mf)
			}
			return pool
		}},
		{name: "the ask made in testing, landed", seed: func(t *testing.T) *pgxpool.Pool {
			pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
			confirmsConflict(t, pool, requiresCurrent)
			legacyRoundAsk(t, pool, conflictConfirmWait, why)
			landsMergeForward(t, pool)
			return pool
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := tc.seed(t)
			asksDelivered(t, pool, 1)
			before := len(mergeForwardMessages(t, pool))
			applyRefusingNothing(t, pool, readsAfter(5*time.Minute), implementerReady(2))
			got := mergeForwardMessages(t, pool)[before:]
			if !slices.EqualFunc(got, tc.again, func(x, y record.MergeForwardMessage) bool { return reflect.DeepEqual(x, y) }) {
				t.Errorf("the ready of the implementer's launch 2 queued %+v, want %+v", got, tc.again)
			}
		})
	}
}

// On the default steps the tester moves back into planning, which stands before the implementer,
// while the implementer's ask made in testing by a daemon before this one (legacyRoundAsk) is owed:
// the planner is held, a merge that lands tells it the new head, and its completion at the head
// the merge replaced is refused.
func TestAPlannerBeforeTheImplementerIsToldAndFencedWhileTheMergeIsOwed(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
	confirmsConflict(t, pool, requiresCurrent)
	legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictRequiresCurrent)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleTester,
		To: phase.Planning, Reason: "the plan misses a case"})
	why := record.ConflictRequiresCurrent
	asked := mergeForwardMessages(t, pool)
	if want := []record.MergeForwardMessage{implementerAsked(phase.Testing, why), heldIn(claim.RoleTester, phase.Testing, why),
		heldIn(claim.RolePlanner, phase.Planning, why)}; !reflect.DeepEqual(asked, want) {
		t.Errorf("after the move back the merge-forward messages are %+v, want %+v", asked, want)
	}
	landsMergeForward(t, pool)
	if got := toldWho(mergeForwardMessages(t, pool)[len(asked):]); !reflect.DeepEqual(got, []string{"planner landed"}) {
		t.Errorf("the landing in planning queued %v, want the planner told the new head", got)
	}
	result := complete(t, pool, readsAfter(4*time.Minute), "the planner at the replaced head", intake.HandoffComplete{Generation: 1,
		Issue: "LEGION-208", Role: claim.RolePlanner, Claim: seededClaim(t, claim.RolePlanner), Summary: "planned", Commit: conflictHead,
		HandoffRecord: "plan-1", HandoffVersion: 1})
	if code := refusalCode(result); code != "HANDOFF_HEAD_MERGED_FORWARD" {
		t.Errorf("the planner's completion at %s, the head the merge replaced, was answered %q, want HANDOFF_HEAD_MERGED_FORWARD", conflictHead, code)
	}
}

// On the default steps a daemon before this one asked the implementer in testing (legacyRoundAsk)
// and its merge lands, and then the branch moves back to the head the merge replaced, as a forced
// push moves it: the record's ask has landed, and its confirmed conflict is of the head the pull
// request stands at again. A landed ask is owed to nobody (record.OpenMergeForward), so the
// tester's completion and the reviewer's approval at that head move the issue on with nobody held,
// and the move into merging asks the merger to merge the base forward onto that head, once, and
// holds it for no ask. A later read that finds the head still conflicting asks nothing more: the
// merger owes the merge.
func TestABranchBackAtTheHeadALandedMergeReplacedIsTheMergersToMergeForward(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
	confirmsConflict(t, pool, requiresCurrent)
	legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictRequiresCurrent)
	landsMergeForward(t, pool)
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: conflictHead, Before: forwardHead, Sender: "legion-implementer[bot]"})
	if pr := recordedPR(t, pool, "LEGION-208"); pr.HeadSHA != conflictHead || pr.ConflictingHead != conflictHead ||
		pr.MergeForward == nil || pr.MergeForward.Landed != forwardHead {
		t.Fatalf("after the branch moved back the record holds head %s, conflicting head %s and ask %+v, want %s twice and the ask landed at %s",
			pr.HeadSHA, pr.ConflictingHead, pr.MergeForward, conflictHead, forwardHead)
	}
	why := record.ConflictRequiresCurrent
	before := []record.MergeForwardMessage{implementerAsked(phase.Testing, why), heldIn(claim.RoleTester, phase.Testing, why),
		{Role: claim.RoleTester, Step: record.MergeForwardLanded, Head: conflictHead, Landed: forwardHead, Base: "main",
			Phase: phase.Testing, Repo: "sjawhar/legion", PullRequest: 42, Why: why}}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, before) {
		t.Errorf("after the branch moved back the merge-forward messages are %+v, want %+v", got, before)
	}

	applyRefusingNothing(t, pool, readsAfter(5*time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested", Verdict: "pass", Commit: conflictHead,
		HandoffRecord: "test-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the tester's pass at %s the issue is in %s, want reviewing", conflictHead, got)
	}
	approvesAsTheReviewer(t, pool, readsAfter(6*time.Minute), 1, conflictHead, firstConflictRead.Add(6*time.Minute))
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after the reviewer's approval of %s the issue is in %s, want accepting", conflictHead, got)
	}
	applyRefusingNothing(t, pool, readsAfter(7*time.Minute), rootsSignOff(t, pool, readsAfter(7*time.Minute), "LEGION-208"))
	if got := issuePhase(t, pool); got != phase.Retro {
		t.Fatalf("after the sign-off the issue is in %s, want retro", got)
	}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, before) {
		t.Errorf("after the moves into reviewing, accepting and the retro the merge-forward messages are %+v, want %+v: nobody is held for a landed ask",
			got, before)
	}

	applyRefusingNothing(t, pool, readsAfter(8*time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleImplementer, Claim: seededClaim(t, claim.RoleImplementer), Summary: "retro done", Commit: conflictHead})
	if got := issuePhase(t, pool); got != phase.Merging {
		t.Fatalf("after the retro's completion the issue is in %s, want merging", got)
	}
	want := append(slices.Clip(before), mergerAsked())
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("after the move into merging the merge-forward messages are %+v, want %+v: the merger asked once, and held for nothing", got, want)
	}
	pr := recordedPR(t, pool, "LEGION-208")
	if mf := pr.MergeForward; mf == nil || mf.Asked() != claim.RoleMerger || mf.Head != conflictHead || mf.Landed != "" {
		t.Errorf("the record's merge forward = %+v, want the merger's open ask of %s", mf, conflictHead)
	}
	engine := readsAfter(0)
	onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		if why := leftMergeForwardAt(issue, s.standsAt(), false, &pr, claim.RoleMerger, record.MergeForwardAsk, conflictHead, withdrawnAt{}); why != "" {
			t.Errorf("the merger's ask is undelivered (%s), want it delivered", why)
		}
		return nil
	})

	applyRefusingNothing(t, pool, readsAfter(9*time.Minute), conflictingRead(requiresCurrent))
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("after a later read finds %s conflicting the merge-forward messages are %+v, want %+v as before", conflictHead, got, want)
	}
}
