package workflow

// Each reader of a role's claim that a merge forward of one task's pull request sends to reads the
// agent the plan names for that role's step of that task, never the claim the role's phases row
// names now, which runs whichever task's step entered last: the ask again at a launch (askAgain),
// the ask again at the reopen (askAtReopen), the ask of a merge forward (mergeForward), the word
// that an ask was withdrawn (withdrawUnowed) and the completion's fence (mergedForwardRefusalOf).
// Each test stands on twoAgentTasks, where each role's row now names task a's agent, and acts for
// task b.

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// twoAgentTasks seeds LEGION-208 standing in at - implementing, testing or reviewing - at
// generation 1, whose plan holds tasks a and b, each `implementer tester reviewer`, both running at
// the step of at, and c, `implementer`, which needs both and so merges, waiting. a's steps are
// impl-a's, test-a's and rev-a's, and b's are bAgents'. a took the issue's own branch, whose pull
// request is #42 at ownTaskHeadA, and b legion/LEGION-208.b, whose pull request is #45 at
// ownTaskHeadB, each open with its head confirmed conflicting with main; #45 holds ask, made of its
// own head (none where ask is nil). The phases row of each step a and b have started names that
// step's agent, a's raised after b's, so each role's row now (record.PhaseRowOf) names a's agent:
// a reader of b's step that reads the role's row reads a's agent. It answers the engine the test
// drives.
func twoAgentTasks(t *testing.T, pool *pgxpool.Pool, at phase.Phase, bAgents []claim.Agent, ask *record.MergeForward) *Engine {
	t.Helper()
	root := stepRoot(t, pool, at)
	place := map[phase.Phase]int{phase.Implementing: 1, phase.Testing: 2, phase.Reviewing: 3}[at]
	steps := []string{"implementer", "tester", "reviewer"}
	aAgents := []claim.Agent{"impl-a", "test-a", "rev-a"}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: steps, agents: aAgents, state: record.TaskWaiting},
		planTask{id: "b", steps: steps, agents: bAgents, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(t.Context(), tx, root.Key, root.Generation, task); err != nil {
				return err
			}
			if err := records.MoveTask(t.Context(), tx, root.Key, root.Generation, task, stepPlace(place), record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	})
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
	for i := range place {
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: roles[i], Claim: agentClaim(t, root.Key, bAgents[i]), StepTask: "b", StepPlace: i + 1, Entry: 1})
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: roles[i], Claim: agentClaim(t, root.Key, aAgents[i]), StepTask: "a", StepPlace: i + 1, Entry: 2})
	}
	for _, row := range []struct {
		number       int
		branch, head string
		ask          *record.MergeForward
	}{{42, claim.IssueBranch(root.Key), ownTaskHeadA, nil}, {45, "legion/LEGION-208.b", ownTaskHeadB, ask}} {
		pr := record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: row.number, Branch: row.branch,
			Base: "main", HeadSHA: row.head, ConflictingHead: row.head, Failing: []string{}}
		if row.ask != nil {
			asked := *row.ask
			asked.Head = row.head
			pr.MergeForward = &asked
		}
		seedPR(t, pool, pr)
	}
	return returnEngine()
}

// mergeForwardMessagesOf is every merge-forward message of step the outbox holds, in the order
// written (mergeForwardMessages).
func mergeForwardMessagesOf(t *testing.T, pool *pgxpool.Pool, step record.MergeForwardStep) []record.MergeForwardMessage {
	t.Helper()
	var of []record.MergeForwardMessage
	for _, message := range mergeForwardMessages(t, pool) {
		if message.Step == step {
			of = append(of, message)
		}
	}
	return of
}

// onTaskB runs act on the scope of task b of LEGION-208 (onTask), with b's pull request #45 as the
// record holds it.
func onTaskB(t *testing.T, pool *pgxpool.Pool, engine *Engine, act func(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error) {
	t.Helper()
	onTask(t, pool, engine, "LEGION-208", "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.store.PullRequestOfTask(ctx, tx, s.issue.Key, "b")
		if err != nil {
			return err
		}
		return act(ctx, tx, s, pr)
	})
}

