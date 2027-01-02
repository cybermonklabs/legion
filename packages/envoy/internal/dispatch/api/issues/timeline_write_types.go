package issues

// timelineWriteTypes are the types of an event that is its actor's own act, and the only types
// that the read counts. TestEveryEventTypeIsOnceAWriteOrNone holds each type Dispatch writes to be
// here or in the test's list of no-writes, once: a new type counts nowhere until it is decided.
// The events that one request appends share the time of its transaction and count as one write
// whatever their types, so a type that a write sometimes brings along with it is still a write.
var timelineWriteTypes = []string{
	"access_group.changed", "artifact.approved", "artifact.changes_requested", "artifact.created", "artifact.placed",
	"artifact.removed", "artifact.renamed", "artifact.restored", "artifact.version", "ask.answered", "ask.asked_of", "ask.edited",
	"ask.follower_added", "ask.follower_removed", "ask.handed_back", "ask.opened", "ask.resolved", "ask.rewriting",
	"check_in.changed", "comment.answered", "comment.created", "comment.deleted", "comment.edited", "comment.reopened",
	"comment.resolved", "decision.kept", "deploy.written", "document.retired", "folder.created", "folder.moved",
	"folder.removed", "folder.renamed", "handoff.recorded", "issue.claimed",
	"issue.closed", "issue.created", "issue.released", "issue.updated", "message.answered", "message.created", "message.deleted",
	"message.edited", "node.changed", "priority.updated", "project.access_changed", "project.controller_changed",
	"project.created", "project.updated", "result.recorded", "result.retracted", "result.superseded",
	"settings.architecture_source.updated", "settings.project_default_assignee.updated", "settings.repo_project.updated",
	"settings.spec_source.updated", "subscription.remove_requested", "subscription.removed", "suggestion.accepted",
	"suggestion.rejected", "thread.follower_added", "thread.follower_removed", "user_agent_state.updated", "user_state.updated",
	"user_thread_state.updated", "workflow.report.accepted", "workflow.task.changed", "workflow.wait.acknowledged",
	"workflow.wait.declared",
}
