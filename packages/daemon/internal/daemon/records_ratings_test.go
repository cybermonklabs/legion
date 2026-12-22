// The two reads of a project's work after a walk of three issues, through the whole daemon over
// the real Dispatch of this package's tests (ownerStepsRig, owner_steps_rig_test.go): the read of
// each issue's steps, GET /api/v1/issues/{key}/steps, and the read of the project's finished
// issues, GET /api/v1/projects/{key}/plans. A retro's rating is optional: each completion is taken,
// with a rating or without one, and the reads hold the rating of each retro that gave one and no
// other.
package daemon

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Check v-records of the Verification document (version 104): three issues of one project run to
// done with one merge each, two on a plan their owner gives and one on the project's default
// steps (vRecordsRows). The retro of one owner's plan gives no rating; each other retro gives a
// rating with a reason, and the tester's completion of the other owner's plan, which is no retro,
// carries a rating and a reason of the right form too. The default steps' issue walks one review
// that requests changes, so its count of failed steps and its attempts after the first are read.
// Each completion is taken: the walk fails at the first one the daemon refuses, naming its row and
// its step, so bringing back either old refusal of a rating (PLAN_RATING_REQUIRED for a retro with
// none, PLAN_RATING_UNEXPECTED for a rating on another completion) fails the walk there. Then the
// read of each issue lists its plan's one task and each step that ran, with its role, type, agent,
// model, attempt, start, end and result and the generation of its plan, and the retro's rating and
// reason where the retro gave one and on no other record; the read of the project lists the three,
// newest close first, each with its plan, its time, its count of failed steps and the rating of the
// retro that gave one, on that retro's record (vRecordsHold).
//
// The check names the pull request each step ran on as well. This daemon writes none onto a step's
// record, so the read lists none for any run: cybermonklabs/legion#11049, "each step record names
// the pull request its run worked on", writes it, and adds that one assertion to this test, a case
// of recordsHold.
//
// The check runs one more case where the build carries several merges (p-several-merges): an owner
// plan with two merges, one of whose retros gives no rating. It is one more row of vRecordsRows once
// a plan can carry it; today plan.Supported refuses a plan with more than one task that no task
// needs, or more than one task that merges.
//
// The control deletes the record of one step that ran, the rated tester's, from Dispatch's store,
// its node and its tuples, and the same assertion must then fail on that issue's read, naming the
// missing record.
func TestTheTwoReadsHoldEachStepAndEachGivenRating(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), len(vRecordsRows), config.Project{})
	walks := make([]vRecordsWalk, len(vRecordsRows))
	for place, row := range vRecordsRows {
		r.on(r.issues[place].key)
		walks[place] = r.walkVRecords(row)
	}
	var last error
	if !testwait.Holds(stepRecordsWait, time.Second, func() bool { last = r.vRecordsHold(walks); return last == nil }) {
		t.Fatalf("within %s the two reads of %s do not hold: %v", stepRecordsWait, r.cfg.Project, last)
	}

	t.Run("control", func(t *testing.T) {
		rated := walks[1]
		read, err := r.readStepsOf(rated.key)
		if err != nil {
			t.Fatalf("read %s's steps before the delete: %v", rated.key, err)
		}
		place := slices.Index(rated.steps, rated.ratedStep) + 1
		deleted := read.find("step", place, 1)
		if place == 0 || deleted.ID == "" {
			t.Fatalf("row %s's read holds no record of its rated step %q at step %d attempt 1, so the control deletes nothing", rated.name, rated.ratedStep, place)
		}
		r.deleteNode(deleted.ID)
		err = r.vRecordsHold(walks)
		if want := fmt.Sprintf("%s's read holds no record of step %d attempt 1", rated.key, place); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the assertion over the reads without the record of %s's %s = %v, want an error saying %q", rated.key, rated.ratedStep, err, want)
		}
	})
}

// vRecordsRow is one issue of TestTheTwoReadsHoldEachStepAndEachGivenRating: the steps of the plan
// its owner gives, one task a (nil for none: the issue then runs the project's default steps,
// ownerStepsDefault, as the task default); the step whose first run fails ("" for none: a review
// that requests changes, which returns the task to its implementer); the step whose completion
// carries rated, a rating of the right form, though it is no retro ("" for none); and the rating
// its retro gives (nil for none).
type vRecordsRow struct {
	name      string
	steps     []string
	fails     string
	ratedStep string
	rated     *record.PlanRating
	retro     *record.PlanRating
}

