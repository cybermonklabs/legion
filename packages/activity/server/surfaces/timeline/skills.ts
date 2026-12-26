import { z } from "zod";
import { type SessionSkills, workflowSkillSessionSchema } from "../../../shared/skills";
import { HttpError } from "../../http";
import { iso } from "../../selection";
import { parseSkillLoads, parseSkillOffers } from "../../skill-loads";
import { latestVisibleSessions } from "../../sources/queries";
import {
  isRecoveryReadFailure,
  operatorCause,
  type Params,
  type StoreReader,
  StoreResponseError,
} from "../../sources/store";

const observed = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const upper = "fromUnixTimestamp64Milli({to:Int64}, 'UTC')";
const lower = "fromUnixTimestamp64Milli({from:Int64}, 'UTC')";
const onHost = "host = {host:String}";
const sessionMetadata = latestVisibleSessions(
  ["parent_session", "role", "started_at", "ended_at"],
  `${onHost} AND (session_id = {session:String} OR session_id IN (SELECT session_id FROM links)
    OR (started_at < ${upper} AND (ended_at IS NULL OR ended_at >= ${lower})))`,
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
    toUInt8(ifNull(s.ended_at >= ${lower}, true)) AS in_window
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
  selection: Omit<SkillSelection, "selectedRole">,
  limit: number,
  signal: AbortSignal
) {
  return Array.fromAsync(
    readSkillRows(
      store,
      workflowSkillSessionsQuery,
      { ...selection, limit },
      workflowSkillSessionSchema.parse,
      signal,
      "workflow sessions"
    )
  );
}

async function* readSkillRows<T>(
  store: StoreReader,
  sql: string,
  params: Params,
  decode: (raw: unknown) => T,
  signal: AbortSignal,
  phase: string
) {
  try {
    yield* store(sql, params, decode, signal, 3);
  } catch (error) {
    if (error instanceof StoreResponseError) {
      console.error("Activity skills store read failed", phase, operatorCause(error));
      if (error.clickHouseCode === 159)
        throw new HttpError(
          503,
          "skills_timeout",
          "The transcript store timed out reading skill evidence. Try again or narrow the time window."
        );
    }
    if (isRecoveryReadFailure(error))
      throw new HttpError(
        503,
        "skills_unavailable",
        "The transcript store could not finish reading skill evidence. Try again or narrow the time window."
      );
    throw error;
  }
}

const sessionScope = "host = {host:String} AND session_id IN {sessions:Array(String)}";
function skillEvidenceQuery(beforeWindow: boolean) {
  const timeScope = beforeWindow
    ? `started_at < ${lower}`
    : `started_at >= ${lower} AND started_at < ${upper}`;
  const callScope = `${sessionScope} AND ${timeScope}`;
  const receiptScope = beforeWindow ? "" : `AND (m.ts IS NULL OR m.ts >= ${lower})`;
  // Both periods resolve revisions and result lines with exactly the same rules.
  return `WITH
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
    SELECT session_id, countIf(batch IN (SELECT batch FROM committed)) AS callsObserved,
      toUInt8(countIf(batch NOT IN (SELECT batch FROM committed)) > 0) AS appended
    FROM current_calls ${beforeWindow ? "WHERE batch NOT IN (SELECT batch FROM committed)" : ""}
    GROUP BY session_id
  ),
  candidate_keys AS (
    SELECT session_id, host, call_id FROM transcripts.tool_calls
    PREWHERE ${sessionScope} AND (${timeScope} OR started_at IS NULL)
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
    HAVING ${beforeWindow ? `at < ${lower}` : `at >= ${lower} AND at < ${upper}`}
  ),
  result_lines AS (
    SELECT m.session_id AS session_id, assumeNotNull(m.tool_call_id) AS call_id,
      m.raw_file AS raw_file, m.raw_line AS raw_line,
      argMax((toUnixTimestamp64Milli(m.ts), toNullable(multiIf(
        match(m.text, '(?i)^[[:space:]]*(error:[[:space:]]*(enoent|eacces|no such file|file not found|skill not found)|((file|skill) not found)|<tool_use_error>)')
          OR match(m.text, '(?mi)^[[:space:]]*(/bin/|/usr/bin/)?cat: [^\\r\\n]+: (no such file or directory|permission denied|is a directory)'),
          'file-error',
        match(m.text, '(?i)^[[:space:]]*backgrounded as job '), 'launch',
        match(m.text, '[^[:space:]]'), 'output', NULL)),
        if(startsWith(m.text, 'Note: interpreted as '),
          extractAll(m.text, '(?m)^\\[(Skill file: [^\\r\\n\\]]+|Could not read skill://[^\\r\\n\\]]+?|(?:[^\\r\\n\\]]*/)?[A-Za-z0-9_.-]+/SKILL[.]md)(?:: |(?:#[0-9A-Fa-f]+)?\\][[:blank:]]*$)'), []),
        if(startsWith(m.text, 'Note: interpreted as '),
          extractAll(m.text, '(?m)^\\[Could not read ([A-Za-z0-9_./,:+%~ -]+?): '), []),
        if(startsWith(m.text, 'Note: interpreted as '),
          hex(SHA256(extract(m.text, '(?s)^Note: interpreted as ([0-9]+ paths: .*?)(?:\\r?\\n\\r?\\n|$)'))), '')
      ), m.batch) AS receipt
    FROM transcripts.messages AS m
    LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
    WHERE m.host = {host:String} AND m.session_id IN {sessions:Array(String)}
      AND m.kind = 'tool_result' ${receiptScope}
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
        receipt.2.1, receipt.2.2, receipt.2.3, receipt.2.4, receipt.2.5)) AS candidates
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
  CAST(NULL AS Nullable(String)) AS payload, counts.appended AS appended
FROM call_counts AS counts FULL JOIN read_candidates AS reads ON counts.session_id = reads.session_id
${
  beforeWindow
    ? ""
    : `
UNION ALL
SELECT session_id, toUInt64(0), [], toUInt8(0), toNullable(payload), toUInt8(0)
FROM transcripts.system_prompts AS p FINAL
LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
WHERE p.host = {host:String} AND p.session_id IN {sessions:Array(String)} AND p.ts < ${upper}
  AND p.kind = 'system-prompt' AND p.block_index >= 0 AND position(p.payload, '<skills>') > 0
  AND p.batch IN (SELECT batch FROM committed) AND p.batch >= ifNull(reset_batch, 0)
GROUP BY session_id, payload
`
}
UNION ALL
SELECT session_id, toUInt64(0), [], toUInt8(1), NULL, toUInt8(0)
FROM (
  SELECT session_id FROM transcripts.resets FINAL
    WHERE host = {host:String} AND session_id IN {sessions:Array(String)}
      AND ifNull(scope, '') != 'usage' AND batch NOT IN (SELECT batch FROM committed)
  UNION DISTINCT
  SELECT session_id FROM events.session_invalidations
    WHERE host = {host:String} AND session_id IN {sessions:Array(String)} AND at >= ${observed}
)`;
}

