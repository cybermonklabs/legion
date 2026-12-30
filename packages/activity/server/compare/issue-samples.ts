/**
 * The issue contributions of one window, by the rule of T3's calibration study, so that a verdict
 * reads the same contributions the calibration was fitted on (dispatch://INFRA-9398, task T3,
 * plan v7.5 section 3; the archive's `data75.ts` `buildWindow`, `issues75.ts` `loadIssueData`,
 * `lib6.ts` `sharesOf`, and `measureOf` in `scripts/prepare-comparison-calibration.ts`).
 */
import type { IssueContribution, IssueSample, IssueSamples } from "./issues";

/** The parts of the time split that a session hour's work states give, as the study's rows hold them. */
export const sessionHourParts = [
  "work",
  "waiting",
  "stalled",
  "interrupted",
  "outside_classifier",
  "residual_gap",
  "unknown",
] as const;
export type SessionHourPart = (typeof sessionHourParts)[number];

/**
 * One row of the store's session split (`events.session_issue_time`) in one session hour, as the
 * selection may read it: the issue key only when it is one of the selection's issues, or no key.
 */
export interface StoreIssueRow {
  /** "" when the row has no key; null when its key is not one of the selection's issues. */
  issueKey: string | null;
  attribution: string;
  issueCount: number;
  ms: number;
}

/** One session hour of the window: its open time, its time split, its role and its split rows. */
export interface IssueSessionHour {
  host: string;
  sessionId: string;
  hour: number;
  role: string;
  openMs: number;
  parts: Readonly<Record<SessionHourPart, number>>;
  /** The hour holds the session's end, where the harness leaves 1 ms that the split never holds. */
  last: boolean;
  rows: readonly StoreIssueRow[];
}

const keyedAttributions: Record<string, true> = { claim: true, visit: true, inherited: true };

type Line = { kind: "issue"; key: string; ms: number } | { kind: "other" | "unknown"; ms: number };

/**
 * The study's issue file lines of one session hour. A row with a key and one issue is that issue's
 * time, a row of two or more issues is shared time, and an unattributed row is time with no issue.
 * The time of an issue outside the selection's issues is time with no issue too: the selection
 * may not read that issue (API design, "Membership and role, at the API boundary"), and the study
 * gave time that no counted issue owns no issue's weight. Time the split does not hold is UNKNOWN,
 * except the 1 ms of the session's end; a split that holds more than the open time leaves the
 * whole hour UNKNOWN. A row of another shape stopped the study's builder, so it gives no lines
 * here either.
 */
function issueLines({ rows, openMs, last }: IssueSessionHour): Line[] | { reason: string } {
  const lines: Line[] = [];
  for (const row of rows) {
    if (row.issueKey === null) lines.push({ kind: "other", ms: row.ms });
    else if (row.issueKey !== "" && Object.hasOwn(keyedAttributions, row.attribution))
      lines.push({ kind: "issue", key: row.issueKey, ms: row.ms });
    else if (
      (row.issueKey === "" && row.issueCount >= 2) ||
      (row.issueKey !== "" && row.attribution === "shared") ||
      (row.issueKey === "" && row.attribution === "unattributed" && row.issueCount === 0)
    )
      lines.push({ kind: "other", ms: row.ms });
    // The row's issue list can hold an issue the caller may not read, so no count of it is shown.
    else
      return {
        reason: `The session split holds a row the calibration's rule does not read: attribution ${row.attribution}, ${row.issueKey === "" ? "no issue key" : "an issue key"}.`,
      };
  }
  const split = lines.reduce((sum, { ms }) => sum + ms, 0);
  if (lines.length === 0 || split > openMs) return [{ kind: "unknown", ms: openMs }];
  const left = openMs - split;
  if (left > 0) lines.push({ kind: left === 1 && last ? "other" : "unknown", ms: left });
  return lines;
}

type Share = {
  name: string;
  num: (hour: IssueSessionHour) => number;
  den: (hour: IssueSessionHour) => number;
};

/**
 * Each part, role and issue measure's contributions over the given session hours: each issue's
 * numerator and denominator add, for each session hour, the hour's numerator and denominator times
 * the issue's weight there, its milliseconds over the hour's open milliseconds. The issues are
 * those with weight, in sorted order. Every measure is unavailable when the hours hold UNKNOWN time
 * and no issue's time.
 */
