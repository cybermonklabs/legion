package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func taskLaunchDefinition(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) dispatch.WorkflowTask {
	definition := attempt.Definition
	definition.Merges = nil
	if snapshot.Plan == nil || attempt.TaskKey == "" {
		return definition
	}
	var selectedID string
	if i := slices.IndexFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == attempt.TaskKey }); i >= 0 {
		selectedID = snapshot.Tasks[i].ID
	}
	for _, selected := range snapshot.Plan.Tasks {
		if selected.Role != definition.Role {
			continue
		}
		key := selected.BlockID
		if key == "" {
			key = "default/" + selected.ID
		}
		if selected.ID == selectedID && selectedID != "" || selectedID == "" && key == attempt.TaskKey {
			definition.Merges = selected.Merges
		}
		if key == attempt.TaskKey {
			definition.Text = selected.Text
			definition.Guidance = selected.Guidance
			definition.RolePrompt = selected.RolePrompt
		}
	}
	return definition
}

type taskTextOptions struct {
	CommentReviews bool
	TaskByCommand  bool
	// ServesAs is the built-in role that a role of the plan or the repository serves as.
	ServesAs claim.Role
	RoleType string
	Runs     claim.Role
	Branch   *taskbranch.Choice
}

func (w *workflowRuntime) taskLaunchBranch(ctx context.Context, snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt,
	launch store.SavedTaskLaunch, placement report.Placement) (*taskbranch.Choice, error) {
	if !taskbranch.ProducesWork(taskLaunchDefinition(snapshot, attempt)) {
		return nil, nil
	}
	launches, err := w.bootStore.TaskLaunchBranches(ctx, launch.Issue)
	if err != nil {
		return nil, err
	}
	chosen := taskbranch.Choose(snapshot, attempt, placement, launches)
	return &chosen, w.bootStore.RecordTaskLaunchBranch(ctx, launch, chosen.Branch)
}