export const skillCallsQuery = skillEvidenceQuery(false);
export const skillPriorCallsQuery = skillEvidenceQuery(true);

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
      z.array(z.string()).optional(),
      z.array(z.string()).optional(),
      z.string().optional(),
    ])
  ),
  changed: z.union([z.literal(0), z.literal(1)]),
  payload: text,
  appended: z.union([z.literal(0), z.literal(1)]).optional(),
});

type SkillSelection = {
  host: string;
  session: string;
  issue: string;
  from: number;
  to: number;
  observedAt: number;
  selectedRole?: string | null;
};

type SkillSections = Pick<SessionSkills, "treeObserved" | "sessions">;

/** Keep each read in the host-qualified session that made it. */
export async function readSessionSkills(
  store: StoreReader,
  selection: SkillSelection,
  signal: AbortSignal,
  period: "window" | "before" = "window"
): Promise<SkillSections> {
  const { selectedRole, ...cut } = selection;
  const tree = await Array.fromAsync(
    readSkillRows(store, skillTreeQuery, cut, treeRow.parse, signal, "session tree")
  );
  const treeObserved = tree.length > 0;
  const root = tree.find((row) => row.sessionId === selection.session);
  if (root && selectedRole) root.workerRole = selectedRole;
  if (!treeObserved)
    tree.push({
      sessionId: selection.session,
      parentSession: null,
      role: null,
      workerRole: selectedRole ?? null,
      depth: null,
      inWindow: 0,
    });
  const groups = new Map<
    string,
    Pick<SkillSections["sessions"][number], "callsObserved" | "reads">
  >();
  const offered = new Map<string, Set<string>>();
  const changed = new Set<string>();
  const appended = new Set<string>();
  const sessions = tree.filter(
    ({ sessionId, inWindow }) => sessionId === selection.session || inWindow
  );
  const params = { ...cut, sessions: sessions.map(({ sessionId }) => sessionId) };
  for await (const group of readSkillRows(
    store,
    period === "before" ? skillPriorCallsQuery : skillCallsQuery,
    params,
    callGroup.parse,
    signal,
    period === "before" ? "earlier calls" : "calls and offers"
  )) {
    if (group.appended) appended.add(group.sessionId);
    if (group.appended && group.callsObserved === 0 && group.candidates.length === 0) continue;
    if (group.changed) {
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
        ([
          id,
          at,
          tool,
          command,
          endedAt,
          is_error,
          exit_code,
          isAsync,
          resultAt,
          resultKind,
          loaded,
          failed,
          listHash,
        ]) =>
          parseSkillLoads({
            tool,
            command,
            ended_at:
              endedAt === null || endedAt >= cut.to || (resultAt !== null && resultAt >= cut.to)
                ? null
                : iso(endedAt),
            is_error,
            exit_code,
            isAsync,
            resultAt,
            resultKind,
            ...(listHash && loaded && failed ? { members: { listHash, loaded, failed } } : {}),
          }).map((read, index) => ({
            ...read,
            id: `${id}:${index}`,
            at: iso(at),
          }))
      );
    if (period === "before") {
      const latest = new Map<string, (typeof reads)[number]>();
      for (const read of reads) {
        if (latest.get(read.name)?.state !== "loaded" || read.state === "loaded") {
          latest.set(read.name, read);
        }
      }
      groups.set(group.sessionId, {
        callsObserved: group.callsObserved,
        reads: [...latest.values()],
      });
      continue;
    }
    groups.set(group.sessionId, { callsObserved: group.callsObserved, reads });
  }
  return {
    treeObserved,
    sessions: sessions.flatMap(({ inWindow: _inWindow, ...row }) => {
      const calls = groups.get(row.sessionId);
      if (changed.has(row.sessionId))
        return [{ ...row, callsObserved: null, reads: [], offered: null }];
      const names = offered.get(row.sessionId);
      return [
        {
          ...row,
          ...(calls ?? { callsObserved: 0, reads: [] }),
          offered: names === undefined ? null : [...names].sort(),
          ...(appended.has(row.sessionId) ? { appended: true } : {}),
        },
      ];
    }),
  };
}
