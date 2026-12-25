import { z } from "zod";
import { latestVisibleSessions } from "../../sources/queries";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";

export type AgentWorkSession = readonly [host: string, sessionId: string];

export interface AgentWorkKeys {
  allSessions: readonly AgentWorkSession[];
  changedSessions: readonly AgentWorkSession[];
  previousGeneration?: string | null;
  previousTo?: number | null;
}

const keyBatchSize = 64;
const pageSize = 2_000;
const evidencePageSize = 10_000;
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

const calls = `WITH committed AS (${committed}), candidates AS (
    SELECT DISTINCT session_id, host, call_id FROM transcripts.tool_calls
    PREWHERE ${selectedCall} AND ${within("started_at")}
    WHERE ${visible} AND call_id != ''
  )
  SELECT host, sessionId, id, ${millis("chosen.7")} AS at, chosen.1 AS tool,
    chosen.2 AS command, chosen.3 AS intent, chosen.4 AS durationMs, chosen.5 AS file, chosen.6 AS line
  FROM (
    SELECT host, session_id AS sessionId, call_id AS id,
      argMax((toString(tool), substringUTF8(command, 1, 1000), substringUTF8(intent, 1, 1000),
        if(isFinite(duration_s) AND duration_s >= 0, toInt64(round(duration_s * 1000)), NULL),
        raw_file, ifNull(raw_line, 0), started_at), (rev, batch)) AS chosen
    FROM transcripts.tool_calls
    PREWHERE (session_id, host, call_id) IN (SELECT session_id, host, call_id FROM candidates)
    WHERE ${visible}
    GROUP BY host, sessionId, id
  ) WHERE ${within("chosen.7")} AND ifNull(chosen.1, '') != 'user_shell'`;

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

const captured = `SELECT host, sessionId, at, entryId AS id, kind, label, detail, extra, metric FROM (
    SELECT host, sessionId, at, concat('command-', id) AS entryId, 'command' AS kind,
      tool AS label, command AS detail, intent AS extra, durationMs AS metric FROM (${calls})
    UNION ALL
    SELECT host, sessionId, at, concat('model-', id), 'model', model, ${noText}, ${noText}, outputTokens FROM (${usage})
    UNION ALL
    SELECT host, sessionId, at, captureId, kind, channel, toNullable(text), ${noText}, CAST(NULL, 'Nullable(Int64)')
    FROM (${messages})
  )`;

