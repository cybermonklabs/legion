import { z } from "zod";
import { type SessionSkills, workflowSkillSessionSchema } from "../../../shared/skills";
import { iso } from "../../selection";
import { parseSkillLoads, parseSkillOffers } from "../../skill-loads";
import { TranscriptObservationError } from "../../sources";
import { latestVisibleSessions } from "../../sources/queries";
import type { StoreReader } from "../../sources/store";

const observed = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const upper = "fromUnixTimestamp64Milli({to:Int64}, 'UTC')";
const lower = "fromUnixTimestamp64Milli({from:Int64}, 'UTC')";
const onHost = "host = {host:String}";
const sessionMetadata = latestVisibleSessions(
  ["parent_session", "role", "started_at", "ended_at"],
  onHost,
  onHost
);

export const skillTreeQuery = `WITH RECURSIVE links AS (
  SELECT session_id, nullIf(parent_session, '') AS parent_session,
    nullIf(role, '') AS role, nullIf(toString(worker_role), '') AS worker_role,
    toNullable(depth) AS issue_depth
  FROM events.issue_sessions FINAL
  WHERE issue_key = {issue:String} AND host = {host:String} AND is_deleted = 0
    AND version < toUInt64({observedAt:Int64}) * 1000
), on_host AS (
  SELECT s.session_id AS session_id, coalesce(nullIf(s.parent_session, ''), l.parent_session) AS parent_session,
    coalesce(nullIf(s.role, ''), l.role) AS role, l.worker_role AS worker_role,
    l.issue_depth AS issue_depth,
    toUInt8(ifNull(coalesce(s.ended_at, s.started_at) >= ${lower}, false)) AS in_window
  FROM (${sessionMetadata}) AS s
  LEFT JOIN links AS l ON s.session_id = l.session_id
  WHERE s.started_at IS NULL OR s.started_at < ${upper}
), tree AS (
  SELECT session_id, parent_session, role, worker_role, issue_depth, in_window, [session_id] AS trail
  FROM on_host WHERE session_id = {session:String}
  UNION ALL
  SELECT child.session_id, child.parent_session, child.role, child.worker_role, child.issue_depth, child.in_window,
    arrayPushBack(tree.trail, child.session_id)
  FROM on_host AS child INNER JOIN tree ON child.parent_session = tree.session_id
  WHERE NOT has(tree.trail, child.session_id)
)
SELECT session_id AS sessionId, parent_session AS parentSession, role,
  worker_role AS workerRole, issue_depth AS depth, in_window AS inWindow FROM tree
ORDER BY trail`;

const visitSessions = latestVisibleSessions(
  ["started_at", "ended_at"],
  `(empty({host:String}) OR host = {host:String}) AND session_id IN (SELECT session_id FROM visit_roles)`,
  "(empty({host:String}) OR host = {host:String})"
);

/** Resolve visit-only IDs to committed transcripts without scanning workflow visits across issues. */
export const workflowSkillSessionsQuery = `WITH visit_roles AS (
  SELECT sid AS session_id, nullIf(argMax(stage, tuple(started_at, vid)), '') AS role
  FROM events.stage_visits_public
  ARRAY JOIN arrayDistinct(arrayPushBack(sessions, session)) AS sid
  WHERE issue_key = {issue:String} AND NOT startsWith(vid, 'check/') AND sid != ''
    AND (empty({session:String}) OR sid = {session:String})
    AND started_at < ${upper} AND (ended_at IS NULL OR ended_at >= ${lower})
  GROUP BY sid
)
SELECT toString(s.host) AS host, s.session_id AS sessionId, v.role AS role
FROM (${visitSessions}) AS s INNER JOIN visit_roles AS v ON s.session_id = v.session_id
WHERE s.host != '' AND s.started_at < ${upper} AND (s.ended_at IS NULL OR s.ended_at >= ${lower})
  AND (s.host, s.session_id) NOT IN (
    SELECT host, session_id FROM events.issue_sessions FINAL
    WHERE issue_key = {issue:String} AND NOT is_deleted AND version < toUInt64({observedAt:Int64}) * 1000
  )
ORDER BY sessionId, host LIMIT {limit:UInt32}`;

export function readWorkflowSkillSessions(
  store: StoreReader,
  selection: SkillSelection,
  limit: number,
  signal: AbortSignal
) {
  return Array.fromAsync(
    store(
      workflowSkillSessionsQuery,
      { ...selection, limit },
      workflowSkillSessionSchema.parse,
      signal,
      3
    )
  );
}

const sessionScope = "host = {host:String} AND session_id IN {sessions:Array(String)}";
const callWindow = `started_at >= ${lower} AND started_at < ${upper}`;
const callScope = `${sessionScope} AND ${callWindow}`;

