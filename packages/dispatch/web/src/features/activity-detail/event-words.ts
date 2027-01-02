import { WITHHELD_EVENT_TYPE } from "@legion/contracts/dispatch-api-constants";
import type { TimelineMark } from "@legion/contracts/dispatch-api-v2";
import type { DispatchEvent } from "../../api/types";
import { statusText } from "../../lib/issue-status";
import { roleName, utcDay } from "../activity-strip/design-words";
import type { LogTone, LogWords } from "./event-log-model";

type EventOf<T extends DispatchEvent["type"]> = Extract<DispatchEvent, { readonly type: T }>;

const HIDDEN_KINDS: ReadonlySet<string> = new Set([
  WITHHELD_EVENT_TYPE,
  "access_group.changed",
  "architecture.sync_failed",
  "architecture.synced",
  "ask.rewrite_failed",
  "ask.rewriting",
  "block.invalid",
  "block.repaired",
  "check_in.changed",
  "check_in.reminded",
  "comment.answered",
  "controller.feed",
  "decision.kept",
  "deploy.written",
  "github_repository.invalidated",
  "handoff.recorded",
  "merge_bot.group_recorded",
  "merge_window.stack_lending_changed",
  "message.accepted",
  "message.answered",
  "message.withdrawn",
  "milestone.recorded",
  "node.changed",
  "plan.recorded",
  "priority.updated",
  "project.access_changed",
  "project.controller_changed",
  "project.created",
  "project.updated",
  "references.published",
  "result.superseded",
  "role.undelivered",
  "settings.architecture_source.updated",
  "settings.project_default_assignee.updated",
  "settings.repo_project.updated",
  "settings.spec_source.updated",
  "step.recorded",
  "subscription.remove_requested",
  "subscription.removed",
  "user_agent_state.updated",
  "user_state.updated",
  "user_thread_state.updated",
  "workflow.report.accepted",
  "workflow.task.changed",
  "workflow.task.github_readiness.changed",
  "workflow.wait.acknowledged",
  "workflow.wait.declared",
]);

const HIDDEN_PATTERN = /[._]edited$|anchor_refreshed$|\.delivery$|\.follower_|attribution_changed$/;

const THE_ISSUE = "the issue";

function hiddenKind(kind: string): boolean {
  return HIDDEN_KINDS.has(kind) || HIDDEN_PATTERN.test(kind);
}