// vRecordsRows are the three issues of the walk, walked in this order, so the read of the project
// lists them in the reverse order, newest close first. Row B's tester rates the plan otherwise
// than its retro does, so a read that kept the tester's rating lists the wrong one.
var vRecordsRows = []vRecordsRow{
	{name: "A", steps: []string{"implementer", "reviewer"}},
	{name: "B", steps: []string{"implementer", "tester"}, ratedStep: "tester",
		rated: &record.PlanRating{Rating: 2, Reason: "The tester rates a plan it was given no say in."},
		retro: &record.PlanRating{Rating: 5, Reason: "The plan was the work, step for step."}},
	{name: "C", fails: "reviewer", retro: &record.PlanRating{Rating: 3, Reason: "The plan fit the work; the review sent it back once."}},
}

// vRecordsRun is one run of a step of a row's walk: its word, its place in the task from 1, its
// attempt, and whether it failed, returning the task to the place returnedTo.
type vRecordsRun struct {
	word       string
	place      int
	attempt    int
	failed     bool
	returnedTo int
}

// vRecordsRuns is each run of the steps of a task, in the order they run: each step once, and where
// the first run of fails fails, the steps again from the implementer's.
func vRecordsRuns(steps []string, fails string) []vRecordsRun {
	var runs []vRecordsRun
	attempts := make([]int, len(steps))
	for place := 0; place < len(steps); place++ {
		attempts[place]++
		run := vRecordsRun{word: steps[place], place: place + 1, attempt: attempts[place]}
		if run.word == fails && run.attempt == 1 {
			run.failed, run.returnedTo = true, slices.Index(steps, "implementer")+1
			place = run.returnedTo - 2
		}
		runs = append(runs, run)
	}
	return runs
}

// vRecordsWalk is one row walked to done: its issue, the task its records are of, the document of
// its owner's plan ("" for the default steps), the generation of its run and of its plan, its runs,
// and the records the read of its steps must hold.
type vRecordsWalk struct {
	vRecordsRow
	walkIssue
	task       string
	document   string
	generation uint64
	runs       []vRecordsRun
	records    []stepWant
}

// walkVRecords walks the walk's issue as row says, to done, and answers what the two reads must
// hold of it. The owner gives its plan, or none, and opens its gate; each run of its steps then
// ends as runStep ends it, but the one whose completion carries row's rating (ratedCompletion), and
// the implementer does the retro beside the merge (retroOf). The merge then ends the walk, which
// waits for the issue's close to reach Dispatch, so the next row closes after it there.
func (r *ownerStepsRig) walkVRecords(row vRecordsRow) vRecordsWalk {
	t := r.t
	t.Helper()
	w := vRecordsWalk{vRecordsRow: row, task: "a"}
	for _, issue := range r.issues {
		if issue.key == r.key {
			w.walkIssue = issue
		}
	}
	if row.steps == nil {
		w.steps, w.task = ownerStepsDefault, "default"
		r.openGate(phase.Planning)
	} else {
		w.document = r.givePlan(row.steps...)
		r.openGate(stepPhase(t, row.steps[0]))
	}
	if r.runsTogether() {
		t.Fatalf("row %s (%s): its steps %v run two steps together, and this walk ends each run alone", row.name, r.key, w.steps)
	}
	w.generation = r.d.state().Issues[r.key].Generation
	w.runs = vRecordsRuns(w.steps, row.fails)
	for place, run := range w.runs {
		next := r.lastStepInto()
		if place+1 < len(w.runs) {
			next = stepPhase(t, w.runs[place+1].word)
		}
		switch {
		case run.failed:
			r.runStep(run.word, answerFail, next)
		case run.word == row.ratedStep:
			r.ratedCompletion(row, next)
		default:
			r.runStep(run.word, answerPass, next)
		}
	}
	r.retroOf(row)
	r.merge()
	r.waitClosed()
	w.records = r.vRecordsWant(w)
	return w
}

// ratedCompletion is the run of row's rated step on the walk's issue, whose agent's completion
// carries row's rating and its reason beside what runStep's completion of that step carries, and
// must be taken; the issue then reaches next.
func (r *ownerStepsRig) ratedCompletion(row vRecordsRow, next phase.Phase) {
	t := r.t
	t.Helper()
	role, word, req := vRecordsCompletion(t, row.ratedStep)
	if role == claim.RoleImplementer && !r.github.opened(r.number) {
		r.github.open("legion/"+r.key, r.number)
	}
	score, reason := row.rated.Rating, row.rated.Reason
	req.PlanRating, req.PlanReason = &score, &reason
	c := r.worker(role)
	c.take()
	req.Report = r.report(c.session, word)
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("row %s (%s): the %s's completion of its step, carrying the rating %d with its reason, = %d %s, want 200: a completion that is no retro takes a rating and drops it",
			row.name, r.key, c.role, score, status, body)
	}
	c.endTurn()
	r.waitPhase(next)
}

