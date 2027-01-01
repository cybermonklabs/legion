import type { DispatchEvent } from "@legion/contracts";
import type { ReadHold } from "./query-client";

type WriteEvent = NonNullable<ReadHold["endsOn"]>;

export function isViewer(login: string | undefined, viewer: string | undefined): boolean {
  return (
    login !== undefined &&
    viewer !== undefined &&
    login.trim().toLowerCase() === viewer.trim().toLowerCase()
  );
}

export function agentStateWritten(sessionId: string): WriteEvent {
  return (event, viewer) =>
    event.type === "user_agent_state.updated" &&
    event.payload.session_id === sessionId &&
    isViewer(event.payload.login, viewer);
}

export function byViewer(event: DispatchEvent, viewer: string | undefined): boolean {
  return event.actor.kind === "user" && isViewer(event.actor.id, viewer);
}

export function askWritten(
  askId: string,
  types: readonly ("ask.answered" | "ask.asked_of" | "ask.resolved")[]
): WriteEvent {
  return (event, viewer) =>
    (event.type === "ask.answered" ||
      event.type === "ask.asked_of" ||
      event.type === "ask.resolved") &&
    types.includes(event.type) &&
    event.payload.id === askId &&
    byViewer(event, viewer);
}

export const snoozeWritten: WriteEvent = (event, viewer) =>
  event.type === "user_state.updated" &&
  isViewer(event.payload.login, viewer) &&
  event.payload.changed?.includes("snoozed") === true;

export const inboxThreadsWritten: WriteEvent = (event, viewer) =>
  event.type === "user_thread_state.updated" &&
  event.payload.thread_id === undefined &&
  isViewer(event.payload.login, viewer);

const commentActionEvents = {
  accept: "suggestion.accepted",
  reject: "suggestion.rejected",
  reopen: "comment.reopened",
  resolve: "comment.resolved",
} as const;

export function commentWritten(
  commentId: string,
  kind: keyof typeof commentActionEvents
): WriteEvent {
  return (event, viewer) =>
    event.type === commentActionEvents[kind] &&
    (event.type === "comment.reopened" ||
      event.type === "comment.resolved" ||
      event.type === "suggestion.accepted" ||
      event.type === "suggestion.rejected") &&
    event.payload.id === commentId &&
    byViewer(event, viewer);
}

export function componentsWritten(issueKey: string): WriteEvent {
  return (event, viewer) =>
    event.type === "issue.updated" &&
    event.issue_key === issueKey &&
    event.payload.changed?.includes("components") === true &&
    byViewer(event, viewer);
}
