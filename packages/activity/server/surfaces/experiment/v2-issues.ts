import type { Database } from "bun:sqlite";
import { type TimeParts, timePartOf } from "../../../shared/timeline";
import {
  type IssueSessionHour,
  issueSamples,
  type SessionHourPart,
  type StoreIssueRow,
  sessionHourParts,
} from "../../compare/issue-samples";
import type { IssueSample, IssueSamples } from "../../compare/issues";
import { requiredParts } from "../../compare/method";
import { labelTiesCurrentSql } from "../../model/experiments";
import { sessionSpans } from "../../model/session-spans";
import { readWorkNs } from "../../model/work-sums";
import { iso } from "../../selection";
import { hourMs } from "./storage";
import type { ItemFacts } from "./v2-item";

const partOf: Record<keyof TimeParts, SessionHourPart> = {
  work: "work",
  waiting: "waiting",
  stalled: "stalled",
  interrupted: "interrupted",
  outsideClassifier: "outside_classifier",
  residualGap: "residual_gap",
  unknown: "unknown",
};
const noWork: Readonly<Record<SessionHourPart, number>> = {
  work: 0,
  waiting: 0,
  stalled: 0,
  interrupted: 0,
  outside_classifier: 0,
  residual_gap: 0,
  unknown: 0,
};

type PeriodRow = {
  host: string;
  sessionId: string;
  role: string;
  fromAt: number;
  toAt: number | null;
  spanFrom: number | null;
  spanTo: number | null;
  readFrom: number | null;
  readTo: number | null;
};

type SplitRow = {
  host: string;
  sessionId: string;
  hour: number;
  issueKey: string | null;
  attribution: string;
  issueCount: number;
  ms: number;
};

/**
 * Whose issues a selection's samples take. A label's are the label's own issues (API design,
 * "Membership and role, at the API boundary": "The experiment's issues are the project's issues
 * with its label"), each a tie the read model keeps under the label's key. The top-level ID's are
 * those of the project the item reader takes merges and grades from, while the data set shows it.
 */
export type IssueScope =
  | { kind: "label"; member: string }
  | { kind: "project"; project: string | undefined };

const hourKey = (host: string, sessionId: string, hour: number) =>
  `${host}\u0000${sessionId}\u0000${hour}`;

/** The population that the item read left on this connection, inside the window `$from`, `$to`. */
const population =
  "SELECT * FROM temp.experiment_read_sessions WHERE from_at < $to AND to_at > $from";

/**
 * The session hours of the item's whole-hour window, each with its open time, its time split, its
 * role and its rows of the store's session split, or why they are not known. The sessions, their
 * periods and roles are those the item read just put in `temp.experiment_read_sessions`, and the
 * open time and work are those it counts, hour by hour, so the item read runs this inside its own
 * read of `generation`. The key of a row whose issue is not one of `scope`'s issues never leaves
 * SQLite, so no answer can name it. Three statements, besides the spans' stamp check.
 */
