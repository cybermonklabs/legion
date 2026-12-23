package workflow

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
	return returnEngine()
}

func stepTaskMessage(t *testing.T, role claim.Role, agent claim.Agent, step record.MergeForwardStep) record.MergeForwardMessage {
	t.Helper()
	message := ownTaskMessage(t, role, agent, step)
	message.Phase = phase.Step
	return message
}

func toldCheckA(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	checkA := agentClaim(t, "LEGION-208", "check-a")
	for _, message := range mergeForwardMessages(t, pool) {
		if message.Role == "checker" || message.Claim == checkA {
			t.Errorf("the merge forward of b's #45 told a's checker %+v, want nothing for task a", message)
		}
	}
}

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

func TestTheHoldOfOneTaskAtStepHoldsAgainThatTasksAgentAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ask := ownTaskAsk(phase.Step)
	ask.Earlier = []record.LandedMergeForward{{Head: "head-b-before", Landed: ownTaskHeadB}}
	engine := twoStepTasks(t, pool, &ask)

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
