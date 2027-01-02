import type { IssueReadV2 } from "@legion/contracts/dispatch-api-v2";
import { attributeValueText, oneLineJson } from "./one-line-json";

type LegionState = NonNullable<NonNullable<IssueReadV2["legion"]>["state"]>;

const LEGION_LABEL = "legion";

export function legionLines(
  read: IssueReadV2 | string,
  labels: readonly string[]
): readonly string[] {
  if (typeof read === "string") return [`Legion: ${read}`];
  const { legion, start_wait: wait } = read;
  if (legion === undefined || !legion.configured) {
    return wait === undefined ? [] : [`Legion: has not started it: ${startWait(read, wait)}`];
  }
  const lines = retainedWaitLines(legion.retained_waits);
  if (wait !== undefined) {
    return [`Legion: has not started it: ${startWait(read, wait)}`, ...lines];
  }
  const handedOver = labels.some((label) => label.toLowerCase() === LEGION_LABEL);
  return legion.state !== null && (handedOver || atWork(legion.state))
    ? [`Legion: ${standing(legion.state)}`, ...lines]
    : lines;
}

function retainedWaitLines(
  waits: NonNullable<IssueReadV2["legion"]>["retained_waits"]
): string[] {
  if (waits === undefined) return ["Retained waits: unavailable"];
  if (waits.length === 0) return [];
  return [
    "Retained waits:",
    ...waits.map(
      (wait) =>
        `- ${oneLineJson(wait.task)} · ${attributeValueText("string", wait.kind)} ${wait.position} attempt ${wait.attempt} · claim ${attributeValueText("string", wait.claim)} · wait ${attributeValueText("string", wait.id)} · ${oneLineJson(wait.waitingOn)} · declared ${wait.declaredAt} · due ${wait.wakeAt}`
    ),
  ];
}

function atWork({ roles, slot, waiting_line: place }: LegionState): boolean {
  return slot !== null || place !== null || (roles ?? []).some(({ state }) => state !== "retired");
}

function startWait(read: IssueReadV2, wait: NonNullable<IssueReadV2["start_wait"]>): string {
  const state = read.legion?.state ?? undefined;
  const reason = read.start_hold_reason;
  switch (wait) {
    case "daemon_not_configured":
      return "the project has no Legion daemon";
    case "daemon_unreachable": {
      const error = read.legion?.read?.error ?? undefined;
      return `Dispatch cannot read the project's Legion daemon${error === undefined ? "" : `: ${error}`}`;
    }
    case "dependency":
      return (state && blockers(state)) ?? "it waits for its blockers";
    case "capacity":
      return (state && line(state)) ?? "it waits for a free place";
    case "approval":
      return "it waits for the approval of its tree's design";
    case "held":
      return `the daemon holds it${reason === undefined ? "" : ` (${reason})`}`;
    case "awaiting_daemon":
      return "the daemon has reported no start and no wait yet";
  }
}

function standing(state: LegionState): string {
  const { waiting_on: on } = state;
  return [
    `phase ${state.phase} since ${state.phase_since}`,
    blockers(state),
    line(state),
    on === null
      ? undefined
      : `it waits for ${on.kind}${on.ask === undefined ? "" : ` (ask ${on.ask})`}`,
  ]
    .filter((part) => part !== undefined)
    .join("; ");
}

function blockers({ blocked_by: keys }: LegionState): string | undefined {
  return keys === null || keys.length === 0 ? undefined : `it waits for ${keys.join(", ")}`;
}

function line({ waiting_line: at }: LegionState): string | undefined {
  return at === null
    ? undefined
    : `it waits for a free place, as number ${at.place} of ${at.length} in the line`;
}