func renderTaskLaunchBrief(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, launch store.SavedTaskLaunch, confirmed report.Confirmation, options taskTextOptions) (string, error) {
	p, reviewBase := *confirmed.Placement, confirmed.ReviewBase
	definition := taskLaunchDefinition(snapshot, attempt)
	if options.TaskByCommand && !claim.ByCommand(cmp.Or(options.ServesAs, options.Runs, taskRuntimeRole(definition.Role))) {
		return "", fmt.Errorf("the text of task %s of %s: the text of the role %q is not ready for an agent that gets its task with a command", launch.Task, launch.Issue, definition.Role)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Work on task %s of %s as %s.", launch.Task, launch.Issue, definition.Role)
	if p.Revision != "" {
		fmt.Fprintf(&text, "\n\nUse %s at revision %s.", p.Repository, p.Revision)
		if (taskLaunchSpec{Definition: definition, Placement: p, Outside: isOutsideTaskLaunch(launch), Worker: launch.Claim}).usesMergeCopy() {
			fmt.Fprintf(&text, " The command that opens your working copy at this revision is `jj -R \"$LEGION_WORKSPACE\" new %s`: run it first.", p.Revision)
		}
	}
	if p.CheckoutRevision != "" && p.CheckoutRevision != p.Revision {
		fmt.Fprintf(&text, "\n\nStart the task workspace at input revision %s.", p.CheckoutRevision)
	}
	if check := definition.Check; check != nil {
		fmt.Fprintf(&text, "\n\nRun the assigned Verification check %s from approved version %d. Record its result at %s.",
			check.Reference, check.ApprovedVersion, p.Revision)
	}
	if reviewBase != "" && taskUsesReviewRange(definition) {
		fmt.Fprintf(&text, "\n\nUse %s as the base commit for this review.", reviewBase)
	}
	if p.PullRequest != 0 {
		fmt.Fprintf(&text, "\n\nAssigned pull request: %s#%d.", p.Repository, p.PullRequest)
		if taskUsesReviewRange(definition) {
			text.WriteString("\n\n`" + shellprefix.LegionProgram + " review-read diff` reads the recorded pull request range. If it fails, record its diagnostic and the evidence you could read. Do not substitute another comparison.")
			if p.RepositoryID > 0 && p.PullID > 0 && commitid.Valid(p.Revision) && !commitid.Zero(p.Revision) {
				fmt.Fprintf(&text, "\n\nPost your own GitHub review with `gh api repos/%s/pulls/%d/reviews`. Set `commit_id` to `%s` and supply the review `body` and inline `comments`.", p.Repository, p.PullRequest, p.Revision)
				if options.CommentReviews {
					text.WriteString(" Set `event` to `COMMENT`.")
				} else {
					text.WriteString(" Set `event` to `APPROVE` for a passing review or `REQUEST_CHANGES` for a failing review.")
					text.WriteString(" If this head only adds a merge of the base branch, GitHub's `reviewDecision` is already `APPROVED`, and that approval covers all of the pull request's own changes, set `event` to `COMMENT` for a correct merge or `REQUEST_CHANGES` for a faulty one. A merge whose hand-resolved conflicts only combine the two sides counts as such a merge; any other edit in it is a change to the pull request. Do not post a new `APPROVE` for such a merge.")
				}
				fmt.Fprintf(&text, " Check that GitHub's `base.repo.id` is `%d` and pull request `id` is `%d`.", p.RepositoryID, p.PullID)
				text.WriteString(" Verify the assigned pull request still has that head before posting. If the head or pull request identity changed, tell the architect and wait for the next assignment. Report your verdict to Dispatch through your task's completion route.")
			}
		}
	}
	if snapshot.Plan != nil && snapshot.Plan.MergeMode == dispatch.ExplicitMerges && p.PullRequest == 0 {
		for _, task := range snapshot.Plan.Tasks {
			if task.MergeOf == definition.ID {
				fmt.Fprintf(&text, "\n\nTask %s delivers your work. If your work changes the repository, prepare or reuse its pull request before reporting.", task.ID)
				break
			}
		}
	}
	if b := options.Branch; b != nil {
		text.WriteString("\n\n" + b.Brief(p))
	}
	if definition.RolePrompt != nil {
		writeTaskBriefSection(&text, "Role prompt", *definition.RolePrompt)
	}
	writeTaskBriefSection(&text, "Task instructions", definition.Text)
	writeTaskBriefSection(&text, "Skills", definition.Guidance.Skills)
	writeTaskBriefSection(&text, "Docs", definition.Guidance.Docs)
	for _, input := range attempt.Inputs {
		if source, found := taskAttemptOf(snapshot, input.Attempt); found && source.Report != nil {
			r := source.Report
			fmt.Fprintf(&text, "\n\nInput %s at %s: %s\n", source.TaskKey, r.Commit, r.Summary)
			if r.ID != "" && r.Run == source.ID && r.Launch != 0 {
				fmt.Fprintf(&text, "Input report %s (attempt %s, launch %d).\n", r.ID, r.Run, r.Launch)
			}
			if word := report.HandoffPhase(source.Definition.Role); word != "" && r.HandoffID != "" &&
				r.HandoffVersion > 0 && r.Issue != "" && r.Session != "" {
				fmt.Fprintf(&text, "Handoff %s from session %s. Read it with `dispatch handoff-read --issue %s --phase %s --version %d`.\n",
					r.HandoffID, r.Session, r.Issue, word, r.HandoffVersion)
			}
			text.WriteString(r.Body)
		}
	}
	for _, input := range attempt.Definition.DependencyInputs {
		if input.Revision != "" && input.Repository != "" {
			fmt.Fprintf(&text, "\n\nRequired result from %s (%s) in %s at %s.", input.Issue, input.TaskKey, input.Repository, input.Revision)
		} else if input.Revision != "" {
			fmt.Fprintf(&text, "\n\nRequired result from %s (%s) at %s.", input.Issue, input.TaskKey, input.Revision)
		}
	}
	writeTaskBriefFindings(&text, snapshot, attempt)
	if taskNeedsRoundCoordination(snapshot, attempt) {
		text.WriteString("\n\nPlan the fix together before starting the next correction. Review the recorded findings with the agents who checked the work.")
	}
	writeTaskBriefCurrentCheckFailures(&text, snapshot, p, claim.Role(definition.Role))
	for _, failure := range snapshot.CIFailures {
		if failure.Fix != attempt.ID {
			continue
		}
		fmt.Fprintf(&text, "\n\nCI check %s failed in %s at revision %s", failure.Check, failure.Repository, failure.Head)
		if failure.JobName != nil && *failure.JobName != "" {
			fmt.Fprintf(&text, " on job %s", *failure.JobName)
		}
		text.WriteByte('.')
		if failure.LogURL != nil && *failure.LogURL != "" {
			fmt.Fprintf(&text, "\n[Job log](%s)", *failure.LogURL)
		}
	}
	writePrecedingTaskReview(&text, snapshot, attempt, confirmed)
	if options.TaskByCommand {
		work := text.String()
		if supervise.MergerRulesApply(taskRuntimeRole(definition.Role), "") {
			work = supervise.MergingTaskByCommand(work, launch.Issue, options.CommentReviews)
		}
		task := reportedTask(snapshot, attempt, definition, options.RoleType, p)
		return work + "\n\n" + task.ReportSection(), nil
	}

	if attestsWithImplementationRole(definition, cmp.Or(definition.Type, options.RoleType)) &&
		definition.Merges != nil && *definition.Merges {
		text.WriteString("\n\n" + nativeResultPullInstruction)
	}

	at := phase.Phase("step")
	switch claim.Role(definition.Role) {
	case claim.RolePlanner:
		at = phase.Phase("planning")
	case claim.RoleImplementer, "joiner":
		at = phase.Implementing
	case claim.RoleTester:
		at = phase.Testing
	case claim.RoleReviewer:
		at = phase.Reviewing
	}
	if at == phase.Implementing && len(definition.Attests) != 0 {
		at = phase.Reviewing
	}
	if head, asks := checkReportHead(snapshot, attempt, definition, p, at, options.Branch != nil); asks {
		if head == "" {
			head = "the commit you checked"
		}
		fmt.Fprintf(&text, "\n\nIn `handoff_complete`, give `report` as JSON text with `head` set to %s. "+
			"Without `report`, the tool names the commit your working copy stands on, and the merge of a pull request waits until each of its checks names the pull request's head.", head)
	}
	identity := reportTaskIdentity{Run: launch.Attempt, Launch: launch.Launch, BindingID: launch.BindingID,
		reportTaskContext: reportTaskContext{Phase: at, ReportWriteRoute: confirmed.ReportWriteRoute}}
	if b := options.Branch; b != nil && b.OwnCopy(p) {
		identity.Branch = b.Branch
	}
	if attempt.TeamIssue != "" && attempt.TeamIssue != launch.Issue {
		identity.Issue = launch.Issue
	}
	encoded, _ := json.Marshal(identity)
	fmt.Fprintf(&text, "\n\nTask report identity: %s", encoded)
	return text.String(), nil
}

// checkReportHead tells a check that writes no branch of its own, such as an acceptance in its
// owner's issue working copy, which commit its report names: the revision its placement names, else
// the one commit its inputs checked, else none (""). Without `report`, the report tool names the
// commit the working copy stands on (handoff-record.ts standingReport), for an acceptance the
// default branch, and Dispatch starts no merger until each check of the merge names the pull
// request's head (generatedInputs).
func checkReportHead(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, definition dispatch.WorkflowTask,
	p report.Placement, at phase.Phase, ownBranch bool) (string, bool) {
	if at != phase.Step || ownBranch || len(attempt.Inputs) == 0 || strings.HasPrefix(definition.ID, "generated/") ||
		definition.Role == string(claim.RoleMerger) || definition.Role == string(claim.RoleRetro) {
		return "", false
	}
	if commitid.Valid(p.Revision) && !commitid.Zero(p.Revision) {
		return p.Revision, true
	}
	head := ""
	for _, input := range attempt.Inputs {
		source, found := taskAttemptOf(snapshot, input.Attempt)
		if !found || source.Report == nil || !commitid.Valid(source.Report.Commit) || commitid.Zero(source.Report.Commit) ||
			head != "" && head != source.Report.Commit {
			return "", true
		}
		head = source.Report.Commit
	}
	return head, true
}

const nativeResultPullInstruction = "Include `pull_request` in the JSON `report` only for a pull request your own task delivers. Omit it for the pull request whose work you checked. Give its `repository`, `number`, `repository_id` from GitHub's `base.repo.id`, and `pull_id` from `id`."

func attestsWithImplementationRole(definition dispatch.WorkflowTask, roleType string) bool {
	return len(definition.Attests) != 0 && report.IsProducerTask(definition.Role, roleType, nil)
}

func writeTaskBriefCurrentCheckFailures(text *strings.Builder, snapshot dispatch.WorkflowSnapshot, placement report.Placement, role claim.Role) {
	if !snapshot.Open || role == claim.RoleMerger || role == claim.RoleRetro {
		return
	}
	pull := taskLaunchPull(snapshot, placement.Repository, placement.PullRequest, nil, false)
	if pull == nil || pull.State != "open" || pull.Head == "" || taskMergerRuns(snapshot, *pull) {
		return
	}
	seen := make(map[string]bool)
	for _, set := range snapshot.Checks {
		if set.Head != pull.Head || !strings.EqualFold(set.Repository, pull.Repository) {
			continue
		}
		for _, check := range set.Checks {
			if seen[check.ID] || !workflow.CIFailed(check.State, check.Reason, check.CI) {
				continue
			}
			seen[check.ID] = true
			text.WriteString("\n\n")
			text.WriteString(workflow.CheckFailureMessage(snapshot.Issue, pull.Repository, pull.Number, check.ID, pull.Head))
		}
	}
}

// reportedTask is what the end of a task's text tells its agent about the report. Dispatch takes a
// failed task by its ID alone, which the rest of the text does not give.
func reportedTask(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, definition dispatch.WorkflowTask, roleType string, p report.Placement) taskway.Task {
	task := taskway.Task{Role: definition.Role, Type: definition.Type, RoleType: roleType, Production: legacyProductionTask(definition.BlockID),
		Revision: p.Revision, Repository: p.Repository, PullRequest: p.PullRequest}
	if attestsWithImplementationRole(definition, cmp.Or(definition.Type, roleType)) {
		task.Type = "reviewing"
		task.ReportOwnPull = definition.Merges != nil && *definition.Merges
	}
	task.Delivers = slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Key == attempt.TaskKey && slot.Serves != nil
	})
	for _, input := range attempt.Inputs {
		if source, found := taskAttemptOf(snapshot, input.Attempt); found && input.Attests {
			task.Judges = append(task.Judges, source.Task)
		}
	}
	return task
}

