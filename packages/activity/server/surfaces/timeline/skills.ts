import { z } from "zod";
import type { Coverage } from "../../../shared/contract";
import {
  type SessionSkills,
  type SkillTranscriptSource,
  skillCallTimeUnknownSource,
  skillTranscriptReplacedSource,
  workflowSkillSessionSchema,
} from "../../../shared/skills";
import { HttpError } from "../../http";
import { iso } from "../../selection";
import { parseSkillLoads, parseSkillOffers } from "../../skill-loads";
import { ReplicaCutError, replicaStatusCoverage, withReplicaScope } from "../../sources/replica";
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
const committedHostLoads = (filter: string) =>
  `SELECT host, batch FROM transcripts.loads FINAL WHERE ${filter} AND loaded_at < ${observed}`;
const committedHostBatch = "(host, batch) IN (SELECT host, batch FROM committed)";
const lateReset = `ifNull(scope, '') != 'usage' AND NOT (${committedHostBatch})`;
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

function sessionRowsAtCut(fields: readonly string[], keys: string) {
  const values = fields.map((field, index) => `retained.${index + 1} AS ${field}`);
  return `SELECT host, session_id, kept, named, newer, replaced, ${values.join(", ")}
  FROM (
    SELECT if(empty(r.session_id), n.host, r.host) AS host,
      if(empty(r.session_id), n.session_id, r.session_id) AS session_id,
      r.kept AS kept, n.named AS named, r.newer AS newer, r.retained AS retained,
      (r.newer > 0 AND (r.kept IS NOT NULL OR n.named IS NOT NULL)
        AND ifNull(r.kept != n.named, 1))
        OR (n.resets > 0 AND n.named IS NOT NULL AND ifNull(r.kept != n.named, 1)) AS replaced
    FROM (
      SELECT host, session_id, maxOrNullIf(batch, ${committedHostBatch}) AS kept,
        countIf(NOT (${committedHostBatch})) AS newer,
        argMaxIf(tuple(${fields.join(", ")}), batch, ${committedHostBatch}) AS retained
      FROM transcripts.sessions WHERE ${keys}
      GROUP BY host, session_id
    ) AS r
    FULL OUTER JOIN (
      SELECT host, session_id, maxOrNullIf(batch, marker = 0) AS named,
        countIf(marker = 1) AS resets
      FROM (
        SELECT host, session_id, batch, 0 AS marker
        FROM events.session_batches WHERE ${keys} AND ${committedHostBatch}
        UNION ALL
        SELECT host, session_id, batch, 1 AS marker
        FROM transcripts.resets FINAL WHERE ${keys} AND ${lateReset}
      )
      GROUP BY host, session_id
    ) AS n ON r.host = n.host AND r.session_id = n.session_id
  )`;
}

const issueVersionAtCut = "version < toUInt64({observedAt:Int64}) * 1000";

function issueLinks(fields: readonly string[], filter: string) {
  const columns = fields.map((field, index) => `link.${index + 1} AS ${field}`);
  return `SELECT host, session_id, ${columns.join(", ")}, kept, replaced
  FROM (
    SELECT host, session_id, argMaxIf(tuple(${fields.join(", ")}), version, ${issueVersionAtCut}) AS link,
      countIf(${issueVersionAtCut}) > 0 AS kept, countIf(NOT (${issueVersionAtCut})) > 0 AS replaced
    FROM events.issue_sessions
    WHERE issue_key = {issue:String} AND (${filter})
    GROUP BY host, session_id
  )`;
}

/**
 * Build a child page and its status row from one read of `child_evidence`.
 * ClickHouse expands a `WITH` subquery again at each reference, so the page, its total and every
 * status flag come from one aggregate over the evidence, not from one subquery each.
 */
