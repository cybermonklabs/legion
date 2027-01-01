package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/cmd/merge-bot-check/internal/evidence"
)

var workflowJobKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

const ciReadyCondition = "github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft"

// The partitioned layout main added names its two helper jobs and their conditions here. They
// are left as main wrote them until the INFRA-7964 spec decides how a deployment names them: the
// layout the check accepts is which checks a test branch needs.
const (
	ciPrepareJob            = "prepare-packages"
	ciPartJob               = "package-part"
	ciPlannedReadyCondition = "github.event_name == 'push' || github.event_name == 'pull_request' && (!github.event.pull_request.draft || needs.prepare-packages.outputs.ready == 'true')"
	ciPrepareCondition      = "github.event_name == 'pull_request' && (!inputs.selection || inputs.selection == 'required') && (github.event.pull_request.draft || github.event.pull_request.head.repo.full_name != github.repository || github.event.pull_request.user.login == 'dependabot[bot]' || vars.LEGION_PLAN_PULL_REQUESTS == 'true')"
	ciPartCondition         = "github.event_name == 'pull_request' && needs.prepare-packages.outputs.parts != ''"
	ciJoinCondition         = "(!cancelled() || needs.prepare-packages.result == 'cancelled' || needs.package-part.result == 'cancelled') && (" + ciPlannedReadyCondition + ")"
)

// ciReadyName is the draft-skipping job name for the configured check: the check's own name on a
// staging push or a ready pull request, and the check's name with " (not run)" on a draft.
func ciReadyName(check string) string {
	quoted := strings.ReplaceAll(check, "'", "''")
	return "${{ (" + ciReadyCondition + ") && '" + quoted + "' || '" + quoted + " (not run)' }}"
}

func ciPlannedName(check string) string {
	quoted := strings.ReplaceAll(check, "'", "''")
	return "${{ (" + ciPlannedReadyCondition + ") && '" + quoted + "' || '" + quoted + " (not run)' }}"
}

var defaultPullRequestTypes = []string{"opened", "synchronize", "reopened"}

var pullRequestTypes = []string{
	"assigned", "unassigned", "labeled", "unlabeled", "opened", "edited", "closed", "reopened",
	"synchronize", "converted_to_draft", "locked", "unlocked", "enqueued", "dequeued",
	"milestoned", "demilestoned", "ready_for_review", "review_requested", "review_request_removed",
	"auto_merge_enabled", "auto_merge_disabled",
}

func workflowTriggers(top evidence.Value) (events []string, config evidence.Value) {
	on := top.Field("on")
	if on.Missing() {
		on.Unread("it has no on: key")
	}
	config = evidence.EmptyObject(on.Path())
	if on.IsBlockText() {
		on.Unread("its on: key names an event as a block scalar")
	}
	switch {
	case on.IsObject():
		events, config = on.Keys(), on
	case on.IsList():
		for _, item := range on.Items(false, "its on: key names no event") {
			events = append(events, item.RequireText("its on: key names an event that is not a non-empty string"))
		}
	default:
		events = []string{on.RequireText("its on: key names an event that is not a non-empty string")}
	}
	if len(events) == 0 {
		on.Unread("its on: key names no event")
	}
	return events, config
}

func (target requiredSetTarget) checkPullRequestWorkflow(out *result, top evidence.Value, triggers []string, config evidence.Value, profile string, wantStagingPush bool) {
	stagingBranches := target.RefPrefix + "**"
	var hasPullRequest, hasPush, hasStagingPush bool
	pushRead := true
	for _, event := range triggers {
		switch event {
		case "workflow_call":
			continue
		case "pull_request":
			hasPullRequest = true
		case "push":
			hasPush = true
			pushRead = judgeEvidence(out, func() {
				staging, alone := stagingPushFilter(config.Field("push"), stagingBranches)
				hasStagingPush = staging
				if !alone {
					out.fail("%s has a push trigger other than branches: ['%s'] alone", target.Workflow, stagingBranches)
				}
			})
		default:
			out.fail("%s has a %s trigger; the pull-request workflow permits only pull_request, workflow_call and pushes to %s", target.Workflow, event, stagingBranches)
		}
	}
	if !hasPullRequest {
		out.fail("%s has no pull_request trigger", target.Workflow)
	}
	switch {
	case wantStagingPush && pushRead && !hasStagingPush:
		out.fail("%s has no push trigger for %s, so no merge bot staging push starts its run", target.Workflow, stagingBranches)
	case !wantStagingPush && hasPush:
		out.fail("%s has a push trigger, but under the profile %s it has none", target.Workflow, profile)
	}
	jobs := top.Field("jobs")
	partitioned := !jobs.Field(ciPrepareJob).Missing() && !jobs.Field(ciPartJob).Missing()
	if partitioned && (target.CIJob == ciPrepareJob || target.CIJob == ciPartJob) {
		out.fail("%s job %q cannot be both the CI job and a package helper; the partitioned layout needs a separate CI job with needs: [%s, %s]", target.Workflow, target.CIJob, ciPrepareJob, ciPartJob)
	}
	for _, job := range jobs.Keys() {
		fields := jobs.Field(job)
		if job != target.CIJob && !(partitioned && (job == ciPrepareJob || job == ciPartJob)) {
			out.fail("%s has unexpected job %q; expected %s alone or %s with both %s and %s", target.Workflow, job, target.CIJob, target.CIJob, ciPrepareJob, ciPartJob)
			continue
		}
		judgeEvidence(out, func() {
			if len(fields.Keys()) == 0 {
				fields.Unread(fmt.Sprintf("job %q enumerated no fields", job))
			}
			if partitioned {
				target.checkPackageJob(out, job, fields)
			} else if !fields.Field("needs").Missing() {
				out.fail("%s job %q must not depend on other jobs", target.Workflow, job)
			}
		})
		judgeEvidence(out, func() {
			if len(fields.Keys()) != 0 {
				checkCIExecution(fields)
			}
		})
		if job != target.CIJob {
			continue
		}
		draftName, nameRead := partitioned, true
		if !partitioned {
			nameRead = judgeEvidence(out, func() {
				draftName = target.checkCIJob(out, job, fields)
			})
		}
		if hasPullRequest {
			target.checkPullRequestTrigger(out, job, config.Field("pull_request"), draftName, nameRead)
		}
	}
	if jobs.Field(target.CIJob).Missing() {
		out.fail("%s has no job %s", target.Workflow, target.CIJob)
	}
}

