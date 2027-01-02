import { createHash } from "node:crypto";
import { z } from "zod";
import { experimentIdRule } from "../../shared/experiment-label";
import { memberRows, sessionRowsAtCut } from "./queries";
import { defaultSpanView, spanExperimentQuery } from "./spans";
import { type Params, partsWithinFieldLimit, type StoreReader } from "./store";
import type { ReadCut, SessionKey, SessionRowNote } from "./types";

/** A labelled issue's tie to a session: its own worker role and period. */
export interface LabelTie {
  issueKey: string;
  role: string | null;
  startedAt: number;
  endedAt: number | null;
}

export interface ExperimentMembership extends SessionKey {
  experimentId: string;
  title: string | null;
  role: string | null;
  startedAt: number;
  endedAt: number | null;
  evidence: "experiment_path" | "trial_folder" | "issue_label" | "experiment_tag";
  approximate?: true;
  /** A label's row: each tie of the label's issues to the session, which the row spans. */
  ties?: LabelTie[];
}

export interface LegacyExperimentConfig {
  host: string;
  root: string;
}

export function parseLegacyExperimentConfig(
  env: NodeJS.ProcessEnv
): LegacyExperimentConfig | undefined {
  const host = env.ACTIVITY_LEGACY_EXPERIMENT_HOST;
  const root = env.ACTIVITY_LEGACY_EXPERIMENT_ROOT;
  if (host === undefined && root === undefined) return undefined;
  if (!host?.trim() || !root?.startsWith("/") || root.endsWith("/")) {
    throw new Error(
      "Set both ACTIVITY_LEGACY_EXPERIMENT_HOST and ACTIVITY_LEGACY_EXPERIMENT_ROOT, with an absolute root and no trailing slash."
    );
  }
  return { host, root };
}

const lower = "fromUnixTimestamp64Milli({from:Int64}, 'UTC')";
const upper = "fromUnixTimestamp64Milli({to:Int64}, 'UTC')";
/** The transcript host of the experiment pods. The pod rule admits its sessions only. */
export const experimentPodHost = "linux-experiments";
const modernHost = `host = '${experimentPodHost}'`;
const legacyHost = "host = {legacyHost:String}";
const legacyPrefix = "concat({legacyRoot:String}, '/')";
const modernPath =
  "^/linux-experiments/linux-experiments/([a-z][a-z0-9-]{0,28}[a-z0-9])/(codex|claude|omp)/";
const legacyTrial = "^[A-Za-z0-9][A-Za-z0-9-]*$";
// A session's start does not change between its rows, and its end only grows, so a row outside the
// window cannot be the newest row of a session that overlaps it. This bound keeps each scan to the
// window instead of the host's whole history.
const inWindow = `started_at < ${upper} AND (ended_at IS NULL OR ended_at >= ${lower})`;

// Without an end timestamp, the fixed experiment population uses the recorded start as its only time evidence.
const overlap = `started_at < ${upper} AND coalesce(ended_at, started_at) >= ${lower}`;
const named = (hosts: string) =>
  `(host, session_id) IN (SELECT tupleElement(key, 1) AS host, tupleElement(key, 2) AS session_id
      FROM (SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)})) AS key)
      WHERE ${hosts})`;

/**
 * The most sessions the writer reads by key. The store reads whole blocks of 8,192 rows of its
 * session table, so a read by key costs far more for each session than its rows, and past this
 * number the writer reads every member instead.
 */
export const experimentKeyedSessions = 10_240;

/**
 * What decides the experiment read's answer besides the store's rows: the legacy trial source, the
 * span view and the reads' SQL. A writer keeps experiment rows only from a read of the same
 * definition.
 */
export function experimentSourceDefinition(
  legacy: LegacyExperimentConfig | undefined,
  spanView: string = defaultSpanView
): string {
  const { sql } = experimentMembershipQuery({ from: 0, to: 1, previous: null }, legacy);
  const spans = spanExperimentQuery(spanView, { from: 0, to: 1, previous: null }).sql;
  const sweep = spanExperimentQuery(spanView, { from: 0, to: 1, previous: null }, 0).sql;
  const hash = (text: string) => createHash("sha256").update(text).digest("hex");
  return JSON.stringify({
    legacy: legacy === undefined ? null : { host: legacy.host, root: legacy.root },
    sql: hash(sql),
    spans: hash(spans),
    sweep: hash(sweep),
  });
}

/**
 * The experiment memberships of the window: of every session, or with `cut.sessions` of those
 * sessions only, each from the same newest row a whole read takes.
 */
