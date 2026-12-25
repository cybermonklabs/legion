import { z } from "zod";
import { latestVisibleSessions } from "../../sources/queries";
import { type Params, type StoreReader, StoreResponseError } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import { commandCategory, deliveryFunctions } from "./compact-sql";

export type AgentWorkSession = readonly [host: string, sessionId: string];

export interface AgentWorkKeys {
  allSessions: readonly AgentWorkSession[];
  changedSessions: readonly AgentWorkSession[];
  previousGeneration?: string | null;
  previousTo?: number | null;
}

const agentWorkBatchSize = 256;
const batchExecutionSeconds = 30;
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
const noText = "CAST(NULL, 'Nullable(String)')";

function callQuery(evidence: boolean) {
  const duration =
    "if(isFinite(duration_s) AND duration_s >= 0, toInt64(round(duration_s * 1000)), NULL)";
  const columns = evidence
    ? `toString(tool), substringUTF8(command, 1, 1000), substringUTF8(intent, 1, 1000), ${duration}, raw_file, ifNull(raw_line, 0)`
    : `${commandCategory}, ${duration}`;
  const result = evidence
    ? "chosen.3 AS tool, chosen.4 AS command, chosen.5 AS intent, chosen.6 AS durationMs, chosen.7 AS file, chosen.8 AS line"
    : "chosen.3 AS name, chosen.4 AS durationMs";
  return `WITH committed AS (${committed}), candidates AS (
      SELECT DISTINCT session_id, host, call_id FROM transcripts.tool_calls
      PREWHERE ${selectedCall} AND ${within("started_at")}
      WHERE ${visible} AND call_id != '' ${evidence ? "AND ({callId:String} = '' OR call_id = {callId:String})" : ""}
    )
    SELECT host, sessionId, id, ${millis("chosen.1")} AS at, ${result}
    FROM (
      SELECT host, session_id AS sessionId, call_id AS id,
        argMax((started_at, ifNull(toString(tool), '') = 'user_shell', ${columns}), (rev, batch)) AS chosen
      FROM transcripts.tool_calls
      PREWHERE (session_id, host, call_id) IN (SELECT session_id, host, call_id FROM candidates)
      WHERE ${visible}
      GROUP BY host, sessionId, id
    ) WHERE ${within("chosen.1")} AND NOT chosen.2`;
}

const usage = `WITH committed AS (${committed})
  SELECT host, sessionId, at, id, chosen.1 AS model, chosen.2 AS outputTokens
  FROM (
    SELECT host, session_id AS sessionId, ${millis("ts")} AS at,
      ${nativeId("raw_file, raw_line")} AS id,
      argMax((toString(model), output_tokens), batch) AS chosen
    FROM transcripts.usage WHERE ${selected} AND ${within("ts")} AND role = 'assistant' AND ${visible}
    GROUP BY host, sessionId, at, id
  )`;

const messages = `WITH committed AS (${committed}), native AS (
    SELECT host, session_id AS sessionId, ${millis("ts")} AS at, ${messageId} AS id,
      if(${compaction}, 'compaction', 'message') AS eventKind, toString(role) AS channel,
      argMin(if(startsWith(text, 'envoy:\\n') OR
          (role = 'developer:harness' AND position(text, '\\nenvoy:\\n') > 0),
        arrayMap(x -> concat('envoy:\\n', substringUTF8(x, 1, 1600)),
          arraySlice(splitByString('\\nenvoy:\\n', concat('\\n', text)), 2)),
        [substringUTF8(text, 1, 1600)]), (seq, -toInt64(batch))) AS captured
    FROM transcripts.messages
    PREWHERE ${messageKind} AND ${selected}
    WHERE ${within("ts")} AND ${visible} AND ((${compaction}) OR (${receivedRoles} AND ${envelope})
      OR (role = 'inter_agent' AND position(text, '\\nMessage Type: MESSAGE\\n') > 0))
    GROUP BY host, sessionId, at, id, eventKind, channel
  ), pieces AS (
    SELECT host, sessionId, at, id, eventKind, channel, piece, ordinal,
      if(startsWith(piece, 'envoy:\\n'),
        replaceRegexpAll(extract(piece, '(?m)^  id: ([^\\\\n]+)$'), '^"|"$', ''), '') AS envelopeId
    FROM native ARRAY JOIN captured AS piece, arrayEnumerate(captured) AS ordinal
  )
  SELECT host, sessionId, captureId, chosen.1 AS at, chosen.2 AS kind, chosen.3 AS channel, chosen.4 AS text
  FROM (
    SELECT host, sessionId,
      multiIf(notEmpty(envelopeId), concat('envoy-', envelopeId), eventKind = 'compaction', id,
        concat(id, '-', toString(ordinal))) AS captureId,
      argMin((at, eventKind, channel, piece), (at, id, ordinal)) AS chosen
    FROM pieces GROUP BY host, sessionId, captureId
  )`;

