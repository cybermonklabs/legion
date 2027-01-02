import type { Database } from "bun:sqlite";
import { canonicalCost, microDollars } from "../../../shared/canonical-cost";
import {
  type Coverage,
  experimentLabelKey,
  replicaStatusUnavailable,
  sessionsBeingAddedSource,
  spanMembershipSource,
} from "../../../shared/contract";
import { type TimeParts, workTimeParts } from "../../../shared/timeline";
import { HttpError } from "../../http";
import {
  readSessionCutCoverages,
  type SurfacePreparation,
  sessionRowsDetail,
  surfacePreparation,
  unknownSessionsSource,
} from "../../model";
import { experimentRefusals } from "../../model/experiment-refusals";
import { labelTiesCurrentSql } from "../../model/experiments";
import { belongingPeriods, labelSharedPeriods, sessionSpans } from "../../model/session-spans";
import {
  readWork,
  readWorkNs,
  transcriptCoverage,
  verifiedWorkCoverage,
  type Work,
  type WorkNs,
  workCutoffSql,
  workIncomplete,
  workRecoveryUnavailable,
  workSumsCurrentSql,
} from "../../model/work-sums";
import {
  type Bindings,
  experimentScopeSql,
  idleHostMs,
  iso,
  keptRead,
  readHostCoverage,
  surfaceSource,
  windowedExperimentMembers,
  workNotMeasuredKnownSql,
  workNotMeasuredSql,
} from "../../selection";
import { openLoadReason } from "../../sources/store";
import { costRowsSql, type Scope, toolRowsSql } from "./call-window";
import {
  type Experiment,
  type ExperimentList,
  toolCostCoverageSource,
  toolDayCutLimit,
  toolDaySource,
} from "./contract";
import { readGraded } from "./graded";
import { readMerges, time } from "./merges";
import {
  idleModelCostSql,
  messagesInWindowSql,
  messagesUnprovenSql,
  proofTablesPresent,
} from "./message-presence";
import { readExperimentRecord } from "./record";
import { experimentSurface, hourMs, readToolWindow, timedCallsThrough } from "./storage";
import type { ExperimentRead } from "./window";

/** The Experiment surface's settings, each from its own variable; an empty variable is unset. */
export interface ExperimentConfiguration {
  /**
   * The Dispatch project key that the scoped merge facts and grade reads are asked for, for a
   * selection of experiment IDs, `ACTIVITY_EXPERIMENT_PROJECT`. A project's label is read for its
   * own project instead, whatever this holds.
   */
  project: string | undefined;
}

const topSessions = 8;
const topClasses = 3;

function rounded(parts: TimeParts | null): TimeParts | null {
  if (parts === null) return null;
  return Object.fromEntries(
    Object.entries(parts).map(([part, ms]) => [part, Math.round(ms)])
  ) as TimeParts;
}

/**
 * Whether the calls read covers the window. It can hold only part of the window or miss calls
 * for some hosts. A saved hourly read cannot answer a window that needs timed edge rows.
 */
export type CostedHours =
  | { state: "notRead"; hosts: readonly string[]; needsTimes?: true }
  | { state: "partial"; from: number; through: number }
  | { state: "costed" };

/**
 * The costed hours of the window [from, to) by the calls' preparation, given the hosts of the
 * window's sessions that `experiment_read_hosts` does not hold (see `CostedHours`).
 */
export function costedHours(
  from: number,
  to: number,
  preparation: SurfacePreparation | null,
  unreadHosts: readonly string[],
  timedThrough: number | null = null,
  needsTimes = from % hourMs !== 0 || to % hourMs !== 0
): CostedHours {
  const observed = keptRead(preparation);
  if (preparation === null || observed === null) return { state: "notRead", hosts: [] };
  if (unreadHosts.length > 0) return { state: "notRead", hosts: unreadHosts };
  if (timedThrough === null && needsTimes) return { state: "notRead", hosts: [], needsTimes: true };
  const completeFrom = preparation.completeFrom ?? from;
  const coveredFrom =
    timedThrough === null ? Math.ceil(completeFrom / hourMs) * hourMs : completeFrom;
  const start = Math.max(from, coveredFrom);
  const through = Math.min(to, timedThrough ?? observed);
  if (start <= from && through >= to) return { state: "costed" };
  return start < through
    ? { state: "partial", from: start, through }
    : { state: "notRead", hosts: [] };
}

const hostList = new Intl.ListFormat("en", { type: "conjunction" });
const missingHosts = (hosts: readonly string[]) =>
  hosts.length === 1
    ? `a host whose calls were not read: ${hosts[0]}`
    : `hosts whose calls were not read: ${hostList.format(hosts)}`;
const sessionCount = (sessions: number) =>
  sessions === 1 ? "1 session" : `${sessions.toLocaleString("en-US")} sessions`;
const unpricedText = (calls: number) =>
  `unpriced calls (${calls === 1 ? "1 model call" : `${calls.toLocaleString("en-US")} model calls`} with no price)`;
const uncostedText = (sessions: number) =>
  `sessions with tool calls and no model call (${sessionCount(sessions)})`;
const unrecordedText = (sessions: number) =>
  `sessions with no model or tool call in the window and no complete transcript read proving they were idle (${sessionCount(sessions)})`;
const messagesWithoutCallsText = (sessions: number) =>
  `sessions with messages and no model or tool call in the window (${sessionCount(sessions)})`;
const unprovenText = (sessions: number) =>
  `sessions whose messages at the cut the transcript store did not prove (${sessionCount(sessions)})`;
const shortWorkText = (sessions: number) =>
  `work certification does not cover all the time ${sessionCount(sessions)} may have been active in the window`;
const shortCoverageText = (sessions: number) => {
  const text = shortWorkText(sessions);
  return `${text.charAt(0).toUpperCase()}${text.slice(1)}.`;
};

export type WorkGap = "short" | "recovery" | "transcript";
type WorkGaps = Record<WorkGap, number>;
const noWorkGaps = (): WorkGaps => ({ short: 0, recovery: 0, transcript: 0 });

/**
 * The incomplete work of the selected sessions, with each cause kept as a separate row. The work
 * read takes a session's hours only through its certification, and the census lists a session
 * whose work is not measured; a member that has neither may hold work no read took, so its work
 * is unknown, as a short certification's is.
 */
export function readWorkGaps(db: Database, members: string, bindings: Bindings) {
  return db
    .query<{ role: string; host: string; sessionId: string; gap: WorkGap }, Bindings>(
      `WITH members AS MATERIALIZED (${members}), ${verifiedWorkCoverage}, ${transcriptCoverage}
       SELECT role, host, sessionId, gap FROM (
         SELECT s.role, s.host, s.session_id AS sessionId,
           CASE
             WHEN coalesce(w.recovery_unavailable, ${workRecoveryUnavailable("s")}) THEN 'recovery'
             WHEN w.host IS NOT NULL AND (${workIncomplete}) THEN 'short'
             WHEN w.host IS NULL AND ${workSumsCurrentSql} AND NOT ${workNotMeasuredSql("s")}
               THEN 'short'
           END AS gap
         FROM members s LEFT JOIN verified_work_coverage w USING (host, session_id)
       ) WHERE gap IS NOT NULL
       UNION
       SELECT s.role, s.host, s.session_id AS sessionId, 'transcript' AS gap
       FROM members s LEFT JOIN transcript_coverage t USING (host)
       WHERE t.transcript_through IS NULL
       ORDER BY gap, role, host, sessionId`
    )
    .all(bindings);
}

function workGapText(gaps: WorkGaps | undefined): string | null {
  if (gaps === undefined) return null;
  const { short, recovery, transcript } = gaps;
  const causes = [
    ...(short > 0 ? [shortWorkText(short)] : []),
    ...(recovery > 0 ? [`the work recovery read failed for ${sessionCount(recovery)}`] : []),
    ...(transcript > 0
      ? [`no confirmed host transcript cutoff for ${sessionCount(transcript)}`]
      : []),
  ];
  return causes.length === 0 ? null : hostList.format(causes);
}

function workSessionGapText(gap: WorkGap): string {
  switch (gap) {
    case "short":
      return "work certification does not cover all the time this session may have been active in the window";
    case "recovery":
      return "the work recovery read failed for this session";
    case "transcript":
      return "this session's host has no confirmed transcript cutoff";
  }
}

/**
 * Why a session's work is unknown, in the reader's words: the one wording of each gap, for a
 * session of a role's top and for one the top leaves out.
 */
export function sessionWorkReason(gaps: Iterable<WorkGap>): string {
  return hostList.format([...gaps].map(workSessionGapText));
}

export type CallGap = {
  unpriced: number;
  uncosted: number;
  negative: number;
  unrecorded: number;
  messagesWithoutCalls: number;
  unproven: number;
};
const noGap = (): CallGap => ({
  unpriced: 0,
  uncosted: 0,
  negative: 0,
  unrecorded: 0,
  messagesWithoutCalls: 0,
  unproven: 0,
});

