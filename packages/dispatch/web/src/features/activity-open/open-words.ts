import type { OpenPage } from "@legion/contracts/dispatch-api-v2";

export const OPEN_LOADING = "Loading the open issues…";

export const OPEN_READ_FAILED = "Could not load the open issues.";

export type Group = "late" | "person" | "blocked" | "moving" | "close" | "still";

export const GROUPS: readonly Group[] = ["late", "person", "blocked", "moving", "close", "still"];

export type Tone = "plain" | "work" | "still" | "bad";

export const GROUP_LABELS: Readonly<Record<Group, string>> = {
  blocked: "Blocked by other work",
  close: "Close to done",
  late: "Late",
  moving: "Moving now",
  person: "Waits for a person",
  still: "Standing still",
};

export const GROUP_TONES: Readonly<Record<Group, Tone>> = {
  blocked: "plain",
  close: "plain",
  late: "bad",
  moving: "plain",
  person: "bad",
  still: "still",
};

const GROUP_ORDERS: Readonly<Partial<Record<Group, string>>> = {
  close: "closest first",
  person: "oldest first",
  still: "longest first",
};

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

export function plural(count: number, word: string): string {
  return `${count} ${word}${count === 1 ? "" : "s"}`;
}

export function dayWords(at: string): string {
  const time = new Date(at);
  return Number.isNaN(time.getTime())
    ? at
    : `${time.getUTCDate()} ${MONTHS[time.getUTCMonth()] ?? ""}`;
}

export function clockWords(at: string): string {
  const time = new Date(at);
  if (Number.isNaN(time.getTime())) return at;
  const hours = String(time.getUTCHours()).padStart(2, "0");
  const minutes = String(time.getUTCMinutes()).padStart(2, "0");
  return `${dayWords(at)} ${hours}:${minutes}`;
}

export function shortTitle(title: string): string {
  const plain = title.replace(/\s*\([^)]*\)\s*/g, " ").trim();
  const cut = plain.search(/[:;—–]| - /);
  return (cut > 14 ? plain.slice(0, cut) : plain).trim();
}

export function statusWords(status: string): string {
  return status.replaceAll("_", " ");
}

export function progressWords(page: OpenPage): string {
  const { done, total } = page.below;
  if (total === 0) return "";
  return `${done} of ${total} issues ${page.root === null ? "" : "below "}done`;
}

export interface CountPart {
  readonly figure: string;
  readonly text: string;
  readonly tone: Tone;
}

function part(figure: number | string, text: string, tone: Tone = "plain"): CountPart {
  return { figure: String(figure), text, tone };
}

export function countParts(page: OpenPage, from: string): CountPart[] {
  const counts = page.counts;
  const parts = [part(counts.open, "open")];
  parts.push(
    counts.late > 0
      ? part(counts.late, "late", "bad")
      : part(
          "",
          counts.dated === 0 ? "no due dates" : `none late (${plural(counts.dated, "due date")})`
        )
  );
  if (counts.questions > 0) {
    parts.push(
      part(
        counts.questions,
        `${counts.questions === 1 ? "question" : "questions"} for a person`,
        "bad"
      )
    );
  }
  if (counts.blocked > 0) parts.push(part(counts.blocked, "blocked"));
  if (counts.moving > 0) parts.push(part(counts.moving, "moving now", "work"));
  parts.push(
    part(counts.agents_at_work, `${counts.agents_at_work === 1 ? "agent" : "agents"} at work`)
  );
  if (counts.still > 0) parts.push(part(counts.still, "standing still", "still"));
  parts.push(part(counts.finished, `finished since ${dayWords(from)}`));
  return parts;
}

export function groupCountWords(group: Group, count: number): string {
  const order = GROUP_ORDERS[group];
  return count > 1 && order !== undefined ? `${count} · ${order}` : String(count);
}

function noneWords(group: Group, page: OpenPage): string {
  switch (group) {
    case "late":
      return page.counts.dated === 0 ? "none late (no due dates)" : "none late";
    case "person":
      return "none waits for a person";
    case "blocked":
      return "none blocked";
    case "moving":
      return "none moving now";
    case "close":
      return "none close to done";
    case "still":
      return "none standing still";
  }
}

export function emptyRunWords(groups: readonly Group[], page: OpenPage): string {
  const words = groups.map((group) => noneWords(group, page)).join(" · ");
  return words.charAt(0).toUpperCase() + words.slice(1);
}

export function notStartedWords(page: OpenPage): string {
  return page.not_started.map((one) => `${one.count} ${statusWords(one.status)}`).join(", ");
}

export function earlierWords(page: OpenPage): string {
  return page.counts.earlier > 0 ? `${page.counts.earlier} earlier` : "";
}
