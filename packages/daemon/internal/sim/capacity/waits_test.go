package capacity

//ci:reads packages/daemon/internal/sim/raw/testdata/captured/** the hold and slot rows read real captured job pages
//ci:reads .github/workflows/*.yaml the hold steps' names are read from the head's ci.yaml and large-pr-lanes.yaml

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The recorded names of the two wait steps, as the captured jobs' steps hold them.
const (
	ciOkHold    = "Hold a failing verdict until this group is the front of the queue"
	largePRHold = "Wait for the approval-time run's verdict and conclude as it did"
)

// rawCapturedJobs is every job of a captured jobs listing of raw's (raw's testdata/captured/CAPTURED.md).
func rawCapturedJobs(t *testing.T, page string) []raw.Job {
	t.Helper()
	return capturedJobs(t, filepath.Join("..", "raw", "testdata", "captured", "github", page))
}

// capturedJob is the job id of a captured jobs listing of raw's.
func capturedJob(t *testing.T, page string, id int64) raw.Job {
	t.Helper()
	jobs := rawCapturedJobs(t, page)
	i := slices.IndexFunc(jobs, func(job raw.Job) bool { return job.ID == id })
	if i < 0 {
		t.Fatalf("%s holds no job %d", page, id)
	}
	return jobs[i]
}

func TestAQueueWaitIsNotInsideAnIntrinsicDuration(t *testing.T) {
	waits := []string{ciOkHold, largePRHold}
	// Each wait step's name at the head is the one the captured jobs recorded.
	for _, step := range WaitSteps {
		data, err := os.ReadFile(filepath.Join(inventoryRoot(), filepath.FromSlash(step.Workflow)))
		if err != nil {
			t.Fatal(err)
		}
		w, err := selection.ParseWorkflow(step.Workflow, data)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, s := range w.Job(step.Job).Steps {
			if runsScript(s.Run, step.Script, step.Argument) {
				names = append(names, s.Name)
			}
		}
		if len(names) != 1 || !slices.Contains(waits, names[0]) {
			t.Fatalf("%s#%s's wait step at the head is %v, not one recorded name", step.Workflow, step.Job, names)
		}
	}
	rows := []struct {
		name string
		page string
		job  int64
		want time.Duration
	}{
		// Job 146055700627 ran 11:04:57 to 11:10:08 (311 s); its hold ran 11:05:02 to 11:10:06 (304 s).
		{"a ci-ok whose hold ran", "jobs-legion-47635913693.json", 146055700627, 7 * time.Second},
		// Job 146060095834 ran 11:24:19 to 11:24:27; its hold was skipped.
		{"a ci-ok whose hold was skipped keeps its whole time", "jobs-rerun-47637618811.json", 146060095834, 8 * time.Second},
		// Job 146177368442 ran 17:50:54 to 19:19:21 (5,307 s); its hold ran 17:50:58 to 19:19:18 (5,300 s).
		{"the large pull request's hold", "jobs-large-hold-47679617585.json", 146177368442, 7 * time.Second},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, err := IntrinsicDuration(capturedJob(t, row.page, row.job), waits)
			if err != nil || got != row.want {
				t.Fatalf("intrinsic duration %s, %v; want %s", got, err, row.want)
			}
		})
	}
	t.Run("a hold that ran with no recorded times gives no template and names the job", func(t *testing.T) {
		job := capturedJob(t, "jobs-legion-47635913693.json", 146055700627)
		job.Steps = slices.Clone(job.Steps)
		i := slices.IndexFunc(job.Steps, func(s raw.Step) bool { return s.Name == ciOkHold })
		job.Steps[i].Started, job.Steps[i].Completed = nil, nil
		if _, err := IntrinsicDuration(job, waits); err == nil || !strings.Contains(err.Error(), "146055700627") {
			t.Fatalf("a hold with no times gave a template: %v", err)
		}
	})
}

func TestOnlyAJobThatRanTakesASlot(t *testing.T) {
	jobs := rawCapturedJobs(t, "jobs-legion-47635160871.json")
	ran, idle := 0, 0
	for _, job := range jobs {
		_, err := IntrinsicDuration(job, []string{ciOkHold})
		switch {
		case job.Ran() && err != nil:
			t.Errorf("job %d ran but gave no template: %v", job.ID, err)
		case job.Ran():
			ran++
		case err == nil:
			t.Errorf("job %d took no runner but gave a template", job.ID)
		default:
			idle++
		}
	}
	// 24 succeeded and 38 were cancelled while they ran; 32 were skipped and 13 cancelled while
	// queued, `dispatch-browser / alone (chromium-alone)` among them.
	if ran != 62 || idle != 45 {
		t.Fatalf("%d jobs took a slot and %d none, want 62 and 45", ran, idle)
	}
	queued := capturedJob(t, "jobs-legion-47635160871.json", 146040129003)
	if queued.Name != "dispatch-browser / alone (chromium-alone)" || queued.Ran() || queued.Started == nil {
		t.Fatalf("job 146040129003 reads as %+v", queued)
	}
	// A request placed for the row at 10:06:30: the 38 jobs that ran and were cancelled give a
	// delay to their stop (37 at 10:06:37, job 146038388547 at 10:06:38); the 13 cancelled while
	// queued give none, though GitHub gives them a started_at; skipped and successful jobs give none.
	request := utc("2026-12-06T10:06:30Z")
	run := raw.Run{ID: 47635160871, Attempt: 1, Conclusion: "cancelled"}
	got, gaps := stopObservations(legionRepo, run, jobs, TargetJoin{Act: "started_act", ActorRunID: 1, RequestAt: &request})
	var delays []int64
	for _, o := range got {
		delays = append(delays, o.DelaySeconds)
	}
	slices.Sort(delays)
	if want := append(repeated(37, 7), 8); !slices.Equal(delays, want) {
		t.Fatalf("delays %v, want %v", delays, want)
	}
	if len(gaps) != 13 || slices.ContainsFunc(gaps, func(g JobGap) bool { return g.Reason != reasonQueued }) ||
		!slices.ContainsFunc(gaps, func(g JobGap) bool { return g.JobID == 146040129003 }) {
		t.Fatalf("jobs with no delay %+v, want the 13 cancelled while queued", gaps)
	}
}

// waitDecisionOf is the wait inventory's member under production's decision (WaitDecisionOf).
func waitDecisionOf(member waitMember) (waitDecision, error) {
	d := WaitDecisionOf(WaitSite{Workflow: member.Step.Workflow, Job: member.Step.Job, Run: member.Step.Run, Script: member.Site.Script,
		Function: member.Site.Function})
	return waitDecision{Kind: d.Kind, Rule: d.Rule, ControlledBy: d.ControlledBy, BudgetAccounting: d.BudgetAccounting,
		AddsTimeBelowBudget: d.AddsTimeBelowBudget}, nil
}
