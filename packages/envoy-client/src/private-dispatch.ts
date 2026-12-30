import { isDeepStrictEqual } from "node:util";
import { dispatchRecordSubjectParts } from "@legion/contracts";
import { parseFrameJSON } from "./frame-json";

const PRIVATE_EVENT_SUBJECT =
  /^private\.([A-Z][A-Z0-9]{1,9})\.notifications\.dispatch\.(?:issue\.\1\.([A-Z][A-Z0-9]{1,9}-[0-9]+)|project\.\1|document\.\1\.([^\s*>.]+))\.([^\s*>]+)$/;

export interface DispatchSubjectParts {
  readonly project: string;
  readonly issue: string | undefined;
  readonly document: string | undefined;
  readonly type: string;
}

export function privateEventSubjectParts(subject: string): DispatchSubjectParts | undefined {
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

export function recordOrPrivateEventParts(subject: string): DispatchSubjectParts | undefined {
  const record = dispatchRecordSubjectParts(subject);
  if (record === undefined) return privateEventSubjectParts(subject);
  const { project, issueKey: issue, eventType: type } = record;
  return { project, issue, document: undefined, type };
}

export const TASK_DEPENDENCY_CHANGED = "workflow.task.dependency_changed";

function taskDependencyWake(id: number, issue: string, project: string) {
  return {
    id,
    issue_key: issue,
    project,
    seq: 1,
    type: TASK_DEPENDENCY_CHANGED,
    actor: { kind: "system", id: "dispatch-task-dependency" },
    notify: false,
    quiet: true,
    payload: {},
  };
}

export function isTaskDependencyWake(
  { project, issue }: Pick<DispatchSubjectParts, "project" | "issue">,
  envelope: {
    readonly event_id?: string | undefined;
    readonly source_event_id?: string | undefined;
    readonly trace_id?: unknown;
    readonly dedupe_key?: string | undefined;
    readonly payload?: string | undefined;
  }
): boolean {
  if (issue === undefined || envelope.payload === undefined) return false;
  const event = parseFrameJSON(envelope.payload);
  if (typeof event !== "object" || event === null || !("id" in event)) return false;
  const { id } = event;
  return (
    typeof id === "number" &&
    Number.isSafeInteger(id) &&
    id > 0 &&
    isDeepStrictEqual(event, taskDependencyWake(id, issue, project)) &&
    envelope.event_id === `dispatch-${id}` &&
    envelope.source_event_id === String(id) &&
    envelope.trace_id === envelope.event_id &&
    envelope.dedupe_key === `dispatch-${id}:dependency:${issue}`
  );
}