// The ready of a launch of b's agent k, which works both b's implementer step and its tester step,
// asks it again the merge of b's head owed to b's implementer, made in testing (askAgain): the ready
// is the tester's, and the ask is the implementer's, so the ask goes only where k is the agent the
// plan names for b's implementer step too. One ask, to the implementer under k's claim, carrying the
// launch.
//
// The fault it catches is the asked role's claim read from the role's row (its control: askAgain
// reading workers.of(asked.Asked()), the implementer's row now, impl-a's, under which k's ready asks
// nothing).
func TestAReadyAsksTheMergeOwedToItsTasksAskedStepOfTheAgentOfThatStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ask := ownTaskAsk(phase.Testing)
	engine := twoAgentTasks(t, pool, phase.Testing, []claim.Agent{"k", "k", "rev-b"}, &ask)

	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleTester, Claim: agentClaim(t, "LEGION-208", "k"), Launch: 2})

	want := []record.MergeForwardMessage{sentAgain(ownTaskMessage(t, claim.RoleImplementer, "k", record.MergeForwardAsk), 2)}
	if got := mergeForwardMessagesOf(t, pool, record.MergeForwardAsk); !reflect.DeepEqual(got, want) {
		t.Fatalf("after k's ready as b's tester the asks are %+v, want %+v: the ask of b's implementer step, whose agent k is", got, want)
	}
}

// The reopen of b's pull request #45 asks the merge of b's head owed to the implementer again, at
// the launch after the one last told (askAtReopen), of b's implementer agent impl-b.
//
// The fault it catches is the asked role's claim read from the role's row (its control:
// askAtReopen reading workers.of(asked.Asked()), under which the ask goes to a's impl-a).
func TestTheAskAtTheReopenOfATasksPullRequestReachesItsOwnAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ask := ownTaskAsk(phase.Testing)
	engine := twoAgentTasks(t, pool, phase.Testing, []claim.Agent{"impl-b", "test-b", "rev-b"}, &ask)

	onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
		return engine.askAtReopen(ctx, tx, s, *pr)
	})

	want := []record.MergeForwardMessage{sentAgain(ownTaskMessage(t, claim.RoleImplementer, "impl-b", record.MergeForwardAsk), 1)}
	if got := mergeForwardMessagesOf(t, pool, record.MergeForwardAsk); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the reopen of b's #45 the asks are %+v, want %+v: the ask of b's implementer impl-b", got, want)
	}
}

// A merge forward of b's head asked in testing (mergeForward) asks b's implementer agent impl-b
// and holds b's tester agent test-b.
//
// The fault it catches is the asker read from the role's row (its control: mergeForward's asker
// recipient carrying no claim, which addressRoles then reads from the implementer's row now, a's
// impl-a).
func TestTheAskOfATasksMergeForwardReachesItsOwnAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Testing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)

	onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
		return engine.mergeForward(ctx, tx, s, pr, record.ConflictCheckNotGreen)
	})

	want := []record.MergeForwardMessage{ownTaskMessage(t, claim.RoleImplementer, "impl-b", record.MergeForwardAsk)}
	if got := mergeForwardMessagesOf(t, pool, record.MergeForwardAsk); !reflect.DeepEqual(got, want) {
		t.Fatalf("the merge forward of b's head asked %+v, want %+v: b's implementer impl-b", got, want)
	}
}

// b's step enters testing while #45 holds the implementer's ask of implementing, which the entry
// withdraws (withdrawUnowed, by main's rule since #6233): the implementer is told so under b's
// implementer agent impl-b.
//
// The fault it catches is the withdrawn word read from the role's row (its control: tellRole's
// recipient carrying no claim, which addressRoles then reads from the implementer's row now, a's
// impl-a).
func TestTheWithdrawalOfATasksAskReachesItsOwnAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ask := ownTaskAsk(phase.Implementing)
	engine := twoAgentTasks(t, pool, phase.Implementing, []claim.Agent{"impl-b", "test-b", "rev-b"}, &ask)

	taskMoves(t, pool, engine, "LEGION-208", "b", TriggerImplementationReady, "")

	want := []record.MergeForwardMessage{ownTaskMessage(t, claim.RoleImplementer, "impl-b", record.MergeForwardWithdrawn)}
	if got := mergeForwardMessagesOf(t, pool, record.MergeForwardWithdrawn); !reflect.DeepEqual(got, want) {
		t.Fatalf("b's entry into testing told the withdrawals %+v, want %+v: b's implementer impl-b", got, want)
	}
}