/**
 * The cause for a member left without a model call by the call search. `unproven` holds the cut
 * guard's words when the message read asked for the member's messages and could not prove them:
 * the member then has no message answer, neither idle nor with messages.
 */
export function callGapKind({
  tools,
  idle,
  messages,
  unproven = null,
}: {
  tools: number;
  idle: number;
  messages: number;
  unproven?: string | null;
}): "uncosted" | "unproven" | "messagesWithoutCalls" | "unrecorded" | null {
  if (tools) return "uncosted";
  if (unproven !== null) return "unproven";
  if (idle) return null;
  return messages ? "messagesWithoutCalls" : "unrecorded";
}

/**
 * The cause for each selected session missing a required model call. With `periods` (`host,
 * session_id, from_at, to_at`), each session's calls are read only inside its periods, and a
 * period with tool calls and no model call in it or the hour before leaves the session uncosted.
 */
export function* readMissingCallGaps(
  db: Database,
  ids: string,
  bindings: Bindings,
  periods?: string
) {
  const own: Scope = periods === undefined ? { member: "i" } : { member: "i", periods: true };
  const checks = `EXISTS (${toolRowsSql(own)}) AS tools,
    EXISTS (${costRowsSql("$costFrom", own)}) AS modelBefore,
    EXISTS (${costRowsSql("$from", own)}) AS model`;
  const calls =
    periods === undefined
      ? `SELECT i.host, i.session_id, i.role, ${checks} FROM ids i`
      : `SELECT d.host, d.session_id, d.role, max(c.tools) AS tools,
           NOT max(c.tools AND NOT c.modelBefore) AS modelBefore, max(c.model) AS model
         FROM ids d JOIN (SELECT i.host, i.session_id, ${checks} FROM (${periods}) i) c
           USING (host, session_id)
         GROUP BY d.host, d.session_id`;
  const proofs = proofTablesPresent(db);
  // A tool call can follow its model turn across the window edge. Look one hour back for it.
  // When both call records are absent, only complete message evidence of inactivity proves $0.
  for (const { host, sessionId, role, ...facts } of db
    .query<
      {
        host: string;
        sessionId: string;
        role: string;
        tools: number;
        idle: number;
        messages: number;
        unproven: string | null;
      },
      Bindings
    >(
      `${ids}, calls AS MATERIALIZED (${calls})
       SELECT i.host, i.session_id AS sessionId, i.role, i.tools,
         CASE WHEN NOT i.tools THEN ${idleModelCostSql(db, "i", proofs)} ELSE 0 END AS idle,
         CASE WHEN NOT i.tools THEN ${messagesInWindowSql(db, "i", proofs)} ELSE 0 END AS messages,
         CASE WHEN NOT i.tools THEN ${messagesUnprovenSql(db, "i", proofs)} END AS unproven
       FROM calls i
       WHERE (i.tools AND NOT i.modelBefore) OR (NOT i.tools AND NOT i.model)`
    )
    .all({ fromTrimNs: 0, toTrimNs: 0, ...bindings })) {
    const gap = callGapKind(facts);
    if (gap === "unproven" && facts.unproven !== null)
      yield { host, sessionId, role, gap, words: facts.unproven };
    else if (gap !== null) yield { host, sessionId, role, gap };
  }
}

/**
 * The reader's words for a cost left unknown by `gap`. The cut guard's words for the unproven
 * sessions (`guardWords`) pass through verbatim after them; for one session they are its only
 * words, since an unproven session has no model call to price.
 */
function costGap(
  { unpriced, uncosted, negative, unrecorded, messagesWithoutCalls, unproven }: CallGap,
  scope: "window" | "role" | "session" | "others",
  guardWords: Iterable<string> = []
): string | null {
  const session = scope === "session";
  const causes = [
    ...(negative > 0 ? ["a negative model cost in the source"] : []),
    ...(unpriced > 0 ? [unpricedText(unpriced)] : []),
    ...(uncosted > 0
      ? [
          session
            ? "tool calls and no model call in the window or the hour before"
            : uncostedText(uncosted),
        ]
      : []),
    ...(unrecorded > 0
      ? [
          session
            ? "no model or tool call in the window and no complete transcript read proving it was idle"
            : unrecordedText(unrecorded),
        ]
      : []),
    ...(messagesWithoutCalls > 0
      ? [
          session
            ? "messages and no model or tool call in the window"
            : messagesWithoutCallsText(messagesWithoutCalls),
        ]
      : []),
    ...(unproven > 0 && !session ? [unprovenText(unproven)] : []),
  ];
  const words = [...new Set(guardWords)].join(" ");
  if (causes.length === 0) return words === "" ? null : words;
  const text = hostList.format(causes);
  const reason =
    scope === "window"
      ? `The window has ${text}, so the model cost is unknown.`
      : scope === "others"
        ? `the other sessions have ${text}`
        : `this ${scope} has ${text}`;
  if (words === "") return reason;
  return scope === "window" ? `${reason} ${words}` : `${reason}. ${words}`;
}

/**
 * Why a session's cost is unknown, in the reader's words, or null when it has no gap: the one
 * wording of each gap, for a session of a role's top and for one the top leaves out. `guardWords`
 * are the cut guard's words for an unproven session.
 */
export function sessionCostReason(
  gap: Partial<CallGap>,
  guardWords: Iterable<string> = []
): string | null {
  return costGap({ ...noGap(), ...gap }, "session", guardWords);
}

function callCoverage(costed: Extract<CostedHours, { state: "partial" }>, read?: ExperimentRead) {
  const exactFrom = read?.trims?.fromTrimNs && costed.from === read.from;
  const exactTo = read?.trims?.toTrimNs && costed.through === read.to;
  return {
    from: exactFrom ? read.receipt.window.from : iso(costed.from),
    through: exactTo ? read.receipt.window.to : iso(costed.through),
  };
}

function callsReadReason(
  costed: Exclude<CostedHours, { state: "costed" }>,
  read?: ExperimentRead,
  held?: ReadonlySet<string>
): string {
  if (costed.state === "partial") {
    const { from, through } = callCoverage(costed, read);
    const bound = (at: number, exact: string) =>
      at % 60_000 === 0 && exact === iso(at) ? time(at) : exact;
    return `Tool time and model cost are read only in part, from ${bound(costed.from, from)} to ${bound(costed.through, through)}, so they are not shown for this window.`;
  }
  if (costed.needsTimes)
    return "The saved calls read has only whole-hour totals. It needs a refresh to give tool time and model cost for this window.";
  const heldHosts = costed.hosts.filter((host) => held?.has(host));
  if (heldHosts.length > 0) {
    const other = costed.hosts.filter((host) => !held?.has(host));
    const missed = other.length > 0 ? ` The read also misses ${missingHosts(other)}.` : "";
    return `Tool time and model cost are unknown because ${openLoadReason} or a load started during the read on ${hostList.format(heldHosts)}.${missed}`;
  }
  return costed.hosts.length > 0
    ? `Tool time and model cost are not shown: they miss ${missingHosts(costed.hosts)}.`
    : "Tool time and model cost are not read yet for this window.";
}

/** A total that a figure for each proof divides: its value, or null and why. */
export type Total = { value: number; reason: null } | { value: null; reason: string };

type CostForProof = { micros: bigint; reason: null } | { micros: null; reason: string };

function shownCost(usd: number, reason: string | null): Total {
  if (reason !== null) return { value: null, reason };
  const cost = canonicalCost(usd);
  return cost.micros === null
    ? { value: null, reason: cost.reason }
    : { value: cost.displayed, reason: null };
}

/**
 * Agent work over the window and the model cost of the window, each divided by the delivered
 * proofs merged in the window, `delivered.proofs`. Round work down to a whole millisecond and the
 * cost to the nearest micro-dollar. An unknown or zero proof count takes precedence over a
 * missing total when explaining a null quotient.
 */
export function perProofOf(
  delivered: Experiment["delivered"],
  work: Total,
  cost: CostForProof
): Experiment["perProof"] {
  const { proofs } = delivered;
  if (proofs === null || proofs === 0) {
    const reason =
      proofs === null
        ? (delivered.reason ?? "the merges are unknown")
        : "no delivered proof in the window";
    return { workMs: null, workMsReason: reason, usd: null, usdReason: reason, proofs };
  }
  let usd: number | null = null;
  if (cost.micros !== null) {
    const divisor = BigInt(proofs);
    const rounded = (cost.micros + divisor / 2n) / divisor;
    usd = Number(rounded) / Number(microDollars);
  }
  return {
    workMs: work.value === null ? null : Math.floor(work.value / proofs),
    workMsReason: work.reason,
    usd,
    usdReason: cost.reason,
    proofs,
  };
}

