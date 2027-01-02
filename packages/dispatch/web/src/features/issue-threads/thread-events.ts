import type { DispatchEvent } from "@legion/contracts";
import { infiniteQueryOptions, replaceEqualDeep } from "@tanstack/react-query";
import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";

export const EVENTS_PAGE = 200;

export const threadEventsQuery = (key: string) =>
  infiniteQueryOptions({
    initialPageParam: null as number | null,
    queryKey: ["events", key],
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(
        key,
        pageParam === null
          ? { limit: EVENTS_PAGE, order: "desc" }
          : { before: pageParam, limit: EVENTS_PAGE }
      ),
    getNextPageParam: (page) => (page.length >= EVENTS_PAGE ? page.at(-1)?.seq : undefined),
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
  });

export function writtenEntry(event: DispatchEvent): string | undefined {
  switch (event.type) {
    case "ask.answered":
    case "ask.opened":
    case "ask.resolved":
    case "comment.answered":
    case "comment.created":
    case "message.answered":
    case "message.created":
      return event.payload.id;
    case "access_group.changed":
    case "architecture.sync_failed":
    case "architecture.synced":
    case "artifact.approved":
    case "artifact.changes_requested":
    case "artifact.created":
    case "artifact.human_edited":
    case "artifact.removed":
    case "artifact.renamed":
    case "artifact.restored":
    case "artifact.version":
    case "ask.anchor_refreshed":
    case "ask.asked_of":
    case "ask.edited":
    case "ask.follower_added":
    case "ask.follower_removed":
    case "ask.handed_back":
    case "ask.rewrite_failed":
    case "ask.rewriting":
    case "block.invalid":
    case "block.repaired":
    case "check.state_changed":
    case "check_in.changed":
    case "check_in.reminded":
    case "child.added":
    case "child.removed":
    case "child.status":
    case "comment.anchor_refreshed":
    case "comment.deleted":
    case "comment.delivery":
    case "comment.edited":
    case "comment.reopened":
    case "comment.resolved":
    case "controller.feed":
    case "decision.kept":
    case "deploy.recorded":
    case "deploy.written":
    case "document.retired":
    case "github_repository.invalidated":
    case "handoff.recorded":
    case "issue.claimed":
    case "issue.closed":
    case "issue.created":
    case "issue.deployed":
    case "issue.eligibility_changed":
    case "issue.pull_request_attribution_changed":
    case "issue.pull_request_closed":
    case "issue.released":
    case "issue.role_failed":
    case "issue.role_holders_changed":
    case "issue.stopped":
    case "issue.updated":
    case "merge_bot.group_recorded":
    case "merge_window.stack_lending_changed":
    case "message.accepted":
    case "message.deleted":
    case "message.delivery":
    case "message.edited":
    case "message.withdrawn":
    case "milestone.recorded":
    case "node.changed":
    case "plan.recorded":
    case "priority.updated":
    case "project.access_changed":
    case "project.controller_changed":
    case "project.created":
    case "project.updated":
    case "pull_request.finalized":
    case "references.published":
    case "result.recorded":
    case "result.retracted":
    case "result.superseded":
    case "role.undelivered":
    case "settings.architecture_source.updated":
    case "settings.project_default_assignee.updated":
    case "settings.repo_project.updated":
    case "settings.spec_source.updated":
    case "step.recorded":
    case "subscription.remove_requested":
    case "subscription.removed":
    case "suggestion.accepted":
    case "suggestion.rejected":
    case "thread.follower_added":
    case "thread.follower_removed":
    case "user_agent_state.updated":
    case "user_state.updated":
    case "user_thread_state.updated":
    case "workflow.report.accepted":
    case "workflow.task.changed":
    case "workflow.task.github_readiness.changed":
    case "workflow.wait.acknowledged":
    case "workflow.wait.declared":
      return undefined;
  }
}
