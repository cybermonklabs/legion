package workflow

// The person's wait holds the sends to a role that pushes on every pull request of a tree, not
// only the one the issue merges: each task's own pull request of a plan of several (seedTasks,
// seedTaskPRs), and a pull request the issue links in another repository (linkDeploy). Its end
// walks each of them (resumePushes, over record.Store.PullRequestSetsOf). The tests also hold the
// two upstream cases of one claim on two roles' steps and of an ask a wait on children drops.

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// waitTasksRules is the base's rules of the reads of waitTwoTasks: the check ci is required and has
// no pass on either head.
var waitTasksRules = &record.BaseRules{Required: []string{"ci"}}

// waitTwoTasks seeds LEGION-208 in implementing at generation 1, whose plan holds task a,
// `implementer reviewer`, running at its review (agents implementer and reviewer); task b,
// `implementer`, running at its implementation (agent implementer-2); and task z, `tester`, which
// needs both and merges. a's pull request is #44 at head-a and b's #45 at head-b (seedTaskPRs). The
// implementer's phases row names implementer-2's claim on b's step, which the daemon holds at launch
// 1, and the reviewer's names the reviewer's claim on a's. It answers implementer-2's claim and the
// reviewer's.
func waitTwoTasks(t *testing.T) (*pgxpool.Pool, claim.Token, claim.Token) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a", "b")
	second, reviewer := agentClaim(t, root.Key, "implementer-2"), agentClaim(t, root.Key, "reviewer")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: second, StepTask: "b", StepPlace: 1, Entry: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "a", StepPlace: 2, Entry: 1})
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses-implementer-2', '', 'working', 0, 0, 0, 0)`, string(second)); err != nil {
		t.Fatalf("seed implementer-2's claim: %v", err)
	}
	return pool, second, reviewer
}

// taskRead is GitHub's read of the pull request number at head, conflicting with main, the checks
// of the head concluded.
func taskRead(number int, head string) intake.PullRequestMergeability {
	return intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: number, Base: "main", HeadSHA: head,
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, HeadChecks: record.HeadChecksConcluded, Rules: waitTasksRules}
}

// taskRed is a settlement of the pull request number at head that finds lint red.
func taskRed(number int, head string) intake.PullRequestChecks {
	return intake.PullRequestChecks{Repo: "sjawhar/legion", Number: number, HeadSHA: head, Generation: 1, Snapshot: "red-" + head,
		CheckRuns: []record.AttemptRun{{Name: "lint", ID: 7}}, Failing: []string{"lint"}}
}

// confirmsBothConflicts confirms a conflict on a's #44 and on b's #45, each by two reads one
// conflictConfirmWait apart.
func confirmsBothConflicts(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, read := range []intake.PullRequestMergeability{taskRead(44, "head-a"), taskRead(45, "head-b")} {
		applyRefusingNothing(t, pool, readsAfter(0), read)
		applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), read)
	}
}

// heldMarkOf is the wait's mark (record.PullRequest.HeldChecks) of the pull request number of repo.
func heldMarkOf(t *testing.T, pool *pgxpool.Pool, repo string, number int) *record.HeldChecks {
	t.Helper()
	pr := storedPullRequest(t, pool, repo, number)
	if pr == nil {
		t.Fatalf("the record holds no pull request %s#%d", repo, number)
	}
	return pr.HeldChecks
}