/**
 * Each session of `rows` (`host, session_id`) with the worker role and issue of its ties to the
 * label `label` (SQL) that overlap the bound window. A label's sessions and roles are its own
 * issues' ties (API design, "Membership and role, at the API boundary"), so neither comes from a
 * tie of an issue without the label. A generation whose writer kept no label ties gives none.
 */
export function labelTieLegionSql(rows: string, label: string) {
  return `SELECT t.host, t.session_id, min(t.role) AS role, min(t.issue_key) AS issue_key
    FROM experiment_label_ties t
    WHERE t.experiment_id = ${label} AND (t.host, t.session_id) IN (SELECT host, session_id FROM ${rows})
      AND t.started_at < $to AND coalesce(t.ended_at, $to) > $from AND ${labelTiesCurrentSql}
    GROUP BY t.host, t.session_id`;
}

/**
 * Whether the label row `m` has a tie that overlaps the bound window. A generation whose writer
 * kept no label ties has only the row's own bounds.
 */
export function labelTieInWindowSql(m: string) {
  return `CASE WHEN ${labelTiesCurrentSql} THEN EXISTS (
      SELECT 1 FROM experiment_label_ties t
      WHERE (t.experiment_id, t.host, t.session_id) = (${m}.experiment_id, ${m}.host, ${m}.session_id)
        AND t.started_at < $to AND coalesce(t.ended_at, $to) > $from
    ) ELSE ${m}.started_at < $to AND coalesce(${m}.ended_at, $to) > $from END`;
}

/** Each other session's time that counts for the project, as the read's last others read left it. */
export const otherSessionPeriods =
  "SELECT host, session_id, from_at, to_at FROM temp.experiment_read_others WHERE NOT shared";

const readTableExists =
  "SELECT 1 AS found FROM sqlite_temp_schema WHERE type = 'table' AND name = ?";

/**
 * Makes `temp.<name>` hold the rows of `select` alone. The first read on a connection makes the
 * table from `select`; each later read empties it and fills it again. A DROP and a CREATE in each
 * read would change the connection's schema, and SQLite then prepares again every statement the
 * read runs after them, which took longer than the statements themselves.
 */
function fillReadTable(db: Database, name: string, select: string, bindings: Bindings) {
  if (db.query(readTableExists).get(name) === null) {
    db.query(`CREATE TEMP TABLE ${name} AS ${select}`).run(bindings);
    return;
  }
  db.run(`DELETE FROM temp.${name}`);
  db.query(`INSERT INTO temp.${name} ${select}`).run(bindings);
}

// TELEM's lost-time rules (C6 v3): an interval is credited to a project only when every issue
// competing for it is proved to be in that project, and the answer names nothing of the others.
const unattributedReason =
  "time the other sessions share with an issue that is not proved to be in this project is unattributed and not counted";

/**
 * The sessions outside the experiment (`Experiment["others"]`): the same hosts' sessions of the
 * project's other visible issues, counted once by host and session, without the selected members
 * (API design, "Membership and role, at the API boundary"). The hosts are those of the selected
 * sessions, with a label's ties whose hours are not published yet (the ties view: "It gets the
 * hosts from authorized experiment ties, including ties whose hours are still unpublished"). A
 * session's time counts only in pieces where each issue it is tied to is proved to be in the
 * project: a piece it shares with any other issue, whose project this model does not prove, is
 * unattributed, and only a generic reason says so. The pieces stay in
 * `temp.experiment_read_others`, with `shared` set on the unattributed ones, for the v2 seam's
 * exact tool read of the same read.
 */
function readOtherSessions(
  db: Database,
  read: ExperimentRead,
  {
    project,
    label,
    held,
  }: { project: string | undefined; label: string | null; held: ReadonlySet<string> }
): NonNullable<Experiment["others"]> {
  const window: Bindings = { from: read.from, to: read.to };
  if (label !== null) window.label = label;
  const selected = `SELECT host, session_id FROM temp.experiment_read_sessions
    WHERE from_at < $to AND to_at > $from${
      label === null
        ? ""
        : `
    UNION SELECT host, session_id FROM experiment_memberships m
    WHERE m.experiment_id = $label AND m.evidence = '["issue_label"]' AND ${labelTieInWindowSql("m")}`
    }`;
  const hosts = db
    .query<{ host: string }, Bindings>(`SELECT DISTINCT host FROM (${selected}) ORDER BY host`)
    .all(window)
    .map(({ host }) => host);
  if (db.query(readTableExists).get("experiment_read_others") !== null)
    db.run("DELETE FROM temp.experiment_read_others");
  if (project === undefined) {
    const reason =
      "ACTIVITY_EXPERIMENT_PROJECT names no project, so the sessions of the project's other issues are not known";
    return {
      hosts,
      sessions: null,
      sessionsReason: reason,
      usd: null,
      usdReason: reason,
      tools: [],
      toolsReason: reason,
    };
  }
  // An anti-join on `selected`, made once per statement, and not a row-value NOT IN: SQLite
  // answers each row a NOT IN misses by scanning its whole list.
  const notSelected =
    "NOT EXISTS (SELECT 1 FROM selected k WHERE k.host = m.host AND k.session_id = m.session_id)";
  const ties = belongingPeriods(
    db,
    read.receipt.generation,
    `SELECT * FROM memberships m WHERE m.host IN (SELECT value FROM json_each($hosts))
       AND ${notSelected}`,
    "issue"
  );
  // Each session's window is cut at every bound of its ties, so each piece has one set of ties.
  // `ties` is made once: each piece reads it twice.
  fillReadTable(
    db,
    "experiment_read_others",
    `WITH selected AS MATERIALIZED (${selected}),
     ties AS MATERIALIZED (
       SELECT host, session_id, max(from_at, $from) AS from_at, min(to_at, $to) AS to_at,
         issue_key IN (SELECT issue_key FROM issues WHERE project = $project) AS proved
       FROM (${ties}) WHERE from_at < $to AND to_at > $from
     ), bounds AS (
       SELECT host, session_id, from_at AS at FROM ties
       UNION SELECT host, session_id, to_at FROM ties
     ), pieces AS (
       SELECT host, session_id, at AS from_at,
         lead(at) OVER (PARTITION BY host, session_id ORDER BY at) AS to_at
       FROM bounds
     )
     SELECT p.host, p.session_id, p.from_at, p.to_at, EXISTS (
         SELECT 1 FROM ties t WHERE (t.host, t.session_id) = (p.host, p.session_id)
           AND NOT t.proved AND t.from_at < p.to_at AND t.to_at > p.from_at
       ) AS shared
     FROM pieces p
     WHERE p.to_at > p.from_at AND EXISTS (
       SELECT 1 FROM ties t WHERE (t.host, t.session_id) = (p.host, p.session_id)
         AND t.proved AND t.from_at <= p.from_at AND t.to_at >= p.to_at
     )`,
    { ...window, hosts: JSON.stringify(hosts), project }
  );
  // A session tied to one of the project's other issues is a project session, so it counts even
  // when all its time in the window is shared, as a label's session does (INFRA-7181's ruling);
  // only its time, cost and tools leave the shared pieces out. A tie of the window counts even
  // when it gives no period in the window (API design: "A returned tie counts as a session even
  // when `periods` is empty"), such as a tie whose session has no observed span.
  const counted = db
    .query<{ sessions: number; shared: number }, Bindings>(
      `WITH selected AS MATERIALIZED (${selected}) SELECT (
           SELECT count(*) FROM (
             SELECT host, session_id FROM temp.experiment_read_others
             UNION SELECT m.host, m.session_id FROM memberships m
             WHERE m.host IN (SELECT value FROM json_each($hosts)) AND ${notSelected}
               AND m.issue_key IN (SELECT issue_key FROM issues WHERE project = $project)
               AND m.started_at < $to AND coalesce(m.ended_at, $to) > $from
           )
         ) AS sessions,
         coalesce((SELECT max(shared) FROM temp.experiment_read_others), 0) AS shared`
    )
    .get({ ...window, hosts: JSON.stringify(hosts), project });
  const unattributed = counted?.shared ? unattributedReason : null;
  const sessions = { hosts, sessions: counted?.sessions ?? 0, sessionsReason: unattributed };
  const readHosts = new Set(
    db
      .query<{ host: string }, []>("SELECT host FROM experiment_read_hosts")
      .all()
      .map(({ host }) => host)
  );
  const unread = hosts.filter((host) => held.has(host) || !readHosts.has(host));
  if (unread.length > 0) {
    const reason = callsReadReason({ state: "notRead", hosts: unread }, read, held);
    return { ...sessions, usd: null, usdReason: reason, tools: [], toolsReason: reason };
  }
  const scope: Scope = { periods: otherSessionPeriods };
  const calls = {
    from: read.from,
    to: read.to,
    costFrom: read.from - hourMs,
    ...(read.trims ?? { fromTrimNs: 0, toTrimNs: 0 }),
  };
  const spent = db
    .query<{ usd: number; unpriced: number; negative: number; uncosted: number }, Bindings>(
      `WITH spent AS (${costRowsSql("$from", scope)})
       SELECT coalesce(sum(max(usd, 0)), 0) AS usd, coalesce(sum(unpriced), 0) AS unpriced,
         coalesce(sum(usd < 0), 0) AS negative,
         (SELECT count(DISTINCT u.host || char(0) || u.session_id) FROM (${otherSessionPeriods}) u
          WHERE EXISTS (${toolRowsSql({ member: "u", periods: true })})
            AND NOT EXISTS (${costRowsSql("$costFrom", { member: "u", periods: true })})) AS uncosted
       FROM spent`
    )
    .get(calls);
  const cost = shownCost(
    spent?.usd ?? 0,
    costGap(
      {
        ...noGap(),
        unpriced: spent?.unpriced ?? 0,
        uncosted: spent?.uncosted ?? 0,
        negative: spent?.negative ?? 0,
      },
      "others"
    )
  );
  return {
    ...sessions,
    usd: cost.value,
    usdReason: cost.reason ?? unattributed,
    tools: db
      .query<{ class: string; ms: number; calls: number }, Bindings>(
        `SELECT class, sum(ms) AS ms, sum(calls) AS calls FROM (${toolRowsSql(scope)})
         GROUP BY class ORDER BY ms DESC, class`
      )
      .all(calls),
    toolsReason: unattributed,
  };
}

