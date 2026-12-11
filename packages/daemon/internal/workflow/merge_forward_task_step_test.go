package workflow

// Two tasks of one plan stand at step at one time, each at a step of its own role the deployment
// defines, and a merge forward of one task's pull request reaches that task's step alone: the ask's
// hold and its landed message go to that task's agent (mergeForward, mergeForwardLanded), the
// completion fence tells that agent alone to wait (mergedForwardRefusal), and the ready of a launch
// holds that agent again, and no agent of the other task (holdSentWorker). The worker of a place
// is selected from the task's stored run (record.Issue.RunWorkerAt with the pull request's task);
// the other task's step runs first in task id order.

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

// twoStepTasks seeds LEGION-208 at step at generation 1, whose plan holds task a, `implementer
// checker`, and task b, `implementer critic`, each running at its step 2, and task c,
// `implementer`, which needs both and so merges, waiting. a's agents are impl-a and check-a, b's
// impl-b and crit-b, and c's impl-c. a took the issue's own branch, whose pull request is #42 at
// ownTaskHeadA, and b legion/LEGION-208.b, whose pull request is #45 at ownTaskHeadB, each open with
// its head confirmed conflicting with main; #45 holds ask, made of its own head (none where ask is
// nil), and #42 none. The implementer's phases row of each task names that task's agent, a's raised
// after b's, so the implementer's row now names a's impl-a. It answers the engine the test drives,
// whose deployment defines the checker and the critic (deploymentRoles).
func twoStepTasks(t *testing.T, pool *pgxpool.Pool, ask *record.MergeForward) *Engine {
	t.Helper()
	root := stepRoot(t, pool, phase.Step)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "checker"}, agents: []claim.Agent{"impl-a", "check-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer", "critic"}, agents: []claim.Agent{"impl-b", "crit-b"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, task)); err != nil {
				return err
			}
			if err := records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, task), stepPlace(2), record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	})
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, root.Key, "impl-b"), record.RunEntry{Entry: 1}, stepClock, false)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, root.Key, "impl-a"), record.RunEntry{Entry: 2}, stepClock, false)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, root.Key, "crit-b"), record.RunEntry{Entry: 1}, stepClock, true)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, root.Key, "check-a"), record.RunEntry{Entry: 1}, stepClock, true)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1})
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
	standAsRows(t, pool, root.Key)
	return withDeployment(returnEngine())
}

// stepTaskMessage is the merge-forward message of step to role about b's #45 at ownTaskHeadB,
// naming step, the phase b's critic stands at, on the claim of agent.
func stepTaskMessage(t *testing.T, role claim.Role, agent claim.Agent, step record.MergeForwardStep) record.MergeForwardMessage {
	t.Helper()
	message := ownTaskMessage(t, role, agent, step)
	message.Phase = phase.Step
	return message
}

// toldCheckA fails unless no merge-forward message the outbox holds goes to a's checker, by its
// role or by the claim of its agent check-a.
func toldCheckA(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	checkA := agentClaim(t, "LEGION-208", "check-a")
	for _, message := range mergeForwardMessages(t, pool) {
		if message.Role == "checker" || message.Claim == checkA {
			t.Errorf("the merge forward of b's #45 told a's checker %+v, want nothing for task a", message)
		}
	}
}

