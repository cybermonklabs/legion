package daemon

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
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

func renderTaskLaunchBrief(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, launch store.SavedTaskLaunch, p report.Placement, reviewBase string) string {
	definition := taskLaunchDefinition(snapshot, attempt)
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
			text.WriteString("\n\n`legion review-read diff` verifies and reads the recorded pull request range. If it fails, record its diagnostic and the evidence you could read.")
		}
	}
	if definition.RolePrompt != nil {
		writeTaskBriefSection(&text, "Role prompt", *definition.RolePrompt)
	}
	writeTaskBriefSection(&text, "Task instructions", definition.Text)
	writeTaskBriefSection(&text, "Skills", definition.Guidance.Skills)
	writeTaskBriefSection(&text, "Docs", definition.Guidance.Docs)
	for _, input := range attempt.Inputs {
		if source, found := taskAttemptOf(snapshot, input.Attempt); found && source.Report != nil {
			fmt.Fprintf(&text, "\n\nInput %s at %s: %s\n%s", source.TaskKey, source.Report.Commit, source.Report.Summary, source.Report.Body)
		}
	}
	writeTaskBriefFindings(&text, snapshot, attempt)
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
	writePrecedingTaskReview(&text, snapshot, attempt)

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
		reportTaskContext: reportTaskContext{Phase: at}}
	if attempt.TeamIssue != "" && attempt.TeamIssue != launch.Issue {
		identity.Issue = launch.Issue
	}
	encoded, _ := json.Marshal(identity)
	fmt.Fprintf(&text, "\n\nTask report identity: %s", encoded)
	return text.String()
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
		if r.Commit != "" {
			fmt.Fprintf(text, " at revision %s", r.Commit)
		}
		fmt.Fprintf(text, ".\n[Report receipt](%s)\n\n%s", taskBriefReportPath(snapshot.Issue, source.ID, id), r.Summary)
		if r.Body != "" {
			fmt.Fprintf(text, "\n\n%s", r.Body)
		}
	}
}

func writePrecedingTaskReview(text *strings.Builder, snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) {
	if attempt.Previous == "" || !taskBriefIsReview(attempt.Definition) {
		return
	}
	previous, found := taskAttemptOf(snapshot, attempt.Previous)
	if !found || previous.TaskKey != attempt.TaskKey || !taskBriefIsReview(previous.Definition) {
		return
	}
	r := previous.Report
	if r == nil || r.ID == "" || r.Run != previous.ID {
		return
	}
	fmt.Fprintf(text, "\n\nPreceding review report %s", taskBriefReportPath(snapshot.Issue, previous.ID, r.ID))
	revision := r.Commit
	if revision == "" {
		for _, launch := range previous.Launches {
			if launch.Number == r.Launch && launch.Placement != nil {
				revision = launch.Placement.Revision
				break
			}
		}
	}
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

func taskBriefIsReview(task dispatch.WorkflowTask) bool {
	return task.Role == string(claim.RoleReviewer) || task.Type == "review"
}

func taskUsesReviewRange(task dispatch.WorkflowTask) bool {
	return !strings.HasPrefix(task.BlockID, "generated/production/") && report.IsReviewTaskRole(task.Role, task.Type)
}
