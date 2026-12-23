package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

const (
	ownTaskHeadA = "head-a"
	ownTaskHeadB = "head-b"
)

var ownTaskAskedAt = time.Date(2026, 11, 17, 0, 30, 0, 0, time.UTC)

func ownTaskIssue(t *testing.T, pool *pgxpool.Pool, at phase.Phase, ask record.MergeForward) *Engine {
	t.Helper()
	root := stepRoot(t, pool, at)
	step := 1
	if at == phase.Testing {
		step = 2
	}
	aWaitsOnB(t, pool, root, []string{"implementer", "tester"}, []claim.Agent{"implementer", "tester"},
		[]string{"implementer", "tester"}, []claim.Agent{"implementer-2", "tester-2"}, step)
	for _, row := range []struct {
		number       int
		branch, head string
	}{{42, claim.IssueBranch(root.Key), ownTaskHeadA}, {45, "legion/LEGION-208.b", ownTaskHeadB}} {
		asked := ask
		asked.Head = row.head
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: row.number, Branch: row.branch,
			Base: "main", HeadSHA: row.head, ConflictingHead: row.head, Failing: []string{}, MergeForward: &asked})
	}
	for i, agent := range []claim.Agent{"implementer-2", "tester-2"}[:step] {
		role := []claim.Role{claim.RoleImplementer, claim.RoleTester}[i]
		place := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: i + 1}
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: role, Claim: agentClaim(t, root.Key, agent), StepTask: "b", StepPlace: i + 1})
		seedRunAt(t, pool, root.Key, root.Generation, place, agentClaim(t, root.Key, agent), record.RunEntry{Entry: 1}, stepClock, i+1 == step)
	}
	standAsRows(t, pool, root.Key)
	return returnEngine()
}

func aWaitsOnB(t *testing.T, pool *pgxpool.Pool, root record.Issue, aSteps []string, aAgents []claim.Agent, bSteps []string, bAgents []claim.Agent, at int) {
	t.Helper()
	roles := plan.BuiltinRoles()
	stepsOf := func(task string, words []string, agents []claim.Agent) []record.PlanStep {
		steps := make([]record.PlanStep, len(words))
		for i, role := range words {
			steps[i] = record.PlanStep{Issue: root.Key, Generation: root.Generation, Task: task, Position: i + 1, Role: role,
				Type: roles[role].Type, Agent: agents[i]}
		}
		return steps
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		version := record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), GivenAt: stepClock}
		a := record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: "a", PlanVersion: 1, BlockText: "Do a.",
			State: record.TaskStopped, Place: stepPlace(1), StoppedReason: "the owner stopped it"}
		if err := recordtest.PutPlan(ctx, tx, records, version, []record.PlanTask{a}, stepsOf("a", aSteps, aAgents)); err != nil {
			return err
		}
		version.Version = 2
		given := []record.PlanTask{
			{Issue: root.Key, Generation: root.Generation, Task: "a", PlanVersion: 2, BlockText: "Do a.", Needs: []string{"b"}, State: record.TaskWaiting},
			{Issue: root.Key, Generation: root.Generation, Task: "b", PlanVersion: 2, BlockText: "Do b.", State: record.TaskWaiting},
		}
		if err := records.PutPlan(ctx, tx, version, given, append(stepsOf("a", aSteps, aAgents), stepsOf("b", bSteps, bAgents)...)); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), record.TaskPlace{}, record.TaskWaiting); err != nil {
			return err
		}
		if err := records.PutReturnCounts(ctx, tx, root.Key, root.Generation, "a", record.ReturnCounts{Pass: 1}); err != nil {
			return err
		}
		return recordtest.PutTasks(ctx, tx, records, stepClock,
			[]record.PlanTask{{Issue: root.Key, Generation: root.Generation, Task: "b", State: record.TaskRunning, Place: stepPlace(at)}})
	})
	assertTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	assertTaskBranch(t, pool, root.Key, "b", claim.TaskBranch(root.Key, "b"))
}

func ownTaskAsk(at phase.Phase) record.MergeForward {
	return record.MergeForward{Base: "main", Role: claim.RoleImplementer, Phase: at, Own: at == phase.Implementing, Why: record.ConflictCheckNotGreen, AskedAt: ownTaskAskedAt}
}

