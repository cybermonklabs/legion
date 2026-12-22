package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// rangeRecords keeps report decisions in memory while the store owns run identities and entries.
// Its transaction stays open for the case, so every start and entry read uses the same fixture.
type rangeRecords struct {
	taskRecords
	issue record.Issue
	plan  *record.StoredPlan
	rows  []record.PhaseRow
}

func (s *rangeRecords) Issue(context.Context, pgx.Tx, string) (*record.Issue, error) {
	issue := s.issue
	return &issue, nil
}

func (s *rangeRecords) Plan(context.Context, pgx.Tx, string, uint64) (*record.StoredPlan, error) {
	return s.plan, nil
}

func (s *rangeRecords) Phases(context.Context, pgx.Tx, string) ([]record.PhaseRow, error) {
	return slices.Clone(s.rows), nil
}

func (s *rangeRecords) PutPhase(_ context.Context, _ pgx.Tx, row record.PhaseRow) error {
	at := slices.IndexFunc(s.rows, func(kept record.PhaseRow) bool {
		return kept.Issue == row.Issue && kept.Role == row.Role && kept.StepTask == row.StepTask && kept.StepPlace == row.StepPlace
	})
	if at < 0 {
		s.rows = append(s.rows, row)
		return nil
	}
	s.rows[at] = row
	return nil
}

func (s *rangeRecords) ClaimSession(context.Context, pgx.Tx, claim.Token) (string, plan.AgentID, error) {
	return "", "", nil
}

func (s *rangeRecords) BaselineAgentTold(context.Context, pgx.Tx, string, record.ToldAgent, string, time.Time) error {
	return nil
}

func (s *rangeRecords) AssignmentsFor(context.Context, pgx.Tx, []string) (map[string][]record.Assignment, error) {
	return nil, nil
}

func (s *rangeRecords) Enqueue(context.Context, pgx.Tx, record.OutboxRow) error {
	return nil
}

// rangeSteps is task's steps, one of each of roles in their order from place 1, each worked by its
// role's n-th agent, named as roundSteps names them.
func rangeSteps(task string, n int, roles ...string) []record.PlanStep {
	steps := make([]record.PlanStep, len(roles))
	for i, role := range roles {
		agent, typ := claim.Agent(role), plan.TypeReview
		if n > 1 {
			agent = claim.Agent(fmt.Sprintf("%s-%d", role, n))
		}
		if role == "implementer" {
			typ = plan.TypeImplementation
		}
		steps[i] = record.PlanStep{Task: task, Position: i + 1, Role: role, Type: typ, Agent: agent}
	}
	return steps
}

// rangeRig drives roundKey's run through rangeRecords: the start of each step of its tasks
// (startsAt) and the deciding review of each review step (decides).
type rangeRig struct {
	t       *testing.T
	engine  *Engine
	records *rangeRecords
}

// newRangeRig runs three tasks: a and b start independently, and c waits for both.
// Each task uses its own branch and the agents its stored steps name.
func newRangeRig(t *testing.T, aSteps []record.PlanStep) *rangeRig {
	t.Helper()
	records := &rangeRecords{
		issue: record.Issue{Key: roundKey, Project: "legion", Generation: 1, Tree: roundKey},
		plan: &record.StoredPlan{
			Tasks: []record.PlanTask{
				{Task: "a", State: record.TaskRunning, Place: stepPlace(1), Branch: "legion/" + roundKey + ".a"},
				{Task: "b", State: record.TaskRunning, Place: stepPlace(1), Branch: "legion/" + roundKey + ".b"},
				{Task: "c", Needs: []string{"a", "b"}, State: record.TaskWaiting},
			},
			Steps: map[string][]record.PlanStep{
				"a": aSteps,
				"b": rangeSteps("b", 2, "implementer", "reviewer"),
				"c": rangeSteps("c", 3, "implementer", "reviewer"),
			},
		},
	}
	records.taskRecords = taskRecordsAt(t, records.issue, records.plan, nil)
	records.plan = records.taskRecords.plan
	r := &rangeRig{t: t, engine: New(records, Config{ReviewAppLogin: testReviewApp}, slog.New(slog.DiscardHandler), testCore), records: records}
	r.stands()
	return r
}

// stands puts the issue where its tasks put it (issuePhaseOfTasks).
func (r *rangeRig) stands() {
	r.t.Helper()
	r.records.issue.Phase, r.records.issue.Hold = issuePhaseOfTasks(walksOf(roundKey, r.records.plan))
}

// scope is the scope of task where it stands (scopeOn).
func (r *rangeRig) scope(task string) TaskScope {
	r.t.Helper()
	s, ok := scopeOn(r.records.issue, r.records.plan, task)
	if !ok {
		r.t.Fatalf("the scope of task %s of %s: held %t", task, roundKey, ok)
	}
	return s
}

