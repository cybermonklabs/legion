import { z } from "zod";
import type { Coverage } from "../../../shared/contract";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { FleetPlacement } from "./runtime";

export interface FleetTranscript {
  host: string;
  id: string;
  title: string | null;
  parentId: string | null;
  startedAt: number;
  endedAt: number | null;
  placementHost?: string;
  activity: { at: number; kind: string } | null;
  first: { at: number; kind: string; starter: string | null } | null;
  call: {
    at: number;
    tool: string;
    firstAt: number | null;
    repeats: number | null;
    arguments: string | null;
  } | null;
  file?: { path: string; bytes: number; digest: string };
  checkedThrough: number | null;
}

export interface FleetPrice { host: string; id: string; at: number; usd: number }
export interface FleetTranscripts {
  sessions: FleetTranscript[];
  prices: FleetPrice[];
  coverage: Coverage[];
}

const key = z.string().min(1);
const nullableKey = key.nullable();
const count = z.union([z.number(), z.string().regex(/^\d+$/).transform(Number)])
  .pipe(z.int().nonnegative());
const time = count.pipe(z.number().max(8_640_000_000_000_000));
const identity = { host: key, id: key };
const sessionRow = z.strictObject({
  ...identity, path: key, format: key, machine: nullableKey, title: z.string().nullable(),
  parentId: nullableKey, startedAt: time, endedAt: time.nullable(), batch: count, lines: count,
});
const eventRow = z.strictObject({
  ...identity, rawLine: count, firstAt: time.nullable(), firstKind: nullableKey, firstRole: nullableKey,
  activityAt: time.nullable(), activityKind: nullableKey, untimedActivity: count,
});
const callRow = z.strictObject({
  ...identity, at: time, tool: key, firstAt: time.nullable(), repeats: count.nullable(),
  argumentKind: z.enum(["none", "empty", "object", "text"]), fields: count,
});
const fileRow = z.strictObject({
  ...identity, path: key, batch: count, bytes: count, digest: z.string().regex(/^[a-f0-9]{64}$/),
});
const pricesRow = z.strictObject({ ...identity, at: time, usd: z.number().nonnegative() });
const importRow = z.strictObject({ host: key, through: time });

type Session = z.infer<typeof sessionRow>;
type Identity = Pick<Session, "host" | "id">;
const sessionKey = ({ host, id }: Identity) => JSON.stringify([host, id]);
const upper = "fromUnixTimestamp64Milli({to:Int64})";
const lower = "fromUnixTimestamp64Milli({from:Int64})";
const observed = "fromUnixTimestamp64Milli({observedAt:Int64})";
const idSet = "{ids:Array(String)}";
const parentSet = "{parents:Array(String)}";
const files = "arrayMap(f -> (f[1], f[2], f[3]), {files:Array(Array(String))})";
const committed = `SELECT host, batch FROM transcripts.loads FINAL
  WHERE host IN {hosts:Array(String)} AND loaded_at < ${observed}`;
const inFile = `(host, session_id, raw_file) IN ${files} AND (host, batch) IN (SELECT host, batch FROM committed)`;
const activityKinds = "('assistant', 'thinking', 'user', 'tool_call', 'tool_result', 'error', 'compaction')";

const sessionsSql = `-- fleet: sessions
WITH candidates AS (
  SELECT DISTINCT session_id FROM transcripts.sessions
  WHERE parent_session IN ${parentSet} AND started_at < ${upper}
    AND coalesce(ended_at, started_at) >= ${lower}
), latest AS (
  SELECT host, session_id,
    argMax(tuple(path, format, machine, title, parent_session, started_at, ended_at, batch, n_lines),
      tuple(batch, n_lines, path)) AS metadata
  FROM transcripts.sessions
  WHERE (session_id IN ${idSet} OR session_id IN (SELECT session_id FROM candidates))
    AND (host, batch) IN (SELECT host, batch FROM transcripts.loads FINAL WHERE loaded_at < ${observed})
  GROUP BY host, session_id
)
SELECT toString(host) AS host, session_id AS id, metadata.1 AS path, toString(metadata.2) AS format,
  nullIf(metadata.3, '') AS machine, metadata.4 AS title, nullIf(metadata.5, '') AS parentId,
  toUnixTimestamp64Milli(assumeNotNull(metadata.6)) AS startedAt,
  toUnixTimestamp64Milli(if(metadata.7 < ${upper}, metadata.7, NULL)) AS endedAt,
  metadata.8 AS batch, metadata.9 AS lines
FROM latest WHERE metadata.6 < ${upper}
  AND (session_id IN ${idSet} OR (metadata.5 IN ${parentSet} AND coalesce(metadata.7, metadata.6) >= ${lower}))`;