func (target requiredSetTarget) checkPackageJob(out *result, job string, fields evidence.Value) {
	if !fields.Field("continue-on-error").Missing() {
		out.fail("%s job %q must not set continue-on-error", target.Workflow, job)
	}
	name, needs, strategy := fields.Field("name"), fields.Field("needs"), fields.Field("strategy")
	if job != target.CIJob && !name.Missing() {
		out.fail("%s job %q must not set a name", target.Workflow, job)
	}
	if job != ciPartJob && !strategy.Missing() {
		out.fail("%s job %q must not set a strategy", target.Workflow, job)
	}
	var wantCondition string
	switch job {
	case ciPrepareJob:
		wantCondition = ciPrepareCondition
		if !needs.Missing() {
			out.fail("%s job %q must not depend on other jobs", target.Workflow, job)
		}
	case ciPartJob:
		wantCondition = ciPartCondition
		if needs.Missing() || !needs.MatchesText(ciPrepareJob, "is not a readable dependency") {
			out.fail("%s job %q must have needs: %s", target.Workflow, job, ciPrepareJob)
		}
		if !hasPackagePartMatrix(strategy) {
			out.fail("%s job %q must have strategy.matrix.part as its only matrix dimension", target.Workflow, job)
		}
	case target.CIJob:
		wantCondition = ciJoinCondition
		if plannedName := ciPlannedName(target.CICheck); name.OptionalText() != plannedName {
			out.fail("%s job %q must use the name %s", target.Workflow, job, plannedName)
		}
		if !needs.IsList() || !slices.Equal(needs.TextList(true, "is not a dependency list"), []string{ciPrepareJob, ciPartJob}) {
			out.fail("%s job %q must have needs: [%s, %s]", target.Workflow, job, ciPrepareJob, ciPartJob)
		}
	}
	if condition := fields.Field("if"); condition.Missing() || !condition.MatchesText(wantCondition, "is not a readable condition") {
		out.fail("%s job %q must run with if: %s", target.Workflow, job, wantCondition)
	}
}

func hasPackagePartMatrix(strategy evidence.Value) bool {
	if !strategy.IsObject() {
		return false
	}
	matrix := strategy.Field("matrix")
	if !matrix.IsObject() || !slices.Equal(matrix.Keys(), []string{"part"}) {
		return false
	}
	part := matrix.Field("part")
	return part.IsText() && part.Text() == "${{ fromJSON(needs.prepare-packages.outputs.parts) }}"
}

func checkCIExecution(job evidence.Value) {
	uses, steps := job.Field("uses"), job.Field("steps")
	if !uses.Missing() {
		uses.Unread("the recording does not establish the check emitted by the reusable workflow")
		return
	}
	rows := steps.Items(false, "a job must declare non-empty steps or use a reusable workflow")
	runner := job.Field("runs-on")
	switch {
	// GitHub also selects a runner by group, `runs-on: {group: …, labels: […]}`, which is how a
	// workflow names a self-hosted runner group:
	// https://docs.github.com/en/actions/writing-workflows/workflow-syntax-for-github-actions#jobsjob_idruns-on
	case runner.IsObject():
		group, labels := runner.Field("group"), runner.Field("labels")
		if group.Missing() && labels.Missing() {
			runner.Unread("a runs-on mapping must name a runner group, runner labels, or both")
		}
		if !group.Missing() {
			group.RequireText("the audit requires a recorded runner group name")
		}
		if !labels.Missing() {
			if labels.IsList() {
				labels.TextList(false, "the runs-on mapping has no recorded runner labels")
			} else {
				labels.RequireText("the audit requires a recorded runner label or list of labels")
			}
		}
	case runner.IsList():
		runner.TextList(false, "the job has no recorded runner labels")
	default:
		runner.RequireText("the audit requires a recorded runner label, list of labels, or runner group")
	}
	for _, step := range rows {
		run, action, wait := step.Field("run"), step.Field("uses"), step.Field("wait")
		switch {
		// A wait step names the step it waits for and executes nothing of its own, so it
		// emits no check and carries neither run nor uses (`- wait: <step id>`).
		case run.Missing() && action.Missing() && !wait.Missing():
			wait.Text()
		case run.Missing():
			action.Text()
		case action.Missing():
			run.Text()
		default:
			step.Unread("declares both run and uses, so its execution is unclear")
		}
	}
}

