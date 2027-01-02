import type { Actor, DispatchEvent } from "@legion/contracts";
import {
  DELETED_POST_DELIVERY_ERROR,
  isEventType,
  WITHHELD_EVENT_TYPE,
  type WriteReceipt,
} from "@legion/contracts/dispatch-api-constants";
import { statusText } from "../../lib/issue-status";
import { keptForRole, keptForRoleWait, queuedWait } from "../conversation/delivery";
import {
  blockInvalidDescription,
  checkStateSentence,
  closedAs,
  nodeChangeSentence,
  noRoleRecorder,
  pullRequestCloseLine,
} from "../issue/event-description";
import { unsubscribeEventLine } from "../issue/unsubscribe-words";
import { type AgentPart, sessionPart } from "../refs/AgentName";
import { sessionOfAddress } from "../refs/party-mention";
import { textSourceOf } from "../refs/text-references";
import { askQuestionProse, askResolvedParts, eventProse, type SentencePart } from "./SentenceParts";

const WRITE_RECEIPT_ACTS: Record<WriteReceipt, string> = {
  pending: "promised to say whether it saved a post",
  unconfirmed: "found the session ended before it said whether it saved a post",
  written: "saved a post in its conversation",
  not_written: "reported a post not in its conversation",
};

export function dateKey(iso: string): string {
  const date = new Date(iso);
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
}

function localDate(key: string): Date {
  const [year, month, day] = key.split("-").map(Number);
  return new Date(year ?? 1970, (month ?? 1) - 1, day ?? 1);
}

function calendarDate(key: string): Date {
  const [year, month, day] = key.split("-").map(Number);
  const date = new Date(0);
  date.setUTCFullYear(year ?? 1970, (month ?? 1) - 1, day ?? 1);
  return date;
}

const day = new Intl.DateTimeFormat(undefined, {
  day: "numeric",
  month: "long",
  weekday: "long",
  timeZone: "UTC",
});
const dayOfAnotherYear = new Intl.DateTimeFormat(undefined, {
  day: "numeric",
  month: "long",
  weekday: "long",
  year: "numeric",
  timeZone: "UTC",
});

export function dayLabel(date: string, today: string): string {
  if (date === today) return "Today";

  const yesterday = localDate(today);
  yesterday.setDate(yesterday.getDate() - 1);
  if (date === dateKey(yesterday.toISOString())) return "Yesterday";

  const sameYear = date.slice(0, 4) === today.slice(0, 4);
  return (sameYear ? day : dayOfAnotherYear).format(calendarDate(date));
}

function sameActor(left: Actor, right: Actor): boolean {
  return left.kind === right.kind && left.id === right.id;
}

export function shownEvents(events: readonly DispatchEvent[]): DispatchEvent[] {
  return events.filter((event) => (event.type as string) !== WITHHELD_EVENT_TYPE);
}

export function activityDescription(event: DispatchEvent, previousStatus?: string): SentencePart[] {
  const description = describe(event, previousStatus);
  return typeof description === "string" ? [description] : description;
}

export interface EventLine {
  readonly description: SentencePart[];
  readonly event: DispatchEvent;
}

export function eventLines(events: readonly DispatchEvent[]): EventLine[] {
  const lines: EventLine[] = [];
  let previousStatus: string | undefined;
  for (const event of shownEvents(events).sort((left, right) => left.seq - right.seq)) {
    lines.push({ description: activityDescription(event, previousStatus), event });
    if (
      event.type === "issue.created" ||
      event.type === "issue.updated" ||
      event.type === "issue.closed"
    ) {
      previousStatus = event.payload.status;
    }
  }
  return lines;
}

export function recipient(
  sessionId: string | null,
  title: string | undefined,
  target: string | undefined
): AgentPart {
  const reached = sessionId === null || sessionId === "" ? undefined : sessionId;
  const session = reached ?? (target === undefined ? undefined : sessionOfAddress(target));
  if (session === undefined || session === "") return "an agent";
  return {
    sessionId: session,
    storedTitle: reached === undefined || title === undefined || title === "" ? undefined : title,
  };
}

function deliveredTo(
  sessionId: string | null,
  title: string | undefined,
  target: string | undefined
): AgentPart {
  return target !== undefined && keptForRole(target, sessionId)
    ? target
    : recipient(sessionId, title, target);
}

