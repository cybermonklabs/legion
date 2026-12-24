import type { Database } from "bun:sqlite";
import type { Receipt } from "../../../shared/contract";
import type { Summary, WorkStateDuration } from "../../../shared/timeline";
import { activityResolutionMs, workTimeParts } from "../../../shared/timeline";
import { HttpError } from "../../http";
import { type Bindings, iso, readHostCoverage, type SelectionRead } from "../../selection";

export const unrecordedRole = "(not recorded)";
const maxBuckets = 168;
export type Membership = {
  host: string;
  sessionId: string;
  title: string | null;
  startedAt: number;
  endedAt: number | null;
  evidence: string;
};
type Issue = {
  key: string;
  title: string | null;
  status: string | null;
  activityRank: number;
  sessionRank: number;
};
export type Mark = { id: string; at: number; kind: string; label: string; href: string | null };
type Measures = Omit<Summary["totals"], "issues"> & { buckets: number[] };
type CoverageCounts = {
  rowKey: string;
  sessions: number;
  partialWorkSessions: number;
  activityThrough: number | null;
};
type CoverageTarget =
  | { issue: string }
  | { issue: string; role: string }
  | { issue: string; host: string; sessionId: string };

const transcriptCoverage = `transcript_coverage AS (
  SELECT host, max(complete_through) AS transcript_through
  FROM coverage WHERE source = 'transcripts' GROUP BY host
)`;
const verifiedWorkCoverage = `verified_work_coverage AS (
  SELECT host, session_id, complete_through FROM session_work_coverage
  WHERE EXISTS (SELECT 1 FROM generation WHERE certified_generation_id = id)
)`;

export class TimelineRead {
  readonly bucketMs: number;
  private readonly bucketCount: number;
  private readonly scoped: string;
  private readonly bindings: Bindings;

  constructor(
    private readonly db: Database,
    private readonly selection: SelectionRead
  ) {
    const { from, to } = selection;
    this.bucketMs =
      Math.ceil((to - from) / (maxBuckets * activityResolutionMs)) * activityResolutionMs;
    this.bucketCount = Math.ceil((to - from) / this.bucketMs);
    this.bindings = { ...selection.bindings, bucket: this.bucketMs };
    this.scoped = selection.scoped;
  }

  private all<T>(sql: string, extra: Bindings = {}): T[] {
    return this.db.query<T, Bindings>(sql).all({ ...this.bindings, ...extra });
  }

  coverage(target?: CoverageTarget): Receipt {
    const { from, to, receipt } = this.selection;
    let filter = "";
    const values: Bindings = {};
    if (target !== undefined) {
      filter = " AND issue_key = $issue";
      values.issue = target.issue;
      if ("role" in target) {
        filter += " AND role IS $role";
        values.role = target.role === unrecordedRole ? null : target.role;
      } else if ("host" in target) {
        filter += " AND host = $host AND session_id = $sessionId";
        values.host = target.host;
        values.sessionId = target.sessionId;
      }
    }
    const hosts = this.all<{ host: string }>(
      `WITH ${this.scoped} SELECT DISTINCT host FROM memberships JOIN scoped USING (issue_key)
      WHERE ${overlap}${filter}`,
      values
    );
    const coverage = [
      ...receipt.coverage,
      ...readHostCoverage(
        this.db,
        to,
        hosts.map(({ host }) => host)
      ),
    ];
    if (to - from < activityResolutionMs) {
      coverage.push({
        source: "activity buckets",
        host: null,
        through: null,
        state: "partial",
        detail: "Density can miss activity in windows shorter than one minute.",
      });
    }
    return { ...receipt, coverage };
  }

