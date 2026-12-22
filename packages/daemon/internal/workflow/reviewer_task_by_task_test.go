package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// taskRecords holds the report snapshot under test and a transaction that minted its runs, with
// the runner's context of that transaction (scoped: its commit scope and its held record of the
// project barrier, runnerTx).
type taskRecords struct {
	record.Store
	tx     pgx.Tx
	scoped context.Context
	issue  *record.Issue
	plan   *record.StoredPlan
	rows   []record.PhaseRow
}

func (s taskRecords) Issue(context.Context, pgx.Tx, string) (*record.Issue, error) {
	return s.issue, nil
}

func (s taskRecords) Plan(context.Context, pgx.Tx, string, uint64) (*record.StoredPlan, error) {
	return s.plan, nil
}

func (s taskRecords) Phases(context.Context, pgx.Tx, string) ([]record.PhaseRow, error) {
	return s.rows, nil
}

func (s taskRecords) EntryRuns(ctx context.Context, _ pgx.Tx, issues []string) ([]record.Run, error) {
	return s.Store.EntryRuns(ctx, s.tx, issues)
}

func (s taskRecords) OpenRuns(ctx context.Context, _ pgx.Tx, issues []string) ([]record.Run, error) {
	return s.Store.OpenRuns(ctx, s.tx, issues)
}

func (s taskRecords) RunOfClaim(ctx context.Context, _ pgx.Tx, issue string, generation uint64, token claim.Token) (record.Run, bool, error) {
	return s.Store.RunOfClaim(ctx, s.tx, issue, generation, token)
}

func (s taskRecords) LastRunOfRole(ctx context.Context, _ pgx.Tx, issue string, generation uint64, task string, role claim.Role) (record.Run, bool, error) {
	return s.Store.LastRunOfRole(ctx, s.tx, issue, generation, task, role)
}

func (s taskRecords) RunOfEntry(ctx context.Context, _ pgx.Tx, issue string, generation uint64, token claim.Token, role claim.Role, entry int64) (record.Run, bool, error) {
	return s.Store.RunOfEntry(ctx, s.tx, issue, generation, token, role, entry)
}

func (s taskRecords) LatestRun(ctx context.Context, _ pgx.Tx, issue string, place record.StepPlace) (record.Run, bool, error) {
	return s.Store.LatestRun(ctx, s.tx, issue, place)
}

func (s taskRecords) Run(ctx context.Context, _ pgx.Tx, ref record.StepRef) (record.Run, bool, error) {
	return s.Store.Run(ctx, s.tx, ref)
}

func (s taskRecords) PullRequestRowOfRun(ctx context.Context, _ pgx.Tx, ref record.StepRef) (*record.PullRequest, error) {
	return s.Store.PullRequestRowOfRun(ctx, s.tx, ref)
}

func (s taskRecords) PullRequestOfLatestRun(ctx context.Context, _ pgx.Tx, task record.TaskID, place record.TaskPlace) (*record.PullRequest, bool, error) {
	return s.Store.PullRequestOfLatestRun(ctx, s.tx, task, place)
}

func (s taskRecords) PullRequestRowOfLatestRun(ctx context.Context, _ pgx.Tx, task record.TaskID, place record.TaskPlace) (*record.PullRequest, bool, error) {
	return s.Store.PullRequestRowOfLatestRun(ctx, s.tx, task, place)
}

func (s taskRecords) MergeRunPullRequestRow(ctx context.Context, _ pgx.Tx, issue, task string) (*record.PullRequest, error) {
	return s.Store.MergeRunPullRequestRow(ctx, s.tx, issue, task)
}

func (s taskRecords) Runs(ctx context.Context, _ pgx.Tx, issues []string) ([]record.Run, error) {
	return s.Store.Runs(ctx, s.tx, issues)
}

// roundKey is the issue of the tests of a review round read by task.
const roundKey = "LEGION-208"

