import { isDeepStrictEqual } from "node:util";
import { dispatchRecordSubjectParts, publicForm, readDispatchPayload } from "@legion/contracts";
import { parseFrameJSON } from "./frame-json";

const PRIVATE_EVENT_SUBJECT =
  /^private\.([A-Z][A-Z0-9]{1,9})\.notifications\.dispatch\.(?:issue\.\1\.([A-Z][A-Z0-9]{1,9}-[0-9]+)|project\.\1|document\.\1\.([^\s*>.]+))\.([^\s*>]+)$/;

export function privateEventSubjectParts(subject: string):
  | {
      readonly project: string;
      readonly issue: string | undefined;
      readonly document: string | undefined;
      readonly type: string;
    }
  | undefined {
  const match = PRIVATE_EVENT_SUBJECT.exec(subject);
  if (match === null) return undefined;
  const [, project, issue, document, type] = match;
  if (
    project === undefined ||
    type === undefined ||
    type.startsWith(".") ||
    type.endsWith(".") ||
    type.includes("..")
  ) {
    return undefined;
  }
  return { project, issue, document, type };
}

export function underPrivateEventPrefix(subject: string): boolean {
  return /^private\.(?:.*\.)?notifications\.dispatch\.(?:issue|project|document|record)\./.test(
    subject
  );
}

function taskDependencyWake(id: number, issue: string, project: string) {
  return {
    id,
    issue_key: issue,
    project,
    seq: 1,
    type: "workflow.task.dependency_changed",
    actor: { kind: "system", id: "dispatch-task-dependency" },
    notify: false,
    quiet: true,
    payload: {},
  };
}

export function privateDispatchMatches(
  subject: string,
  envelope: {
    readonly source?: string;
    readonly topic?: string;
    readonly event_id?: string;
    readonly source_event_id?: string;
    readonly trace_id?: unknown;
    readonly dedupe_key?: string;
    readonly payload?: string;
  }
): boolean {
  if (!subject.startsWith("private.")) return true;
  if (
    envelope.payload === undefined ||
    (envelope.topic !== subject && envelope.topic !== publicForm(subject))
  ) {
    return false;
  }
  let event: unknown;
  try {
    event = parseFrameJSON(envelope.payload);
  } catch {
    return false;
  }
  if (event === null || typeof event !== "object" || Array.isArray(event)) return false;
  const fields = event as Record<string, unknown>;
  const record = dispatchRecordSubjectParts(subject);
  const owned = privateEventSubjectParts(subject);
  if (record === undefined && owned === undefined) return false;
  if (envelope.source === "envoy") {
    return (
      envelope.event_id !== undefined &&
      envelope.dedupe_key === `envoy.too_large.${envelope.event_id}` &&
      fields.reason === "too_large" &&
      fields.original_topic === envelope.topic
    );
  }
  if (envelope.source !== "dispatch") return false;
  const project = record?.project ?? owned?.project;
  const key = record?.issueKey ?? owned?.issue ?? null;
  const type = record?.eventType ?? owned?.type;
  if (fields.project !== project || fields.issue_key !== key || fields.type !== type) return false;
  const ofDocument = typeof fields.artifact_id === "string" && fields.artifact_id !== "";
  if (key === null && ofDocument !== (owned?.document !== undefined)) return false;
  if (type === "workflow.task.dependency_changed") {
    return (
      owned?.issue !== undefined &&
      typeof fields.id === "number" &&
      Number.isSafeInteger(fields.id) &&
      fields.id > 0 &&
      isDeepStrictEqual(fields, taskDependencyWake(fields.id, owned.issue, owned.project)) &&
      envelope.event_id === `dispatch-${fields.id}` &&
      envelope.source_event_id === String(fields.id) &&
      envelope.trace_id === envelope.event_id &&
      envelope.dedupe_key === `dispatch-${fields.id}:dependency:${key}`
    );
  }
  return readDispatchPayload(event).kind === "event";
}
