import { z } from "zod";
import { latestVisibleSessions } from "../../sources/queries";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import {
  type AgentWorkLaunch,
  type AgentWorkSession,
  agentWorkMessagePositions,
  agentWorkQuarterMs,
  agentWorkSpawnResultPattern,
  agentWorkSql,
  readAgentWorkBatch,
} from "./source";

const {
  committed,
  visible,
  selected,
  selectedCall,
  within,
  millis,
  messageKind,
  compaction,
  receivedRoles,
  envelope,
} = agentWorkSql;
const since = "fromUnixTimestamp64Milli({previous:Int64}, 'UTC')";
const observed = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const imported = "(host, batch) IN (SELECT host, batch FROM imported_batches)";
const prior = "(host, batch) IN (SELECT host, batch FROM prior_batches)";
const importBatches = `SELECT host, batch FROM transcripts.loads FINAL WHERE host IN {hosts:Array(String)}
  AND loaded_at >= ${since} AND loaded_at < ${observed}`;
const oldBatches = `SELECT host, batch FROM transcripts.loads FINAL WHERE host IN {hosts:Array(String)}
  AND loaded_at < ${since}`;
const noAt = "CAST(NULL, 'Nullable(Int64)')";
const callAt = (prefix: string) => `if(${within(`${prefix}.1`)} AND ${prefix}.2 != 'user_shell',
  toUnixTimestamp64Milli(${prefix}.1), ${noAt})`;

const changePositions = `WITH imported_batches AS (${importBatches}), prior_batches AS (${oldBatches}),
  committed AS (${committed}), changed_calls AS (
    SELECT DISTINCT session_id, host, call_id FROM transcripts.tool_calls
    PREWHERE ${selectedCall}
    WHERE ${imported} AND call_id != ''
  ), call_versions AS (
    SELECT host, session_id AS sessionId, call_id,
      argMax((started_at, ifNull(tool, ''), raw_file, raw_line, ${imported}), (rev, batch)) AS currentCall,
      argMaxIf((started_at, ifNull(tool, '')), (rev, batch), ${prior}) AS previousCall,
      countIf(${prior}) > 0 AS hasPrevious
    FROM transcripts.tool_calls
    PREWHERE (session_id, host, call_id) IN (SELECT session_id, host, call_id FROM changed_calls)
    WHERE ${visible}
    GROUP BY host, sessionId, call_id
  ), prior_files AS (
    SELECT host, session_id AS sessionId, path, max(n_lines) AS previousLines
    FROM transcripts.sessions WHERE ${selected} AND ${prior}
      AND (host, session_id) IN (SELECT host, session_id FROM changed_calls)
    GROUP BY host, sessionId, path
  ), change_positions AS (
    SELECT v.host AS host, v.sessionId AS sessionId,
      arrayJoin([if(v.hasPrevious, ${callAt("v.previousCall")}, ${noAt}), ${callAt("v.currentCall")}]) AS changedAt,
      toUInt8(NOT v.hasPrevious AND (ifNull(p.previousLines, 0) = 0 OR v.currentCall.4 IS NULL
        OR v.currentCall.4 <= p.previousLines)) AS whole,
      toUInt8(0) AS launch, toUInt8(0) AS replay,
      toUInt8(v.currentCall.2 = 'task' OR (v.hasPrevious AND v.previousCall.2 = 'task')) AS launchEvidence
    FROM call_versions v LEFT JOIN prior_files p ON (v.host, v.sessionId, v.currentCall.3) = (p.host, p.sessionId, p.path)
    WHERE v.currentCall.5
    UNION ALL
    SELECT host, session_id AS sessionId, toUnixTimestamp64Milli(ts), 0, 0, 0, 0 FROM transcripts.usage
    WHERE ${selected} AND ${imported} AND ${within("ts")} AND role = 'assistant'
    UNION ALL
    SELECT host, session_id AS sessionId, toUnixTimestamp64Milli(ts), 0, 0, 1, 0 FROM transcripts.messages
    PREWHERE ${messageKind} AND ${selected}
    WHERE ${imported} AND ${within("ts")} AND ((${compaction}) OR (${receivedRoles} AND ${envelope})
      OR (role = 'inter_agent' AND position(text, '\\nMessage Type: MESSAGE\\n') > 0))
    UNION ALL
    SELECT host, session_id AS sessionId, ${noAt}, 0, 1, 0, 0 FROM transcripts.sessions
    WHERE ${selected} AND ${imported}
    UNION ALL
    SELECT host, session_id AS sessionId, ${noAt}, 0, 0, 0, 1 FROM transcripts.messages
    PREWHERE kind = 'tool_result' AND ${selected}
    WHERE ${imported} AND tool_name = 'task' AND tool_call_id IS NOT NULL
      AND match(text, '${agentWorkSpawnResultPattern}')
  )`;
