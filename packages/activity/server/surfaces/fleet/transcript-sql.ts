import { z } from "zod";
import { argumentKinds } from "./contract";

export const spendBucketMs = 300_000;
export const maxTreeDepth = 64;

const key = z.string().min(1);
const nullableKey = key.nullable();
const flag = z.union([z.boolean(), z.literal(0), z.literal(1)]).transform(Boolean);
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

export const sessionRow = z.strictObject({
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
export const memberRow = z.strictObject({
  ...identity,
  root: key,
  title: z.string().nullable(),
  parentId: nullableKey,
  startedAt: time,
  endedAt: time.nullable(),
  batch: count,
  capped: flag,
  changed: flag,
});
export const firstRow = z.strictObject({
  ...identity,
  firstAt: time.nullable(),
  firstKind: key,
  firstRole: key,
});
export const eventRow = z.strictObject({
  ...identity,
  activityAt: time.nullable(),
  activityKind: nullableKey,
  untimedActivity: count,
});
export const callRow = z.strictObject({
  ...identity,
  at: time,
  tool: key,
  firstAt: time.nullable(),
  repeats: count.nullable(),
  argumentKind: z.enum(argumentKinds),
  fields: count,
});
export const spendRow = z.strictObject({
  ...identity,
  bucket: signed,
  usd: z.number().nonnegative(),
  responses: count,
});
export const importRow = z.strictObject({
  host: key,
  through: time,
  newestRecord: time.nullable(),
});

export type SessionRow = z.infer<typeof sessionRow>;

const upper = "fromUnixTimestamp64Milli({to:Int64})";
const lower = "fromUnixTimestamp64Milli({from:Int64})";
const observed = "fromUnixTimestamp64Milli({observedAt:Int64})";
const committed = `SELECT host, batch, loaded_at FROM transcripts.loads FINAL WHERE loaded_at < ${observed}`;
const isCommitted = "(host, batch) IN (SELECT host, batch FROM committed)";
const files = `files AS (
  SELECT f[1] AS host, f[2] AS session_id, f[3] AS raw_file FROM (SELECT arrayJoin({files:Array(Array(String))}) AS f)
)`;
// An IN list built with arrayMap is not used for index analysis. A subquery set is.
const inFile = (alias: string) =>
  `(${alias}.host, ${alias}.session_id, ${alias}.raw_file) IN (SELECT host, session_id, raw_file FROM files)
    AND (${alias}.host, ${alias}.batch) IN (SELECT host, batch FROM committed)`;
// Rows from before a file's last reset belong to an older copy of the file.
const fileResets = (paths: string) => `resets AS (
  SELECT host, raw_file, max(batch) AS reset_batch FROM transcripts.resets
  WHERE (host, raw_file) IN (${paths}) AND ${isCommitted}
  GROUP BY host, raw_file
)`;
const afterReset = (alias: string) =>
  `LEFT JOIN resets AS x ON ${alias}.host = x.host AND ${alias}.raw_file = x.raw_file`;
const activityKinds =
  "('assistant', 'thinking', 'user', 'tool_call', 'tool_result', 'error', 'compaction')";
// A call is part of the assistant message on its line, so it sorts after that message's rows.
const lastSeq = "toInt64(9223372036854775807)";

// A subagent's row often has no title, but its role can name the agent that ran it.
const title = `coalesce(nullIf(trimBoth(ifNull(title, '')), ''), if(ifNull(role, '') IN ('', 'subagent', 'main'), NULL, role))`;

export const sessionsSql = `-- fleet: sessions
WITH committed AS (${committed})
SELECT toString(host) AS host, session_id AS id, m.1 AS path, toString(m.2) AS format,
  nullIf(m.3, '') AS machine, m.4 AS title, nullIf(m.5, '') AS parentId,
  toUnixTimestamp64Milli(assumeNotNull(m.6)) AS startedAt,
  toUnixTimestamp64Milli(if(m.7 < ${upper}, m.7, NULL)) AS endedAt, m.8 AS batch, m.9 AS lines
FROM (
  SELECT host, session_id,
    argMax(tuple(path, format, machine, ${title}, parent_session, started_at, ended_at, batch, n_lines),
      tuple(batch, n_lines, path)) AS m
  FROM transcripts.sessions WHERE session_id IN {ids:Array(String)} AND ${isCommitted}
  GROUP BY host, session_id
) WHERE m.6 < ${upper}`;

// The walk follows every recorded child with no window bound: a session's newest row can end long
// before its newest records, so its end time does not say whether it was active in the window.
// With {since} set, a member changed when a batch that touched or reset it committed at or after
// {since}; without it, every member did.
const treeCte = `committed AS (${committed}), edges AS (
  SELECT session_id, parent_session AS parent FROM transcripts.sessions
  WHERE notEmpty(ifNull(parent_session, '')) AND started_at < ${upper} AND ${isCommitted}
  GROUP BY session_id, parent_session
), tree AS (
  SELECT seed.1 AS session_id, seed.2 AS root, 0 AS depth
  FROM (SELECT arrayJoin(arrayZip({seeds:Array(String)}, {roots:Array(String)})) AS seed)
  UNION ALL
  SELECT e.session_id, t.root, t.depth + 1 FROM edges AS e INNER JOIN tree AS t ON e.parent = t.session_id
  WHERE t.depth < ${maxTreeDepth}
), placed AS (
  SELECT session_id, any(root) AS root, max(depth) AS depth FROM tree GROUP BY session_id
), fresh AS (
  SELECT host, batch FROM committed
  WHERE {since:Int64} > 0 AND loaded_at >= fromUnixTimestamp64Milli({since:Int64})
), changed AS (
  SELECT toString(host) AS host, session_id FROM events.session_batches
  WHERE session_id IN (SELECT session_id FROM placed) AND (host, batch) IN (SELECT host, batch FROM fresh)
  UNION DISTINCT
  SELECT toString(host) AS host, session_id FROM transcripts.resets
  WHERE session_id IN (SELECT session_id FROM placed) AND (host, batch) IN (SELECT host, batch FROM fresh)
)`;
// A member's batch is the newest that wrote or reset it, so a re-import of its prices alone also
// marks its prepared spend as old.
export const membersSql = `-- fleet: members
WITH RECURSIVE ${treeCte}, latest AS (
  SELECT host, session_id,
    argMax(tuple(${title}, parent_session, started_at, ended_at, batch), tuple(batch, n_lines, path)) AS m
  FROM transcripts.sessions WHERE session_id IN (SELECT session_id FROM placed) AND ${isCommitted}
  GROUP BY host, session_id
), reset AS (
  SELECT host, session_id, max(batch) AS reset_batch FROM transcripts.resets
  WHERE session_id IN (SELECT session_id FROM placed) AND ${isCommitted}
  GROUP BY host, session_id
)
SELECT toString(l.host) AS host, l.session_id AS id, p.root AS root, l.m.1 AS title,
  nullIf(l.m.2, '') AS parentId, toUnixTimestamp64Milli(assumeNotNull(l.m.3)) AS startedAt,
  toUnixTimestamp64Milli(if(l.m.4 < ${upper}, l.m.4, NULL)) AS endedAt,
  greatest(l.m.5, ifNull(x.reset_batch, 0)) AS batch,
  p.depth >= ${maxTreeDepth} AS capped,
  ({since:Int64} = 0 OR (toString(l.host), l.session_id) IN (SELECT host, session_id FROM changed)) AS changed
FROM latest AS l INNER JOIN placed AS p ON p.session_id = l.session_id
LEFT JOIN reset AS x ON x.host = l.host AND x.session_id = l.session_id
WHERE l.m.3 < ${upper}`;

// The first conversation record of every member. A message's response row carries no part kind,
// so on its line it sorts after the message's parts and calls; alone, it is an empty response.
// A first record lies near the top of its file, and reading only the top keeps this read short.
// A member whose first record lies further down has no first event.
const firstLines = 2_000;
export const firstsSql = `-- fleet: firsts
WITH RECURSIVE ${treeCte}, members AS (
  SELECT host, session_id, argMax(path, tuple(batch, n_lines, path)) AS path FROM transcripts.sessions
  WHERE session_id IN (SELECT session_id FROM placed) AND ${isCommitted}
  GROUP BY host, session_id
), ${fileResets("SELECT host, path FROM members")}, records AS (
  SELECT m.host AS host, m.session_id AS session_id, toInt64(m.raw_line) AS raw_line, toInt64(m.seq) AS seq,
    m.ts AS ts, toString(m.kind) AS kind, toString(m.role) AS role
  FROM transcripts.messages AS m ${afterReset("m")}
  WHERE (m.host, m.session_id, m.raw_file) IN (SELECT host, session_id, path FROM members)
    AND (m.host, m.batch) IN (SELECT host, batch FROM committed) AND m.batch >= ifNull(x.reset_batch, 0)
    AND m.kind IN ('user', 'assistant', 'thinking') AND m.raw_line BETWEEN 1 AND ${firstLines}
    AND (m.ts IS NULL OR m.ts < ${upper})
  UNION ALL
  SELECT c.host, c.session_id, toInt64(c.raw_line), ${lastSeq} - 1, c.started_at, 'tool_call', 'tool_call'
  FROM transcripts.tool_calls AS c ${afterReset("c")}
  WHERE (c.host, c.session_id, c.raw_file) IN (SELECT host, session_id, path FROM members)
    AND (c.host, c.batch) IN (SELECT host, batch FROM committed) AND c.batch >= ifNull(x.reset_batch, 0)
    AND c.raw_line BETWEEN 1 AND ${firstLines} AND (c.started_at IS NULL OR c.started_at < ${upper})
  UNION ALL
  SELECT u.host, u.session_id, toInt64(u.raw_line), ${lastSeq}, u.ts, 'assistant', 'assistant'
  FROM transcripts.usage AS u ${afterReset("u")}
  WHERE (u.host, u.session_id, u.raw_file) IN (SELECT host, session_id, path FROM members)
    AND (u.host, u.batch) IN (SELECT host, batch FROM committed) AND u.batch >= ifNull(x.reset_batch, 0)
    AND u.role = 'assistant' AND u.raw_line BETWEEN 1 AND ${firstLines} AND (u.ts IS NULL OR u.ts < ${upper})
)
SELECT toString(host) AS host, session_id AS id, toUnixTimestamp64Milli(first.1) AS firstAt,
  first.2 AS firstKind, first.3 AS firstRole
FROM (
  SELECT host, session_id, argMin(tuple(ts, kind, role), tuple(raw_line, seq, kind)) AS first
  FROM records GROUP BY host, session_id
)`;

// Rows after a file's last reset are its current copy. A response with a provider ID counts once
// per session. A file-scoped ID cannot prove equality across files. With no ID, the record is the unit.
// The members are listed, so one large tree is priced in several bounded reads.
export const spendSql = `-- fleet: spend
WITH committed AS (${committed}), wanted AS (
  SELECT m[1] AS host, m[2] AS session_id FROM (SELECT arrayJoin({members:Array(Array(String))}) AS m)
), members AS (
  SELECT host, session_id, argMax(path, tuple(batch, n_lines, path)) AS path FROM transcripts.sessions
  WHERE session_id IN (SELECT session_id FROM wanted)
    AND (toString(host), session_id) IN (SELECT host, session_id FROM wanted) AND ${isCommitted}
  GROUP BY host, session_id
), ${fileResets("SELECT host, path FROM members")}, priced AS (
  SELECT u.host AS h, u.session_id AS s, u.ts AS ts, u.cost_usd AS cost, u.batch AS b,
    cityHash64(
      if(u.response_id_kind = 'provider' AND notEmpty(u.response_id), u.response_id, ''),
      if(u.response_id_kind = 'provider' AND notEmpty(u.response_id), '', u.raw_file),
      if(u.response_id_kind = 'file' AND notEmpty(u.response_id), u.response_id, ''),
      if(u.response_id_kind IN ('provider', 'file') AND notEmpty(ifNull(u.response_id, '')), 0, u.raw_line)
    ) AS response
  FROM transcripts.usage AS u ${afterReset("u")}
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

export const eventsSql = `-- fleet: events
WITH committed AS (${committed}), ${files}, ${fileResets("SELECT host, raw_file FROM files")}, calls AS (
  SELECT t.host AS host, t.session_id AS session_id, t.call_id AS call_id,
    argMax(tuple(t.started_at, t.ended_at, t.raw_line, t.result_line), (t.rev, t.batch)) AS entry
  FROM transcripts.tool_calls AS t ${afterReset("t")}
  WHERE ${inFile("t")} AND t.batch >= ifNull(x.reset_batch, 0)
  GROUP BY t.host, t.session_id, t.call_id
), events AS (
  SELECT m.host AS host, m.session_id AS session_id, m.ts AS ts, toInt64(m.raw_line) AS raw_line,
    toInt64(m.seq) AS seq, if(m.role = 'compaction', 'compaction', toString(m.kind)) AS kind
  FROM transcripts.messages AS m ${afterReset("m")}
  WHERE ${inFile("m")} AND m.batch >= ifNull(x.reset_batch, 0) AND m.kind != 'file' AND (m.ts IS NULL OR m.ts < ${upper})
  UNION ALL
  SELECT u.host, u.session_id, u.ts, toInt64(u.raw_line), toInt64(u.seq), 'assistant'
  FROM transcripts.usage AS u ${afterReset("u")}
  WHERE ${inFile("u")} AND u.batch >= ifNull(x.reset_batch, 0) AND u.role = 'assistant' AND (u.ts IS NULL OR u.ts < ${upper})
  UNION ALL
  SELECT host, session_id, entry.1, toInt64(ifNull(entry.3, 0)), ${lastSeq}, 'tool_call'
  FROM calls WHERE entry.3 > 0 AND (entry.1 IS NULL OR entry.1 < ${upper})
  UNION ALL
  SELECT host, session_id, entry.2, toInt64(ifNull(entry.4, 0)), toInt64(0), 'tool_result'
  FROM calls WHERE entry.2 < ${upper}
)
SELECT toString(host) AS host, session_id AS id, toUnixTimestamp64Milli(last.1) AS activityAt,
  nullIf(last.2, '') AS activityKind, untimedActivity
FROM (
  SELECT host, session_id,
    argMaxIf(tuple(ts, kind), tuple(ts, raw_line, seq, kind), ts IS NOT NULL AND kind IN ${activityKinds}) AS last,
    countIf(ts IS NULL AND kind IN ${activityKinds}) AS untimedActivity
  FROM events GROUP BY host, session_id
)`;

// Commands are compared by hash so the read holds no command text, only the last call's.
export const callsSql = `-- fleet: calls
WITH committed AS (${committed}), ${files}, ${fileResets("SELECT host, raw_file FROM files")}, calls AS (
  SELECT t.host AS host, t.session_id AS session_id, t.call_id AS call_id,
    argMax(tuple(t.started_at, toString(t.tool), cityHash64(t.command), t.command IS NULL), (t.rev, t.batch)) AS entry
  FROM transcripts.tool_calls AS t ${afterReset("t")}
  WHERE ${inFile("t")} AND t.batch >= ifNull(x.reset_batch, 0)
  GROUP BY t.host, t.session_id, t.call_id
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
  SELECT t.host AS host, t.session_id AS session_id, t.call_id AS call_id,
    argMax(t.command, (t.rev, t.batch)) AS command
  FROM transcripts.tool_calls AS t ${afterReset("t")}
  WHERE ${inFile("t")} AND t.batch >= ifNull(x.reset_batch, 0)
    AND (t.host, t.session_id, t.call_id) IN (SELECT host, session_id, latest.1 FROM last_calls)
  GROUP BY t.host, t.session_id, t.call_id
)
SELECT toString(r.host) AS host, r.session_id AS id, toUnixTimestamp64Milli(assumeNotNull(r.latest.2.1)) AS at,
  coalesce(nullIf(r.latest.2.2, ''), 'Tool call') AS tool,
  if(r.same = 0, NULL, toUnixTimestamp64Milli(r.firstSame)) AS firstAt,
  if(empty(r.latest.2.2) OR r.latest.2.4, NULL, r.same) AS repeats,
  multiIf(d.command IS NULL, 'none', trimBoth(d.command) IN ('', '[]'), 'empty',
    JSONType(ifNull(d.command, '')) = 'Object', 'object', 'text') AS argumentKind,
  length(JSONExtractKeys(ifNull(d.command, ''))) AS fields
FROM repeats AS r LEFT JOIN detail AS d ON d.host = r.host AND d.session_id = r.session_id AND d.call_id = r.latest.1`;

export const importsSql = `-- fleet: imports
WITH committed AS (
  SELECT host, batch FROM transcripts.loads FINAL
  WHERE host IN {hosts:Array(String)} AND loaded_at < ${observed}
), starts AS (
  SELECT host, max(started_at) AS through FROM transcripts.load_starts
  WHERE (host, batch) IN (SELECT host, batch FROM committed) GROUP BY host
), records AS (
  SELECT host, max(ended_at) AS newest FROM transcripts.sessions
  WHERE (host, batch) IN (SELECT host, batch FROM committed) AND ended_at < ${upper} GROUP BY host
)
SELECT toString(s.host) AS host, toUnixTimestamp64Milli(s.through) AS through,
  toUnixTimestamp64Milli(r.newest) AS newestRecord
FROM starts AS s LEFT JOIN records AS r ON r.host = s.host
SETTINGS join_use_nulls = 1`;