/** Select candidate keys before reading arguments and pair them with the latest committed outcome. */
export const skillCallsQuery = `WITH
  loads AS (SELECT batch, loaded_at FROM transcripts.loads FINAL WHERE host = {host:String}),
  committed AS (SELECT batch FROM loads WHERE loaded_at < ${observed}),
  file_resets AS (
    SELECT host, session_id, raw_file, max(batch) AS reset_batch
    FROM transcripts.resets FINAL
    WHERE ${sessionScope} AND scope IS NULL AND batch IN (SELECT batch FROM committed)
    GROUP BY host, session_id, raw_file
  ),
  current_calls AS (
    SELECT session_id, batch FROM transcripts.calls WHERE ${callScope}
  ),
  call_counts AS (
    SELECT session_id, count() AS callsObserved
    FROM current_calls WHERE batch IN (SELECT batch FROM committed) GROUP BY session_id
  ),
  candidate_keys AS (
    SELECT session_id, host, call_id FROM transcripts.tool_calls
    PREWHERE ${sessionScope} AND (${callWindow} OR started_at IS NULL)
      AND tool IN ('read', 'Read', 'Skill', 'bash', 'Bash', 'shell', 'exec_command')
    WHERE tool = 'Skill' OR position(command, 'skill:') > 0 OR position(command, 'SKILL.md') > 0
      OR position(command, concat(char(92), 'u')) > 0
  ),
  read_calls AS (
    SELECT c.session_id AS session_id, c.call_id AS call_id,
      argMax(c.started_at, (c.batch, c.rev)) AS at,
      argMax(c.tool, (c.batch, c.rev)) AS reader,
      argMax(c.command, (c.batch, c.rev)) AS arguments,
      argMax((c.ended_at, c.is_error, c.exit_code, c.is_async, c.raw_file, c.result_line),
        (c.batch, c.rev)) AS outcome
    FROM transcripts.tool_calls AS c
    LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
    WHERE (c.session_id, c.host, c.call_id) IN (SELECT session_id, host, call_id FROM candidate_keys)
      AND c.batch IN (SELECT batch FROM committed) AND c.batch >= ifNull(reset_batch, 0)
    GROUP BY c.session_id, c.call_id
    HAVING at >= ${lower} AND at < ${upper}
  ),
  result_lines AS (
    SELECT m.session_id AS session_id, assumeNotNull(m.tool_call_id) AS call_id,
      m.raw_file AS raw_file, m.raw_line AS raw_line,
      argMax((toUnixTimestamp64Milli(m.ts), toNullable(multiIf(
        match(m.text, '(?i)^[[:space:]]*(error:[[:space:]]*(enoent|eacces|no such file|file not found|skill not found)|((file|skill) not found)|<tool_use_error>)')
          OR match(m.text, '(?mi)^[[:space:]]*(/bin/|/usr/bin/)?cat: [^\\r\\n]+: (no such file or directory|permission denied|is a directory)'),
          'file-error',
        match(m.text, '(?i)^[[:space:]]*backgrounded as job '), 'launch',
        match(m.text, '[^[:space:]]'), 'output', NULL))), m.batch) AS receipt
    FROM transcripts.messages AS m
    LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
    WHERE m.host = {host:String} AND m.session_id IN {sessions:Array(String)}
      AND m.kind = 'tool_result'
      AND (m.session_id, m.host, m.tool_call_id) IN (SELECT session_id, host, call_id FROM candidate_keys)
      AND m.batch IN (SELECT batch FROM committed) AND m.batch >= ifNull(reset_batch, 0)
    GROUP BY m.session_id, m.tool_call_id, m.raw_file, m.raw_line
  ),
  receipts AS (
    SELECT session_id, call_id, raw_file, groupArray((raw_line, receipt)) AS lines
    FROM result_lines GROUP BY session_id, call_id, raw_file
  ),
  read_candidates AS (
    SELECT session_id,
      groupArray((call_id, toUnixTimestamp64Milli(assumeNotNull(at)), reader, arguments,
        toUnixTimestamp64Milli(outcome.1), outcome.2, outcome.3, outcome.4,
        receipt.2.1, receipt.2.2)) AS candidates
    FROM (
      SELECT c.session_id AS session_id, c.call_id AS call_id, c.at AS at,
        c.reader AS reader, c.arguments AS arguments, c.outcome AS outcome,
        arrayFirst(line -> ifNull(line.1 = c.outcome.6, length(r.lines) = 1), r.lines) AS receipt
      FROM read_calls AS c LEFT JOIN receipts AS r
        ON c.session_id = r.session_id AND c.call_id = r.call_id AND c.outcome.5 = r.raw_file
    )
    GROUP BY session_id
  )
SELECT if(empty(counts.session_id), reads.session_id, counts.session_id) AS sessionId,
  greatest(counts.callsObserved, length(reads.candidates)) AS callsObserved,
  reads.candidates AS candidates, toUInt8(0) AS changed,
  CAST(NULL AS Nullable(String)) AS payload
FROM call_counts AS counts FULL JOIN read_candidates AS reads ON counts.session_id = reads.session_id
UNION ALL
SELECT session_id, toUInt64(0), [], toUInt8(0), toNullable(payload)
FROM transcripts.system_prompts AS p FINAL
LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
WHERE p.host = {host:String} AND p.session_id IN {sessions:Array(String)} AND p.ts < ${upper}
  AND p.kind = 'system-prompt' AND p.block_index >= 0 AND position(p.payload, '<skills>') > 0
  AND p.batch IN (SELECT batch FROM committed) AND p.batch >= ifNull(reset_batch, 0)
GROUP BY session_id, payload
UNION ALL
SELECT '', toUInt64(0), [], toUInt8(1), NULL
WHERE (SELECT count() FROM transcripts.load_starts
       WHERE host = {host:String} AND batch NOT IN (SELECT batch FROM loads)) > 0
UNION ALL
SELECT session_id, toUInt64(0), [], toUInt8(1), NULL
FROM (
  SELECT session_id FROM current_calls WHERE batch NOT IN (SELECT batch FROM committed)
  UNION DISTINCT
  SELECT session_id FROM transcripts.resets FINAL
    WHERE host = {host:String} AND session_id IN {sessions:Array(String)}
      AND ifNull(scope, '') != 'usage' AND batch NOT IN (SELECT batch FROM committed)
  UNION DISTINCT
  SELECT session_id FROM events.session_invalidations
    WHERE host = {host:String} AND session_id IN {sessions:Array(String)} AND at >= ${observed}
)`;