// startsAt moves task to its step at place and starts that step, as a move into it does: the raise
// of the entry of the step's role (Engine.enter), which stores the task the step's worker is sent,
// from the phase the task left, by a move back where place is before the place it left, and from
// no phase for the task's first start, at the place it already stands at. It answers the entry
// raised and that task.
func (r *rangeRig) startsAt(task string, place int) (int64, string) {
	r.t.Helper()
	at := slices.IndexFunc(r.records.plan.Tasks, func(row record.PlanTask) bool { return row.Task == task })
	left := r.scope(task)
	from, back := left.placedAt(), place < left.walk.Place.Position
	if place == left.walk.Place.Position {
		from = ""
	}
	r.records.plan.Tasks[at].Place = stepPlace(place)
	if err := r.records.Store.MoveTask(r.t.Context(), r.records.tx, r.records.plan.Tasks[at].ID, stepPlace(place), record.TaskRunning); err != nil {
		r.t.Fatal(err)
	}
	r.stands()
	s := r.scope(task)
	role := claim.Role(s.walk.Steps[place-1].Role)
	// The start applies its core event in the records' transaction, under the runner's context of it
	// (taskRecords.scoped), as a fact's start does in the fact's transaction.
	entry, sent, err := r.engine.enter(r.engine.OpenFact(r.records.scoped), r.records.tx, &s, role, fmt.Sprintf("Work on step %d of %s.", place, task), from, back, nil, taskPull{})
	if err != nil {
		r.t.Fatal(err)
	}
	return entry, sent
}

// reviewStarts starts task's review step at place (startsAt) and fails the test unless the task its
// reviewer is sent ends with the round's sentence naming reviewed, `none` for "", as the commit the
// review before it read, and unless a start of that reviewer queued for news of task names the same
// round (RoundTask). what names the start, and names the commits by their names in the failure.
func (r *rangeRig) reviewStarts(what, task string, place int, reviewed string, names map[string]string) {
	r.t.Helper()
	_, sent := r.startsAt(task, place)
	named := func(task string) string {
		_, sentences, _ := reviewround.Split(task)
		for head, name := range names {
			sentences = strings.ReplaceAll(sentences, head, name)
		}
		return sentences
	}
	round := reviewround.RoundSentence(reviewed)
	if !strings.HasSuffix(sent, round) {
		r.t.Errorf("%s is sent a task naming %q, want %q", what, named(sent), named(round))
	}
	news := record.SuperviseRequest{Op: "start", Role: claim.RoleReviewer, Task: "The approved spec moved.", PlanTask: task,
		Phase: phase.Reviewing, News: true}
	told, err := RoundTask(context.Background(), r.records.tx, r.records, roundKey, &news)
	if err != nil {
		r.t.Fatalf("RoundTask: %v", err)
	}
	if want := news.Task + round; told != want {
		r.t.Errorf("a start for news of %s's reviewer after %s names %q, want %q", task, what, named(told), named(round))
	}
}