  private metrics(population: string, values: Bindings, density: boolean): Map<string, Measures> {
    const base = `WITH RECURSIVE ${this.scoped}, ${verifiedWorkCoverage}, population AS (${population})`;
    const result = new Map<string, Measures>();
    for (const {
      rowKey,
      sessions,
      partialWorkSessions,
      activityThrough,
    } of this.all<CoverageCounts>(
      `${base}, ${transcriptCoverage}
      -- The last observed event is not proof that the session has ended.
      SELECT rowKey, count(*) AS sessions,
        count(*) FILTER (
          WHERE h.transcript_through IS NULL OR w.complete_through IS NULL OR w.complete_through < $to
        ) AS partialWorkSessions,
        CASE WHEN count(*) = count(h.transcript_through) THEN min(h.transcript_through) END AS activityThrough
      FROM population p LEFT JOIN transcript_coverage h USING (host)
      LEFT JOIN verified_work_coverage w USING (host, session_id)
      GROUP BY rowKey`,
      values
    )) {
      result.set(rowKey, {
        sessions,
        buckets: density ? Array<number>(this.bucketCount).fill(0) : [],
        timeByState: null,
        timeByPart: null,
        partialWorkSessions,
        activityThrough: activityThrough === null ? null : iso(activityThrough),
      });
    }
    if (density) {
      // Seek to the next bucket instead of sorting every recorded point. Each population row is one session.
      const firstPoint = (alias: "p" | "s", lower: string) => `(SELECT a.at FROM activity a
        WHERE a.host = ${alias}.host AND a.session_id = ${alias}.session_id AND a.at >= ${lower} AND a.at < $to
        ORDER BY a.at LIMIT 1)`;
      for (const row of this.all<{ rowKey: string; bucket: number; count: number }>(
        `${base},
        seen(rowKey, host, session_id, at) AS (
          SELECT p.rowKey, p.host, p.session_id, ${firstPoint("p", "$from")} FROM population p
          UNION ALL
          SELECT s.rowKey, s.host, s.session_id, ${firstPoint("s", "($from + ((s.at - $from) / $bucket + 1) * $bucket)")}
          FROM seen s WHERE s.at IS NOT NULL
        ) SELECT rowKey, (at - $from) / $bucket AS bucket, count(*) AS count
        FROM seen WHERE at IS NOT NULL GROUP BY rowKey, bucket`,
        values
      )) {
        const key = result.get(row.rowKey);
        if (key) key.buckets[row.bucket] = row.count;
      }
    }
    const stateTotals = new Map<string, WorkStateDuration[]>();
    for (const row of this.all<WorkStateDuration & { rowKey: string }>(
      `${base}, measured AS MATERIALIZED (
        SELECT p.rowKey, p.host, p.session_id, min($to, w.complete_through) AS work_to
        FROM population p JOIN verified_work_coverage w USING (host, session_id)
        WHERE w.complete_through > $from
      )
      SELECT p.rowKey, i.state, i.classifier, sum(min(i.end_at, p.work_to) - max(i.start_at, $from)) AS ms
      FROM measured p JOIN intervals i USING (host, session_id)
      WHERE i.start_at < p.work_to AND i.end_at > $from GROUP BY p.rowKey, i.state, i.classifier
      UNION ALL
      SELECT p.rowKey, i.state, NULL AS classifier,
        sum(min(i.end_at, p.work_to) - max(i.start_at, $from)) AS ms
      FROM measured p CROSS JOIN outside_intervals i USING (host, session_id)
      WHERE i.start_at < p.work_to AND i.end_at > $from GROUP BY p.rowKey, i.state`,
      values
    )) {
      const entries = stateTotals.get(row.rowKey);
      if (entries) entries.push(row);
      else stateTotals.set(row.rowKey, [row]);
    }
    for (const [key, entries] of stateTotals) {
      const measures = result.get(key);
      if (measures) {
        const raw = new Map<string, number>();
        for (const { state, ms } of entries) raw.set(state, (raw.get(state) ?? 0) + ms);
        measures.timeByState = Object.fromEntries(raw);
        measures.timeByPart = workTimeParts(entries);
      }
    }
    return result;
  }

  totals(density: boolean): { totals: Summary["totals"]; buckets: number[] } {
    const counts = this.all<{ count: number }>(
      `WITH ${this.scoped} SELECT count(*) AS count FROM scoped`
    );
    const measures = this.metrics(
      `SELECT '' AS rowKey, host, session_id
      FROM memberships JOIN scoped USING (issue_key) WHERE ${overlap}
      GROUP BY host, session_id`,
      {},
      density
    ).get("");
    const { buckets, ...totals } = measures ?? this.emptyMeasures(density);
    return { totals: { issues: counts[0]?.count ?? 0, ...totals }, buckets };
  }

