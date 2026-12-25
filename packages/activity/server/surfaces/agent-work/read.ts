import type { Database } from "bun:sqlite";
import type { Receipt, Scope } from "../../../shared/contract";
import { HttpError } from "../../http";
import { surfacePreparation } from "../../model";
import { belongingPeriods, sessionSpans } from "../../model/session-spans";
import { readWork } from "../../model/work-sums";
import { pageCheckpoint } from "../../pages";
import {
  type Bindings,
  iso,
  markSurfaceAge,
  readHostCoverage,
  type SelectionRead,
  scopeFilter,
} from "../../selection";
import { type TargetKind, targetWork } from "../timeline/target-work";
import type { Section, WorkEvent, WorkMeasure, WorkSummary } from "./contract";
import {
  agentWorkCheckingForChangedSessions,
  agentWorkSurface,
  readAgentWorkFillCoverage,
} from "./fill";
import { readLaunchKindUsage } from "./launch-kinds";
import { sessionKey } from "./source";
import { hasCurrentSummaryCells } from "./summary-cell-read";
import {
  emptyUsage,
  partitionCommands,
  readCompactionUsage,
  readLaunchUsage,
  readSenderSessions,
  type SenderSession,
  sessionSenderSql,
  sessionTitleSql,
  type TitleTable,
} from "./summary-details";
import {
  containsGroup,
  directPair,
  possiblePair,
  unresolvedPair,
  verifiedPair,
} from "./summary-group-sql";
import {
  agentWorkReadySql,
  ceilQuarterHour,
  floorQuarterHour,
  quarterHourMs,
  snapAgentWorkRead,
} from "./window";

export type Focus = Omit<WorkSummary["focus"], "label">;
export type EventSummary = Omit<
  WorkSummary,
  | "receipt"
  | "checkpoint"
  | "pendingRepairSessions"
  | "checkingForChangedSessions"
  | "focus"
  | "modelClock"
  | "availability"
> &
  Required<
    Pick<WorkSummary, "waitingCommands" | "commandGroups" | "subagentUsage" | "compactionUsage">
  > & {
    partialClaims: string[];
    unresolvedPairs: boolean;
    senderSessions: SenderSession[];
  };
export type EventPosition = [number, string, string, string, string];
export type EventPoint = {
  host: string;
  session: string;
  at: number;
  id: string;
  section: Section;
};
export type EventFilter = {
  section: Section;
  bucket: [number, number] | null;
  sender: string | null;
  name: string | null;
};

type GroupKind = Exclude<Section, "between" | "subagent">;
type EvidenceDimensions =
  | { kind: GroupKind; childSession: null; channel: string | null }
  | { kind: "subagent"; childSession: string; channel: null };
export type EvidenceGroup = EvidenceDimensions & {
  host: string;
  sessionId: string;
  at: number;
  id: string;
  bucketAt: number;
  name: string;
  firstAt: number;
  lastAt: number;
  peerHost: string | null;
  peerSession: string | null;
  sourceIssue: string | null;
  targetIssue: string | null;
  receipt: Receipt;
};

type Sql = { sql: string; bindings: Bindings };
type Window = { from: number; to: number };
type BroadTarget = ["project" | "all", string];
type GroupRow = Omit<
  WorkEvent,
  | "id"
  | "at"
  | "kind"
  | "bucketFrom"
  | "bucketTo"
  | "endedAt"
  | "detail"
  | "result"
  | "before"
  | "after"
> & {
  at: number;
  kind: GroupKind | "subagent";
  section: Section;
  firstAt: number;
  lastAt: number;
  endedAt: number | null;
};

const measures = {
  command: "commands",
  model: "model records",
  compaction: "compactions",
} as const;
const labels: Record<WorkMeasure, string> = {
  commands: "commands",
  modelRecords: "model records",
  subagents: "subagents",
  messages: "messages received",
  compactions: "compactions",
  betweenIssues: "messages between issues",
};
const mergedPeriods = `ordered AS (
  SELECT host, session_id, from_at, to_at,
    max(to_at) OVER (PARTITION BY host, session_id ORDER BY from_at, to_at
      ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS prior_end FROM member_periods
), islands AS (
  SELECT *, sum(prior_end IS NULL OR prior_end < from_at) OVER (
    PARTITION BY host, session_id ORDER BY from_at, to_at ROWS UNBOUNDED PRECEDING) AS island
  FROM ordered
), periods AS MATERIALIZED (
  SELECT host, session_id, min(from_at) AS from_at, max(to_at) AS to_at
  FROM islands GROUP BY host, session_id, island
)`;

/** Returns the published range of complete quarters for this generation. */
export function publishedAgentWorkWindow(db: Database, generation: string): Window | null {
  if (
    !db
      .query(
        "SELECT 1 FROM pragma_table_info('agent_work_generation') WHERE name = 'complete_from'"
      )
      .get()
  )
    return null;
  return db
    .query<Window, [string]>(`SELECT complete_from AS "from", complete_to AS "to"
    FROM agent_work_generation WHERE id = ?1 AND buckets_id = ?1
      AND complete_from IS NOT NULL AND complete_to IS NOT NULL`)
    .get(generation);
}

