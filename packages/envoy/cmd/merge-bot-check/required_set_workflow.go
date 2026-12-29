package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cmd/merge-bot-check/internal/evidence"
)

var workflowJobKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

const ciReadyCondition = "github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft"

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
	for _, job := range jobs.Keys() {
		fields := jobs.Field(job)
		if job != target.CIJob {
			out.fail("%s has unexpected job %q; a staging push's run must list %s alone, since GitHub lists a skipped job too", target.Workflow, job, target.CIJob)
			continue
		}
		judgeEvidence(out, func() {
			if len(fields.Keys()) == 0 {
				fields.Unread(fmt.Sprintf("job %q enumerated no fields", job))
			}
			if !fields.Field("needs").Missing() {
				out.fail("%s job %q must not depend on other jobs", target.Workflow, job)
			}
		})
		judgeEvidence(out, func() {
			if len(fields.Keys()) != 0 {
				checkCIExecution(fields)
			}
		})
		draftName := false
		nameRead := judgeEvidence(out, func() {
			draftName = target.checkCIJob(out, job, fields)
		})
		if hasPullRequest {
			target.checkPullRequestTrigger(out, job, config.Field("pull_request"), draftName, nameRead)
		}
	}
	if jobs.Field(target.CIJob).Missing() {
		out.fail("%s has no job %s", target.Workflow, target.CIJob)
	}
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
	quotedCheck := strings.ReplaceAll(target.CICheck, "'", "''")
	ciReadyName := "${{ (" + ciReadyCondition + ") && '" + quotedCheck + "' || '" + quotedCheck + " (not run)' }}"
	text := name.OptionalText()
	effectiveName := text
	if effectiveName == "" {
		effectiveName = job
	}
	draftName := text == ciReadyName
	if hasCondition := !condition.Missing(); hasCondition {
		if condition.MatchesText(ciReadyCondition, "is not a readable condition") && !draftName && effectiveName == target.CICheck {
			out.fail("%s job %q skips a draft under the check name %q, which GitHub reports as a passing check; name it %s", target.Workflow, job, target.CICheck, ciReadyName)
			return draftName
		}
	}
	switch {
	case draftName:
		if condition.Missing() || !condition.MatchesText(ciReadyCondition, "is not a readable condition") {
			out.fail("%s job %q is named %s only on a staging push or a pull request that is not a draft, so it must run with if: %s", target.Workflow, job, target.CICheck, ciReadyCondition)
		}
	case effectiveName != target.CICheck:
		out.fail("%s job %q must keep the check name %q, or skip only a draft under the name %s", target.Workflow, job, target.CICheck, ciReadyName)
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