// A merge forward of b's head asked at b's critic's step (mergeForward) asks b's implementer
// impl-b and holds b's critic crit-b; once the merge lands on b's #45 (pullRequestSynchronized,
// mergeForwardLanded) the landing is told to crit-b. a's checker check-a, whose step at step runs
// first in task id order, is told neither.
//
// The fault it catches is b's worker selected from the first running task. The control is
// Issue.RunWorkerAt dropping its task != "" && step.Task != task filter: it selects a's checker
// instead of b's critic. mergeForwardAskedWorker then refuses that absent checker of task b, so
// the required critic hold fails; it cannot silently send b's hold to a without weakening that
// separate stored-task worker check as well.
func TestAMergeForwardOfOneTaskAtStepHoldsAndTellsThatTasksRoleAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoStepTasks(t, pool, nil)

	onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
		return engine.mergeForward(ctx, tx, s, pr, record.ConflictCheckNotGreen, nil)
	})
	if got, want, repo := mergeForwardMessagesOf(t, pool, record.MergeForwardAsk), []record.MergeForwardMessage{
		stepTaskMessage(t, claim.RoleImplementer, "impl-b", record.MergeForwardAsk)}, storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
		t.Errorf("the merge forward of b's head asked %+v, want %+v: b's implementer impl-b", got, want)
	}
	if got, want, repo := mergeForwardMessagesOf(t, pool, record.MergeForwardHold), []record.MergeForwardMessage{
		stepTaskMessage(t, "critic", "crit-b", record.MergeForwardHold)}, storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
		t.Errorf("the merge forward of b's head held %+v, want %+v: b's critic crit-b", got, want)
	}

	const landed = "head-b2"
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 45, Branch: "legion/LEGION-208.b",
		Base: "main", HeadSHA: landed, Before: ownTaskHeadB, Sender: "legion-implementer[bot]"})
	told := stepTaskMessage(t, "critic", "crit-b", record.MergeForwardLanded)
	told.Landed = landed
	if got, want, repo := mergeForwardMessagesOf(t, pool, record.MergeForwardLanded), []record.MergeForwardMessage{told}, storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
		t.Errorf("the landing on b's #45 told %+v, want %+v: b's critic crit-b", got, want)
	}
	toldCheckA(t, pool)
}

// While the implementer's ask of b's head, made at step, stands on b's #45, b's critic is held and
// a's checker is not: a completion of b's critic crit-b at the head an earlier merge forward of #45
// replaced is fenced and told to wait for the landing (mergedForwardRefusalOf, mergedForwardFence.Wait),
// while a completion of a's checker check-a at a head of a's own #42, which holds no ask, is not
// fenced; and the ready of a launch of crit-b holds it again (claimReady, holdSentWorker), while the
// ready of check-a holds no one.
//
// The first control is Issue.RunWorkerAt dropping its task != "" && step.Task != task filter,
// selecting a's checker instead of b's critic. The fence then fails to tell crit-b to wait, and
// its ready holds nothing. The independent ready control is holdSentWorker passing "" instead
// of task to e.mergeForwardWorker: the aggregate's first worker is a's checker, which does not
// match crit-b's role, so b's ready receives no hold.
func TestTheHoldOfOneTaskAtStepFencesAndHoldsAgainThatTasksAgentAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ask := ownTaskAsk(phase.Step)
	ask.Earlier = []record.LandedMergeForward{{Head: "head-b-before", Landed: ownTaskHeadB}}
	engine := twoStepTasks(t, pool, &ask)

	var fence mergedForwardFence
	var fenced bool
	onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
		var err error
		fence, fenced, err = engine.mergedForwardRefusalOf(ctx, tx, s, "critic", phase.Step, "head-b-before", pr)
		return err
	})
	if !fenced || !fence.Wait || fence.Own != "" {
		t.Errorf("the completion of b's critic crit-b at a replaced head is fenced %t with %+v, want it told to wait for the landing", fenced, fence)
	}
	onTask(t, pool, engine, "LEGION-208", "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.store.PullRequestOfTask(ctx, tx, s.taskID)
		if err != nil {
			return err
		}
		fence, fenced, err = engine.mergedForwardRefusalOf(ctx, tx, s, "checker", phase.Step, "head-a-before", pr)
		return err
	})
	if fenced {
		t.Errorf("the completion of a's checker check-a is fenced with %+v, want no fence: a's #42 holds no ask", fence)
	}

	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: "checker", Claim: agentClaim(t, "LEGION-208", "check-a"), Launch: 2})
	if got := mergeForwardMessagesOf(t, pool, record.MergeForwardHold); len(got) != 0 {
		t.Errorf("the ready of a's check-a held %+v, want no hold", got)
	}
	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: "critic", Claim: agentClaim(t, "LEGION-208", "crit-b"), Launch: 2})
	if got, want, repo := mergeForwardMessagesOf(t, pool, record.MergeForwardHold), []record.MergeForwardMessage{
		stepTaskMessage(t, "critic", "crit-b", record.MergeForwardHold)}, storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
		t.Errorf("the ready of b's crit-b held %+v, want %+v: b's critic crit-b alone", got, want)
	}
	toldCheckA(t, pool)
}
