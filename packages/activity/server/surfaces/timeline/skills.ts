import { z } from "zod";
import {
  type SessionSkills,
  type SkillTranscriptSource,
  skillCallTimeUnknownSource,
  workflowSkillSessionSchema,
} from "../../../shared/skills";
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
const sessionScope = `${onHost} AND session_id = {session:String}`;
const committedLoads = `SELECT batch FROM transcripts.loads FINAL WHERE ${onHost} AND loaded_at < ${observed}`;
const transcriptState = `(
  SELECT multiIf(countIf(batch NOT IN (SELECT batch FROM committed)) > 0, 'loading',
    count() > 0, 'present', 'absent')
  FROM transcripts.sessions WHERE ${sessionScope}
)`;
const transcriptChanges = `
  SELECT session_id FROM transcripts.resets FINAL
  WHERE ${sessionScope} AND ifNull(scope, '') != 'usage' AND batch NOT IN (SELECT batch FROM committed)
  UNION DISTINCT
  SELECT session_id FROM events.session_invalidations
  WHERE ${sessionScope} AND at >= ${observed}`;
const childSelection = "empty({child:String}) OR session_id = {child:String}";
const startedBeforeEnd = `(started_at IS NULL OR started_at < ${upper})`;
const childrenOfParent = `parent_session = {session:String} AND ${startedBeforeEnd}`;
const transcriptChildren = latestVisibleSessions(
  ["parent_session", "role", "started_at"],
  `${onHost} AND session_id IN
    (SELECT session_id FROM transcripts.sessions WHERE ${onHost} AND parent_session = {session:String})`,
  onHost
);

function issueLinks(fields: readonly string[], filter: string) {
  const columns = fields.map((field, index) => `link.${index + 1} AS ${field}`);
  return `SELECT host, session_id, ${columns.join(", ")}
  FROM (
    SELECT host, session_id, argMax(tuple(${fields.join(", ")}), version) AS link
    FROM events.issue_sessions
    WHERE issue_key = {issue:String} AND version < toUInt64({observedAt:Int64}) * 1000
      AND (${filter})
    GROUP BY host, session_id
  )`;
}

function subagentPage(children: string, coverage?: { transcript: string; loading: string }) {
  return `WITH ${coverage ? `committed AS (${committedLoads}),` : ""}
  visible_children AS (${children}),
  child_page AS (
    SELECT session_id AS sessionId, role FROM visible_children
    ORDER BY sessionId LIMIT {limit:UInt32} OFFSET {offset:UInt32}
  )
SELECT sessionId, role, CAST(NULL AS Nullable(UInt64)) AS total,
  CAST(NULL AS Nullable(String)) AS transcript, toUInt8(0) AS loading
FROM child_page
UNION ALL
SELECT '', NULL, count(), ${coverage?.transcript ?? "NULL"}, toUInt8(${coverage?.loading ?? "0"})
FROM visible_children`;
}

const issueChildren = issueLinks(
  ["role", "parent_session", "started_at", "is_deleted"],
  `${onHost} AND (${childSelection})`
);
const skillSubagentsQuery = subagentPage(`
  SELECT session_id, nullIf(role, '') AS role
  FROM (${issueChildren})
  WHERE NOT is_deleted AND ${childrenOfParent}`);

const transcriptSubagentsQuery = subagentPage(
  `SELECT session_id, nullIf(role, '') AS role
   FROM (${transcriptChildren}) WHERE ${childrenOfParent} AND (${childSelection})`,
  {
    transcript: `if((SELECT count() FROM (${transcriptChanges})) > 0, 'changed', ${transcriptState})`,
    loading: `(SELECT count() FROM transcripts.sessions
      WHERE ${onHost} AND ${childrenOfParent} AND (${childSelection})
        AND batch NOT IN (SELECT batch FROM committed)
        AND session_id NOT IN (SELECT session_id FROM visible_children)) > 0`,
  }
);

const issueSkillParentQuery = `
SELECT nullIf(parent_session, '') AS parent
FROM (${issueChildren})
WHERE NOT is_deleted AND ${startedBeforeEnd} AND session_id = {child:String}
LIMIT 1`;
const transcriptSkillParentQuery = `
SELECT nullIf(parent_session, '') AS parent
FROM (${latestVisibleSessions(
  ["parent_session", "started_at"],
  `${onHost} AND session_id = {child:String}`,
  onHost
)})
WHERE ${startedBeforeEnd}
LIMIT 1`;
const skillParentRow = z.object({ parent: z.string().nullable() });

