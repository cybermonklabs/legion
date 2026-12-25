import { z } from "zod";
import { latestVisibleSessions } from "../../sources/queries";
import { type Params, type StoreReader, StoreResponseError } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import {
  boundCommand,
  boundedCommandCategory,
  commandCategory,
  deliveryFunctions,
} from "./compact-sql";

export type AgentWorkSession = readonly [host: string, sessionId: string];

export interface AgentWorkKeys {
  allSessions: readonly AgentWorkSession[];
  changedSessions: readonly AgentWorkSession[];
  previousGeneration?: string | null;
  previousTo?: number | null;
}

const agentWorkBatchSize = 256;
const batchExecutionSeconds = 30;
export const agentWorkQuarterMs = 900_000;
export const agentWorkPartMs = 3_600_000;
const eventFrom = "fromUnixTimestamp64Milli({from:Int64}, 'UTC')";
const eventTo = "fromUnixTimestamp64Milli({to:Int64}, 'UTC')";
const observation = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const pairs = "(SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)})))";
const callPairs = "(SELECT arrayJoin(arrayZip({sessions:Array(String)}, {hosts:Array(String)})))";
const selected = `(host, session_id) IN ${pairs}`;
const selectedParent = `(host, assumeNotNull(parent_session)) IN ${pairs}`;
const selectedCall = `(session_id, host) IN ${callPairs}`;
const committed = `SELECT host, batch FROM transcripts.loads FINAL
  WHERE host IN {hosts:Array(String)} AND loaded_at < ${observation}`;
const visible = "(host, batch) IN (SELECT host, batch FROM committed)";
const receivedRoles =
  "role IN ('user', 'user:agent', 'developer:harness', 'custom:envoy-message', 'custom:irc:incoming')";
const envelope = `(startsWith(text, 'envoy:\\n') OR startsWith(text, '<irc') OR
  (role = 'developer:harness' AND position(text, '\\nenvoy:\\n') > 0))`;
const compaction = "kind = 'system' AND role = 'compaction'";
const messageKind = "kind IN ('user', 'system', 'developer')";
const within = (column: string) => `${column} >= ${eventFrom} AND ${column} < ${eventTo}`;
const millis = (column: string) => `toUnixTimestamp64Milli(assumeNotNull(${column}))`;
const nativeId = (fields: string) => `hex(SHA256(toJSONString((${fields}))))`;
const messageId = nativeId(
  "raw_file, raw_line, toString(role), toString(kind), source_entry_id, source_entry_row"
);

export const agentWorkSql = {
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
};
const noText = "CAST(NULL, 'Nullable(String)')";

function callQuery(evidence: boolean, addition = eventFrom) {
  const duration =
    "if(isFinite(duration_s) AND duration_s >= 0, toInt64(round(duration_s * 1000)), NULL)";
  const detail = evidence
    ? "substringUTF8(command, 1, 1000), substringUTF8(intent, 1, 1000), raw_file, ifNull(raw_line, 0)"
    : boundCommand("command");
  const result = evidence
    ? "chosen.5 AS command, chosen.6 AS intent, chosen.7 AS file, chosen.8 AS line"
    : "chosen.5 AS bounded";
  return `WITH committed AS (${committed}), candidates AS (
      SELECT DISTINCT session_id, host, call_id FROM transcripts.tool_calls
      PREWHERE ${selectedCall} AND started_at >= ${addition} AND started_at < ${eventTo}
      WHERE ${visible} AND call_id != '' ${evidence ? "AND ({callId:String} = '' OR call_id = {callId:String})" : ""}
    )
    SELECT host, sessionId, id, ${millis("chosen.1")} AS at,
      chosen.3 AS tool, chosen.4 AS durationMs, ${result}
    FROM (
      SELECT host, session_id AS sessionId, call_id AS id,
        argMax((started_at, ifNull(toString(tool), '') = 'user_shell', toString(tool), ${duration}, ${detail}), (rev, batch)) AS chosen
      FROM transcripts.tool_calls
      PREWHERE (session_id, host, call_id) IN (SELECT session_id, host, call_id FROM candidates)
      WHERE ${visible}
      GROUP BY host, sessionId, id
    ) WHERE ${within("chosen.1")} AND NOT chosen.2`;
}

function usageQuery(addition = eventFrom) {
  return `WITH committed AS (${committed})
  SELECT host, sessionId, at, id, chosen.1 AS model, chosen.2 AS outputTokens
  FROM (
    SELECT host, session_id AS sessionId, ${millis("ts")} AS at,
      ${nativeId("raw_file, raw_line")} AS id,
      argMax((toString(model), output_tokens), batch) AS chosen
    FROM transcripts.usage
    WHERE ${selected} AND ts >= ${addition} AND ts < ${eventTo} AND role = 'assistant' AND ${visible}
    GROUP BY host, sessionId, at, id
  )`;
}

const durationNull = "CAST(NULL, 'Nullable(Int64)')";
const messagePieces = `if(startsWith(text, 'envoy:\\n') OR
  (role = 'developer:harness' AND position(text, '\\nenvoy:\\n') > 0),
  arrayMap(x -> concat('envoy:\\n', substringUTF8(x, 1, 1600)), arraySlice(splitByString('\\nenvoy:\\n', concat('\\n', text)), 2)),
  [substringUTF8(text, 1, 1600)])`;
