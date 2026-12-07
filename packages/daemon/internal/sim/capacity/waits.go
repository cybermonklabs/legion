package capacity

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The kinds of a wait a job's script makes: one whose end the simulated queue or another job's
// state decides (state_dependent), which the replay makes an event and never a recorded duration;
// the shared reader's wait for the API budget's reset (api_budget), which happens only once the
// budget is spent and so adds no time below it; and every other pause, which ends by the job's own
// doing and stays inside its recorded time (intrinsic).
const (
	WaitStateDependent = "state_dependent"
	WaitAPIBudget      = "api_budget"
	WaitIntrinsic      = "intrinsic"
)

// WaitStep is a step whose wait follows simulated state: the step of job Job of workflow Workflow
// that runs Script, with Argument where it names one, and the rule its wait ends by.
type WaitStep struct {
	Workflow     string
	Job          string
	Script       string
	Argument     string
	Rule         string
	ControlledBy string
}

// WaitSteps are the steps of the recorded workflows whose wait the simulated state decides: ci.yaml
// ci-ok's hold, `.github/scripts/ci-ok-hold.sh` (line 1207 at d2be904b), whose wait ends when its
// group reaches the front of the queue, leaves it, or reaches the hold's age limit; and, from commit
// b04f880531 of 2026-11-28 on, large-pr-lanes.yaml ci-ok's `large-pr-lanes.sh hold`, which ends at
// the first read every HOLD_POLL (60 s) from its start after the awaited approval-time verdict
// completes, or fails at the job's timeout-minutes (180). A job's recorded step of either is matched
// by the step's name at the job's revision (IntrinsicDuration).
var WaitSteps = []WaitStep{
	{Workflow: ".github/workflows/ci.yaml", Job: "ci-ok", Script: ".github/scripts/ci-ok-hold.sh",
		Rule:         WaitRuleFront,
		ControlledBy: "the simulated queue: the group reaching its front, the group leaving it, or the hold's age limit (CI_OK_HOLD_AGE_SECONDS, 10200 s)"},
	{Workflow: ".github/workflows/large-pr-lanes.yaml", Job: "ci-ok", Script: ".github/scripts/large-pr-lanes.sh", Argument: "hold",
		Rule:         WaitRuleApproval,
		ControlledBy: "the completion of the approval-time run's `approval / ci-ok` verdict, read every HOLD_POLL (60 s) from the step's start, or the job's timeout-minutes (180)"},
}

// The rules of WaitSteps: ci.yaml ci-ok's hold ends at the front of the queue, when its group
// leaves it, or at its age limit; large-pr-lanes.yaml ci-ok's ends at the first read after the
// approval-time verdict completed, or at the job's timeout.
const (
	WaitRuleFront    = "queue_front_or_group_gone_or_age_limit"
	WaitRuleApproval = "approval_verdict_at_poll_or_job_timeout"
)

// The large pull request hold's reads (.github/scripts/large-pr-lanes.sh): it sleeps HOLD_POLL,
// 60 s, between two reads, and each read is read_jobs' `gh api --paginate` of the run's jobs at
// per_page=30 (lines 262-266).
const (
	LargePullRequestHoldPoll    = 60 * time.Second
	LargePullRequestHoldPerPage = 30
)

// budgetWait is the shared reader's one wait for the API budget: gh-read.sh's gh_wait_reset, which
// sleeps to a second past the reset only when a read finds the budget spent.
var budgetWait = struct{ Script, Function string }{".github/scripts/gh-read.sh", "gh_wait_reset"}

// WaitSite is one `sleep` a workflow step's script makes: the step's workflow, job and `run:` text,
// and the script and function the sleep stands in, which is the step's own script or one it sources.
type WaitSite struct {
	Workflow string
	Job      string
	Run      string
	Script   string
	Function string
}

// WaitDecision is how the replay treats a wait: its kind and rule, the state that ends a
// state-dependent wait, and whether an API budget wait is accounted against the budget and adds
// time below it.
type WaitDecision struct {
	Kind                string
	Rule                string
	ControlledBy        string
	BudgetAccounting    bool
	AddsTimeBelowBudget bool
}

// WaitDecisionOf decides a wait: state-dependent where it stands in the script of one of WaitSteps
// that the step runs as that step does; the budget's reset wait where it is budgetWait's, whoever
// sources gh-read.sh; and intrinsic otherwise, a pause whose end the job's own script and processes
// decide and which the job's recorded time already holds.
func WaitDecisionOf(site WaitSite) WaitDecision {
	for _, step := range WaitSteps {
		if site.Workflow == step.Workflow && site.Job == step.Job && site.Script == step.Script && runsScript(site.Run, step.Script, step.Argument) {
			return WaitDecision{Kind: WaitStateDependent, Rule: step.Rule, ControlledBy: step.ControlledBy}
		}
	}
	if site.Script == budgetWait.Script && site.Function == budgetWait.Function {
		return WaitDecision{Kind: WaitAPIBudget, Rule: "rate_limit_reset", BudgetAccounting: true,
			ControlledBy: "the API budget: a read that finds it spent waits to a second past its reset, within the job's limit; below the budget it waits not at all"}
	}
	return WaitDecision{Kind: WaitIntrinsic, Rule: "within_recorded_job_time"}
}

// runsScript says whether a step's `run:` text runs script, followed by argument where one is
// named, as a command of one of its lines.
func runsScript(run, script, argument string) bool {
	for _, line := range strings.Split(run, "\n") {
		fields := strings.Fields(line)
		for i, field := range fields {
			if field == script && (argument == "" || i+1 < len(fields) && fields[i+1] == argument) {
				return true
			}
		}
	}
	return false
}

// IntrinsicDuration is a recorded job's intrinsic duration, a template's: its recorded time
// (completed_at less started_at) less the recorded span of each of its wait steps that ran, a step
// matched by its name, the name of the wait step at the job's revision (WaitSteps). A wait step
// skipped, or never started, adds nothing. A job that took no runner (raw.Job.Ran), a job with no
// recorded time, and a job whose wait step ran with no recorded times give no template, and the
// error names the job: its whole time is never taken as intrinsic.
func IntrinsicDuration(job raw.Job, waitSteps []string) (time.Duration, error) {
	if !job.Ran() {
		return 0, fmt.Errorf("job %d (%s) took no runner: it names no runner or lists no step, so it gives no template", job.ID, job.Name)
	}
	if job.Started == nil || job.Completed == nil || job.Completed.Before(*job.Started) {
		return 0, fmt.Errorf("job %d (%s) has no recorded time, so it gives no template", job.ID, job.Name)
	}
	d := job.Completed.Sub(*job.Started)
	for _, step := range job.Steps {
		if !slices.Contains(waitSteps, step.Name) {
			continue
		}
		skipped := step.Conclusion != nil && *step.Conclusion == "skipped"
		started := step.Status == "completed" || step.Status == "in_progress" || step.Started != nil
		if skipped || !started {
			continue
		}
		if !step.Timed() {
			return 0, fmt.Errorf("job %d (%s): its wait step %q ran with no recorded times, so it gives no template", job.ID, job.Name, step.Name)
		}
		d -= step.Completed.Sub(*step.Started)
	}
	if d < 0 {
		return 0, fmt.Errorf("job %d (%s): its wait steps' spans exceed its recorded time, so it gives no template", job.ID, job.Name)
	}
	return d, nil
}