// roundSteps is the steps of task of roundKey, an implementer's, a tester's and a reviewer's at
// places 1 to 3, each worked by its role's n-th agent: the role's own name for n 1, else its
// numbered name (`reviewer-2`).
func roundSteps(task string, n int) []record.PlanStep {
	name := func(role string) claim.Agent {
		if n == 1 {
			return claim.Agent(role)
		}
		return claim.Agent(fmt.Sprintf("%s-%d", role, n))
	}
	return []record.PlanStep{
		{Task: task, Position: 1, Role: "implementer", Type: "implementation", Agent: name("implementer")},
		{Task: task, Position: 2, Role: "tester", Type: "testing", Agent: name("tester")},
		{Task: task, Position: 3, Role: "reviewer", Type: "review", Agent: name("reviewer")},
	}
}

// roundIssue is roundKey with a plan of three tasks (roundSteps): a, whose steps are each role's
// first agent's, running at the step at place aAt, b, whose steps are each role's second agent's,
// at the step at place bAt, each on a branch of its own, and c, which needs both and waits.
// The record stands at the phase its tasks derive (issuePhaseOfTasks), with a's and b's steps as
// its running steps (record.RunningOf).
func roundIssue(t *testing.T, aAt, bAt int) (record.Issue, *record.StoredPlan) {
	t.Helper()
	stored := &record.StoredPlan{
		Tasks: []record.PlanTask{
			{Task: "a", State: record.TaskRunning, Place: stepPlace(aAt), Branch: "legion/" + roundKey + ".a"},
			{Task: "b", State: record.TaskRunning, Place: stepPlace(bAt), Branch: "legion/" + roundKey + ".b"},
			{Task: "c", Needs: []string{"a", "b"}, State: record.TaskWaiting},
		},
		Steps: map[string][]record.PlanStep{"a": roundSteps("a", 1), "b": roundSteps("b", 2), "c": roundSteps("c", 3)},
	}
	at, hold := issuePhaseOfTasks(walksOf(roundKey, stored))
	issue := record.Issue{Key: roundKey, Project: "legion", Phase: at, Hold: hold, Generation: 1}
	var running []pods.RunningRow
	for _, task := range stored.Tasks[:2] {
		step := stored.Steps[task.Task][task.Place.Position-1]
		running = append(running, pods.RunningRow{Task: task.Task, Kind: record.PlaceStep, Position: task.Place.Position, Role: step.Role,
			Agent: string(step.Agent), At: step.Position})
	}
	issue.Running = record.RunningOf(record.PhaseCopy{Phase: at, Hold: hold}, true, running)
	return issue, stored
}

