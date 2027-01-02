import type {
  BlockInvalidEventPayload,
  CheckStateChangedEventPayload,
  CommentDeliveryEventPayload,
  DispatchEvent,
  IssueEventPayload,
  IssuePullRequestClosedEventPayload,
  MessageDeliveryEventPayload,
  NodeChangedEventPayload,
  NodeChangedPageEventPayload,
} from "@legion/contracts";
import {
  DELETED_POST_DELIVERY_ERROR,
  isEventType,
  type WriteReceipt,
} from "@legion/contracts/dispatch-api-constants";
import {
  askQuestionProse,
  askResolvedParts,
  eventProse,
  type SentencePart,
} from "../activity/SentenceParts";
import { capabilityLabel } from "../conversation/delivery";
import { type AgentPart, sessionPart } from "../refs/AgentName";
import { type DeletablePost, postDeletion } from "../refs/post-marks";
import { parseDispatchReference } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { inheritedPriorityWords, issuePriority } from "./issue-priority";
import { unsubscribeEventLine } from "./unsubscribe-words";

const WRITE_RECEIPT_LINES: Record<WriteReceipt, string> = {
  pending: "Session promised to say whether it saved the post",
  unconfirmed: "Session ended before it said whether it saved the post",
  written: "Post saved in the session's conversation",
  not_written: "Post not in the session's conversation, as the session reported",
};

function inheritedPriorityLine(payload: IssueEventPayload): string | undefined {
  const changed = payload.changed ?? [];
  const inheritedOnly = changed.every(
    (field) => field === "resolved_priority" || field === "priority_from"
  );
  if (changed.length === 0 || !inheritedOnly) return undefined;
  const { from, level } = issuePriority(payload);
  if (level === null) return "Priority now none";
  return from === null
    ? `Priority now P${level}`
    : `Priority now ${inheritedPriorityWords(level, from)}`;
}

export function eventDescription(event: DispatchEvent): SentencePart[] {
  const description = describe(event);
  return typeof description === "string" ? [description] : description;
}

function deletedPost(payload: DeletablePost, kind: string): AgentPart[] | undefined {
  const deleted = postDeletion(payload);
  if (deleted === null) {
    return undefined;
  }
  return deleted.by === null ? [`${kind} deleted`] : [`${kind} deleted by `, { actor: deleted.by }];
}

export function blockInvalidDescription(payload: BlockInvalidEventPayload): string {
  if (payload.block_type === "check") {
    return `refused check ${payload.block_id}: ${payload.reason}`;
  }
  return `marked decision ${payload.block_id} malformed: ${payload.reason}`;
}

const CHECK_STATE_REASON_WORDS: Readonly<
  Record<Exclude<CheckStateChangedEventPayload["reason"], "">, string>
> = {
  fail: "a fail counts",
  no_result: "no result counts",
  pass_and_fail: "a pass and a fail count at one commit",
  read_failed: "a read did not answer",
};

const CHECK_CI_CASE_WORDS: Readonly<
  Record<Exclude<CheckStateChangedEventPayload["ci_case"], "">, string>
> = {
  success: "its CI run passed",
  failure: "its CI run failed",
  timed_out: "its CI run timed out",
  action_required: "its CI run needs an action",
  startup_failure: "its CI run failed to start",
  stale: "its CI run went stale",
  neutral: "its CI run ended neutral",
  skipped: "its CI run was skipped",
  cancelled: "its CI run was cancelled",
  job_recorded: "its CI job recorded a result of its own",
  not_completed: "its CI run has not completed",
  absent: "no CI run of its name that can prove it is on the head",
  no_head: "no head to read CI at",
  github_unreadable: "GitHub did not answer",
  read_failed: "a read of CI did not answer",
  not_started: "the read of CI had not started",
  ambiguous:
    "the CI runs of its name ended and give no one outcome: runs of two or more workflow files, runs one suite's recorded attempts cannot tell apart, or two suites of one workflow file that give two outcomes",
};

