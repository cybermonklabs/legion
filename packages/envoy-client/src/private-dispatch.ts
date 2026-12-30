import {
  dispatchRecordSubjectParts,
  PRIVATE_PREFIX,
  publicForm,
  readDispatchPayload,
} from "@legion/contracts";
import { parseFrameJSON } from "./frame-json";

export function privateIssueSubjectParts(
  subject: string
): { readonly project: string; readonly issue: string; readonly type: string } | undefined {
  const match =
    /^private\.([A-Z][A-Z0-9]{1,9})\.notifications\.dispatch\.issue\.\1\.([A-Z][A-Z0-9]{1,9}-[0-9]+)\.([^\s*>]+)$/.exec(
      subject
    );
  if (match === null) return undefined;
  const [, project, issue, type] = match;
  if (
    project === undefined ||
    issue === undefined ||
    type === undefined ||
    type.startsWith(".") ||
    type.endsWith(".") ||
    type.includes("..")
  ) {
    return undefined;
  }
  return { project, issue, type };
}

// A wake with anything beside these fields could name a project the reader cannot see.
function dependencyWake(id: number, issue: string, project: string): string {
  return JSON.stringify({
    id,
    issue_key: issue,
    project,
    seq: 1,
    type: "workflow.task.dependency_changed",
    actor: { kind: "system", id: "dispatch-task-dependency" },
    notify: false,
    quiet: true,
    payload: {},
  });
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
  if (!subject.startsWith(PRIVATE_PREFIX)) return true;
  if (
    envelope.source !== "dispatch" ||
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
  const issue = privateIssueSubjectParts(subject);
  if (record === undefined && issue === undefined) return false;
  const project = record?.project ?? issue?.project;
  const key = record?.issueKey ?? issue?.issue;
  const type = record?.eventType ?? issue?.type;
  if (fields.project !== project || fields.issue_key !== key || fields.type !== type) return false;
  if (type === "workflow.task.dependency_changed") {
    return (
      issue !== undefined &&
      typeof fields.id === "number" &&
      Number.isSafeInteger(fields.id) &&
      fields.id > 0 &&
      envelope.payload === dependencyWake(fields.id, issue.issue, issue.project) &&
      envelope.event_id === `dispatch-${fields.id}` &&
      envelope.source_event_id === String(fields.id) &&
      envelope.trace_id === envelope.event_id &&
      envelope.dedupe_key === `dispatch-${fields.id}:dependency:${key}`
    );
  }
  return readDispatchPayload(event).kind === "event";
}

export function privateIssueFollowForms(subject: string): readonly string[] | undefined {
  return privateIssueSubjectParts(subject) === undefined ? undefined : [publicForm(subject)];
}