function describe(
  event: DispatchEvent,
  previousStatus: string | undefined
): string | SentencePart[] {
  const type: string = event.type;
  if (!isEventType(type)) {
    return `recorded event ${type}`;
  }
  switch (event.type) {
    case "project.created":
      return `created project ${event.payload.key}`;
    case "project.updated":
      return `updated project ${event.payload.key}`;
    case "settings.repo_project.updated":
      return `${event.payload.deleted ? "removed" : "updated"} repository mapping ${event.payload.mapping.repo}`;
    case "settings.project_default_assignee.updated":
      return event.payload.assignee === null
        ? `cleared the default assignee of ${event.payload.project}`
        : `set the default assignee of ${event.payload.project} to ${event.payload.assignee}`;
    case "settings.architecture_source.updated":
      return `${event.payload.deleted ? "removed" : "updated"} architecture source ${event.payload.source.repo}`;
    case "settings.spec_source.updated":
      return `${event.payload.deleted ? "removed" : "updated"} spec source ${event.payload.source.repo}`;
    case "architecture.synced":
      return event.payload.repo === undefined
        ? `synced the architecture model at ${event.payload.commit.slice(0, 12)}`
        : `synced the architecture model from ${event.payload.repo} at ${event.payload.commit.slice(0, 12)}`;
    case "architecture.sync_failed":
      return event.payload.repo === undefined
        ? `failed to sync the architecture model: ${event.payload.error}`
        : `failed to sync the architecture model from ${event.payload.repo}: ${event.payload.error}`;
    case "user_state.updated":
      return "updated user state";
    case "user_agent_state.updated":
      return "updated agent conversation state";
    case "user_thread_state.updated":
      return "read a thread";
    case "decision.kept":
      return "kept a decision";
    case "github_repository.invalidated":
      return "invalidated GitHub snippet authority";
    case "priority.updated":
      return `${event.payload.change} priority ${event.payload.id}`;
    case "references.published":
      return `published references from version ${event.payload.version}`;
    case "project.access_changed":
      return `changed access: ${event.payload.change.replace("_", " ")}`;
    case "access_group.changed":
      return `${event.payload.change} access group ${event.payload.name}`;
    case "project.controller_changed":
      return event.payload.session === null ? "cleared the controller" : "registered a controller";
    case "controller.feed":
      return "";
    case "issue.created":
      return "created the issue";
    case "issue.updated":
      return previousStatus === "done" && event.payload.status !== "done"
        ? `reopened the issue into ${statusText(event.payload.status)}`
        : "updated the issue";
    case "issue.closed":
      return `closed the issue${closedAs(event.payload.close)}`;
    case "issue.claimed":
      return event.payload.previous_claim === undefined
        ? "claimed the issue"
        : ["took the claim from ", { actor: event.payload.previous_claim.actor }];
    case "issue.released": {
      if (event.payload.reason === "closed") {
        return "released the claim with the close";
      }
      const released = event.payload.previous_claim.actor;
      return sameActor(released, event.actor)
        ? "released the claim"
        : ["released ", { actor: released }, "'s claim"];
    }
    case "issue.deployed":
      return `deployed ${event.payload.repo}#${event.payload.number} to production (run ${event.payload.run_id})`;
    case "issue.stopped": {
      const { by = "an issue", cause } = event.payload;
      const write =
        cause === "backlog"
          ? `moved ${by} to backlog, icebox or triage`
          : cause === "label_removed"
            ? `removed the legion label from ${by}`
            : `closed ${by} as cancelled`;
      return `${write}; its stop notice reached this issue`;
    }
    case "issue.role_holders_changed":
      return event.payload.holders.length === 0
        ? "cleared the role holders"
        : `gave the roles to ${event.payload.holders.map((holder) => `${holder.role} ${holder.session || "an agent"}`).join(", ")}`;
    case "issue.role_failed": {
      const { cause, kind, launch, role, task } = event.payload;
      const of = task === undefined ? `the ${role}` : `the ${role} of task ${task}`;
      return kind === "start_failed"
        ? `recorded that ${of} failed to start, launch ${launch} (${cause})`
        : `recorded that ${of} lost its process, launch ${launch} (${cause})`;
    }
    case "issue.eligibility_changed":
      return event.payload.eligible
        ? "marked the issue ready to start"
        : `marked the issue as waiting on ${event.payload.unmet_blockers.join(", ") || "its blockers"}`;
    case "deploy.recorded":
      return `recorded a deploy of ${event.payload.program} in ${event.payload.repo} at ${event.payload.commit}, deployed ${event.payload.deployed_at}.`;
    case "deploy.written":
      return `wrote the deploy of ${event.payload.program} in ${event.payload.repo} at ${event.payload.commit}, deployed ${event.payload.deployed_at}.`;
    case "merge_bot.group_recorded":
      return `recorded a merge bot group of ${event.payload.repo}: ${event.payload.members.length} pull requests, ${event.payload.waits.length} waiting for a lower layer`;
    case "merge_window.stack_lending_changed":
      return `changed the stack lending of ${event.payload.repo}: ${event.payload.lending.length} lending`;
    case "handoff.recorded":
      return `recorded the ${event.payload.phase} handoff, version ${event.payload.version}`;
    case "artifact.created":
      return `added ${event.payload.artifact.name}`;
    case "artifact.renamed":
      return `renamed ${event.payload.previous_name} to ${event.payload.artifact.name}`;
    case "artifact.removed":
      return `removed ${event.payload.artifact.name}`;
    case "artifact.restored":
      return `restored ${event.payload.artifact.name}`;
    case "document.retired":
      return `retired ${event.payload.name}`;
    case "artifact.placed":
      return event.payload.folder_id === null
        ? `moved ${event.payload.slug} to the top of the documents`
        : `moved ${event.payload.slug} into a folder`;
    case "folder.created":
      return `made the folder ${event.payload.folder.name}`;
    case "folder.renamed":
      return `renamed the folder ${event.payload.previous_name} to ${event.payload.folder.name}`;
    case "folder.moved":
      return event.payload.folder.parent_id === null
        ? `moved the folder ${event.payload.folder.name} to the top of the documents`
        : `moved the folder ${event.payload.folder.name} into another folder`;
    case "folder.removed":
      return `deleted the folder ${event.payload.folder.name}`;
    case "artifact.version":
      return `saved ${event.payload.name} v${event.payload.version.number}`;
    case "artifact.human_edited":
      return `edited ${event.payload.name} v${event.payload.from_version} to v${event.payload.to_version}`;
    case "comment.created": {
      if (event.payload.ask_id !== null) {
        return event.payload.ask_question === undefined
          ? "replied to “an ask”"
          : [
              "replied to “",
              eventProse(
                event,
                "payload.ask_question",
                event.payload.ask_question,
                textSourceOf(
                  "ask",
                  event.payload.ask_id,
                  event.issue_key,
                  event.ask_question_document
                )
              ),
              "”",
            ];
      }
      if (event.payload.reply_to !== null) return "replied to a comment";
      const artifact = event.payload.artifact_name;
      const quote = event.payload.anchor?.quote ?? "";
      if (artifact === "") return "commented";
      if (quote === "") return `commented on ${artifact}`;
      return `commented on ${artifact}: “${quote}”`;
    }
    case "comment.answered":
      return "answered a comment";
    case "comment.delivery": {
      const to = deliveredTo(event.payload.session_id, undefined, event.payload.target);
      if (event.payload.state === "queued") {
        return keptForRole(event.payload.target, event.payload.session_id)
          ? ["kept a comment mention for ", to, `; ${keptForRoleWait}`]
          : ["queued a comment mention for ", to, `, which ${queuedWait}`];
      }
      if (event.payload.duplicate === true) return ["already sent a comment mention to ", to];
      if (event.payload.state !== "failed") return ["sent a comment mention to ", to];
      return [
        event.payload.error === DELETED_POST_DELIVERY_ERROR
          ? "the post's delete ended a comment mention to "
          : "could not deliver a comment mention to ",
        to,
      ];
    }
    case "comment.resolved":
      return `resolved a comment on ${event.payload.artifact_name}`;
    case "comment.anchor_refreshed":
      return event.payload.anchor?.orphaned
        ? `made a comment on ${event.payload.artifact_name} lose its quote`
        : `re-anchored a comment on ${event.payload.artifact_name} after an edit`;
    case "comment.reopened":
      return `reopened a comment on ${event.payload.artifact_name}`;
    case "artifact.approved":
      return `approved ${event.payload.name} v${event.payload.version}`;
    case "artifact.changes_requested":
      return `requested changes on ${event.payload.name} v${event.payload.version}`;
    case "comment.edited":
      return `edited a comment on ${event.payload.artifact_name}`;
    case "comment.deleted":
      return `deleted a comment on ${event.payload.artifact_name}`;
    case "suggestion.accepted":
      return `accepted a suggestion on ${event.payload.artifact_name}`;
    case "suggestion.rejected":
      return `rejected a suggestion on ${event.payload.artifact_name}`;
    case "ask.resolved":
      return askResolvedParts(event);
    case "ask.opened":
      return ["asked “", askQuestionProse(event), "”"];
    case "ask.anchor_refreshed":
      return [
        event.payload.anchor?.orphaned
          ? "made an ask lose its quote: “"
          : "re-anchored an ask after an edit: “",
        askQuestionProse(event),
        "”",
      ];
    case "ask.rewriting":
    case "ask.rewrite_failed":
      return [
        event.type === "ask.rewriting"
          ? "asked Dispatch to rewrite the question “"
          : "could not rewrite the question “",
        eventProse(
          event,
          "payload.rewrite.original.body",
          event.payload.rewrite.original.body,
          textSourceOf("ask", event.payload.id, event.issue_key, event.question_document)
        ),
        "”",
      ];
    case "ask.edited":
      return ['edited the question "', askQuestionProse(event), '"'];
    case "ask.handed_back":
      return ["handed “", askQuestionProse(event), "” back for approval"];
    case "ask.asked_of":
      return [
        "handed “",
        askQuestionProse(event),
        `” to ${event.payload.asked_of ?? "the issue's assignee"}`,
      ];
    case "ask.answered":
      return [
        event.payload.previous_answer === undefined ? "answered “" : "changed the answer to “",
        askQuestionProse(event),
        "”",
      ];
    case "message.created":
      return "sent a message";
    case "message.delivery": {
      if (event.payload.state === "failed") {
        const target = event.payload.target ?? `session:${event.payload.session_id}`;
        return event.payload.error === DELETED_POST_DELIVERY_ERROR
          ? `the post's delete ended a message to ${target}`
          : `could not deliver a message to ${target}`;
      }
      const to = deliveredTo(event.payload.session_id, event.payload.title, event.payload.target);
      if (event.payload.state === "queued") {
        return keptForRole(event.payload.target, event.payload.session_id)
          ? ["kept a message for ", to, `; ${keptForRoleWait}`]
          : ["queued a message for ", to, `, which ${queuedWait}`];
      }
      return ["sent a message to ", to];
    }
    case "message.accepted":
      return "took a message as its own turn";
    case "message.withdrawn":
      return "withdrew a queued message";
    case "comment.accepted":
      return "took a post as its own turn";
    case "comment.withdrawn":
      return "withdrew a queued post";
    case "comment.written":
      return (
        WRITE_RECEIPT_ACTS[event.payload.write_receipt] ??
        `recorded write receipt ${event.payload.write_receipt}`
      );
    case "message.answered":
      return "answered a message";
    case "message.edited":
      return "edited a message";
    case "message.deleted":
      return "deleted a message";
    case "child.status":
      return `moved ${event.payload.child_key} from ${event.payload.from} to ${event.payload.to}`;
    case "child.added":
      return `added child ${event.payload.child_key}`;
    case "child.removed":
      return `removed child ${event.payload.child_key}`;
    case "subscription.remove_requested":
    case "subscription.removed":
      return unsubscribeEventLine(event);
    case "ask.follower_added":
      return event.actor.kind === "session" && event.actor.id === event.payload.session_id
        ? "followed an ask"
        : ["added ", sessionPart(event.payload.session_id), " to an ask's followers"];
    case "ask.follower_removed":
      return event.actor.kind === "session" && event.actor.id === event.payload.session_id
        ? "unfollowed an ask"
        : ["removed ", sessionPart(event.payload.session_id), " from an ask's followers"];
    case "thread.follower_added":
      return event.actor.kind === "session" && event.actor.id === event.payload.session_id
        ? "followed a thread"
        : ["added ", sessionPart(event.payload.session_id), " to a thread's followers"];
    case "thread.follower_removed":
      return event.actor.kind === "session" && event.actor.id === event.payload.session_id
        ? "left a thread"
        : ["removed ", sessionPart(event.payload.session_id), " from a thread's followers"];
    case "block.repaired":
      return `repaired server-owned state on block ${event.payload.block_id}`;
    case "block.invalid":
      return blockInvalidDescription(event.payload);
    case "result.recorded": {
      const { issue, role } = event.payload;
      if (event.payload.verdict === undefined) {
        return `recorded a result for check ${event.payload.check_block_id}`;
      }
      const recorder = role ? role : noRoleRecorder(event.actor.kind, issue);
      return `recorded ${event.payload.verdict} for check ${event.payload.check_block_id} at ${event.payload.commit_sha} as ${recorder}`;
    }
    case "result.retracted":
      if (event.payload.reason === undefined) {
        return `retracted a result of check ${event.payload.check_block_id}`;
      }
      return `retracted the result of check ${event.payload.check_block_id} at ${event.payload.commit_sha}: ${event.payload.reason}`;
    case "result.superseded":
      return `replaced the result for check ${event.payload.check_block_id}${event.payload.commit_sha === undefined ? "" : ` at ${event.payload.commit_sha}`}`;
    case "check.state_changed":
      return `reported that ${checkStateSentence(event.payload)}`;
    case "node.changed":
      return nodeChangeSentence(event.payload);
    case "issue.pull_request_attribution_changed": {
      const { repo, number, from, to, source, reason } = event.payload;
      return `moved pull request ${repo}#${number} from ${from ?? "no issue"} to ${to ?? "no issue"}, decided by ${source}${reason ? `: ${reason}` : ""}`;
    }
    case "issue.pull_request_closed":
      return pullRequestCloseLine(event.payload, "closed");
    case "pull_request.finalized": {
      const { repository, number, state, base } = event.payload;
      return `recorded that pull request ${repository}#${number} ${state === "merged" ? `merged into ${base}` : "closed without merging"}`;
    }
    case "role.undelivered": {
      const head = `did not deliver event ${event.payload.event_id} (${event.payload.event_type}) to role ${event.payload.role}`;
      const keeps = event.payload.keeps;
      return event.payload.reason === "expired"
        ? `${head}: it was kept ${keeps} time${keeps === 1 ? "" : "s"} for an hour and no session took it`
        : `${head}: Envoy no longer held it after ${keeps} keep${keeps === 1 ? "" : "s"}`;
    }
    case "workflow.report.accepted":
      return "submitted a run report";
    case "workflow.task.changed":
      return `updated task ${event.payload.task}`;
    case "workflow.task.github_readiness.changed":
      return `recorded a GitHub readiness change for ${event.payload.repository}#${event.payload.number}`;
    case "workflow.wait.acknowledged":
      return "acknowledged a workflow wait";
    case "workflow.wait.declared":
      return "declared a workflow wait";
    case "check_in.changed":
    case "check_in.reminded":
    case "step.recorded":
    case "plan.recorded":
    case "milestone.recorded":
      return `recorded event ${event.type}`;
  }
}