const NODE_ACT_VERBS: Readonly<Record<NodeChangedEventPayload["nodes"][number]["act"], string>> = {
  proposed: "proposed",
  accepted: "accepted",
  edited: "edited",
  rejected: "rejected",
  withdrawn: "withdrew",
  restored: "restored",
  moved: "moved",
};

const NODE_FIRST_WORDS = 8;

type ChangedNodeLine = {
  readonly act: string;
  readonly address: string;
  readonly kind?: string;
  readonly text?: string;
};

const NODE_KIND_WORDS: Readonly<Record<string, string | undefined>> = {
  ask: "question",
  check: "check",
  comment: "post",
  requirement: "requirement",
};

function nodeKind(node: ChangedNodeLine): string {
  if (node.kind !== undefined) return NODE_KIND_WORDS[node.kind] ?? node.kind;
  return NODE_KIND_WORDS[parseDispatchReference(node.address)?.kind ?? ""] ?? "node";
}

function nodeVerb(act: string): string {
  return (NODE_ACT_VERBS as Readonly<Record<string, string | undefined>>)[act] ?? "changed";
}

function firstWords(text: string): string {
  const words = text.trim().split(/\s+/u);
  return words.length > NODE_FIRST_WORDS
    ? `${words.slice(0, NODE_FIRST_WORDS).join(" ")}…`
    : words.join(" ");
}

function countedKinds(kinds: readonly string[]): string {
  const counted = [...new Set(kinds)].map((kind) => {
    const count = kinds.filter((each) => each === kind).length;
    return count === 1 ? `a ${kind}` : `${count} ${kind}s`;
  });
  return counted.length === 1
    ? counted.join("")
    : `${counted.slice(0, -1).join(", ")} and ${counted.at(-1)}`;
}

export function nodeChangeSentence(
  payload: NodeChangedEventPayload | NodeChangedPageEventPayload
): string {
  const nodes: readonly ChangedNodeLine[] = payload.nodes;
  const [only] = nodes;
  if (only === undefined) return "changed no requirement or check";
  if (nodes.length === 1) {
    const words =
      only.text === undefined || only.text.trim() === "" ? "" : `: "${firstWords(only.text)}"`;
    return `${nodeVerb(only.act)} a ${nodeKind(only)}${words}`;
  }
  const verbs = [...new Set(nodes.map((node) => nodeVerb(node.act)))];
  const parts = verbs.map(
    (verb) =>
      `${verb} ${countedKinds(nodes.filter((node) => nodeVerb(node.act) === verb).map(nodeKind))}`
  );
  return parts.length === 1
    ? parts.join("")
    : `${parts.slice(0, -1).join(", ")} and ${parts.at(-1)}`;
}

export function checkStateSentence(payload: CheckStateChangedEventPayload): string {
  const head =
    payload.pull_requests.length === 0
      ? payload.head
      : `${payload.head} of ${payload.pull_requests.map((number) => `${payload.repo}#${number}`).join(", ")}`;
  if (payload.check === null) {
    return payload.checks.length === 0
      ? `head ${head} has no check`
      : `head ${head} has the checks ${payload.checks.join(", ")}`;
  }
  if (payload.state === null) return `check ${payload.check} has no state at ${head}`;
  const why = [
    payload.reason === "" ? "" : CHECK_STATE_REASON_WORDS[payload.reason],
    payload.ci_case === "" ? "" : CHECK_CI_CASE_WORDS[payload.ci_case],
  ].filter((words) => words !== "");
  const reason = why.length === 0 ? "" : ` (${why.join("; ")})`;
  return `check ${payload.check} reads ${payload.state}${reason} at ${head}`;
}