export async function readSkillParent(
  store: StoreReader,
  params: Omit<SkillSelection, "selectedRole" | "session"> & { child: string },
  signal: AbortSignal
): Promise<string | null> {
  const [row] = await Array.fromAsync(
    readSkillRows(
      store,
      params.issue ? issueSkillParentQuery : transcriptSkillParentQuery,
      params,
      skillParentRow.parse,
      signal,
      "subagent ancestry"
    )
  );
  return row?.parent ?? null;
}

export async function readSkillSubagents(
  store: StoreReader,
  params: Omit<SkillSelection, "selectedRole"> & { child: string; limit: number; offset: number },
  signal: AbortSignal
) {
  const result = await Array.fromAsync(
    readSkillRows(
      store,
      params.issue ? skillSubagentsQuery : transcriptSubagentsQuery,
      params,
      subagentRow.parse,
      signal,
      "subagent metadata"
    )
  );
  const status = result.find((row) => row.total !== null);
  if (status?.total == null) throw new Error("Missing transcript subagent metadata");
  return {
    rows: result.filter((row) => row.total === null),
    total: status.total,
    transcriptIssue: status.transcript === null ? null : skillTranscriptIssue(status.transcript),
    loading: status.loading === 1,
  };
}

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
    SELECT host, session_id
    FROM (${issueLinks(
      ["is_deleted"],
      "(empty({host:String}) OR host = {host:String}) AND session_id IN (SELECT session_id FROM visit_roles)"
    )})
    WHERE NOT is_deleted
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

type TranscriptIssue = { source: SkillTranscriptSource; detail: string; code: string };

const transcriptIssues = {
  absent: {
    source: "skill transcript absent",
    code: "skill_transcript_absent",
    detail: "The store has no transcript row for this session.",
  },
  loading: {
    source: "skill transcript loading",
    code: "skill_transcript_loading",
    detail: "A transcript batch for this session was not committed before the selected generation.",
  },
  changed: {
    source: "skill transcript changed",
    code: "skill_transcript_changed",
    detail: "This transcript was reset or invalidated after the selected generation.",
  },
  timeUnknown: {
    source: skillCallTimeUnknownSource,
    code: "skill_call_time_unknown",
    detail: "A retained tool call has no recorded start time, so this period's count is unknown.",
  },
} satisfies Record<string, TranscriptIssue>;

function skillTranscriptIssue(state: z.infer<typeof transcriptStateSchema>) {
  return state === "present" ? null : transcriptIssues[state];
}

type SkillPeriod = "all" | "window" | "before";

function callPeriod(field: string, period: SkillPeriod) {
  if (period === "before") return `${field} < ${lower}`;
  return `${period === "window" ? `${field} >= ${lower} AND ` : ""}${field} < ${upper}`;
}

