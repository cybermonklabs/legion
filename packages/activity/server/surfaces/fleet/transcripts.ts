import { z } from "zod";
import type { Coverage } from "../../../shared/contract";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { FileTail } from "./file-coverage";
import type { FleetPlacement } from "./runtime";

export const spendBucketMs = 300_000;

export interface FleetTranscript {
  host: string;
  id: string;
  title: string | null;
  parentId: string | null;
  startedAt: number;
  endedAt: number | null;
  batch: number;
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
  file?: FileTail;
  checkedThrough: number | null;
}

export interface FleetSpendBucket {
  host: string;
  id: string;
  bucket: number;
  usd: number;
  responses: number;
}
export interface FleetSpend {
  pass: "full" | "delta";
  // Members whose window spend these buckets replace, at the batch they were read from.
  members: { host: string; id: string; batch: number }[];
  buckets: FleetSpendBucket[];
}
export interface FleetTranscripts {
  sessions: FleetTranscript[];
  spend: FleetSpend | null;
  coverage: Coverage[];
}

const key = z.string().min(1);
const nullableKey = key.nullable();
const count = z
  .union([z.number(), z.string().regex(/^\d+$/).transform(Number)])
  .pipe(z.int().nonnegative());
const signed = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.int());
const time = count.pipe(z.number().max(8_640_000_000_000_000));
const identity = { host: key, id: key };
const sessionRow = z.strictObject({
  ...identity,
  path: key,
  format: key,
  machine: nullableKey,
  title: z.string().nullable(),
  parentId: nullableKey,
  startedAt: time,
  endedAt: time.nullable(),
  batch: count,
  lines: count,
});
const memberRow = z.strictObject({
  ...identity,
  root: key,
  title: z.string().nullable(),
  parentId: nullableKey,
  startedAt: time,
  endedAt: time.nullable(),
  batch: count,
  changed: z.union([z.boolean(), z.literal(0), z.literal(1)]),
});
const eventRow = z.strictObject({
  ...identity,
  rawLine: count,
  firstAt: time.nullable(),
  firstKind: nullableKey,
  firstRole: nullableKey,
  activityAt: time.nullable(),
  activityKind: nullableKey,
  untimedActivity: count,
});
const callRow = z.strictObject({
  ...identity,
  at: time,
  tool: key,
  firstAt: time.nullable(),
  repeats: count.nullable(),
  argumentKind: z.enum(["none", "empty", "object", "text"]),
  fields: count,
});
const tailRow = z.strictObject({
  ...identity,
  path: key,
  offset: count,
  length: count,
  sha256: z.string().regex(/^[a-f0-9]{64}$/),
});
const spendRow = z.strictObject({
  ...identity,
  bucket: signed,
  usd: z.number().nonnegative(),
  responses: count,
});
const importRow = z.strictObject({ host: key, through: time });

type Session = z.infer<typeof sessionRow>;
type Identity = Pick<Session, "host" | "id">;
const sessionKey = ({ host, id }: Identity) => JSON.stringify([host, id]);
const upper = "fromUnixTimestamp64Milli({to:Int64})";
const lower = "fromUnixTimestamp64Milli({from:Int64})";
const observed = "fromUnixTimestamp64Milli({observedAt:Int64})";
const committed = `SELECT host, batch, loaded_at FROM transcripts.loads FINAL WHERE loaded_at < ${observed}`;
const isCommitted = "(host, batch) IN (SELECT host, batch FROM committed)";
const files = `files AS (
  SELECT f[1] AS host, f[2] AS session_id, f[3] AS raw_file FROM (SELECT arrayJoin({files:Array(Array(String))}) AS f)
)`;
// An IN list built with arrayMap is not used for index analysis. A subquery set is.
const inFile = `(host, session_id, raw_file) IN (SELECT host, session_id, raw_file FROM files) AND ${isCommitted}`;
const activityKinds =
  "('assistant', 'thinking', 'user', 'tool_call', 'tool_result', 'error', 'compaction')";