function subagentPage(
  evidence: string,
  displaced: string,
  status: { facts?: string; transcript?: string; loading?: string } = {}
) {
  const { facts = "", transcript = "NULL", loading = "0" } = status;
  return `WITH ${evidence},
  ranked_children AS (
    SELECT *, if(visible, row_number() OVER (PARTITION BY visible ORDER BY session_id), 0) AS position
    FROM (
      SELECT *,
        ifNull(verified AND NOT is_deleted AND ${childrenOfParent} AND (${childSelection}), 0) AS visible
      FROM child_evidence
    )
  ),
  child_summary AS (
    SELECT arrayFilter(
        child -> child.1 > {offset:UInt32} AND child.1 <= {offset:UInt32} + {limit:UInt32},
        groupArray(tuple(position, session_id, nullIf(role, '')))
      ) AS page,
      countIf(visible) AS visible_total,
      countIf(replaced AND (${displaced})) > 0 AS any_replaced,
      countIf(session_id = {child:String} AND verified
        AND (is_deleted OR NOT ifNull(${childrenOfParent}, 0))) > 0 AS contradicted${facts}
    FROM ranked_children
  )
SELECT entry.2 AS sessionId, entry.3 AS role, entry.4 AS total, entry.5 AS transcript,
  entry.6 AS loading, entry.7 AS replaced, entry.8 AS contradicts
FROM (
  SELECT arrayJoin(arrayPushBack(
      arrayMap(child -> tuple(child.1, child.2, child.3, CAST(NULL AS Nullable(UInt64)),
        CAST(NULL AS Nullable(String)), toUInt8(0), toUInt8(0), toUInt8(0)), page),
      tuple(toUInt64(0), '', CAST(NULL AS Nullable(String)), CAST(visible_total AS Nullable(UInt64)),
        CAST(${transcript} AS Nullable(String)), toUInt8(${loading}), toUInt8(any_replaced),
        toUInt8(contradicted))
    )) AS entry
  FROM child_summary
)
ORDER BY entry.1`;
}

const childFields = ["role", "parent_session", "started_at", "is_deleted"];
const skillSubagentsQuery = subagentPage(
  `child_evidence AS (
    SELECT *, kept AND NOT replaced AS verified FROM (${issueLinks(childFields, onHost)})
  )`,
  "1"
);

export function transcriptChildEvidence(fields: readonly string[]) {
  return `committed AS (${committedHostLoads(onHost)}),
  session_candidates AS (
    SELECT host, session_id FROM transcripts.sessions
    WHERE ${onHost} AND (
      session_id IN ({session:String}, {child:String}) OR parent_session = {session:String}
      OR NOT (${committedHostBatch})
    )
    UNION DISTINCT
    SELECT host, session_id FROM transcripts.resets FINAL WHERE ${onHost} AND ${lateReset}
  ),
  child_evidence AS (
    SELECT *, kept IS NOT NULL AND NOT replaced AS verified, 0 AS is_deleted
    FROM (${sessionRowsAtCut(
      fields,
      `${onHost} AND (host, session_id) IN (SELECT host, session_id FROM session_candidates)`
    )})
  )`;
}

export const transcriptChildrenLoading = `(SELECT count() FROM transcripts.sessions
    WHERE ${onHost} AND ${childrenOfParent} AND (${childSelection})
      AND NOT (${committedHostBatch})
      AND session_id NOT IN (
        SELECT session_id FROM child_evidence WHERE kept IS NOT NULL OR named IS NOT NULL
      )) > 0`;