function memberScope(
  db: Database,
  generation: string,
  scope: Scope,
  { from, to }: Window,
  focus: Focus
): Sql {
  const filters: string[] = [];
  const values: Bindings = { from, to };
  let members: string;
  if (scope.kind === "experiments") {
    members = "SELECT * FROM experiment_memberships";
    filters.push("experiment_id IN (SELECT value FROM json_each($experiments))");
    values.experiments = JSON.stringify(
      focus.experimentId === null ? scope.ids : [focus.experimentId]
    );
  } else {
    const scoped = scopeFilter(scope, { issue: "issue_key", project: "project" });
    Object.assign(values, scoped.bindings);
    members = "SELECT * FROM memberships";
    filters.push(`issue_key IN (SELECT issue_key FROM issues WHERE ${scoped.sql})`);
    if (focus.issue !== null) {
      filters.push("issue_key = $issue");
      values.issue = focus.issue;
    }
  }
  if (focus.host !== null) {
    filters.push("host = $host AND session_id = $session");
    values.host = focus.host;
    values.session = focus.session;
  }
  const periods = belongingPeriods(
    db,
    generation,
    `${members} WHERE ${filters.join(" AND ")}`,
    scope.kind === "experiments" ? "experiment" : "issue"
  );
  return {
    sql: `member_periods AS MATERIALIZED (
      SELECT * FROM (${periods}) WHERE from_at < $to AND to_at > $from
    )`,
    bindings: values,
  };
}

function bucketJoin(peer = false, gaps: readonly Window[] = []) {
  const host = peer ? "peer_host" : "host";
  const session = peer ? "peer_session" : "session_id";
  return `e.${host} = p.host AND e.${session} = p.session_id
    AND e.bucket_at >= max($from, p.from_at - ((p.from_at % ${quarterHourMs} + ${quarterHourMs}) % ${quarterHourMs}))
    AND e.bucket_at < min($to, p.to_at + ((${quarterHourMs} - p.to_at % ${quarterHourMs}) % ${quarterHourMs}))
    AND e.first_at < p.to_at AND e.last_at >= p.from_at${agentWorkReadySql("e.bucket_at", gaps)}`;
}

function messageActivity(
  db: Database,
  { from, to }: Window,
  prefix: string,
  bindings: Bindings,
  gaps: readonly Window[]
) {
  const step = Math.max(
    quarterHourMs,
    Math.ceil((to - from) / (168 * quarterHourMs)) * quarterHourMs
  );
  const row = db
    .query<
      { total: number; partial: number; counts: string; senders: string; peak: string | null },
      Bindings
    >(`${prefix},
    deliveries AS MATERIALIZED (
      SELECT e.bucket_at, e.name, e.host, e.session_id, e.count, ${containsGroup} AS contained
      FROM periods p CROSS JOIN agent_work_deliveries e ON ${bucketJoin(false, gaps)}
    ), known AS MATERIALIZED (
      SELECT bucket_at, name, host, session_id, sum(count) AS count
      FROM deliveries WHERE contained GROUP BY bucket_at, name, host, session_id
    ), chart AS (
      SELECT (bucket_at - $from) / $step AS bucket, sum(count) AS count FROM known GROUP BY 1
    ), sender_counts AS MATERIALIZED (
      SELECT name, sum(count) AS count FROM known GROUP BY name
    ), senders AS (
      SELECT * FROM sender_counts ORDER BY count DESC, name LIMIT 12
    ), peak AS (
      SELECT bucket_at, name, sum(count) AS count, count(*) AS recipients FROM known
      WHERE name <> 'Unknown sender' GROUP BY bucket_at, name ORDER BY count DESC, bucket_at, name LIMIT 1
    ) SELECT (SELECT coalesce(sum(count), 0) FROM sender_counts) AS total,
      (SELECT coalesce(max(NOT contained), 0) FROM deliveries) AS partial,
      (SELECT json_group_object(bucket, count) FROM chart) AS counts,
      (SELECT json_group_array(json_object('name', name, 'count', count)) FROM senders) AS senders,
      (SELECT json_object('at', bucket_at, 'sender', name, 'count', count, 'recipients', recipients) FROM peak) AS peak
  `)
    .get({ ...bindings, step });
  if (!row) throw new Error("The Agent work delivery aggregate returned no row.");
  const counts = JSON.parse(row.counts) as Record<number, number>;
  const peak =
    row.peak === null
      ? null
      : (JSON.parse(row.peak) as { at: number; sender: string; count: number; recipients: number });
  return {
    total: row.total,
    partial: row.partial === 1,
    senders: JSON.parse(row.senders) as EventSummary["senders"],
    messageBuckets: Array.from({ length: Math.ceil((to - from) / step) }, (_, i) => ({
      from: iso(from + i * step),
      to: iso(Math.min(to, from + (i + 1) * step)),
      count: counts[i] ?? 0,
    })),
    peak: peak && {
      from: iso(peak.at),
      to: iso(peak.at + quarterHourMs),
      sender: peak.sender,
      count: peak.count,
      recipients: peak.recipients,
    },
  };
}