export function agentWorkMessagePositions(evidence: boolean) {
  const mapped = evidence
    ? "tuple(capturedFact(piece, toString(role), session_id), piece)"
    : "capturedFact(piece, toString(role), session_id)";
  const tuple = evidence ? "fragment.1" : "fragment";
  const member = (position: number) => `tupleElement(${tuple}, ${position})`;
  return `WITH committed AS (${committed}), ${deliveryFunctions}, native AS (
      SELECT host, session_id AS sessionId, ${millis("ts")} AS at, ${messageId} AS nativeId,
        argMin(arrayMap(piece -> ${mapped}, ${messagePieces}), (seq, -toInt64(batch))) AS facts
      FROM transcripts.messages
      PREWHERE ${messageKind} AND ${selected}
      WHERE ${within("ts")} AND ${visible} AND ((${compaction}) OR (${receivedRoles} AND ${envelope})
        OR (role = 'inter_agent' AND position(text, '\\nMessage Type: MESSAGE\\n') > 0))
      GROUP BY host, sessionId, at, nativeId
    )
    SELECT host, sessionId, receipt.1 AS at, eventId AS id, receipt.2 AS kind, receipt.3 AS name,
      ${durationNull} AS durationMs, ${durationNull} AS outputTokens,
      nullIf(receipt.4, '') AS peerSession, nullIf(receipt.5, '') AS channel
      ${evidence ? ", receipt.6 AS piece" : ""}
    FROM (
      SELECT host, sessionId,
        multiIf(${member(5)} = 'compaction', concat('compaction-', nativeId),
          notEmpty(${member(1)}), concat('message-envoy-', ${member(1)}, '-0'),
          ${member(4)} IN ('envoy', 'envoy-agent', 'dispatch-relay'), concat('message-', nativeId, '-', toString(ordinal), '-0'),
          concat('message-', nativeId, '-', toString(ordinal))) AS eventId,
        argMin((at, ${member(5)}, ${member(2)}, ${member(3)}, ${member(4)}${evidence ? ", fragment.2" : ""}),
          (at, nativeId, ordinal)) AS receipt
      FROM native ARRAY JOIN facts AS fragment, arrayEnumerate(facts) AS ordinal
      WHERE notEmpty(${member(5)})
      GROUP BY host, sessionId, eventId
    )`;
}

const addition = "fromUnixTimestamp64Milli({bucketFrom:Int64}, 'UTC')";
const quarterAt = `at - modulo(modulo(at, ${agentWorkQuarterMs}) + ${agentWorkQuarterMs}, ${agentWorkQuarterMs})`;
const nonCommandFacts = `
    SELECT host, sessionId, at, 'model' AS kind, coalesce(nullIf(model, ''), 'Unknown model') AS name,
      ${durationNull} AS durationMs, outputTokens, ${noText} AS peerSession, ${noText} AS channel
    FROM (${usageQuery(addition)})
    UNION ALL
    SELECT host, sessionId, at, kind, name, durationMs, outputTokens, peerSession, channel FROM (${agentWorkMessagePositions(false)})`;

function commandTallies(window: string) {
  return `SELECT tally.2 AS host, tally.3 AS sessionId, tally.4 AS bucketAt,
    'command' AS kind, tally.1 AS name, sum(tally.5) AS count, sum(tally.6) AS timed,
    sumOrNull(tally.7) AS durationMs, ${durationNull} AS outputTokens,
    ${noText} AS channel, ${noText} AS peerSession, min(tally.8) AS firstAt, max(tally.9) AS lastAt
  FROM (
    SELECT arrayMap(label -> arrayMap(bucket -> tupleConcat(tuple(label), bucket), tallies),
      [${boundedCommandCategory("tool", "bounded")}])[1] AS namedTallies
    FROM (
      SELECT tool, bounded, groupArray((host, sessionId, bucketAt, starts, timed, durationMs, firstAt, lastAt)) AS tallies
      FROM (
        SELECT host, sessionId, ${quarterAt} AS bucketAt, tool, bounded,
          count() AS starts, count(c.durationMs) AS timed, sumOrNull(c.durationMs) AS durationMs,
          min(at) AS firstAt, max(at) AS lastAt
        FROM (${callQuery(false, addition)}) AS c
        WHERE ${window}
        GROUP BY host, sessionId, bucketAt, tool, bounded
      )
      GROUP BY tool, bounded
    )
  ) ARRAY JOIN namedTallies AS tally
  GROUP BY host, sessionId, bucketAt, name`;
}