function readSessionHours(
  db: Database,
  generation: string,
  { from, to }: { from: number; to: number },
  scope: { sql: string; key: string }
): { hours: IssueSessionHour[] } | { reason: string } {
  const bindings = { from, to };
  const periods = db
    .query<PeriodRow, typeof bindings>(
      `SELECT e.host, e.session_id AS sessionId, e.role, e.from_at AS fromAt, e.to_at AS toAt,
         s.from_at AS spanFrom, s.to_at AS spanTo, r.read_from AS readFrom, r.read_to AS readTo
       FROM (${population}) e LEFT JOIN ${sessionSpans(db, generation)} s USING (host, session_id)
       LEFT JOIN experiment_issue_time_sessions r USING (host, session_id)
       ORDER BY e.host, e.session_id, e.from_at`
    )
    .all(bindings);
  const parts = new Map<string, Record<SessionHourPart, number>>();
  for (const { rowKey, state, classifier, ns } of readWorkNs(
    db,
    `WITH RECURSIVE window_hours (hour) AS (
       SELECT $from UNION ALL SELECT hour + ${hourMs} FROM window_hours WHERE hour + ${hourMs} < $to
     ), population AS (
       SELECT json_array(e.host, e.session_id, h.hour) AS rowKey, e.host, e.session_id,
         max(e.from_at, h.hour) AS from_at, min(coalesce(e.to_at, $to), h.hour + ${hourMs}) AS to_at
       FROM (${population}) e JOIN window_hours h
         ON e.from_at < h.hour + ${hourMs} AND coalesce(e.to_at, $to) > h.hour
     )`,
    bindings
  )) {
    const [host = "", sessionId = "", hour = 0] = JSON.parse(rowKey) as [string, string, number];
    const key = hourKey(host, sessionId, hour);
    const split = parts.get(key) ?? { ...noWork };
    split[partOf[timePartOf(state, classifier)]] += Number(ns) / 1_000_000;
    parts.set(key, split);
  }
  const rows = new Map<string, StoreIssueRow[]>();
  const scoped = { ...bindings, scope: scope.key };
  for (const row of db
    .query<SplitRow, typeof scoped>(
      `SELECT t.host, t.session_id AS sessionId, t.hour,
         CASE WHEN t.issue_key = '' OR t.issue_key IN (${scope.sql}) THEN t.issue_key END AS issueKey,
         t.attribution, json_array_length(t.issues) AS issueCount, t.ms
       FROM experiment_issue_time t
       WHERE (t.host, t.session_id) IN (SELECT host, session_id FROM (${population}))
         AND t.hour >= $from AND t.hour < $to
       ORDER BY t.host, t.session_id, t.hour, t.issue_key, t.attribution, t.issues`
    )
    .all(scoped)) {
    const key = hourKey(row.host, row.sessionId, row.hour);
    const list = rows.get(key) ?? [];
    list.push({
      issueKey: row.issueKey,
      attribution: row.attribution,
      issueCount: row.issueCount,
      ms: row.ms,
    });
    rows.set(key, list);
  }

  const bySession = new Map<string, PeriodRow[]>();
  for (const period of periods) {
    const key = `${period.host}\u0000${period.sessionId}`;
    const list = bySession.get(key) ?? [];
    list.push(period);
    bySession.set(key, list);
  }
  const hours: IssueSessionHour[] = [];
  let unread: number | null = null;
  for (const sessionPeriods of bySession.values()) {
    const [first] = sessionPeriods;
    if (first?.spanFrom == null || first.spanTo === null) continue;
    const { host, sessionId, role, spanFrom, spanTo, readFrom, readTo } = first;
    const open = new Map<number, number>();
    let end = spanFrom;
    // The item's open time adds each belonging period's part of the span; so does each hour's.
    for (const { fromAt, toAt } of sessionPeriods) {
      const lo = Math.max(spanFrom, fromAt);
      const hi = Math.min(spanTo, toAt ?? spanTo);
      end = Math.max(end, hi);
      for (
        let hour = Math.max(Math.floor(lo / hourMs) * hourMs, from);
        hour < Math.min(hi, to);
        hour += hourMs
      )
        open.set(hour, (open.get(hour) ?? 0) + Math.min(hi, hour + hourMs) - Math.max(lo, hour));
    }
    for (const [hour, openMs] of open) {
      if (readFrom === null || readTo === null || hour < readFrom || hour + hourMs > readTo) {
        unread = Math.min(unread ?? hour, hour);
        continue;
      }
      const key = hourKey(host, sessionId, hour);
      hours.push({
        host,
        sessionId,
        hour,
        role,
        openMs,
        parts: parts.get(key) ?? noWork,
        last: hour === Math.floor((end - 1) / hourMs) * hourMs,
        rows: rows.get(key) ?? [],
      });
    }
  }
  if (unread !== null)
    return { reason: `the session split of the hour from ${iso(unread)} is not read yet` };
  return { hours };
}

/**
 * The statement that lists `scope`'s issue keys, with its one binding, or why the selection has no
 * issues to take. A reason names no project: the caller did not select the configured one.
 */