// Harness notices come before the conversation and do not say who started it.
const conversationKinds = "('user', 'assistant', 'thinking', 'tool_call')";

const sessionsSql = `-- fleet: sessions
WITH committed AS (${committed})
SELECT toString(host) AS host, session_id AS id, m.1 AS path, toString(m.2) AS format,
  nullIf(m.3, '') AS machine, m.4 AS title, nullIf(m.5, '') AS parentId,
  toUnixTimestamp64Milli(assumeNotNull(m.6)) AS startedAt,
  toUnixTimestamp64Milli(if(m.7 < ${upper}, m.7, NULL)) AS endedAt, m.8 AS batch, m.9 AS lines
FROM (
  SELECT host, session_id,
    argMax(tuple(path, format, machine, title, parent_session, started_at, ended_at, batch, n_lines),
      tuple(batch, n_lines, path)) AS m
  FROM transcripts.sessions WHERE session_id IN {ids:Array(String)} AND ${isCommitted}
  GROUP BY host, session_id
) WHERE m.6 < ${upper}`;

// The tree is every recorded descendant of a seed whose span overlaps the window, found in the store.
// With {since} set, a member changed when a batch that touched it committed at or after {since}.
// Without it, every member counts as changed, including sessions older than the batch feed.
const treeCte = `committed AS (${committed}), edges AS (
  SELECT session_id, parent_session AS parent FROM transcripts.sessions
  WHERE notEmpty(ifNull(parent_session, '')) AND coalesce(ended_at, started_at) >= ${lower}
    AND started_at < ${upper} AND ${isCommitted}
  GROUP BY session_id, parent_session
), tree AS (
  SELECT seed.1 AS session_id, seed.2 AS root, 0 AS depth
  FROM (SELECT arrayJoin(arrayZip({seeds:Array(String)}, {roots:Array(String)})) AS seed)
  UNION ALL
  SELECT e.session_id, t.root, t.depth + 1 FROM edges AS e INNER JOIN tree AS t ON e.parent = t.session_id
  WHERE t.depth < 64
), placed AS (
  SELECT session_id, any(root) AS root FROM tree GROUP BY session_id
), changed AS (
  SELECT DISTINCT host, session_id FROM events.session_batches
  WHERE {since:Int64} > 0 AND session_id IN (SELECT session_id FROM placed)
    AND (host, batch) IN (SELECT host, batch FROM committed WHERE loaded_at >= fromUnixTimestamp64Milli({since:Int64}))
)`;

const membersSql = `-- fleet: members
WITH RECURSIVE ${treeCte}, latest AS (
  SELECT host, session_id,
    argMax(tuple(title, parent_session, started_at, ended_at, batch), tuple(batch, n_lines, path)) AS m
  FROM transcripts.sessions WHERE session_id IN (SELECT session_id FROM placed) AND ${isCommitted}
  GROUP BY host, session_id
)
SELECT toString(l.host) AS host, l.session_id AS id, p.root AS root, l.m.1 AS title,
  nullIf(l.m.2, '') AS parentId, toUnixTimestamp64Milli(assumeNotNull(l.m.3)) AS startedAt,
  toUnixTimestamp64Milli(if(l.m.4 < ${upper}, l.m.4, NULL)) AS endedAt, l.m.5 AS batch,
  ({since:Int64} = 0 OR (l.host, l.session_id) IN (SELECT host, session_id FROM changed)) AS changed
FROM latest AS l INNER JOIN placed AS p ON p.session_id = l.session_id
WHERE l.m.3 < ${upper}`;