function aggregateQuery(suffixes: boolean) {
  const window = `at >= {bucketFrom:Int64}${suffixes ? " AND at >= mapFromArrays({sessions:Array(String)}, {suffixes:Array(Int64)})[sessionId]" : ""}`;
  return `${commandTallies(window)}
  UNION ALL
  SELECT host, sessionId, ${quarterAt} AS bucketAt,
    kind, name, count() AS count, count(f.durationMs) AS timed, sumOrNull(f.durationMs) AS durationMs,
    sumOrNull(f.outputTokens) AS outputTokens, channel,
    if(uniqExact(f.peerSession) = 1 AND count(f.peerSession) = count(), any(f.peerSession), NULL) AS peerSession,
    min(at) AS firstAt, max(at) AS lastAt
  FROM (${nonCommandFacts}) AS f
  WHERE ${window}
  GROUP BY host, sessionId, bucketAt, kind, name, channel`;
}

const childSelection = `WITH committed AS (${committed}), candidate AS (
    SELECT DISTINCT host, session_id FROM transcripts.sessions
    WHERE host IN {hosts:Array(String)} AND ${selectedParent} AND ${within("started_at")} AND ${visible}
  )
  SELECT host, session_id, parent_session, title, role, format, path, started_at, ended_at
  FROM (${latestVisibleSessions(["parent_session", "title", "role", "format", "path", "started_at", "ended_at"], "(host, session_id) IN (SELECT host, session_id FROM candidate)", "host IN {hosts:Array(String)}")})
  WHERE ${within("started_at")} AND ${selectedParent} AND notEmpty(parent_session) AND role != 'main'`;

const children = `SELECT host, assumeNotNull(parent_session) AS sessionId, ${millis("started_at")} AS at,
    session_id AS id, title, role, toString(format) AS format, toUnixTimestamp64Milli(ended_at) AS endedAt,
    nullIf(if(format = 'omp', extract(path, '([^/]+)[.]jsonl$'), ''), '') AS job
  FROM (${childSelection})`;

export const agentWorkSpawnResultPattern =
  "(?m)^Spawned agent `([^`\\r\\n]+)` \\\\(job `([^`\\r\\n]+)`\\\\)\\\\.?[ \\\\t]*$";
const linkedLaunchKinds = `WITH committed AS (${committed}), agent_work_selected_jobs AS (
    SELECT target.1 AS host, target.2 AS sessionId, target.3 AS job, target.4 AS fromAt
    FROM (
      SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)}, {jobs:Array(String)}, {jobFrom:Array(Int64)})) AS target
    )
  ), results AS (
    SELECT host, session_id AS sessionId, assumeNotNull(tool_call_id) AS callId, ts,
      part[1] AS taskName, part[2] AS job
    FROM (
      SELECT host, session_id, tool_call_id, ts, text
      FROM transcripts.messages PREWHERE ${selected}
      WHERE tool_name = 'task' AND kind = 'tool_result' AND tool_call_id IS NOT NULL
        AND ts >= ${eventFrom} - INTERVAL 6 HOUR AND ts < ${observation} AND ${visible}
    ) ARRAY JOIN extractAllGroupsVertical(text, '${agentWorkSpawnResultPattern}') AS part
  ), receipts AS (
    SELECT DISTINCT r.host AS host, r.sessionId AS sessionId, r.callId AS callId,
      r.taskName AS taskName, r.job AS job, j.fromAt AS fromAt
    FROM results r INNER JOIN agent_work_selected_jobs j USING (host, sessionId, job)
    WHERE r.ts >= fromUnixTimestamp64Milli(j.fromAt, 'UTC') - INTERVAL 6 HOUR
  ), calls AS (
    SELECT host, session_id AS sessionId, call_id AS callId,
      argMax((command, toString(tool)), (rev, batch)) AS chosen
    FROM transcripts.tool_calls
    PREWHERE (session_id, host, call_id) IN (SELECT sessionId, host, callId FROM receipts)
    WHERE ${visible}
    GROUP BY host, sessionId, callId
  ), tasks AS (
    SELECT host, sessionId, callId, JSONExtractString(item, 'name') AS taskName,
      JSONExtractString(item, 'agent') AS kind
    FROM calls ARRAY JOIN JSONExtractArrayRaw(ifNull(chosen.1, ''), 'tasks') AS item
    WHERE chosen.2 = 'task'
  )
  SELECT r.host AS host, r.sessionId AS sessionId, r.job AS job, r.fromAt AS fromAt, any(t.kind) AS kind
  FROM receipts r INNER JOIN tasks t USING (host, sessionId, callId, taskName)
  GROUP BY r.host, r.sessionId, r.job, r.fromAt
  HAVING uniqExact((r.callId, r.taskName, t.kind)) = 1
    AND match(any(t.kind), '^[A-Za-z0-9][A-Za-z0-9_.-]{0,79}$')`;

const brief = `WITH committed AS (${committed})
  SELECT nullIf(argMin(substringUTF8(text, 1, 1000),
      (role NOT IN ('user', 'user:agent', 'inter_agent'), ts, seq)), '') AS detail
  FROM transcripts.messages
  PREWHERE kind IN ('user', 'system') AND ${selected}
  WHERE ${within("ts")} AND ${visible}
    AND ((role IN ('user:agent', 'user', 'task_context') AND NOT ${envelope})
      OR (role = 'inter_agent' AND position(text, '\\nMessage Type: NEW_TASK\\n') > 0))
    AND text != ''`;

