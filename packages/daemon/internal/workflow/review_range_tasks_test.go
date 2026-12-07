package workflow

import (
	"context"
	"fmt"
	"log/slog"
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

// rangeRecords is a record.Store holding one issue, the plan of its run and its phases rows, each
// row kept under the key the phases table gives it (its issue, its role and the step it runs,
// StepTask and StepPlace). It answers what the raise of a step's entry reads and writes
// (Engine.enter): the rows (Phases, PutPhase), and of the step's agent and its run no session
// (ClaimSession), no group (AssignmentsFor) and no open run (StepRuns), keeping nothing of the
// agent's record of the design (BaselineAgentTold), the count of the step's starts
// (RaiseStepStarts) or the step's record (Enqueue). A reviewer's start queued for news of a task
// (ReviewerTask) reads the issue and the plan too (Issue, Plan). Every other method is the
// embedded store's, nil here: a reader that calls one fails the test.
type rangeRecords struct {
	record.Store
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

func (s *rangeRecords) StepRuns(context.Context, pgx.Tx, []string) ([]record.IssueStepRun, error) {
	return nil, nil
}

func (s *rangeRecords) AssignmentsFor(context.Context, pgx.Tx, []string) (map[string][]record.Assignment, error) {
	return nil, nil
}

func (s *rangeRecords) RaiseStepStarts(_ context.Context, _ pgx.Tx, _ string, _ record.StepPlace,
	run func(starts int64) record.StepRecord) (record.StepRecord, error) {
	return run(1), nil
}

func (s *rangeRecords) Enqueue(context.Context, pgx.Tx, record.OutboxRow) error {
	return nil
}

// rangeReviewer is the key of the one agent that works the review steps of every task of the rig's
// plan. A key's steps are one agent in every task (record.NameAgents), and plan.Supported refuses a
// key only on two roles of one task (plan's stepReasons), so a plan can name one key in two tasks.
const rangeReviewer = "r"

// rangeSteps is task's steps, one of each of roles in their order from place 1: each review step
// worked by the agent of the key rangeReviewer, which takes the role's own name as the first agent
// of the role (record.NameAgents), and each other step by its role's n-th agent, named as
// roundSteps names them.
func rangeSteps(task string, n int, roles ...string) []record.PlanStep {
	steps := make([]record.PlanStep, len(roles))
	for i, role := range roles {
		agent, key, typ := claim.Agent(role), "", plan.TypeReview
		switch {
		case role == "reviewer":
			key = rangeReviewer
		case n > 1:
			agent = claim.Agent(fmt.Sprintf("%s-%d", role, n))
		}
		if role == "implementer" {
			typ = plan.TypeImplementation
		}
		steps[i] = record.PlanStep{Task: task, Position: i + 1, Role: role, Type: typ, AgentKey: key, Agent: agent}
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

// newRangeRig is roundKey running a plan of three tasks, so claims go by task
// (record.ClaimsByTask): a, whose steps are aSteps, and b, whose steps are `implementer reviewer`,
// b's implementer the role's second agent and the review steps of both the one agent of the key
// rangeReviewer (rangeSteps), each task on a branch of its own and standing at its first step, and
// c, which needs both and waits.
func newRangeRig(t *testing.T, aSteps []record.PlanStep) *rangeRig {
	t.Helper()
	records := &rangeRecords{
		issue: record.Issue{Key: roundKey, Project: "legion", Generation: 1, Tree: roundKey, ClaimsByTask: true},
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
	r := &rangeRig{t: t, engine: New(records, Config{ReviewAppLogin: testReviewApp}, slog.New(slog.DiscardHandler)), records: records}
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
	from, back := left.issue.Phase, place < left.walk.Place.Position
	if place == left.walk.Place.Position {
		from = ""
	}
	r.records.plan.Tasks[at].Place = stepPlace(place)
	r.stands()
	s := r.scope(task)
	role := claim.Role(s.walk.Steps[place-1].Role)
	var entry int64
	var sent string
	inNoTx(r.t, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, sent, err = r.engine.enter(r.engine.OpenFact(ctx), tx, &s, role, fmt.Sprintf("Work on step %d of %s.", place, task), from, back, nil)
		return err
	})
	return entry, sent
}

// reviewStarts starts task's review step at place (startsAt) and fails the test unless the task its
// reviewer is sent ends with the round's two sentences naming reviewed, `none` for "", as the
// commit the review before it read, and the entry the start raised, and unless a start of that
// reviewer queued for news of task names the same round (ReviewerTask). what names the start, and
// names the commits by their names in the failure.
func (r *rangeRig) reviewStarts(what, task string, place int, reviewed string, names map[string]string) {
	r.t.Helper()
	entry, sent := r.startsAt(task, place)
	named := func(task string) string {
		_, sentences, _ := reviewround.Split(task)
		for head, name := range names {
			sentences = strings.ReplaceAll(sentences, head, name)
		}
		return sentences
	}
	round := reviewround.Sentences(reviewed, entry)
	if !strings.HasSuffix(sent, round) {
		r.t.Errorf("%s is sent a task naming %q, want %q", what, named(sent), named(round))
	}
	news := record.SuperviseRequest{Op: "start", Role: claim.RoleReviewer, Task: "The approved spec moved.", PlanTask: task,
		Phase: phase.Reviewing, News: true}
	told, err := ReviewerTask(context.Background(), nil, r.records, roundKey, &news)
	if err != nil {
		r.t.Fatalf("ReviewerTask: %v", err)
	}
	if want := news.Task + round; told != want {
		r.t.Errorf("a start for news of %s's reviewer after %s names %q, want %q", task, what, named(told), named(round))
	}
}

// decides records the reviewer's own review of the entry of task's review step that stands, of
// state at head, as the engine's review of it records it (Engine.review) on the reviewer's row
// where task stands (phaseRowOn): the round's decision, at the head its Legion footer names
// (reviewHead), and that head as the commit the review read, which a review of the entry that
// stands moves (reviewedCommitStays). The review's handler then moves the task on its decision,
// which the next startsAt of the test makes.
func (r *rangeRig) decides(task, state, head string) {
	r.t.Helper()
	s := r.scope(task)
	reviewer := phaseRowIn(r.records.rows, s.issue, s.walk, claim.RoleReviewer)
	review := intake.PullRequestReview{State: state, Author: testReviewApp,
		Body: reviewBodyOfEntry("The review of "+task+".", "ses-reviewer", head, reviewer.Entry)}
	if why := reviewedCommitStays(review, reviewer); why != "" {
		r.t.Fatalf("the review of %s at %s moves no commit: %s", task, head, why)
	}
	reviewer.Decision = &record.ReviewDecision{State: state, Body: review.Body, Head: r.engine.reviewHead(review)}
	reviewer.ReviewedHead = reviewer.Decision.Head
	if err := r.records.PutPhase(context.Background(), nil, reviewer); err != nil {
		r.t.Fatal(err)
	}
}

// A review step is given the commit the newest deciding review of its own task read, among every
// review step of that task, at any place, and a review of another task never changes it, though
// one agent works the review steps of both tasks (record.PhaseRow.ReviewedHead, which the raise of
// a review step's entry writes on the row it raises, Engine.stepRunRow, and which the task the
// start stores names, namingTheReviewRound). On roundKey's plan of several tasks, whose review
// steps are all the agent of one key (rangeReviewer), each start of a review step raises its entry
// (Engine.enter) and each deciding review is the reviewer's own review of the entry that stands,
// recorded on its row as the engine's review records it.
//
//   - (a) Tasks a and b are each `implementer reviewer`. The reviewer requests changes on a at Xa,
//     then on b, entered after that, at Xb, pushed after Xa. Each implementer pushes, and each
//     review step starts again: the second review of a names Xa and the second review of b names
//     Xb, and the first review of each names none.
//   - (b) Task a is `implementer reviewer implementer reviewer`, the steps the phases rows key at
//     places 2 and 4 (StepTask, StepPlace). a's review at place 2 approves X, the review of b at Xb
//     comes between, and the first run of a's review at place 4 names X.
//   - (c) Then a's review at place 4 requests changes at Y, the review of b at Z comes between, and
//     the next run of a's review at place 4 names Y.
//
// A start for news of the reviewer of each task names the round its start's task names
// (ReviewerTask), as every reader of the round reads the reviewer's row where the task stands.
//
// The faults it catches are the commit of the agent's newest review read across its tasks, not for
// the step's task (its control: stepRunRow's override of the reviewer's commit where claims go by
// task dropped, under which the first review of b in (a) names Xa and the second review of a names
// Xb, the agent's newest commit, read on the other task); and the commit read for the place of the
// step, not for the task (its control: that override's right side read as
// `phaseRowIn(rows, issue, w, role).ReviewedHead`, under which the first run of the review of a at
// place 4 in (b) names none). That the commit is the step's own agent's, never another agent's of
// the role, is the rule TestEachAgentOfTheReviewerIsNamedOnlyTheCommitItsOwnReviewsRead holds.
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