const toolRevisions = `SELECT host, session_id, call_id,
    argMax(tuple(started_at, ended_at, toString(tool), command, raw_line, result_line), (rev, batch)) AS entry
  FROM transcripts.tool_calls WHERE ${inFile}
  GROUP BY host, session_id, call_id`;

const eventsSql = `-- fleet: events
WITH committed AS (${committed}), calls AS (${toolRevisions}), events AS (
  SELECT host, session_id, ts, raw_line, seq,
    if(role = 'compaction', 'compaction', toString(kind)) AS eventKind, toString(role) AS eventRole
  FROM transcripts.messages WHERE ${inFile} AND kind != 'file' AND (ts IS NULL OR ts < ${upper})
  UNION ALL
  SELECT host, session_id, ts, raw_line, seq, 'assistant', 'assistant'
  FROM transcripts.usage WHERE ${inFile} AND role = 'assistant' AND (ts IS NULL OR ts < ${upper})
  UNION ALL
  SELECT host, session_id, entry.1, ifNull(entry.5, 0), toInt64(0), 'tool_call', 'tool_call'
  FROM calls WHERE entry.5 > 0 AND (entry.1 IS NULL OR entry.1 < ${upper})
  UNION ALL
  SELECT host, session_id, entry.2, ifNull(entry.6, 0), toInt64(0), 'tool_result', 'tool_result'
  FROM calls WHERE entry.2 < ${upper}
)
SELECT toString(host) AS host, session_id AS id, first.1 AS rawLine,
  toUnixTimestamp64Milli(first.2) AS firstAt, nullIf(first.3, '') AS firstKind,
  nullIf(first.4, '') AS firstRole, toUnixTimestamp64Milli(last.1) AS activityAt,
  nullIf(last.2, '') AS activityKind, untimedActivity
FROM (
  SELECT host, session_id,
    argMinIf(tuple(raw_line, ts, eventKind, eventRole),
      tuple(raw_line, seq, eventKind, eventRole, ifNull(toUnixTimestamp64Milli(ts), 0)), raw_line > 0) AS first,
    argMaxIf(tuple(ts, eventKind), tuple(ts, raw_line, seq, eventKind),
      ts IS NOT NULL AND eventKind IN ${activityKinds}) AS last,
    countIf(ts IS NULL AND eventKind IN ${activityKinds}) AS untimedActivity
  FROM events GROUP BY host, session_id
)`;

const callsSql = `-- fleet: calls
WITH committed AS (${committed}), calls AS (${toolRevisions}), last_calls AS (
  SELECT host, session_id, argMax(tuple(call_id, entry), tuple(entry.1, entry.5, call_id)) AS latest
  FROM calls WHERE entry.1 < ${upper} GROUP BY host, session_id
), matches AS (
  SELECT l.host AS host, l.session_id AS session_id, l.latest.2 AS last, c.entry.1 AS otherAt,
    c.call_id != l.latest.1 AND c.entry.1 >= ${lower} AND c.entry.1 < ${upper}
      AND c.entry.3 = l.latest.2.3 AND c.entry.4 = l.latest.2.4 AS sameCall
  FROM last_calls AS l
  LEFT JOIN calls AS c ON c.host = l.host AND c.session_id = l.session_id
)
SELECT toString(host) AS host, session_id AS id, toUnixTimestamp64Milli(assumeNotNull(last.1)) AS at,
  coalesce(nullIf(last.3, ''), 'Tool call') AS tool,
  toUnixTimestamp64Milli(minOrNullIf(otherAt, sameCall)) AS firstAt,
  if(empty(ifNull(last.3, '')) OR last.4 IS NULL, NULL, countIf(sameCall)) AS repeats,
  multiIf(last.4 IS NULL, 'none', trimBoth(last.4) IN ('', '[]'), 'empty',
    JSONType(ifNull(last.4, '')) = 'Object', 'object', 'text') AS argumentKind,
  length(JSONExtractKeys(ifNull(last.4, ''))) AS fields
FROM matches GROUP BY host, session_id, last`;