/**
 * What one read gives each selected session, keyed by `host` and `session_id` joined by NUL: the
 * v2 seam (`readSessions`) takes these instead of reading the same sources again. Work and tool
 * time are exact nanoseconds, so only a window of whole milliseconds gives them. `tools` is null
 * when the read does not show tool time.
 */
export interface SessionReads {
  workCurrent: boolean;
  work: ReadonlyMap<string, readonly WorkNs[]>;
  workGaps: ReadonlyMap<string, ReadonlySet<WorkGap>>;
  tools: Map<string, { class: string; ns: bigint; starts: number }[]> | null;
  costs: Map<string, { usd: number; unpriced: number; negative: number }>;
  callGaps: Map<string, { gap: keyof CallGap; words?: string }>;
}

/**
 * The selected experiments' delivered proofs beside their agents' time. A session's role and
 * issue come from its Legion membership; a session with none keeps the role its transcript names.
 * `configuration` gives the project of the scoped merge facts read. The canonical cost carries
 * the amount used by the item and the exact micro-dollars available to server consumers.
 * `sessions: "prepared"` reads the population a caller built for a window holding this one,
 * instead of building it again: a comparison reads one selection over five windows.
 */
export function readExperimentWithCost(
  db: Database,
  read: ExperimentRead,
  configuration: ExperimentConfiguration,
  options: { sessions?: "prepared" } = {},
  verifiedTools?: ReadonlySet<string> | null
) {
  const { scope } = read.receipt;
  if (scope.kind !== "experiments" && scope.kind !== "label")
    throw new HttpError(
      400,
      "experiment_scope",
      "Select one or more experiments, or one project's experiment label."
    );
  // A label's merges and grades are its project's facts for the label's experiment ID, which
  // `experimentIdOf` takes from the label's key.
  const facts =
    scope.kind === "label"
      ? { experiments: [experimentLabelKey(scope.project, scope.label)], project: scope.project }
      : { experiments: scope.ids, project: configuration.project };
  const { members, bindings } = experimentScopeSql(
    db,
    read.receipt.generation,
    scope,
    read.from,
    read.to,
    { launched: true }
  );
  const trims = read.trims ?? { fromTrimNs: 0, toTrimNs: 0 };
  const callBindings = { ...bindings, ...trims };
  // The scoped sessions, each with its Legion role and issue, are built once into a temporary
  // table for every statement of this read; as a CTE, each statement derived them again (about
  // 90 ms each, ten times a read). `memberships` is keyed by issue, so one grouped pass over it
  // gives each session its role and issue. The table outlives this call so that the rest of the
  // read, the v2 seam's own session queries, reads the same population instead of deriving it a
  // second time; every read empties it first, so a read that failed midway leaves nothing behind.
  const legion =
    scope.kind === "label"
      ? labelTieLegionSql("scoped_experiment_members", "json_extract($experiments, '$[0]')")
      : `SELECT host, session_id, min(role) AS role, min(issue_key) AS issue_key FROM memberships
        WHERE (host, session_id) IN (SELECT host, session_id FROM scoped_experiment_members)
        GROUP BY host, session_id`;
  if (options.sessions !== "prepared") {
    fillReadTable(
      db,
      "experiment_read_sessions",
      `WITH ${members}, legion AS (${legion})
      SELECT e.host, e.session_id, e.from_at, e.to_at, e.title,
        coalesce(l.role, e.role, 'unknown') AS role, l.issue_key
      FROM scoped_experiment_members e LEFT JOIN legion l USING (host, session_id)`,
      bindings
    );
    // A label's session whose time in the window is all also tied to an issue not proved to be in
    // the project has no row above, and it still counts as a session (ruling A of INFRA-7181).
    fillReadTable(
      db,
      "experiment_read_shared",
      `WITH shared AS (
        SELECT * FROM (${labelSharedPeriods(
          db,
          read.receipt.generation,
          "SELECT * FROM experiment_memberships WHERE experiment_id IN (SELECT value FROM json_each($experiments))"
        )}) WHERE from_at < $to AND to_at > $from
      ), legion AS (${labelTieLegionSql("shared", "json_extract($experiments, '$[0]')")})
      SELECT s.host, s.session_id, s.from_at, s.to_at, coalesce(l.role, e.role, 'unknown') AS role,
        l.issue_key
      FROM shared s JOIN experiment_memberships e USING (experiment_id, host, session_id)
        LEFT JOIN legion l USING (host, session_id)`,
      bindings
    );
  }
  // Every statement reads the population through the window, so one table built for a wider
  // window serves a read of any window inside it. The table a single read builds holds exactly
  // these rows (`windowedExperimentMembers`), so the filter costs nothing and changes nothing.
  const scopedSessions = `SELECT * FROM temp.experiment_read_sessions
    WHERE from_at < $to AND to_at > $from`;
  const sessions = `WITH sessions AS (${scopedSessions})`;
  const counted = `${sessions}, counted AS (
      SELECT host, session_id, role FROM sessions
      UNION SELECT host, session_id, role FROM temp.experiment_read_shared
      WHERE from_at < $to AND to_at > $from
    )`;
  const counts = new Map(
    db
      .query<{ role: string; sessions: number }, Bindings>(
        `${counted} SELECT role, count(DISTINCT host || char(0) || session_id) AS sessions FROM counted GROUP BY role`
      )
      .all(bindings)
      .map(({ role, sessions: n }) => [role, n])
  );
  const totalSessions =
    db
      .query<{ n: number }, Bindings>(
        `${counted} SELECT count(DISTINCT host || char(0) || session_id) AS n FROM counted`
      )
      .get(bindings)?.n ?? 0;
  const unmeasuredKnown =
    db.query<{ known: number }, []>(`SELECT ${workNotMeasuredKnownSql} AS known`).get()?.known ===
    1;
  const unmeasured = db
    .query<{ role: string; host: string; sessionId: string }, Bindings>(
      `${counted} SELECT DISTINCT s.role, s.host, s.session_id AS sessionId
       FROM counted s WHERE ${workNotMeasuredSql("s")}`
    )
    .all(bindings);
  const unmeasuredByRole = new Map<string, number>();
  for (const { role } of unmeasured)
    unmeasuredByRole.set(role, (unmeasuredByRole.get(role) ?? 0) + 1);
  const periods = `SELECT host, session_id, from_at, to_at FROM temp.experiment_read_sessions
    WHERE from_at < $to AND to_at > $from`;
  const workGapRows = readWorkGaps(db, scopedSessions, bindings);
  const workGapsBySession = new Map<string, Set<WorkGap>>();
  const workGapsByRole = new Map<string, WorkGaps>();
  const totalWorkGaps = noWorkGaps();
  const shortByHost = new Map<string, number>();
  const heldHosts = new Set<string>();
  for (const { role, host, sessionId, gap } of workGapRows) {
    const roleWorkGaps = workGapsByRole.get(role) ?? noWorkGaps();
    roleWorkGaps[gap] += 1;
    workGapsByRole.set(role, roleWorkGaps);

    const key = `${host}\u0000${sessionId}`;
    const sessionGaps = workGapsBySession.get(key) ?? new Set<WorkGap>();
    if (sessionGaps.has(gap)) continue;
    sessionGaps.add(gap);
    workGapsBySession.set(key, sessionGaps);
    totalWorkGaps[gap] += 1;
    if (gap === "short") shortByHost.set(host, (shortByHost.get(host) ?? 0) + 1);
    if (gap === "transcript") heldHosts.add(host);
  }

  // One read of the work of each session, keyed by the session and its role and issue. A window of
  // whole milliseconds, trimmed or not, has exact nanoseconds: the v2 seam takes each session's
  // sums (`SessionReads`), and this reader's milliseconds divide each sum once, as `readWork`
  // does. A bound inside a millisecond has none, so that window keeps `readWork`.
  const exactNs = Number.isInteger(read.from) && Number.isInteger(read.to);
  const workBase = `${sessions}, population AS (
      SELECT json_array(role, host, session_id, issue_key, title) AS rowKey, host, session_id, from_at, to_at
      FROM sessions
    )`;
  const workOptions = { ...trims, oneSpan: true };
  const workNs = exactNs ? readWorkNs(db, workBase, bindings, workOptions) : null;
  const work: Work[] =
    workNs?.map(({ ns, ...key }) => ({ ...key, ms: Number(ns) / 1e6 })) ??
    readWork(db, workBase, bindings, workOptions);
  type Row = {
    role: string;
    host: string;
    sessionId: string;
    issueKey: string | null;
    title: string | null;
  };
  const workBySession = new Map<string, WorkNs[]>();
  const bySession = new Map<string, { row: Row; rows: typeof work }>();
  for (const [index, entry] of work.entries()) {
    let session = bySession.get(entry.rowKey);
    if (session) session.rows.push(entry);
    else {
      const [role, host, sessionId, issueKey, title] = JSON.parse(entry.rowKey) as [
        string,
        string,
        string,
        string | null,
        string | null,
      ];
      session = { row: { role, host, sessionId, issueKey, title }, rows: [entry] };
      bySession.set(entry.rowKey, session);
    }
    const total = workNs?.[index];
    if (total === undefined) continue;
    const own = `${session.row.host}\u0000${session.row.sessionId}`;
    const list = workBySession.get(own);
    if (list) list.push(total);
    else workBySession.set(own, [total]);
  }
  const ids = `${sessions}, ids AS (
      SELECT host, session_id, min(role) AS role FROM sessions GROUP BY host, session_id
    )`;
  // A label's session counts its calls only inside its periods; a launch's, over the window.
  const labelPeriods =
    scope.kind === "label"
      ? `SELECT DISTINCT host, session_id, from_at, to_at FROM temp.experiment_read_sessions
         WHERE from_at < $to AND to_at > $from`
      : undefined;
  const callScope: Scope = labelPeriods === undefined ? "ids" : { periods: labelPeriods };
  const cutoff = workCutoffSql(sessionSpans(db, read.receipt.generation), idleHostMs);
  const cutoffByHost = new Map<string, number>();
  const cutoffByRole = new Map<string, number>();
  let windowCutoff = read.to;
  for (const { role, host, through } of db
    .query<{ role: string; host: string; through: number | null }, Bindings>(
      `${ids}, ${transcriptCoverage}, ${cutoff.idleHosts}
       SELECT role, host, ${cutoff.activityThrough} AS through
       FROM (SELECT DISTINCT role, host FROM ids)
       LEFT JOIN transcript_coverage USING (host) LEFT JOIN idle_hosts i USING (host)
       GROUP BY role, host`
    )
    .all(bindings)) {
    if (through === null || through >= read.to) continue;
    cutoffByHost.set(host, through);
    cutoffByRole.set(role, Math.min(cutoffByRole.get(role) ?? read.to, through));
    windowCutoff = Math.min(windowCutoff, through);
  }
  const workByGeneration =
    db.query<{ current: number }, []>(`SELECT ${workSumsCurrentSql} AS current`).get()?.current ===
    1;
  const staleWork = workByGeneration
    ? null
    : "work sums are unavailable for this read model generation";

  const preparation = surfacePreparation(db, experimentSurface);
  const keptWindow = readToolWindow(db);
  const coveredPreparation =
    preparation !== null && preparation.observedAt !== null && keptWindow != null
      ? {
          ...preparation,
          observedAt: Math.min(preparation.observedAt, keptWindow.to),
          completeFrom: Math.max(keptWindow.from, preparation.completeFrom ?? read.from),
        }
      : preparation;
  const cutFrom = Math.max(read.from, coveredPreparation?.completeFrom ?? read.from);
  const observed = keptRead(coveredPreparation);
  const timedThrough = timedCallsThrough(db, preparation?.generation);
  const through = Math.min(
    read.to,
    keptWindow?.to ?? Infinity,
    keptWindow?.toolCut ?? Infinity,
    timedThrough ?? observed ?? -Infinity
  );
  const refusals = experimentRefusals(db, preparation);
  const openLoads = [...refusals.values()].flat().filter(({ status }) => status === "open_load");
  const legacyOpenLoad =
    (!refusals.has("core") && read.receipt.refreshError?.includes(openLoadReason)) ||
    (!refusals.has("foreground") && preparation?.reason?.includes(openLoadReason)) ||
    (!refusals.has("history") && preparation?.historyError?.includes(openLoadReason));
  const needsTimes =
    read.from % hourMs !== 0 ||
    read.to % hourMs !== 0 ||
    trims.fromTrimNs > 0 ||
    trims.toTrimNs > 0;
  const callThrough =
    timedThrough === null
      ? null
      : Math.min(timedThrough, keptWindow?.to ?? Infinity, keptWindow?.toolCut ?? Infinity);
  const coveredCalls = costedHours(
    read.from,
    read.to,
    coveredPreparation,
    [],
    callThrough,
    needsTimes
  );
  const unreadByRole = new Map<string, string[]>();
  const unread = new Set<string>();
  const unverified = new Set<string>();
  const held = new Set(
    db
      .query<{ host: string }, []>("SELECT host FROM experiment_held_call_hosts")
      .all()
      .map(({ host }) => host)
  );
  const selectedHosts = new Set<string>();
  for (const { role, host, kept } of db
    .query<{ role: string; host: string; kept: number }, Bindings>(
      `${ids} SELECT DISTINCT role, host,
       host IN (SELECT host FROM experiment_read_hosts) AS kept FROM ids ORDER BY role, host`
    )
    .all(bindings)) {
    selectedHosts.add(host);
    if (
      legacyOpenLoad ||
      (cutFrom < through &&
        openLoads.some(
          (refusal) => refusal.host === host && refusal.from < through && cutFrom < refusal.to
        ))
    )
      held.add(host);
    if (
      kept &&
      coveredCalls.state === "costed" &&
      verifiedTools !== undefined &&
      !verifiedTools?.has(host)
    )
      unverified.add(host);
    if (kept && !held.has(host) && !unverified.has(host)) continue;
    const hosts = unreadByRole.get(role) ?? [];
    hosts.push(host);
    unreadByRole.set(role, hosts);
    unread.add(host);
  }
  const unreadHosts = [...unread].sort();
  const historyHeld = (refusals.get("history") ?? []).some(
    ({ host, status, from, to }) =>
      selectedHosts.has(host) &&
      status === "open_load" &&
      from < Math.min(cutFrom, read.to) &&
      read.from < to
  );
  const unknownCount =
    totalSessions === 0 &&
    read.receipt.coverage.some(
      ({ source, state }) => source === unknownSessionsSource && state === "unknown"
    );
  const availableCalls = unknownCount ? { state: "notRead" as const, hosts: [] } : coveredCalls;
  const callsRead: CostedHours =
    verifiedTools === null && availableCalls.state === "costed"
      ? { state: "notRead", hosts: unreadHosts }
      : availableCalls;
  const toolProofMissing =
    availableCalls.state === "costed" && (verifiedTools === null || unverified.size > 0);
  const toolProofReason =
    "Tool time and model cost are unknown because the store could not verify the saved tool observation.";
  const costed: CostedHours =
    unreadHosts.length > 0 && observed !== null
      ? { state: "notRead", hosts: unreadHosts }
      : callsRead;
  const openToolLoad = unreadHosts.some((host) => held.has(host));
  const toolHoldDetail = openToolLoad
    ? callsReadReason({ state: "notRead", hosts: unreadHosts }, read, held)
    : historyHeld
      ? `Earlier tool time and model cost are waiting because ${openLoadReason}.`
      : null;
  // One read of the tool rows gives both sums: each role's classes for this reader, and each
  // session's classes in exact nanoseconds for the v2 seam (`SessionReads`).
  const toolRows =
    costed.state === "costed"
      ? db
          .query<
            {
              kind: 0 | 1;
              role: string;
              host: string;
              sessionId: string;
              class: string;
              ms: number;
              ns: string;
              calls: number;
            },
            Bindings
          >(
            `${ids}, rows AS MATERIALIZED (
               SELECT i.role, t.host, t.session_id, t.class, t.ms, t.ns, t.calls
               FROM ids i CROSS JOIN (${toolRowsSql(callScope)}) t USING (host, session_id)
             )
             SELECT 0 AS kind, role, NULL AS host, NULL AS sessionId, class, sum(ms) AS ms,
               NULL AS ns, sum(calls) AS calls
             FROM rows GROUP BY role, class
             UNION ALL
             SELECT 1, NULL, host, session_id, class, NULL, CAST(sum(ns) AS TEXT), sum(calls)
             FROM rows GROUP BY host, session_id, class
             ORDER BY kind, role, host, sessionId, class`
          )
          .all(callBindings)
      : null;
  const classRows = toolRows?.filter(({ kind }) => kind === 0) ?? [];
  let sessionTools: SessionReads["tools"] = null;
  if (toolRows !== null && exactNs) {
    sessionTools = new Map();
    for (const row of toolRows) {
      if (row.kind === 0) continue;
      const key = `${row.host}\u0000${row.sessionId}`;
      const tool = { class: row.class, ns: BigInt(row.ns), starts: row.calls };
      const list = sessionTools.get(key);
      if (list) list.push(tool);
      else sessionTools.set(key, [tool]);
    }
  }
  const costs = new Map<string, number>();
  // Each session contributes to one role. Round only after each scope's raw sum is known.
  const roleUsd = new Map<string, number>();
  const gaps = new Map<string, CallGap>();
  const roleGaps = new Map<string, CallGap>();
  const totalGap = noGap();
  const gapOf = (sums: Map<string, CallGap>, key: string) => {
    const sum = sums.get(key) ?? noGap();
    sums.set(key, sum);
    return sum;
  };
  const addGap = (host: string, sessionId: string, role: string, cause: keyof CallGap, n = 1) => {
    for (const sum of [totalGap, gapOf(roleGaps, role), gapOf(gaps, `${host}\u0000${sessionId}`)])
      sum[cause] += n;
  };
  // The cut guard's words for the unproven sessions of the window (""), of each role and of each
  // session, which pass through verbatim beside the reader's own words.
  const guardWords = new Map<string, Set<string>>();
  const wordsOf = (key: string) => guardWords.get(key) ?? [];
  const sessionCosts: SessionReads["costs"] = new Map();
  const callGaps: SessionReads["callGaps"] = new Map();
  if (callsRead.state === "costed") {
    for (const row of db
      .query<
        {
          host: string;
          sessionId: string;
          role: string;
          usd: number;
          unpriced: number;
          negative: number;
        },
        Bindings
      >(
        `${ids} SELECT i.host, i.session_id AS sessionId, i.role,
           sum(max(c.usd, 0)) AS usd, sum(c.unpriced) AS unpriced, sum(c.usd < 0) AS negative
         FROM ids i CROSS JOIN (${costRowsSql("$from", callScope)}) c USING (host, session_id)
         GROUP BY i.host, i.session_id, i.role`
      )
      .all(callBindings)) {
      costs.set(`${row.host}\u0000${row.sessionId}`, row.usd);
      sessionCosts.set(`${row.host}\u0000${row.sessionId}`, row);
      roleUsd.set(row.role, (roleUsd.get(row.role) ?? 0) + row.usd);
      if (row.unpriced > 0) addGap(row.host, row.sessionId, row.role, "unpriced", row.unpriced);
      if (row.negative > 0) addGap(row.host, row.sessionId, row.role, "negative", row.negative);
    }
    for (const { host, sessionId, role, gap, words } of readMissingCallGaps(
      db,
      ids,
      { ...callBindings, costFrom: read.from - hourMs },
      labelPeriods
    )) {
      addGap(host, sessionId, role, gap);
      callGaps.set(`${host}\u0000${sessionId}`, words === undefined ? { gap } : { gap, words });
      if (words !== undefined)
        for (const key of ["", `role\u0000${role}`, `session\u0000${host}\u0000${sessionId}`])
          guardWords.set(key, (guardWords.get(key) ?? new Set()).add(words));
    }
  }
  const globalRefusal =
    callsRead.state === "costed"
      ? null
      : verifiedTools === null && toolProofMissing
        ? toolProofReason
        : callsReadReason(callsRead, read);
  const sessionCost = (host: string, sessionId: string): Total => {
    const key = `${host}\u0000${sessionId}`;
    const gap = gaps.get(key);
    const reason =
      globalRefusal ??
      (unread.has(host)
        ? unverified.has(host) && !held.has(host)
          ? toolProofReason
          : callsReadReason({ state: "notRead", hosts: [host] }, read, held)
        : gap === undefined
          ? null
          : sessionCostReason(gap, wordsOf(`session\u0000${key}`)));
    return shownCost(costs.get(key) ?? 0, reason);
  };
  const roleCost = (role: string): Total => {
    const hosts = unreadByRole.get(role);
    const gap = roleGaps.get(role);
    const reason =
      globalRefusal ??
      (hosts !== undefined
        ? hosts.some((host) => unverified.has(host) && !held.has(host))
          ? toolProofReason
          : callsReadReason({ state: "notRead", hosts }, read, held)
        : gap === undefined
          ? null
          : costGap(gap, "role", wordsOf(`role\u0000${role}`)));
    return shownCost(roleUsd.get(role) ?? 0, reason);
  };

  type Listed = { measured: number; session: Experiment["roles"][number]["top"][number] };
  const roles = new Map<string, { rows: typeof work; top: Listed[] }>();
  const cutCoverages = readSessionCutCoverages(
    db,
    read.receipt.generation,
    [...bySession.values()].map(({ row }) => row)
  );
  for (const { row, rows } of bySession.values()) {
    const role = roles.get(row.role) ?? { rows: [], top: [] };
    role.rows.push(...rows);
    const parts = workTimeParts(rows);
    const cutCoverage = cutCoverages.get(`${row.host}\u0000${row.sessionId}`);
    const cost = sessionCost(row.host, row.sessionId);
    const sessionGaps = workGapsBySession.get(`${row.host}\u0000${row.sessionId}`);
    const workReason =
      sessionGaps === undefined ? (cutCoverage?.detail ?? null) : sessionWorkReason(sessionGaps);
    const through = cutoffByHost.get(row.host);
    role.top.push({
      measured: parts?.work ?? 0,
      session: {
        ...row,
        workMs: workReason === null ? Math.round(parts?.work ?? 0) : null,
        workMsReason: workReason,
        workMeasuredThrough: workReason === null && through !== undefined ? iso(through) : null,
        parts: workReason === null ? rounded(parts) : null,
        usd: cost.value,
        usdReason: cost.reason,
        tools: [],
      },
    });
    roles.set(row.role, role);
  }
  for (const role of counts.keys()) if (!roles.has(role)) roles.set(role, { rows: [], top: [] });

  const merges = readMerges(
    db,
    facts.experiments,
    read.from,
    read.to,
    read.receipt.generation,
    facts.project,
    read.from + Number(trims.fromTrimNs > 0)
  );

  const roleList = [...roles]
    .map(([role, { rows, top }]) => {
      const states: Record<string, number> = {};
      for (const { state, ms } of rows) states[state] = (states[state] ?? 0) + ms;
      for (const [state, ms] of Object.entries(states)) states[state] = Math.round(ms);
      const parts = workTimeParts(rows);
      const workReason = workGapText(workGapsByRole.get(role));
      const shown = workReason === null ? rounded(parts) : null;
      const through = cutoffByRole.get(role);
      const cost = roleCost(role);
      return {
        measured: parts?.work ?? 0,
        role: {
          role,
          sessions: counts.get(role) ?? 0,
          parts: shown,
          workMsReason:
            workReason ??
            (parts === null ? (staleWork ?? "no work of this role's sessions is recorded") : null),
          workMeasuredThrough: shown !== null && through !== undefined ? iso(through) : null,
          states: shown === null ? null : states,
          top: top
            .sort((a, b) => b.measured - a.measured)
            .slice(0, topSessions)
            .map(({ session }) => session),
          usd: cost.value,
          usdReason: cost.reason,
          unmeasured: unmeasuredKnown ? (unmeasuredByRole.get(role) ?? 0) : null,
        },
      };
    })
    .sort((a, b) => b.measured - a.measured || a.role.role.localeCompare(b.role.role))
    .map(({ role }) => role);

  // Read the listed sessions' own classes in one query for the hosts whose calls are read.
  const listed = roleList
    .flatMap((role) => role.top)
    .filter((session) => !unread.has(session.host));
  if (callsRead.state === "costed" && listed.length > 0) {
    const byListed = new Map<string, { class: string; ms: number }[]>();
    for (const row of db
      .query<{ host: string; sessionId: string; class: string; ms: number }, Bindings>(
        `WITH listed AS (
           SELECT json_extract(value, '$[0]') AS host, json_extract(value, '$[1]') AS session_id
           FROM json_each($listed)
         )
         SELECT host, session_id AS sessionId, class, sum(ms) AS ms FROM (${toolRowsSql(
           labelPeriods === undefined
             ? "listed"
             : {
                 periods: `SELECT * FROM (${labelPeriods})
                   WHERE (host, session_id) IN (SELECT host, session_id FROM listed)`,
               }
         )})
         GROUP BY host, session_id, class`
      )
      .all({
        listed: JSON.stringify(listed.map((session) => [session.host, session.sessionId])),
        from: read.from,
        to: read.to,
        ...trims,
      })) {
      const key = `${row.host}\u0000${row.sessionId}`;
      const list = byListed.get(key) ?? [];
      list.push({ class: row.class, ms: row.ms });
      byListed.set(key, list);
    }
    for (const session of listed)
      session.tools = (byListed.get(`${session.host}\u0000${session.sessionId}`) ?? [])
        .sort((a, b) => b.ms - a.ms)
        .slice(0, topClasses);
  }

  const classes = new Map<string, { ms: number; calls: number; byRole: Record<string, number> }>();
  for (const row of classRows) {
    const entry = classes.get(row.class) ?? { ms: 0, calls: 0, byRole: {} };
    entry.ms += row.ms;
    entry.calls += row.calls;
    entry.byRole[row.role] = (entry.byRole[row.role] ?? 0) + row.ms;
    classes.set(row.class, entry);
  }
  const tools: Experiment["tools"] =
    costed.state === "costed"
      ? {
          state: "costed",
          from: read.receipt.window.from,
          through: read.receipt.window.to,
          classes: [...classes]
            .map(([name, entry]) => ({ class: name, ...entry }))
            .sort((a, b) => b.ms - a.ms || a.class.localeCompare(b.class)),
        }
      : costed.state === "partial"
        ? {
            state: "partial",
            ...callCoverage(costed, read),
            reason: callsReadReason(costed, read),
          }
        : {
            state: "notRead",
            hosts: [...costed.hosts],
            reason: unknownCount
              ? "Tool time and model cost are unknown because Experiment membership is unknown."
              : (toolHoldDetail ??
                (toolProofMissing ? toolProofReason : callsReadReason(costed, read, held))),
          };
  const costReason =
    tools.state === "costed" ? costGap(totalGap, "window", wordsOf("")) : tools.reason;
  const roundedCost =
    costReason === null
      ? canonicalCost([...costs.values()].reduce((sum, value) => sum + value, 0))
      : { displayed: null, micros: null, reason: costReason };

  const { graded, source: gradeSource } = readGraded(
    db,
    facts.experiments,
    { from: read.from, to: read.to, firstPoint: read.from + Number(trims.fromTrimNs > 0) },
    facts.project,
    read.receipt.coverage.some(
      ({ source, state, detail }) =>
        source === "events.graded_runs" &&
        state === "unknown" &&
        detail === replicaStatusUnavailable
    )
  );

  const others =
    costed.state === "costed"
      ? readOtherSessions(db, read, {
          project: facts.project,
          label: scope.kind === "label" ? (facts.experiments[0] ?? null) : null,
          held,
        })
      : null;

  const notes: string[] = [];
  const totalParts = workTimeParts(work);
  if ((totalParts?.outsideClassifier ?? 0) > 0)
    notes.push(
      "“Outside its records” is time within the session's recorded span before its first classified entry or after its last. The span ends at the latest source entry, which can come after the last message. This time counts separately from work."
    );
  if (toolHoldDetail !== null && toolHoldDetail !== costReason) notes.push(toolHoldDetail);
  if (tools.state === "costed") {
    notes.push(
      "A nested agent run lasts as long as its subagent's session, and that session is counted too, so tool time can be more than agent work."
    );
  }
  if (costReason !== null) notes.push(costReason);
  read.receipt.coverage.push(
    ...readHostCoverage(
      db,
      { from: read.from, to: read.to },
      { sql: `SELECT host, session_id FROM (${scopedSessions})`, periods, bindings }
    ).map<Coverage>((entry) => {
      if (entry.source !== "intervals" || entry.host === null) return entry;
      const sessions = shortByHost.get(entry.host) ?? 0;
      const held =
        heldHosts.has(entry.host) &&
        (entry.state === "complete" || (entry.state === "partial" && entry.detail === null));
      if (sessions === 0 && !held) return entry;
      return {
        ...entry,
        state: entry.state === "unknown" ? "unknown" : "partial",
        detail: [
          ...(sessions > 0 ? [shortCoverageText(sessions)] : []),
          ...(held ? ["The host has no confirmed transcript cutoff."] : []),
          ...(entry.detail === null ? [] : [entry.detail]),
        ].join(" "),
      };
    })
  );
  const workReason = workGapText(totalWorkGaps);
  const totalWork: Total =
    workReason !== null
      ? { value: null, reason: workReason }
      : totalParts === null
        ? { value: null, reason: staleWork ?? "no work of the window's sessions is recorded" }
        : { value: Math.round(totalParts.work), reason: null };
  const record = readExperimentRecord(
    db,
    facts.experiments,
    read.from + Number(trims.fromTrimNs > 0),
    read.to
  );
  const showsCallValues =
    tools.state === "costed" || (callsRead.state === "costed" && unread.size < selectedHosts.size);
  const item: Experiment = {
    receipt: {
      ...read.receipt,
      coverage: [
        ...read.receipt.coverage,
        ...(showsCallValues && verifiedTools === undefined
          ? [
              {
                source: toolDaySource,
                host: null,
                through: read.receipt.window.to,
                state: "partial" as const,
                detail: `${toolDayCutLimit} This affects totals by class and role, session tool times, model cost coverage, and cost per delivered proof.`,
              },
            ]
          : []),
        ...(toolProofMissing && !openToolLoad
          ? [
              {
                source: toolCostCoverageSource,
                host: null,
                through: null,
                state: "unknown" as const,
                detail: toolProofReason,
              },
            ]
          : []),
        ...(toolHoldDetail === null
          ? []
          : [
              {
                source: toolCostCoverageSource,
                host: null,
                through:
                  through === read.to
                    ? read.receipt.window.to
                    : Number.isFinite(through)
                      ? iso(through)
                      : null,
                state: openToolLoad ? ("unknown" as const) : ("partial" as const),
                detail: toolHoldDetail,
              },
            ]),
      ],
    },
    graded,
    record: record.record,
    delivered: merges.delivered,
    roles: roleList,
    total: {
      sessions: totalSessions,
      parts: totalWork.value === null ? null : rounded(totalParts),
      workMsReason: totalWork.reason,
      workMeasuredThrough:
        totalWork.value !== null && windowCutoff < read.to ? iso(windowCutoff) : null,
      unmeasured: unmeasuredKnown
        ? new Set(unmeasured.map((row) => `${row.host}\u0000${row.sessionId}`)).size
        : null,
    },
    perProof: perProofOf(merges.delivered, totalWork, roundedCost),
    tools,
    cost:
      costed.state === "costed"
        ? {
            usd: roundedCost.micros === null ? null : roundedCost.displayed,
            usdReason: roundedCost.reason,
            unpriced: totalGap.unpriced,
            uncosted: totalGap.uncosted,
          }
        : null,
    others,
    sources: {
      sessions: {
        observedAt: read.receipt.dataThrough ?? read.receipt.publishedAt,
        reason: read.receipt.refreshError,
      },
      calls: surfaceSource(preparation, read.receipt.generation),
      merges: merges.source,
      grades: gradeSource,
      record: record.source,
    },
    notes,
  };
  const reads: SessionReads | null = exactNs
    ? {
        workCurrent: workByGeneration,
        work: workBySession,
        workGaps: workGapsBySession,
        tools: sessionTools,
        costs: sessionCosts,
        callGaps,
      }
    : null;
  return { item, canonicalCost: roundedCost, sessions: reads };
}