const returned = `WITH committed AS (${committed})
  SELECT host, sessionId, at, id, origin, captured AS text FROM (
    SELECT host, session_id AS sessionId, ${millis("ts")} AS at, ${messageId} AS id, toString(role) AS origin,
      argMin(substringUTF8(text, 1, 100000), (seq, -toInt64(batch))) AS captured
    FROM transcripts.messages
    PREWHERE kind IN ('system', 'tool_result') AND ${selected}
    WHERE ${within("ts")} AND ${visible} AND (
      (role = 'codex:item:SubAgentActivity' AND JSONExtractString(text, 'agent_thread_id') != '')
      OR (role = 'inter_agent' AND position(text, '\\nMessage Type: FINAL_ANSWER\\n') > 0)
      OR ((role = 'custom:async-result' OR tool_name IN ('task', 'wait')) AND position(text, '<task-result ') > 0)
    )
    GROUP BY host, sessionId, at, id, origin
  )`;

const neighbors = `WITH committed AS (${committed}), timeline AS (
    SELECT host, session_id AS sessionId, ${millis("ts")} AS at, ${messageId} AS id,
      raw_file AS file, raw_line AS line, (${compaction}) AS compact,
      nullIf(substringUTF8(text, 1, 600), '') AS action
    FROM transcripts.messages
    PREWHERE kind IN ('assistant', 'system') AND ${selected}
    WHERE ${within("ts")} AND ${visible} AND ((${compaction}) OR (kind = 'assistant' AND role = 'assistant' AND text != ''))
    UNION ALL
    SELECT host, sessionId, at, id, file, line, false AS compact,
      substringUTF8(coalesce(nullIf(command, ''), nullIf(intent, ''), if(chosenTool = '', NULL, chosenTool)), 1, 600) AS action
    FROM (SELECT host, sessionId, at, id, file, line, command, intent, tool AS chosenTool FROM (${callQuery(true)}))
  )
  SELECT host, sessionId, at, id, before.1 AS beforeAt, before.2 AS beforeText,
    after.1 AS afterAt, after.2 AS afterText
  FROM (
    SELECT host, sessionId, at, id, compact,
      argMaxIf((toNullable(at), action), (at, file, line, id), NOT compact AND action IS NOT NULL)
        OVER (PARTITION BY host, sessionId ORDER BY at, file, line, id ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS before,
      argMinIf((toNullable(at), action), (at, file, line, id), NOT compact AND action IS NOT NULL)
        OVER (PARTITION BY host, sessionId ORDER BY at, file, line, id ROWS BETWEEN 1 FOLLOWING AND UNBOUNDED FOLLOWING) AS after
    FROM timeline
  ) WHERE compact GROUP BY host, sessionId, at, id, beforeAt, beforeText, afterAt, afterText`;

const key = z.string().min(1);
const text = z.string().nullable();
const integer = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.number().int());
const value = integer.nullable();
const session = z.object({ host: key, sessionId: key });
const row = session.extend({ at: integer, id: key });
const child = row.extend({
  title: text,
  role: text,
  format: key,
  endedAt: value,
  job: text.optional(),
});
const launchKind = session.extend({ job: key, fromAt: integer, kind: key });
const returnedRow = row.extend({ origin: key, text: z.string() });
const neighborhood = row.extend({
  beforeAt: value,
  beforeText: text,
  afterAt: value,
  afterText: text,
});

const evidenceKind = z.enum(["command", "model", "subagent", "message", "compaction"]);
const bucketKind = evidenceKind.exclude(["subagent"]);
const aggregate = z
  .strictObject({
    ...session.shape,
    bucketAt: integer,
    kind: bucketKind,
    name: key,
    count: integer,
    timed: integer,
    durationMs: value,
    outputTokens: value,
    channel: text,
    peerSession: text,
    firstAt: integer,
    lastAt: integer,
  })
  .refine(
    ({ bucketAt, count, timed, firstAt, lastAt, kind, channel }) =>
      bucketAt % agentWorkQuarterMs === 0 &&
      count > 0 &&
      timed >= 0 &&
      timed <= count &&
      firstAt >= bucketAt &&
      firstAt <= lastAt &&
      lastAt < bucketAt + agentWorkQuarterMs &&
      (kind === "message" ? channel !== null : channel === null)
  );

export type AgentWorkAggregate = z.infer<typeof aggregate>;
export type AgentWorkLaunch = {
  host: string;
  sessionId: string;
  childSession: string;
  at: number;
  endedAt: number | null;
  name: string;
  role: string | null;
  agentKind?: string;
};

export interface AgentWorkEvidence {
  detail: string | null;
  result: string | null;
  before: { at: number; text: string } | null;
  after: { at: number; text: string } | null;
}

export type AgentWorkEvidenceKey = z.infer<typeof row> & {
  kind: z.infer<typeof evidenceKind>;
  childSession?: string | null;
};

function bindings(keys: readonly AgentWorkSession[], cut: ReadCut) {
  return {
    hosts: keys.map(([host]) => host),
    sessions: keys.map(([, sessionId]) => sessionId),
    from: cut.from,
    to: cut.to,
    observedAt: cut.observedAt ?? cut.to,
  };
}

