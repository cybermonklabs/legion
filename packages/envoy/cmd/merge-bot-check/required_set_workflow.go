package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cmd/merge-bot-check/internal/evidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const stagingBranches = "automation/merge-bot/**"

const (
	ciReadyCondition = "github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft"
	ciReadyName      = "${{ (" + ciReadyCondition + ") && 'ci' || 'ci (not run)' }}"

	ciPrepareJob       = "prepare-packages"
	ciPartJob          = "package-part"
	ciPrepareCondition = "github.event_name == 'pull_request' && !github.event.pull_request.draft && (!inputs.selection || inputs.selection == 'required') && (github.event.pull_request.head.repo.full_name != github.repository || github.event.pull_request.user.login == 'dependabot[bot]')"
	ciPartCondition    = "github.event_name == 'pull_request' && needs.prepare-packages.outputs.parts != ''"
	ciJoinCondition    = "(!cancelled() || needs.prepare-packages.result == 'cancelled' || needs.package-part.result == 'cancelled') && (" + ciReadyCondition + ")"

	ciForkRoute            = "${{ github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name != github.repository }}"
	ciForkPrepareCondition = "github.event_name == 'pull_request' && !github.event.pull_request.draft && (!inputs.selection || inputs.selection == 'required') && github.event.pull_request.head.repo.full_name == github.repository && github.event.pull_request.user.login == 'dependabot[bot]'"
	ciForkPartCondition    = "github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name == github.repository && needs.prepare-packages.outputs.parts != ''"
)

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
				staging, alone := stagingPushFilter(config.Field("push"))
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
	var forkRoute bool
	if ci := jobs.Field(mergebot.CICheck); partitioned && !ci.Missing() {
		judgeEvidence(out, func() {
			flag := ci.Field("env").ParameterObject().Field("LEGION_FORK_PR")
			forkRoute = !flag.Missing()
			if forkRoute && !flag.MatchesText(ciForkRoute, "is not a readable fork route") {
				out.fail("%s job %q must derive LEGION_FORK_PR from GitHub's head repository", target.Workflow, mergebot.CICheck)
			}
		})
	}
	for _, job := range jobs.Keys() {
		fields := jobs.Field(job)
		if job != mergebot.CICheck && !(partitioned && (job == ciPrepareJob || job == ciPartJob)) {
			out.fail("%s has unexpected job %q; expected ci alone or ci with both prepare-packages and package-part", target.Workflow, job)
			continue
		}
		judgeEvidence(out, func() {
			if len(fields.Keys()) == 0 {
				fields.Unread(fmt.Sprintf("job %q enumerated no fields", job))
			}
			if partitioned {
				target.checkPackageJob(out, job, fields, forkRoute)
			} else if !fields.Field("needs").Missing() {
				out.fail("%s job %q must not depend on other jobs", target.Workflow, job)
			}
		})
		judgeEvidence(out, func() {
			if len(fields.Keys()) != 0 {
				checkCIExecution(fields)
			}
		})
		if job != mergebot.CICheck {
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
	if jobs.Field(mergebot.CICheck).Missing() {
		out.fail("%s has no job %s", target.Workflow, mergebot.CICheck)
	}
}

func (target requiredSetTarget) checkPackageJob(out *result, job string, fields evidence.Value, forkRoute bool) {
	if !fields.Field("continue-on-error").Missing() {
		out.fail("%s job %q must not set continue-on-error", target.Workflow, job)
	}
	name, needs, strategy := fields.Field("name"), fields.Field("needs"), fields.Field("strategy")
	if job != mergebot.CICheck && !name.Missing() {
		out.fail("%s job %q must not set a name", target.Workflow, job)
	}
	if job != ciPartJob && !strategy.Missing() {
		out.fail("%s job %q must not set a strategy", target.Workflow, job)
	}
	var wantCondition string
	switch job {
	case ciPrepareJob:
		wantCondition = ciPrepareCondition
		if forkRoute {
			wantCondition = ciForkPrepareCondition
		}
		if !needs.Missing() {
			out.fail("%s job %q must not depend on other jobs", target.Workflow, job)
		}
	case ciPartJob:
		wantCondition = ciPartCondition
		if forkRoute {
			wantCondition = ciForkPartCondition
		}
		if needs.Missing() || !needs.MatchesText(ciPrepareJob, "is not a readable dependency") {
			out.fail("%s job %q must have needs: %s", target.Workflow, job, ciPrepareJob)
		}
		if !hasPackagePartMatrix(strategy) {
			out.fail("%s job %q must have strategy.matrix.part as its only matrix dimension", target.Workflow, job)
		}
	case mergebot.CICheck:
		wantCondition = ciJoinCondition
		if name.OptionalText() != ciReadyName {
			out.fail("%s job %q must use the name %s", target.Workflow, job, ciReadyName)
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
	if runner.IsList() {
		runner.TextList(false, "the job has no recorded runner labels")
	} else {
		runner.RequireText("the audit requires a recorded runner label or list of labels")
	}
	for _, step := range rows {
		run, action, wait := step.Field("run"), step.Field("uses"), step.Field("wait")
		switch {
		// A wait step names the step it waits for and executes nothing of its own, so it
		// emits no check and carries neither run nor uses (ci.yaml's `- wait: free-disk`).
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
	text := name.OptionalText()
	draftName := text == ciReadyName
	if hasCondition := !condition.Missing(); hasCondition {
		if condition.MatchesText(ciReadyCondition, "is not a readable condition") && !draftName && (text == "" || text == mergebot.CICheck) {
			out.fail("%s job %q skips a draft under the check name %q, which GitHub reports as a passing check; name it %s", target.Workflow, job, mergebot.CICheck, ciReadyName)
			return draftName
		}
	}
	switch {
	case draftName:
		if condition.Missing() || !condition.MatchesText(ciReadyCondition, "is not a readable condition") {
			out.fail("%s job %q is named %s only on a staging push or a pull request that is not a draft, so it must run with if: %s", target.Workflow, job, mergebot.CICheck, ciReadyCondition)
		}
	case text != "" && text != mergebot.CICheck:
		out.fail("%s job %q must keep the check name %q, or skip only a draft under the name %s", target.Workflow, job, mergebot.CICheck, ciReadyName)
	case !condition.Missing():
		out.fail("%s job %q must run on every pull request and every push to %s, with no if, or skip only a draft with if: %s", target.Workflow, job, stagingBranches, ciReadyCondition)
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

func stagingPushFilter(push evidence.Value) (staging, alone bool) {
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