// A file-scoped response ID cannot prove equality across files. With no ID, the native record is the unit.
const pricesSql = `-- fleet: prices
WITH committed AS (${committed}), responses AS (
  SELECT host, session_id, argMax(tuple(ts, cost_usd), tuple(batch, raw_line, ts, cost_usd)) AS response
  FROM transcripts.usage
  WHERE ${inFile} AND role = 'assistant' AND isFinite(cost_usd) AND cost_usd >= 0
    AND ts >= ${lower} AND ts < ${upper}
  GROUP BY host, session_id, multiIf(
    response_id_kind = 'provider' AND notEmpty(response_id), tuple('provider', assumeNotNull(response_id), '', toInt64(0)),
    response_id_kind = 'file' AND notEmpty(response_id), tuple('file', assumeNotNull(response_id), raw_file, toInt64(0)),
    tuple('record', '', raw_file, raw_line))
)
SELECT toString(host) AS host, session_id AS id, toUnixTimestamp64Milli(assumeNotNull(response.1)) AS at,
  sum(assumeNotNull(response.2)) AS usd
FROM responses GROUP BY host, session_id, at ORDER BY host, session_id, at`;

const importsSql = `-- fleet: imports
SELECT toString(host) AS host, toUnixTimestamp64Milli(max(loaded_at)) AS through
FROM transcripts.loads FINAL WHERE host IN {hosts:Array(String)} AND loaded_at < ${observed}
GROUP BY host`;

// A digest alone can refer to a database row or duplicate prefix that produced no rows for this file.
const filesSql = `-- fleet: files
WITH committed AS (${committed}), selected AS (
  SELECT f[1] AS host, f[2] AS id, f[3] AS path, toInt32(f[4]) AS batch, toInt64(f[5]) AS lines
  FROM (SELECT arrayJoin({versions:Array(Array(String))}) AS f)
), resets AS (
  SELECT host, raw_file, max(batch) AS batch FROM transcripts.resets
  WHERE (host, raw_file) IN (SELECT host, path FROM selected)
  GROUP BY host, raw_file
), last_receipts AS (
  SELECT r.host AS host, r.raw_file AS raw_file, r.raw_line AS raw_line,
    argMax(tuple(r.source_offset, r.source_length, toString(r.status), r.drop_reason), r.batch) AS line
  FROM transcripts.line_receipts AS r
  INNER JOIN selected AS s ON (r.host, r.raw_file) = (s.host, s.path)
  LEFT JOIN resets AS x ON (r.host, r.raw_file) = (x.host, x.raw_file)
  WHERE (r.host, r.batch) IN (SELECT host, batch FROM committed)
    AND r.batch BETWEEN ifNull(x.batch, 0) AND s.batch
  GROUP BY r.host, r.raw_file, r.raw_line
), offsets AS (
  SELECT host, raw_file, raw_line, line,
    lagInFrame(line.1 + line.2, 1, toInt64(0))
      OVER (PARTITION BY host, raw_file ORDER BY raw_line) AS priorEnd
  FROM last_receipts
), verified AS (
  SELECT host, raw_file, toInt64(count()) AS lines, max(line.1 + line.2) AS bytes
  FROM offsets GROUP BY host, raw_file
  HAVING min(raw_line) = 1 AND max(raw_line) = lines
    AND countIf(line.1 != priorEnd OR line.2 <= 0
      OR line.3 NOT IN ('loaded', 'no_output') OR line.4 IS NOT NULL) = 0
)
SELECT toString(s.host) AS host, s.id AS id, s.path AS path, s.batch AS batch,
  d.bytes AS bytes, d.sha256 AS digest
FROM selected AS s
INNER JOIN verified AS r ON (r.host, r.raw_file, r.lines) = (s.host, s.path, s.lines)
INNER JOIN (
  SELECT host, path, batch, bytes, sha256 FROM transcripts.digests FINAL
  WHERE (host, path, batch) IN (SELECT host, path, batch FROM selected)
    AND (host, batch) IN (SELECT host, batch FROM committed)
    AND basis IN ('read', 'file') AND bytes > 0
) AS d ON (d.host, d.path, d.batch, d.bytes) = (s.host, s.path, s.batch, r.bytes)
WHERE s.host NOT IN (
  SELECT host FROM transcripts.load_starts WHERE host IN {hosts:Array(String)}
    AND (host, batch) NOT IN (SELECT host, batch FROM transcripts.loads FINAL WHERE host IN {hosts:Array(String)})
)`;