export function sessionKey(host: string, sessionId: string) {
  return JSON.stringify([host, sessionId]);
}

function batched(keys: readonly AgentWorkSession[], size: number) {
  return Array.from({ length: Math.ceil(keys.length / size) }, (_, i) =>
    keys.slice(i * size, (i + 1) * size)
  );
}

function decode<S extends z.ZodType>(schema: S) {
  return (raw: unknown): z.output<S> => {
    const parsed = schema.safeParse(raw);
    if (!parsed.success)
      throw new Error("The transcript store returned an invalid Agent work row.");
    return parsed.data;
  };
}

function checkKey(row: z.infer<typeof session>, keys: Set<string>) {
  if (!keys.has(sessionKey(row.host, row.sessionId)))
    throw new Error("The transcript store returned a session outside the Agent work batch.");
}

async function* facts<T extends z.infer<typeof session>>(
  store: StoreReader,
  sql: string,
  parse: (raw: unknown) => T,
  batch: readonly AgentWorkSession[],
  cut: ReadCut,
  signal: AbortSignal,
  range: ((row: T) => number) | null,
  parameters: Params | ((keys: readonly AgentWorkSession[]) => Params) = {}
): AsyncGenerator<T> {
  const expected = new Set(batch.map(([host, id]) => sessionKey(host, id)));
  let yielded = false;
  try {
    for await (const entry of store(
      sql,
      {
        ...bindings(batch, cut),
        ...(typeof parameters === "function" ? parameters(batch) : parameters),
      },
      parse,
      signal,
      batchExecutionSeconds
    )) {
      signal.throwIfAborted();
      checkKey(entry, expected);
      if (range && (range(entry) < cut.from || range(entry) >= cut.to))
        throw new Error("The transcript store returned Agent work outside the event window.");
      yielded = true;
      yield entry;
    }
  } catch (failure) {
    if (
      yielded ||
      signal.aborted ||
      !(failure instanceof StoreResponseError) ||
      (failure.clickHouseCode !== 159 && failure.clickHouseCode !== 241)
    )
      throw failure;
    if (batch.length === 1)
      throw new Error("One Agent work session exceeded the transcript query budget.", {
        cause: failure,
      });
    const midpoint = Math.floor(batch.length / 2);
    yield* facts(store, sql, parse, batch.slice(0, midpoint), cut, signal, range, parameters);
    yield* facts(store, sql, parse, batch.slice(midpoint), cut, signal, range, parameters);
  }
}

export { facts as readAgentWorkBatch };

const nativeInterAgent =
  /^(\S+) -> (\S+)\nMessage Type: (MESSAGE|FINAL_ANSWER|NEW_TASK)\nTask name: ([^\n]+)\nSender: ([^\n]+)\nPayload:\n([\s\S]*)$/;

/** Streams closed UTC quarter-hour counts for bounded host-qualified session batches. */
export async function* readAgentWork(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal,
  options: { batchSize?: number; bucketFrom?: number; suffixes?: ReadonlyMap<string, number> } = {}
): AsyncGenerator<AgentWorkAggregate> {
  const byHost = new Map<string, AgentWorkSession[]>();
  for (const pair of keys) {
    const matches = byHost.get(pair[0]);
    if (matches) matches.push(pair);
    else byHost.set(pair[0], [pair]);
  }
  const floor = options.bucketFrom ?? cut.from;
  const suffixes = options.suffixes;
  for (const hostKeys of byHost.values()) {
    for (const batch of batched(hostKeys, options.batchSize ?? agentWorkBatchSize)) {
      const rows = facts(
        store,
        aggregateQuery(suffixes !== undefined),
        decode(aggregate),
        batch,
        cut,
        signal,
        ({ bucketAt }) => bucketAt,
        suffixes
          ? (pairs) => {
              const starts = pairs.map(([host, id]) => suffixes.get(sessionKey(host, id)) ?? floor);
              return { bucketFrom: Math.min(...starts), suffixes: starts };
            }
          : { bucketFrom: floor }
      );
      for await (const row of rows) {
        if (row.bucketAt < (suffixes?.get(sessionKey(row.host, row.sessionId)) ?? floor))
          throw new Error(
            "The transcript store returned a quarter before the Agent work replacement."
          );
        yield row;
      }
    }
  }
}

function launchReceiptFloor(from: number, at: number) {
  return Math.max(from, Math.floor(at / agentWorkPartMs) * agentWorkPartMs);
}