// Rows after a file's last reset are its current copy. A response with a provider ID counts once
// per session. A file-scoped ID cannot prove equality across files. With no ID, the record is the unit.
const spendSql = `-- fleet: spend
WITH RECURSIVE ${treeCte}, members AS (
  SELECT host, session_id, argMax(path, tuple(batch, n_lines, path)) AS path
  FROM transcripts.sessions
  WHERE session_id IN (SELECT session_id FROM placed) AND ${isCommitted}
    AND ({since:Int64} = 0 OR (host, session_id) IN (SELECT host, session_id FROM changed))
  GROUP BY host, session_id
), resets AS (
  SELECT host, raw_file, max(batch) AS reset_batch FROM transcripts.resets
  WHERE (host, raw_file) IN (SELECT host, path FROM members) AND ${isCommitted}
  GROUP BY host, raw_file
), priced AS (
  SELECT u.host AS h, u.session_id AS s, u.ts AS ts, u.cost_usd AS cost, u.batch AS b,
    cityHash64(
      if(u.response_id_kind = 'provider' AND notEmpty(u.response_id), u.response_id, ''),
      if(u.response_id_kind = 'provider' AND notEmpty(u.response_id), '', u.raw_file),
      if(u.response_id_kind = 'file' AND notEmpty(u.response_id), u.response_id, ''),
      if(u.response_id_kind IN ('provider', 'file') AND notEmpty(ifNull(u.response_id, '')), 0, u.raw_line)
    ) AS response
  FROM transcripts.usage AS u LEFT JOIN resets AS x ON u.host = x.host AND u.raw_file = x.raw_file
  WHERE (u.host, u.session_id, u.raw_file) IN (SELECT host, session_id, path FROM members)
    AND (u.host, u.batch) IN (SELECT host, batch FROM committed) AND u.batch >= ifNull(x.reset_batch, 0)
    AND u.role = 'assistant' AND isFinite(u.cost_usd) AND u.cost_usd >= 0
    AND u.ts >= ${lower} AND u.ts < ${upper}
), responses AS (
  SELECT h, s, argMax(tuple(ts, cost), b) AS r FROM priced GROUP BY h, s, response
)
SELECT toString(h) AS host, s AS id, intDiv(toUnixTimestamp64Milli(assumeNotNull(r.1)), ${spendBucketMs}) AS bucket,
  sum(assumeNotNull(r.2)) AS usd, count() AS responses
FROM responses GROUP BY h, s, bucket`;

const eventsSql = `-- fleet: events
WITH committed AS (${committed}), ${files}, calls AS (
  SELECT host, session_id, call_id,
    argMax(tuple(started_at, ended_at, raw_line, result_line), (rev, batch)) AS entry
  FROM transcripts.tool_calls WHERE ${inFile} GROUP BY host, session_id, call_id
), events AS (
  SELECT host, session_id, ts, raw_line, seq,
    if(role = 'compaction', 'compaction', toString(kind)) AS eventKind, toString(role) AS eventRole
  FROM transcripts.messages WHERE ${inFile} AND kind != 'file' AND (ts IS NULL OR ts < ${upper})
  UNION ALL
  SELECT host, session_id, ts, raw_line, seq, 'assistant', 'assistant'
  FROM transcripts.usage WHERE ${inFile} AND role = 'assistant' AND (ts IS NULL OR ts < ${upper})
  UNION ALL
  -- A call is part of the assistant message on its line, so it sorts after that message's rows.
  SELECT host, session_id, entry.1, ifNull(entry.3, 0), toInt64(9223372036854775807), 'tool_call', 'tool_call'
  FROM calls WHERE entry.3 > 0 AND (entry.1 IS NULL OR entry.1 < ${upper})
  UNION ALL
  SELECT host, session_id, entry.2, ifNull(entry.4, 0), toInt64(0), 'tool_result', 'tool_result'
  FROM calls WHERE entry.2 < ${upper}
)
SELECT toString(host) AS host, session_id AS id, first.1 AS rawLine,
  toUnixTimestamp64Milli(first.2) AS firstAt, nullIf(first.3, '') AS firstKind,
  nullIf(first.4, '') AS firstRole, toUnixTimestamp64Milli(last.1) AS activityAt,
  nullIf(last.2, '') AS activityKind, untimedActivity
FROM (
  SELECT host, session_id,
    argMinIf(tuple(raw_line, ts, eventKind, eventRole),
      tuple(raw_line, seq, eventKind, eventRole, ifNull(toUnixTimestamp64Milli(ts), 0)),
      raw_line > 0 AND eventKind IN ${conversationKinds}) AS first,
    argMaxIf(tuple(ts, eventKind), tuple(ts, raw_line, seq, eventKind),
      ts IS NOT NULL AND eventKind IN ${activityKinds}) AS last,
    countIf(ts IS NULL AND eventKind IN ${activityKinds}) AS untimedActivity
  FROM events GROUP BY host, session_id
)`;

