import type { Actor, AskUrgency, IssuePriority } from "@legion/contracts";
import type {
  PersonValue,
  PriorityValue,
  StatusValue,
  UrgencyLevel,
} from "@legion/design/components/forms";

export function issueStatusValue(status: string): StatusValue {
  return { domain: "issue", state: status };
}

export function checkStatusValue(state: string, word?: string): StatusValue {
  return { domain: "check", state, word };
}

export function agentLiveStatusValue(
  state: "running" | "not_running" | "unresponsive" | "unknown"
): StatusValue {
  return { domain: "agent", state };
}

export function pullRequestStatusValue(state: string): StatusValue {
  return { domain: "pull-request", state };
}

export function askStatusValue(state: string): StatusValue {
  return { domain: "ask", state };
}

export function approvalStatusValue(state: string): StatusValue {
  return { domain: "approval", state };
}

const dispatchUrgencyForms: Readonly<Record<AskUrgency, UrgencyLevel>> = {
  blocking: "blocking",
  high: "high",
  med: "medium",
  low: "low",
};

/** Dispatch's `med` word is a host concern; the form's urgency stays independent of priority. */
export function priorityValue(
  priority: number | null | undefined,
  inheritedFrom?: string,
  urgency?: string
): PriorityValue {
  const level: IssuePriority | null =
    priority === 0 || priority === 1 || priority === 2 || priority === 3 ? priority : null;
  const urgencyLevel =
    urgency === "medium"
      ? urgency
      : urgency && Object.hasOwn(dispatchUrgencyForms, urgency)
        ? dispatchUrgencyForms[urgency as AskUrgency]
        : undefined;
  return { level, inheritedFrom, urgency: urgencyLevel };
}

/** Stored user and session actors become person and agent forms without a product import there. */
export function personValue(
  actor:
    | { kind?: Actor["kind"]; name?: string; id?: Actor["id"]; avatarUrl?: string }
    | null
    | undefined,
  status?: StatusValue
): PersonValue {
  if (!actor) return { kind: "unknown", status };
  let kind: PersonValue["kind"];
  switch (actor.kind) {
    case "session":
    case "agent":
      kind = "agent";
      break;
    case "user":
    case "person":
      kind = "person";
      break;
    case "role":
    case "system":
      kind = "role";
      break;
    default:
      kind = "unknown";
  }
  return {
    kind,
    name: actor.name?.trim() || actor.id?.trim(),
    avatarUrl: actor.avatarUrl,
    status,
  };
}
