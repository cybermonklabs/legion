import type { Database } from "bun:sqlite";
import { microDollars } from "../../../shared/canonical-cost";
import {
  type Coverage,
  replicaStatusUnavailable,
  sessionsBeingAddedSource,
  spanMembershipSource,
} from "../../../shared/contract";
import { type TimeParts, workTimeParts } from "../../../shared/timeline";
import { HttpError } from "../../http";
import { readSessionCutCoverage, sessionRowsDetail, unknownSessionsSource } from "../../model";
import { sessionSpans } from "../../model/session-spans";
import {
  readWork,
  transcriptCoverage,
  verifiedWorkCoverage,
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
  readHostCoverage,
  windowedExperimentMembers,
  workNotMeasuredKnownSql,
  workNotMeasuredSql,
} from "../../selection";
import {
  type Experiment,
  type ExperimentList,
  modelCostUnverified,
  noToolHistory,
} from "./contract";
import { readGraded } from "./graded";
import { readMerges } from "./merges";
import { readExperimentRecord } from "./record";
import type { ExperimentRead } from "./window";

/** The Experiment surface's settings, each from its own variable; an empty variable is unset. */
export interface ExperimentConfiguration {
  /** The Dispatch project key that the scoped merge facts read is asked for, `ACTIVITY_EXPERIMENT_PROJECT`. */
  project: string | undefined;
}

const topSessions = 8;

function rounded(parts: TimeParts | null): TimeParts | null {
  if (parts === null) return null;
  return Object.fromEntries(
    Object.entries(parts).map(([part, ms]) => [part, Math.round(ms)])
  ) as TimeParts;
}

const hostList = new Intl.ListFormat("en", { type: "conjunction" });
const sessionCount = (sessions: number) =>
  sessions === 1 ? "1 session" : `${sessions.toLocaleString("en-US")} sessions`;
const shortWorkText = (sessions: number) =>
  `work certification does not cover all the time ${sessionCount(sessions)} may have been active in the window`;
const shortCoverageText = (sessions: number) => {
  const text = shortWorkText(sessions);
  return `${text.charAt(0).toUpperCase()}${text.slice(1)}.`;
};

type WorkGap = "short" | "recovery" | "transcript";
type WorkGaps = Record<WorkGap, number>;
const noWorkGaps = (): WorkGaps => ({ short: 0, recovery: 0, transcript: 0 });