async function readLaunchKinds(
  store: StoreReader,
  cut: ReadCut,
  launches: readonly z.infer<typeof child>[],
  signal: AbortSignal
) {
  const distinct = new Map<
    string,
    { host: string; sessionId: string; job: string; from: number } | null
  >();
  for (const { host, sessionId, job, at } of launches) {
    if (!job) continue;
    const from = launchReceiptFloor(cut.from, at);
    const key = JSON.stringify([host, sessionId, job, from]);
    distinct.set(key, distinct.has(key) ? null : { host, sessionId, job, from });
  }
  const targets = [...distinct.values()].filter((launch) => launch !== null);
  const kinds = new Map<string, string>();
  for (let i = 0; i < targets.length; i += agentWorkBatchSize) {
    const batch = targets.slice(i, i + agentWorkBatchSize);
    const expected = new Set(
      batch.map(({ host, sessionId, job, from }) => JSON.stringify([host, sessionId, job, from]))
    );
    for await (const linked of store(
      linkedLaunchKinds,
      {
        ...bindings(
          batch.map(({ host, sessionId }) => [host, sessionId]),
          cut
        ),
        jobs: batch.map(({ job }) => job),
        jobFrom: batch.map(({ from }) => from),
      },
      decode(launchKind),
      signal,
      batchExecutionSeconds
    )) {
      const key = JSON.stringify([linked.host, linked.sessionId, linked.job, linked.fromAt]);
      if (!expected.delete(key))
        throw new Error("The transcript store returned an unexpected Agent work launch kind.");
      kinds.set(key, linked.kind);
    }
  }
  return kinds;
}

/** Streams recorded launches and identifies a kind only when the launch call records one. */
export async function* readSubagentWork(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
): AsyncGenerator<AgentWorkLaunch> {
  for (const batch of batched(keys, 256)) {
    const launches = await Array.fromAsync(
      facts(store, children, decode(child), batch, cut, signal, ({ at }) => at)
    );
    const kinds = await readLaunchKinds(store, cut, launches, signal);
    for (const launch of launches) {
      const from = launchReceiptFloor(cut.from, launch.at);
      const agentKind = kinds.get(
        JSON.stringify([launch.host, launch.sessionId, launch.job, from])
      );
      yield {
        host: launch.host,
        sessionId: launch.sessionId,
        at: launch.at,
        endedAt: launch.endedAt,
        childSession: launch.id,
        name: launch.title || launch.role || "Unknown subagent",
        role: launch.role,
        ...(agentKind === undefined ? {} : { agentKind }),
      };
    }
  }
}

const detailRow = z.strictObject({ detail: text });
const codexThread = z.object({ agent_thread_id: key, agent_path: key });

async function* evidenceRows<S extends z.ZodType>(
  store: StoreReader,
  sql: string,
  schema: S,
  params: Params,
  signal: AbortSignal
) {
  for await (const item of store(sql, params, decode(schema), signal)) {
    signal.throwIfAborted();
    yield item;
  }
}

export interface AgentWorkBucketRequest {
  host: string;
  sessionId: string;
  bucketAt: number;
  kind: z.infer<typeof bucketKind>;
  name: string;
  channel: string | null;
  after: { at: number; id: string } | null;
  limit: number;
}

export interface AgentWorkEvidenceEntry extends AgentWorkEvidence {
  at: number;
  id: string;
}

const evidenceEntry = z.object({ at: integer, id: key, piece: text });
const boundedBucketRequest = z.strictObject({
  ...session.shape,
  bucketAt: integer,
  kind: bucketKind,
  name: key,
  channel: text,
  after: z.object({ at: integer, id: key }).nullable(),
  limit: z.number().int().min(1).max(201),
});

