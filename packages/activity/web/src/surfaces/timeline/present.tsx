const utc = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});
const count = new Intl.NumberFormat();
const decimal = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });

export function stamp(value: string | number) {
  return utc.format(typeof value === "string" ? Date.parse(value) : value);
}

export function countLabel(value: number, singular: string) {
  return `${count.format(value)} ${singular}${value === 1 ? "" : "s"}`;
}

export function words(value: string) {
  return value
    .replace(/^pull\./, "pull request ")
    .replace(/[._-]+/g, " ")
    .replace(/^./, (first) => first.toUpperCase());
}

export function hours(ms: number) {
  return ms > 0 && ms < 360_000 ? "<0.1 h" : `${decimal.format(ms / 3_600_000)} h`;
}

export function measured(timeByState: Record<string, number> | null) {
  return timeByState === null
    ? null
    : Object.values(timeByState).reduce((total, part) => total + part, 0);
}

export function activeEffort(timeByState: Record<string, number> | null, partialWorkSessions = 0) {
  if (timeByState === null) return null;
  const active = (timeByState.model ?? 0) + (timeByState.tool_work ?? 0);
  return active === 0 && partialWorkSessions > 0 ? null : active;
}

export function activeEffortLabel(
  timeByState: Record<string, number> | null,
  partialWorkSessions = 0
) {
  const active = activeEffort(timeByState, partialWorkSessions);
  if (active === null) return "Unknown";
  return partialWorkSessions > 0 ? `${hours(active)} recorded` : hours(active);
}

export function workCoverageLabel(partial = 0, sessions?: number) {
  if (partial === 0) return null;
  const affected =
    sessions !== undefined && partial < sessions
      ? `${count.format(partial)} of ${countLabel(sessions, "session")}`
      : countLabel(partial, "session");
  return `${affected} with incomplete work coverage`;
}