function summarizeEvents(
  db: Database,
  window: Window,
  prefix: string,
  bindings: Bindings,
  gaps: readonly Window[]
): EventSummary {
  const rows = db
    .query<
      {
        kind: keyof typeof measures;
        name: string;
        count: number;
        timed: number;
        durationMs: number | null;
        outputTokens: number | null;
        partial: number;
      },
      Bindings
    >(`${prefix}
    SELECT e.kind, CASE WHEN e.kind IN ('command', 'model') THEN e.name ELSE '' END AS name,
      coalesce(sum(e.count) FILTER (WHERE ${containsGroup}), 0) AS count,
      coalesce(sum(e.timed) FILTER (WHERE ${containsGroup}), 0) AS timed,
      sum(e.duration_ms) FILTER (WHERE ${containsGroup}) AS durationMs,
      sum(e.output_tokens) FILTER (WHERE ${containsGroup}) AS outputTokens,
      max(NOT (${containsGroup})) AS partial
    FROM periods p CROSS JOIN agent_work_activity e ON ${bucketJoin(false, gaps)}
    GROUP BY e.kind, 2 ORDER BY durationMs DESC, count DESC, 2
  `)
    .all(bindings);
  const launches = readLaunchUsage(
    db,
    prefix,
    bindings,
    `FROM periods p CROSS JOIN agent_work_launches e
      ON e.host = p.host AND e.session_id = p.session_id
      AND e.started_at >= max(p.from_at, $from) AND e.started_at < min(p.to_at, $to)
      ${agentWorkReadySql("e.started_at", gaps)}`
  );
  const between = db
    .query<
      { count: number; partial: number; unresolved: number },
      Bindings
    >(`${prefix}, candidates AS (
    SELECT e.host, e.session_id, e.bucket_at, e.name, e.channel, e.count,
      ${containsGroup} AS contained, ${verifiedPair} AS verified, ${unresolvedPair} AS unresolved
    FROM periods p CROSS JOIN agent_work_deliveries e ON ${bucketJoin(false, gaps)} WHERE ${possiblePair}
    UNION ALL
    SELECT e.host, e.session_id, e.bucket_at, e.name, e.channel, e.count,
      ${containsGroup} AS contained, ${verifiedPair} AS verified, ${unresolvedPair} AS unresolved
    FROM periods p CROSS JOIN agent_work_deliveries e ON ${bucketJoin(true, gaps)} WHERE ${possiblePair}
  ), pairs AS (
    SELECT max(count) AS count, max(contained) AS contained, max(verified) AS verified,
      max(NOT contained) AS overlaps_part, max(unresolved) AS unresolved FROM candidates
    GROUP BY host, session_id, bucket_at, name, channel
  ) SELECT coalesce(sum(count) FILTER (WHERE contained AND verified), 0) AS count,
    coalesce(max(NOT contained OR (unresolved AND overlaps_part)), 0) AS partial,
    coalesce(max(unresolved), 0) AS unresolved FROM pairs
  `)
    .get(bindings);
  const {
    total: received,
    partial,
    ...activity
  } = messageActivity(db, window, prefix, bindings, gaps);
  const totals = {
    commands: 0,
    modelRecords: 0,
    compactions: 0,
    messages: received,
    subagents: launches.total,
    betweenIssues: between?.count ?? 0,
  };
  const partialClaims = new Set<string>();
  const fields = { command: "commands", model: "modelRecords", compaction: "compactions" } as const;
  for (const row of rows) {
    totals[fields[row.kind]] += row.count;
    if (row.partial) partialClaims.add(measures[row.kind]);
  }
  if (partial) partialClaims.add("messages received");
  if (between?.partial) partialClaims.add("messages between issues");
  return {
    totals,
    ...partitionCommands(rows),
    subagentUsage: launches.usage,
    compactionUsage:
      totals.compactions === 0
        ? emptyUsage
        : readCompactionUsage(
            db,
            prefix,
            bindings,
            `FROM periods p CROSS JOIN agent_work_activity e ON ${bucketJoin(false, gaps)}
            WHERE e.kind = 'compaction' AND ${containsGroup}`
          ),
    senderSessions: readSenderSessions(
      db,
      prefix,
      bindings,
      `FROM periods p CROSS JOIN agent_work_deliveries e ON ${bucketJoin(false, gaps)}
      WHERE ${containsGroup}`,
      activity
    ),
    models: rows
      .filter(({ kind, count }) => kind === "model" && count > 0)
      .map(({ name, count, outputTokens }) => ({ name, count, outputTokens }))
      .slice(0, 12),
    partialClaims: [...partialClaims].sort(),
    unresolvedPairs: between?.unresolved === 1,
    ...activity,
  };
}