/** Reads raw evidence for one authorized recipient and one completed UTC quarter hour. */
export async function readAgentWorkBucketEvidence(
  store: StoreReader,
  cut: ReadCut,
  requested: AgentWorkBucketRequest,
  signal: AbortSignal
): Promise<{ rows: AgentWorkEvidenceEntry[]; next: { at: number; id: string } | null }> {
  signal.throwIfAborted();
  const { host, sessionId, bucketAt, kind, name, channel, after, limit } =
    boundedBucketRequest.parse(requested);
  const bucketEnd = bucketAt + agentWorkQuarterMs;
  const completeFrom = Math.ceil(cut.from / agentWorkQuarterMs) * agentWorkQuarterMs;
  const completeTo =
    Math.floor(Math.min(cut.to, cut.observedAt ?? cut.to) / agentWorkQuarterMs) *
    agentWorkQuarterMs;
  if (
    bucketAt % agentWorkQuarterMs !== 0 ||
    bucketAt < completeFrom ||
    bucketEnd > completeTo ||
    (kind === "message") !== (channel !== null) ||
    (after && (after.at < bucketAt || after.at >= bucketEnd))
  )
    return { rows: [], next: null };
  const parent = [[host, sessionId]] as const;
  let sources: string;
  if (kind === "command") {
    sources = `SELECT at, concat('command-', id) AS id, ${commandCategory} AS name,
      coalesce(nullIf(command, ''), intent) AS piece
      FROM (${callQuery(true, addition)})`;
  } else if (kind === "model") {
    sources = `SELECT at, concat('model-', id) AS id, coalesce(nullIf(model, ''), 'Unknown model') AS name,
      ${noText} AS piece FROM (${usageQuery(addition)})`;
  } else {
    sources = `SELECT at, id, name, piece FROM (${agentWorkMessagePositions(true)})
      WHERE kind = {kind:String} AND ifNull(channel, '') = {channel:String}`;
  }
  const params = {
    ...bindings(parent, cut),
    from: completeFrom,
    to: bucketEnd,
    bucketFrom: bucketAt,
    callId: "",
    kind,
    name,
    channel: channel ?? "",
    hasAfter: after ? 1 : 0,
    afterAt: after?.at ?? 0,
    afterId: after?.id ?? "",
    limit,
  };
  const selected = `SELECT at, id, piece FROM (${sources})
    WHERE name = {name:String} AND at >= {bucketFrom:Int64} AND at < {to:Int64}
      AND ({hasAfter:UInt8} = 0 OR (at, id) < ({afterAt:Int64}, {afterId:String}))
    ORDER BY at DESC, id DESC LIMIT {limit:UInt32}`;
  const rows: AgentWorkEvidenceEntry[] = [];
  for await (const { at, id, piece } of evidenceRows(
    store,
    selected,
    evidenceEntry,
    params,
    signal
  )) {
    let detail = piece;
    if (detail !== null && kind === "message") {
      if (detail.startsWith("envoy:\n")) {
        const body = detail.slice("envoy:\n".length);
        detail = /^ {2}(?:summary|message): ([^\n]+)$/m.exec(body)?.[1] ?? body.trim();
      } else if (channel === "codex-agent") {
        detail = nativeInterAgent.exec(detail)?.[6] ?? null;
      }
    }
    rows.push({
      at,
      id,
      detail: detail?.slice(0, 1000) ?? null,
      result: null,
      before: null,
      after: null,
    });
  }
  if (kind === "compaction" && rows.length > 0) {
    const byKey = new Map(
      rows.map((row) => [sessionKey(String(row.at), row.id.slice("compaction-".length)), row])
    );
    const query = `SELECT * FROM (${neighbors})
      WHERE (at, id) IN (SELECT arrayJoin(arrayZip({neighborTimes:Array(Int64)}, {neighborIds:Array(String)})))`;
    for await (const neighbor of evidenceRows(
      store,
      query,
      neighborhood,
      {
        ...bindings(parent, cut),
        from: completeFrom,
        to: completeTo,
        callId: "",
        neighborTimes: rows.map(({ at }) => at),
        neighborIds: rows.map(({ id }) => id.slice("compaction-".length)),
      },
      signal
    )) {
      const entry = byKey.get(sessionKey(String(neighbor.at), neighbor.id));
      if (!entry) continue;
      if (neighbor.beforeAt !== null && neighbor.beforeText !== null)
        entry.before = { at: neighbor.beforeAt, text: neighbor.beforeText };
      if (neighbor.afterAt !== null && neighbor.afterText !== null)
        entry.after = { at: neighbor.afterAt, text: neighbor.afterText };
    }
  }
  const last = rows.at(-1);
  return { rows, next: last && rows.length === limit ? { at: last.at, id: last.id } : null };
}

/** Loads excerpts for one event that the caller has selected in a published generation. */
export async function readAgentWorkEvidence(
  store: StoreReader,
  cut: ReadCut,
  requested: AgentWorkEvidenceKey,
  signal: AbortSignal
): Promise<AgentWorkEvidence> {
  signal.throwIfAborted();
  const event = z
    .strictObject({ ...row.shape, kind: evidenceKind, childSession: text.optional() })
    .parse(requested);
  const evidence: AgentWorkEvidence = { detail: null, result: null, before: null, after: null };
  if (event.at < cut.from || event.at >= cut.to || event.kind !== "subagent") return evidence;
  const parent = [[event.host, event.sessionId]] as const;
  const params = { ...bindings(parent, cut), eventAt: event.at };
  const childId = event.childSession ?? event.id.slice("subagent-".length);
  if (event.id !== `subagent-${childId}`) return evidence;
  const siblings = await Array.fromAsync(
    facts(store, children, decode(child), parent, cut, signal, ({ at }) => at)
  );
  const launch = siblings.find((item) => item.id === childId && item.at === event.at);
  if (!launch) return evidence;
  for await (const { detail } of evidenceRows(
    store,
    brief,
    detailRow,
    bindings([[event.host, childId]], cut),
    signal
  )) {
    const native = detail && nativeInterAgent.exec(detail);
    evidence.detail = native && native[3] === "NEW_TASK" ? native[6]?.trim() || null : detail;
  }
  const ompAlias =
    launch.format === "omp" &&
    launch.role &&
    siblings.filter((item) => item.format === "omp" && item.role === launch.role).length === 1
      ? launch.role
      : "";
  let codexAliases: string[] = [];
  if (launch.format === "codex") {
    const aliases = new Map<string, Set<string>>();
    const activity = `WITH committed AS (${committed})
      SELECT DISTINCT JSONExtractString(text, 'agent_thread_id') AS agent_thread_id,
        JSONExtractString(text, 'agent_path') AS agent_path FROM transcripts.messages
      PREWHERE kind = 'system' AND ${selected}
      WHERE ${within("ts")} AND ${visible} AND role = 'codex:item:SubAgentActivity'
        AND agent_thread_id != '' AND agent_path != ''`;
    for await (const row of evidenceRows(store, activity, codexThread, params, signal)) {
      const ids = aliases.get(row.agent_path);
      if (ids) ids.add(row.agent_thread_id);
      else aliases.set(row.agent_path, new Set([row.agent_thread_id]));
    }
    codexAliases = [...aliases].flatMap(([alias, ids]) =>
      ids.size === 1 && ids.has(childId) ? [alias] : []
    );
  }
  if (launch.format !== "omp" && codexAliases.length === 0) return evidence;
  let latest = -Infinity;
  for await (const row of evidenceRows(
    store,
    `SELECT * FROM (${returned}) WHERE at >= {eventAt:Int64} AND
      ((origin = 'inter_agent' AND has({codexAliases:Array(String)}, extract(text, '^([^ ]+) -> ')))
        OR (origin != 'inter_agent' AND {omp:UInt8} = 1 AND
            (position(text, concat('id="', {childId:String}, '"')) > 0 OR
              ({ompAlias:String} != '' AND position(text, concat('id="', {ompAlias:String}, '"')) > 0))))`,
    returnedRow,
    { ...params, codexAliases, omp: launch.format === "omp" ? 1 : 0, childId, ompAlias },
    signal
  )) {
    if (row.at <= latest) continue;
    if (row.origin === "inter_agent") {
      const native = nativeInterAgent.exec(row.text);
      if (
        native?.[3] === "FINAL_ANSWER" &&
        native[1] &&
        codexAliases.includes(native[1]) &&
        native[1] === native[5] &&
        native[2] === native[4]
      ) {
        evidence.result = native[6]?.trim().slice(0, 1000) || null;
        latest = row.at;
      }
    } else {
      for (const [, attributes = "", body = ""] of row.text.matchAll(
        /<task-result\b([^>]*)>([\s\S]*?)<\/task-result>/g
      )) {
        const id = /\bid="([^"]+)"/.exec(attributes)?.[1];
        if (!id || (id !== childId && id !== ompAlias) || !/\bstatus="completed"/.test(attributes))
          continue;
        const detail = /<(output|preview)\b[^>]*>([\s\S]*?)<\/\1>/.exec(body)?.[2] ?? body;
        evidence.result = detail.trim().slice(0, 1000) || null;
        latest = row.at;
        break;
      }
    }
  }
  return evidence;
}