// A completion of b's tester k at the head an earlier merge forward of b's pull request replaced,
// while the implementer's ask of the head it left is owed, is fenced (mergedForwardRefusalOf), and
// told to make the merge, its own, rather than to wait: k is the agent the plan names for both b's
// tester step and b's implementer step.
//
// The fault it catches is one agent on both steps read from the roles' rows (its control: oneAgent
// reading workers.of(a), the tester's row now, a's test-a, under which the fence tells k to wait).
func TestTheFenceOfATasksCompletionReadsTheAgentsOfItsOwnSteps(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ask := ownTaskAsk(phase.Testing)
	ask.Earlier = []record.LandedMergeForward{{Head: "head-b-before", Landed: ownTaskHeadB}}
	engine := twoAgentTasks(t, pool, phase.Testing, []claim.Agent{"k", "k", "rev-b"}, &ask)

	var fence mergedForwardFence
	var fenced bool
	onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
		var err error
		fence, fenced, err = engine.mergedForwardRefusalOf(ctx, tx, s.issue, claim.RoleTester, phase.Testing, "head-b-before", pr)
		return err
	})

	if !fenced || fence.Wait || fence.Own != claim.RoleImplementer {
		t.Fatalf("the completion of b's tester k at a replaced head is fenced %t with %+v, want it told the merge is its own, the implementer's", fenced, fence)
	}
}

// A merge forward asked of the merger in merging while task c's pull request still holds an
// unlanded implementer ask withdraws that ask and tells task c's own implementer agent impl-c
// (mergeForward's withdrawn-implementer recipient), while the implementer's phases row now names
// task a's impl-a.
//
// The fault it catches is mergeForward's withdrawn-implementer recipient carrying no claim (its
// control: merge_forward.go's withdrawnBy recipient passing claim: "", which addressRoles then
// reads from the implementer's phases row now, a's impl-a).
func TestTheWithdrawalByMergingOfATasksAskReachesItsOwnAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Implementing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
	var branchC string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		var err error
		if branchC, err = records.AssignTaskBranch(t.Context(), tx, "LEGION-208", 1, "c"); err != nil {
			return err
		}
		return records.MoveTask(t.Context(), tx, "LEGION-208", 1, "c", record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	})
	ask := ownTaskAsk(phase.Implementing)
	ask.Head = ownTaskHeadB
	seedPR(t, pool, record.PullRequest{
		State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 48,
		Branch: branchC, Base: "main", HeadSHA: ownTaskHeadB, ConflictingHead: ownTaskHeadB,
		Failing: []string{}, MergeForward: &ask,
	})

	onTask(t, pool, engine, "LEGION-208", "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.store.PullRequestOfTask(ctx, tx, s.issue.Key, "c")
		if err != nil {
			return err
		}
		return engine.mergeForward(ctx, tx, s, pr, record.ConflictCheckNotGreen)
	})

	want := []record.MergeForwardMessage{{
		Role: claim.RoleImplementer, Claim: agentClaim(t, "LEGION-208", "impl-c"),
		Step: record.MergeForwardWithdrawn, Head: ownTaskHeadB, Base: "main",
		Phase: phase.Merging, PullRequest: 48, Why: record.ConflictCheckNotGreen,
	}}
	if got := mergeForwardMessagesOf(t, pool, record.MergeForwardWithdrawn); !reflect.DeepEqual(got, want) {
		t.Fatalf("the merger's merge forward told the withdrawals %+v, want %+v: task c's implementer impl-c", got, want)
	}
}