// A start of the reviewer that names no round of its own (a wake, a start for news) is told the
// round of its own task (RoundTask): where claims go by task, the reviewed commit and the entry
// of the reviewer's row where that task stands, at the phase that task stands in; never the
// reviewer's row now, which is the row of whichever task's reviewer entered last, nor the phase
// the issue stands in, which is the phase of whichever running task comes first in today's order.
// The start's task is the plan task it names, else the task whose step the agent of its claim runs,
// else the task whose reviewer's step the plan names that agent for. On roundKey's plan, a's
// reviewer reviewed head-a at entry 1 and b's reviewer-2 head-b at entry 2. With both tasks at
// their reviewer's step, a wake of a's reviewer and a's start for news name head-a and entry 1, and
// a wake of b's reviewer-2 names head-b and entry 2. With b back at its tester's step, the issue
// stands in testing, and a wake of a's reviewer still names head-a and entry 1, while a wake of b's
// reviewer-2 names none for both, since b stands in testing. A plan of one task and a run with no
// plan rows name the round of the reviewer's row now at the issue's phase, as before: here a's
// one task, whose reviewer's row now is the row of a step a later version took off a's line.
//
// The fault it catches is a round selected for the role across tasks at the issue's phase.
// The control is roundTaskOnPlan selecting record.RoleEntryRun from EntryRuns instead of its
// RunOfEntry/RunOfClaim/task selector, then using standing.Phase instead of the selected scope's
// phase: a's starts name b's head-b and entry 2, and a's wake while b tests names no round.
func TestAReviewersStartNamesTheRoundOfItsOwnTask(t *testing.T) {
	t.Parallel()
	reviewer2 := agentClaim(t, roundKey, "reviewer-2")
	reviewer := func(task string, place int, entry int64, head string) record.PhaseRow {
		n := 1
		if task == "b" {
			n = 2
		}
		worker := agentClaim(t, roundKey, roundSteps(task, n)[2].Agent)
		return record.PhaseRow{Issue: roundKey, Role: claim.RoleReviewer, Claim: worker, StepTask: task, StepPlace: place, Entry: entry,
			EntryTask: "Review " + task + ".", ReviewedHead: head,
			Reviews: map[claim.Token]record.ReviewRead{worker: {Head: head, Entry: entry}}}
	}
	const wake = "Your pod came back."
	own := record.SuperviseRequest{Op: "start", Role: claim.RoleReviewer, Task: wake}
	second := own
	second.Claim = reviewer2
	news := record.SuperviseRequest{Op: "start", Role: claim.RoleReviewer, Task: "The approved spec moved.", PlanTask: "a",
		Phase: phase.Reviewing, News: true}
	rows := []record.PhaseRow{reviewer("a", 3, 1, "head-a"), reviewer("b", 3, 2, "head-b")}
	for _, tc := range []struct {
		name     string
		aAt, bAt int
		start    record.SuperviseRequest
		round    string
	}{
		{"a wake of a's reviewer, whose entry came first", 3, 3, own, reviewround.RoundSentence("head-a")},
		{"a wake of b's reviewer-2, whose entry came last", 3, 3, second, reviewround.RoundSentence("head-b")},
		{"a start for news of a's reviewer's step", 3, 3, news, reviewround.RoundSentence("head-a")},
		{"a wake of a's reviewer while b's tester stands first", 3, 2, own, reviewround.RoundSentence("head-a")},
		{"a wake of b's reviewer-2 while b stands at its tester's step", 3, 2, second, reviewround.RoundSentence("")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue, stored := roundIssue(t, tc.aAt, tc.bAt)
			got, err := RoundTask(context.Background(), nil, taskRecordsAt(t, issue, stored, rows), roundKey, &tc.start)
			if err != nil {
				t.Fatalf("RoundTask: %v", err)
			}
			if want := tc.start.Task + tc.round; got != want {
				t.Errorf("the reviewer of %s standing in %s is told %q, want %q", roundKey, issue.Phase, got, want)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		stored *record.StoredPlan
		rows   []record.PhaseRow
		round  string
	}{
		{"a plan of one task", &record.StoredPlan{
			Tasks: []record.PlanTask{{Task: "a", State: record.TaskRunning, Place: stepPlace(3)}},
			Steps: map[string][]record.PlanStep{"a": roundSteps("a", 1)},
		}, []record.PhaseRow{reviewer("a", 3, 1, "head-a"), reviewer("a", 4, 2, "head-later")}, reviewround.RoundSentence("head-a")},
		{"a run with no plan rows", nil, []record.PhaseRow{reviewer(defaultTask, 5, 2, "head-x"), reviewer(defaultTask, 5, 1, "head-y")},
			reviewround.RoundSentence("head-x")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := record.Issue{Key: roundKey, Project: "legion", Phase: phase.Reviewing, Generation: 1}
			var running []pods.RunningRow
			if tc.stored != nil {
				running = []pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 3, Role: "reviewer", Agent: "reviewer", At: 3}}
			}
			issue.Running = record.RunningOf(record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}, tc.stored != nil, running)
			got, err := RoundTask(context.Background(), nil, taskRecordsAt(t, issue, tc.stored, tc.rows), roundKey, &own)
			if err != nil {
				t.Fatalf("RoundTask: %v", err)
			}
			if want := wake + tc.round; got != want {
				t.Errorf("the reviewer of %s is told %q, want %q, as before", roundKey, got, want)
			}
		})
	}
}