func writeTaskBriefSection(text *strings.Builder, heading, body string) {
	if body != "" {
		fmt.Fprintf(text, "\n\n### %s\n\n%s", heading, body)
	}
}

func writeTaskBriefFindings(text *strings.Builder, snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) {
	if len(attempt.Findings) == 0 {
		return
	}
	reports := make(map[string]dispatch.WorkflowAttempt)
	for _, source := range snapshot.Attempts {
		if source.Report != nil && source.Report.Run == source.ID {
			reports[source.Report.ID] = source
		}
	}
	seen := make(map[string]bool, len(attempt.Findings))
	text.WriteString("\n\n### Failure round findings")
	for _, id := range attempt.Findings {
		if seen[id] {
			continue
		}
		seen[id] = true
		fmt.Fprintf(text, "\n\nReport %s", id)
		source, found := reports[id]
		if !found {
			continue
		}
		r := source.Report
		fmt.Fprintf(text, " from task %s", source.TaskKey)
		revision := r.Commit
		if revision == "" {
			revision = source.TestedCommit
		}
		if revision != "" {
			fmt.Fprintf(text, " at revision %s", revision)
		}
		fmt.Fprintf(text, ".\nReport receipt %s.\n\n%s", taskBriefReceipt(*r), r.Summary)
		if len(source.ChecksNotPassed) != 0 {
			fmt.Fprintf(text, "\n\nChecks that did not pass: `%s`.", strings.Join(source.ChecksNotPassed, "`, `"))
		}
		if r.Body != "" {
			fmt.Fprintf(text, "\n\n%s", r.Body)
		}
	}
}

