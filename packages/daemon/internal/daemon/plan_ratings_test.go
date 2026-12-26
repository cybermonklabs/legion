package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTheReadOfAProjectHoldsEachRetrosRating(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 3)
	want := r.walkThreeRated()
	r.waitPlans("the three finished issues, each rated", want)

	t.Run("control", func(t *testing.T) {
		r.deleteNode(want[0].steps.find("step", 4, 1).ID)
		read, err := r.readPlans()
		if err != nil {
			t.Fatalf("read the project's plans after the delete: %v", err)
		}
		err = plansHold(read, want)
		if wanted := failedStepsSay(want[0].key, 0, 1); err == nil || !strings.Contains(err.Error(), wanted) {
			t.Fatalf("the assertion over a read without the failed review's record = %v, want an error saying %q", err, wanted)
		}
	})
}

func TestAnOldPluginsRetroCompletesWithNoRatingAcrossTheDeploy(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.walkTodaysLine()
	r.walkToRetro()
	implementer := r.worker(claim.RoleImplementer)
	implementer.take()

	plan := workflow.PlanID(r.key, r.d.state().Issues[r.key].Generation)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "Dispatch's take of the plan "+plan+" of "+r.key, func() bool {
		return r.unfinishedRows(record.OutboxKindPlanRecord) == 0
	})
	const old = 167
	r.restartWith(func() {
		tag, err := r.st.Pool().Exec(context.Background(), "update claims set plugin_contract = $1 where token = $2", old, string(implementer.token))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("record %s at plugin contract %d, as the daemon of the release before left it: %d rows, %v", implementer.token, old, tag.RowsAffected(), err)
		}
		r.deleteNode(plan)
	})
	implementer.waitState(supervise.StateWorking)
	kept := r.d.claim(implementer.token)
	if kept.PluginContract != old || kept.Locator == nil {
		t.Fatalf("the booted daemon reads %s at plugin contract %d with process %v, want %d on a process: this case proves nothing", implementer.token, kept.PluginContract, kept.Locator, old)
	}
	mark := len(r.rt.Calls())

	r.finish(implementer, "", r.retroCompletion(nil), phase.Merging)
	if after := r.d.claim(implementer.token); after.PluginContract != old || after.Locator == nil || after.Locator.Incarnation != kept.Locator.Incarnation {
		t.Fatalf("after its retro's turn the daemon records %s at plugin contract %d on %v, want the old plugin's session kept: contract %d on %s",
			implementer.token, after.PluginContract, after.Locator, old, kept.Locator.Incarnation)
	}
	r.merge()
	var steps stepRecordsRead
	r.waitSteps("the seven records of the walk whose retro gave no rating", func(got stepRecordsRead) error { steps = got; return stepsHold(got, stepRecordsSeven) })
	r.waitPlans("the finished issue whose retro gave no rating", []ratedWant{{walkIssue: r.issues[0], steps: steps, unplanned: true}})
	for _, call := range r.rt.Calls()[mark:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == implementer.token {
			t.Fatalf("the daemon relaunched the old plugin's session of %s (%s generation %d), want it kept: its work needed no newer plugin", implementer.token, call.Method, call.Spec.Generation)
		}
	}
}

type ratedWant struct {
	walkIssue
	rating    *record.PlanRating
	failed    int
	steps     stepRecordsRead
	unplanned bool
}