const children = `WITH committed AS (${committed}), candidate AS (
    SELECT DISTINCT host, session_id FROM transcripts.sessions
    WHERE host IN {hosts:Array(String)} AND ${selectedParent} AND ${within("started_at")} AND ${visible}
  ), children AS (
    SELECT host, session_id, parent_session, title, role, format, started_at
    FROM (${latestVisibleSessions(["parent_session", "title", "role", "format", "started_at"], "(host, session_id) IN (SELECT host, session_id FROM candidate)", "host IN {hosts:Array(String)}")})
    WHERE ${within("started_at")} AND ${selectedParent} AND notEmpty(parent_session) AND role != 'main'
  ), briefs AS (
    SELECT host, session_id, argMin(substringUTF8(text, 1, 1000),
      (role NOT IN ('user', 'user:agent', 'inter_agent'), ts, seq)) AS brief
    FROM transcripts.messages
    PREWHERE kind IN ('user', 'system') AND (host, session_id) IN (SELECT host, session_id FROM children)
    WHERE ${within("ts")} AND ${visible}
      AND ((role IN ('user:agent', 'user', 'task_context') AND NOT ${envelope})
        OR (role = 'inter_agent' AND position(text, '\\nMessage Type: NEW_TASK\\n') > 0))
      AND text != ''
    GROUP BY host, session_id
  )
  SELECT c.host AS host, assumeNotNull(c.parent_session) AS sessionId, ${millis("c.started_at")} AS at,
    c.session_id AS id, c.title AS title, c.role AS role, toString(c.format) AS format, nullIf(b.brief, '') AS brief
  FROM children c LEFT JOIN briefs b ON (c.host, c.session_id) = (b.host, b.session_id)`;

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
      substringUTF8(coalesce(nullIf(command, ''), nullIf(intent, ''), tool), 1, 600) AS action
    FROM (${calls})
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
  WHERE ${selected} AND ${visible} AND scope = 'usage'`;

const tailChanges = `WITH committed AS (${committed})
  SELECT DISTINCT host, sessionId FROM (
    SELECT host, session_id AS sessionId FROM transcripts.tool_calls
    WHERE ${selectedCall} AND ${within("started_at")} AND ${visible}
    UNION ALL
    SELECT host, session_id AS sessionId FROM transcripts.usage
    WHERE ${selected} AND ${within("ts")} AND ${visible} AND role = 'assistant'
    UNION ALL
    SELECT host, session_id AS sessionId FROM transcripts.messages
    PREWHERE kind IN ('user', 'system', 'developer', 'assistant', 'tool_result') AND ${selected}
    WHERE ${within("ts")} AND ${visible} AND
      ((${compaction}) OR ${receivedRoles} OR role IN ('assistant', 'inter_agent', 'custom:async-result',
        'codex:item:SubAgentActivity') OR tool_name IN ('task', 'wait'))
    UNION ALL
    SELECT host, assumeNotNull(parent_session) AS sessionId FROM transcripts.sessions
    WHERE host IN {hosts:Array(String)} AND ${selectedParent} AND ${within("started_at")} AND ${visible}
  )`;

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
const child = row.extend({ title: text, role: text, format: key, brief: text });
const returnedRow = row.extend({ origin: key, text: z.string() });
const childParent = session.extend({ parentSession: key });
const neighborhood = row.extend({
  beforeAt: value,
  beforeText: text,
  afterAt: value,
  afterText: text,
});

type Event = z.infer<typeof row> & {
  kind: "command" | "model" | "subagent" | "message" | "compaction";
  name: string;
  detail?: string | null;
  durationMs?: number | null;
  outputTokens?: number | null;
  peerSession?: string | null;
  peerHost?: string | null;
  channel?: string;
  result?: string | null;
  beforeAt?: number | null;
  beforeText?: string | null;
  afterAt?: number | null;
  afterText?: string | null;
};

export type AgentWorkEvent = Event;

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

async function* pages<T extends z.infer<typeof row>>(
  store: StoreReader,
  sql: string,
  parse: (raw: unknown) => T,
  batch: readonly AgentWorkSession[],
  cut: ReadCut,
  signal: AbortSignal,
  limit = pageSize
) {
  const expected = new Set(batch.map(([host, sessionId]) => sessionKey(host, sessionId)));
  const params = bindings(batch, cut);
  let last: T | undefined;
  while (true) {
    const cursor: Params = last
      ? {
          hasAfter: 1,
          afterHost: last.host,
          afterSession: last.sessionId,
          afterAt: last.at,
          afterId: last.id,
        }
      : { hasAfter: 0, afterHost: "", afterSession: "", afterAt: 0, afterId: "" };
    let count = 0;
    for await (const entry of store(
      `SELECT * FROM (${sql})
       WHERE {hasAfter:UInt8} = 0 OR (host, sessionId, at, id) >
         ({afterHost:String}, {afterSession:String}, {afterAt:Int64}, {afterId:String})
       ORDER BY host, sessionId, at, id LIMIT {limit:UInt32}`,
      { ...params, ...cursor, limit },
      parse,
      signal
    )) {
      signal.throwIfAborted();
      checkKey(entry, expected);
      if (entry.at < cut.from || entry.at >= cut.to || ++count > limit)
        throw new Error("The transcript store returned a row outside the Agent work page.");
      last = entry;
      yield entry;
    }
    if (count < limit) return;
    if (
      last &&
      last.host === cursor.afterHost &&
      last.sessionId === cursor.afterSession &&
      last.at === cursor.afterAt &&
      last.id === cursor.afterId
    )
      throw new Error("The Agent work source page did not advance.");
  }
}

const shellTools: Record<string, true> = {
  bash: true,
  shell: true,
  exec_command: true,
  terminal: true,
  run_command: true,
};

function commandName(tool: string | null, command: string | null) {
  if (!tool) return "Unknown tool";
  if (!Object.hasOwn(shellTools, tool.toLowerCase())) return tool;
  const executable = command?.match(
    /^\s*(?:[A-Za-z_][A-Za-z_0-9]*=[^\s'"\\]+\s+)*([./A-Za-z0-9_-]+)(?=\s|$)/
  )?.[1];
  return executable?.split("/").pop() || "Shell";
}

const sessionIdentity =
  /^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|ses_[A-Za-z0-9_-]+)$/i;
const nativeInterAgent =
  /^(\S+) -> (\S+)\nMessage Type: (MESSAGE|FINAL_ANSWER|NEW_TASK)\nTask name: ([^\n]+)\nSender: ([^\n]+)\nPayload:\n([\s\S]*)$/;

function* deliveries(entry: z.infer<typeof capture>): Generator<Event> {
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

/** Reads published transcript facts in pages bound to the selected host-qualified sessions. */
export async function* readAgentWork(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
): AsyncGenerator<Event> {
  for (const batch of batched(keys, keyBatchSize)) {
    signal.throwIfAborted();
    const compactions = new Map<string, Event>();
    const compactionKeys = new Map<string, AgentWorkSession>();
    for await (const { label, detail, extra, metric, ...entry } of pages(
      store,
      captured,
      decode(capture),
      batch,
      cut,
      signal,
      evidencePageSize
    )) {
      if (entry.kind === "command") {
        yield {
          ...entry,
          name: commandName(label, detail),
          durationMs: metric,
          detail: detail || extra,
        };
        continue;
      }
      if (entry.kind === "model") {
        yield { ...entry, name: label || "Unknown model", outputTokens: metric };
        continue;
      }
      if (entry.kind === "message") {
        yield* deliveries({ ...entry, label, detail, extra, metric });
        continue;
      }
      const { host, sessionId, at, id } = entry;
      compactions.set(sessionKey(sessionKey(host, sessionId), `${at}:${id}`), {
        host,
        sessionId,
        at,
        id: `compaction-${id}`,
        kind: "compaction",
        name: "Context compacted",
        detail: detail?.slice(0, 1000),
      });
      compactionKeys.set(sessionKey(host, sessionId), [host, sessionId]);
    }
    if (compactionKeys.size > 0) {
      for await (const { host, sessionId, at, id, ...context } of pages(
        store,
        neighbors,
        decode(neighborhood),
        [...compactionKeys.values()],
        cut,
        signal
      )) {
        const entry = compactions.get(sessionKey(sessionKey(host, sessionId), `${at}:${id}`));
        if (entry) Object.assign(entry, context);
      }
      yield* compactions.values();
    }
  }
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

function uniqueName<T>(aliases: Map<string, T | null>, key: string, row: T) {
  if (!aliases.has(key)) aliases.set(key, row);
  else if (aliases.get(key) !== row) aliases.set(key, null);
}

const codexThread = z.object({ agent_thread_id: key, agent_path: key });

/** Reads launches and native return records through the selected parent sessions. */
export async function* readSubagentWork(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  signal: AbortSignal
): AsyncGenerator<Event> {
  for (const batch of batched(keys, 256)) {
    const launches = new Map<string, z.infer<typeof child>>();
    const parents = new Map<string, AgentWorkSession>();
    const ompAliases = new Map<string, z.infer<typeof child> | null>();
    for await (const launch of pages(store, children, decode(child), batch, cut, signal)) {
      launches.set(sessionKey(launch.host, launch.id), launch);
      const parent = sessionKey(launch.host, launch.sessionId);
      parents.set(parent, [launch.host, launch.sessionId]);
      if (launch.format === "omp" && launch.role)
        uniqueName(ompAliases, sessionKey(parent, launch.role), launch);
    }
    if (launches.size === 0) continue;
    const codexAliases = new Map<string, z.infer<typeof child> | null>();
    const codexReturns = new Map<string, { at: number; text: string }>();
    const returns = new Map<z.infer<typeof child>, { at: number; text: string }>();
    for await (const capture of pages(
      store,
      returned,
      decode(returnedRow),
      [...parents.values()],
      cut,
      signal
    )) {
      const parent = sessionKey(capture.host, capture.sessionId);
      if (capture.origin === "codex:item:SubAgentActivity") {
        const parsed = codexThread.safeParse(JSON.parse(capture.text));
        if (!parsed.success) continue;
        const launch = launches.get(sessionKey(capture.host, parsed.data.agent_thread_id));
        if (launch?.sessionId === capture.sessionId && launch.format === "codex")
          uniqueName(codexAliases, sessionKey(parent, parsed.data.agent_path), launch);
      } else if (capture.origin === "inter_agent") {
        const native = nativeInterAgent.exec(capture.text);
        const sender = native?.[1];
        if (
          sender &&
          native?.[3] === "FINAL_ANSWER" &&
          sender === native[5] &&
          native[2] === native[4]
        ) {
          const key = sessionKey(parent, sender);
          const previous = codexReturns.get(key);
          if (!previous || capture.at > previous.at)
            codexReturns.set(key, {
              at: capture.at,
              text: (native[6] ?? "").trim().slice(0, 1000),
            });
        }
      } else {
        for (const [, attributes = "", body = ""] of capture.text.matchAll(
          /<task-result\b([^>]*)>([\s\S]*?)<\/task-result>/g
        )) {
          const id = /\bid="([^"]+)"/.exec(attributes)?.[1];
          if (!id || !/\bstatus="completed"/.test(attributes)) continue;
          const confirmed = launches.get(sessionKey(capture.host, id));
          const launch =
            confirmed?.format === "omp" && confirmed.sessionId === capture.sessionId
              ? confirmed
              : ompAliases.get(sessionKey(parent, id));
          if (
            !launch ||
            capture.at < launch.at ||
            (returns.get(launch)?.at ?? -Infinity) >= capture.at
          )
            continue;
          const detail = /<(output|preview)\b[^>]*>([\s\S]*?)<\/\1>/.exec(body)?.[2] ?? body;
          returns.set(launch, { at: capture.at, text: detail.trim().slice(0, 1000) });
        }
      }
    }
    for (const [alias, capture] of codexReturns) {
      const launch = codexAliases.get(alias);
      if (launch && capture.at >= launch.at && (returns.get(launch)?.at ?? -Infinity) < capture.at)
        returns.set(launch, capture);
    }
    for (const launch of launches.values()) {
      const nativeBrief = launch.brief ? nativeInterAgent.exec(launch.brief) : null;
      yield {
        host: launch.host,
        sessionId: launch.sessionId,
        at: launch.at,
        id: `subagent-${launch.id}`,
        kind: "subagent",
        name: launch.title || launch.role || "Unknown subagent",
        detail: nativeBrief?.[3] === "NEW_TASK" ? nativeBrief[6]?.trim() || null : launch.brief,
        peerSession: launch.id,
        peerHost: launch.host,
        result: returns.get(launch)?.text || null,
      };
    }
  }
}

/** Finds dirty sessions from usage-only resets and from records that enter the rolling tail. */
export async function* readAgentWorkChanges(
  store: StoreReader,
  cut: ReadCut,
  keys: readonly AgentWorkSession[],
  fromTail: number,
  signal: AbortSignal
): AsyncGenerator<AgentWorkSession> {
  for (const batch of batched(keys, 1024)) {
    signal.throwIfAborted();
    const expected = new Set(batch.map(([host, sessionId]) => sessionKey(host, sessionId)));
    if (cut.previous !== null && cut.previous < (cut.observedAt ?? cut.to)) {
      for await (const row of store(
        usageChanges,
        { ...bindings(batch, cut), previous: cut.previous },
        decode(session),
        signal
      )) {
        checkKey(row, expected);
        yield [row.host, row.sessionId];
      }
    }
    if (fromTail < cut.to) {
      for await (const row of store(
        tailChanges,
        bindings(batch, { ...cut, from: fromTail }),
        decode(session),
        signal
      )) {
        checkKey(row, expected);
        yield [row.host, row.sessionId];
      }
    }
  }
}
