import { iso, type SelectionRead } from "../../selection";

export const quarterHourMs = 15 * 60_000;

export type AgentWorkWindow = { from: number; to: number };

/** Excludes unready intervals without replacing the indexed time bounds in the surrounding query. */
export function agentWorkReadySql(at: string, gaps: readonly AgentWorkWindow[]) {
  return gaps.map(({ from, to }) => ` AND (${at} < ${from} OR ${at} >= ${to})`).join("");
}

/** Returns the start of the UTC quarter hour containing the time. */
export function floorQuarterHour(at: number): number {
  return Math.floor(at / quarterHourMs) * quarterHourMs;
}

/** Returns the first UTC quarter-hour boundary at or after the time. */
export function ceilQuarterHour(at: number): number {
  return Math.ceil(at / quarterHourMs) * quarterHourMs;
}

/** Rounds the selection outward within the complete quarters of the published generation. */
export function snapAgentWorkRead(
  read: SelectionRead,
  published: { from: number; to: number }
): SelectionRead {
  const from = Math.max(floorQuarterHour(read.from), ceilQuarterHour(published.from));
  const to = Math.min(ceilQuarterHour(read.to), floorQuarterHour(published.to));
  const workRule =
    "Agent work uses complete UTC quarter hours. The selected window rounds outward within the published period.";
  if (from >= to) {
    return {
      ...read,
      from: to,
      to,
      bindings: { ...read.bindings, from: to, to },
      receipt: {
        ...read.receipt,
        workRule,
        coverage: [
          ...read.receipt.coverage,
          {
            source: "agent work window",
            host: null,
            through: iso(floorQuarterHour(published.to)),
            state: "unknown",
            detail: "There is no complete quarter hour in this selection.",
          },
        ],
      },
    };
  }
  return {
    ...read,
    from,
    to,
    bindings: { ...read.bindings, from, to },
    receipt: { ...read.receipt, workRule, window: { from: iso(from), to: iso(to) } },
  };
}