// decides records the reviewer's own review of the entry of task's review step that stands, of
// state at head, on the reviewer's row where task stands (phaseRowOn), as the workflow core records
// it since INFRA-3570 S3 (decideEach, which Save persists): the round's decision, at the head the
// daemon recorded with it (reviewHead), and, since the review App's review is of the entry that
// stands (its submission names the run's entry), that head as the commit the review read and the
// reviewing claim's read of it, alone. The reviewing claim is the one the entry's run names, each
// task's reviewer its own: the core keys a review's read by the review's claim, which must be the
// reviewer's of the task (approval.go's reviewerClaim). The review's handler then moves the task on
// its decision, which the next startsAt of the test makes.
func (r *rangeRig) decides(task, state, head string) {
	r.t.Helper()
	s := r.scope(task)
	reviewer := phaseRowIn(r.records.rows, s.issue, s.walk, claim.RoleReviewer)
	run, err := r.engine.entryRunOn(r.t.Context(), r.records.tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		r.t.Fatal(err)
	}
	reviewing := run.Claim
	review := intake.PullRequestReview{State: state, Author: testReviewApp,
		Body: "The review of " + task + ".", Submitted: submittedAt(reviewing, head, run.Entry.Entry)}
	run, _, err = r.records.Store.EndRun(r.t.Context(), r.records.tx, run.Ref, head)
	if err != nil {
		r.t.Fatal(err)
	}
	run = legacyReviewEndRecord(run, head, "ses-reviewer")
	if state == "approved" {
		run.Kept.Result = new(string(ResultPassed))
	}
	body, err := json.Marshal(run.Kept)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.records.tx.Exec(r.t.Context(), `update step_starts set record = $7
		where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
		run.Ref.Issue(), int64(run.Ref.Generation()), run.Ref.Task().String(), run.Ref.Kind(), run.Ref.Position(), run.Ref.Starts(), body); err != nil {
		r.t.Fatal(err)
	}
	reviewer.Decision = &record.ReviewDecision{State: state, Body: review.Body, Head: r.engine.reviewHead(review)}
	reviewer.ReviewedHead = reviewer.Decision.Head
	reviewer.Reviews = maps.Clone(reviewer.Reviews)
	if reviewer.Reviews == nil {
		reviewer.Reviews = map[claim.Token]record.ReviewRead{}
	}
	reviewer.Reviews[reviewing] = record.ReviewRead{Head: reviewer.Decision.Head, Entry: run.Entry.Entry}
	if err := r.records.PutPhase(context.Background(), nil, reviewer); err != nil {
		r.t.Fatal(err)
	}
}

// A review step is given the commit the newest deciding review of its own task read, among every
// review step of that task, at any place, and a review of another task never changes it
// (record.PhaseRow.ReviewedHead, which the raise of a review step's entry writes on the row it
// raises where claims go by task, Engine.stepRunRow, and which the task the start stores names,
// namingTheReviewRound). On roundKey's plan of several tasks, each start of a review step raises
// its entry (Engine.enter) and each deciding review is the reviewer's own review of the entry that
// stands, recorded on its row as the engine's review records it.
//
//   - (a) Tasks a and b are each `implementer reviewer`. a's reviewer requests changes at Xa, then
//     b's reviewer, entered after that, at Xb, pushed after Xa. Each implementer pushes, and each
//     review step starts again: the second review of a names Xa and the second review of b names
//     Xb, and the first review of each names none.
//   - (b) Task a is `implementer reviewer implementer reviewer`, the steps the phases rows key at
//     places 2 and 4 (StepTask, StepPlace). a's review at place 2 approves X, b's review at Xb comes
//     between, and the first run of a's review at place 4 names X.
//   - (c) Then a's review at place 4 requests changes at Y, b's review at Z comes between, and the
//     next run of a's review at place 4 names Y.
//
// A start for news of the reviewer of each task names the round its start's task names
// (RoundTask), as every reader of the round reads the reviewer's row where the task stands.
//
// The first control is stepRunRow dropping run.Ref.Task().String() == w.Task from its latest
// reviewer-run selection and reading the previous report with latest.Ref.Task().String()
// instead of w.Task. That reads the last review of the issue instead of this task, so the second
// review of a in (a) names Xb. The second control keeps task selection but assigns
// row.ReviewedHead = phaseRowIn(rows, issue, w, role).ReviewedHead instead of the report of the
// selected latest run. That reads only the current place, so a's first review at place 4 in (b) names none.
func TestEachTasksReviewGetsTheCommitOfItsOwnLastReview(t *testing.T) {
	t.Parallel()
	xa, xb, x, y, z := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40),
		strings.Repeat("e", 40)
	names := map[string]string{xa: "Xa", xb: "Xb", x: "X", y: "Y", z: "Z"}
	rowB := func(r *rangeRig) {
		r.startsAt("a", 1)
		r.reviewStarts("the review of a at place 2", "a", 2, "", names)
		r.decides("a", "approved", x)
		r.startsAt("b", 1)
		r.reviewStarts("the first review of b", "b", 2, "", names)
		r.decides("b", "changes_requested", xb)
		r.startsAt("a", 3)
		r.reviewStarts("the first run of the review of a at place 4", "a", 4, x, names)
	}
	for _, row := range []struct {
		name   string
		aSteps []record.PlanStep
		run    func(r *rangeRig)
	}{
		{"(a) tasks a and b each implementer reviewer", rangeSteps("a", 1, "implementer", "reviewer"), func(r *rangeRig) {
			r.startsAt("a", 1)
			r.startsAt("b", 1)
			r.reviewStarts("the first review of a", "a", 2, "", names)
			r.decides("a", "changes_requested", xa)
			r.reviewStarts("the first review of b", "b", 2, "", names)
			r.decides("b", "changes_requested", xb)
			r.startsAt("a", 1)
			r.reviewStarts("the second review of a", "a", 2, xa, names)
			r.startsAt("b", 1)
			r.reviewStarts("the second review of b", "b", 2, xb, names)
		}},
		{"(b) task a's review at place 4 after its review at place 2 and b's between",
			rangeSteps("a", 1, "implementer", "reviewer", "implementer", "reviewer"), rowB},
		{"(c) the next run of a's review at place 4 after it requested changes",
			rangeSteps("a", 1, "implementer", "reviewer", "implementer", "reviewer"), func(r *rangeRig) {
				rowB(r)
				r.decides("a", "changes_requested", y)
				r.startsAt("b", 1)
				r.reviewStarts("the second review of b", "b", 2, xb, names)
				r.decides("b", "changes_requested", z)
				r.startsAt("a", 3)
				r.reviewStarts("the next run of the review of a at place 4", "a", 4, y, names)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(newRangeRig(t, row.aSteps))
		})
	}
}