export function experimentMembershipQuery(
  cut: ReadCut,
  legacy: LegacyExperimentConfig | undefined
) {
  const { from, to, observedAt = to, sessions } = cut;
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from >= to) {
    throw new RangeError("Use a nonempty source window with integer UTC milliseconds.");
  }
  if (!Number.isSafeInteger(observedAt))
    throw new RangeError("Use an integer source observation time.");
  const keyed = (hosts: string, filter: string) =>
    sessions === undefined ? filter : `${named(hosts)} AND ${filter}`;

  const committed = (
    fields: readonly string[],
    hosts: string,
    filter: string,
    touching = false
  ) => {
    const committedTouches = touching
      ? ` UNION DISTINCT SELECT host, session_id FROM events.session_batches
          WHERE ${keyed(hosts, hosts)} AND (host, batch) IN (
            SELECT host, batch FROM transcripts.loads FINAL
            WHERE ${hosts} AND loaded_at >= ${lower}
              AND loaded_at < fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')
          )`
      : "";
    return sessionRowsAtCut(
      fields,
      `(SELECT DISTINCT host, session_id FROM transcripts.sessions
        WHERE ${keyed(hosts, filter)}${committedTouches})`,
      true
    );
  };

  const sql = `WITH candidates AS (
    SELECT host, session_id, title, role, started_at, ended_at,
      if(${overlap}, extract(ifNull(path, ''), '${modernPath}'), '') AS experiment_id,
      'experiment_path' AS evidence, row_state
    FROM (${committed(["title", "role", "path", "started_at", "ended_at"], modernHost, `${modernHost} AND ${inWindow}`, true)})
    ${
      legacy === undefined
        ? ""
        : `UNION ALL
    SELECT host, session_id, title, role, started_at, ended_at,
      if(${overlap} AND startsWith(ifNull(cwd, ''), ${legacyPrefix}),
        extract(substring(ifNull(cwd, ''), length(${legacyPrefix}) + 1), '${legacyTrial}'), '') AS experiment_id,
      'trial_folder' AS evidence, row_state
    FROM (${committed(["title", "role", "cwd", "started_at", "ended_at"], legacyHost, legacyHost, true)})`
    }
  )
  SELECT if(evidence = 'trial_folder' AND experiment_id = 'trials', '', experiment_id) AS experimentId,
    toString(host) AS host, session_id AS sessionId,
    nullIf(title, '') AS title, nullIf(toString(role), '') AS role,
    toUnixTimestamp64Milli(started_at) AS startedAt,
    toUnixTimestamp64Milli(ended_at) AS endedAt, evidence, row_state AS state
  FROM candidates
  WHERE experimentId != '' OR row_state != 'exact'`;
  const keys: Params =
    sessions === undefined
      ? {}
      : {
          hosts: sessions.map(({ host }) => host),
          sessions: sessions.map(({ sessionId }) => sessionId),
        };
  const params: Params =
    legacy === undefined
      ? { from, to, observedAt, ...keys }
      : { from, to, observedAt, legacyHost: legacy.host, legacyRoot: legacy.root, ...keys };
  return { sql, params };
}

const integer = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.number().int());
const membership = z.object({
  experimentId: z.string().min(1),
  host: z.string().min(1),
  sessionId: z.string().min(1),
  title: z.string().nullable(),
  role: z.string().nullable(),
  startedAt: integer,
  endedAt: integer.nullable(),
  evidence: z.enum(["experiment_path", "trial_folder", "issue_label"]),
  state: z.enum(["exact", "approximate"]),
});

const unprovenMembership = z.object({
  experimentId: z.literal(""),
  host: z.string().min(1),
  sessionId: z.string().min(1),
  state: z.enum(["approximate", "replaced", "rowless"]),
});

function decodeMembership(
  raw: unknown
): { member: ExperimentMembership } | { note: SessionRowNote } {
  const unproven = unprovenMembership.safeParse(raw);
  if (unproven.success) {
    const { host, sessionId, state } = unproven.data;
    return { note: { host, sessionId, state } };
  }
  const decoded = membership.safeParse(raw);
  if (!decoded.success)
    throw new Error("The activity store returned an invalid experiment membership row.");
  const { state, ...row } = decoded.data;
  return { member: state === "approximate" ? { ...row, approximate: true } : row };
}

/**
 * The experiment memberships of the window, with `cut.sessions` in parts whose form fields fit the
 * store's limit (`partsWithinFieldLimit`).
 */
export async function* readExperimentMemberships(
  store: StoreReader,
  cut: ReadCut,
  legacy: LegacyExperimentConfig | undefined,
  signal: AbortSignal,
  onSessionRow?: (row: SessionRowNote) => void
): AsyncIterable<ExperimentMembership> {
  const parts =
    cut.sessions === undefined
      ? [cut]
      : Array.from(
          partsWithinFieldLimit(cut.sessions, ({ host, sessionId }) => [host, sessionId]),
          (sessions) => ({ ...cut, sessions })
        );
  for (const part of parts) {
    const { sql, params } = experimentMembershipQuery(part, legacy);
    for await (const result of store(sql, params, decodeMembership, signal)) {
      if ("note" in result) onSessionRow?.(result.note);
      else yield result.member;
    }
  }
}

