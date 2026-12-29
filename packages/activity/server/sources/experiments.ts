import { z } from "zod";
import { experimentIdRule } from "../../shared/experiment-label";
import { latestVisibleSessions, memberRows } from "./queries";
import type { Params, StoreReader } from "./store";
import type { ReadCut, SessionKey } from "./types";

export interface ExperimentMembership extends SessionKey {
  experimentId: string;
  title: string | null;
  role: string | null;
  startedAt: number;
  endedAt: number | null;
  evidence: "experiment_path" | "trial_folder" | "issue_label";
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
const modernHost = "host = 'linux-experiments'";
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

export function experimentMembershipQuery(
  cut: ReadCut,
  legacy: LegacyExperimentConfig | undefined
) {
  const { from, to, observedAt = to } = cut;
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from >= to) {
    throw new RangeError("Use a nonempty source window with integer UTC milliseconds.");
  }
  if (!Number.isSafeInteger(observedAt))
    throw new RangeError("Use an integer source observation time.");

  const sql = `WITH candidates AS (
    SELECT host, session_id, title, role, started_at, ended_at,
      extract(ifNull(path, ''), '${modernPath}') AS experiment_id, 'experiment_path' AS evidence
    FROM (${latestVisibleSessions(["title", "role", "path", "started_at", "ended_at"], `${modernHost} AND ${inWindow}`, modernHost)})
    WHERE ${overlap}
    ${
      legacy === undefined
        ? ""
        : `UNION ALL
    SELECT host, session_id, title, role, started_at, ended_at,
      extract(substring(ifNull(cwd, ''), length(${legacyPrefix}) + 1), '${legacyTrial}') AS experiment_id,
      'trial_folder' AS evidence
    FROM (${latestVisibleSessions(["title", "role", "cwd", "started_at", "ended_at"], legacyHost, legacyHost)})
    WHERE ${overlap} AND startsWith(ifNull(cwd, ''), ${legacyPrefix})
      AND experiment_id != 'trials'`
    }
  )
  SELECT experiment_id AS experimentId, toString(host) AS host, session_id AS sessionId,
    nullIf(title, '') AS title, nullIf(toString(role), '') AS role,
    toUnixTimestamp64Milli(assumeNotNull(started_at)) AS startedAt,
    toUnixTimestamp64Milli(ended_at) AS endedAt, evidence
  FROM candidates
  WHERE experiment_id != ''`;
  const params: Params =
    legacy === undefined
      ? { from, to, observedAt }
      : { from, to, observedAt, legacyHost: legacy.host, legacyRoot: legacy.root };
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
});

function decodeMembership(raw: unknown): ExperimentMembership {
  const decoded = membership.safeParse(raw);
  if (!decoded.success)
    throw new Error("The activity store returned an invalid experiment membership row.");
  return decoded.data;
}

export function readExperimentMemberships(
  store: StoreReader,
  cut: ReadCut,
  legacy: LegacyExperimentConfig | undefined,
  signal: AbortSignal
): AsyncIterable<ExperimentMembership> {
  const { sql, params } = experimentMembershipQuery(cut, legacy);
  return store(sql, params, decodeMembership, signal);
}

const observed = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const experimentLabel = `^experiment:${experimentIdRule.source.slice(1)}`;

/**
 * The sessions of each project's experiment labels: the ties (the rows `memberships` keeps) of the
 * issues whose newest Dispatch snapshot before the observation carries `experiment:<id>`, picked as
 * the issues read picks a snapshot. A row's experiment is the label's key, `<KEY>/experiment:<id>`
 * (`experimentLabelKey`), so no experiment ID can name it. A session tied to two issues of one
 * label is one row with the span of both ties. A label whose ID breaks the experiment ID rule names
 * no experiment and gives no row.
 */
export function labelMembershipQuery(cut: ReadCut) {
  const { from, to, observedAt = to } = cut;
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from >= to) {
    throw new RangeError("Use a nonempty source window with integer UTC milliseconds.");
  }
  if (!Number.isSafeInteger(observedAt))
    throw new RangeError("Use an integer source observation time.");
  const sql = `WITH ties AS (
    SELECT issue_key, host, session_id, started_at, ended_at,
      coalesce(nullIf(toString(worker_role), ''), nullIf(role, '')) AS role
    ${memberRows}
  ), labelled AS (
    SELECT issue_key, project, label FROM (
      SELECT issue_key, argMax(toString(project), tuple(issued_at, event_id, written_at)) AS project,
        argMax(arrayFilter(l -> match(l, '${experimentLabel}'), JSONExtract(payload, 'labels', 'Array(String)')),
          tuple(issued_at, event_id, written_at)) AS labels
      FROM events.dispatch_events_public
      WHERE issue_key IN (SELECT issue_key FROM ties)
        AND type IN ('issue.created', 'issue.updated', 'issue.closed')
        AND written_at < ${observed} AND issued_at < ${upper}
      GROUP BY issue_key
    ) ARRAY JOIN labels AS label
  ), members AS (
    SELECT concat(l.project, '/', l.label) AS experiment_id, t.host AS host, t.session_id AS session_id,
      t.role AS role, t.started_at AS started_at, t.ended_at AS ended_at
    FROM ties AS t INNER JOIN labelled AS l ON t.issue_key = l.issue_key
  ), metadata AS (
    SELECT host, session_id, title FROM transcripts.sessions_latest
    WHERE (host, session_id) IN (SELECT host, session_id FROM members)
  )
  SELECT m.experiment_id AS experimentId, toString(m.host) AS host, m.session_id AS sessionId,
    nullIf(any(ifNull(s.title, '')), '') AS title, min(m.role) AS role,
    toUnixTimestamp64Milli(min(m.started_at)) AS startedAt,
    if(countIf(isNull(m.ended_at)) > 0, NULL, toUnixTimestamp64Milli(max(assumeNotNull(m.ended_at)))) AS endedAt,
    'issue_label' AS evidence
  FROM members AS m LEFT JOIN metadata AS s ON (m.host, m.session_id) = (s.host, s.session_id)
  GROUP BY m.experiment_id, m.host, m.session_id
  ORDER BY experimentId, host, sessionId`;
  return { sql, params: { from, to, observedAt, issueKeys: [] } satisfies Params };
}

export function readLabelMemberships(
  store: StoreReader,
  cut: ReadCut,
  signal: AbortSignal
): AsyncIterable<ExperimentMembership> {
  const { sql, params } = labelMembershipQuery(cut);
  return store(sql, params, decodeMembership, signal);
}