export type ActivityItem =
  | {
      kind: "event";
      id: string;
      at: string;
      author: Actor;
      description: SentencePart[];
      event: DispatchEvent;
      seq: number;
    }
  | { kind: "day-divider"; id: string; date: string; label: string }
  | { kind: "unread-divider"; id: "unread-divider" };

export interface ActivityInput {
  events: DispatchEvent[];
  lastReadSeq: number;
  today: string;
}

export function buildActivityItems({ events, lastReadSeq, today }: ActivityInput): ActivityItem[] {
  const lines = eventLines(events).map(
    ({ description, event }): Extract<ActivityItem, { kind: "event" }> => ({
      kind: "event",
      id: `activity:${event.id}`,
      at: event.created_at,
      author: event.actor,
      description,
      event,
      seq: event.seq,
    })
  );

  let unreadPlaced = !(
    lines.some((line) => line.seq <= lastReadSeq) && lines.some((line) => line.seq > lastReadSeq)
  );
  const items: ActivityItem[] = [];
  let currentDay: string | undefined;

  for (let index = lines.length - 1; index >= 0; index -= 1) {
    const line = lines[index] as Extract<ActivityItem, { kind: "event" }>;
    const day = dateKey(line.at);
    if (day !== currentDay) {
      currentDay = day;
      items.push({ kind: "day-divider", id: `day:${day}`, date: day, label: dayLabel(day, today) });
    }
    if (!unreadPlaced && line.seq <= lastReadSeq) {
      items.push({ kind: "unread-divider", id: "unread-divider" });
      unreadPlaced = true;
    }
    items.push(line);
  }

  return items;
}