// vRecordsCompletion is the role whose agent completes a run of step, the word of the handoff it
// writes, and its passing completion, as runStep sends it. A review ends at its decision and an
// acceptance at its sign-off, with no completion, so neither can carry a rating: the step fails the
// test.
func vRecordsCompletion(t *testing.T, step string) (claim.Role, string, api.HandoffCompleteRequest) {
	t.Helper()
	switch step {
	case "planner":
		return claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}
	case "implementer":
		return claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}
	case "tester":
		return claim.RoleTester, "test", testCompletion(stepRecordsHead)
	}
	t.Fatalf("the step %q ends with no completion of its agent's, so it carries no rating", step)
	return "", "", api.HandoffCompleteRequest{}
}

// retroOf is the implementer's retro beside the merge of the walk's issue, whose completion gives
// row's retro rating with its reason, or none, and must be taken; the issue stays in merging.
func (r *ownerStepsRig) retroOf(row vRecordsRow) {
	t := r.t
	t.Helper()
	c := r.worker(claim.RoleImplementer)
	c.take()
	if status, body := r.complete(c, r.retroCompletion(row.retro)); status != http.StatusOK {
		gives := "no rating"
		if row.retro != nil {
			gives = fmt.Sprintf("the rating %d with its reason", row.retro.Rating)
		}
		t.Fatalf("row %s (%s): the implementer's completion of the retro, giving %s, = %d %s, want 200", row.name, r.key, gives, status, body)
	}
	c.endTurn()
	r.waitPhase(phase.Merging)
}

// vRecordsWant is each record the read of w's steps must hold: one for each run of its steps, then
// the merge and the retro, each naming its owner exactly: the claim of the role that ran it, that
// claim's session and the model that answered it, and for the merge the merger's claim, whose pane
// never registers, with no session and no model.
func (r *ownerStepsRig) vRecordsWant(w vRecordsWalk) []stepWant {
	t := r.t
	t.Helper()
	own := func(role claim.Role) *stepOwner {
		c := r.claims[r.tokenOf(w.key, role)]
		if c == nil {
			t.Fatalf("row %s (%s): no %s ran, so the record of its run has no owner", w.name, w.key, role)
		}
		return &stepOwner{agent: string(c.token), session: c.session, model: c.model}
	}
	var want []stepWant
	for _, run := range w.runs {
		role, recorded, typ := vRecordsRole(t, run.word)
		got := stepWant{kind: "step", step: run.place, attempt: run.attempt, role: recorded, typ: typ, result: "passed", owner: own(role)}
		if run.failed {
			got.result, got.returnedTo = "failed", new(run.returnedTo)
		}
		want = append(want, got)
	}
	return append(want,
		stepWant{kind: "merge", step: 0, attempt: 1, role: "merger", result: "passed", owner: &stepOwner{agent: string(r.tokenOf(w.key, claim.RoleMerger))}},
		stepWant{kind: "retro", step: 0, attempt: 1, role: "implementer", result: "passed", owner: own(claim.RoleImplementer)})
}

// vRecordsRole is the claim that runs step, and the role and the type its record names.
func vRecordsRole(t *testing.T, step string) (claim.Role, string, string) {
	t.Helper()
	switch step {
	case "planner":
		return claim.RolePlanner, "planner", "planning"
	case "implementer":
		return claim.RoleImplementer, "implementer", "implementation"
	case "tester":
		return claim.RoleTester, "tester", "testing"
	case "reviewer":
		return claim.RoleReviewer, "reviewer", "review"
	case "acceptance:owner":
		return claim.RoleArchitect, "acceptance", "review"
	}
	t.Fatalf("the step %q runs as no role of this release", step)
	return "", "", ""
}

// vRecordsHold says whether the two reads hold the walks: the read of each walk's steps holds its
// records (recordsHold), and the read of the project holds the walks (vRecordsPlansHold), its time
// from that read of the walk's steps. The error names the first issue and what of it does not hold.
func (r *ownerStepsRig) vRecordsHold(walks []vRecordsWalk) error {
	reads := map[string]stepRecordsRead{}
	for _, w := range walks {
		read, err := r.readStepsOf(w.key)
		if err != nil {
			return fmt.Errorf("read %s's steps: %w", w.key, err)
		}
		if err := w.recordsHold(read); err != nil {
			return err
		}
		reads[w.key] = read
	}
	plans, err := r.readPlans()
	if err != nil {
		return fmt.Errorf("read the project's plans: %w", err)
	}
	return vRecordsPlansHold(plans, walks, reads)
}