const positions = `${changePositions}
  SELECT host, sessionId, minOrNull(changedAt) AS earliestAt, max(whole) AS wholeSession, max(launch) AS launchTouched
  FROM change_positions GROUP BY host, sessionId HAVING earliestAt IS NOT NULL OR wholeSession = 1 OR launchTouched = 1`;

const quarter = (at: string) => `intDiv(${at}, ${agentWorkQuarterMs}) * ${agentWorkQuarterMs}`;
const changeParts = `${changePositions}
  SELECT host, sessionId, ${quarter("changedAt")} AS partAt, minOrNull(changedAt) AS earliestAt,
    max(whole) AS wholeSession, max(launch) AS launchTouched, max(replay) AS replayTouched,
    max(launchEvidence) AS launchEvidenceTouched
  FROM change_positions GROUP BY host, sessionId, partAt
  HAVING partAt IS NOT NULL OR wholeSession = 1 OR launchTouched = 1 OR launchEvidenceTouched = 1`;

const nativeParts = `WITH committed AS (${committed})
  SELECT host, sessionId, ${quarter("at")} AS partAt FROM (
    SELECT host, session_id AS sessionId, ${millis("started_at")} AS at FROM transcripts.tool_calls
    PREWHERE ${selectedCall} AND ${within("started_at")} WHERE ${visible}
    UNION ALL
    SELECT host, session_id, ${millis("ts")} FROM transcripts.usage
    WHERE ${selected} AND ${visible} AND ${within("ts")} AND role = 'assistant'
    UNION ALL
    SELECT host, session_id, ${millis("ts")} FROM transcripts.messages
    PREWHERE ${messageKind} AND ${selected}
    WHERE ${visible} AND ${within("ts")} AND ((${compaction}) OR (${receivedRoles} AND ${envelope})
      OR (role = 'inter_agent' AND position(text, '\\nMessage Type: MESSAGE\\n') > 0))
    UNION ALL
    SELECT host, assumeNotNull(parent_session), ${millis("started_at")} FROM transcripts.sessions
    WHERE (host, assumeNotNull(parent_session)) IN (SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)})))
      AND ${visible} AND ${within("started_at")} AND notEmpty(parent_session) AND role != 'main'
  ) GROUP BY host, sessionId, partAt`;

const resetQuery = `WITH imported_batches AS (${importBatches})
  SELECT DISTINCT host, sessionId FROM (
    SELECT host, session_id AS sessionId FROM transcripts.resets FINAL
    WHERE host IN {hosts:Array(String)} AND ${imported}
    UNION ALL
    SELECT host, session_id AS sessionId FROM events.session_invalidations
    WHERE host IN {hosts:Array(String)} AND at >= ${since} AND at < ${observed}
  )`;

const childQuery = `SELECT host, session_id AS sessionId, assumeNotNull(parent_session) AS parentSession,
    ${millis("started_at")} AS at, toUnixTimestamp64Milli(ended_at) AS endedAt, title, role
  FROM (${latestVisibleSessions(["parent_session", "title", "role", "started_at", "ended_at"], selected, "host IN {hosts:Array(String)}")})
  WHERE ${within("started_at")} AND notEmpty(parent_session) AND role != 'main'`;

const archive = agentWorkMessagePositions(false)
  .replaceAll("{from:Int64}", "{archivedFrom:Int64}")
  .replaceAll("{to:Int64}", "{from:Int64}")
  .replaceAll("{observedAt:Int64}", "{previous:Int64}");