func ownTaskMessage(t *testing.T, role claim.Role, agent claim.Agent, step record.MergeForwardStep) record.MergeForwardMessage {
	t.Helper()
	return record.MergeForwardMessage{Role: role, Claim: agentClaim(t, "LEGION-208", agent), Step: step, Head: ownTaskHeadB, Base: "main",
		Phase: phase.Testing, PullRequest: 45, Why: record.ConflictCheckNotGreen}
}

func ownTaskPullRequest(t *testing.T, pool *pgxpool.Pool, task string) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		records := record.NewStore()
		pr, err = records.PullRequestOfTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, task))
		return err
	})
	if pr == nil {
		t.Fatalf("task %s of LEGION-208 has no pull request recorded", task)
	}
	return *pr
}

func assertMergingTaskAsSeeded(t *testing.T, pool *pgxpool.Pool, ask record.MergeForward) {
	t.Helper()
	ask.Head = ownTaskHeadA
	want, err := json.Marshal(ask)
	if err != nil {
		t.Fatalf("encode a's ask: %v", err)
	}
	got := ownTaskPullRequest(t, pool, "a").MergeForward
	if got == nil {
		t.Fatalf("a's #42 holds no ask, want %s as seeded", want)
	}
	if encoded, err := json.Marshal(*got); err != nil || string(encoded) != string(want) {
		t.Fatalf("a's #42 holds the ask %s (%v), want %s as seeded", encoded, err, want)
	}
}

func TestAConflictOfATaskThatDoesNotMergeIsAskedForItsOwnPullRequest(t *testing.T) {
	t.Parallel()

	t.Run("b's step enters testing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Implementing)
		engine := ownTaskIssue(t, pool, phase.Implementing, ask)

		taskMoves(t, pool, engine, "LEGION-208", "b", TriggerImplementationReady, "")

		withdrawn := ask
		withdrawn.Head, withdrawn.Withdrawn = ownTaskHeadB, true
		want, err := json.Marshal(withdrawn)
		if err != nil {
			t.Fatalf("encode b's withdrawn ask: %v", err)
		}
		mf := ownTaskPullRequest(t, pool, "b").MergeForward
		if mf == nil {
			t.Fatalf("b's #45 after b's move into testing holds no ask, want %s", want)
		}
		if got, err := json.Marshal(*mf); err != nil || string(got) != string(want) {
			t.Fatalf("b's #45 after b's move into testing holds the ask %s (%v), want %s: the ask of implementing withdrawn", got, err, want)
		}
		for _, message := range mergeForwardMessages(t, pool) {
			if message.Step == record.MergeForwardHold {
				t.Fatalf("after b's move into testing the merge forward holds %+v, want no worker held", message)
			}
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("the hold of b's sent worker", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)
		seedRunAt(t, pool, "LEGION-208", 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2},
			agentClaim(t, "LEGION-208", "test-c"), record.RunEntry{Entry: 1}, stepClock, true)

		applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleTester, Claim: agentClaim(t, "LEGION-208", "test-c"), Launch: 1})

		want := []record.MergeForwardMessage{ownTaskMessage(t, claim.RoleTester, "test-c", record.MergeForwardHold)}
		if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
			t.Fatalf("after test-c's ready the merge-forward messages are %+v, want %+v", got, want)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("the ask again at b's agent's launch", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)

		applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer,
			Claim: agentClaim(t, "LEGION-208", "implementer-2"), Launch: 2})

		want := []record.MergeForwardMessage{sentAgain(ownTaskMessage(t, claim.RoleImplementer, "implementer-2", record.MergeForwardAsk), 2)}
		if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
			t.Fatalf("after implementer-2's ready of launch 2 the merge-forward messages are %+v, want %+v", got, want)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("the owed-ask clause of b's agent's failed claim", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)

		applyRefusingNothing(t, pool, engine, failedClaimOf(t, "LEGION-208", claim.RoleImplementer, "implementer-2"))

		owed := ". The merge of main forward onto head " + ownTaskHeadB + " is owed to the implementer, and its ask is sent again " +
			"when the implementer starts again; the tester is held for it"
		died := noticesOfKind(t, pool, "LEGION-208", "worker-died")
		if len(died) != 1 || !strings.HasSuffix(died[0].Reason, owed) {
			t.Fatalf("the worker-died notices of LEGION-208 are %+v, want one ending %q", died, owed)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})

	t.Run("b's move back into implementing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		ask := ownTaskAsk(phase.Testing)
		engine := ownTaskIssue(t, pool, phase.Testing, ask)

		taskMoves(t, pool, engine, "LEGION-208", "b", TriggerTesterFailed, "the widget breaks")

		assertTask(t, tasksOf(t, pool, engine, "LEGION-208"), "b", record.TaskRunning, stepPlace(1))
		if mf := ownTaskPullRequest(t, pool, "b").MergeForward; mf != nil {
			t.Fatalf("b's #45 after b's move into implementing holds the ask %+v, want none", mf)
		}
		assertMergingTaskAsSeeded(t, pool, ask)
	})
}