// recordsHold says whether read, the read of w's steps, lists one task, w's, and in it exactly the
// records of w.records: each of that task and the generation of w's plan, started and ended no
// earlier, with its role, type, result and return, its owner's agent, session and model, and, on
// the retro alone, the rating and reason w's retro gave (none where it gave none). The attempt is
// read by the record's place among the runs of its step (find) and the count of the records. The
// error names w's issue and the first record that is missing or wrong.
func (w vRecordsWalk) recordsHold(read stepRecordsRead) error {
	if len(read.Tasks) != 1 || read.Tasks[0].Task != w.task {
		var tasks []string
		for _, task := range read.Tasks {
			tasks = append(tasks, task.Task)
		}
		return fmt.Errorf("%s's read lists the tasks %v, want its plan's one task %s", w.key, tasks, w.task)
	}
	for _, want := range w.records {
		got := read.find(want.kind, want.step, want.attempt)
		name := fmt.Sprintf("%s %d attempt %d", want.kind, want.step, want.attempt)
		var rating *record.PlanRating
		if want.kind == "retro" {
			rating = w.retro
		}
		switch {
		case got.ID == "":
			return fmt.Errorf("%s's read holds no record of %s", w.key, name)
		case got.Task != w.task || got.Role != want.role || got.Type != want.typ:
			return fmt.Errorf("%s's %s is task %q, role %q, type %q; want task %s, role %q, type %q", w.key, name, got.Task, got.Role, got.Type, w.task, want.role, want.typ)
		case got.Generation != w.generation:
			return fmt.Errorf("%s's %s is of generation %d, want %d, its plan's", w.key, name, got.Generation, w.generation)
		case got.StartedAt == nil || got.EndedAt == nil || got.EndedAt.Before(*got.StartedAt) || got.Result != want.result:
			return fmt.Errorf("%s's %s started %v, ended %v with result %q; want a start, an end no earlier and %q", w.key, name, got.StartedAt, got.EndedAt, got.Result, want.result)
		case (got.ReturnedTo == nil) != (want.returnedTo == nil) || got.ReturnedTo != nil && *got.ReturnedTo != *want.returnedTo:
			return fmt.Errorf("%s's %s returned to %v, want %v", w.key, name, got.ReturnedTo, want.returnedTo)
		case got.Agent != want.owner.agent || got.Session != want.owner.session || got.Model != want.owner.model:
			return fmt.Errorf("%s's %s names agent %q, session %q and model %q; want %q, %q and %q", w.key, name, got.Agent, got.Session, got.Model,
				want.owner.agent, want.owner.session, want.owner.model)
		case rating == nil && (got.Rating != nil || got.RatingReason != nil):
			return fmt.Errorf("%s's %s names the rating %v with the reason %v, want none", w.key, name, got.Rating, got.RatingReason)
		case rating != nil && (got.Rating == nil || got.RatingReason == nil || *got.Rating != rating.Rating || *got.RatingReason != rating.Reason):
			return fmt.Errorf("%s's %s names the rating %v with the reason %v, want %d %q", w.key, name, got.Rating, got.RatingReason, rating.Rating, rating.Reason)
		}
	}
	if got := len(read.records()); got != len(w.records) {
		return fmt.Errorf("%s's read holds %d records, want %d", w.key, got, len(w.records))
	}
	return nil
}

