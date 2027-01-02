export const NOTHING_STUCK = "Nothing is stuck.";

export const STUCK_LOADING = "Loading stuck work…";

export const STUCK_READ_FAILED = "Could not load the stuck work.";

export const WHAT_IS_MISSING = "What is missing";

export function heldWords(ms: number): string {
  const minutes = Math.max(0, Math.round(ms / 60_000));
  if (minutes < 60) return `${minutes} m`;
  const hours = Math.round(minutes / 60);
  return hours < 48 ? `${hours} h` : `${Math.round(hours / 24)} d`;
}

export function hoursWords(ms: number): string {
  const hours = ms / 3_600_000;
  return `${Number.isInteger(hours) ? hours : hours.toFixed(1)} h`;
}

export function countWords(n: number, complete: boolean): string {
  return complete ? String(n) : `${n}+`;
}

export function clockWords(at: string): string {
  const time = new Date(at);
  return Number.isNaN(time.getTime())
    ? at
    : `${String(time.getHours()).padStart(2, "0")}:${String(time.getMinutes()).padStart(2, "0")}`;
}