/** Read the public Experiment item. */
export function readExperiment(
  db: Database,
  read: ExperimentRead,
  configuration: ExperimentConfiguration,
  options: { sessions?: "prepared" } = {},
  verifiedTools?: ReadonlySet<string> | null
): Experiment {
  return readExperimentWithCost(db, read, configuration, options, verifiedTools).item;
}

/**
 * One offset page of the experiments of the selected scope, most sessions in the window first,
 * then by ID (see `ExperimentList`), or by ID alone with `order` "label", for a caller whose counts
 * are not known. A session counts by the item read's rule (`experimentScopeSql`). A project lists
 * every label the data set holds, a label with no session in the window with 0; any other scope
 * lists the experiments with a session in the window. It refuses with 503 a data set that holds no
 * experiment membership read, because its experiments are not known.
 */
export function readExperimentList(
  db: Database,
  read: ExperimentRead,
  page: { limit: number; offset: number },
  order: "sessions" | "label" = "sessions"
): ExperimentList {
  const coverage = (source: string) =>
    db
      .query<{ detail: string | null }, [string]>(
        "SELECT detail FROM coverage WHERE source = ?1 ORDER BY host LIMIT 1"
      )
      .get(source);
  const refused = read.receipt.coverage.find(
    ({ source, state, detail }) =>
      state === "unknown" &&
      detail === replicaStatusUnavailable &&
      [
        "transcripts.sessions",
        "transcripts.loads",
        "transcripts.load_starts",
        "events.session_batches",
      ].includes(source)
  );
  if (coverage("experiment membership") === null && refused === undefined)
    throw new HttpError(
      503,
      "source_unavailable",
      "This data set holds no read of experiment membership, so its experiments are not known."
    );
  const generation = read.receipt.generation;
  const firstPoint = read.from + Number((read.trims?.fromTrimNs ?? 0) > 0);
  const hasCutNotes =
    db.query("SELECT 1 FROM sqlite_schema WHERE name = 'session_cut_notes'").get() !== null;
  const hasCandidateNotes =
    db.query("SELECT 1 FROM sqlite_schema WHERE name = 'experiment_cut_notes'").get() !== null &&
    db.query("SELECT 1 FROM generation WHERE experiment_cut_notes_generation_id = id").get() !==
      null;
  const legacyCandidateNotes =
    !hasCandidateNotes &&
    hasCutNotes &&
    read.receipt.coverage.some(({ source }) => source === unknownSessionsSource);
  let candidateDetail: string | null = null;
  if (hasCandidateNotes || legacyCandidateNotes) {
    const notes = hasCandidateNotes
      ? "SELECT host, reason, session_id FROM experiment_cut_notes"
      : `SELECT host, session_id,
           CASE WHEN reason GLOB 'linked_*' THEN 'unknown_membership' ELSE reason END AS reason
         FROM session_cut_notes note
         WHERE generation_id = ? AND state = 'unknown' AND (
           reason = 'unknown_membership' OR (
             host IN (
               SELECT host FROM coverage
               WHERE source IN ('experiment membership', 'legacy trial membership')
             ) AND NOT EXISTS (
               SELECT 1 FROM experiment_memberships member
               WHERE member.host = note.host AND member.session_id = note.session_id
                 AND member.started_at < ? AND coalesce(member.ended_at, member.started_at) >= ?
             )
           )
         )`;
    candidateDetail =
      db
        .query<
          { host: string; reason: Parameters<typeof sessionRowsDetail>[0]; sessions: string },
          (string | number)[]
        >(
          `SELECT host, reason, json_group_array(session_id ORDER BY session_id) AS sessions
           FROM (${notes}) GROUP BY host, reason ORDER BY host, reason`
        )
        .all(...(hasCandidateNotes ? [] : [generation, read.to, firstPoint]))
        .map(({ host, reason, sessions }) =>
          sessionRowsDetail(reason, host, JSON.parse(sessions) as string[])
        )
        .join(" ") || null;
  }
  const totalUnknown: ExperimentList["total_unknown"] =
    refused !== undefined
      ? {
          reason: "membership_refused",
          detail: [`${refused.source}. ${replicaStatusUnavailable}`, candidateDetail]
            .filter(Boolean)
            .join(" "),
        }
      : candidateDetail === null
        ? null
        : { reason: "unverified_candidate", detail: candidateDetail };
  const adding = coverage(sessionsBeingAddedSource);
  const sessionsUnknown =
    totalUnknown?.detail ??
    (adding === null ? null : (adding.detail ?? "New sessions are being added to this data set."));
  // A project's experiments are its labels, each under the key that selects it again
  // (`experimentScopeOf`); a launch or a trial folder belongs to no project. Any other scope lists
  // every experiment, each under the key that selects it. A label whose ID breaks the launcher's
  // rule `^[a-z][a-z0-9-]{1,29}$` names no experiment (API design, "The label and the experiment
  // ID"), so a project lists only the labels whose ID keeps it; SQLite has no regular expression,
  // so the rule is its length, its first character and the characters of the rest.
  const { scope } = read.receipt;
  const prefix = scope.kind === "project" ? experimentLabelKey(scope.project, "experiment:") : "";
  const inScope = (row: string) => {
    const id = `substr(${row}experiment_id, length($prefix) + 1)`;
    const named = `length(${id}) BETWEEN 2 AND 30 AND ${id} GLOB '[a-z]*'
      AND ${id} NOT GLOB '*[^a-z0-9-]*'`;
    return `substr(${row}experiment_id, 1, length($prefix)) = $prefix${scope.kind === "project" ? ` AND ${named}` : ""}`;
  };
  // The span membership line is partial whenever a span read ran: the counts hold only the
  // members whose spans reached the view by the observation.
  const sessionsPartial =
    db
      .query<{ detail: string }, [string]>(
        `SELECT detail FROM coverage
         WHERE source = ?1 AND state <> 'complete' AND detail IS NOT NULL ORDER BY host`
      )
      .all(spanMembershipSource)
      .map(({ detail }) => detail)
      .join(" ") || null;
  const rowless = hasCutNotes
    ? `UNION ALL
       SELECT m.experiment_id, m.host, m.session_id, 1
       FROM session_cut_notes n JOIN experiment_memberships m USING (host, session_id)
       WHERE n.generation_id = $generation AND n.state = 'unknown' AND n.reason = 'rowless'
         AND ${inScope("m.")}
         AND ((m.started_at < $to AND coalesce(m.ended_at, m.started_at) >= $firstPoint)
           OR EXISTS (SELECT 1 FROM observed o
             WHERE o.experiment_id = m.experiment_id AND o.host = m.host AND o.session_id = m.session_id))`
    : "";
  const project = scope.kind === "project";
  // A label's tie in the window counts its session though the session has no published hour in
  // it, as the item counts it (API design: "A returned tie counts as a session even when `periods`
  // is empty").
  const tied = project
    ? `UNION ALL
       SELECT m.experiment_id, m.host, m.session_id, 0 FROM experiment_memberships m
       WHERE ${inScope("m.")} AND m.evidence = '["issue_label"]' AND ${labelTieInWindowSql("m")}`
    : "";
  const experiments = project
    ? `SELECT DISTINCT experiment_id AS id FROM experiment_memberships WHERE ${inScope("")}`
    : "SELECT id FROM counted";
  const counted = `WITH observed AS (
      SELECT DISTINCT experiment_id, host, session_id
      FROM (${windowedExperimentMembers(db, generation, `SELECT * FROM experiment_memberships WHERE ${inScope("")}`)})
    ), observed_or_rowless AS (
      SELECT experiment_id, host, session_id, 0 AS rowless FROM observed
      ${tied}
      ${rowless}
    ), members AS (
      SELECT experiment_id, host, session_id, max(rowless) AS rowless
      FROM observed_or_rowless GROUP BY experiment_id, host, session_id
    ), counted AS (
      SELECT experiment_id AS id, count(*) FILTER (WHERE rowless = 0) AS sessions,
        json_group_array(json_array(host, session_id) ORDER BY host, session_id)
          FILTER (WHERE rowless = 1) AS missing
      FROM members GROUP BY experiment_id
    ), listed AS (
      SELECT e.id, coalesce(c.sessions, 0) AS sessions, coalesce(c.missing, '[]') AS missing
      FROM (${experiments}) e LEFT JOIN counted c USING (id)
    )`;
  const window: Bindings = { from: read.from, to: read.to, prefix };
  if (hasCutNotes) {
    window.generation = generation;
    window.firstPoint = firstPoint;
  }
  const total =
    totalUnknown === null
      ? (db
          .query<{ n: number }, Bindings>(`${counted} SELECT count(*) AS n FROM listed`)
          .get(window)?.n ?? 0)
      : null;
  const rows = db
    .query<{ id: string; sessions: number; missing: string }, Bindings>(
      `${counted} SELECT id, sessions, missing FROM listed ORDER BY ${order === "label" ? "" : "sessions DESC, "}id LIMIT $limit OFFSET $offset`
    )
    .all({ ...window, ...page });
  return {
    items: rows.map(({ id, sessions, missing }) => {
      const rowlessByHost = Map.groupBy(
        JSON.parse(missing) as [string, string][],
        ([host]) => host
      );
      const details = [...rowlessByHost].map(([host, rows]) =>
        sessionRowsDetail(
          "rowless",
          host,
          rows.map(([, session]) => session)
        )
      );
      if (sessionsUnknown !== null) details.unshift(sessionsUnknown);
      return {
        label: `experiment:${id}`,
        experiment: id,
        sessions: details.length === 0 ? sessions : null,
        sessions_unknown: details.join(" ") || null,
      };
    }),
    total,
    ...page,
    window: read.receipt.window,
    total_unknown: totalUnknown,
    sessions_partial: sessionsPartial,
  };
}
