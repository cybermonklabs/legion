import type { Database } from "bun:sqlite";
import type { Receipt, Scope } from "../../../shared/contract";
import { HttpError } from "../../http";
import { belongingPeriods, hasSessionSpans } from "../../model/session-spans";
import { readWork } from "../../model/work-sums";
import {
  type Bindings,
  iso,
  readHostCoverage,
  type SelectionRead,
  scopeFilter,
} from "../../selection";
import { preparedTargets, type TargetKind, targetWork } from "../timeline/target-work";
import type { Section, WorkEvent, WorkSummary } from "./contract";

export type Focus = Omit<WorkSummary["focus"], "label">;
export type EventSummary = Omit<WorkSummary, "receipt" | "focus" | "modelClock">;
export type EventPosition = [number, string, string, string];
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

type Sql = { sql: string; bindings: Bindings };
type Window = { from: number; to: number };
type IssuePeriods = "raw" | "timeline" | "publish";
type BroadTarget = ["project" | "all", string];
type EventRow = Omit<WorkEvent, "at" | "detail" | "result" | "before" | "after"> & { at: number };
const minute = 60_000;
const quarterHour = 15 * minute;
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

function memberScope(scope: Scope, { from, to }: Window, focus: Focus): Sql {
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

function onlyIssue(host: string, session: string, at: string, source: IssuePeriods) {
  let periods: string;
  if (source === "publish") {
    periods = `SELECT issue_key, from_at, to_at FROM temp.agent_work_publish_issues
      WHERE host = ${host} AND session_id = ${session}`;
  } else if (source === "timeline") {
    periods = `SELECT target AS issue_key, from_at, to_at FROM timeline_ties INDEXED BY timeline_ties_session
      WHERE kind = 'issue' AND host = ${host} AND session_id = ${session}`;
  } else {
    periods = belongingPeriods(
      `SELECT * FROM memberships WHERE host = ${host} AND session_id = ${session}`,
      "issue"
    );
  }
  return `(SELECT CASE WHEN count(DISTINCT issue_key) = 1 THEN min(issue_key) END
    FROM (${periods}) WHERE from_at <= ${at} AND ${at} < to_at)`;
}

const eventsBySession = "agent_work_events e INDEXED BY sqlite_autoindex_agent_work_events_1";
const directDelivery =
  "e.channel IN ('envoy-agent', 'codex-agent') AND e.peer_host IS NOT NULL AND e.peer_session IS NOT NULL";

function eventJoinColumns(peer = false) {
  const host = peer ? "peer_host" : "host";
  const session = peer ? "peer_session" : "session_id";
  return `e.${host} = p.host AND e.${session} = p.session_id
    AND e.at >= max(p.from_at, $from) AND e.at < min(p.to_at, $to)`;
}

function eventMeasures(
  bucketed: boolean,
  messages: boolean,
  eventTable = eventsBySession,
  bucketTable = "agent_work_buckets b"
) {
  const point =
    "SELECT e.host, e.session_id, e.at, e.kind, e.name, 1 AS n, " +
    "e.duration_ms IS NOT NULL AS timed, e.duration_ms, e.output_tokens";
  const op = messages ? "=" : "<>";
  if (!bucketed) {
    return `event_measures AS (
      ${point} FROM periods p CROSS JOIN ${eventTable} ON ${eventJoinColumns()}
      WHERE e.kind ${op} 'message'
    )`;
  }
  const exact = `${point} FROM minute_bounds p CROSS JOIN ${eventTable}
    ON e.host = p.host AND e.session_id = p.session_id WHERE e.kind ${op} 'message'`;
  return `clipped_periods AS (
    SELECT host, session_id, max(from_at, $from) AS lo, min(to_at, $to) AS hi FROM periods
  ), minute_bounds AS MATERIALIZED (
    SELECT *, lo + ((${minute} - lo % ${minute}) % ${minute}) AS first_minute,
      hi - ((hi % ${minute} + ${minute}) % ${minute}) AS end_minute
    FROM clipped_periods
  ), event_measures AS (
    SELECT b.host, b.session_id, b.bucket_at AS at, b.kind, b.name, b.count AS n,
      b.timed, b.duration_ms, b.output_tokens
    FROM minute_bounds p CROSS JOIN ${bucketTable}
      ON b.host = p.host AND b.session_id = p.session_id
      AND b.bucket_at >= p.first_minute AND b.bucket_at < p.end_minute
    WHERE b.kind ${op} 'message'
    UNION ALL
    ${exact} AND e.at >= p.lo AND e.at < min(p.hi, p.first_minute)
    UNION ALL
    ${exact} AND e.at >= max(p.first_minute, p.end_minute) AND e.at < p.hi
  )`;
}

function messageEventTable(db: Database) {
  const index = db
    .query(`SELECT 1 FROM pragma_index_list('agent_work_events')
    WHERE name = 'agent_work_messages_session_at'`)
    .get();
  return index ? "agent_work_events e INDEXED BY agent_work_messages_session_at" : eventsBySession;
}

function betweenIssues(issuePeriods: IssuePeriods, messageEvents: string) {
  return `delivery_keys AS (
    SELECT e.host, e.session_id, e.at, e.id FROM periods p CROSS JOIN ${messageEvents}
      ON ${eventJoinColumns()} WHERE e.kind = 'message' AND ${directDelivery}
    UNION
    SELECT e.host, e.session_id, e.at, e.id FROM periods p
      CROSS JOIN agent_work_events e INDEXED BY agent_work_messages_peer ON ${eventJoinColumns(true)}
      WHERE e.kind = 'message' AND ${directDelivery}
  ), attributed AS MATERIALIZED (
    SELECT e.host, e.session_id, e.at, e.id,
      ${onlyIssue("e.peer_host", "e.peer_session", "e.at", issuePeriods)} AS sourceIssue,
      ${onlyIssue("e.host", "e.session_id", "e.at", issuePeriods)} AS targetIssue
    FROM delivery_keys k CROSS JOIN agent_work_events e USING (host, session_id, at, id)
  ), edges AS (
    SELECT * FROM attributed WHERE sourceIssue IS NOT NULL AND targetIssue IS NOT NULL
      AND sourceIssue <> targetIssue
  )`;
}

function messageActivity(
  db: Database,
  { from, to }: Window,
  prefix: string,
  bindings: Bindings,
  bucketed: boolean,
  messageEvents: string
) {
  const bucketMs = Math.max(
    quarterHour,
    Math.ceil((to - from) / (168 * quarterHour)) * quarterHour
  );
  const messageIndex =
    bucketed &&
    db
      .query(`SELECT 1 FROM pragma_index_list('agent_work_buckets')
      WHERE name = 'agent_work_buckets_messages_session_at'`)
      .get();
  const messageBuckets = messageIndex
    ? "agent_work_buckets b INDEXED BY agent_work_buckets_messages_session_at"
    : "agent_work_buckets b";
  const chartRows =
    bucketed && from % minute !== 0
      ? `SELECT e.at, 1 AS n FROM periods p CROSS JOIN ${messageEvents}
        ON ${eventJoinColumns()} WHERE e.kind = 'message'`
      : "SELECT at, n FROM event_measures";
  const row = db
    .query<
      {
        total: number;
        counts: string;
        senders: string;
        peak: string | null;
      },
      Bindings
    >(`${prefix},
    ${eventMeasures(bucketed, true, messageEvents, messageBuckets)},
    received AS MATERIALIZED (
      SELECT at, name, host, session_id, n FROM event_measures
    ), chart AS (
      SELECT (at - $from) / $bucket AS bucket, sum(n) AS count FROM (${chartRows}) GROUP BY 1
    ), sender_counts AS MATERIALIZED (
      SELECT name, sum(n) AS count FROM received GROUP BY name
    ), top_senders AS (
      SELECT * FROM sender_counts ORDER BY count DESC, name LIMIT 12
    ), quarter_recipients AS (
      SELECT at - ((at % ${quarterHour} + ${quarterHour}) % ${quarterHour}) AS quarter,
        name, host, session_id, sum(n) AS count
      FROM received WHERE name <> 'Unknown sender' GROUP BY 1, name, host, session_id
    ), peak AS (
      SELECT quarter, name, sum(count) AS count, count(*) AS recipients
      FROM quarter_recipients GROUP BY quarter, name ORDER BY count DESC, quarter, name LIMIT 1
    )
    SELECT (SELECT coalesce(sum(count), 0) FROM sender_counts) AS total,
      (SELECT json_group_object(bucket, count) FROM chart) AS counts,
      (SELECT json_group_array(json_object('name', name, 'count', count)) FROM top_senders) AS senders,
      (SELECT json_object('quarter', quarter, 'sender', name, 'count', count, 'recipients', recipients)
        FROM peak) AS peak
  `)
    .get({ ...bindings, bucket: bucketMs });
  if (row === null) throw new Error("The Agent work message aggregate returned no row.");
  const counts = JSON.parse(row.counts) as Record<number, number>;
  const peak =
    row.peak === null
      ? null
      : (JSON.parse(row.peak) as {
          quarter: number;
          sender: string;
          count: number;
          recipients: number;
        });
  return {
    messages: row.total,
    messageBuckets: Array.from({ length: Math.ceil((to - from) / bucketMs) }, (_, i) => ({
      from: iso(from + i * bucketMs),
      to: iso(Math.min(to, from + (i + 1) * bucketMs)),
      count: counts[i] ?? 0,
    })),
    senders: JSON.parse(row.senders) as EventSummary["senders"],
    peak: peak && {
      from: iso(Math.max(from, peak.quarter)),
      to: iso(Math.min(to, peak.quarter + quarterHour)),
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
  issuePeriods: IssuePeriods,
  generation: string
): EventSummary {
  const bucketed =
    db
      .query("SELECT 1 FROM pragma_table_info('agent_work_generation') WHERE name = 'buckets_id'")
      .get() !== null &&
    db
      .query("SELECT 1 FROM agent_work_generation WHERE id = ?1 AND buckets_id = ?1")
      .get(generation) !== null;
  const messageEvents = messageEventTable(db);
  const groups = db
    .query<
      {
        kind: Exclude<Section, "between" | "message">;
        name: string;
        count: number;
        timed: number;
        durationMs: number | null;
        outputTokens: number | null;
      },
      Bindings
    >(`${prefix}, ${eventMeasures(bucketed, false)}
    SELECT kind, CASE WHEN kind IN ('command', 'model') THEN name ELSE '' END AS name,
      sum(n) AS count, sum(timed) AS timed, sum(duration_ms) AS durationMs,
      sum(output_tokens) AS outputTokens
    FROM event_measures
    GROUP BY kind, 2
    ORDER BY durationMs DESC, count DESC, 2
  `)
    .all(bindings);
  const totals = {
    commands: 0,
    modelRecords: 0,
    subagents: 0,
    messages: 0,
    compactions: 0,
    betweenIssues: 0,
  };
  const fields = {
    command: "commands",
    model: "modelRecords",
    subagent: "subagents",
    compaction: "compactions",
  } as const;
  for (const group of groups) totals[fields[group.kind]] += group.count;
  totals.betweenIssues =
    db
      .query<{ n: number }, Bindings>(
        `${prefix}, ${betweenIssues(issuePeriods, messageEvents)} SELECT count(*) AS n FROM edges`
      )
      .get(bindings)?.n ?? 0;
  const { messages, ...activity } = messageActivity(
    db,
    window,
    prefix,
    bindings,
    bucketed,
    messageEvents
  );
  totals.messages = messages;
  return {
    totals,
    commands: groups
      .filter(({ kind }) => kind === "command")
      .map(({ name, count, timed, durationMs }) => ({ name, count, timed, durationMs }))
      .slice(0, 12),
    models: groups
      .filter(({ kind }) => kind === "model")
      .map(({ name, count, outputTokens }) => ({ name, count, outputTokens }))
      .slice(0, 12),
    ...activity,
  };
}

/** Summarizes events using the current writer transaction's issue periods. */
export function summarizePublishedEvents(
  db: Database,
  window: Window,
  project: string,
  generation: string
): EventSummary {
  const bindings: Bindings = { ...window };
  if (project) bindings.project = project;
  const prefix = `WITH member_periods AS (
    SELECT host, session_id, from_at, to_at FROM temp.agent_work_publish_issues
    WHERE from_at < $to AND to_at > $from ${project ? "AND project = $project" : ""}
  ), ${mergedPeriods}`;
  return summarizeEvents(db, window, prefix, bindings, "publish", generation);
}

export class AgentWorkRead {
  readonly receipt: Receipt;
  readonly focus: WorkSummary["focus"];
  private readonly members: Sql;
  private readonly prefix: string;
  private readonly issuePeriods: IssuePeriods;
  private readonly target: BroadTarget | null;
  private readonly hasMembers: boolean;

  constructor(
    private readonly db: Database,
    private readonly snapshot: SelectionRead,
    focus: Focus,
    evidenceSession?: Pick<EventPoint, "host" | "session">
  ) {
    const { receipt } = snapshot;
    const hasTables = db
      .query("SELECT 1 FROM sqlite_schema WHERE name = 'agent_work_generation'")
      .get();
    if (
      !hasTables ||
      !db.query("SELECT 1 FROM agent_work_generation WHERE id = ?").get(receipt.generation) ||
      !hasSessionSpans(db, receipt.generation)
    ) {
      throw new HttpError(503, "unavailable", "Agent work needs the next data refresh.", 5);
    }
    this.issuePeriods = preparedTargets(db, receipt.generation) ? "timeline" : "raw";
    this.target = null;
    if (this.issuePeriods === "timeline" && focus.issue === null && focus.session === null) {
      if (receipt.scope.kind === "project") this.target = ["project", receipt.scope.project];
      else if (receipt.scope.kind === "all") this.target = ["all", ""];
    }
    this.members =
      this.target === null
        ? memberScope(receipt.scope, snapshot, focus)
        : {
            sql: `member_periods AS (
        SELECT host, session_id, from_at, to_at FROM timeline_ties
        WHERE kind = $targetKind AND target = $target AND from_at < $to AND to_at > $from
      )`,
            bindings: {
              from: snapshot.from,
              to: snapshot.to,
              targetKind: this.target[0],
              target: this.target[1],
            },
          };
    this.prefix = `WITH ${this.members.sql}, ${
      this.target === null ? mergedPeriods : "periods AS (SELECT * FROM member_periods)"
    }`;
    const label = this.checkFocus(focus);
    this.focus = { ...focus, label };
    const coverageMembers =
      evidenceSession === undefined
        ? {
            sql: `WITH ${this.members.sql} SELECT host, session_id FROM member_periods`,
            bindings: this.members.bindings,
          }
        : {
            sql: "SELECT $host AS host, $session AS session_id WHERE $from < $to",
            bindings: evidenceSession,
          };
    const hosts = readHostCoverage(db, snapshot, coverageMembers);
    this.hasMembers = hosts.length > 0;
    this.receipt = {
      ...receipt,
      coverage: [...receipt.coverage, ...hosts],
    };
  }

  private checkFocus({ issue, experimentId, session }: Focus): string | null {
    const { scope } = this.snapshot.receipt;
    if (issue !== null && scope.kind !== "experiments") {
      const values = { ...this.snapshot.bindings, focusIssue: issue };
      const row = this.db
        .query<{ title: string | null }, Bindings>(
          `WITH ${this.snapshot.scoped} SELECT title FROM scoped WHERE issue_key = $focusIssue`
        )
        .get(values);
      if (!row)
        throw new HttpError(404, "issue_not_in_scope", "This issue is outside the selection.");
      if (session === null) return row.title;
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
    if (session === null) return null;
    const row = this.db
      .query<{ title: string | null }, Bindings>(
        `${this.prefix} SELECT max(title) AS title FROM member_periods HAVING count(*) > 0`
      )
      .get(this.members.bindings);
    if (!row)
      throw new HttpError(
        404,
        "session_not_in_scope",
        "This session is outside the selection or window."
      );
    return row.title;
  }

  summary(prepared?: EventSummary): WorkSummary {
    return {
      receipt: this.receipt,
      focus: this.focus,
      ...(prepared ??
        summarizeEvents(
          this.db,
          this.snapshot,
          this.prefix,
          this.members.bindings,
          this.issuePeriods,
          this.snapshot.receipt.generation
        )),
      modelClock: this.modelClock(),
    };
  }

  private modelClock(): NonNullable<WorkSummary["modelClock"]> {
    const { receipt, from, to } = this.snapshot;
    const { scope, generation } = receipt;
    const bindings = this.members.bindings;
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

  private eventEndpoint(peer = false) {
    const host = peer ? "peer_host" : "host";
    const session = peer ? "peer_session" : "session_id";
    const target = this.target === null ? "member_periods" : "timeline_ties";
    const selectTarget =
      this.target === null ? "" : "AND p.kind = $targetKind AND p.target = $target";
    return `EXISTS (
      SELECT 1 FROM ${target} p WHERE p.host = e.${host} AND p.session_id = e.${session}
        AND p.from_at <= e.at AND p.to_at > e.at ${selectTarget}
    )`;
  }

  /** Checks an exact evidence key inside the reader's selection transaction. */
  eventInScope({ host, session, at, id, section }: EventPoint): boolean {
    if (!this.hasMembers) return false;
    const cross = section === "between";
    const inbound = this.eventEndpoint();
    const endpoint = cross
      ? `(${inbound} OR ${this.eventEndpoint(true)}) AND ${directDelivery}
        AND ${onlyIssue("e.peer_host", "e.peer_session", "e.at", this.issuePeriods)}
          <> ${onlyIssue("e.host", "e.session_id", "e.at", this.issuePeriods)}`
      : inbound;
    const match = this.db
      .query<{ found: number }, Bindings>(`${this.prefix}
      SELECT 1 AS found FROM agent_work_events e
      WHERE e.host = $eventHost AND e.session_id = $eventSession AND e.at = $eventAt AND e.id = $eventId
        AND e.kind = $kind AND e.at >= $from AND e.at < $to AND ${endpoint}
    `)
      .get({
        ...this.members.bindings,
        eventHost: host,
        eventSession: session,
        eventAt: at,
        eventId: id,
        kind: cross ? "message" : section,
      });
    return match !== null;
  }

  events(
    { section, bucket, sender, name }: EventFilter,
    after: EventPosition | null,
    limit: number
  ): EventRow[] {
    if (!this.hasMembers) return [];
    const cross = section === "between";
    const bindings: Bindings = {
      ...this.members.bindings,
      limit,
      kind: cross ? "message" : section,
    };
    const ordered = this.target !== null;
    const filters = ["e.kind = $kind"];
    const sourceIssue = cross
      ? onlyIssue("e.peer_host", "e.peer_session", "e.at", this.issuePeriods)
      : "NULL";
    const targetIssue = onlyIssue("e.host", "e.session_id", "e.at", this.issuePeriods);
    if (ordered) {
      filters.push("e.at >= $from AND e.at < $to");
      const incoming = this.eventEndpoint();
      if (cross) {
        filters.push(directDelivery);
        filters.push(`(${incoming} OR ${this.eventEndpoint(true)})`);
        filters.push(`${sourceIssue} <> ${targetIssue}`);
      } else {
        filters.push(incoming);
      }
    }
    if (bucket) {
      filters.push("e.at >= $lower AND e.at < $upper");
      [bindings.lower, bindings.upper] = bucket;
    }
    if (sender !== null || name !== null) {
      filters.push("e.name = $name");
      bindings.name = sender ?? name;
    }
    if (after) {
      filters.push(
        "(e.at, e.host, e.session_id, e.id) < ($afterAt, $afterHost, $afterSession, $afterId)"
      );
      [bindings.afterAt, bindings.afterHost, bindings.afterSession, bindings.afterId] = after;
    }
    const where = `WHERE ${filters.join(" AND ")}`;
    const attributed = cross && !ordered;
    const evidenceIndex =
      ordered &&
      bindings.name !== undefined &&
      this.db
        .query("SELECT 1 FROM sqlite_schema WHERE name = 'agent_work_events_kind_name_at'")
        .get()
        ? "agent_work_events_kind_name_at"
        : "agent_work_events_kind_at";
    const selected = ordered
      ? `FROM agent_work_events e INDEXED BY ${evidenceIndex}`
      : cross
        ? "FROM edges a CROSS JOIN agent_work_events e USING (host, session_id, at, id)"
        : `FROM periods p CROSS JOIN ${eventsBySession} ON ${eventJoinColumns()}`;
    const memberTable =
      this.snapshot.receipt.scope.kind === "experiments" ? "experiment_memberships" : "memberships";
    return this.db
      .query<
        EventRow,
        Bindings
      >(`${this.prefix}${attributed ? `, ${betweenIssues(this.issuePeriods, messageEventTable(this.db))}` : ""}, page AS MATERIALIZED (
      SELECT e.id, e.at, e.kind, e.name, e.duration_ms, e.output_tokens, e.channel,
        e.host, e.session_id, e.peer_host, e.peer_session,
        ${attributed ? "a.sourceIssue, a.targetIssue" : `${sourceIssue} AS sourceIssue, ${cross ? targetIssue : "NULL"} AS targetIssue`}
      ${selected} ${where} ORDER BY e.at DESC, e.host DESC, e.session_id DESC, e.id DESC LIMIT $limit
    ), page_sessions AS MATERIALIZED (
      SELECT DISTINCT host, session_id FROM page
    ), titles AS MATERIALIZED (
      SELECT m.host, m.session_id, max(m.title) AS title
      FROM ${memberTable} m CROSS JOIN page_sessions USING (host, session_id)
      GROUP BY m.host, m.session_id
    ) SELECT id, at, ${cross ? "'between'" : "kind"} AS kind, name,
      duration_ms AS durationMs, output_tokens AS outputTokens, e.channel, e.host, e.session_id AS session,
      titles.title,
      peer_host AS peerHost, peer_session AS peerSession, sourceIssue,
      ${cross ? "targetIssue" : targetIssue} AS targetIssue
    FROM page e LEFT JOIN titles USING (host, session_id)
    ORDER BY e.at DESC, e.host DESC, e.session_id DESC, e.id DESC`)
      .all(bindings);
  }
}

export function presentEvent({ at, ...row }: EventRow): WorkEvent {
  return { ...row, at: iso(at), detail: null, result: null, before: null, after: null };
}