export function pullRequestCloseLine(
  { repo, number, url, rule, since }: IssuePullRequestClosedEventPayload,
  verb: "Closed" | "closed"
): SentencePart[] {
  const pullRequest = `${repo}#${number}`;
  const reason =
    rule === "idle"
      ? "nobody changed it for 7 days"
      : `its issue had been ${rule === "done" ? "done" : "in backlog"} since ${since}`;
  if (!/^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/pull\/[1-9]\d*$/u.test(url)) {
    return [`${verb} pull request ${pullRequest}: ${reason}`];
  }
  const label = pullRequest.replace(/[()[\]\\*_`~&<>!]/gu, "\\$&");
  return [
    `${verb} pull request `,
    { prose: `[${label}](${url})`, source: undefined, taskComments: WHOLE_TEXT, tree: undefined },
    `: ${reason}`,
  ];
}

export function closedAs(
  close:
    | { readonly disposition: string; readonly folded_into?: string; readonly reason?: string }
    | undefined
): string {
  if (close?.disposition !== "cancelled") return "";
  const carrier = close.folded_into === undefined ? "" : `, folded into ${close.folded_into}`;
  return ` as cancelled${carrier}${close.reason === undefined ? "" : `: ${close.reason}`}`;
}

export function noRoleRecorder(actorKind: string, issue: string | undefined): string {
  const recorder = actorKind === "user" ? "a person" : "a session";
  return `${recorder} with no role${issue ? ` of ${issue}` : ""}`;
}

function deliveryReceipt(
  kind: "Comment" | "Message",
  receipt: CommentDeliveryEventPayload | MessageDeliveryEventPayload
): string {
  const mode = capabilityLabel(receipt.delivery);
  if (receipt.state !== "queued" && receipt.duplicate === true) {
    return `${kind} already sent: ${mode}`;
  }
  if (receipt.state === "failed" && receipt.error === DELETED_POST_DELIVERY_ERROR) {
    return `${kind} send ended by the post's delete: ${mode}`;
  }
  return `${kind} ${receipt.state}: ${mode}`;
}

function describe(event: DispatchEvent): string | SentencePart[] {
  const type: string = event.type;
  if (!isEventType(type)) {
    return `Event recorded: ${type}`;
  }
  switch (event.type) {
    case "project.created":
      return `Project created: ${event.payload.name}`;
    case "project.updated":
      return `Project updated: ${event.payload.name}`;
    case "settings.repo_project.updated":
      return `${event.payload.deleted ? "Repository mapping removed" : "Repository mapping updated"}: ${event.payload.mapping.repo}`;
    case "settings.project_default_assignee.updated":
      return event.payload.assignee === null
        ? `Default assignee cleared: ${event.payload.project}`
        : `Default assignee updated: ${event.payload.project} → ${event.payload.assignee}`;
    case "settings.architecture_source.updated":
      return `${event.payload.deleted ? "Architecture source removed" : "Architecture source updated"}: ${event.payload.source.repo}`;
    case "settings.spec_source.updated":
      return `${event.payload.deleted ? "Spec source removed" : "Spec source updated"}: ${event.payload.source.repo}`;
    case "architecture.synced": {
      const count = `${event.payload.components} component${event.payload.components === 1 ? "" : "s"} at ${event.payload.commit.slice(0, 12)}`;
      return event.payload.repo === undefined
        ? `Architecture synced: ${count}`
        : `Architecture synced from ${event.payload.repo}: ${count}`;
    }
    case "architecture.sync_failed":
      return event.payload.repo === undefined
        ? `Architecture sync failed: ${event.payload.error}`
        : `Architecture sync from ${event.payload.repo} failed: ${event.payload.error}`;
    case "user_state.updated":
      return "User state updated";
    case "user_agent_state.updated":
      return "Agent conversation state updated";
    case "user_thread_state.updated":
      return "Thread read";
    case "decision.kept":
      return "Kept a decision";
    case "github_repository.invalidated":
      return "GitHub snippet authority invalidated";
    case "priority.updated":
      return `Priority ${event.payload.change}: ${event.payload.id}`;
    case "references.published":
      return `References published from version ${event.payload.version}`;
    case "project.access_changed":
      return `Access changed: ${event.payload.change.replace("_", " ")}`;
    case "access_group.changed":
      return `Access group ${event.payload.change}: ${event.payload.name}`;
    case "project.controller_changed":
      return event.payload.session === null ? "Controller cleared" : "Controller registered";
    case "controller.feed":
      return "";
    case "ask.resolved":
      return askResolvedParts(event);
    case "ask.answered":
      return [
        event.payload.previous_answer === undefined ? "Ask answered: " : "Answer changed: ",
        askQuestionProse(event),
      ];
    case "ask.rewriting":
    case "ask.rewrite_failed":
      return [
        event.type === "ask.rewriting" ? "Ask rewrite started: " : "Ask rewrite failed: ",
        eventProse(
          event,
          "payload.rewrite.original.body",
          event.payload.rewrite.original.body,
          textSourceOf("ask", event.payload.id, event.issue_key, event.question_document)
        ),
      ];
    case "ask.edited":
      return ["Ask edited: ", askQuestionProse(event)];
    case "ask.handed_back":
      return ["Ask handed back: ", askQuestionProse(event)];
    case "ask.asked_of":
      return [
        `Ask handed to ${event.payload.asked_of ?? "the issue's assignee"}: `,
        askQuestionProse(event),
      ];
    case "comment.resolved":
      return "Comment resolved";
    case "comment.reopened":
      return "Comment reopened";
    case "comment.edited":
      return "Comment edited";
    case "comment.deleted":
      return deletedPost(event.payload, "Comment") ?? "Comment deleted";
    case "message.edited":
      return "Message edited";
    case "message.deleted":
      return deletedPost(event.payload, "Message") ?? "Message deleted";
    case "message.created":
    case "message.answered":
      return (
        deletedPost(event.payload, "Message") ?? [
          eventProse(
            event,
            "payload.body",
            event.payload.body ?? "",
            textSourceOf(
              "message",
              event.payload.id,
              event.issue_key,
              event.question_document,
              event.actor.kind
            )
          ),
        ]
      );
    case "message.delivery":
      return deliveryReceipt("Message", event.payload);
    case "message.accepted":
      return "Message taken as the session's own turn";
    case "message.withdrawn":
      return "Message withdrawn from the session's queue";
    case "comment.accepted":
      return "Post taken as the session's own turn";
    case "comment.withdrawn":
      return "Post withdrawn from the session's queue";
    case "comment.written":
      return (
        WRITE_RECEIPT_LINES[event.payload.write_receipt] ??
        `Write receipt ${event.payload.write_receipt} recorded`
      );
    case "ask.opened":
      return ["Ask opened: ", askQuestionProse(event)];
    case "ask.anchor_refreshed":
      return event.payload.anchor?.orphaned
        ? "Ask lost its quote"
        : "Ask re-anchored after an edit";
    case "comment.created":
    case "comment.answered":
      return (
        deletedPost(event.payload, "Comment") ?? [
          eventProse(
            event,
            "payload.body",
            event.payload.body ?? "",
            textSourceOf(
              "comment",
              event.payload.id,
              event.issue_key,
              event.question_document,
              event.actor.kind
            )
          ),
        ]
      );
    case "comment.anchor_refreshed":
      return event.payload.anchor?.orphaned
        ? "Comment lost its quote"
        : "Comment re-anchored after an edit";
    case "comment.delivery":
      return deliveryReceipt("Comment", event.payload);
    case "issue.created":
      return "Issue created";
    case "issue.updated":
      return inheritedPriorityLine(event.payload) ?? "Issue updated";
    case "issue.closed":
      return `Issue closed${closedAs(event.payload.close)}`;
    case "issue.claimed":
      return event.payload.previous_claim === undefined
        ? "Issue claimed"
        : ["Claim taken from ", { actor: event.payload.previous_claim.actor }];
    case "issue.released":
      return event.payload.reason === "closed" ? "Claim released on close" : "Claim released";
    case "issue.deployed":
      return `Deployed by run ${event.payload.run_id}`;
    case "issue.stopped": {
      const { by = "an issue", cause } = event.payload;
      const write =
        cause === "backlog"
          ? `${by} moved to backlog, icebox or triage`
          : cause === "label_removed"
            ? `legion label removed from ${by}`
            : `${by} closed as cancelled`;
      return `Stop notice: ${write}`;
    }
    case "issue.role_holders_changed":
      return event.payload.holders.length === 0
        ? "Role holders cleared"
        : `Roles given: ${event.payload.holders.map((holder) => `${holder.role} ${holder.session || "an agent"}`).join(", ")}`;
    case "issue.role_failed": {
      const { cause, kind, launch, role, task } = event.payload;
      const of = task === undefined ? role : `${role} of task ${task}`;
      return kind === "start_failed"
        ? `Agent failed to start: ${of}, launch ${launch} (${cause})`
        : `Agent process lost: ${of}, launch ${launch} (${cause})`;
    }
    case "issue.eligibility_changed":
      return event.payload.eligible
        ? "Ready to start: every blocker is met"
        : `Waiting on ${event.payload.unmet_blockers.join(", ") || "its blockers"}`;
    case "deploy.recorded":
      return `Recorded a deploy of ${event.payload.program} in ${event.payload.repo} at ${event.payload.commit}, deployed ${event.payload.deployed_at}.`;
    case "deploy.written":
      return `Wrote the deploy of ${event.payload.program} in ${event.payload.repo} at ${event.payload.commit}, deployed ${event.payload.deployed_at}.`;
    case "merge_bot.group_recorded":
      return `Recorded a merge bot group of ${event.payload.repo}: ${event.payload.members.length} pull requests, ${event.payload.waits.length} waiting for a lower layer`;
    case "merge_window.stack_lending_changed":
      return `Changed the stack lending of ${event.payload.repo}: ${event.payload.lending.length} lending`;
    case "handoff.recorded":
      return `Recorded the ${event.payload.phase} handoff, version ${event.payload.version}`;
    case "artifact.created":
      return `Added ${event.payload.artifact.name}`;
    case "artifact.renamed":
      return `Renamed ${event.payload.previous_name} to ${event.payload.artifact.name}`;
    case "artifact.removed":
      return `Removed ${event.payload.artifact.name}`;
    case "artifact.restored":
      return `Restored ${event.payload.artifact.name}`;
    case "document.retired":
      return `Retired ${event.payload.name}`;
    case "artifact.placed":
      return event.payload.folder_id === null
        ? `Moved ${event.payload.slug} to the top of the documents`
        : `Moved ${event.payload.slug} into a folder`;
    case "folder.created":
      return `Made the folder ${event.payload.folder.name}`;
    case "folder.renamed":
      return `Renamed the folder ${event.payload.previous_name} to ${event.payload.folder.name}`;
    case "folder.moved":
      return event.payload.folder.parent_id === null
        ? `Moved the folder ${event.payload.folder.name} to the top of the documents`
        : `Moved the folder ${event.payload.folder.name} into another folder`;
    case "folder.removed":
      return `Deleted the folder ${event.payload.folder.name}`;
    case "artifact.approved":
      return `Approved ${event.payload.name} v${event.payload.version}`;
    case "artifact.changes_requested":
      return `Changes requested on ${event.payload.name} v${event.payload.version}`;
    case "artifact.version":
      return `Saved ${event.payload.name} v${event.payload.version.number}`;
    case "artifact.human_edited":
      return `Edited ${event.payload.name} v${event.payload.from_version} to v${event.payload.to_version}`;
    case "suggestion.accepted":
      return "Suggestion accepted";
    case "suggestion.rejected":
      return "Suggestion rejected";
    case "child.status":
      return "Child status changed";
    case "child.added":
      return `Added child ${event.payload.child_key}`;
    case "child.removed":
      return `Removed child ${event.payload.child_key}`;
    case "subscription.remove_requested":
    case "subscription.removed":
      return unsubscribeEventLine(event);
    case "ask.follower_added":
      return [sessionPart(event.payload.session_id), " follows an ask"];
    case "ask.follower_removed":
      return [sessionPart(event.payload.session_id), " unfollowed an ask"];
    case "thread.follower_added":
      return [sessionPart(event.payload.session_id), " follows a thread"];
    case "thread.follower_removed":
      return [sessionPart(event.payload.session_id), " left a thread"];
    case "block.repaired":
      return `Repaired block ${event.payload.block_id}`;
    case "block.invalid":
      return blockInvalidDescription(event.payload);
    case "result.recorded": {
      const { issue, role } = event.payload;
      if (event.payload.verdict === undefined) {
        return `A result was recorded for check ${event.payload.check_block_id}`;
      }
      const outcome = `Check ${event.payload.check_block_id} ${event.payload.verdict === "pass" ? "passed" : "failed"} at ${event.payload.commit_sha}`;
      if (role) {
        return `${outcome}, recorded by ${role}${issue && issue !== event.payload.check_issue ? ` on ${issue}` : ""}`;
      }
      return `${outcome}, recorded by ${noRoleRecorder(event.actor.kind, issue)}`;
    }
    case "result.retracted":
      if (event.payload.reason === undefined) {
        return `A result of check ${event.payload.check_block_id} was retracted`;
      }
      return `Check ${event.payload.check_block_id}'s result at ${event.payload.commit_sha} was retracted: ${event.payload.reason}`;
    case "result.superseded":
      return `The result for check ${event.payload.check_block_id}${event.payload.commit_sha === undefined ? "" : ` at ${event.payload.commit_sha}`} was replaced.`;
    case "check.state_changed": {
      const sentence = checkStateSentence(event.payload);
      return `${sentence.charAt(0).toUpperCase()}${sentence.slice(1)}`;
    }
    case "node.changed": {
      const sentence = nodeChangeSentence(event.payload);
      return `${sentence.charAt(0).toUpperCase()}${sentence.slice(1)}`;
    }
    case "issue.pull_request_attribution_changed": {
      const { repo, number, from, to, source, reason } = event.payload;
      return `Pull request ${repo}#${number} moved from ${from ?? "no issue"} to ${to ?? "no issue"}, decided by ${source}${reason ? `: ${reason}` : ""}`;
    }
    case "issue.pull_request_closed":
      return pullRequestCloseLine(event.payload, "Closed");
    case "pull_request.finalized": {
      const { repository, number, state, base } = event.payload;
      return `Pull request ${repository}#${number} ${state === "merged" ? `merged into ${base}` : "closed without merging"}`;
    }
    case "role.undelivered": {
      const kept = `Not delivered to role ${event.payload.role}: event ${event.payload.event_id} (${event.payload.event_type}) was kept ${event.payload.keeps} time${event.payload.keeps === 1 ? "" : "s"}`;
      return event.payload.reason === "expired"
        ? `${kept} for an hour and no session took it`
        : `${kept} and Envoy no longer held it to keep again`;
    }
    case "workflow.report.accepted":
      return "Run report accepted";
    case "workflow.task.changed":
      return `Workflow state changed for task ${event.payload.task}.`;
    case "workflow.task.github_readiness.changed":
      return `GitHub readiness changed for ${event.payload.repository}#${event.payload.number}.`;
    case "workflow.wait.acknowledged":
      return "Workflow wait acknowledged.";
    case "workflow.wait.declared":
      return "Workflow wait declared.";
    case "check_in.changed":
    case "check_in.reminded":
    case "step.recorded":
    case "plan.recorded":
    case "milestone.recorded":
      return `Event recorded: ${event.type}`;
  }
  return event satisfies never;
}