function summaryTitles(
  db: Database,
  table: TitleTable,
  {
    senders,
    peak,
    compactionUsage,
    senderSessions,
  }: Pick<EventSummary, "senders" | "peak" | "compactionUsage" | "senderSessions">
) {
  const senderKeys = senderSessions.length > 0 ? "sender_keys" : undefined;
  const rows =
    senderSessions.length === 0 && compactionUsage.top.length === 0
      ? []
      : db
          .query<
            { host: string; session_id: string; title: string | null; uniqueTitle: string | null },
            [string]
          >(`WITH sender_keys AS (
            SELECT json_extract(value, '$.host') AS host, json_extract(value, '$.session') AS session_id
            FROM json_each(?1, '$.senders')
          ), title_keys AS (
            SELECT * FROM sender_keys
            UNION SELECT json_extract(value, '$.host'), json_extract(value, '$.session')
              FROM json_each(?1, '$.compactions')
          ) ${sessionTitleSql("title_keys", table, senderKeys)}`)
          .all(JSON.stringify({ senders: senderSessions, compactions: compactionUsage.top }));
  const titles = new Map(rows.map((row) => [sessionKey(row.host, row.session_id), row]));
  const senderTitles = new Map(
    senderSessions.map(({ name, host, session }) => [
      name,
      titles.get(sessionKey(host, session))?.uniqueTitle ?? null,
    ])
  );
  return {
    senders: senders.map((sender) => ({ ...sender, title: senderTitles.get(sender.name) ?? null })),
    peak: peak && { ...peak, senderTitle: senderTitles.get(peak.sender) ?? null },
    compactionUsage: {
      ...compactionUsage,
      top: compactionUsage.top.map((row) => ({
        ...row,
        title: titles.get(sessionKey(row.host, row.session))?.title ?? null,
      })),
    },
  };
}

function groupId({ kind, session, at, host, name, channel, peerSession }: GroupRow): string {
  return kind === "subagent"
    ? `subagent-${peerSession}`
    : `bucket-${JSON.stringify([host, session, at, kind, name, channel])}`;
}

/** Orders metadata by its native SQLite group key. */
export function eventPosition(row: GroupRow): EventPosition {
  return [
    row.at,
    row.host,
    row.session,
    row.kind === "subagent" ? (row.peerSession ?? "") : row.name,
    row.channel ?? "",
  ];
}

export function agentWorkRepairVersion(db: Database, generation: string) {
  const state = db
    .query<{ version: number }, [string]>(
      "SELECT version FROM agent_work_repair_state WHERE singleton = 1 AND generation_id = ? AND version > 0"
    )
    .get(generation);
  return state === null ? undefined : String(state.version);
}

export class AgentWorkRead {
  readonly receipt: Receipt;
  readonly checkpoint: string | null;
  readonly focus: WorkSummary["focus"];
  readonly snapshot: SelectionRead;
  readonly gaps: readonly Window[];
  private readonly incompleteWindow: boolean;
  private readonly clockWindow: Window;
  private readonly members: Sql;
  private readonly prefix: string;
  private readonly target: BroadTarget | null;
  private readonly cellPeriods: boolean;
  private readonly hasMembers: boolean;
  private readonly evidenceSession: Pick<EventPoint, "host" | "session"> | undefined;

  constructor(
    private readonly db: Database,
    snapshot: SelectionRead,
    focus: Focus,
    evidenceSession?: Pick<EventPoint, "host" | "session">
  ) {
    const generation = snapshot.receipt.generation;
    const preparation = surfacePreparation(db, agentWorkSurface);
    const behind = preparation !== null && preparation.generation !== generation;
    this.checkpoint = pageCheckpoint(preparation, generation, (id) =>
      agentWorkRepairVersion(db, id)
    );
    sessionSpans(db, generation);
    markSurfaceAge(snapshot.receipt, preparation, snapshot.from);
    const requested = { from: floorQuarterHour(snapshot.from), to: ceilQuarterHour(snapshot.to) };
    const fill = behind ? null : readAgentWorkFillCoverage(db, generation, requested);
    const published = behind ? null : (fill?.bounds ?? publishedAgentWorkWindow(db, generation));
    const missing = published === null ? [requested] : (fill?.gaps ?? null);
    const bounds = published ?? { from: snapshot.to, to: snapshot.to };
    let snapped = snapAgentWorkRead(snapshot, bounds);
    const gaps = (missing ?? []).filter(({ from, to }) => from < snapped.to && to > snapped.from);
    if (gaps.some(({ from, to }) => from <= snapped.from && to >= snapped.to))
      snapped = snapAgentWorkRead(snapshot, { from: snapped.to, to: snapped.to });
    this.gaps = gaps;
    this.incompleteWindow = missing !== null && missing.length > 0;
    this.clockWindow = missing === null ? snapped : snapshot;
    if (this.incompleteWindow && !behind)
      snapped.receipt.coverage.push({
        source: "agent work window",
        host: null,
        state: snapped.from < snapped.to ? "partial" : "unknown",
        through: published ? iso(published.to) : null,
        detail: "Some selected times are still loading.",
      });
    const checked = this.checkFocus(snapshot, snapped, focus);
    this.snapshot =
      checked.closed || snapped.from >= snapped.to
        ? snapped
        : {
            ...snapped,
            from: snapped.to,
            bindings: { ...snapped.bindings, from: snapped.to },
            receipt: {
              ...snapped.receipt,
              coverage: [
                ...snapped.receipt.coverage,
                {
                  source: "agent work window",
                  host: focus.host,
                  state: "unknown",
                  through: iso(bounds.to),
                  detail: "The selected session has no complete quarter in this window.",
                },
              ],
            },
          };
    this.evidenceSession = evidenceSession;
    const { receipt, from, to } = this.snapshot;
    this.target = null;
    if (focus.issue === null && focus.session === null) {
      if (receipt.scope.kind === "project") this.target = ["project", receipt.scope.project];
      else if (receipt.scope.kind === "all") this.target = ["all", ""];
    }
    this.cellPeriods = !behind && this.target !== null && hasCurrentSummaryCells(db, generation);
    this.members =
      this.target === null || !this.cellPeriods
        ? memberScope(db, generation, receipt.scope, this.snapshot, focus)
        : {
            sql: `member_periods AS (
        SELECT host, session_id, from_at, to_at FROM agent_work_summary_periods
        WHERE scope_kind = $targetKind AND scope_id = $target AND from_at < $to AND to_at > $from
      )`,
            bindings: { from, to, targetKind: this.target[0], target: this.target[1] },
          };
    this.prefix = `WITH ${this.members.sql}, ${this.cellPeriods ? "periods AS (SELECT * FROM member_periods)" : mergedPeriods}`;
    this.focus = { ...focus, label: checked.label };
    const hosts = from >= to ? [] : this.hostCoverage(evidenceSession);
    this.hasMembers = hosts.length > 0;
    this.receipt = { ...receipt, coverage: [...receipt.coverage, ...hosts] };
  }

