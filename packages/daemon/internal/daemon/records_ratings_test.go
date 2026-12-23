// The two reads of a project's work after a walk of three issues, through the whole daemon over
// the real Dispatch of this package's tests (ownerStepsRig, owner_steps_rig_test.go): the read of
// each issue's steps, GET /api/v1/issues/{key}/steps, and the read of the project's finished
// issues, GET /api/v1/projects/{key}/plans. A retro's rating is optional: each completion is taken,
// with a rating or without one, and the reads hold the rating of each retro that gave one and no
// other.
package daemon

import (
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
// model, attempt, start, end and result, the pull request it ran on and the generation of its plan,
// and the retro's rating and reason where the retro gave one and on no other record; the read of
// the project lists the three, newest close first, each with its plan, its time, its count of
// failed steps and the rating of the retro that gave one, on that retro's record (vRecordsHold).
// Every run but the planner's ran on its issue's pull request, which the implementer opens at its
// completion, so the planner's record names none.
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
		if want := fmt.Sprintf("%s: the read holds no record of step %d attempt 1", rated.key, place); err == nil || !strings.Contains(err.Error(), want) {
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
// records of w.records as taskStepsHold says, each also of the generation of w's plan, ended no
// earlier than it started, naming w's pull request (none for the planner's), and, on the retro
// alone, with the rating and reason w's retro gave (none where it gave none). The error names w's
// issue and the first record that is missing or wrong.
func (w vRecordsWalk) recordsHold(read stepRecordsRead) error {
	if len(read.Tasks) != 1 || read.Tasks[0].Task != w.task {
		var tasks []string
		for _, task := range read.Tasks {
			tasks = append(tasks, task.Task)
		}
		return fmt.Errorf("%s's read lists the tasks %v, want its plan's one task %s", w.key, tasks, w.task)
	}
	if err := taskStepsHold(read, w.task, w.records); err != nil {
		return fmt.Errorf("%s: %w", w.key, err)
	}
	for _, want := range w.records {
		got := read.find(want.kind, want.step, want.attempt)
		name := fmt.Sprintf("%s %d attempt %d", want.kind, want.step, want.attempt)
		pull := fmt.Sprintf("%s#%d", liveRepo, w.number)
		if want.role == "planner" {
			pull = "none"
		}
		var rating *record.PlanRating
		if want.kind == "retro" {
			rating = w.retro
		}
		switch {
		case got.Generation != w.generation:
			return fmt.Errorf("%s's %s is of generation %d, want %d, its plan's", w.key, name, got.Generation, w.generation)
		case got.EndedAt.Before(*got.StartedAt):
			return fmt.Errorf("%s's %s started %v and ended earlier, %v", w.key, name, got.StartedAt, got.EndedAt)
		case !strings.EqualFold(got.pullRequestName(), pull):
			return fmt.Errorf("%s's %s names the pull request %s, want %s", w.key, name, got.pullRequestName(), pull)
		case rating == nil && (got.Rating != nil || got.RatingReason != nil):
			return fmt.Errorf("%s's %s names the rating %v with the reason %v, want none", w.key, name, got.Rating, got.RatingReason)
		case rating != nil && (got.Rating == nil || got.RatingReason == nil || *got.Rating != rating.Rating || *got.RatingReason != rating.Reason):
			return fmt.Errorf("%s's %s names the rating %v with the reason %v, want %d %q", w.key, name, got.Rating, got.RatingReason, rating.Rating, rating.Reason)
		}
	}
	return nil
}

// pullRequestName is the pull request step names, `<repo>#<number>`, or none where it names
// neither; a record that names one member alone reads with the other empty or 0.
func (step stepRecordRead) pullRequestName() string {
	if step.Repo == nil && step.PullRequest == nil {
		return "none"
	}
	repo, number := "", 0
	if step.Repo != nil {
		repo = *step.Repo
	}
	if step.PullRequest != nil {
		number = *step.PullRequest
	}
	return fmt.Sprintf("%s#%d", repo, number)
}

// vRecordsPlansHold says whether read, the read of the project, lists exactly the walks' issues as
// finishedHold says, newest close first, which is the reverse of the walks' order: the rating of
// each walk's retro, or none where it gave none (and so none from a completion that is no retro),
// its count of failed runs, and its time from steps, its read of the walk's steps; and each with its
// own plan (planHolds). The error names the first issue that is missing or wrong.
func vRecordsPlansHold(read projectPlansRead, walks []vRecordsWalk, steps map[string]stepRecordsRead) error {
	want := make([]ratedWant, len(walks))
	for place, w := range walks {
		failed := 0
		for _, run := range w.runs {
			if run.failed {
				failed++
			}
		}
		want[len(walks)-1-place] = ratedWant{walkIssue: w.walkIssue, rating: w.retro, failed: failed, steps: steps[w.key]}
	}
	if err := finishedHold(read, want); err != nil {
		return err
	}
	for place, got := range read.Issues {
		if err := walks[len(walks)-1-place].planHolds(got); err != nil {
			return err
		}
	}
	return nil
}

// planHolds says whether got, w's issue as the read of the project lists it, lists w's own plan:
// the plan of w's run at w's generation (workflow.PlanID), from the owner's document at version 1
// with the one task a of w's steps, or the default steps, from no document, as the one task
// default.
func (w vRecordsWalk) planHolds(got finishedIssueRead) error {
	plan := got.Plan
	switch {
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