export const transcriptSubagentsQuery = subagentPage(
  transcriptChildEvidence(["role", "parent_session", "started_at"]),
  "session_id != {session:String}",
  {
    facts: `,
      countIf(session_id = {session:String} AND verified) > 0 AS session_verified,
      countIf(session_id = {session:String} AND newer > 0) > 0 AS session_pending,
      groupArray(if(kept IS NOT NULL OR named IS NOT NULL, session_id, NULL)) AS evidenced`,
    transcript: `multiIf((SELECT count() FROM (${transcriptChanges})) > 0, 'changed',
      session_verified, 'present', session_pending, 'loading', 'absent')`,
    // A child row in an open batch whose session has no committed row or name is still loading.
    // arrayExcept builds one hash set of `evidenced`. A lambda that calls has(evidenced, id) copies
    // the array for each open row, so its memory grows with the product of the two counts; hasAll
    // compares every pair, so its time does.
    loading: `NOT empty(arrayExcept((
      SELECT groupArray(session_id) FROM transcripts.sessions
      WHERE ${onHost} AND ${childrenOfParent} AND (${childSelection})
        AND NOT (${committedHostBatch})
    ), evidenced))`,
  }
);

const issueSkillParentQuery = `
SELECT nullIf(parent_session, '') AS parent
FROM (${issueLinks(childFields, `${onHost} AND session_id = {child:String}`)})
WHERE kept AND NOT replaced AND NOT is_deleted AND ${startedBeforeEnd}
LIMIT 1`;
const transcriptSkillParentQuery = `WITH committed AS (${committedHostLoads(onHost)})
SELECT nullIf(parent_session, '') AS parent
FROM (${sessionRowsAtCut(
  ["parent_session", "started_at"],
  `${onHost} AND session_id = {child:String}`
)})
WHERE kept IS NOT NULL AND NOT replaced AND ${startedBeforeEnd}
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
    replaced: status.replaced === 1,
    contradicts: status.contradicts === 1,
  };
}

const visitHostFilter = "(empty({host:String}) OR host = {host:String})";
const visitKeys = `${visitHostFilter} AND session_id IN (SELECT session_id FROM visit_roles)`;
const visitEvidence = `committed AS (${committedHostLoads(visitHostFilter)}),
visit_roles AS (
  SELECT sid AS session_id, nullIf(argMax(stage, tuple(started_at, vid)), '') AS role
  FROM events.stage_visits_public
  ARRAY JOIN arrayDistinct(arrayPushBack(sessions, session)) AS sid
  WHERE issue_key = {issue:String} AND NOT startsWith(vid, 'check/') AND sid != ''
    AND (empty({session:String}) OR sid = {session:String})
    AND started_at < ${upper} AND (ended_at IS NULL OR ended_at >= ${lower})
  GROUP BY sid
)`;

const workflowSkillHostsQuery = `WITH ${visitEvidence}
SELECT toString(host) AS host, toUInt8(max(touched)) AS touched
FROM (
  SELECT host, 1 AS touched FROM events.session_batches
  WHERE ${visitKeys} AND ${committedHostBatch}
  UNION ALL
  SELECT host, 0 AS touched FROM transcripts.sessions
  WHERE ${visitKeys} AND ${committedHostBatch}
)
WHERE host != ''
GROUP BY host ORDER BY host`;

/** Read the hosts proved by committed evidence for the issue's authorized visits. */
export function readWorkflowSkillHosts(
  store: StoreReader,
  selection: Omit<SkillSelection, "selectedRole">,
  signal: AbortSignal
) {
  return Array.fromAsync(
    readSkillRows(
      store,
      workflowSkillHostsQuery,
      selection,
      workflowHostRow.parse,
      signal,
      "workflow hosts"
    )
  );
}

/** Resolve visit-only IDs to committed transcripts without scanning workflow visits across issues. */
export const workflowSkillSessionsQuery = `WITH ${visitEvidence},
  visit_issue_links AS (
    SELECT host, session_id, kept AND NOT replaced AND NOT is_deleted AS mapped,
      replaced
    FROM (${issueLinks(["is_deleted"], visitKeys)})
  ),
  unmapped_visits AS (
    SELECT s.host AS host, v.session_id AS sessionId, v.role AS role,
      (s.ended_at IS NULL OR s.ended_at >= ${lower}) AS not_ended_before_window,
      (isNull(s.kept) OR empty(ifNull(s.host, ''))
        OR (isNull(s.started_at) AND not_ended_before_window)) AS transcript_unproved,
      (s.kept IS NOT NULL AND s.started_at < ${upper} AND not_ended_before_window) AS in_window,
      ifNull(s.replaced, 0) AS transcript_replaced, ifNull(m.replaced, 0) AS issue_link_replaced
    FROM visit_roles AS v
    LEFT JOIN (${sessionRowsAtCut(["started_at", "ended_at"], visitKeys)}) AS s
      ON s.session_id = v.session_id
    LEFT JOIN visit_issue_links AS m ON s.host = m.host AND v.session_id = m.session_id
    WHERE NOT ifNull(m.mapped, 0)
  ),
  confirmed_visits AS (
    SELECT toString(host) AS host, sessionId, role FROM unmapped_visits
    WHERE in_window AND NOT transcript_unproved AND NOT transcript_replaced AND NOT issue_link_replaced
    ORDER BY sessionId, host LIMIT {limit:UInt32}
  )