  issues(after: [number, number, string] | null, limit: number): Issue[] {
    const [activity, sessions, key] = after ?? [
      Number.MIN_SAFE_INTEGER,
      Number.MIN_SAFE_INTEGER,
      "",
    ];
    return this.all<Issue>(
      `WITH ${this.scoped}
      SELECT issue_key AS key, title, status, activity_rank AS activityRank, session_rank AS sessionRank
      FROM scoped JOIN issue_ranks USING (issue_key)
      WHERE (activity_rank, session_rank, issue_key) > ($activity, $sessions, $key)
      ORDER BY activity_rank, session_rank, issue_key LIMIT $limit`,
      { activity, sessions, key, limit }
    );
  }

  issueMeasures(keys: string[]): Map<string, Measures> {
    return this.metrics(
      `SELECT m.issue_key AS rowKey, host, session_id
      FROM memberships m JOIN json_each($keys) k ON k.value = m.issue_key WHERE ${overlap}`,
      { keys: JSON.stringify(keys) },
      true
    );
  }

  issueMarks(keys: string[]): { key: string; bucket: number; kind: string }[] {
    return this.all(
      `SELECT DISTINCT issue_key AS key, (at - $from) / $bucket AS bucket, kind
      FROM markers JOIN json_each($keys) k ON k.value = issue_key
      WHERE at >= $from AND at < $to ORDER BY key, bucket, kind`,
      { keys: JSON.stringify(keys) }
    );
  }

  emptyMeasures(density = true): Measures {
    return {
      sessions: 0,
      buckets: density ? Array<number>(this.bucketCount).fill(0) : [],
      timeByState: null,
      timeByPart: null,
      partialWorkSessions: 0,
      activityThrough: this.selection.receipt.window.to,
    };
  }

  checkIssue(issue: string): void {
    if (
      this.all(`WITH ${this.scoped} SELECT 1 FROM scoped WHERE issue_key = $issue`, { issue })
        .length === 0
    ) {
      throw new HttpError(404, "issue_not_in_scope", "The issue is not in the selected scope.");
    }
  }

  roles(issue: string): Map<string, Measures> {
    return this.metrics(
      `SELECT COALESCE(role, $unknown) AS rowKey, host, session_id
      FROM memberships WHERE issue_key = $issue AND ${overlap} ORDER BY rowKey`,
      { issue, unknown: unrecordedRole },
      true
    );
  }

  sessions(
    issue: string,
    role: string,
    after: [number, string, string] | null,
    limit: number
  ): Membership[] {
    const [at, host, sessionId] = after ?? [Number.MIN_SAFE_INTEGER, "", ""];
    return this.all<Membership>(
      `SELECT host, session_id AS sessionId, title, started_at AS startedAt, ended_at AS endedAt, evidence
      FROM memberships WHERE issue_key = $issue AND role IS $role AND ${overlap}
      AND (started_at, host, session_id) > ($at, $host, $sessionId)
      ORDER BY started_at, host, session_id LIMIT $limit`,
      { issue, role: role === unrecordedRole ? null : role, at, host, sessionId, limit }
    );
  }

  sessionMeasures(rows: Membership[]): Map<string, Measures> {
    return this.metrics(
      `SELECT value AS rowKey, json_extract(value, '$[0]') AS host,
      json_extract(value, '$[1]') AS session_id
      FROM json_each($keys)`,
      {
        keys: JSON.stringify(rows.map(({ host, sessionId }) => [host, sessionId])),
      },
      true
    );
  }

  checkSession(issue: string, host: string, sessionId: string): void {
    if (
      this.all(
        `SELECT 1 FROM memberships WHERE issue_key = $issue AND host = $host AND session_id = $sessionId AND ${overlap}`,
        { issue, host, sessionId }
      ).length === 0
    ) {
      throw new HttpError(
        404,
        "session_not_in_scope",
        "The session is not in this issue and window."
      );
    }
  }

  markers(
    issue: string,
    host: string | null,
    sessionId: string | null,
    after: [number, string] | null,
    limit: number
  ): Mark[] {
    const [at, id] = after ?? [Number.MIN_SAFE_INTEGER, ""];
    return this.all<Mark>(
      `SELECT id, at, kind, label, href FROM markers WHERE issue_key = $issue
      AND at >= $from AND at < $to AND (at, id) > ($at, $id)
      ${host === null ? "" : "AND host = $host AND session_id = $sessionId"} ORDER BY at, id LIMIT $limit`,
      { issue, host, sessionId, at, id, limit }
    );
  }
}

const overlap = "started_at < $to AND (ended_at IS NULL OR ended_at > $from)";