  private pendingRepairSessions() {
    if (
      this.checkpoint === null ||
      !this.db.query("SELECT 1 FROM agent_work_pending_sessions LIMIT 1").get()
    )
      return undefined;
    const pending = this.db
      .query<{ sessions: number }, [Bindings]>(`
      WITH ${this.members.sql}
      SELECT count(*) AS sessions FROM agent_work_pending_sessions queued
      WHERE EXISTS (
        SELECT 1 FROM member_periods member
        WHERE member.host = queued.host AND member.session_id = queued.session_id
      )
    `)
      .get(this.members.bindings)?.sessions;
    return pending ? pending : undefined;
  }

  private hostCoverage(session?: Pick<EventPoint, "host" | "session">) {
    return readHostCoverage(
      this.db,
      this.snapshot,
      session === undefined
        ? {
            sql: `WITH ${this.members.sql} SELECT host, session_id FROM member_periods`,
            bindings: this.members.bindings,
          }
        : {
            sql: "SELECT $host AS host, $session AS session_id WHERE $from < $to",
            bindings: session,
          }
    );
  }

  private checkFocus(original: SelectionRead, snapped: SelectionRead, focus: Focus) {
    const { issue, experimentId, session } = focus;
    const { scope } = original.receipt;
    let label: string | null = null;
    if (issue !== null && scope.kind !== "experiments") {
      const row = this.db
        .query<{ title: string | null }, Bindings>(
          `WITH ${original.scoped} SELECT title FROM scoped WHERE issue_key = $focusIssue`
        )
        .get({ ...original.bindings, focusIssue: issue });
      if (!row)
        throw new HttpError(404, "issue_not_in_scope", "This issue is outside the selection.");
      label = row.title;
    }
    if (
      experimentId !== null &&
      (scope.kind !== "experiments" || !scope.ids.includes(experimentId))
    ) {
      throw new HttpError(
        404,
        "experiment_not_in_scope",
        "This experiment is outside the selection."
      );
    }
    if (session === null) return { label, closed: true };
    const hasCompletedWindow = snapped.from < snapped.to;
    const focusWindow = hasCompletedWindow
      ? { from: Math.min(original.from, snapped.from), to: Math.max(original.to, snapped.to) }
      : original;
    const members = memberScope(this.db, original.receipt.generation, scope, focusWindow, focus);
    const row = this.db
      .query<{ title: string | null; overlaps: number }, Bindings>(
        `WITH ${members.sql} SELECT max(title) AS title,
          max(from_at < $closedTo AND to_at > $closedFrom) AS overlaps
          FROM member_periods HAVING count(*) > 0`
      )
      .get({ ...members.bindings, closedFrom: snapped.from, closedTo: snapped.to });
    if (!row)
      throw new HttpError(
        404,
        "session_not_in_scope",
        "This session is outside the selection or window."
      );
    return { label: row.title, closed: hasCompletedWindow && row.overlaps === 1 };
  }