func (target requiredSetTarget) checkCIJob(out *result, job string, fields evidence.Value) bool {
	name, condition := fields.Field("name"), fields.Field("if")
	readyName := ciReadyName(target.CICheck)
	text := name.OptionalText()
	effectiveName := text
	if effectiveName == "" {
		effectiveName = job
	}
	draftName := text == readyName
	if hasCondition := !condition.Missing(); hasCondition {
		if condition.MatchesText(ciReadyCondition, "is not a readable condition") && !draftName && effectiveName == target.CICheck {
			out.fail("%s job %q skips a draft under the check name %q, which GitHub reports as a passing check; name it %s", target.Workflow, job, target.CICheck, readyName)
			return draftName
		}
	}
	switch {
	case draftName:
		if condition.Missing() || !condition.MatchesText(ciReadyCondition, "is not a readable condition") {
			out.fail("%s job %q is named %s only on a staging push or a pull request that is not a draft, so it must run with if: %s", target.Workflow, job, target.CICheck, ciReadyCondition)
		}
	case effectiveName != target.CICheck:
		out.fail("%s job %q must keep the check name %q, or skip only a draft under the name %s", target.Workflow, job, target.CICheck, readyName)
	case !condition.Missing():
		out.fail("%s job %q must run on every pull request and every push to %s**, with no if, or skip only a draft with if: %s", target.Workflow, job, target.RefPrefix, ciReadyCondition)
	}
	return draftName
}

func (target requiredSetTarget) checkPullRequestTrigger(out *result, job string, trigger evidence.Value, draftName, nameRead bool) {
	judgeEvidence(out, func() {
		if trigger.Missing() || trigger.Null() {
			trigger = evidence.EmptyObject(trigger.Path())
		}
		if !trigger.IsObject() {
			out.unread("%s's pull_request trigger: not a YAML mapping (%s)", target.Workflow, trigger.Path())
			return
		}
		for _, key := range trigger.Keys() {
			switch key {
			case "types":
			case "branches", "branches-ignore", "paths", "paths-ignore":
				out.fail("%s's pull_request trigger has a %s filter, but job %q must run for every pull request into %s, so the trigger takes no branch or path filter", target.Workflow, key, job, target.Branch)
			default:
				out.unread("%s's pull_request trigger has the key %q, which this check does not read", target.Workflow, key)
			}
		}
		judgeEvidence(out, func() {
			types := defaultPullRequestTypes
			if field := trigger.Field("types"); !field.Missing() {
				var read bool
				types, read = workflowTypes(field)
				if !read {
					out.unread("%s's pull_request trigger: its types are not a string or a list of strings (%s)", target.Workflow, field.Path())
					return
				}
				for _, activity := range types {
					if !slices.Contains(pullRequestTypes, activity) {
						out.fail("%s's pull_request trigger names unrecognized activity %q", target.Workflow, activity)
					}
				}
			}
			if !nameRead {
				return
			}
			want := slices.Clone(defaultPullRequestTypes)
			if draftName {
				want = append(want, "ready_for_review")
			}
			var missing []string
			for _, event := range want {
				if !slices.Contains(types, event) {
					missing = append(missing, event)
				}
			}
			if len(missing) > 0 {
				out.fail("%s job %q must run on the pull_request types %s, but the trigger leaves out %s", target.Workflow, job, strings.Join(want, ", "), strings.Join(missing, ", "))
			}
		})
	})
}

func workflowTypes(value evidence.Value) ([]string, bool) {
	switch {
	case value.IsText():
		return []string{value.Text()}, true
	case value.IsList():
		return value.TextList(false, "pull_request trigger enumerated no types"), true
	default:
		return nil, false
	}
}

func stagingPushFilter(push evidence.Value, stagingBranches string) (staging, alone bool) {
	if push.Missing() || push.Null() {
		return true, false
	}
	names := push.Keys()
	branches := push.Field("branches")
	if branches.Missing() {
		return false, false
	}
	list := branches.TextList(false, "push trigger enumerated no branches")
	staging = slices.Contains(list, stagingBranches)
	return staging, staging && len(names) == 1 && len(list) == 1
}