function plainWords(markdown: string): string {
  return markdown
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\*\*|__|`/g, "")
    .replace(/(^|\n)[ \t]*(?:#{1,6}|>)(?:[ \t]*>)*[ \t]*/g, "$1")
    .replace(/->/g, "→")
    .replace(/\s+/g, " ")
    .trim();
}

function said(text: string, tone: LogTone = "plain"): LogWords {
  return { text, tone };
}

function headed(head: string, text: string, tone: LogTone = "plain"): LogWords {
  return said(text === "" ? head : `${head}: ${text}`, tone);
}

function statusWords(status: string): string {
  return statusText(status).toLowerCase().replaceAll("_", " ");
}

function checkName(blockId: string | null): string {
  return (blockId ?? "").replace(/^b-/, "");
}

function verdictTone(verdict: string | undefined): LogTone {
  if (verdict === "fail" || verdict === "failed") return "bad";
  return verdict === "pass" || verdict === "passed" ? "done" : "plain";
}

function roleList(roles: readonly string[]): string {
  return [...new Set(roles.map(roleName))].join(", ");
}

function childWords(key: string, from: string, to: string): LogWords {
  return said(
    `child ${key} ${statusWords(from)} → ${statusWords(to)}`,
    to === "done" ? "done" : "plain"
  );
}

function kindWords(kind: string, text: string, subject = THE_ISSUE): LogWords | null {
  if (hiddenKind(kind)) return null;
  switch (kind) {
    case "comment.created":
      return said(text === "" ? "commented" : text);
    case "result.recorded":
      return headed("result", text, verdictTone(text.split(" ").at(-1)));
    case "ask.opened":
      return headed("asked", text, "bad");
    case "ask.answered":
      return headed("answered", text);
    case "ask.resolved":
      return said("question closed");
    case "issue.closed":
      return said(`closed ${subject}`, "done");
    case "issue.created":
      return said(`created ${subject}`);
    case "issue.claimed":
      return said(`claimed ${subject}`);
    case "issue.released":
      return said(`released ${subject}`);
    case "artifact.approved":
      return headed("approved a document", text, "done");
    case "artifact.changes_requested":
      return headed("asked for changes to a document", text);
    case "artifact.created":
      return headed("wrote a document", text);
    case "artifact.version":
      return headed("changed a document", text);
    case "message.created":
      return headed("message", text);
    case "issue.role_holders_changed":
      return said(`agents on it now: ${text === "" ? "none" : text}`);
    default:
      return headed(kind.replace(/[._]/g, " "), text);
  }
}

function issueUpdateWords(payload: EventOf<"issue.updated">["payload"], subject: string) {
  const changed = new Set(payload.changed ?? []);
  const parts: string[] = [];
  if (changed.has("status")) {
    const moved = subject === THE_ISSUE ? "moved" : `moved ${subject}`;
    parts.push(`${moved} to ${statusWords(payload.status)}`);
  }
  if (changed.has("title")) parts.push(`renamed ${subject}: ${payload.title}`);
  if (changed.has("assignee")) {
    parts.push(payload.assignee === null ? "unassigned" : `assigned to ${payload.assignee}`);
  }
  if (changed.has("priority")) {
    parts.push(
      payload.priority === null ? "cleared the priority" : `priority P${payload.priority}`
    );
  }
  if (changed.has("blocked_by")) {
    parts.push(
      payload.blocked_by.length === 0
        ? "no longer blocked"
        : `blocked by ${payload.blocked_by.join(", ")}`
    );
  }
  if (changed.has("parent")) {
    parts.push(payload.parent === null ? "no parent now" : `moved under ${payload.parent}`);
  }
  if (changed.has("labels")) {
    parts.push(
      payload.labels.length === 0 ? "no labels now" : `labels: ${payload.labels.join(", ")}`
    );
  }
  if (changed.has("due_date")) {
    parts.push(
      payload.due_date === null || payload.due_date === undefined
        ? "no due date now"
        : `due ${utcDay(payload.due_date)}`
    );
  }
  if (parts.length === 0) return null;
  return said(
    parts.join(" · "),
    changed.has("status") && payload.status === "done" ? "done" : "plain"
  );
}

function answerWords(answer: EventOf<"ask.answered">["payload"]["answer"]): string {
  if (answer === null) return "";
  return [...answer.selected, answer.text ?? ""]
    .map(plainWords)
    .filter((part) => part !== "")
    .join(" · ");
}

function checkStateWords(payload: EventOf<"check.state_changed">["payload"]): LogWords | null {
  if (payload.quiet === true) return null;
  const name = checkName(payload.check) || payload.checks.map(checkName).join(", ") || "a check";
  if (payload.state === "yes") return said(`check ${name} passes`, "done");
  return payload.reason === "fail" || payload.reason === "pass_and_fail"
    ? said(`check ${name} fails`, "bad")
    : null;
}

function stopWords(payload: EventOf<"issue.stopped">["payload"], issueKey: string): string {
  const on = payload.by === undefined || payload.by === issueKey ? "" : `${payload.by} `;
  switch (payload.cause) {
    case "backlog":
      return `agents stopped: ${on}moved to backlog`;
    case "label_removed":
      return `agents stopped: ${on}legion label removed`;
    case "cancelled":
      return `agents stopped: ${on}closed as cancelled`;
  }
}

export function dispatchEventWords(event: DispatchEvent, issueKey: string): LogWords | null {
  if (hiddenKind(event.type)) return null;
  const subject =
    event.issue_key === null || event.issue_key === issueKey ? THE_ISSUE : event.issue_key;
  switch (event.type) {
    case "comment.created":
      return kindWords(event.type, plainWords(event.payload.body ?? ""));
    case "comment.resolved":
      return headed("resolved a comment", plainWords(event.payload.body ?? ""));
    case "comment.reopened":
      return headed("reopened a comment", plainWords(event.payload.body ?? ""));
    case "comment.deleted":
      return said("deleted a comment");
    case "suggestion.accepted":
      return headed("accepted a suggestion", event.payload.artifact_name);
    case "suggestion.rejected":
      return headed("turned down a suggestion", event.payload.artifact_name);
    case "issue.created":
    case "issue.closed":
    case "issue.claimed":
      return kindWords(event.type, "", subject);
    case "issue.released":
      return event.payload.reason === "closed" ? null : kindWords(event.type, "", subject);
    case "issue.updated":
      return issueUpdateWords(event.payload, subject);
    case "issue.role_holders_changed":
      return kindWords(event.type, roleList(event.payload.holders.map((holder) => holder.role)));
    case "issue.role_failed": {
      const { cause, kind, role } = event.payload;
      const failed = kind === "start_failed" ? "failed to start" : "lost its process";
      return headed(`${roleName(role)} ${failed}`, plainWords(cause), "bad");
    }
    case "issue.eligibility_changed":
      return event.payload.eligible
        ? said("ready to start")
        : said(`waits for ${event.payload.unmet_blockers.join(", ") || "its blockers"}`);
    case "issue.stopped":
      return said(stopWords(event.payload, issueKey));
    case "issue.deployed":
      return said(`deployed ${event.payload.repo}#${event.payload.number}`, "done");
    case "deploy.recorded":
      return said(`deployed ${event.payload.program}`, "done");
    case "issue.pull_request_closed":
      return said(`closed pull request #${event.payload.number}`);
    case "pull_request.finalized":
      return event.payload.state === "merged"
        ? said(`merged #${event.payload.number}`, "done")
        : said(`closed #${event.payload.number} without merging`);
    case "child.status":
      return childWords(event.payload.child_key, event.payload.from, event.payload.to);
    case "child.added":
      return said(`added child ${event.payload.child_key}`);
    case "child.removed":
      return said(`removed child ${event.payload.child_key}`);
    case "result.recorded": {
      const { check_block_id, role, verdict } = event.payload;
      const text = [role ?? "", checkName(check_block_id), verdict ?? ""]
        .filter((part) => part !== "")
        .join(" ");
      return headed("result", text, verdictTone(verdict));
    }
    case "result.retracted":
      return headed("result withdrawn", checkName(event.payload.check_block_id));
    case "check.state_changed":
      return checkStateWords(event.payload);
    case "ask.opened":
      return kindWords(event.type, plainWords(event.payload.question));
    case "ask.answered":
      return kindWords(
        event.type,
        answerWords(event.payload.answer) || plainWords(event.payload.question)
      );
    case "ask.resolved":
      return kindWords(event.type, "");
    case "ask.handed_back":
      return headed("handed a question back", plainWords(event.payload.question));
    case "ask.asked_of":
      return headed(
        `handed a question to ${event.payload.asked_of ?? "the owner"}`,
        plainWords(event.payload.question)
      );
    case "artifact.approved":
    case "artifact.changes_requested":
    case "artifact.version":
      return kindWords(event.type, event.payload.name);
    case "artifact.created":
      return kindWords(event.type, event.payload.artifact.name);
    case "artifact.renamed":
      return headed(
        "renamed a document",
        `${event.payload.previous_name} → ${event.payload.artifact.name}`
      );
    case "artifact.removed":
      return headed("removed a document", event.payload.artifact.name);
    case "artifact.restored":
      return headed("restored a document", event.payload.artifact.name);
    case "document.retired":
      return headed("retired a document", event.payload.name);
    case "message.created":
      return kindWords(event.type, plainWords(event.payload.body ?? ""));
    case "message.deleted":
      return said("deleted a message");
    default:
      return kindWords(event.type, "");
  }
}