const durationNull = "CAST(NULL, 'Nullable(Int64)')";
const messagePieces = `if(startsWith(text, 'envoy:\\n') OR
  (role = 'developer:harness' AND position(text, '\\nenvoy:\\n') > 0),
  arrayMap(x -> concat('envoy:\\n', substringUTF8(x, 1, 1600)), arraySlice(splitByString('\\nenvoy:\\n', concat('\\n', text)), 2)),
  [substringUTF8(text, 1, 1600)])`;
const compactMessages = `WITH committed AS (${committed}), ${deliveryFunctions}, native AS (
    SELECT host, session_id AS sessionId, ${millis("ts")} AS at, ${messageId} AS nativeId,
      argMin(arrayMap(piece -> capturedFact(piece, toString(role), session_id), ${messagePieces}),
        (seq, -toInt64(batch))) AS facts
    FROM transcripts.messages
    PREWHERE ${messageKind} AND ${selected}
    WHERE ${within("ts")} AND ${visible} AND ((${compaction}) OR (${receivedRoles} AND ${envelope})
      OR (role = 'inter_agent' AND position(text, '\\nMessage Type: MESSAGE\\n') > 0))
    GROUP BY host, sessionId, at, nativeId
  )
  SELECT host, sessionId, receipt.1 AS at, eventId AS id, receipt.2 AS kind, receipt.3 AS name,
    ${durationNull} AS durationMs, ${durationNull} AS outputTokens,
    nullIf(receipt.4, '') AS peerSession, ${noText} AS peerHost, nullIf(receipt.5, '') AS channel
  FROM (
    SELECT host, sessionId,
      multiIf(fact.5 = 'compaction', concat('compaction-', nativeId),
        notEmpty(fact.1), concat('message-envoy-', fact.1, '-0'),
        fact.4 IN ('envoy', 'envoy-agent', 'dispatch-relay'), concat('message-', nativeId, '-', toString(ordinal), '-0'),
        concat('message-', nativeId, '-', toString(ordinal))) AS eventId,
      argMin((at, fact.5, fact.2, fact.3, fact.4), (at, nativeId, ordinal)) AS receipt
    FROM native ARRAY JOIN facts AS fact, arrayEnumerate(facts) AS ordinal
    WHERE notEmpty(fact.5)
    GROUP BY host, sessionId, eventId
  )`;

const captured = `SELECT host, sessionId, at, entryId AS id, kind, name, durationMs, outputTokens, peerSession, peerHost, channel FROM (
    SELECT host, sessionId, at, concat('command-', id) AS entryId, 'command' AS kind,
      category AS name, durationMs, ${durationNull} AS outputTokens, ${noText} AS peerSession, ${noText} AS peerHost, ${noText} AS channel
    FROM (SELECT host, sessionId, at, id, name AS category, durationMs FROM (${callQuery(false)}))
    UNION ALL
    SELECT host, sessionId, at, concat('model-', id), 'model', coalesce(nullIf(model, ''), 'Unknown model'),
      ${durationNull}, outputTokens, ${noText}, ${noText}, ${noText} FROM (${usage})
    UNION ALL
    SELECT * FROM (${compactMessages})
  )`;

const childSelection = `WITH committed AS (${committed}), candidate AS (
    SELECT DISTINCT host, session_id FROM transcripts.sessions
    WHERE host IN {hosts:Array(String)} AND ${selectedParent} AND ${within("started_at")} AND ${visible}
  )
  SELECT host, session_id, parent_session, title, role, format, started_at
  FROM (${latestVisibleSessions(["parent_session", "title", "role", "format", "started_at"], "(host, session_id) IN (SELECT host, session_id FROM candidate)", "host IN {hosts:Array(String)}")})
  WHERE ${within("started_at")} AND ${selectedParent} AND notEmpty(parent_session) AND role != 'main'`;