// vRecordsPlansHold says whether read, the read of the project, lists exactly the walks' issues,
// newest close first, which is the reverse of the walks' order, each closed with the title Dispatch
// was given for it and its own plan: the plan of its run (workflow.PlanID) at the generation of its
// records, the owner's document at version 1 with the one task a of its steps, or the default steps
// with no document; the rating and reason of its retro on the retro's record, or none where the
// retro gave none (and so none from a completion that is no retro); its count of failed runs; and
// its time, the earliest start and the latest end of the records of steps, its read of the walk's
// steps, and their difference in whole seconds. The error names the first issue that is missing or
// wrong.
func vRecordsPlansHold(read projectPlansRead, walks []vRecordsWalk, steps map[string]stepRecordsRead) error {
	if len(read.Issues) != len(walks) {
		return fmt.Errorf("the read lists %d finished issues, want %d", len(read.Issues), len(walks))
	}
	for place := 1; place < len(read.Issues); place++ {
		if before, after := read.Issues[place-1], read.Issues[place]; after.ClosedAt.After(before.ClosedAt) {
			return fmt.Errorf("%s closed at %s is listed after %s closed at %s, want the newest close first", after.Issue, after.ClosedAt, before.Issue, before.ClosedAt)
		}
	}
	for place, got := range read.Issues {
		w := walks[len(walks)-1-place]
		if got.Issue != w.key {
			return fmt.Errorf("the read lists %s in place %d, want %s: the walks closed in turn, so the newest close is the last walk's", got.Issue, place+1, w.key)
		}
		if err := w.planHolds(got); err != nil {
			return err
		}
		retro := steps[w.key].find("retro", 0, 1)
		switch {
		case w.retro == nil && len(got.Ratings) != 0:
			return fmt.Errorf("%s lists the ratings %+v, want none: its retro gave none", w.key, got.Ratings)
		case w.retro != nil && len(got.Ratings) != 1:
			return fmt.Errorf("%s lists the ratings %+v, want its retro's one rating %d", w.key, got.Ratings, w.retro.Rating)
		case w.retro != nil && (got.Ratings[0].Rating != w.retro.Rating || got.Ratings[0].Reason != w.retro.Reason):
			return fmt.Errorf("%s lists the rating %d %q, want its retro's %d %q", w.key, got.Ratings[0].Rating, got.Ratings[0].Reason, w.retro.Rating, w.retro.Reason)
		case w.retro != nil && (got.Ratings[0].StepID != retro.ID || got.Ratings[0].EndedAt == nil || retro.EndedAt == nil ||
			!got.Ratings[0].EndedAt.Equal(*retro.EndedAt)):
			return fmt.Errorf("%s lists its rating on the record %s ended %v, want the retro's record %s ended %v", w.key,
				got.Ratings[0].StepID, got.Ratings[0].EndedAt, retro.ID, retro.EndedAt)
		}
		failed := 0
		for _, run := range w.runs {
			if run.failed {
				failed++
			}
		}
		if got.FailedSteps != failed {
			return errors.New(failedStepsSay(w.key, got.FailedSteps, failed))
		}
		started, ended := steps[w.key].span()
		seconds := int64(ended.Sub(started) / time.Second)
		switch {
		case got.StartedAt == nil || got.EndedAt == nil || got.DurationSeconds == nil:
			return fmt.Errorf("%s lists started_at %v, ended_at %v and duration_seconds %v, want each", w.key, got.StartedAt, got.EndedAt, got.DurationSeconds)
		case !got.StartedAt.Equal(started) || !got.EndedAt.Equal(ended) || *got.DurationSeconds != seconds:
			return fmt.Errorf("%s lists %s to %s, %d seconds, want %s to %s, %d seconds, from its records", w.key, got.StartedAt, got.EndedAt,
				*got.DurationSeconds, started, ended, seconds)
		}
	}
	return nil
}

// planHolds says whether got, w's issue as the read of the project lists it, is closed with w's
// title and w's own plan: the plan of w's run at w's generation, from the owner's document at
// version 1 with the one task a of w's steps, or the default steps, from no document, as the one
// task default.
func (w vRecordsWalk) planHolds(got finishedIssueRead) error {
	plan := got.Plan
	switch {
	case got.ClosedAt.IsZero():
		return fmt.Errorf("%s is listed with no close", w.key)
	case got.Title != w.title:
		return fmt.Errorf("%s is listed with the title %q, want %q", w.key, got.Title, w.title)
	case plan == nil:
		return fmt.Errorf("%s lists no plan, want its own", w.key)
	case plan.Issue != w.key || plan.Generation != w.generation || plan.ID != workflow.PlanID(w.key, w.generation):
		return fmt.Errorf("%s lists the plan %s of %s at generation %d, want its own, %s of %s at generation %d", w.key, plan.ID, plan.Issue, plan.Generation,
			workflow.PlanID(w.key, w.generation), w.key, w.generation)
	case len(plan.Tasks) != 1 || plan.Tasks[0].ID != w.task || !slices.Equal(plan.Tasks[0].Steps, w.steps):
		return fmt.Errorf("%s lists the plan's tasks %+v, want the one task %s of %v", w.key, plan.Tasks, w.task, w.steps)
	case w.document == "" && (plan.Source != record.PlanSourceDefault || plan.ArtifactID != nil || plan.Version != nil):
		return fmt.Errorf("%s lists the plan %+v, want the default steps, from no document", w.key, *plan)
	case w.document != "" && (plan.Source != record.PlanSourceOwner || plan.ArtifactID == nil || *plan.ArtifactID != w.document ||
		plan.Version == nil || *plan.Version != 1):
		return fmt.Errorf("%s lists the plan %+v, want the owner's, version 1 of the document %s", w.key, *plan, w.document)
	}
	return nil
}
