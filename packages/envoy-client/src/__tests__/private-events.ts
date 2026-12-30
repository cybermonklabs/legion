import type { Envelope } from "@legion/contracts";

export interface PrivateEvent {
  readonly family: string;
  readonly topic: string;
  readonly follows: readonly string[];
  readonly event: { readonly type: string } & Readonly<Record<string, unknown>>;
}

const AT = "2026-11-02T10:00:00Z";
const author = { kind: "user", id: "alice" };
const common = {
  id: 71,
  issue_key: null,
  artifact_id: null,
  project: "BB",
  seq: 4,
  actor: author,
  notify: true,
  created_at: AT,
};
const comment = {
  id: "comment-1",
  author,
  body: "The plan of the private project",
  reply_to: null,
  ask_id: null,
  resolved: false,
  created_at: AT,
};

export const ISSUE_EVENT: PrivateEvent = {
  family: "issue",
  topic: "notifications.dispatch.issue.BB.BB-1.comment.created",
  follows: [
    "notifications.dispatch.issue.BB.BB-1.comment.created",
    "notifications.dispatch.issue.BB.BB-1.>",
    "notifications.dispatch.issue.BB-1.>",
    "notifications.dispatch.issue.BB.*.comment.>",
    "notifications.dispatch.>",
  ],
  event: {
    ...common,
    issue_key: "BB-1",
    type: "comment.created",
    payload: { ...comment, issue_key: "BB-1" },
  },
};

export const PROJECT_EVENT: PrivateEvent = {
  family: "project",
  topic: "notifications.dispatch.project.BB.project.updated",
  follows: ["notifications.dispatch.project.BB.>", "notifications.dispatch.project.*.>"],
  event: {
    ...common,
    type: "project.updated",
    payload: { key: "BB", name: "The private project", created_at: AT },
  },
};

export const DOCUMENT_EVENT: PrivateEvent = {
  family: "document",
  topic: "notifications.dispatch.document.BB.design.comment.created",
  follows: ["notifications.dispatch.document.BB.design.>", "notifications.dispatch.document.BB.>"],
  event: {
    ...common,
    artifact_id: "a4cf7999-cab2-4326-939d-cb1e76733cc3",
    type: "comment.created",
    payload: { ...comment, artifact_id: "a4cf7999-cab2-4326-939d-cb1e76733cc3" },
  },
};

export const RECORD_EVENT: PrivateEvent = {
  family: "record",
  topic: "notifications.dispatch.record.BB.BB-1.plan.recorded",
  follows: ["notifications.dispatch.record.BB.BB-1.>", "notifications.dispatch.record.>"],
  event: {
    ...common,
    issue_key: "BB-1",
    type: "plan.recorded",
    notify: false,
    quiet: true,
    payload: {
      id: "3b2a1c0d-4e5f-4a6b-8c7d-8e9f0a1b2c3d",
      issue: "BB-1",
      generation: 1,
      source: "default",
      artifact_id: null,
      version: null,
      tasks: [{ id: "default", steps: ["implementer"], needs: null, attesters: null }],
      changed: ["source", "tasks"],
    },
  },
};

export const PRIVATE_EVENTS = [ISSUE_EVENT, PROJECT_EVENT, DOCUMENT_EVENT, RECORD_EVENT];

export function privately(topic: string): string {
  return `private.BB.${topic}`;
}

export function dispatchFrame(
  topic: string,
  event: PrivateEvent["event"],
  changed: Partial<Envelope> = {}
): string {
  const frame: Envelope = {
    event_id: "dispatch-71",
    source: "dispatch",
    source_event_id: "71",
    topic,
    dedupe_key: "dispatch-71",
    issued_at: Date.parse(AT),
    payload_summary: `Dispatch: ${event.type}`,
    trace_id: "dispatch-71",
    payload: JSON.stringify(event),
    ...changed,
  };
  return JSON.stringify(frame);
}