SELECT host, sessionId, role, toUInt8(0) AS replaced, toUInt8(0) AS transcriptUnproved
FROM confirmed_visits
UNION ALL
SELECT '', '', NULL,
  toUInt8(countIf(transcript_replaced OR (in_window AND issue_link_replaced)) > 0),
  toUInt8(countIf(transcript_unproved AND NOT transcript_replaced) > 0)
FROM unmapped_visits`;

export async function readWorkflowSkillSessions(
  store: StoreReader,
  selection: Omit<SkillSelection, "selectedRole">,
  limit: number,
  signal: AbortSignal
) {
  const result = await Array.fromAsync(
    readSkillRows(
      store,
      workflowSkillSessionsQuery,
      { ...selection, limit },
      workflowResultRow.parse,
      signal,
      "workflow sessions"
    )
  );
  return {
    rows: result
      .filter(({ host }) => host !== "")
      .map(({ host, sessionId, role }) => ({
        host,
        sessionId,
        role,
      })),
    replaced: result.some(({ replaced }) => replaced === 1),
    transcriptUnproved: result.some(({ transcriptUnproved }) => transcriptUnproved === 1),
  };
}

const skillHostLoadsQuery = `SELECT toString(s.host) AS host, count() AS starts,
  toString(max(s.batch)) AS latest, toUInt8(countIf((s.host, s.batch) NOT IN (
    SELECT host, batch FROM transcripts.loads WHERE host IN {hosts:Array(String)}
  )) > 0) AS open
FROM transcripts.load_starts AS s
WHERE s.host IN {hosts:Array(String)}
GROUP BY s.host ORDER BY s.host`;

/** Read the start frontier and open batches visible on the selected hosts. */
export async function readSkillHostLoads(
  store: StoreReader,
  hosts: readonly string[],
  observedAt: number,
  signal: AbortSignal
) {
  const rows = await Array.fromAsync(
    readSkillRows(
      store,
      skillHostLoadsQuery,
      { hosts, observedAt },
      skillHostLoadRow.parse,
      signal,
      "host loads"
    )
  );
  return new Map(rows.map((row) => [row.host, row]));
}

/** Return whether one host had an open or overlapping load during the read. */
export function skillHostLoadOverlaps(host: string, before: SkillHostLoads, after: SkillHostLoads) {
  const first = before.get(host);
  const last = after.get(host);
  return (
    first?.open === 1 ||
    last?.open === 1 ||
    first?.starts !== last?.starts ||
    first?.latest !== last?.latest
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
  replaced: {
    source: skillTranscriptReplacedSource,
    code: "skill_transcript_replaced",
    detail: "Later records may have replaced committed tool calls for this period.",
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

function callPartitions(period: SkillPeriod) {
  const partition = "toYYYYMM(ifNull(c.started_at, toDateTime64(0, 3, 'UTC')))";
  const end = period === "before" ? "{from:Int64}" : "{to:Int64}";
  const from = period === "window" ? `${partition} >= toYYYYMM(${lower}) AND ` : "";
  return `(${partition} = 197001 OR (${from}${partition} <=
    toYYYYMM(fromUnixTimestamp64Milli(${end} - 1, 'UTC'))))`;
}

const offerVersions = `
  offer_versions AS (
    SELECT argMaxIf(tuple(p.ts, p.kind, p.payload, p.batch), p.batch,
      p.batch IN (SELECT batch FROM committed)) AS retained,
      countIf(p.batch IN (SELECT batch FROM committed)) AS kept,
      countIf(p.batch NOT IN (SELECT batch FROM committed)) AS newer
    FROM transcripts.system_prompts AS p
    LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
    WHERE p.host = {host:String} AND p.session_id = {session:String}
      AND p.block_index >= 0 AND p.batch >= ifNull(reset_batch, 0)
    GROUP BY p.entry_id, p.block_index
  ),
