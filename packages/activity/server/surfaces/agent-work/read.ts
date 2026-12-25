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
type EventRow = Omit<WorkEvent, "at" | "before" | "after"> & {
  at: number;
  beforeAt: number | null;
  beforeText: string | null;
  afterAt: number | null;
  afterText: string | null;
};
const quarterHour = 15 * 60_000;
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

function betweenIssues(issuePeriods: IssuePeriods) {
  return `delivery_keys AS (
    SELECT e.host, e.session_id, e.at, e.id FROM periods p CROSS JOIN ${eventsBySession}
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
  bucketMs: number
): Pick<EventSummary, "messageBuckets" | "peak" | "senders"> {
  const fromPeriods = `FROM periods p CROSS JOIN ${eventsBySession} ON ${eventJoinColumns()}
    WHERE e.kind = 'message'`;
  const messageRows = db
    .query<{ bucket: number; count: number }, Bindings>(`${prefix}
    SELECT (e.at - $from) / $bucket AS bucket, count(*) AS count ${fromPeriods} GROUP BY bucket
  `)
    .all({ ...bindings, bucket: bucketMs });
  const counts = new Map(messageRows.map(({ bucket, count }) => [bucket, count]));
  const messageBuckets = Array.from({ length: Math.ceil((to - from) / bucketMs) }, (_, i) => ({
    from: iso(from + i * bucketMs),
    to: iso(Math.min(to, from + (i + 1) * bucketMs)),
    count: counts.get(i) ?? 0,
  }));
  if (messageRows.length === 0) return { messageBuckets, peak: null, senders: [] };
  const senders = db
    .query<EventSummary["senders"][number], Bindings>(`${prefix}
    SELECT e.name, count(*) AS count ${fromPeriods}
    GROUP BY e.name ORDER BY count DESC, e.name LIMIT 12
  `)
    .all(bindings);
  const peak = db
    .query<{ at: number; sender: string; count: number }, Bindings>(`${prefix}, counts AS (
    SELECT e.at, e.name AS sender, count(*) OVER (
      PARTITION BY e.name ORDER BY e.at RANGE BETWEEN ${quarterHour - 1} PRECEDING AND CURRENT ROW
    ) AS count ${fromPeriods} AND e.name <> 'Unknown sender'
  ) SELECT at, sender, count FROM counts ORDER BY count DESC, at, sender LIMIT 1`)
    .get(bindings);
  if (!peak) return { messageBuckets, peak: null, senders };
  const lower = Math.max(from, peak.at + 1 - quarterHour);
  const upper = peak.at + 1;
  const recipients =
    db
      .query<{ n: number }, Bindings>(`${prefix}
    SELECT count(*) AS n FROM (SELECT DISTINCT e.host, e.session_id ${fromPeriods}
      AND e.name = $sender AND e.at >= $lower AND e.at < $upper)
  `)
      .get({ ...bindings, lower, upper, sender: peak.sender })?.n ?? 0;
  return {
    messageBuckets,
    senders,
    peak: { from: iso(lower), to: iso(upper), sender: peak.sender, count: peak.count, recipients },
  };
}

function summarizeEvents(
  db: Database,
  window: Window,
  prefix: string,
  bindings: Bindings,
  issuePeriods: IssuePeriods
): EventSummary {
  const groups = db
    .query<
      {
        kind: Exclude<Section, "between">;
        name: string;
        count: number;
        timed: number;
        durationMs: number | null;
        outputTokens: number | null;
      },
      Bindings
    >(`${prefix}
    SELECT e.kind, CASE WHEN e.kind IN ('command', 'model') THEN e.name ELSE '' END AS name,
      count(*) AS count, count(e.duration_ms) AS timed, sum(e.duration_ms) AS durationMs,
      sum(e.output_tokens) AS outputTokens
    FROM periods p CROSS JOIN ${eventsBySession} ON ${eventJoinColumns()}
    GROUP BY e.kind, 2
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
    message: "messages",
    compaction: "compactions",
  } as const;
  for (const group of groups) totals[fields[group.kind]] += group.count;
  totals.betweenIssues =
    db
      .query<{ n: number }, Bindings>(
        `${prefix}, ${betweenIssues(issuePeriods)} SELECT count(*) AS n FROM edges`
      )
      .get(bindings)?.n ?? 0;
  const bucketMs = Math.max(
    quarterHour,
    Math.ceil((window.to - window.from) / (168 * quarterHour)) * quarterHour
  );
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
    ...messageActivity(db, window, prefix, bindings, bucketMs),
  };
}