function issuesOf(
  db: Database,
  scope: IssueScope
): { sql: string; key: string } | { reason: string } {
  if (scope.kind === "label") {
    // Ties of an older data set can miss a labelled issue, whose time would then weigh nothing.
    const current = db
      .query<{ current: number }, []>(`SELECT ${labelTiesCurrentSql} AS current`)
      .get();
    if (current?.current !== 1)
      return { reason: "the label's issue ties are not of this data set yet" };
    return {
      sql: "SELECT issue_key FROM experiment_label_ties WHERE experiment_id = $scope",
      key: scope.member,
    };
  }
  if (scope.project === undefined)
    return { reason: "no project is set whose issues this experiment's samples take" };
  // An empty list is a source not read yet, never a project with no issues: each visible project
  // names one of its issues.
  const lists = db
    .query<{ listed: number; shown: number; read: number }, [string]>(
      `SELECT EXISTS (SELECT 1 FROM visible_projects) AS listed,
         EXISTS (SELECT 1 FROM visible_projects WHERE project = ?1) AS shown,
         EXISTS (SELECT 1 FROM issues WHERE project = ?1) AS read`
    )
    .get(scope.project);
  if (lists?.listed !== 1)
    return { reason: "the data set lists no visible project yet, so no issue is known" };
  if (lists.shown !== 1)
    return {
      reason: "the data set does not show the project whose issues this experiment's samples take",
    };
  if (lists.read !== 1)
    return { reason: "the issues of the project this experiment's samples take are not read yet" };
  return { sql: "SELECT issue_key FROM issues WHERE project = $scope", key: scope.project };
}

// The store's split gives each moment of a session to an issue by a Legion stage visit or a claim
// (`events.session_issue_time`), so a visit it has not loaded moves time from one issue to another
// or to none. Until its stage visits lane shows them complete through the window's end
// (`sources/index.ts`, `stage_visits`), no issue weight is sent, not even as 0.
const visitsUnready =
  "the store does not yet show whether its records of Legion's stage visits are complete, and a missing visit would move a session's time from one issue to another";

/**
 * The whole window's issue contributions for each measure that the comparison judges, by the
 * calibration's rule (`issueSamples`), from `scope`'s issues alone. A measure whose number the item
 * read gives with a reason keeps that reason; a measure the session hours cannot split by issue
 * names what is missing. The item read calls this inside its own read of `generation`, after it
 * built its population.
 */
export function itemIssueSamples(
  db: Database,
  generation: string,
  item: ItemFacts,
  scope: IssueScope
): IssueSamples {
  const samples: Record<string, IssueSample> = {};
  if ("reason" in item.read) {
    for (const part of requiredParts) samples[`part_share:${part}`] = { reason: item.read.reason };
    return samples;
  }
  const { total, roles } = item.read;
  const partReasons = new Map<string, string>(
    total.parts_unknown.map(({ part, reason }) => [part, reason])
  );
  const toolReason =
    total.tools_work_unknown ??
    total.tools_unknown ??
    "the session hours give no tool work by class to split by issue";
  for (const { class: name } of total.tools) samples[`tool_share:${name}`] = { reason: toolReason };
  for (const part of requiredParts)
    samples[`part_share:${part}`] = {
      reason: partReasons.get(part) ?? `the session hours give no ${part} time to split by issue`,
    };
  const hourNs = BigInt(hourMs) * 1_000_000n;
  const issues = issuesOf(db, scope);
  const read =
    item.window.fromNs % hourNs !== 0n || item.window.toNs % hourNs !== 0n
      ? {
          reason:
            "the session split is kept by UTC hour, and this window does not start and end on one",
        }
      : "reason" in issues
        ? issues
        : readSessionHours(db, generation, item.window, issues);
  const result =
    "reason" in read
      ? read
      : issueSamples(
          read.hours,
          roles.map(({ role }) => role)
        );
  const names = [
    ...sessionHourParts.map((part) => `part_share:${part}`),
    ...roles.map(({ role }) => `role_share:${role}`),
  ];
  const visitsReady =
    db
      .query<{ ready: number }, [number]>(
        `SELECT EXISTS (SELECT 1 FROM coverage
           WHERE source = 'stage_visits' AND host IS NULL AND complete_through >= ?1) AS ready`
      )
      .get(Number((item.window.toNs + 999_999n) / 1_000_000n))?.ready === 1;
  for (const name of names) {
    // A role's share divides by the work, so the work's reason is each role's.
    const part = name.startsWith("role_share:") ? "work" : name.slice("part_share:".length);
    const reason =
      partReasons.get(part) ??
      ("reason" in result ? result.reason : visitsReady ? undefined : visitsUnready);
    const contributions = "reason" in result ? undefined : result.samples[name];
    samples[name] =
      reason !== undefined
        ? { reason }
        : (contributions ?? {
            reason: "the calibration's rule gave no contributions for this measure",
          });
  }
  return samples;
}