func TestTheHoldOfATaskThatDoesNotMergeReachesTheAgentOfItsOwnStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := ownTaskIssue(t, pool, phase.Testing, ownTaskAsk(phase.Testing))
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 2})
	seedRunAt(t, pool, "LEGION-208", 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, "LEGION-208", "test-c"), record.RunEntry{Entry: 1}, stepClock, true)
	apply := applyFacts(t, pool, engine)

	heldByFailure(t, pool, engine, "LEGION-208", claim.RoleTester, failedClaimOf(t, "LEGION-208", claim.RoleTester, "test-c").Claim)
	assertHeld(t, tasksOf(t, pool, engine, "LEGION-208"), "b", stepPlace(2), "")
	mustTake(t, "the owner's retry of b", apply("retry-b", intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision}))

	want := []record.MergeForwardMessage{ownTaskMessage(t, claim.RoleTester, "test-c", record.MergeForwardHold)}
	if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
		t.Fatalf("after the retry of b the merge-forward messages are %+v, want %+v: the hold of b's tester test-c", got, want)
	}
}

func TestALeaveClearsTheMergeForwardOfEachTasksPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := ownTaskIssue(t, pool, phase.Testing, ownTaskAsk(phase.Testing))
	if at := issuePhase(t, pool); at != phase.Testing {
		t.Fatalf("the issue before its leave stands in %s, want testing", at)
	}
	for _, task := range []string{"a", "b"} {
		pr := ownTaskPullRequest(t, pool, task)
		pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: "obs-" + task, Generation: 1, Task: task,
			Repo: pr.Repo, Number: pr.Number, BaseBranch: pr.Base, Head: pr.HeadSHA}}
		seedPR(t, pool, pr)
	}

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		return engine.leave(ctx, tx, *issue, "backlog", "a test")
	})

	for _, task := range []string{"a", "b"} {
		pr := ownTaskPullRequest(t, pool, task)
		if pr.MergeForward != nil || pr.ForwardRead != nil {
			t.Errorf("task %s's pull request after the leave holds ask %+v and read %+v, want neither", task, pr.MergeForward, pr.ForwardRead)
		}
	}
}

func TestTheAskAgainAtALaunchReadsThePullRequestItsEndedRunNames(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ask := ownTaskAsk(phase.Testing)
	engine := ownTaskIssue(t, pool, phase.Testing, ask)
	asked := ask
	asked.Head = ownTaskHeadB
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 45, Branch: "legion/LEGION-208.b",
		Base: "release/b", HeadSHA: ownTaskHeadB, ConflictingHead: ownTaskHeadB, Failing: []string{}, MergeForward: &asked})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 46, Branch: "legion/LEGION-208.b",
		Base: "main", HeadSHA: "head-b-later", Failing: []string{}})
	if own := ownTaskPullRequest(t, pool, "b"); own.Number != 46 {
		t.Fatalf("the ranked pull request of task b is #%d, want #46 onto main: the premise of the case", own.Number)
	}

	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer,
		Claim: agentClaim(t, "LEGION-208", "implementer-2"), Launch: 2})

	want := []record.MergeForwardMessage{sentAgain(ownTaskMessage(t, claim.RoleImplementer, "implementer-2", record.MergeForwardAsk), 2)}
	if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
		t.Fatalf("after implementer-2's ready of launch 2 the merge-forward messages are %+v, want %+v: the ask of #45, which its ended run names", got, want)
	}
	assertMergingTaskAsSeeded(t, pool, ask)
}
