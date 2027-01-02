import type { Marker } from "../../../shared/timeline";
import { words } from "../surfaces/timeline/present";

const minute = 60_000;
const hour = 60 * minute;
const day = 24 * hour;

/** A span in the largest unit that fits: "12 min", "2 h", "3 d". */
export function ago(ms: number) {
  if (ms < hour) return `${Math.max(1, Math.round(ms / minute))} min`;
  if (ms < 2 * day) return `${Math.round(ms / hour)} h`;
  return `${Math.round(ms / day)} d`;
}

const clock = new Intl.DateTimeFormat("en-GB", {
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});
const dayName = new Intl.DateTimeFormat("en-GB", {
  weekday: "short",
  day: "numeric",
  month: "short",
  timeZone: "UTC",
});

export const hhmm = (at: string) => clock.format(Date.parse(at));
export const dayHeading = (at: string) => dayName.format(Date.parse(at));

export type EventGroup = "comment" | "status" | "question" | "pull" | "other";

export function eventGroup(kind: string): EventGroup {
  if (kind === "comment.created") return "comment";
  if (kind.startsWith("ask.")) return "question";
  if (kind.startsWith("issue.")) return "status";
  if (kind.startsWith("pull.")) return "pull";
  return "other";
}

/** The first line of a label, without Markdown marks, so a long comment reads as one line. */
function firstLine(label: string) {
  const line = label.split("\n").find((part) => part.trim() !== "") ?? label;
  return line
    .replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/[*_`#>]+/g, "")
    .trim();
}

/** What happened, in plain words: "Moved to In progress", "Merged #12543", "Comment". */
export function eventWords(event: Pick<Marker, "kind" | "label">): {
  what: string;
  text: string | null;
} {
  const { kind, label } = event;
  const pull = /^#(\d+)/.exec(label)?.[0];
  switch (kind) {
    case "issue.updated":
    case "issue.status_changed":
      return { what: `Moved to ${words(label)}`, text: null };
    case "issue.created":
      return { what: "Opened", text: label === kind ? null : firstLine(label) };
    case "comment.created":
      return { what: "Comment", text: firstLine(label) };
    case "ask.opened":
      return { what: "Asked", text: firstLine(label) };
    case "ask.answered":
      return { what: "Answered", text: firstLine(label) };
    case "artifact.created":
      return { what: "Wrote a document", text: label === kind ? null : firstLine(label) };
    case "compaction":
      return { what: "Compacted its context", text: null };
    case "pull.opened":
      return { what: pull ? `Opened ${pull}` : "Opened a pull request", text: null };
    case "pull.merged":
      return { what: pull ? `Merged ${pull}` : "Merged a pull request", text: null };
    case "pull.closed":
      return { what: pull ? `Closed ${pull}` : "Closed a pull request", text: null };
    default:
      return { what: words(kind), text: label === kind ? null : firstLine(label) };
  }
}

/** Short names for the time states the read classifies. */
const stateNames: Record<string, string> = {
  model: "Model work",
  tool_work: "Tools",
  message_wait: "Waiting for messages",
  poll_loop: "Polling",
  parked: "Parked until woken",
  stalled: "Stalled",
  interrupted: "Interrupted",
  outside_classifier: "Not classified",
};

export const stateName = (state: string) => stateNames[state] ?? words(state);