function* chunks<T>(items: Iterable<T>, size: number) {
  let batch: T[] = [];
  for (const item of items) {
    batch.push(item);
    if (batch.length === size) {
      yield batch;
      batch = [];
    }
  }
  if (batch.length) yield batch;
}

function argumentSummary(row: z.infer<typeof callRow>) {
  switch (row.argumentKind) {
    case "none": return null;
    case "empty": return "No arguments";
    case "object": return row.fields === 0 ? "No arguments" : `${row.fields} argument ${row.fields === 1 ? "field" : "fields"}`;
    case "text": return "Stored command text; not shown here";
  }
}

function firstEvent(row: z.infer<typeof eventRow>): FleetTranscript["first"] {
  if (row.rawLine === 0 || row.firstAt === null || row.firstKind === null) return null;
  const starter = row.firstKind === "user" ?
    row.firstRole === "user:agent" ? "Agent-attributed input" :
    row.firstRole === "user:scheduled" ? "Scheduled input" : null : null;
  return { at: row.firstAt, kind: row.firstKind, starter };
}

export async function readFleetTranscripts(
  store: StoreReader, cut: ReadCut, live: FleetPlacement[], signal: AbortSignal
): Promise<FleetTranscripts> {
  const observedAt = cut.observedAt ?? cut.to;
  if (![cut.from, cut.to, observedAt].every(Number.isSafeInteger) || cut.from >= cut.to || cut.to > observedAt)
    throw new RangeError("Invalid Fleet transcript cut.");
  signal.throwIfAborted();
  const read = <S extends z.ZodType>(sql: string, params: Params, schema: S, source: string) =>
    store(sql, { from: cut.from, to: cut.to, observedAt, ...params }, (raw) => {
      const row = schema.safeParse(raw);
      if (!row.success) throw new Error(`The activity store returned an invalid Fleet ${source} row.`);
      return row.data;
    }, signal);

  const liveById = new Map<string, Map<string, FleetPlacement>>();
  const hosts = new Set<string>();
  for (const placement of live) {
    hosts.add(placement.host);
    let placements = liveById.get(placement.id);
    if (!placements) liveById.set(placement.id, placements = new Map());
    placements.set(placement.host, placement);
  }
  const sessions = new Map<string, FleetTranscript>();
  const native = new Map<string, Session>();
  function witnessedPod(row: Session) {
    if (row.machine === null || row.machine === row.host) return undefined;
    const pod = liveById.get(row.id)?.get(row.machine);
    if (pod?.kind === "pod" && (pod.startedAt === null || (row.endedAt ?? -Infinity) >= pod.startedAt))
      return pod.host;
    return undefined;
  }
  function admit(row: Session) {
    const k = sessionKey(row);
    if (sessions.has(k)) return false;
    const placementHost = witnessedPod(row);
    const { host, id, title, parentId, startedAt, endedAt } = row;
    native.set(k, row);
    sessions.set(k, {
      host, id, title, parentId, startedAt, endedAt,
      ...(placementHost === undefined ? {} : { placementHost }),
      first: null, activity: null, call: null, checkedThrough: null,
    });
    return true;
  }
  const byId = new Map<string, Session[]>();
  async function lookupIds(ids: Set<string>) {
    for (const batch of chunks(ids, 200)) {
      const missing = batch.filter((id) => !byId.has(id));
      if (!missing.length) continue;
      for (const id of missing) byId.set(id, []);
      for await (const row of read(sessionsSql, { ids: missing, parents: [] }, sessionRow, "session")) {
        byId.get(row.id)?.push(row);
      }
    }
  }
  const seeds = new Set(liveById.keys());
  await lookupIds(seeds);
  let ancestors = new Set<string>();
  for (const id of seeds) {
    for (const row of byId.get(id) ?? []) {
      if (!liveById.get(id)?.has(row.host) && witnessedPod(row) === undefined) continue;
      if (admit(row) && row.parentId !== null) ancestors.add(row.parentId);
    }
  }
  while (ancestors.size) {
    await lookupIds(ancestors);
    const next = new Set<string>();
    for (const id of ancestors) {
      for (const row of byId.get(id) ?? []) {
        if (admit(row) && row.parentId !== null) next.add(row.parentId);
      }
    }
    ancestors = next;
  }
  let descendants = new Set([...native.values()].map(({ id }) => id));
  const expanded = new Set<string>();
  while (descendants.size) {
    const next = new Set<string>();
    for (const parents of chunks(descendants, 200)) {
      const parentSet = new Set(parents);
      for (const id of parents) expanded.add(id);
      for await (const row of read(sessionsSql, { ids: [], parents }, sessionRow, "session")) {
        if (row.parentId !== null && parentSet.has(row.parentId) && admit(row) && !expanded.has(row.id))
          next.add(row.id);
      }
    }
    descendants = new Set([...next].filter((id) => !expanded.has(id)));
  }

  const prices: FleetPrice[] = [];
  const incompleteActivity = new Set<string>();
  const partialHosts = new Set<string>();
  function activityIncomplete(row: Identity) {
    incompleteActivity.add(sessionKey(row));
    partialHosts.add(row.host);
  }
  for (const batch of chunks(native.values(), 100)) {
    const params = { files: batch.map(({ host, id, path }) => [host, id, path]), hosts: [...new Set(batch.map(({ host }) => host))] };
    try {
      for await (const row of read(eventsSql, params, eventRow, "event")) {
        const session = sessions.get(sessionKey(row));
        if (!session) continue;
        if (row.firstAt === null || row.firstAt < cut.to) session.first = firstEvent(row);
        if (row.activityAt !== null && row.activityAt < cut.to && row.activityKind !== null)
          session.activity = { at: row.activityAt, kind: row.activityKind };
        if (row.untimedActivity > 0) activityIncomplete(row);
      }
    } catch {
      signal.throwIfAborted();
      for (const row of batch) activityIncomplete(row);
    }
    for await (const row of read(pricesSql, params, pricesRow, "price")) {
      if (sessions.has(sessionKey(row)) && row.at >= cut.from && row.at < cut.to) prices.push(row);
    }
  }
  const liveFiles: Session[] = [];
  for (const [k, row] of native) {
    const session = sessions.get(k)!;
    if (liveById.get(row.id)?.has(row.host) || session.placementHost !== undefined) {
      liveFiles.push(row);
      hosts.add(row.host);
    }
  }
  for (const batch of chunks(liveFiles, 32)) {
    const params = { files: batch.map(({ host, id, path }) => [host, id, path]), hosts: [...new Set(batch.map(({ host }) => host))] };
    try {
      for await (const row of read(callsSql, params, callRow, "call")) {
        const session = sessions.get(sessionKey(row));
        if (!session || row.at >= cut.to) continue;
        session.call = { at: row.at, tool: row.tool, firstAt: row.firstAt,
          repeats: row.repeats, arguments: argumentSummary(row) };
      }
    } catch {
      signal.throwIfAborted();
      for (const row of batch) activityIncomplete(row);
    }
    const versions = batch.filter((row) =>
      row.format === "omp" && row.path.endsWith(".jsonl") && !incompleteActivity.has(sessionKey(row)))
      .map(({ host, id, path, batch, lines }) => [host, id, path, String(batch), String(lines)]);
    if (!versions.length) continue;
    for await (const row of read(filesSql, { hosts: params.hosts, versions }, fileRow, "file")) {
      const k = sessionKey(row);
      const saved = native.get(k);
      if (saved?.path === row.path && saved.batch === row.batch && !incompleteActivity.has(k)) {
        sessions.get(k)!.file = { path: row.path, bytes: row.bytes, digest: row.digest };
      }
    }
  }
  const imports = new Map<string, number>();
  for (const batch of chunks(hosts, 200)) {
    for await (const row of read(importsSql, { hosts: batch }, importRow, "import")) {
      if (hosts.has(row.host) && row.through < observedAt) imports.set(row.host, row.through);
    }
  }
  const coverage: Coverage[] = [...hosts].map((host) => {
    const through = imports.get(host);
    return { source: "Fleet transcript imports", host, through: through === undefined ? null : new Date(through).toISOString(),
      state: through === undefined ? "unknown" : through >= cut.to ? "complete" : "partial",
      detail: through === undefined ? "No committed host import before this observation." :
        "Latest committed host import. It does not certify a file." };
  });
  for (const host of partialHosts) coverage.push({
    source: "Fleet transcript activity", host, through: null, state: "partial",
    detail: "Some transcript activity could not be read or had no event time.",
  });
  signal.throwIfAborted();
  return { sessions: [...sessions.values()], prices, coverage };
}
