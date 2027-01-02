import type { Database } from "bun:sqlite";
import {
  type Coverage,
  experimentLabelKey,
  replicaStatusUnavailable,
  sessionsBeingAddedSource,
  spanMembershipSource,
} from "../../../shared/contract";
import { type TimeParts, workTimeParts } from "../../../shared/timeline";
import { HttpError } from "../../http";
import { readSessionCutCoverages, sessionRowsDetail, unknownSessionsSource } from "../../model";
import { labelTiesCurrentSql } from "../../model/experiments";
import { labelSharedPeriods, sessionSpans } from "../../model/session-spans";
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
  /**
   * The Dispatch project key that the scoped merge facts and grade reads are asked for, for a
   * selection of experiment IDs, `ACTIVITY_EXPERIMENT_PROJECT`. A project's label is read for its
   * own project instead, whatever this holds.
   */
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

/** A total of the window, such as its work: its value, or null and why. */
export type Total = { value: number; reason: null } | { value: null; reason: string };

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

/**
 * What one read gives each selected session, keyed by `host` and `session_id` joined by NUL: the
 * v2 seam (`readSessions`) takes these instead of reading the same sources again. Work is exact
 * nanoseconds, so only a window of whole milliseconds gives it.
 */
export interface SessionReads {
  workCurrent: boolean;
  work: ReadonlyMap<string, readonly WorkNs[]>;
  workGaps: ReadonlyMap<string, ReadonlySet<WorkGap>>;
}

/**
 * The selected experiments' delivered proofs (the grader's counts) and merged pull requests
 * beside their agents' time. A session's role and
 * issue come from its Legion membership; a session with none keeps the role its transcript names.
 * `configuration` gives the project of the scoped merge facts read. No source of tool calls or
 * priced model calls is authorized and complete for the cut, so tool time and model cost are
 * unknown, each with its own reason, never a current sum or 0.
 * `sessions: "prepared"` reads the population a caller built for a window holding this one,
 * instead of building it again: a comparison reads one selection over five windows.
 */
export function readExperimentWithCost(
  db: Database,
  read: ExperimentRead,
  configuration: ExperimentConfiguration,
  options: { sessions?: "prepared" } = {}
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

  const unknownCost = {
    displayed: null,
    micros: null,
    reason: modelCostUnverified,
  } as const;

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

  const {
    graded,
    source: gradeSource,
    pushes: gradePushes,
  } = readGraded(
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
    read.to,
    gradePushes
  );
  const item: Experiment = {
    receipt: read.receipt,
    graded,
    record: record.record,
    proofs: record.proofs,
    mergedPulls: merges.mergedPulls,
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
  const reads: SessionReads | null = exactNs
    ? {
        workCurrent: workByGeneration,
        work: workBySession,
        workGaps: workGapsBySession,
      }
    : null;
  return { item, canonicalCost: unknownCost, sessions: reads };
}

/** Read the public Experiment item. */
export function readExperiment(
  db: Database,
  read: ExperimentRead,
  configuration: ExperimentConfiguration,
  options: { sessions?: "prepared" } = {}
): Experiment {
  return readExperimentWithCost(db, read, configuration, options).item;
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