`;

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
  ${beforeWindow ? "" : offerVersions}session_touch AS (
    SELECT maxOrNull(batch) AS latest_batch
    FROM events.session_batches WHERE ${sessionScope} AND batch IN (SELECT batch FROM committed)
  ),
  call_versions AS (
    SELECT session_id, call_id, retained.1 AS at, committed_versions, pending, pending_undated,
      newer > 0 AND (committed_versions = 0
        OR ifNull(retained.2 != (SELECT latest_batch FROM session_touch), 1))
        AS unproved,
      later_in_partition > 0 AS overlaps_partition
    FROM (
      SELECT c.session_id AS session_id, c.call_id AS call_id,
        argMaxIf(tuple(c.started_at, c.batch), tuple(c.rev, c.batch),
          c.batch IN (SELECT batch FROM committed)) AS retained,
        countIf(c.batch IN (SELECT batch FROM committed)) AS committed_versions,
        countIf(c.batch NOT IN (SELECT batch FROM committed)) AS newer,
        countIf(c.batch NOT IN (SELECT batch FROM committed) AND ${callPartitions(period)}) AS later_in_partition,
        countIf(c.batch NOT IN (SELECT batch FROM committed) AND ${callPeriod("c.started_at", period)}) AS pending,
        countIf(c.batch NOT IN (SELECT batch FROM committed) AND c.started_at IS NULL) AS pending_undated
      FROM transcripts.tool_calls AS c
      LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
      WHERE c.host = {host:String} AND c.session_id = {session:String}
        AND c.batch >= ifNull(reset_batch, 0)
      GROUP BY c.session_id, c.call_id
    )
  ),
  call_counts AS (
    SELECT session_id, countIf(NOT unproved AND ${countScope}) AS callsObserved,
      toUInt8(max(pending) > 0) AS appended,
      toUInt8(countIf(NOT unproved AND ((committed_versions > 0 AND at IS NULL) OR pending_undated > 0)) > 0) AS undated,
      toUInt8(countIf(unproved AND (overlaps_partition OR
        (committed_versions > 0 AND (at IS NULL OR ${callPeriod("at", period)})))) > 0) AS replaced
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
          tuple(c.rev, c.batch)) AS latest
      FROM transcripts.tool_calls AS c
      LEFT ANY JOIN file_resets USING (host, session_id, raw_file)
      WHERE (c.session_id, c.host, c.call_id) IN (SELECT session_id, host, call_id FROM candidate_keys)
        AND c.batch IN (SELECT batch FROM committed) AND c.batch >= ifNull(reset_batch, 0)
        AND c.call_id NOT IN (SELECT call_id FROM call_versions WHERE unproved)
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
        m.text_chars != lengthUTF8(m.text) OR m.text_source = 'preview'
          OR match(m.text, '(?m)^\\[(?:Showing |More lines in file \\(|File not scanned to EOF|Line [0-9]+ is [^\\r\\n]*(?:exceeds |could not fit ))[^\\r\\n]*\\]\\r?$')
          OR match(m.text, '(?m)^\\[(?:…[0-9]+(?:B elided…|ln elided(?:…|; [^\\r\\n]+))|raw output: artifact://[0-9]+)\\]\\r?$')
          OR match(m.text, '(?m)^\\[(?:[^\\r\\n]*\\. )?(?:Some lines truncated to -?[0-9]+(?:\\.[0-9]+)?(?:e[+-][0-9]+)? (?:chars|bytes)|Full output was not saved completely \\(artifact |[0-9]+ (?:matches|results) limit reached)[^\\r\\n]*\\]\\r?$')
          OR match(m.text, '(?m)^Output incomplete: the command finished before its timeout, but delivery of its output stalled after the timeout and the rest was dropped\\r?$')
          OR match(m.text, '\\[(?:shaken ~[0-9]+ tokens(?: \\\\x{2014} recover: artifact://[0-9]+ \\(region [0-9]+\\))?|shaken tool result)\\]')
          OR match(m.text, '(?mi)^\\[pruned\\\\b[^\\r\\n\\]]*\\]\\r?$')
          OR match(m.text, '(?m)^\\[(?:Output truncated(?: - [0-9]+ tokens)?|Superseded by a newer read of this file|Uneventful result elided|Stale result elided - [0-9]+ tokens)\\]\\r?$')
          OR match(m.text, '(?i)\\[redacted(?:[: ][^\\r\\n\\]]*)?\\]')
          OR match(m.text, '(?m)^[[:blank:]]*(?:[0-9]+:[[:blank:]]*)?(?:…|\\.{3})[[:blank:]]*(?:\\r?$|[0-9]+ (?:lines?|chars?)\\\\b)'),
          'truncated',
        match(m.text, '[^[:space:]]') AND match(m.text, '^(?:\\[Skill file: [^\\r\\n\\]]+\\](?:\\r?\\n|$))?[[:space:]]*(?:Line [0-9]+ is beyond end of file \\(0 lines total\\)\\. The file is empty\\.[[:space:]]*)?$'), 'empty-read',
        match(m.text, '^\\(empty directory\\)[[:space:]]*$|^\\.\\r?\\n  - '), 'directory-read',
        match(m.text, '[^[:space:]]'), 'output', NULL)),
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
        receipt.2.1, receipt.2.2, receipt.2.3)) AS candidates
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
  CAST(NULL AS Nullable(String)) AS transcript, counts.undated AS undated,
  counts.replaced AS replaced, toUInt8(0) AS offerReplaced
FROM call_counts AS counts FULL JOIN read_candidates AS reads ON counts.session_id = reads.session_id
${
  beforeWindow
    ? ""
    : `