// Commands are compared by hash so the read holds no command text, only the last call's.
const callsSql = `-- fleet: calls
WITH committed AS (${committed}), ${files}, calls AS (
  SELECT host, session_id, call_id,
    argMax(tuple(started_at, toString(tool), cityHash64(command), command IS NULL), (rev, batch)) AS entry
  FROM transcripts.tool_calls WHERE ${inFile} GROUP BY host, session_id, call_id
), last_calls AS (
  SELECT host, session_id, argMax(tuple(call_id, entry), tuple(entry.1, call_id)) AS latest
  FROM calls WHERE entry.1 < ${upper} GROUP BY host, session_id
), repeats AS (
  SELECT l.host AS host, l.session_id AS session_id, l.latest AS latest,
    countIf(c.call_id != l.latest.1 AND c.entry.1 >= ${lower} AND c.entry.1 < ${upper}
      AND c.entry.2 = l.latest.2.2 AND c.entry.3 = l.latest.2.3) AS same,
    minIf(c.entry.1, c.call_id != l.latest.1 AND c.entry.1 >= ${lower} AND c.entry.1 < ${upper}
      AND c.entry.2 = l.latest.2.2 AND c.entry.3 = l.latest.2.3) AS firstSame
  FROM last_calls AS l INNER JOIN calls AS c ON c.host = l.host AND c.session_id = l.session_id
  GROUP BY l.host, l.session_id, l.latest
), detail AS (
  SELECT host, session_id, call_id, argMax(command, (rev, batch)) AS command FROM transcripts.tool_calls
  WHERE ${inFile} AND (host, session_id, call_id) IN (SELECT host, session_id, latest.1 FROM last_calls)
  GROUP BY host, session_id, call_id
)
SELECT toString(r.host) AS host, r.session_id AS id, toUnixTimestamp64Milli(assumeNotNull(r.latest.2.1)) AS at,
  coalesce(nullIf(r.latest.2.2, ''), 'Tool call') AS tool,
  if(r.same = 0, NULL, toUnixTimestamp64Milli(r.firstSame)) AS firstAt,
  if(empty(r.latest.2.2) OR r.latest.2.4, NULL, r.same) AS repeats,
  multiIf(d.command IS NULL, 'none', trimBoth(d.command) IN ('', '[]'), 'empty',
    JSONType(ifNull(d.command, '')) = 'Object', 'object', 'text') AS argumentKind,
  length(JSONExtractKeys(ifNull(d.command, ''))) AS fields
FROM repeats AS r LEFT JOIN detail AS d ON d.host = r.host AND d.session_id = r.session_id AND d.call_id = r.latest.1`;

const importsSql = `-- fleet: imports
SELECT toString(host) AS host, toUnixTimestamp64Milli(max(loaded_at)) AS through
FROM transcripts.loads FINAL WHERE host IN {hosts:Array(String)} AND loaded_at < ${observed}
GROUP BY host`;