function skillEvidenceQuery(period: SkillPeriod) {
  const beforeWindow = period === "before";
  const timeScope = callPeriod("started_at", period);
  const countScope = callPeriod("at", period === "all" ? "window" : period);
  const receiptScope = period === "window" ? `AND (m.ts IS NULL OR m.ts >= ${lower})` : "";
  return `WITH
  committed AS (${committedLoads}),
  file_resets AS (
    SELECT host, session_id, raw_file, max(batch) AS reset_batch
    FROM transcripts.resets FINAL
    WHERE ${sessionScope} AND scope IS NULL AND batch IN (SELECT batch FROM committed)
    GROUP BY host, session_id, raw_file
  ),
  call_versions AS (
    SELECT c.session_id AS session_id, c.call_id AS call_id,
      argMaxIf(tuple(c.started_at), tuple(c.batch, c.rev), c.batch IN (SELECT batch FROM committed)).1 AS at,
      countIf(c.batch IN (SELECT batch FROM committed)) AS committed_versions,
      countIf(c.batch NOT IN (SELECT batch FROM committed) AND ${callPeriod("c.started_at", period)}) AS pending,
      countIf(c.batch NOT IN (SELECT batch FROM committed) AND c.started_at IS NULL) AS pending_undated
    FROM transcripts.tool_calls AS c
    LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
    WHERE c.host = {host:String} AND c.session_id = {session:String}
      AND c.batch >= ifNull(reset_batch, 0)
    GROUP BY c.session_id, c.call_id
  ),
  call_counts AS (
    SELECT session_id, countIf(${countScope}) AS callsObserved,
      toUInt8(max(pending) > 0) AS appended,
      toUInt8(countIf((committed_versions > 0 AND at IS NULL) OR pending_undated > 0) > 0) AS undated
    FROM call_versions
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
    SELECT session_id, call_id, latest.1 AS at, latest.2 AS reader, latest.3 AS arguments,
      latest.4 AS outcome
    FROM (
      SELECT c.session_id AS session_id, c.call_id AS call_id,
        argMax(tuple(c.started_at, c.tool, c.command,
          tuple(c.ended_at, c.is_error, c.exit_code, c.is_async, c.raw_file, c.result_line)),
          tuple(c.batch, c.rev)) AS latest
      FROM transcripts.tool_calls AS c
      LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
      WHERE (c.session_id, c.host, c.call_id) IN (SELECT session_id, host, call_id FROM candidate_keys)
        AND c.batch IN (SELECT batch FROM committed) AND c.batch >= ifNull(reset_batch, 0)
      GROUP BY c.session_id, c.call_id
    )
    WHERE ${callPeriod("at", period)}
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
  counts.callsObserved AS callsObserved,
  reads.candidates AS candidates, toUInt8(0) AS changed,
  CAST(NULL AS Nullable(String)) AS payload, counts.appended AS appended,
  CAST(NULL AS Nullable(String)) AS transcript, counts.undated AS undated
FROM call_counts AS counts FULL JOIN read_candidates AS reads ON counts.session_id = reads.session_id
${
  beforeWindow
    ? ""
    : `
UNION ALL
SELECT session_id, toUInt64(0), [], toUInt8(0), toNullable(payload), toUInt8(0), NULL,
  toUInt8(countIf(p.ts IS NULL) > 0)
FROM transcripts.system_prompts AS p FINAL
LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
WHERE p.host = {host:String} AND p.session_id = {session:String} AND (p.ts IS NULL OR p.ts < ${upper})
  AND p.kind = 'system-prompt' AND p.block_index >= 0 AND position(p.payload, '<skills>') > 0
  AND p.batch IN (SELECT batch FROM committed) AND p.batch >= ifNull(reset_batch, 0)
GROUP BY session_id, payload
`
}
UNION ALL
SELECT session_id, toUInt64(0), [], toUInt8(1), NULL, toUInt8(0), NULL, toUInt8(0)
FROM (${transcriptChanges})
UNION ALL
SELECT {session:String}, toUInt64(0), [], toUInt8(0), NULL, toUInt8(0), ${transcriptState}, toUInt8(0)`;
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
const flag = z.union([z.literal(0), z.literal(1)]);
const transcriptStateSchema = z.enum(["present", "loading", "absent", "changed"]);
const subagentRow = z.object({
  sessionId: z.string(),
  role: text,
  total: int.nullable(),
  transcript: transcriptStateSchema.nullable(),
  loading: flag,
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
  changed: flag,
  payload: text,
  appended: flag.optional(),
  undated: flag.optional(),
  transcript: transcriptStateSchema.nullable(),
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

type SkillSections = Pick<SessionSkills, "sessions"> & { transcriptIssue?: TranscriptIssue };

/** Keep each read in the host-qualified session that made it. */
export async function readSessionSkills(
  store: StoreReader,
  selection: SkillSelection,
  signal: AbortSignal,
  period: SkillPeriod = "all"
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
  let undatedCall = false;
  let undatedOffer = false;
  let transcript: z.infer<typeof transcriptStateSchema> | null = null;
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
    if (group.transcript) {
      transcript = group.transcript;
      continue;
    }
    if (group.changed) {
      changed = true;
      continue;
    }
    if (group.payload !== null) {
      const names = parseSkillOffers(group.payload);
      if (names === null) continue;
      if (group.undated) {
        undatedOffer = true;
        continue;
      }
      offered ??= new Set<string>();
      for (const name of names) offered.add(name);
      continue;
    }
    if (group.undated) undatedCall = true;
    if (group.appended) {
      appended = true;
      if (group.callsObserved === 0 && group.candidates.length === 0) continue;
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
  if (!transcript) throw new Error("Missing session transcript status");
  const unavailable = skillTranscriptIssue(changed ? "changed" : appended ? "loading" : transcript);
  const transcriptIssue = unavailable ?? (undatedCall ? transcriptIssues.timeUnknown : null);
  return {
    ...(transcriptIssue ? { transcriptIssue } : {}),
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
              callsObserved: transcriptIssue ? null : calls.callsObserved,
              earlierReads: !unavailable || calls.earlierReads?.length ? calls.earlierReads : null,
              offered: !unavailable && !undatedOffer && offered ? [...offered].sort() : null,
              ...(appended ? { appended: true } : {}),
            }),
      },
    ],
  };
}