/** Summarizes events using the current writer transaction's issue periods. */
export function summarizePublishedEvents(
  db: Database,
  window: Window,
  project: string
): EventSummary {
  const bindings: Bindings = { ...window };
  if (project) bindings.project = project;
  const prefix = `WITH member_periods AS (
    SELECT host, session_id, from_at, to_at FROM temp.agent_work_publish_issues
    WHERE from_at < $to AND to_at > $from ${project ? "AND project = $project" : ""}
  ), ${mergedPeriods}`;
  return summarizeEvents(db, window, prefix, bindings, "publish");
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
    focus: Focus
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
    const hosts = readHostCoverage(db, snapshot, {
      sql: `WITH ${this.members.sql} SELECT host, session_id FROM member_periods`,
      bindings: this.members.bindings,
    });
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
          this.issuePeriods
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
      const inTarget = (host: string, session: string) => `EXISTS (
        SELECT 1 FROM timeline_ties p WHERE p.kind = $targetKind AND p.target = $target
          AND p.host = ${host} AND p.session_id = ${session} AND p.from_at <= e.at AND p.to_at > e.at
      )`;
      const incoming = inTarget("e.host", "e.session_id");
      if (cross) {
        filters.push(directDelivery);
        filters.push(`(${incoming} OR ${inTarget("e.peer_host", "e.peer_session")})`);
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
      >(`${this.prefix}${attributed ? `, ${betweenIssues(this.issuePeriods)}` : ""}, page AS MATERIALIZED (
      SELECT e.*, ${attributed ? "a.sourceIssue, a.targetIssue" : `${sourceIssue} AS sourceIssue, ${cross ? targetIssue : "NULL"} AS targetIssue`}
      ${selected} ${where} ORDER BY e.at DESC, e.host DESC, e.session_id DESC, e.id DESC LIMIT $limit
    ), page_sessions AS MATERIALIZED (
      SELECT DISTINCT host, session_id FROM page
    ), titles AS MATERIALIZED (
      SELECT m.host, m.session_id, max(m.title) AS title
      FROM ${memberTable} m CROSS JOIN page_sessions USING (host, session_id)
      GROUP BY m.host, m.session_id
    ) SELECT id, at, ${cross ? "'between'" : "kind"} AS kind, name, detail,
      duration_ms AS durationMs, output_tokens AS outputTokens, e.channel, e.host, e.session_id AS session,
      titles.title,
      peer_host AS peerHost, peer_session AS peerSession, sourceIssue,
      ${cross ? "targetIssue" : targetIssue} AS targetIssue,
      result, before_at AS beforeAt, before_text AS beforeText, after_at AS afterAt, after_text AS afterText
    FROM page e LEFT JOIN titles USING (host, session_id)
    ORDER BY e.at DESC, e.host DESC, e.session_id DESC, e.id DESC`)
      .all(bindings);
  }
}

export function presentEvent({
  at,
  beforeAt,
  beforeText,
  afterAt,
  afterText,
  ...row
}: EventRow): WorkEvent {
  return {
    ...row,
    at: iso(at),
    before:
      beforeAt === null || beforeText === null ? null : { at: iso(beforeAt), text: beforeText },
    after: afterAt === null || afterText === null ? null : { at: iso(afterAt), text: afterText },
  };
}