UNION ALL
SELECT {session:String}, toUInt64(0), [], toUInt8(0), toNullable(retained.3), toUInt8(0), NULL,
  toUInt8(retained.1 IS NULL), toUInt8(0), toUInt8(0)
FROM offer_versions
WHERE kept > 0 AND (retained.1 IS NULL OR retained.1 < ${upper})
  AND retained.2 = 'system-prompt' AND position(retained.3, '<skills>') > 0
  AND (newer = 0 OR retained.4 = (SELECT max(batch) FROM committed))
UNION ALL
SELECT {session:String}, toUInt64(0), [], toUInt8(0), NULL, toUInt8(0), NULL,
  toUInt8(0), toUInt8(0), toUInt8(1)
WHERE (SELECT count() FROM offer_versions WHERE newer > 0
  AND (kept = 0 OR retained.4 != (SELECT max(batch) FROM committed))) > 0
`
}

UNION ALL
SELECT session_id, toUInt64(0), [], toUInt8(1), NULL, toUInt8(0), NULL, toUInt8(0), toUInt8(0), toUInt8(0)
FROM (${transcriptChanges})
UNION ALL
SELECT {session:String}, toUInt64(0), [], toUInt8(0), NULL, toUInt8(0), ${transcriptState},
  toUInt8(0), toUInt8(0), toUInt8(0)`;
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
const skillHostLoadRow = z.object({
  host: z.string().min(1),
  starts: int,
  latest: z.string(),
  open: flag,
});
type SkillHostLoads = ReadonlyMap<string, z.infer<typeof skillHostLoadRow>>;
const workflowHostRow = z.object({ host: z.string().min(1), touched: flag });
const workflowResultRow = z.union([
  workflowSkillSessionSchema.extend({ replaced: z.literal(0), transcriptUnproved: z.literal(0) }),
  z.strictObject({
    host: z.literal(""),
    sessionId: z.literal(""),
    role: z.null(),
    replaced: flag,
    transcriptUnproved: flag,
  }),
]);
const transcriptStateSchema = z.enum(["present", "loading", "absent", "changed"]);
const subagentRow = z.object({
  sessionId: z.string(),
  role: text,
  total: int.nullable(),
  transcript: transcriptStateSchema.nullable(),
  loading: flag,
  replaced: flag.optional(),
  contradicts: flag.optional(),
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
      z
        .enum(["output", "file-error", "launch", "truncated", "empty-read", "directory-read"])
        .nullable(),
      z.string().optional(),
    ])
  ),
  changed: flag,
  payload: text,
  appended: flag.optional(),
  undated: flag.optional(),
  replaced: flag.optional(),
  offerReplaced: flag.optional(),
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