const children = `SELECT host, assumeNotNull(parent_session) AS sessionId, ${millis("started_at")} AS at,
    session_id AS id, title, role, toString(format) AS format
  FROM (${childSelection})`;

const brief = `WITH committed AS (${committed})
  SELECT nullIf(argMin(substringUTF8(text, 1, 1000),
      (role NOT IN ('user', 'user:agent', 'inter_agent'), ts, seq)), '') AS detail
  FROM transcripts.messages
  PREWHERE kind IN ('user', 'system') AND ${selected}
  WHERE ${within("ts")} AND ${visible}
    AND ((role IN ('user:agent', 'user', 'task_context') AND NOT ${envelope})
      OR (role = 'inter_agent' AND position(text, '\\nMessage Type: NEW_TASK\\n') > 0))
    AND text != ''`;

const childParents = `SELECT host, session_id AS sessionId, assumeNotNull(parent_session) AS parentSession
  FROM (${latestVisibleSessions(["parent_session", "started_at"], selected, "host IN {hosts:Array(String)}")})
  WHERE ${within("started_at")} AND notEmpty(parent_session)`;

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

const usageChanges = `WITH committed AS (
    SELECT host, batch FROM transcripts.loads FINAL WHERE host IN {hosts:Array(String)}
      AND loaded_at >= fromUnixTimestamp64Milli({previous:Int64}, 'UTC') AND loaded_at < ${observation}
  )
  SELECT DISTINCT host, session_id AS sessionId FROM transcripts.resets FINAL
  WHERE host IN {hosts:Array(String)} AND ${visible} AND scope = 'usage'`;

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
const capture = row.extend({
  kind: z.enum(["command", "model", "message", "compaction"]),
  label: text,
  detail: text,
  extra: text,
  metric: value,
});
const child = row.extend({ title: text, role: text, format: key });
const returnedRow = row.extend({ origin: key, text: z.string() });
const childParent = session.extend({ parentSession: key });
const neighborhood = row.extend({
  beforeAt: value,
  beforeText: text,
  afterAt: value,
  afterText: text,
});

const fact = z.strictObject({
  ...row.shape,
  kind: z.enum(["command", "model", "subagent", "message", "compaction"]),
  name: key,
  durationMs: value,
  outputTokens: value,
  peerSession: text,
  peerHost: text,
  channel: text,
});

export type AgentWorkEvent = z.infer<typeof fact>;

export interface AgentWorkEvidence {
  detail: string | null;
  result: string | null;
  before: { at: number; text: string } | null;
  after: { at: number; text: string } | null;
}

export type AgentWorkEvidenceKey = Pick<
  AgentWorkEvent,
  "host" | "sessionId" | "at" | "id" | "kind"
>;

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

async function* facts<T extends z.infer<typeof row>>(
  store: StoreReader,
  sql: string,
  parse: (raw: unknown) => T,
  batch: readonly AgentWorkSession[],
  cut: ReadCut,
  signal: AbortSignal
): AsyncGenerator<T> {
  const expected = new Set(batch.map(([host, id]) => sessionKey(host, id)));
  let yielded = false;
  try {
    for await (const entry of store(
      sql,
      bindings(batch, cut),
      parse,
      signal,
      batchExecutionSeconds
    )) {
      signal.throwIfAborted();
      checkKey(entry, expected);
      if (entry.at < cut.from || entry.at >= cut.to)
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
    yield* facts(store, sql, parse, batch.slice(0, midpoint), cut, signal);
    yield* facts(store, sql, parse, batch.slice(midpoint), cut, signal);
  }
}

const sessionIdentity =
  /^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|ses_[A-Za-z0-9_-]+)$/i;
const nativeInterAgent =
  /^(\S+) -> (\S+)\nMessage Type: (MESSAGE|FINAL_ANSWER|NEW_TASK)\nTask name: ([^\n]+)\nSender: ([^\n]+)\nPayload:\n([\s\S]*)$/;