/** The incomplete work of the selected sessions, with each cause kept as a separate row. */
export function readWorkGaps(db: Database, members: string, bindings: Bindings) {
  return db
    .query<{ role: string; host: string; sessionId: string; gap: WorkGap }, Bindings>(
      `WITH members AS MATERIALIZED (${members}), ${verifiedWorkCoverage}, ${transcriptCoverage}
       SELECT role, host, sessionId, gap FROM (
         SELECT s.role, s.host, s.session_id AS sessionId,
           CASE
             WHEN coalesce(w.recovery_unavailable, ${workRecoveryUnavailable("s")}) THEN 'recovery'
             WHEN w.host IS NOT NULL AND (${workIncomplete}) THEN 'short'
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

/** A total that a figure for each proof divides: its value, or null and why. */
export type Total = { value: number; reason: null } | { value: null; reason: string };

type CostForProof = { micros: bigint; reason: null } | { micros: null; reason: string };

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
 * The selected experiments' delivered proofs beside their agents' time. A session's role and
 * issue come from its Legion membership; a session with none keeps the role its transcript names.
 * `configuration` gives the project of the scoped merge facts read. The canonical cost carries
 * the amount used by the item and the exact micro-dollars available to server consumers.
 */
export function readExperimentWithCost(
  db: Database,
  read: ExperimentRead,
  configuration: ExperimentConfiguration
) {
  const { scope } = read.receipt;
  if (scope.kind !== "experiments")
    throw new HttpError(400, "experiment_scope", "Select one or more experiments.");
  const { members, bindings } = experimentScopeSql(
    db,
    read.receipt.generation,
    scope,
    read.from,
    read.to
  );
  const trims = read.trims ?? { fromTrimNs: 0, toTrimNs: 0 };
  // The scoped sessions, each with its Legion role and issue, are built once into a temporary
  // table for every statement of this read; as a CTE, each statement derived them again (about
  // 90 ms each, ten times a read). `memberships` is keyed by issue, so one grouped pass over it
  // gives each session its role and issue. A read that failed midway leaves the table, so the
  // next read drops it first.
  db.run("DROP TABLE IF EXISTS temp.experiment_read_sessions");
  db.query(
    `CREATE TEMP TABLE experiment_read_sessions AS WITH ${members}, legion AS (
      SELECT host, session_id, min(role) AS role, min(issue_key) AS issue_key FROM memberships
      WHERE (host, session_id) IN (SELECT host, session_id FROM scoped_experiment_members)
      GROUP BY host, session_id
    )
    SELECT e.host, e.session_id, e.from_at, e.to_at, e.title,
      coalesce(l.role, e.role, 'unknown') AS role, l.issue_key
    FROM scoped_experiment_members e LEFT JOIN legion l USING (host, session_id)`
  ).run(bindings);
  const sessions = "WITH sessions AS (SELECT * FROM temp.experiment_read_sessions)";
  const counts = new Map(
    db
      .query<{ role: string; sessions: number }, Bindings>(
        `${sessions} SELECT role, count(DISTINCT host || char(0) || session_id) AS sessions FROM sessions GROUP BY role`
      )
      .all(bindings)
      .map(({ role, sessions: n }) => [role, n])
  );
  const totalSessions =
    db
      .query<{ n: number }, Bindings>(
        `${sessions} SELECT count(DISTINCT host || char(0) || session_id) AS n FROM sessions`
      )
      .get(bindings)?.n ?? 0;
  const unmeasuredKnown =
    db.query<{ known: number }, []>(`SELECT ${workNotMeasuredKnownSql} AS known`).get()?.known ===
    1;
  const unmeasured = db
    .query<{ role: string; host: string; sessionId: string }, Bindings>(
      `${sessions} SELECT DISTINCT s.role, s.host, s.session_id AS sessionId
       FROM sessions s WHERE ${workNotMeasuredSql("s")}`
    )
    .all(bindings);
  const unmeasuredByRole = new Map<string, number>();
  for (const { role } of unmeasured)
    unmeasuredByRole.set(role, (unmeasuredByRole.get(role) ?? 0) + 1);
  const periods = "SELECT host, session_id, from_at, to_at FROM temp.experiment_read_sessions";
  const workGapRows = readWorkGaps(db, "SELECT * FROM temp.experiment_read_sessions", bindings);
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

  // One read of the work of each session, keyed by the session and its role and issue.
  const work = readWork(
    db,
    `${sessions}, population AS (
      SELECT json_array(role, host, session_id, issue_key, title) AS rowKey, host, session_id, from_at, to_at
      FROM sessions
    )`,
    bindings,
    { ...trims, oneSpan: true }
  );
  type Row = {
    role: string;
    host: string;
    sessionId: string;
    issueKey: string | null;
    title: string | null;
  };
  const bySession = new Map<string, { row: Row; rows: typeof work }>();
  for (const entry of work) {
    const session = bySession.get(entry.rowKey);
    if (session) session.rows.push(entry);
    else {
      const [role, host, sessionId, issueKey, title] = JSON.parse(entry.rowKey) as [
        string,
        string,
        string,
        string | null,
        string | null,
      ];
      bySession.set(entry.rowKey, {
        row: { role, host, sessionId, issueKey, title },
        rows: [entry],
      });
    }
  }
  const ids = `${sessions}, ids AS (
      SELECT host, session_id, min(role) AS role FROM sessions GROUP BY host, session_id
    )`;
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

  // No source of tool calls or priced model calls is authorized and complete for the cut, so
  // tool time and model cost are unknown, each with its own reason, never a current sum or 0.
  const unknownCost: CostForProof & { displayed: null } = {
    displayed: null,
    micros: null,
    reason: modelCostUnverified,
  };

  type Listed = { measured: number; session: Experiment["roles"][number]["top"][number] };
  const roles = new Map<string, { rows: typeof work; top: Listed[] }>();
  for (const { row, rows } of bySession.values()) {
    const role = roles.get(row.role) ?? { rows: [], top: [] };
    role.rows.push(...rows);
    const parts = workTimeParts(rows);
    const cutCoverage = readSessionCutCoverage(
      db,
      read.receipt.generation,
      row.host,
      row.sessionId
    );
    const sessionGaps = workGapsBySession.get(`${row.host}\u0000${row.sessionId}`);
    const workReason =
      sessionGaps === undefined
        ? (cutCoverage?.detail ?? null)
        : hostList.format([...sessionGaps].map(workSessionGapText));
    const through = cutoffByHost.get(row.host);
    role.top.push({
      measured: parts?.work ?? 0,
      session: {
        ...row,
        workMs: workReason === null ? Math.round(parts?.work ?? 0) : null,
        workMsReason: workReason,
        workMeasuredThrough: workReason === null && through !== undefined ? iso(through) : null,
        parts: workReason === null ? rounded(parts) : null,
        usd: null,
        usdReason: modelCostUnverified,
        tools: [],
      },
    });
    roles.set(row.role, role);
  }
  for (const role of counts.keys()) if (!roles.has(role)) roles.set(role, { rows: [], top: [] });

  const merges = readMerges(
    db,
    scope.ids,
    read.from,
    read.to,
    read.receipt.generation,
    configuration.project,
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
          usd: null,
          usdReason: modelCostUnverified,
          unmeasured: unmeasuredKnown ? (unmeasuredByRole.get(role) ?? 0) : null,
        },
      };
    })
    .sort((a, b) => b.measured - a.measured || a.role.role.localeCompare(b.role.role))
    .map(({ role }) => role);

  const tools: Experiment["tools"] = { state: "notRead", hosts: [], reason: noToolHistory };

  const { graded, source: gradeSource } = readGraded(
    db,
    scope.ids,
    { from: read.from, to: read.to, firstPoint: read.from + Number(trims.fromTrimNs > 0) },
    configuration.project,
    read.receipt.coverage.some(
      ({ source, state, detail }) =>
        source === "events.graded_runs" &&
        state === "unknown" &&
        detail === replicaStatusUnavailable
    )
  );

  const notes: string[] = [];
  const totalParts = workTimeParts(work);
  if ((totalParts?.outsideClassifier ?? 0) > 0)
    notes.push(
      "“Outside its records” is time within the session's recorded span before its first classified entry or after its last. The span ends at the latest source entry, which can come after the last message. This time counts separately from work."
    );
  notes.push(modelCostUnverified);
  read.receipt.coverage.push(
    ...readHostCoverage(
      db,
      { from: read.from, to: read.to },
      { sql: "SELECT host, session_id FROM temp.experiment_read_sessions", periods, bindings }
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
  db.run("DROP TABLE temp.experiment_read_sessions");
  const workReason = workGapText(totalWorkGaps);
  const totalWork: Total =
    workReason !== null
      ? { value: null, reason: workReason }
      : totalParts === null
        ? { value: null, reason: staleWork ?? "no work of the window's sessions is recorded" }
        : { value: Math.round(totalParts.work), reason: null };
  const record = readExperimentRecord(
    db,
    scope.ids,
    read.from + Number(trims.fromTrimNs > 0),
    read.to
  );
  const item: Experiment = {
    receipt: read.receipt,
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
    perProof: perProofOf(merges.delivered, totalWork, unknownCost),
    tools,
    cost: { usd: null, usdReason: modelCostUnverified, unpriced: null, uncosted: null },
    others: null,
    sources: {
      sessions: {
        observedAt: read.receipt.dataThrough ?? read.receipt.publishedAt,
        reason: read.receipt.refreshError,
      },
      calls: { observedAt: null, reason: null },
      merges: merges.source,
      grades: gradeSource,
      record: record.source,
    },
    notes,
  };
  return { item, canonicalCost: unknownCost };
}

/** Read the public Experiment item. */
export function readExperiment(
  db: Database,
  read: ExperimentRead,
  configuration: ExperimentConfiguration
): Experiment {
  return readExperimentWithCost(db, read, configuration).item;
}

/**
 * One offset page of the experiments with a member session that belongs to them in the window,
 * by the item read's rule (`experimentScopeSql`), most sessions first, then by ID (see
 * `experimentListSchema`). It refuses with 503 a data set that holds no experiment membership
 * read, because its experiments are not known.
 */
export function readExperimentList(
  db: Database,
  read: ExperimentRead,
  page: { limit: number; offset: number }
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
         AND ((m.started_at < $to AND coalesce(m.ended_at, m.started_at) >= $firstPoint)
           OR EXISTS (SELECT 1 FROM observed o
             WHERE o.experiment_id = m.experiment_id AND o.host = m.host AND o.session_id = m.session_id))`
    : "";
  const counted = `WITH observed AS (
      SELECT DISTINCT experiment_id, host, session_id
      FROM (${windowedExperimentMembers(db, generation, "SELECT * FROM experiment_memberships")})
    ), observed_or_rowless AS (
      SELECT experiment_id, host, session_id, 0 AS rowless FROM observed
      ${rowless}
    ), members AS (
      SELECT experiment_id, host, session_id, max(rowless) AS rowless
      FROM observed_or_rowless GROUP BY experiment_id, host, session_id
    ), counted AS (
      SELECT experiment_id AS id, count(*) FILTER (WHERE rowless = 0) AS sessions,
        json_group_array(json_array(host, session_id) ORDER BY host, session_id)
          FILTER (WHERE rowless = 1) AS missing
      FROM members GROUP BY experiment_id
    )`;
  const window: Bindings = { from: read.from, to: read.to };
  if (hasCutNotes) {
    window.generation = generation;
    window.firstPoint = firstPoint;
  }
  const total =
    totalUnknown === null
      ? (db
          .query<{ n: number }, Bindings>(`${counted} SELECT count(*) AS n FROM counted`)
          .get(window)?.n ?? 0)
      : null;
  const rows = db
    .query<{ id: string; sessions: number; missing: string }, Bindings>(
      `${counted} SELECT id, sessions, missing FROM counted ORDER BY sessions DESC, id LIMIT $limit OFFSET $offset`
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