type SkillSections = Pick<SessionSkills, "sessions"> & {
  transcriptIssue?: TranscriptIssue;
  offerIssue?: string;
};

export async function withSkillReplica<T>(
  store: StoreReader,
  signal: AbortSignal,
  coverage: Coverage[],
  includeOffers: boolean,
  read: () => Promise<T>
): Promise<T> {
  const prove = store.proveReplica;
  if (!prove) return read();
  try {
    return await withReplicaScope(
      async () => {
        await prove(signal);
        const result = await read().catch(async (error: unknown) => {
          if (
            error instanceof HttpError &&
            (error.status === 404 || (error.status === 409 && error.code !== "stale_generation"))
          )
            await prove(signal);
          throw error;
        });
        await prove(signal);
        coverage.push(...replicaStatusCoverage());
        return result;
      },
      includeOffers ? "skillOffers" : "skillReads"
    )();
  } catch (error) {
    if (error instanceof ReplicaCutError)
      throw new HttpError(
        503,
        "skills_replica_held",
        `The skill evidence read is held. The replica check reported ${error.reason}.`,
        error.retryable ? 2 : undefined
      );
    throw error;
  }
}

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
  let replaced = false;
  let offerReplaced = false;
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
    if (group.offerReplaced) {
      offerReplaced = true;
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
    if (group.replaced) replaced = true;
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
            ...(listHash ? { listHash } : {}),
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
  let transcriptIssue =
    unavailable ??
    (replaced ? transcriptIssues.replaced : undatedCall ? transcriptIssues.timeUnknown : null);
  if (transcriptIssue?.source === "skill transcript loading" && replaced)
    transcriptIssue = {
      ...transcriptIssue,
      detail: `${transcriptIssue.detail} ${transcriptIssues.replaced.detail}`,
    };
  const offerIssue =
    period === "before" || unavailable
      ? undefined
      : offerReplaced
        ? "Later records may have replaced committed offer captures."
        : undatedOffer
          ? "A usable offer capture has no recorded time."
          : offered === null
            ? "No usable offer capture was recorded before the window ended."
            : undefined;
  return {
    ...(transcriptIssue ? { transcriptIssue } : {}),
    ...(offerIssue ? { offerIssue } : {}),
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
              offered: !unavailable && !offerIssue && offered ? [...offered].sort() : null,
              ...(appended ? { appended: true } : {}),
            }),
      },
    ],
  };
}
