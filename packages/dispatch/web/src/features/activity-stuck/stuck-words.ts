export const STUCK_COLUMNS = [
  "Item",
  "Waiting on",
  "Wait started",
  "Last movement",
  "Next actor",
] as const;

export const STUCK_NOT_KNOWN = "Issues with stuck work: not known";

export const STUCK_EMPTY = "No issue of this scope has stuck work in this window.";

export const STUCK_EMPTY_NOT_KNOWN = "No issue is listed, and the count is not known.";

export const STUCK_LOADING = "Loading stuck work…";

export const STUCK_READ_FAILED = "Could not load the stuck work.";

export const MOVEMENT_SUMMARY = "What counts as movement";

export const WAIT_STARTED_NOT_KNOWN = "The wait start is not known";

export function hoursWords(ms: number): string {
  const hours = ms / 3_600_000;
  const shown = Number.isInteger(hours) ? String(hours) : hours.toFixed(1);
  return `${shown} ${hours === 1 ? "hour" : "hours"}`;
}

export function countWords(issues: number, lines: number): string {
  return `${issues} ${issues === 1 ? "issue" : "issues"} with stuck work, ${lines} stuck ${
    lines === 1 ? "line" : "lines"
  }`;
}

export function pullName(repo: string, number: number): string {
  return `${repo} #${number}`;
}

export function creditedTo(issues: readonly string[]): string {
  return `Credited to ${issues.join(", ")}`;
}