func taskNeedsRoundCoordination(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) bool {
	seen := make(map[string]bool)
	var needsCoordination func(dispatch.WorkflowAttempt) bool
	needsCoordination = func(current dispatch.WorkflowAttempt) bool {
		if seen[current.ID] {
			return false
		}
		seen[current.ID] = true
		rounds := make(map[string]bool)
		for prior := current; prior.ID != ""; prior, _ = taskAttemptOf(snapshot, prior.Previous) {
			if prior.FailureRound != "" && len(prior.Findings) != 0 {
				rounds[prior.FailureRound] = true
				if len(rounds) >= 3 {
					return true
				}
			}
		}
		if current.ID == attempt.ID && !taskUsesReviewRange(current.Definition) &&
			current.Definition.Role != "tester" && current.Definition.Type != "testing" {
			return false
		}
		for _, input := range current.Inputs {
			if prior, found := taskAttemptOf(snapshot, input.Attempt); found && needsCoordination(prior) {
				return true
			}
		}
		return false
	}
	return needsCoordination(attempt)
}

func writePrecedingTaskReview(text *strings.Builder, snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, confirmed report.Confirmation) {
	if !taskUsesReviewRange(attempt.Definition) {
		return
	}
	if comparison := confirmed.ReviewComparison; comparison != nil {
		if comparison.PreviousReceipt == "" {
			return
		}
		r := confirmed.PrecedingReview
		if r == nil || r.Issue != snapshot.Issue || r.Run == "" || r.ID != comparison.PreviousReceipt ||
			comparison.Previous != "" && r.Commit != comparison.Previous {
			return
		}
		revision := r.Commit
		if revision == "" && r.Run == attempt.Previous {
			if previous, found := taskAttemptOf(snapshot, r.Run); found && previous.TaskKey == attempt.TaskKey {
				revision = precedingReviewRevision(*r, previous.Launches)
			}
		}
		writeTaskReviewReport(text, *r, revision)
		if comparison.ProvesFull() && comparison.PreviousAncestor != nil && *comparison.PreviousAncestor &&
			commitid.Valid(comparison.Previous) && !commitid.Zero(comparison.Previous) {
			fmt.Fprintf(text, "\n\nFor this repeat review, run `%s review-read diff %s`.", shellprefix.LegionProgram, comparison.Previous)
		} else {
			text.WriteString("\n\nDo not pass a preceding revision to `" + shellprefix.LegionProgram + " review-read diff`; this launch has no proved incremental comparison.")
		}
		return
	}
	previous, found := taskAttemptOf(snapshot, attempt.Previous)
	if !found || previous.TaskKey != attempt.TaskKey || !taskUsesReviewRange(previous.Definition) {
		return
	}
	r := previous.Report
	if r == nil || r.ID == "" || r.Run != previous.ID {
		return
	}
	writeTaskReviewReport(text, *r, precedingReviewRevision(*r, previous.Launches))
}

func precedingReviewRevision(r report.Receipt, launches []dispatch.WorkflowLaunch) string {
	if r.Commit != "" {
		return r.Commit
	}
	for _, launch := range launches {
		if launch.Number == r.Launch && launch.Placement != nil {
			return launch.Placement.Revision
		}
	}
	return ""
}

func writeTaskReviewReport(text *strings.Builder, r report.Receipt, revision string) {
	fmt.Fprintf(text, "\n\nPreceding review report %s", taskBriefReceipt(r))
	if revision != "" {
		fmt.Fprintf(text, " at revision %s", revision)
	}
	fmt.Fprintf(text, ".\n\n%s", r.Summary)
	if r.Body != "" {
		fmt.Fprintf(text, "\n\n%s", r.Body)
	}
}

func taskBriefReceipt(r report.Receipt) string {
	if r.Launch != 0 {
		return fmt.Sprintf("%s (attempt %s, launch %d)", r.ID, r.Run, r.Launch)
	}
	return fmt.Sprintf("%s (attempt %s)", r.ID, r.Run)
}

func taskUsesReviewRange(task dispatch.WorkflowTask) bool {
	return task.Check == nil && !legacyProductionTask(task.BlockID) && report.IsReviewTaskRole(task.Role, task.Type)
}