// While the tree waits on a person, the hold reads the pull request of each task: a confirmed
// conflict on b's #45, in implementing, records the implementer's ask told to no launch and queues
// nothing to implementer-2, whose claim works b's step; a confirmed conflict on a's #44, in a's
// review, sends the reviewer its conflict notice, since the reviewer pushes nothing. The control,
// with no question open, asks implementer-2 at once on #45 and tells the reviewer the same.
//
// The fault it catches is a hold that reads the issue's own pull request or its merging task's
// alone (its control: mergeForward with the hold read false, under which #45's ask goes to
// implementer-2 during the wait), and a hold of the reviewer's notice (its control: pushesTo
// answering true for the reviewer, under which #44's notice is held).
func TestAPersonsWaitHoldsTheAskOfEachTasksPullRequest(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{true, false} {
		name := "control: no question open"
		if waits {
			name = "with the question open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, second, reviewer := waitTwoTasks(t)
			if waits {
				waitsOnThePerson(t, pool)
			}
			confirmsBothConflicts(t, pool)
			asked := storedPullRequest(t, pool, "sjawhar/legion", 45).MergeForward
			if asked == nil || asked.Asked() != claim.RoleImplementer || asked.Head != "head-b" || asked.Unsent != waits {
				t.Fatalf("b's #45 holds the ask %+v, want the implementer's ask of head-b, Unsent %t", asked, waits)
			}
			messages := mergeForwardMessages(t, pool)
			if waits && len(messages) != 0 {
				t.Errorf("merge-forward messages %+v while the tree waits on a person, want none", messages)
			}
			if !waits && (len(messages) != 1 || messages[0].Step != record.MergeForwardAsk || messages[0].PullRequest != 45 ||
				messages[0].Claim != second) {
				t.Errorf("merge-forward messages %+v, want the one ask on #45 to %s", messages, second)
			}
			if notices := conflictNotices(t, pool); !reflect.DeepEqual(notices, []string{string(reviewer)}) {
				t.Errorf("conflict notices to %v, want the one on #44 to the reviewer's claim %s", notices, reviewer)
			}
		})
	}
}

// The end of the wait walks the pull request of each task. During the wait b's #45 holds the
// implementer's ask, told to no launch, and a red settlement of each head marks #44 and #45 as
// holding a settlement (markHeldChecks: the implementer pushes). The person's answer sends the ask
// once to implementer-2's claim on b's step, at its launch 1, tells it #45's held settlement, and
// clears the mark of both pull requests.
//
// The fault it catches is an end that walks the issue's merging pull request alone (its control:
// resumePushes reading record.Store.PullRequestsOf in place of PullRequestSetsOf, under which z,
// which merges, has no pull request, so nothing is asked and both marks stay).
func TestThePersonsWaitEndBringsEachTasksPullRequestCurrent(t *testing.T) {
	t.Parallel()
	pool, second, _ := waitTwoTasks(t)
	waitsOnThePerson(t, pool)
	confirmsBothConflicts(t, pool)
	applyRefusingNothing(t, pool, readsAfter(2*conflictConfirmWait), taskRed(44, "head-a"))
	applyRefusingNothing(t, pool, readsAfter(2*conflictConfirmWait), taskRed(45, "head-b"))
	for _, number := range []int{44, 45} {
		if mark := heldMarkOf(t, pool, "sjawhar/legion", number); mark == nil {
			t.Fatalf("premise: #%d holds no mark after a red settlement during the wait", number)
		}
	}
	if got := messagesTo(t, pool, string(second)); len(got) != 0 {
		t.Fatalf("role messages to %s while the tree waits on a person %q, want none", second, got)
	}

	closesTheQuestion(t, pool, readsAfter(3*conflictConfirmWait))
	asks := mergeForwardMessages(t, pool)
	if len(asks) != 1 || asks[0].Step != record.MergeForwardAsk || asks[0].PullRequest != 45 || asks[0].Head != "head-b" ||
		asks[0].Claim != second || asks[0].SentLaunch != 1 {
		t.Errorf("merge-forward messages %+v at the wait's end, want the one ask on #45 to %s at launch 1", asks, second)
	}
	toldB := slices.ContainsFunc(messagesTo(t, pool, string(second)), func(body string) bool {
		return strings.HasPrefix(body, "Pull request sjawhar/legion#45: ") && strings.Contains(body, `"lint" failed`)
	})
	if !toldB {
		t.Errorf("role messages to %s at the wait's end %q, want #45's held settlement naming the red lint", second, messagesTo(t, pool, string(second)))
	}
	for _, number := range []int{44, 45} {
		if mark := heldMarkOf(t, pool, "sjawhar/legion", number); mark != nil {
			t.Errorf("#%d holds the mark %+v after the wait's end, want it cleared", number, *mark)
		}
	}
}