// The receipt of a revision's last line, read after the file's last reset. A source length excludes
// the line's newline.
const tailsSql = `-- fleet: tails
WITH committed AS (${committed}), selected AS (
  SELECT f[1] AS host, f[2] AS id, f[3] AS path, toInt32(f[4]) AS batch, toInt64(f[5]) AS lines
  FROM (SELECT arrayJoin({versions:Array(Array(String))}) AS f)
), resets AS (
  SELECT host, raw_file, max(batch) AS reset_batch FROM transcripts.resets
  WHERE (host, raw_file) IN (SELECT host, path FROM selected) AND ${isCommitted}
  GROUP BY host, raw_file
), receipts AS (
  SELECT s.host AS host, s.id AS id, s.path AS path,
    argMax(tuple(r.source_offset, r.source_length, r.source_line_sha256, toString(r.status), r.drop_reason), r.batch) AS line
  FROM transcripts.line_receipts AS r
  INNER JOIN selected AS s ON r.host = s.host AND r.raw_file = s.path AND r.raw_line = s.lines
  LEFT JOIN resets AS x ON r.host = x.host AND r.raw_file = x.raw_file
  WHERE (r.host, r.raw_file, r.raw_line) IN (SELECT host, path, lines FROM selected)
    AND (r.host, r.batch) IN (SELECT host, batch FROM committed)
    AND r.batch BETWEEN ifNull(x.reset_batch, 0) AND s.batch
  GROUP BY s.host, s.id, s.path
)
SELECT toString(host) AS host, id, path, line.1 AS offset, line.2 AS length, line.3 AS sha256
FROM receipts WHERE line.4 IN ('loaded', 'no_output') AND line.5 IS NULL AND line.2 > 0`;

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
    case "none":
      return null;
    case "empty":
      return "No arguments";
    case "object":
      return row.fields === 0
        ? "No arguments"
        : `${row.fields} argument ${row.fields === 1 ? "field" : "fields"}`;
    case "text":
      return "Stored command text; not shown here";
  }
}

function firstEvent(row: z.infer<typeof eventRow>): FleetTranscript["first"] {
  if (row.rawLine === 0 || row.firstAt === null || row.firstKind === null) return null;
  const starter =
    row.firstKind === "user"
      ? row.firstRole === "user:agent"
        ? "Agent-attributed input"
        : row.firstRole === "user:scheduled"
          ? "Scheduled input"
          : null
      : null;
  return { at: row.firstAt, kind: row.firstKind, starter };
}

// A full pass rebuilds every member's spend. Between passes, only members a new batch touched change.
export function spendPass({ previous, observedAt, to }: ReadCut): FleetSpend["pass"] {
  const now = observedAt ?? to;
  return previous === null || Math.floor(previous / 3_600_000) !== Math.floor(now / 3_600_000)
    ? "full"
    : "delta";
}

const membersPerSpendRead = 8_000;

