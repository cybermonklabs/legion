package main

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cmd/merge-bot-check/internal/evidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

const stagingBranches = "automation/merge-bot/**"

const (
	ciReadyCondition = "github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft"
	ciReadyName      = "${{ (" + ciReadyCondition + ") && 'ci' || 'ci (not run)' }}"

	ciPrepareCondition = "github.event_name == 'pull_request' && !github.event.pull_request.draft && (!inputs.selection || inputs.selection == 'required')"
)

// packageJobNames reads the two package jobs the settings name: the job that reads the selection,
// and the job that runs each part of it. No job name is a literal here, as none is anywhere else
// in this check.
func (target requiredSetTarget) packageJobNames() (prepare, part string, ok bool) {
	if len(target.PackageJobs) != 2 {
		return "", "", false
	}
	return target.PackageJobs[0], target.PackageJobs[1], true
}

func ciPartCondition(prepare string) string {
	return fmt.Sprintf("github.event_name == 'pull_request' && needs.%s.outputs.parts != ''", prepare)
}

func ciJoinCondition(prepare, part string) string {
	return fmt.Sprintf("(!cancelled() || needs.%s.result == 'cancelled' || needs.%s.result == 'cancelled') && (%s)", prepare, part, ciReadyCondition)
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
				staging, branchesOnly := stagingPushFilter(config.Field("push"))
				hasStagingPush = staging
				if !branchesOnly {
					out.fail("%s has a push trigger that does not take a branches filter alone; it must take branches and no other filter, with '%s' among them", target.Workflow, stagingBranches)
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
	reportNamed := 0
	// The pull-request workflow may split its test selection across the package jobs the settings
	// name. A staging push runs none of them, and its run lists every one of them skipped, so the
	// workflow holds all of them or none.
	partitioned := len(target.PackageJobs) > 0
	for _, name := range target.PackageJobs {
		partitioned = partitioned && !jobs.Field(name).Missing()
	}
	for _, job := range jobs.Keys() {
		fields := jobs.Field(job)
		packageJob := partitioned && slices.Contains(target.PackageJobs, job)
		if job != contracts.CIJob && !packageJob {
			// A staging push's run lists ci, the one configured job beside it, and the package
			// jobs where the workflow holds them all, and no other job, since GitHub lists a job
			// its condition skips too. GitHub lists a job under its display name, or its key where
			// it has none, and one job of a matrix for each entry. A job that takes ci's check
			// name would make a run list ci twice. A name this check cannot read leaves the job
			// unread, and the count of the configured name with it.
			judgeEvidence(out, func() {
				name := fields.Field("name").OptionalText()
				listed := cmp.Or(name, job)
				if !fields.Field("uses").Missing() {
					// A called workflow declares its own jobs, which this check does not read, so
					// the names the run lists for this job, and how many, are unread. It counts
					// towards no name.
					fields.Unread(fmt.Sprintf("job %q calls another workflow, whose jobs this check does not read", listed))
					return
				}
				if target.ReportJob != "" && listed == target.ReportJob {
					reportNamed++
				}
				switch {
				case name == contracts.CIJob || name == ciReadyName:
					out.fail("%s job %q takes the check name %s, so a run would list two jobs named %s", target.Workflow, job, contracts.CIJob, contracts.CIJob)
				case target.ReportJob == "" || listed != target.ReportJob:
					out.fail("%s has the job %q; a staging push's run lists %s%s%s, and no other job, since GitHub lists a job it skips too",
						target.Workflow, listed, contracts.CIJob, besideCIJob(target.ReportJob), besidePackageJobs(target.PackageJobs))
				case reportNamed > 1:
					out.fail("%s has two jobs GitHub lists as %q; a staging push's run lists that job once, and nothing tells two of them apart",
						target.Workflow, target.ReportJob)
				case !fields.Field("strategy").Missing():
					out.fail("%s job %q takes a strategy, so its run lists one job for each entry of the matrix, not the one job %q", target.Workflow, listed, target.ReportJob)
				}
			})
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
		if job != contracts.CIJob {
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
	if jobs.Field(contracts.CIJob).Missing() {
		out.fail("%s has no job %s", target.Workflow, contracts.CIJob)
	}
}

// besideCIJob names the configured job the workflow may hold beside ci, for a failure message.
func besideCIJob(report string) string {
	if report == "" {
		return ""
	}
	return fmt.Sprintf(", and may list %q", report)
}

// besidePackageJobs names the configured package jobs, which the workflow holds all of or none.
func besidePackageJobs(packages []string) string {
	if len(packages) == 0 {
		return ""
	}
	return fmt.Sprintf(", and may list %s together", strings.Join(packages, " and "))
}

func (target requiredSetTarget) checkPackageJob(out *result, job string, fields evidence.Value) {
	prepareJob, partJob, ok := target.packageJobNames()
	if !ok {
		return
	}
	if !fields.Field("continue-on-error").Missing() {
		out.fail("%s job %q must not set continue-on-error", target.Workflow, job)
	}
	name, needs, strategy := fields.Field("name"), fields.Field("needs"), fields.Field("strategy")
	if job != contracts.CIJob && !name.Missing() {
		out.fail("%s job %q must not set a name", target.Workflow, job)
	}
	if job != partJob && !strategy.Missing() {
		out.fail("%s job %q must not set a strategy", target.Workflow, job)
	}
	var wantCondition string
	switch job {
	case prepareJob:
		wantCondition = ciPrepareCondition
		if !needs.Missing() {
			out.fail("%s job %q must not depend on other jobs", target.Workflow, job)
		}
	case partJob:
		wantCondition = ciPartCondition(prepareJob)
		if needs.Missing() || !needs.MatchesText(prepareJob, "is not a readable dependency") {
			out.fail("%s job %q must have needs: %s", target.Workflow, job, prepareJob)
		}
		if !hasPackagePartMatrix(strategy, prepareJob) {
			out.fail("%s job %q must have strategy.matrix.part as its only matrix dimension", target.Workflow, job)
		}
	case contracts.CIJob:
		wantCondition = ciJoinCondition(prepareJob, partJob)
		if name.OptionalText() != ciReadyName {
			out.fail("%s job %q must use the name %s", target.Workflow, job, ciReadyName)
		}
		if !needs.IsList() || !slices.Equal(needs.TextList(true, "is not a dependency list"), []string{prepareJob, partJob}) {
			out.fail("%s job %q must have needs: [%s, %s]", target.Workflow, job, prepareJob, partJob)
		}
	}
	if condition := fields.Field("if"); condition.Missing() || !condition.MatchesText(wantCondition, "is not a readable condition") {
		out.fail("%s job %q must run with if: %s", target.Workflow, job, wantCondition)
	}
}

func hasPackagePartMatrix(strategy evidence.Value, prepareJob string) bool {
	if !strategy.IsObject() {
		return false
	}
	matrix := strategy.Field("matrix")
	if !matrix.IsObject() || !slices.Equal(matrix.Keys(), []string{"part"}) {
		return false
	}
	part := matrix.Field("part")
	return part.IsText() && part.Text() == fmt.Sprintf("${{ fromJSON(needs.%s.outputs.parts) }}", prepareJob)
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
		if condition.MatchesText(ciReadyCondition, "is not a readable condition") && !draftName && (text == "" || text == contracts.CIJob) {
			out.fail("%s job %q skips a draft under the check name %q, which GitHub reports as a passing check; name it %s", target.Workflow, job, contracts.CIJob, ciReadyName)
			return draftName
		}
	}
	switch {
	case draftName:
		if condition.Missing() || !condition.MatchesText(ciReadyCondition, "is not a readable condition") {
			out.fail("%s job %q is named %s only on a staging push or a pull request that is not a draft, so it must run with if: %s", target.Workflow, job, contracts.CIJob, ciReadyCondition)
		}
	case text != "" && text != contracts.CIJob:
		out.fail("%s job %q must keep the check name %q, or skip only a draft under the name %s", target.Workflow, job, contracts.CIJob, ciReadyName)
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

// stagingPushFilter reads the push trigger of the pull-request workflow. staging reports whether
// its branches name the bot's staging refs, which the approved rule requires to be present, beside
// any other branch. branchesOnly reports whether the trigger takes a branches filter and no other
// filter: a path or tag filter, or no filter at all, is no approved form.
func stagingPushFilter(push evidence.Value) (staging, branchesOnly bool) {
	if push.Missing() || push.Null() {
		return false, false
	}
	names := push.Keys()
	branches := push.Field("branches")
	if branches.Missing() {
		return false, false
	}
	list := branches.TextList(false, "push trigger enumerated no branches")
	return slices.Contains(list, stagingBranches) && branchFilterStarts(list), len(names) == 1
}

// stagingRefExamples are refs of the shape the merge bot pushes a staging to: two stagings, with a
// first push and a later one of each. A branch filter must treat them alike, since every staging
// push must start a run of the workflow.
var stagingRefExamples = []string{
	"automation/merge-bot/00000000-0000-7000-8000-000000000000/1",
	"automation/merge-bot/00000000-0000-7000-8000-000000000000/2",
	"automation/merge-bot/0191f0a0-1b2c-7d3e-8f40-5a6b7c8d9e0f/11",
	"automation/merge-bot/ffffffff-ffff-7fff-bfff-ffffffffffff/3",
	// A UUID version 7 takes 8, 9, a or b as the first character of its fourth group, and any hex
	// digit elsewhere, so a pattern that reads one group apart must meet each of them.
	"automation/merge-bot/5c3d2e1f-9a8b-7c6d-9e0f-1a2b3c4d5e6f/4",
	"automation/merge-bot/abcdef01-2345-7678-abcd-ef0123456789/12",
}

// branchFilterStarts reports whether a push trigger with this branches filter starts a run of
// every merge bot staging push. GitHub takes the last pattern of the list that matches a ref: an
// exclusion, a pattern that starts with !, takes back the refs the patterns before it matched, and
// a later pattern matches them again. A pattern that takes back some staging refs and not others
// leaves part of the stagings with no run, which is no approved form.
func branchFilterStarts(list []string) bool {
	starts, uneven := false, false
	for _, pattern := range list {
		exclude := strings.HasPrefix(pattern, "!")
		all, _, read := branchPatternCovers(strings.TrimPrefix(pattern, "!"))
		if !read {
			// The pattern holds a character this check does not read. An exclusion of it may take
			// the staging pushes; a pattern that is no exclusion gives back no certainty.
			if exclude {
				return false
			}
			continue
		}
		// A pattern covers the staging refs where it matches every example and reads no character
		// class: a class picks characters of one position, which the examples cannot stand for,
		// so a pattern holding one may match each example and miss a staging it never shows.
		switch {
		case all && !strings.ContainsRune(strings.TrimPrefix(pattern, "!"), '['):
			starts, uneven = !exclude, false
		case exclude && touchesStagingRefs(strings.TrimPrefix(pattern, "!")):
			// The exclusion can take back refs under the staging prefix, whether or not the
			// examples show one. Only an exclusion of refs that cannot be a staging push passes.
			uneven = true
		}
	}
	return starts && !uneven
}

// branchPatternCovers reports whether a GitHub branch pattern matches every staging ref example,
// whether it matches any of them, and whether this check reads the pattern at all.
func branchPatternCovers(pattern string) (all, some, read bool) {
	expression, readable := branchPatternExpression(pattern)
	if !readable {
		return false, false, false
	}
	match, err := regexp.Compile(expression)
	if err != nil {
		return false, false, false
	}
	all = true
	for _, ref := range stagingRefExamples {
		if match.MatchString(ref) {
			some = true
		} else {
			all = false
		}
	}
	return all, some, true
}

// touchesStagingRefs reports whether a branch pattern can match a ref under the staging prefix.
// The literal start of the pattern, up to its first wildcard or character class, decides: a start
// that neither is part of the prefix nor begins with it matches no staging push. A ? repeats the
// character before it zero or one time, so a literal that ends there stands for two starts.
func touchesStagingRefs(pattern string) bool {
	starts := []string{pattern}
	if i := strings.IndexAny(pattern, "*?+["); i >= 0 {
		literal := pattern[:i]
		starts = []string{literal}
		if pattern[i] == '?' && literal != "" {
			starts = append(starts, literal[:len(literal)-1])
		}
	}
	return slices.ContainsFunc(starts, func(start string) bool {
		return strings.HasPrefix(stagingRefPrefix, start) || strings.HasPrefix(start, stagingRefPrefix)
	})
}

// stagingRefPrefix is where the merge bot pushes every staging.
const stagingRefPrefix = "automation/merge-bot/"

// plainCharacterClass matches a character class of letters, digits and ranges of them, which a
// regular expression reads as GitHub's filter pattern does.
var plainCharacterClass = regexp.MustCompile(`^\[[0-9A-Za-z](-?[0-9A-Za-z])*\]$`)

// branchPatternExpression reads a GitHub branch pattern as a regular expression: * matches any
// characters but /, ** matches any characters, and ? and + repeat the character before them, zero
// or one and one or more. A character class, or a repetition of a wildcard, is a pattern this
// check does not read.
func branchPatternExpression(pattern string) (string, bool) {
	var expression strings.Builder
	expression.WriteString("^")
	repeatable := false
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				expression.WriteString(".*")
				i++
			} else {
				expression.WriteString("[^/]*")
			}
			repeatable = false
		case '?', '+':
			if !repeatable {
				return "", false
			}
			expression.WriteByte(c)
			repeatable = false
		case '[':
			// A character class, which GitHub reads as a regular expression does. The check reads
			// a plain one: letters, digits and ranges, with no negation and no path separator.
			end := strings.IndexByte(pattern[i:], ']')
			if end < 0 {
				return "", false
			}
			class := pattern[i : i+end+1]
			if !plainCharacterClass.MatchString(class) {
				return "", false
			}
			expression.WriteString(class)
			i += end
			repeatable = true
		case ']':
			return "", false
		default:
			expression.WriteString(regexp.QuoteMeta(string(c)))
			repeatable = true
		}
	}
	expression.WriteString("$")
	return expression.String(), true
}