// A settlement of a pull request the issue links in another repository is held from the
// implementer while the tree waits on a person, as one of its own is: the released implementer is
// not woken, and the linked pull request's row alone is marked (record.Store.PutHeldChecks, keyed
// by repository and number), not the issue's own #42 nor a closed pull request of the issue's
// repository that shares the linked one's number. The control, with no question open, wakes the
// implementer.
//
// The fault it catches is a settlement wake that reads no wait (its control: wakeOnSettlement
// waking settlementWakeRoles with no holdPushingRoles, under which the implementer is woken), and
// a mark written by number alone (its control: PutHeldChecks matching the number and not the
// repository, under which sjawhar/legion#6990 is marked too).
func TestAPersonsWaitHoldsTheSettlementOfALinkedPullRequest(t *testing.T) {
	t.Parallel()
	red := intake.PullRequestChecks{Repo: deployLink.Repo, Number: deployLink.Number, HeadSHA: "head-6990", Generation: 1,
		Snapshot: "head-6990-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}, Failing: []string{"build"}}
	for _, waits := range []bool{true, false} {
		name := "control: no question open"
		if waits {
			name = "with the question open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			linkDeploy(t, rig.pool, rig.apply, "LEGION-208", "", 2, "fix/deploy")
			seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestClosed, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: deployLink.Number, Branch: "fix/other", Base: "main", HeadSHA: "head-other", Failing: []string{}})
			if waits {
				waitsOnThePerson(t, rig.pool)
			}
			rig.apply("settled-6990", red)
			if !waits {
				oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head-6990", "build")
				return
			}
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("wake starts %+v while the tree waits on a person, want none", starts)
			}
			if mark := heldMarkOf(t, rig.pool, deployLink.Repo, deployLink.Number); mark == nil || mark.Head != "head-6990" {
				t.Fatalf("%s holds the mark %+v, want one of head-6990", linkedPR, mark)
			}
			for _, other := range []int{42, deployLink.Number} {
				if mark := heldMarkOf(t, rig.pool, "sjawhar/legion", other); mark != nil {
					t.Fatalf("sjawhar/legion#%d holds the mark %+v, want none: the settlement was %s's", other, *mark, linkedPR)
				}
			}
		})
	}
}