export async function readFleetTranscripts(
  store: StoreReader,
  cut: ReadCut,
  live: FleetPlacement[],
  signal: AbortSignal
): Promise<FleetTranscripts> {
  const observedAt = cut.observedAt ?? cut.to;
  if (
    ![cut.from, cut.to, observedAt].every(Number.isSafeInteger) ||
    cut.from >= cut.to ||
    cut.to > observedAt
  )
    throw new RangeError("Invalid Fleet transcript cut.");
  signal.throwIfAborted();
  const read = <S extends z.ZodType>(
    sql: string,
    params: Params,
    schema: S,
    source: string,
    seconds?: number
  ) =>
    store(
      sql,
      { from: cut.from, to: cut.to, observedAt, ...params },
      (raw) => {
        const row = schema.safeParse(raw);
        if (!row.success)
          throw new Error(`The activity store returned an invalid Fleet ${source} row.`);
        return row.data;
      },
      signal,
      seconds
    );

  const liveById = new Map<string, Map<string, FleetPlacement>>();
  const hosts = new Set<string>();
  for (const placement of live) {
    hosts.add(placement.host);
    const placements = liveById.get(placement.id) ?? new Map<string, FleetPlacement>();
    placements.set(placement.host, placement);
    liveById.set(placement.id, placements);
  }
  const sessions = new Map<string, FleetTranscript>();
  const liveFiles = new Map<string, Session>();
  function witnessedPod(row: Session) {
    if (row.machine === null || row.machine === row.host) return undefined;
    const pod = liveById.get(row.id)?.get(row.machine);
    if (
      pod?.kind === "pod" &&
      (pod.startedAt === null || (row.endedAt ?? -Infinity) >= pod.startedAt)
    )
      return pod.host;
    return undefined;
  }
  function admit(row: Omit<FleetTranscript, "activity" | "first" | "call" | "checkedThrough">) {
    const k = sessionKey(row);
    if (sessions.has(k)) return false;
    sessions.set(k, { ...row, activity: null, first: null, call: null, checkedThrough: null });
    return true;
  }

  // Live matches and their recorded ancestors, at any age.
  const byId = new Map<string, Session[]>();
  async function lookup(ids: Iterable<string>) {
    for (const batch of chunks(
      [...ids].filter((id) => !byId.has(id)),
      2_000
    )) {
      for (const id of batch) byId.set(id, []);
      for await (const row of read(sessionsSql, { ids: batch }, sessionRow, "session"))
        byId.get(row.id)?.push(row);
    }
  }
  await lookup(liveById.keys());
  const parentOf = new Map<string, string | null>();
  let ancestors = new Set<string>();
  for (const id of liveById.keys()) {
    for (const row of byId.get(id) ?? []) {
      const placementHost = liveById.get(id)?.has(row.host) ? undefined : witnessedPod(row);
      if (!liveById.get(id)?.has(row.host) && placementHost === undefined) continue;
      const { host, title, parentId, startedAt, endedAt, batch } = row;
      admit({
        host,
        id,
        title,
        parentId,
        startedAt,
        endedAt,
        batch,
        ...(placementHost ? { placementHost } : {}),
      });
      liveFiles.set(sessionKey(row), row);
      hosts.add(row.host);
      parentOf.set(id, parentId);
      if (parentId !== null) ancestors.add(parentId);
    }
  }
  while (ancestors.size) {
    await lookup(ancestors);
    const next = new Set<string>();
    for (const id of ancestors) {
      if (parentOf.has(id)) continue;
      parentOf.set(id, null);
      for (const { host, title, parentId, startedAt, endedAt, batch } of byId.get(id) ?? []) {
        admit({ host, id, title, parentId, startedAt, endedAt, batch });
        if (parentId !== null && parentOf.get(id) === null) {
          parentOf.set(id, parentId);
          next.add(parentId);
        }
      }
    }
    ancestors = next;
  }
  const rootOf = (id: string) => {
    const seen = new Set<string>();
    let current = id;
    for (
      let parent = parentOf.get(current);
      parent && byId.get(parent)?.length && !seen.has(parent);
      parent = parentOf.get(current)
    ) {
      seen.add(current);
      current = parent;
    }
    return current;
  };
  const seeds = [...parentOf.keys()].filter((id) => byId.get(id)?.length);
  const roots = seeds.map(rootOf);
  const pass = spendPass(cut);
  const since = pass === "full" ? 0 : (cut.previous ?? 0);

  // Every recorded descendant, read in one statement. Members are keyed by host and session.
  const membersByRoot = new Map<string, number>();
  const changedByRoot = new Map<string, number>();
  const changed: FleetSpend["members"] = [];
  if (seeds.length) {
    for await (const row of read(membersSql, { seeds, roots, since }, memberRow, "member", 60)) {
      const { host, id, title, parentId, startedAt, endedAt, batch } = row;
      admit({ host, id, title, parentId, startedAt, endedAt, batch });
      membersByRoot.set(row.root, (membersByRoot.get(row.root) ?? 0) + 1);
      if (row.changed === true || row.changed === 1) {
        changed.push({ host, id, batch });
        changedByRoot.set(row.root, (changedByRoot.get(row.root) ?? 0) + 1);
      }
    }
  }

  const incompleteActivity = new Set<string>();
  const partialHosts = new Set<string>();
  function activityIncomplete(row: Identity) {
    incompleteActivity.add(sessionKey(row));
    partialHosts.add(row.host);
  }
  for (const batch of chunks(liveFiles.values(), 32)) {
    const params = { files: batch.map(({ host, id, path }) => [host, id, path]) };
    try {
      for await (const row of read(eventsSql, params, eventRow, "event", 60)) {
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
    try {
      for await (const row of read(callsSql, params, callRow, "call", 60)) {
        const session = sessions.get(sessionKey(row));
        if (!session || row.at >= cut.to) continue;
        session.call = {
          at: row.at,
          tool: row.tool,
          firstAt: row.firstAt,
          repeats: row.repeats,
          arguments: argumentSummary(row),
        };
      }
    } catch {
      signal.throwIfAborted();
      for (const row of batch) activityIncomplete(row);
    }
  }
  const versions = [...liveFiles.values()]
    .filter(
      (row) =>
        row.format === "omp" &&
        row.path.endsWith(".jsonl") &&
        !incompleteActivity.has(sessionKey(row))
    )
    .map(({ host, id, path, batch, lines }) => [host, id, path, String(batch), String(lines)]);
  for (const batch of chunks(versions, 200)) {
    for await (const row of read(tailsSql, { versions: batch }, tailRow, "receipt")) {
      const k = sessionKey(row);
      const saved = liveFiles.get(k);
      if (saved?.path === row.path && !incompleteActivity.has(k))
        sessions.get(k)!.file = {
          path: row.path,
          offset: row.offset,
          length: row.length,
          sha256: row.sha256,
        };
    }
  }

  const coverage: Coverage[] = [];
  let spend: FleetSpend | null = null;
  if (changed.length === 0) spend = { pass, members: [], buckets: [] };
  else {
    try {
      const buckets: FleetSpendBucket[] = [];
      const groups: { seeds: string[]; roots: string[] }[] = [];
      let group = { seeds: [] as string[], roots: [] as string[] };
      let size = 0;
      const seedsByRoot = Map.groupBy(
        seeds.map((seed, i) => [seed, roots[i]!] as const),
        ([, root]) => root
      );
      for (const [root, members] of seedsByRoot) {
        const weight = changedByRoot.get(root) ?? 0;
        if (weight === 0) continue;
        if (size > 0 && size + weight > membersPerSpendRead) {
          groups.push(group);
          group = { seeds: [], roots: [] };
          size = 0;
        }
        for (const [seed] of members) {
          group.seeds.push(seed);
          group.roots.push(root);
        }
        size += weight;
      }
      if (size > 0) groups.push(group);
      for (const params of groups) {
        for await (const row of read(spendSql, { ...params, since }, spendRow, "spend", 120)) {
          if (sessions.has(sessionKey(row))) buckets.push(row);
        }
      }
      spend = { pass, members: changed, buckets };
    } catch {
      signal.throwIfAborted();
      coverage.push({
        source: "Fleet recorded spend",
        host: null,
        through: null,
        state: "partial",
        detail:
          "The recorded price read failed. Sessions read before this refresh keep their earlier estimate.",
      });
    }
  }

  const imports = new Map<string, number>();
  for (const batch of chunks(hosts, 200)) {
    for await (const row of read(importsSql, { hosts: batch }, importRow, "import")) {
      if (hosts.has(row.host) && row.through < observedAt) imports.set(row.host, row.through);
    }
  }
  for (const host of hosts) {
    const through = imports.get(host);
    coverage.push({
      source: "Fleet transcript imports",
      host,
      through: through === undefined ? null : new Date(through).toISOString(),
      state: through === undefined ? "unknown" : through >= cut.to ? "complete" : "partial",
      detail:
        through === undefined
          ? "No committed host import before this observation."
          : "Latest committed host import. It does not certify a file.",
    });
  }
  for (const host of partialHosts)
    coverage.push({
      source: "Fleet transcript activity",
      host,
      through: null,
      state: "partial",
      detail: "Some transcript activity could not be read or had no event time.",
    });
  signal.throwIfAborted();
  return { sessions: [...sessions.values()], spend, coverage };
}
