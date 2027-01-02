package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type vRecordsRow struct {
	name      string
	steps     []string
	fails     string
	ratedStep string
	rated     *record.PlanRating
	retro     *record.PlanRating
}

type vRecordsRun struct {
	word       string
	place      int
	attempt    int
	failed     bool
	returnedTo int
}

type vRecordsWalk struct {
	vRecordsRow
	walkIssue
	task       string
	document   string
	generation uint64
	runs       []vRecordsRun
	records    []stepWant
}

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