// The end of the wait walks a pull request the issue links in another repository: the settlement
// the wait held of it wakes the released implementer once, naming the red build, and its mark is
// cleared.
//
// The fault it catches is an end that walks the issue's merging pull request alone (its control:
// resumePushes reading record.Store.PullRequestsOf, under which the linked pull request keeps its
// mark and nobody is woken).
func TestThePersonsWaitEndClearsTheMarkOfALinkedPullRequest(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	linkDeploy(t, rig.pool, rig.apply, "LEGION-208", "", 2, "fix/deploy")
	waitsOnThePerson(t, rig.pool)
	rig.apply("settled-6990", intake.PullRequestChecks{Repo: deployLink.Repo, Number: deployLink.Number, HeadSHA: "head-6990", Generation: 1,
		Snapshot: "head-6990-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}, Failing: []string{"build"}})
	if mark := heldMarkOf(t, rig.pool, deployLink.Repo, deployLink.Number); mark == nil {
		t.Fatalf("premise: %s holds no mark after a settlement during the wait", linkedPR)
	}

	closesTheQuestion(t, rig.pool, rig.engine)
	if mark := heldMarkOf(t, rig.pool, deployLink.Repo, deployLink.Number); mark != nil {
		t.Errorf("%s holds the mark %+v after the wait's end, want it cleared", linkedPR, *mark)
	}
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head-6990", "build")
}

// One agent can work two roles' steps (`implementer:k reviewer:k`). In reviewing, an ask of the
// implementer made while the tree waits on a person is held, and the hold of the reviewer, which
// pushes nothing, still goes: the agent's one claim is told it once, as the reviewer, since the
// roles are held before they are addressed (addressRoles keeps one message per claim). The control,
// with no question open, sends that claim the implementer's ask, which comes first.
//
// The fault it catches is a wait that holds every send of the ask (its control: mergeForward
// sending the worker's hold only where the wait does not hold, under which the claim is told
// nothing during the wait).
func TestAPersonsWaitStillSendsTheReviewersHoldToAnAgentOfTwoSteps(t *testing.T) {
	t.Parallel()
	agent := seededClaim(t, claim.RoleImplementer)
	for _, waits := range []bool{true, false} {
		name := "control: no question open"
		if waits {
			name = "with the question open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := plannedConflictIssue(t, phase.Reviewing, settledGreen("lint"), "implementer:k", "reviewer:k")
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: agent, StepTask: "a", StepPlace: 1, Entry: 1})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: agent, StepTask: "a", StepPlace: 2, Entry: 1})
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			if waits {
				waitsOnThePerson(t, pool)
			}
			before := len(mergeForwardMessages(t, pool))
			legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictCheckNotGreen)
			got := mergeForwardMessages(t, pool)[before:]
			role, step := claim.RoleImplementer, record.MergeForwardAsk
			if waits {
				role, step = claim.RoleReviewer, record.MergeForwardHold
			}
			if len(got) != 1 || got[0].Role != role || got[0].Step != step || claimReached(t, got[0].Role, got[0].Claim) != agent {
				t.Fatalf("merge-forward messages %+v, want the %s's %s alone, to the agent's claim %s", got, role, step, agent)
			}
		})
	}
}

// A move into awaiting_children drops the record's merge forward, and names an open ask to the
// role it was asked of (awaitChildren). An ask the tree's wait on a person kept from ever being
// sent (record.MergeForward.Unsent) is named to nobody: the implementer was never told it, so no
// role message tells it of the drop, and the tester's phase-ended message names none. The control
// is an ask sent before the question opened, with the question still open at the move: the
// implementer is told the drop, and the tester's phase-ended message names it.
//
// The fault it catches is a drop named for an ask the role never had (its control: awaitChildren
// ignoring withdrawalOwed, under which the implementer is told of an ask it never had).
func TestAWaitOnChildrenNamesNoAskTheWaitNeverSent(t *testing.T) {
	t.Parallel()
	dropped := record.DroppedMergeForward{Head: conflictHead, Base: "main", Role: claim.RoleImplementer}
	for _, sent := range []bool{false, true} {
		name := "an ask made during the wait"
		if sent {
			name = "control: an ask sent before the question opened"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			if !sent {
				waitsOnThePerson(t, pool)
			}
			legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictCheckNotGreen)
			if sent {
				waitsOnThePerson(t, pool)
			}
			if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.Unsent == sent {
				t.Fatalf("the record's ask = %+v, want Unsent %t", mf, !sent)
			}
			messages := len(childrenRoleMessages(t, pool))
			ends := len(cwPhaseEnded(t, pool, "LEGION-208"))

			stopsForChild(t, pool)

			var want []string
			var named *record.DroppedMergeForward
			if sent {
				want, named = []string{dropped.RoleMessageBody("LEGION-208")}, &dropped
			}
			if told := childrenRoleMessages(t, pool)[messages:]; !slices.Equal(told, want) {
				t.Errorf("the role messages the stop sent are %q, want %q", told, want)
			}
			ended := cwPhaseEnded(t, pool, "LEGION-208")[ends:]
			if len(ended) != 1 || ended[0].Role != claim.RoleTester || !reflect.DeepEqual(ended[0].MergeForward, named) {
				t.Errorf("the phase-ended messages the stop sent are %+v, want one to the tester naming the dropped merge forward %+v", ended, named)
			}
		})
	}
}
