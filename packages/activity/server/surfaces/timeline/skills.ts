import { z } from "zod";
import { type Coverage, replicaStatusUnavailable } from "../../../shared/contract";
import { type SessionSkills, workflowSkillSessionSchema } from "../../../shared/skills";
import { HttpError } from "../../http";
import { iso } from "../../selection";
import { parseSkillLoads, parseSkillOffers } from "../../skill-loads";
import { sessionRowsAtCut } from "../../sources/queries";
import { ReplicaCutError, unavailableReplicaStatus, withReplicaScope } from "../../sources/replica";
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
const transcriptChildren = sessionRowsAtCut(
  ["parent_session", "role", "started_at"],
  `(SELECT host, session_id FROM transcripts.sessions
    WHERE ${onHost} AND (parent_session = {session:String} OR session_id = {child:String})
    UNION DISTINCT SELECT {host:String}, {child:String} WHERE NOT empty({child:String}))`,
  true
);

function childrenList(source: string, marksCut = false) {
  const coverage = marksCut
    ? ", row_state AS state, max(toUInt8(row_state IN ('replaced', 'rowless'))) OVER () AS unproved"
    : "";
  return `SELECT session_id AS sessionId, role, count() OVER () AS total${coverage}
  FROM (${source})
  WHERE empty({child:String}) OR session_id = {child:String}
  ORDER BY sessionId LIMIT {limit:UInt32} OFFSET {offset:UInt32}`;
}

const skillSubagentsQuery = childrenList(`
  SELECT session_id, nullIf(role, '') AS role
  FROM events.issue_sessions FINAL
  WHERE issue_key = {issue:String} AND ${onHost} AND parent_session = {session:String}
    AND NOT is_deleted AND version < toUInt64({observedAt:Int64}) * 1000
    AND (started_at IS NULL OR started_at < ${upper})`);

/** Subagents of an experiment member, using committed parent metadata at the cut. */
export const transcriptSubagentsQuery = childrenList(
  `SELECT session_id, nullIf(role, '') AS role, row_state
  FROM (${transcriptChildren})
  WHERE row_state IN ('replaced', 'rowless') OR (
    parent_session = {session:String} AND (started_at IS NULL OR started_at < ${upper})
  )`,
  true
);

export async function readSkillSubagents(
  store: StoreReader,
  params: Omit<SkillSelection, "selectedRole"> & { child: string; limit: number; offset: number },
  signal: AbortSignal
) {
  const sql = params.issue ? skillSubagentsQuery : transcriptSubagentsQuery;
  const rows = readSkillRows(store, sql, params, subagentRow.parse, signal, "subagent metadata");
  return Array.fromAsync(rows, ({ state, unproved, ...row }) => {
    if (unproved === 1)
      throw new HttpError(
        503,
        "skills_cut_unknown",
        `The store cannot prove a subagent's session row at the cut on ${params.host}.`
      );
    const cutCoverage = skillCutCoverage(state, params.host);
    return { ...row, ...(cutCoverage && { cutCoverage }) };
  });
}

const visitScope =
  "(empty({host:String}) OR host = {host:String}) AND session_id IN (SELECT session_id FROM visit_roles)";