const replays = `SELECT retained.host AS host, retained.sessionId AS sessionId, min(retained.at) AS earliestAt
  FROM (${agentWorkMessagePositions(false)}) retained
  INNER JOIN (${archive}) retired ON (retired.host, retired.sessionId, retired.id) =
    (retained.host, retained.sessionId, retained.id)
  GROUP BY retained.host, retained.sessionId`;

const key = z.string().min(1);
const int = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.number().int());
const session = z.object({ host: key, sessionId: key });
const reset = session;
const position = session.extend({
  earliestAt: int.nullable(),
  wholeSession: z.union([z.literal(0), z.literal(1)]),
  launchTouched: z.union([z.literal(0), z.literal(1)]),
});
const nativePart = session.extend({ partAt: int });
const changePart = position.extend({
  partAt: int.nullable(),
  replayTouched: z.union([z.literal(0), z.literal(1)]),
  launchEvidenceTouched: z.union([z.literal(0), z.literal(1)]),
});
const child = session.extend({
  parentSession: key,
  at: int,
  endedAt: int.nullable(),
  title: z.string().nullable(),
  role: z.string().nullable(),
});
const replay = session.extend({ earliestAt: int });

const parse =
  <S extends z.ZodType>(schema: S) =>
  (raw: unknown): z.output<S> => {
    const parsed = schema.safeParse(raw);
    if (!parsed.success)
      throw new Error("The transcript store returned an invalid Agent work revision row.");
    return parsed.data;
  };

const width = 256;

export async function* readAgentWorkChanges(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
) {
  if (cut.previous === null || cut.previous >= (cut.observedAt ?? cut.to)) return;
  for (let from = 0; from < keys.length; from += width)
    yield* readAgentWorkBatch(
      store,
      positions,
      parse(position),
      keys.slice(from, from + width),
      cut,
      signal,
      null,
      { previous: cut.previous }
    );
}

/** Finds the UTC quarters touched by newly observed facts and their previous versions. */
export async function* readAgentWorkChangeParts(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
) {
  if (cut.previous === null || cut.previous >= (cut.observedAt ?? cut.to)) return;
  for (let from = 0; from < keys.length; from += width)
    yield* readAgentWorkBatch(
      store,
      changeParts,
      parse(changePart),
      keys.slice(from, from + width),
      cut,
      signal,
      null,
      { previous: cut.previous }
    );
}

/** Locates possible native facts by UTC quarter for newly admitted sessions. */
export async function* readAgentWorkNativeParts(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
) {
  for (let from = 0; from < keys.length; from += width)
    yield* readAgentWorkBatch(
      store,
      nativeParts,
      parse(nativePart),
      keys.slice(from, from + width),
      cut,
      signal,
      null
    );
}

export async function* readAgentWorkResets(
  store: StoreReader,
  cut: ReadCut,
  hosts: readonly string[],
  signal: AbortSignal
) {
  if (!hosts.length || cut.previous === null || cut.previous >= (cut.observedAt ?? cut.to)) return;
  for await (const row of store(
    resetQuery,
    { hosts, previous: cut.previous, observedAt: cut.observedAt ?? cut.to },
    parse(reset),
    signal
  )) {
    signal.throwIfAborted();
    yield row;
  }
}

export async function* readAgentWorkChangedLaunches(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
): AsyncGenerator<AgentWorkLaunch> {
  for (let from = 0; from < keys.length; from += width) {
    for await (const row of readAgentWorkBatch(
      store,
      childQuery,
      parse(child),
      keys.slice(from, from + width),
      cut,
      signal,
      ({ at }) => at
    ))
      yield {
        host: row.host,
        sessionId: row.parentSession,
        childSession: row.sessionId,
        at: row.at,
        endedAt: row.endedAt,
        name: row.title || row.role || "Unknown subagent",
        role: row.role,
      };
  }
}

export async function* readAgentWorkExpiredReplays(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  archivedFrom: number,
  signal: AbortSignal
) {
  if (cut.previous === null || cut.from <= archivedFrom || cut.from >= cut.to) return;
  for (let from = 0; from < keys.length; from += width)
    yield* readAgentWorkBatch(
      store,
      replays,
      parse(replay),
      keys.slice(from, from + width),
      cut,
      signal,
      ({ earliestAt }) => earliestAt,
      { archivedFrom, previous: cut.previous }
    );
}