  summary(prepared?: EventSummary): WorkSummary {
    const events =
      prepared ??
      summarizeEvents(this.db, this.snapshot, this.prefix, this.members.bindings, this.gaps);
    const {
      partialClaims,
      unresolvedPairs,
      senderSessions,
      senders,
      peak,
      compactionUsage,
      ...summary
    } = events;
    const table =
      this.receipt.scope.kind === "experiments" ? "experiment_memberships" : "memberships";
    const coverage = [...this.receipt.coverage];
    if (partialClaims.length > 0)
      coverage.push({
        source: "issue claims",
        host: null,
        through: iso(this.snapshot.to),
        state: "partial",
        detail: `We could not count some groups for ${partialClaims.join(", ")} because their records span the start or end of an issue assignment.`,
      });
    if (unresolvedPairs)
      coverage.push({
        source: "issue pairs",
        host: null,
        through: iso(this.snapshot.to),
        state: "partial",
        detail:
          "Some direct deliveries in the selection lack a single identifiable issue or host at an endpoint.",
      });
    const partialTranscripts = this.receipt.coverage.some(
      ({ source, host, state }) => source === "transcripts" && host !== null && state === "partial"
    );
    const uncertain = (Object.keys(labels) as WorkMeasure[]).filter(
      (measure) =>
        this.incompleteWindow ||
        partialTranscripts ||
        partialClaims.includes(labels[measure]) ||
        (measure === "betweenIssues" && unresolvedPairs)
    );
    const messageBuckets = summary.messageBuckets.filter(
      ({ from, to }) =>
        !this.gaps.some((gap) => gap.from <= Date.parse(from) && gap.to >= Date.parse(to))
    );
    return {
      receipt: { ...this.receipt, coverage },
      checkpoint: this.checkpoint ?? undefined,
      pendingRepairSessions: this.pendingRepairSessions(),
      checkingForChangedSessions:
        this.checkpoint !== null &&
        agentWorkCheckingForChangedSessions(this.db, this.receipt.generation)
          ? true
          : undefined,
      focus: this.focus,
      ...summary,
      messageBuckets,
      ...summaryTitles(this.db, table, { senders, peak, compactionUsage, senderSessions }),
      subagentKinds: readLaunchKindUsage(
        this.db,
        this.receipt.generation,
        this.prefix,
        this.members.bindings,
        this.gaps
      ),
      availability: {
        window:
          this.snapshot.from >= this.snapshot.to
            ? "unavailable"
            : this.incompleteWindow
              ? "partial"
              : "complete",
        uncertain,
      },
      modelClock: this.modelClock(),
    };
  }

  private modelClock(): NonNullable<WorkSummary["modelClock"]> {
    const { from, to } = this.clockWindow;
    if (from >= to) return { durationMs: null, partialSessions: 0 };
    const { scope, generation } = this.receipt;
    const bindings = { ...this.members.bindings, from, to };
    const coverage = this.db
      .query<{ n: number }, Bindings>(`${this.prefix}, present AS (
      SELECT DISTINCT host, session_id FROM periods
    ) SELECT count(*) AS n FROM present p WHERE NOT EXISTS (
      SELECT 1 FROM session_work_coverage w JOIN generation g ON g.id = g.work_sums_generation_id
      WHERE w.host = p.host AND w.session_id = p.session_id AND w.complete_through >= $to
    )`)
      .get(bindings);
    const partialSessions = coverage?.n ?? 0;
    let target: [TargetKind, string] | null = null;
    if (this.focus.session === null) {
      if (this.focus.issue !== null) target = ["issue", this.focus.issue];
      else if (this.focus.experimentId !== null) target = ["experiment", this.focus.experimentId];
      else if (scope.kind === "project") target = ["project", scope.project];
      else if (scope.kind === "all") target = ["all", ""];
    }
    const sums =
      (target && targetWork(this.db, generation, target[0], [target[1]], from, to)) ??
      readWork(
        this.db,
        `${this.prefix}, population AS (SELECT '' AS rowKey, * FROM periods)`,
        bindings
      );
    const measured = sums.filter(({ state }) => state === "model").reduce((n, { ms }) => n + ms, 0);
    return { durationMs: measured === 0 && partialSessions > 0 ? null : measured, partialSessions };
  }

  private endpoint(launch: boolean, peer = false) {
    const host = peer ? "peer_host" : "host";
    const session = peer ? "peer_session" : "session_id";
    const table = this.cellPeriods ? "agent_work_summary_periods" : "periods";
    const target = this.cellPeriods
      ? "AND p.scope_kind = $targetKind AND p.scope_id = $target"
      : "";
    const contains = launch
      ? "p.from_at <= e.started_at AND p.to_at > e.started_at"
      : containsGroup;
    return `EXISTS (SELECT 1 FROM ${table} p WHERE p.host = e.${host} AND p.session_id = e.${session}
      AND ${contains} ${target})`;
  }