const visitSessions = sessionRowsAtCut(
  ["started_at", "ended_at"],
  `(SELECT host, session_id FROM transcripts.sessions WHERE ${visitScope}
    UNION DISTINCT SELECT host, session_id FROM events.session_batches WHERE ${visitScope})`,
  true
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
SELECT toString(s.host) AS host, s.session_id AS sessionId, v.role AS role, s.row_state AS state
FROM (${visitSessions}) AS s INNER JOIN visit_roles AS v ON s.session_id = v.session_id
WHERE s.host != '' AND (s.row_state IN ('replaced', 'rowless')
    OR (s.started_at < ${upper} AND (s.ended_at IS NULL OR s.ended_at >= ${lower})))
  AND (s.host, s.session_id) NOT IN (
    SELECT host, session_id FROM events.issue_sessions FINAL
    WHERE issue_key = {issue:String} AND NOT is_deleted AND version < toUInt64({observedAt:Int64}) * 1000
  )
ORDER BY toUInt8(state IN ('replaced', 'rowless')) DESC, sessionId, host LIMIT {limit:UInt32}`;

export function readWorkflowSkillSessions(
  store: StoreReader,
  selection: Omit<SkillSelection, "selectedRole">,
  limit: number,
  signal: AbortSignal
) {
  const rows = readSkillRows(
    store,
    workflowSkillSessionsQuery,
    { ...selection, limit },
    workflowRow.parse,
    signal,
    "workflow sessions"
  );
  return Array.fromAsync(rows, ({ state, ...row }) => {
    if (state === "replaced" || state === "rowless")
      throw new HttpError(
        503,
        "skills_cut_unknown",
        `The store cannot prove a workflow session row at the cut on ${row.host}.`
      );
    const cutCoverage = skillCutCoverage(state, row.host);
    return { ...row, ...(cutCoverage && { cutCoverage }) };
  });
}

function skillCutCoverage(state: z.infer<typeof metadataState> | undefined, host: string) {
  if (state === "approximate")
    return {
      state,
      detail: `The session row at the cut was replaced on ${host}. The result uses an older committed row.`,
    };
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

const sessionScope = "host = {host:String} AND session_id = {session:String}";
type SkillPeriod = "all" | "window" | "before";

function skillEvidenceQuery(period: SkillPeriod) {
  const beforeWindow = period === "before";
  const timeScope = beforeWindow
    ? `started_at < ${lower}`
    : `${period === "window" ? `started_at >= ${lower} AND ` : ""}started_at < ${upper}`;
  const callScope = `${sessionScope} AND ${timeScope}`;
  const receiptScope = period === "window" ? `AND (m.ts IS NULL OR m.ts >= ${lower})` : "";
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
    SELECT session_id, batch, started_at FROM transcripts.calls WHERE ${callScope}
  ),
  call_counts AS (
    SELECT session_id, countIf(batch IN (SELECT batch FROM committed)
      ${period === "all" ? `AND started_at >= ${lower}` : ""}) AS callsObserved,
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
    HAVING ${beforeWindow ? `at < ${lower}` : `${period === "window" ? `at >= ${lower} AND ` : ""}at < ${upper}`}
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
    WHERE m.host = {host:String} AND m.session_id = {session:String}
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
  greatest(counts.callsObserved, length(${period === "all" ? `arrayFilter(c -> c.2 >= {from:Int64}, reads.candidates)` : "reads.candidates"})) AS callsObserved,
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
WHERE p.host = {host:String} AND p.session_id = {session:String} AND p.ts < ${upper}
  AND p.kind = 'system-prompt' AND p.block_index >= 0 AND position(p.payload, '<skills>') > 0
  AND p.batch IN (SELECT batch FROM committed) AND p.batch >= ifNull(reset_batch, 0)
GROUP BY session_id, payload
`
}
UNION ALL
SELECT session_id, toUInt64(0), [], toUInt8(1), NULL, toUInt8(0)
FROM (
  SELECT session_id FROM transcripts.resets FINAL
    WHERE host = {host:String} AND session_id = {session:String}
      AND ifNull(scope, '') != 'usage' AND batch NOT IN (SELECT batch FROM committed)
  UNION DISTINCT
  SELECT session_id FROM events.session_invalidations
    WHERE host = {host:String} AND session_id = {session:String} AND at >= ${observed}
)`;
}

export const skillCallsQuery = skillEvidenceQuery("window");
export const skillPriorCallsQuery = skillEvidenceQuery("before");
export const skillHistoryCallsQuery = skillEvidenceQuery("all");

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
const metadataState = z.enum(["exact", "approximate", "replaced", "rowless"]);
const subagentRow = z.object({
  sessionId: z.string().min(1),
  role: text,
  total: int,
  state: metadataState.optional(),
  unproved: z.union([z.literal(0), z.literal(1)]).optional(),
});
const workflowRow = workflowSkillSessionSchema.extend({ state: metadataState.optional() });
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

type SkillSections = Pick<SessionSkills, "sessions"> & { replicaCoverage?: Coverage[] };

/** Keep each read in the host-qualified session that made it. */
export async function readSessionSkills(
  store: StoreReader,
  selection: SkillSelection,
  signal: AbortSignal,
  period: SkillPeriod = "all"
): Promise<SkillSections> {
  if (period === "before" || !store.proveReplica)
    return readSkillEvidence(store, selection, signal, period);
  try {
    return await withReplicaScope(async () => {
      await store.proveReplica?.(signal);
      const result = await readSkillEvidence(store, selection, signal, period);
      await store.proveReplica?.(signal);
      const replicaCoverage: Coverage[] = unavailableReplicaStatus().map((source) => ({
        source,
        host: null,
        through: null,
        state: "unknown",
        detail: replicaStatusUnavailable,
      }));
      return replicaCoverage.length === 0 ? result : { ...result, replicaCoverage };
    }, "skillOffers")();
  } catch (error) {
    if (error instanceof ReplicaCutError)
      throw new HttpError(
        503,
        "skills_replica_held",
        `The skill evidence read is held. The replica check reported ${error.reason}.`
      );
    throw error;
  }
}

async function readSkillEvidence(
  store: StoreReader,
  selection: SkillSelection,
  signal: AbortSignal,
  period: SkillPeriod
): Promise<SkillSections> {
  const { selectedRole, ...cut } = selection;
  let calls: Pick<SkillSections["sessions"][number], "callsObserved" | "reads" | "earlierReads"> = {
    callsObserved: 0,
    earlierReads: period === "all" ? [] : null,
    reads: [],
  };
  let offered: Set<string> | null = null;
  let changed = false;
  let appended = false;
  for await (const group of readSkillRows(
    store,
    period === "all"
      ? skillHistoryCallsQuery
      : period === "before"
        ? skillPriorCallsQuery
        : skillCallsQuery,
    cut,
    callGroup.parse,
    signal,
    period === "before" ? "earlier calls" : "calls and offers"
  )) {
    if (group.sessionId !== cut.session) throw new Error("Unexpected session in skill evidence");
    if (group.appended) appended = true;
    if (group.appended && group.callsObserved === 0 && group.candidates.length === 0) continue;
    if (group.changed) {
      changed = true;
      continue;
    }
    if (group.payload !== null) {
      const names = parseSkillOffers(group.payload);
      if (names === null) continue;
      offered ??= new Set<string>();
      for (const name of names) offered.add(name);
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
    const earlier = new Map<string, (typeof reads)[number]>();
    const within: typeof reads = [];
    const start = iso(cut.from);
    for (const read of reads) {
      if (read.at >= start) {
        within.push(read);
      } else if (earlier.get(read.name)?.state !== "loaded" || read.state === "loaded") {
        earlier.set(read.name, read);
      }
    }
    calls = {
      callsObserved: group.callsObserved,
      reads: period === "before" ? [...earlier.values()] : within,
      earlierReads: period === "all" ? [...earlier.values()] : null,
    };
  }
  return {
    sessions: [
      {
        sessionId: cut.session,
        parentSession: null,
        role: null,
        workerRole: selectedRole ?? null,
        depth: null,
        ...(changed
          ? { callsObserved: null, reads: [], earlierReads: null, offered: null }
          : {
              ...calls,
              offered: offered ? [...offered].sort() : null,
              ...(appended ? { appended: true } : {}),
            }),
      },
    ],
  };
}