const observed = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const experimentLabel = `^experiment:${experimentIdRule.source.slice(1)}`;

/**
 * The sessions of each project's experiment labels: the ties (the rows `memberships` keeps) of the
 * issues whose newest Dispatch snapshot before the observation carries `experiment:<id>`, picked as
 * the issues read picks a snapshot. A row's experiment is the label's key, `<KEY>/experiment:<id>`
 * (`experimentLabelKey`), so no experiment ID can name it. A session tied to two issues of one
 * label is one row that spans both ties and keeps each tie with its issue, role and period: the
 * label's sessions belong only inside their ties (API design, "Membership and role, at the API
 * boundary"). A label whose ID breaks the experiment ID rule names no experiment and gives no row.
 */
export function labelMembershipQuery(cut: ReadCut) {
  const { from, to, observedAt = to } = cut;
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from >= to) {
    throw new RangeError("Use a nonempty source window with integer UTC milliseconds.");
  }
  if (!Number.isSafeInteger(observedAt))
    throw new RangeError("Use an integer source observation time.");
  const sql = `WITH issue_ties AS (
    SELECT issue_key, host, session_id, started_at, ended_at,
      coalesce(nullIf(toString(worker_role), ''), nullIf(role, '')) AS role
    ${memberRows}
  ), labelled AS (
    SELECT issue_key, project, label FROM (
      SELECT issue_key, argMax(toString(project), tuple(issued_at, event_id, written_at)) AS project,
        argMax(arrayFilter(l -> match(l, '${experimentLabel}'), JSONExtract(payload, 'labels', 'Array(String)')),
          tuple(issued_at, event_id, written_at)) AS labels
      FROM events.dispatch_events_public
      WHERE issue_key IN (SELECT issue_key FROM issue_ties)
        AND type IN ('issue.created', 'issue.updated', 'issue.closed')
        AND written_at < ${observed} AND issued_at < ${upper}
      GROUP BY issue_key
    ) ARRAY JOIN labels AS label
  ), members AS (
    SELECT concat(l.project, '/', l.label) AS experiment_id, t.issue_key AS issue_key, t.host AS host,
      t.session_id AS session_id, t.role AS role, t.started_at AS started_at, t.ended_at AS ended_at
    FROM issue_ties AS t INNER JOIN labelled AS l ON t.issue_key = l.issue_key
  ), metadata AS (
    SELECT host, session_id, title FROM transcripts.sessions_latest
    WHERE (host, session_id) IN (SELECT host, session_id FROM members)
  )
  SELECT m.experiment_id AS experimentId, toString(m.host) AS host, m.session_id AS sessionId,
    nullIf(any(ifNull(s.title, '')), '') AS title, min(m.role) AS role,
    toUnixTimestamp64Milli(min(m.started_at)) AS startedAt,
    if(countIf(isNull(m.ended_at)) > 0, NULL, toUnixTimestamp64Milli(max(assumeNotNull(m.ended_at)))) AS endedAt,
    'issue_label' AS evidence,
    arraySort(groupArray(tuple(toString(m.issue_key), m.role, toUnixTimestamp64Milli(m.started_at),
      toUnixTimestamp64Milli(m.ended_at)))) AS ties
  FROM members AS m LEFT JOIN metadata AS s ON (m.host, m.session_id) = (s.host, s.session_id)
  GROUP BY m.experiment_id, m.host, m.session_id
  ORDER BY experimentId, host, sessionId`;
  return { sql, params: { from, to, observedAt, issueKeys: [] } satisfies Params };
}

// A label row comes from a tie the store already proved, not from a session row read at the cut,
// so it carries no row state.
const labelMembership = membership.omit({ state: true }).extend({
  ties: z
    .array(z.tuple([z.string().min(1), z.string().nullable(), integer, integer.nullable()]))
    .min(1)
    .transform((ties) =>
      ties.map(
        ([issueKey, role, startedAt, endedAt]): LabelTie => ({
          issueKey,
          role,
          startedAt,
          endedAt,
        })
      )
    ),
});

function decodeLabelMembership(raw: unknown): ExperimentMembership {
  const decoded = labelMembership.safeParse(raw);
  if (!decoded.success)
    throw new Error("The activity store returned an invalid experiment membership row.");
  return decoded.data;
}

export function readLabelMemberships(
  store: StoreReader,
  cut: ReadCut,
  signal: AbortSignal
): AsyncIterable<ExperimentMembership> {
  const { sql, params } = labelMembershipQuery(cut);
  return store(sql, params, decodeLabelMembership, signal);
}
