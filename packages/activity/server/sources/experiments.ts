import { createHash } from "node:crypto";
import { z } from "zod";
import { sessionRowsAtCut } from "./queries";
import { defaultSpanView, spanExperimentQuery } from "./spans";
import { type Params, partsWithinFieldLimit, type StoreReader } from "./store";
import type { ReadCut, SessionKey, SessionRowNote } from "./types";

export interface ExperimentMembership extends SessionKey {
  experimentId: string;
  title: string | null;
  role: string | null;
  startedAt: number;
  endedAt: number | null;
  evidence: "experiment_path" | "experiment_repository" | "trial_folder" | "experiment_tag";
  approximate?: true;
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
// A Legion issue pod works in `/legion/workspaces/<owner>/<repository>/<issue>`. A Linux experiment
// is a repository named `linux-exp-…`, so a session working in one belongs to that experiment.
const workspaceHost = "startsWith(host, 'legion-')";
const workspaceRows = `${workspaceHost} AND startsWith(ifNull(cwd, ''), '/legion/workspaces/') AND ${inWindow}`;
const workspacePath = "^/legion/workspaces/[A-Za-z0-9_.-]+/(linux-exp-[a-z0-9-]+)/";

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
    UNION ALL
    SELECT host, session_id, title, role, started_at, ended_at,
      if(${overlap}, extract(ifNull(cwd, ''), '${workspacePath}'), '') AS experiment_id,
      'experiment_repository' AS evidence, row_state
    FROM (${committed(["title", "role", "cwd", "started_at", "ended_at"], workspaceHost, `${workspaceRows} AND match(ifNull(cwd, ''), '${workspacePath}')`)})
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
  evidence: z.enum(["experiment_path", "experiment_repository", "trial_folder"]),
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
