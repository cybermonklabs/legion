package issues

import (
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Every type of event Dispatch writes is in timelineWriteTypes or timelineNoWriteTypes, and in one
// only: TestEveryEventTypeIsOnceAWriteOrNone fails on a new type until it is put in one of them.
// The events that one request appends share the time of its transaction and count as one write
// whatever their types, so a type that a write sometimes brings along with it is still a write.

// timelineWriteTypes are the types of an event that is its actor's own act.
var timelineWriteTypes = []string{
	"access_group.changed", "artifact.approved", "artifact.changes_requested", "artifact.created", "artifact.removed",
	"artifact.renamed", "artifact.restored", "artifact.version", "ask.answered", "ask.asked_of", "ask.edited",
	"ask.follower_added", "ask.follower_removed", "ask.handed_back", "ask.opened", "ask.resolved", "ask.rewriting",
	"check_in.changed", "comment.answered", "comment.created", "comment.deleted", "comment.edited", "comment.reopened",
	"comment.resolved", "decision.kept", "deploy.written", "document.retired", "handoff.recorded", "issue.claimed",
	"issue.closed", "issue.created", "issue.released", "issue.updated", "message.answered", "message.created", "message.deleted",
	"message.edited", "node.changed", "priority.updated", "project.access_changed", "project.controller_changed",
	"project.created", "project.updated", "result.recorded", "result.retracted", "result.superseded",
	"settings.architecture_source.updated", "settings.project_default_assignee.updated", "settings.repo_project.updated",
	"settings.spec_source.updated", "subscription.remove_requested", "subscription.removed", "suggestion.accepted",
	"suggestion.rejected", "thread.follower_added", "thread.follower_removed", "user_agent_state.updated", "user_state.updated",
	"user_thread_state.updated", "workflow.report.accepted", "workflow.task.changed", "workflow.wait.acknowledged",
	"workflow.wait.declared",
}

// timelineNoWriteTypes are the types of an event that is no write of the session it names.
var timelineNoWriteTypes = slices.Concat(
	// Dispatch adds these to a write, under its writer's actor, later than the write's transaction or
	// on another issue than the write's: a document edit moves anchors and checks ask blocks, a
	// child's write tells its parent, a stop tells the descendants, a deploy tells its issues.
	[]string{"ask.anchor_refreshed", "comment.anchor_refreshed", "block.invalid", "block.repaired", contracts.DispatchIssueStopped,
		"deploy.recorded"},
	contracts.DispatchChildEventTypes(),
	// A receipt tells what became of another's post.
	contracts.DispatchReceiptEventTypes(), []string{model.RoleUndeliveredEventType},
	// Legion's records of its own work, and the controller's feed.
	[]string{model.StepRecordedEventType, model.PlanRecordedEventType, model.MilestoneRecordedEventType, model.CheckInReminded,
		model.ControllerFeedEventType, model.IssueRoleFailedEventType, "issue.role_holders_changed"},
	// Only Dispatch or a person writes these.
	[]string{"architecture.sync_failed", "architecture.synced", "artifact.human_edited", "ask.rewrite_failed", "check.state_changed",
		"github_repository.invalidated", "issue.deployed", model.IssueEligibilityChangedEventType,
		"issue.pull_request_attribution_changed", "issue.pull_request_closed", "merge_bot.group_recorded",
		"merge_window.stack_lending_changed", "pull_request.finalized", "references.published",
		"workflow.task.github_readiness.changed"},
)