func (r *stepRecordsRig) walkThreeRated() []ratedWant {
	r.t.Helper()
	want := []ratedWant{
		{walkIssue: r.issues[0], rating: &record.PlanRating{Rating: 3, Reason: "The plan fit the work; the review sent it back once, in <1 day & with no new task."}, failed: 1},
		{walkIssue: r.issues[2], rating: &record.PlanRating{Rating: 5, Reason: "The plan was the work, step for step."}},
		{walkIssue: r.issues[1], rating: &record.PlanRating{Rating: 4, Reason: "The plan fit the work as written."}},
	}
	each := func(step func()) {
		for _, w := range want {
			r.on(w.key)
			step()
		}
	}
	each(r.plan)
	each(r.implement)
	each(r.test)
	r.on(want[0].key)
	r.review("CHANGES_REQUESTED", phase.Implementing)
	r.implement()
	r.test()
	each(func() { r.review("APPROVED", phase.Accepting) })
	each(r.accept)
	for _, w := range want {
		r.on(w.key)
		r.rate(w.rating)
	}
	for place := len(want) - 1; place >= 0; place-- {
		r.on(want[place].key)
		r.merge()
		r.waitClosed()
	}
	for place, w := range want {
		records := stepRecordsSeven
		if w.failed != 0 {
			records = stepRecordsTen
		}
		r.on(w.key)
		r.waitSteps(fmt.Sprintf("the %d records of the walk of %s", len(records), w.key), func(got stepRecordsRead) error {
			want[place].steps = got
			return stepsHold(got, records)
		})
	}
	return want
}

type projectPlansRead struct {
	Project string              `json:"project"`
	Issues  []finishedIssueRead `json:"issues"`
}

type finishedIssueRead struct {
	Issue    string    `json:"issue"`
	Title    string    `json:"title"`
	ClosedAt time.Time `json:"closed_at"`
	Plan     *struct {
		ID         string  `json:"id"`
		Issue      string  `json:"issue"`
		Generation uint64  `json:"generation"`
		Source     string  `json:"source"`
		ArtifactID *string `json:"artifact_id"`
		Version    *int    `json:"version"`
		Tasks      []struct {
			ID    string   `json:"id"`
			Steps []string `json:"steps"`
		} `json:"tasks"`
	} `json:"plan"`
	Ratings []struct {
		Rating  int        `json:"rating"`
		Reason  string     `json:"reason"`
		StepID  string     `json:"step_id"`
		EndedAt *time.Time `json:"ended_at"`
	} `json:"ratings"`
	StartedAt       *time.Time `json:"started_at"`
	EndedAt         *time.Time `json:"ended_at"`
	DurationSeconds *int64     `json:"duration_seconds"`
	FailedSteps     int        `json:"failed_steps"`
}

func failedStepsSay(issue string, got, want int) string {
	return fmt.Sprintf("%s lists failed_steps %d, want %d", issue, got, want)
}

func plansHold(read projectPlansRead, want []ratedWant) error {
	if err := finishedHold(read, want); err != nil {
		return err
	}
	for place, w := range want {
		retro := w.steps.find("retro", 0, 1)
		switch plan := read.Issues[place].Plan; {
		case w.unplanned && plan != nil:
			return fmt.Errorf("%s lists the plan %+v, want none: its run started before the release that writes each run's plan", w.key, *plan)
		case w.unplanned:
		case plan == nil:
			return fmt.Errorf("%s lists no plan, want the default plan", w.key)
		case plan.Issue != w.key || plan.Generation != retro.Generation || plan.ID != workflow.PlanID(w.key, retro.Generation):
			return fmt.Errorf("%s lists the plan %s of %s at generation %d, want its own, %s of %s at the generation of its records, %d",
				w.key, plan.ID, plan.Issue, plan.Generation, workflow.PlanID(w.key, retro.Generation), w.key, retro.Generation)
		case plan.Source != "default" || plan.ArtifactID != nil || plan.Version != nil || len(plan.Tasks) != 1 ||
			plan.Tasks[0].ID != "default" || !slices.Equal(plan.Tasks[0].Steps, ownerStepsDefault):
			return fmt.Errorf("%s lists the plan %+v, want source default with no document and the one task default of %v", w.key, *plan, ownerStepsDefault)
		}
	}
	return nil
}