export function issueSamples(
  sessionHours: readonly IssueSessionHour[],
  roles: readonly string[]
): { samples: Record<string, IssueContribution[]> } | { reason: string } {
  // The study's sums run hour by hour, its sessions in order inside each hour; a float sum in
  // another order can differ in its last bit.
  const ordered = sessionHours
    .filter(({ openMs }) => openMs > 0)
    .sort(
      (a, b) =>
        a.hour - b.hour ||
        (a.host < b.host ? -1 : a.host > b.host ? 1 : 0) ||
        (a.sessionId < b.sessionId ? -1 : a.sessionId > b.sessionId ? 1 : 0)
    );
  let issueMs = 0;
  let unknownMs = 0;
  const weights: [string, number][][] = [];
  for (const sessionHour of ordered) {
    const lines = issueLines(sessionHour);
    if ("reason" in lines) return lines;
    const own: [string, number][] = [];
    for (const line of lines) {
      if (line.kind === "unknown") unknownMs += line.ms;
      if (line.kind !== "issue") continue;
      issueMs += line.ms;
      if (line.ms <= 0) continue;
      const weight = own.find(([key]) => key === line.key);
      if (weight === undefined) own.push([line.key, line.ms / sessionHour.openMs]);
      else weight[1] += line.ms / sessionHour.openMs;
    }
    weights.push(own);
  }
  if (issueMs === 0 && unknownMs > 0)
    return { reason: "Issue mapping is unavailable for this experiment." };
  const keys = [...new Set(weights.flat().flatMap(([key, x]) => (x > 0 ? [key] : [])))].sort();
  const index = new Map(keys.map((key, i) => [key, i]));
  const shares: Share[] = [
    ...sessionHourParts.map(
      (part): Share => ({
        name: `part_share:${part}`,
        num: (hour) => hour.parts[part],
        den: (hour) => hour.openMs,
      })
    ),
    ...roles.map(
      (role): Share => ({
        name: `role_share:${role}`,
        num: (hour) => (hour.role === role ? hour.parts.work : 0),
        den: (hour) => hour.parts.work,
      })
    ),
  ];
  const sums = shares.map((share) => ({
    share,
    N: new Float64Array(keys.length),
    D: new Float64Array(keys.length),
  }));
  ordered.forEach((sessionHour, row) => {
    for (const [key, x] of weights[row] ?? []) {
      const i = index.get(key);
      if (i === undefined || !(x > 0)) continue;
      for (const { share, N, D } of sums) {
        N[i] = (N[i] ?? 0) + x * share.num(sessionHour);
        D[i] = (D[i] ?? 0) + x * share.den(sessionHour);
      }
    }
  });
  return {
    samples: Object.fromEntries(
      sums.map(({ share, N, D }) => [
        share.name,
        Array.from(N, (numerator, i): IssueContribution => ({ numerator, denominator: D[i] ?? 0 })),
      ])
    ),
  };
}

/**
 * The issue contributions of a role or tool class that a selection does not list, when the other
 * selection does. The study's roles and classes were the union over its populations, so a role or
 * class that one population lacked had no time in any of its hours: each issue's numerator is 0,
 * over the denominator that every role (each issue's work, the work part's numerators) or every
 * class (each issue's open time, the work part's denominators) has there. A class is not known to
 * be absent while the tool work by class is not known, so it keeps `toolsUnknown`; the work part's
 * reason, when it has one, is each such share's. Any other measure, or no samples, has no fill.
 */
export function absentShareSample(
  issues: IssueSamples | undefined,
  name: string,
  toolsUnknown: string | null
): IssueSample | undefined {
  const role = name.startsWith("role_share:");
  if (issues === undefined || !(role || name.startsWith("tool_share:"))) return undefined;
  if (!role && toolsUnknown !== null) return { reason: toolsUnknown };
  const work = issues["part_share:work"];
  if (work === undefined || "reason" in work) return work;
  return work.map(({ numerator, denominator }) => ({
    numerator: 0,
    denominator: role ? numerator : denominator,
  }));
}