// A review step of a role the plan defines reads the commit from the stored run selected by claim,
// task and entry, and from that run's recorded type, through its agent's review history. Another
// task's report row, a later plan type, or an already named task must not add a sentence.
func TestAPlanRolesReviewNamesOnlyTheRoundOfItsSelectedRun(t *testing.T) {
	t.Parallel()
	const work = "Review the task."
	for _, tc := range []struct {
		name        string
		bAt         int
		start       record.SuperviseRequest
		testing     bool
		planChanged bool
		want        string
	}{
		{name: "the first claim", bAt: 3,
			start: record.SuperviseRequest{Role: "critic", Claim: agentClaim(t, roundKey, "reviewer"), Task: work},
			want:  work + reviewedPartOf(stepCommitX)},
		{name: "the second claim", bAt: 3,
			start: record.SuperviseRequest{Role: "critic", Claim: agentClaim(t, roundKey, "reviewer-2"), Task: work},
			want:  work + reviewedPartOf(stepCommitY)},
		{name: "news of the first task while the second tests", bAt: 2,
			start: record.SuperviseRequest{Role: "critic", PlanTask: "a", News: true, Task: work},
			want:  work + reviewedPartOf(stepCommitX)},
		{name: "the second task left its review step", bAt: 2,
			start: record.SuperviseRequest{Role: "critic", Claim: agentClaim(t, roundKey, "reviewer-2"), Task: work},
			want:  work},
		{name: "a claim and entry of another task", bAt: 3,
			start: record.SuperviseRequest{Role: "critic", Claim: agentClaim(t, roundKey, "reviewer"), PlanTask: "b", Entry: 1, Task: work},
			want:  work},
		{name: "a stored testing type names no review", bAt: 3, testing: true,
			start: record.SuperviseRequest{Role: "critic", Claim: agentClaim(t, roundKey, "reviewer"), Task: work},
			want:  work},
		{name: "a review run keeps its type after the plan changes", bAt: 3, planChanged: true,
			start: record.SuperviseRequest{Role: "critic", Claim: agentClaim(t, roundKey, "reviewer"), Task: work},
			want:  work + reviewedPartOf(stepCommitX)},
		{name: "a testing run does not become a review", bAt: 3, testing: true, planChanged: true,
			start: record.SuperviseRequest{Role: "critic", Claim: agentClaim(t, roundKey, "reviewer"), Task: work},
			want:  work},
		{name: "an already named task", bAt: 3,
			start: record.SuperviseRequest{Role: "critic", Claim: agentClaim(t, roundKey, "reviewer"),
				Task: work + reviewedPartOf(stepCommitX), RoundNamed: true},
			want: work + reviewedPartOf(stepCommitX)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue, stored := roundIssue(t, 3, tc.bAt)
			for _, steps := range stored.Steps {
				steps[2].Role = "critic"
				if tc.testing {
					steps[2].Type = "testing"
				}
			}
			issue.Phase, issue.Hold = issuePhaseOfTasks(walksOf(roundKey, stored))
			for i := range issue.Running {
				if issue.Running[i].Role == claim.RoleReviewer {
					issue.Running[i].Role, issue.Running[i].Phase = "critic", phase.Step
				}
			}
			first, second := agentClaim(t, roundKey, "reviewer"), agentClaim(t, roundKey, "reviewer-2")
			rows := []record.PhaseRow{
				{Issue: roundKey, Role: "critic", Claim: first, StepTask: "a", StepPlace: 3,
					Entry: 1, EntryTask: work, ReviewedHead: stepCommitX,
					Reviews: map[claim.Token]record.ReviewRead{first: {Head: stepCommitX, Entry: 1}}},
				{Issue: roundKey, Role: "critic", Claim: second, StepTask: "b", StepPlace: 3,
					Entry: 2, EntryTask: work, ReviewedHead: stepCommitY,
					Reviews: map[claim.Token]record.ReviewRead{second: {Head: stepCommitY, Entry: 2}}},
			}
			records := taskRecordsAt(t, issue, stored, rows)
			if tc.planChanged {
				for _, steps := range records.plan.Steps {
					if tc.testing {
						steps[2].Type = "review"
					} else {
						steps[2].Type = "testing"
					}
				}
			}
			got, err := RoundTask(t.Context(), nil, records, roundKey, &tc.start)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("the selected custom run's task = %q, want %q", got, tc.want)
			}
		})
	}
}