const text = z.string().nullable();
const int = z
  .union([
    z.int(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.int());
const treeRow = z.object({
  sessionId: z.string().min(1),
  parentSession: text,
  role: text,
  workerRole: text,
  depth: z.int().nonnegative().nullable(),
  inWindow: z.union([z.literal(0), z.literal(1)]),
});
const callGroup = z.object({
  sessionId: z.string(),
  callsObserved: int,
  candidates: z.array(
    z.tuple([
      z.string(),
      int,
      text,
      text,
      int.nullable(),
      z.boolean().nullable(),
      int.nullable(),
      z.boolean().nullable(),
      int.nullable(),
      z.enum(["output", "file-error", "launch"]).nullable(),
    ])
  ),
  changed: z.union([z.literal(0), z.literal(1)]),
  payload: text,
});

type SkillSelection = {
  host: string;
  session: string;
  issue: string;
  from: number;
  to: number;
  observedAt: number;
};

type SkillSections = Pick<SessionSkills, "treeObserved" | "sessions">;

/** Keep each read in the host-qualified session that made it. */
export async function readSessionSkills(
  store: StoreReader,
  selection: SkillSelection,
  signal: AbortSignal
): Promise<SkillSections> {
  const tree = await Array.fromAsync(store(skillTreeQuery, selection, treeRow.parse, signal, 3));
  const treeObserved = tree.length > 0;
  if (!treeObserved)
    tree.push({
      sessionId: selection.session,
      parentSession: null,
      role: null,
      workerRole: null,
      depth: null,
      inWindow: 0,
    });
  const groups = new Map<
    string,
    Pick<SkillSections["sessions"][number], "callsObserved" | "reads">
  >();
  const offered = new Map<string, Set<string>>();
  const changed = new Set<string>();
  const params = { ...selection, sessions: tree.map(({ sessionId }) => sessionId) };
  for await (const group of store(skillCallsQuery, params, callGroup.parse, signal, 3)) {
    if (group.changed) {
      if (!group.sessionId) throw new TranscriptObservationError();
      changed.add(group.sessionId);
      continue;
    }
    if (group.payload !== null) {
      const names = parseSkillOffers(group.payload);
      if (names === null) continue;
      const prior = offered.get(group.sessionId) ?? new Set<string>();
      for (const name of names) prior.add(name);
      offered.set(group.sessionId, prior);
      continue;
    }
    const reads = group.candidates
      .sort(([id, at], [otherId, otherAt]) => at - otherAt || id.localeCompare(otherId))
      .flatMap(
        ([id, at, tool, command, endedAt, is_error, exit_code, isAsync, resultAt, resultKind]) =>
          parseSkillLoads({
            tool,
            command,
            ended_at: endedAt === null ? null : iso(endedAt),
            is_error,
            exit_code,
            isAsync,
            resultAt,
            resultKind,
          }).map((read, index) => ({
            ...read,
            id: `${id}:${index}`,
            at: iso(at),
          }))
      );
    groups.set(group.sessionId, { callsObserved: group.callsObserved, reads });
  }
  return {
    treeObserved,
    sessions: tree.flatMap(({ inWindow, ...row }) => {
      const calls = groups.get(row.sessionId);
      if (!inWindow && row.sessionId !== selection.session && calls === undefined) return [];
      if (changed.has(row.sessionId))
        return [{ ...row, callsObserved: null, reads: [], offered: null }];
      const names = offered.get(row.sessionId);
      return [
        {
          ...row,
          ...(calls ?? { callsObserved: 0, reads: [] }),
          offered: names === undefined ? null : [...names].sort(),
        },
      ];
    }),
  };
}