function* deliveries(entry: z.infer<typeof capture>) {
  const { host, sessionId, at, id, label: channel } = entry;
  const text = entry.detail ?? "";
  if (channel === "inter_agent") {
    const native = nativeInterAgent.exec(text);
    const sender = native?.[1];
    if (!sender || native?.[3] !== "MESSAGE" || sender !== native[5] || native[2] !== native[4])
      return;
    const peerSession = sessionIdentity.test(sender) && native[2] === sessionId ? sender : null;
    yield {
      host,
      sessionId,
      at,
      id: `message-${id}`,
      kind: "message",
      name: peerSession ?? `${sender} (unresolved)`,
      channel: "codex-agent",
      detail: native[6]?.slice(0, 1000),
      peerSession,
    };
    return;
  }
  if (channel === "custom:irc:incoming" || text.startsWith("<irc")) {
    const sender =
      /^<irc>\s*Incoming IRC message from agent `([^`\n]+)`:\s*\n/i.exec(text)?.[1] ??
      /^<irc from="[^"]+" agent="([^"]+)">/.exec(text)?.[1];
    if (!sender) return;
    yield {
      host,
      sessionId,
      at,
      id: `message-${id}`,
      kind: "message",
      name: `${sender.slice(0, 200)} (unresolved)`,
      channel: "irc",
      detail: text.slice(0, 1000),
    };
    return;
  }
  for (const [index, body] of `\n${text}`.split("\nenvoy:\n").slice(1).entries()) {
    const from = /^ {2}from: (.+)$/m.exec(body)?.[1]?.trim().replace(/^"|"$/g, "");
    const envelopeId = /^ {2}id: ([^\n]+)$/m.exec(body)?.[1];
    if (!from || !envelopeId) continue;
    const relay =
      from === "dispatch" || envelopeId.startsWith("dispatch-") || /^ {2}dispatch:$/m.test(body);
    const direct = /^([^\s()]+)(?:\s+\([^\n]+\))?$/.exec(from)?.[1];
    const actor = relay
      ? (/^ {4}actor:\n {6}kind: session\n {6}id: ([^\n]+)$/m.exec(body)?.[1] ?? direct)
      : direct;
    const peerSession = actor && sessionIdentity.test(actor) ? actor : null;
    const name =
      peerSession ??
      (from === "agent" || (direct && sessionIdentity.test(direct)) ? "Unknown sender" : from);
    const provenance = relay ? "dispatch-relay" : peerSession ? "envoy-agent" : "envoy";
    const detail = /^ {2}(?:summary|message): ([^\n]+)$/m.exec(body)?.[1] ?? body.trim();
    yield {
      host,
      sessionId,
      at,
      id: `message-${id}-${index}`,
      kind: "message",
      name: name.slice(0, 240),
      channel: provenance,
      peerSession,
      detail: detail.slice(0, 1000),
    };
  }
}

/** Streams normalized metadata for bounded batches of selected host-qualified sessions. */
export async function* readAgentWork(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal,
  batchSize = agentWorkBatchSize
): AsyncGenerator<AgentWorkEvent> {
  for (const batch of batched(keys, batchSize))
    yield* facts(store, captured, decode(fact), batch, cut, signal);
}

/** Reads parent links for dirty children even if the child has no issue or experiment membership. */
export async function* readAgentWorkParents(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
): AsyncGenerator<AgentWorkSession> {
  for (const batch of batched(keys, 256)) {
    const expected = new Set(batch.map(([host, sessionId]) => sessionKey(host, sessionId)));
    for await (const row of store(
      childParents,
      bindings(batch, cut),
      decode(childParent),
      signal
    )) {
      signal.throwIfAborted();
      checkKey(row, expected);
      yield [row.host, row.parentSession];
    }
  }
}

/** Streams recorded launches for the selected parents without fetching briefs or returns. */
export async function* readSubagentWork(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
): AsyncGenerator<AgentWorkEvent> {
  for (const batch of batched(keys, 256)) {
    for await (const launch of facts(store, children, decode(child), batch, cut, signal)) {
      yield {
        host: launch.host,
        sessionId: launch.sessionId,
        at: launch.at,
        id: `subagent-${launch.id}`,
        kind: "subagent",
        name: launch.title || launch.role || "Unknown subagent",
        peerSession: launch.id,
        peerHost: launch.host,
        channel: null,
        durationMs: null,
        outputTokens: null,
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

/** Loads excerpts for one event that the caller has selected in a published generation. */
export async function readAgentWorkEvidence(
  store: StoreReader,
  cut: ReadCut,
  requested: AgentWorkEvidenceKey,
  signal: AbortSignal
): Promise<AgentWorkEvidence> {
  signal.throwIfAborted();
  const event = z.strictObject({ ...row.shape, kind: fact.shape.kind }).parse(requested);
  const evidence: AgentWorkEvidence = { detail: null, result: null, before: null, after: null };
  if (event.at < cut.from || event.at >= cut.to || event.kind === "model") return evidence;
  const parent = [[event.host, event.sessionId]] as const;
  const params = { ...bindings(parent, cut), eventAt: event.at };
  const instant = { ...params, from: event.at, to: event.at + 1 };
  if (event.kind === "command") {
    if (!event.id.startsWith("command-")) return evidence;
    for await (const { detail } of evidenceRows(
      store,
      `SELECT coalesce(nullIf(command, ''), intent) AS detail FROM (${callQuery(true)}) WHERE at = {eventAt:Int64} LIMIT 1`,
      detailRow,
      { ...instant, callId: event.id.slice("command-".length) },
      signal
    ))
      evidence.detail = detail;
    return evidence;
  }
  if (event.kind === "message" || event.kind === "compaction") {
    const prefix = `${event.kind}-`;
    if (!event.id.startsWith(prefix)) return evidence;
    const native = event.id.slice(prefix.length);
    const nativeCandidates = [native, native.replace(/-0$/, "")];
    const source = z.object({ ...row.shape, channel: key, text: z.string() });
    for await (const captured of evidenceRows(
      store,
      `SELECT host, sessionId, at, captureId AS id, channel, text FROM (${messages})
        WHERE captureId IN {nativeCandidates:Array(String)} AND at = {eventAt:Int64} LIMIT 2`,
      source,
      { ...instant, nativeCandidates },
      signal
    )) {
      if (
        event.kind === "compaction" &&
        captured.channel === "compaction" &&
        captured.id === native
      ) {
        evidence.detail = captured.text.slice(0, 1000);
      } else if (event.kind === "message") {
        const entry = [
          ...deliveries({
            ...captured,
            kind: "message",
            label: captured.channel,
            detail: captured.text,
            extra: null,
            metric: null,
          }),
        ].find((item) => item.id === event.id);
        if (entry) evidence.detail = entry.detail ?? null;
      }
    }
    if (event.kind !== "compaction" || evidence.detail === null) return evidence;
    for await (const row of evidenceRows(
      store,
      `SELECT * FROM (${neighbors}) WHERE id = {compactionId:String} AND at = {eventAt:Int64} LIMIT 1`,
      neighborhood,
      { ...params, compactionId: native, callId: "" },
      signal
    )) {
      if (row.beforeAt !== null && row.beforeText !== null)
        evidence.before = { at: row.beforeAt, text: row.beforeText };
      if (row.afterAt !== null && row.afterText !== null)
        evidence.after = { at: row.afterAt, text: row.afterText };
    }
    return evidence;
  }
  if (!event.id.startsWith("subagent-")) return evidence;
  const childId = event.id.slice("subagent-".length);
  const siblings = await Array.fromAsync(
    facts(store, children, decode(child), parent, cut, signal)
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

/** Finds committed usage-only resets that the model change feed excludes. */
export async function* readAgentWorkUsageChanges(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
): AsyncGenerator<AgentWorkSession> {
  const observedAt = cut.observedAt ?? cut.to;
  if (cut.previous === null || cut.previous >= observedAt || keys.length === 0) return;
  const expected = new Set(keys.map(([host, id]) => sessionKey(host, id)));
  const hosts = [...new Set(keys.map(([host]) => host))];
  for await (const row of store(
    usageChanges,
    { hosts, observedAt, previous: cut.previous },
    decode(session),
    signal
  )) {
    signal.throwIfAborted();
    if (expected.has(sessionKey(row.host, row.sessionId))) yield [row.host, row.sessionId];
  }
}
