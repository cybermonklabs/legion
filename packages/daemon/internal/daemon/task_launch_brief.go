package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func taskLaunchDefinition(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) dispatch.WorkflowTask {
	definition := attempt.Definition
	if snapshot.Plan == nil || attempt.TaskKey == "" {
		return definition
	}
	for _, selected := range snapshot.Plan.Tasks {
		key := selected.BlockID
		if key == "" {
			key = "default/" + selected.ID
		}
		if key == attempt.TaskKey && selected.Role == definition.Role {
			definition.Text = selected.Text
			definition.Guidance = selected.Guidance
			definition.RolePrompt = selected.RolePrompt
			break
		}
	}
	return definition
}

type taskTextOptions struct {
	CommentReviews bool
	TaskByCommand  bool
	Branch         *taskbranch.Choice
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
	if options.TaskByCommand && !claim.ByCommand(taskRuntimeRole(definition.Role)) {
		return "", fmt.Errorf("the text of task %s of %s: the text of the role %q is not ready for an agent that gets its task with a command", launch.Task, launch.Issue, definition.Role)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Work on task %s of %s as %s.", launch.Task, launch.Issue, definition.Role)
	if p.Revision != "" {
		fmt.Fprintf(&text, "\n\nUse %s at revision %s.", p.Repository, p.Revision)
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
	writeTaskBriefFindings(&text, snapshot, attempt)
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
		return work + "\n\n" + reportedTask(snapshot, attempt, definition, p).ReportSection(), nil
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

func writeTaskBriefCurrentCheckFailures(text *strings.Builder, snapshot dispatch.WorkflowSnapshot, placement report.Placement, role claim.Role) {
	if !snapshot.Open || role == claim.RoleMerger || role == claim.RoleRetro {
		return
	}
	pull := taskLaunchPull(snapshot, placement.Repository, placement.PullRequest, nil)
	if pull == nil || pull.State != "open" || pull.Head == "" || taskMergeOrRetroRuns(snapshot, *pull) {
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

const taskBriefCheckSource = "task-brief-check"

func taskBriefCheckKey(launch store.SavedTaskLaunch, boundAt time.Time, check record.TaskCheckFailure) string {
	return fmt.Sprintf("%s/%s/%d/%s/%s/%s", launch.BindingID, boundAt.UTC().Format(time.RFC3339Nano),
		check.Pull, strings.ToLower(check.Repository), check.Head, check.Check)
}

func rememberTaskBriefChecks(ctx context.Context, pool *store.Pool, launch store.SavedTaskLaunch, brief report.SavedTaskText) error {
	var keys []string
	for paragraph := range strings.SplitSeq(brief.Text, "\n\n") {
		if check, ok := workflow.ReadTaskCheckFailureMessage(launch.Issue, paragraph); ok {
			keys = append(keys, taskBriefCheckKey(launch, *brief.BoundAt, check))
		}
	}
	if len(keys) == 0 {
		return nil
	}
	records := record.NewStore()
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range keys {
			if _, err := records.MarkProcessed(ctx, tx, taskBriefCheckSource, key); err != nil {
				return err
			}
		}
		return nil
	})
}

// reportedTask is what the end of a task's text tells its agent about the report. Dispatch takes a
// failed task by its ID alone, which the rest of the text does not give.
func reportedTask(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, definition dispatch.WorkflowTask, p report.Placement) taskway.Task {
	task := taskway.Task{Role: definition.Role, Type: definition.Type, Production: legacyProductionTask(definition.BlockID),
		Revision: p.Revision, Repository: p.Repository, PullRequest: p.PullRequest}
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
		fmt.Fprintf(text, ".\n[Report receipt](%s)\n\n%s", taskBriefReportPath(snapshot.Issue, source.ID, id), r.Summary)
		if len(source.ChecksNotPassed) != 0 {
			fmt.Fprintf(text, "\n\nChecks that did not pass: `%s`.", strings.Join(source.ChecksNotPassed, "`, `"))
		}
		if r.Body != "" {
			fmt.Fprintf(text, "\n\n%s", r.Body)
		}
	}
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
		writeTaskReviewReport(text, snapshot.Issue, *r, revision)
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
	writeTaskReviewReport(text, snapshot.Issue, *r, precedingReviewRevision(*r, previous.Launches))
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

func writeTaskReviewReport(text *strings.Builder, issue string, r report.Receipt, revision string) {
	fmt.Fprintf(text, "\n\nPreceding review report %s", taskBriefReportPath(issue, r.Run, r.ID))
	if revision != "" {
		fmt.Fprintf(text, " at revision %s", revision)
	}
	fmt.Fprintf(text, ".\n\n%s", r.Summary)
	if r.Body != "" {
		fmt.Fprintf(text, "\n\n%s", r.Body)
	}
}

func taskBriefReportPath(issue, attempt, receipt string) string {
	return "/api/v2/issues/" + url.PathEscape(issue) + "/runs/" + url.PathEscape(attempt) + "/reports/" + url.PathEscape(receipt)
}

func taskUsesReviewRange(task dispatch.WorkflowTask) bool {
	return !legacyProductionTask(task.BlockID) && report.IsReviewTaskRole(task.Role, task.Type)
}