  private readGroups(
    filter: EventFilter,
    after: EventPosition | null,
    limit: number,
    point?: EventPoint
  ) {
    if (!this.hasMembers) return [];
    const { section, bucket, sender, name } = filter;
    const cross = section === "between";
    const delivery = cross || section === "message";
    const launch = section === "subagent";
    const table = launch
      ? "agent_work_launches"
      : delivery
        ? "agent_work_deliveries"
        : "agent_work_activity";
    const at = launch ? "e.started_at" : "e.bucket_at";
    const keys = [
      at,
      "e.host",
      "e.session_id",
      launch ? "e.child_session" : "e.name",
      ...(delivery ? ["e.channel"] : []),
    ];
    const order = keys.map((key) => `${key} DESC`).join(", ");
    const { from, to } = this.snapshot;
    const bindings: Bindings = {
      ...this.members.bindings,
      limit,
      lower: Math.max(from, bucket?.[0] ?? from),
      upper: Math.min(to, bucket?.[1] ?? to),
    };
    const conditions = [`${at} >= $lower AND ${at} < $upper`];
    if (this.gaps.length > 0) conditions.push(`1${agentWorkReadySql(at, this.gaps)}`);
    let source = `${table} e`;
    const focused = point === undefined && this.focus.host !== null && this.focus.session !== null;
    const scopedFirst = point === undefined && !focused && this.target === null;
    if (focused) {
      const recipient = "e.host = $host AND e.session_id = $session";
      if (cross) {
        source = `(
          SELECT e.* FROM agent_work_deliveries e INDEXED BY sqlite_autoindex_agent_work_deliveries_1
          WHERE ${recipient} AND e.bucket_at >= $from AND e.bucket_at < $to
          UNION ALL
          SELECT e.* FROM agent_work_deliveries e INDEXED BY agent_work_deliveries_peer
          WHERE e.peer_host = $host AND e.peer_session = $session
            AND e.peer_host IS NOT NULL AND e.peer_session IS NOT NULL
            AND e.bucket_at >= $from AND e.bucket_at < $to AND NOT (${recipient})
        ) e`;
      } else {
        conditions.push(recipient);
        source = `${table} e INDEXED BY sqlite_autoindex_${table}_1`;
      }
    } else if (scopedFirst) {
      if (cross) {
        source = `(
          SELECT e.* FROM periods p CROSS JOIN agent_work_deliveries e INDEXED BY sqlite_autoindex_agent_work_deliveries_1
            ON ${bucketJoin()} AND ${containsGroup} WHERE ${directPair}
          UNION
          SELECT e.* FROM periods p CROSS JOIN agent_work_deliveries e INDEXED BY agent_work_deliveries_peer
            ON ${bucketJoin(true)} AND ${containsGroup} WHERE ${directPair}
        ) e`;
      } else {
        const match = launch
          ? `e.host = p.host AND e.session_id = p.session_id
            AND e.started_at >= max(p.from_at, $from) AND e.started_at < min(p.to_at, $to)`
          : `${bucketJoin()} AND ${containsGroup}`;
        source = `periods p CROSS JOIN ${table} e INDEXED BY sqlite_autoindex_${table}_1 ON ${match}`;
      }
    }
    if (!scopedFirst) {
      const inbound = this.endpoint(launch);
      conditions.push(
        cross ? `${directPair} AND (${inbound} OR ${this.endpoint(false, true)})` : inbound
      );
    }
    if (!delivery && !launch) {
      conditions.push("e.kind = $kind");
      bindings.kind = section;
    }
    if (sender !== null || name !== null) {
      conditions.push("e.name = $name");
      bindings.name = sender ?? name;
    }
    if (after) {
      const parameters = [
        "afterAt",
        "afterHost",
        "afterSession",
        "afterName",
        "afterChannel",
      ].slice(0, keys.length);
      for (const [index, parameter] of parameters.entries())
        bindings[parameter] = after[index] ?? null;
      conditions.push(
        `(${keys.join(", ")}) < (${parameters.map((name) => `$${name}`).join(", ")})`
      );
    }
    if (point) {
      conditions.push(`${at} = $entryAt AND e.host = $entryHost AND e.session_id = $entrySession`);
      Object.assign(bindings, {
        entryAt: point.at,
        entryHost: point.host,
        entrySession: point.session,
      });
      if (launch) {
        if (!point.id.startsWith("subagent-")) return [];
        conditions.push("e.child_session = $childSession");
        bindings.childSession = point.id.slice("subagent-".length);
      } else {
        if (!point.id.startsWith("bucket-")) return [];
        let key: unknown;
        try {
          key = JSON.parse(point.id.slice("bucket-".length));
        } catch {
          return [];
        }
        if (
          !Array.isArray(key) ||
          key.length !== 6 ||
          key[0] !== point.host ||
          key[1] !== point.session ||
          key[2] !== point.at ||
          key[3] !== (delivery ? "message" : section) ||
          typeof key[4] !== "string"
        )
          return [];
        conditions.push("e.name = $entryName");
        bindings.entryName = key[4];
        if (delivery) {
          if (typeof key[5] !== "string") return [];
          conditions.push("e.channel = $entryChannel");
          bindings.entryChannel = key[5];
        }
      }
    }
    const where = conditions.join(" AND ");
    const members =
      this.snapshot.receipt.scope.kind === "experiments" ? "experiment_memberships" : "memberships";
    const aggregates = delivery
      ? "e.count, NULL AS timed, NULL AS durationMs, NULL AS outputTokens"
      : launch
        ? "1 AS count, NULL AS timed, NULL AS durationMs, NULL AS outputTokens"
        : "e.count, e.timed, e.duration_ms AS durationMs, e.output_tokens AS outputTokens";
    const peer = delivery
      ? "e.peer_host AS peerHost, e.peer_session AS peerSession, e.source_issue AS sourceIssue, e.target_issue AS targetIssue"
      : `${launch ? "e.host AS peerHost, e.child_session AS peerSession" : "NULL AS peerHost, NULL AS peerSession"}, NULL AS sourceIssue, NULL AS targetIssue`;
    const nativeBounds = launch
      ? "e.started_at AS firstAt, e.started_at AS lastAt, e.ended_at AS endedAt"
      : "e.first_at AS firstAt, e.last_at AS lastAt, NULL AS endedAt";
    const rawKind = cross ? "message" : section;
    const projection = `SELECT ${at} AS at, e.host, e.session_id AS session, e.name,
      '${rawKind}' AS kind, '${section}' AS section, ${delivery ? "e.channel" : "NULL AS channel"},
      ${aggregates}, ${peer}, ${nativeBounds} FROM ${source} WHERE ${where} ORDER BY ${order} LIMIT $limit`;
    if (point)
      return this.db
        .query<GroupRow, Bindings>(
          `${this.prefix}, page AS (${projection}) SELECT *, NULL AS title FROM page`
        )
        .all(bindings);
    const pageSort = `p.at DESC, p.host DESC, p.session DESC, ${launch ? "p.peerSession" : "p.name"} DESC${delivery ? ", p.channel DESC" : ""}`;
    const sessionSender = sessionSenderSql("p.channel", "p.name", "p.peerSession");
    const senderKeys = delivery
      ? `sender_keys AS (
        SELECT p.peerHost AS host, p.peerSession AS session_id FROM page p
        WHERE ${sessionSender} AND p.peerHost IS NOT NULL AND p.peerSession IS NOT NULL
      ),`
      : "";
    const extraTitleKeys = delivery ? "UNION SELECT * FROM sender_keys" : "";
    const senderTitle = delivery ? "s.uniqueTitle AS senderTitle" : "NULL AS senderTitle";
    const senderJoin = delivery
      ? `LEFT JOIN titles s ON s.host = p.peerHost AND s.session_id = p.peerSession
        AND ${sessionSender}`
      : "";
    return this.db
      .query<GroupRow, Bindings>(`${this.prefix}, page AS MATERIALIZED (${projection}),
      ${senderKeys} page_sessions AS (SELECT host, session AS session_id FROM page ${extraTitleKeys}),
      titles AS MATERIALIZED (${sessionTitleSql("page_sessions", members, delivery ? "sender_keys" : undefined)})
      SELECT p.*, t.title, ${senderTitle}
        FROM page p LEFT JOIN titles t ON t.host = p.host AND t.session_id = p.session
        ${senderJoin} ORDER BY ${pageSort}
    `)
      .all(bindings);
  }