/** Finds already committed source keys in a newly closed interval. */
export async function* readAgentWorkQuarterKeys(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
): AsyncGenerator<AgentWorkSession> {
  if (cut.from >= cut.to || keys.length === 0) return;
  const clauses = [
    `SELECT DISTINCT host, session_id AS sessionId FROM transcripts.messages
      PREWHERE ${messageKind} AND host IN {hosts:Array(String)} AND ${within("ts")}
      WHERE ${visible} AND ((${compaction}) OR ${receivedRoles} OR role = 'inter_agent')`,
    `SELECT DISTINCT host, session_id AS sessionId FROM transcripts.tool_calls
      PREWHERE host IN {hosts:Array(String)} AND ${within("started_at")}
      WHERE ${visible}`,
    `SELECT DISTINCT host, session_id AS sessionId FROM transcripts.usage
      PREWHERE host IN {hosts:Array(String)} AND ${within("ts")}
      WHERE ${visible} AND role = 'assistant'`,
    `SELECT DISTINCT host, assumeNotNull(parent_session) AS sessionId FROM transcripts.sessions
      WHERE host IN {hosts:Array(String)} AND ${within("started_at")} AND ${visible}
        AND notEmpty(parent_session) AND role != 'main'`,
  ];
  const expected = new Set(keys.map(([host, id]) => sessionKey(host, id)));
  const allHosts = [...new Set(keys.map(([host]) => host))];

  async function read(
    sql: string,
    hosts: readonly string[],
    from: number,
    to: number
  ): Promise<AgentWorkSession[]> {
    const matches: AgentWorkSession[] = [];
    let yielded = false;
    try {
      for await (const row of store(
        `WITH committed AS (${committed}) ${sql}`,
        { hosts, from, to, observedAt: cut.observedAt ?? cut.to },
        decode(session),
        signal,
        batchExecutionSeconds
      )) {
        signal.throwIfAborted();
        yielded = true;
        if (expected.has(sessionKey(row.host, row.sessionId)))
          matches.push([row.host, row.sessionId]);
      }
      return matches;
    } catch (failure) {
      if (
        yielded ||
        signal.aborted ||
        hosts.length === 1 ||
        !(failure instanceof StoreResponseError) ||
        (failure.clickHouseCode !== 159 && failure.clickHouseCode !== 241)
      )
        throw failure;
      const midpoint = Math.floor(hosts.length / 2);
      return [
        ...(await read(sql, hosts.slice(0, midpoint), from, to)),
        ...(await read(sql, hosts.slice(midpoint), from, to)),
      ];
    }
  }

  const day = 86_400_000;
  for (let from = cut.from; from < cut.to; from += day) {
    const reads = await Promise.allSettled(
      clauses.map((sql) => read(sql, allHosts, from, Math.min(cut.to, from + day)))
    );
    for (const result of reads) {
      if (result.status === "rejected") throw result.reason;
      yield* result.value;
    }
  }
}