function markStatusWords(text: string): LogWords | null {
  const moved = /\bstatus\s*→\s*(\S+)/.exec(text)?.[1];
  if (moved !== undefined)
    return said(`moved to ${statusWords(moved)}`, moved === "done" ? "done" : "plain");
  return text === "" ? null : said(text);
}

function markChildWords(text: string): LogWords | null {
  const [, key, from, to] = /^(\S+)\s+(\S+)\s*→\s*(\S+)$/.exec(text) ?? [];
  return key === undefined || from === undefined || to === undefined
    ? kindWords("child.status", text)
    : childWords(key, from, to);
}

function markHolderWords(text: string): LogWords | null {
  const after = text.includes("→") ? (text.split("→").at(-1) ?? "") : text;
  const roles = after.split(/[\s,]+/).filter((role) => role !== "" && role !== "-");
  return kindWords("issue.role_holders_changed", roleList(roles));
}

export function markWords(mark: TimelineMark): LogWords | null {
  if (hiddenKind(mark.kind)) return null;
  const text = plainWords(mark.label);
  switch (mark.kind) {
    case "issue.updated":
      return markStatusWords(text);
    case "child.status":
      return markChildWords(text);
    case "issue.role_holders_changed":
      return markHolderWords(text);
    default:
      return kindWords(mark.kind, text);
  }
}