  events(filter: EventFilter, after: EventPosition | null, limit: number): GroupRow[] {
    return this.readGroups(filter, after, limit);
  }

  /** Checks the exact metadata key in the selection transaction before a live transcript read. */
  admitEvidence(point: EventPoint): EvidenceGroup | null {
    const [row] = this.readGroups(
      { section: point.section, sender: null, name: null, bucket: null },
      null,
      1,
      point
    );
    if (!row || groupId(row) !== point.id) return null;
    const session = { host: row.host, session: row.session };
    const receipt =
      this.evidenceSession?.host === row.host && this.evidenceSession.session === row.session
        ? this.receipt
        : {
            ...this.snapshot.receipt,
            coverage: [...this.snapshot.receipt.coverage, ...this.hostCoverage(session)],
          };
    const dimensions = {
      host: row.host,
      sessionId: row.session,
      at: row.at,
      id: point.id,
      bucketAt: row.at,
      name: row.name,
      firstAt: row.firstAt,
      lastAt: row.lastAt,
      peerHost: row.peerHost,
      peerSession: row.peerSession,
      sourceIssue: row.sourceIssue,
      targetIssue: row.targetIssue,
      receipt,
    };
    if (row.kind === "subagent") {
      return row.peerSession === null
        ? null
        : { ...dimensions, kind: row.kind, childSession: row.peerSession, channel: null };
    }
    return { ...dimensions, kind: row.kind, childSession: null, channel: row.channel };
  }
}

export function presentEvent(row: GroupRow): WorkEvent {
  return {
    id: groupId(row),
    at: iso(row.at),
    kind: row.section,
    name: row.name,
    count: row.count,
    timed: row.timed,
    durationMs: row.durationMs,
    outputTokens: row.outputTokens,
    bucketFrom: row.kind === "subagent" ? null : iso(row.at),
    bucketTo: row.kind === "subagent" ? null : iso(row.at + quarterHourMs),
    endedAt: row.endedAt === null ? null : iso(row.endedAt),
    channel: row.channel,
    host: row.host,
    session: row.session,
    title: row.title,
    ...(row.kind === "message" && { senderTitle: row.senderTitle ?? null }),
    peerHost: row.peerHost,
    peerSession: row.peerSession,
    sourceIssue: row.sourceIssue,
    targetIssue: row.targetIssue,
    detail: null,
    result: null,
    before: null,
    after: null,
  };
}