func finishedHold(read projectPlansRead, want []ratedWant) error {
	if len(read.Issues) != len(want) {
		return fmt.Errorf("the read lists %d finished issues, want %d", len(read.Issues), len(want))
	}
	for place := 1; place < len(read.Issues); place++ {
		if before, after := read.Issues[place-1], read.Issues[place]; after.ClosedAt.After(before.ClosedAt) {
			return fmt.Errorf("%s closed at %s is listed after %s closed at %s, want the newest close first", after.Issue, after.ClosedAt, before.Issue, before.ClosedAt)
		}
	}
	for place, w := range want {
		got := read.Issues[place]
		if got.Issue != w.key {
			return fmt.Errorf("the read lists %s in place %d, want %s: want's order is newest close first", got.Issue, place+1, w.key)
		}
		retro := w.steps.find("retro", 0, 1)
		switch {
		case got.ClosedAt.IsZero():
			return fmt.Errorf("%s is listed with no close", w.key)
		case got.Title != w.title:
			return fmt.Errorf("%s is listed with the title %q, want %q", w.key, got.Title, w.title)
		case w.rating == nil && len(got.Ratings) != 0:
			return fmt.Errorf("%s lists the ratings %+v, want none", w.key, got.Ratings)
		case w.rating != nil && len(got.Ratings) != 1:
			return fmt.Errorf("%s lists the ratings %+v, want the one rating %d", w.key, got.Ratings, w.rating.Rating)
		case w.rating != nil && (got.Ratings[0].Rating != w.rating.Rating || got.Ratings[0].Reason != w.rating.Reason):
			return fmt.Errorf("%s lists the rating %d %q, want %d %q", w.key, got.Ratings[0].Rating, got.Ratings[0].Reason, w.rating.Rating, w.rating.Reason)
		case w.rating != nil && (got.Ratings[0].StepID != retro.ID || got.Ratings[0].EndedAt == nil || retro.EndedAt == nil ||
			!got.Ratings[0].EndedAt.Equal(*retro.EndedAt)):
			return fmt.Errorf("%s lists its rating on the record %s ended %v, want the retro's record %s ended %v", w.key,
				got.Ratings[0].StepID, got.Ratings[0].EndedAt, retro.ID, retro.EndedAt)
		case got.FailedSteps != w.failed:
			return errors.New(failedStepsSay(w.key, got.FailedSteps, w.failed))
		}
		started, ended := w.steps.span()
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

func (read stepRecordsRead) span() (started, ended time.Time) {
	for _, record := range read.records() {
		if record.StartedAt != nil && (started.IsZero() || record.StartedAt.Before(started)) {
			started = *record.StartedAt
		}
		if record.EndedAt != nil && record.EndedAt.After(ended) {
			ended = *record.EndedAt
		}
	}
	return started, ended
}

func (r *stepRecordsRig) readPlans() (projectPlansRead, error) {
	var read projectPlansRead
	if err := r.personRead("/api/v1/projects/"+r.cfg.Project+"/plans", &read); err != nil {
		return projectPlansRead{}, err
	}
	return read, nil
}

func (r *stepRecordsRig) waitPlansRead(what string, hold func(projectPlansRead) error) {
	r.t.Helper()
	waitRead(r, what, "the read of "+r.cfg.Project, 100*time.Millisecond, r.readPlans, hold)
}

func (r *stepRecordsRig) waitPlans(what string, want []ratedWant) {
	r.t.Helper()
	r.waitPlansRead(what, func(read projectPlansRead) error { return plansHold(read, want) })
}

func (r *stepRecordsRig) waitClosed() {
	r.t.Helper()
	r.waitPlansRead("the close of "+r.key, func(read projectPlansRead) error {
		if slices.ContainsFunc(read.Issues, func(listed finishedIssueRead) bool { return listed.Issue == r.key }) {
			return nil
		}
		return fmt.Errorf("the read lists %d finished issues and not %s", len(read.Issues), r.key)
	})
}

func (r *stepRecordsRig) walkToRetro() {
	r.t.Helper()
	r.plan()
	r.implement()
	r.test()
	r.review("APPROVED", phase.Accepting)
	r.accept()
}

var ownerStepsDefault = []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}
