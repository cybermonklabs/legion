import type { Database } from "bun:sqlite";
import type { Receipt, Selection } from "../../../shared/contract";
import type { Summary } from "../../../shared/timeline";
import { activityResolutionMs } from "../../../shared/timeline";
import { HttpError } from "../../http";
import type { ReadModel } from "../../model";

export const unrecordedRole = "(not recorded)";
const maxBuckets = 168;
type Bindings = Record<string, number | string | null>;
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
type Measures = { sessions: number; buckets: number[]; work: Record<string, number> | null };

export function iso(ms: number): string {
  return new Date(ms).toISOString();
}

export class TimelineRead {
  readonly receipt: Receipt;
  readonly bucketMs: number;
  readonly observedAt: number;
  private readonly bucketCount: number;
  private readonly scoped: string;
  private readonly bindings: Bindings;
  private readonly db: Database;

  constructor(model: ReadModel, selection: Selection, expectedGeneration: string | undefined) {
    const generation = model.current();
    if (!generation)
      throw new HttpError(503, "model_unavailable", model.failure() ?? "No refresh has finished.");
    if (expectedGeneration !== undefined && expectedGeneration !== generation.id) {
      throw new HttpError(409, "stale_generation", "The data changed. Reload the Timeline.");
    }
    const requestedFrom = Date.parse(selection.window.from);
    const requestedTo = Date.parse(selection.window.to);
    const from = Math.max(requestedFrom, generation.from);
    const to = Math.min(requestedTo, generation.to);
    if (from >= to) {
      throw new HttpError(
        416,
        "window_unavailable",
        `The read model covers ${iso(generation.from)} to ${iso(generation.to)}.`
      );
    }
    this.db = model.db;
    this.observedAt = generation.observedAt;
    const coverage: Receipt["coverage"] = this.db
      .query<
        {
          source: string;
          host: string | null;
          through: number | null;
          state: Receipt["coverage"][number]["state"];
          detail: string | null;
          complete_through: number | null;
          versions: string | null;
        },
        []
      >(`SELECT c.*, v.versions FROM coverage c
      LEFT JOIN classifier_coverage v ON c.host = v.host AND c.source = 'intervals'
      ORDER BY c.source, c.host`)
      .all()
      .map<Receipt["coverage"][number]>(
        ({ through, complete_through, state, versions, detail, ...row }) => ({
          ...row,
          through: through === null ? null : iso(through),
          state:
            state === "unknown"
              ? state
              : complete_through !== null && complete_through >= to
                ? "complete"
                : "partial",
          detail:
            versions === null
              ? detail
              : `${detail === null ? "" : `${detail} `}Classifier versions in this generation: ${versions}.`,
        })
      );
    const clipped = from !== requestedFrom || to !== requestedTo;
    coverage.push({
      source: "read model",
      host: null,
      through: iso(generation.to),
      state: clipped ? "partial" : "complete",
      detail: clipped ? `The available window is ${iso(from)} to ${iso(to)}.` : null,
    });
    if (to - from < activityResolutionMs) {
      coverage.push({
        source: "activity buckets",
        host: null,
        through: null,
        state: "partial",
        detail: "Density can miss activity in windows shorter than one minute.",
      });
    }
    const { scope } = selection;
    this.receipt = {
      scope,
      window: { from: iso(from), to: iso(to) },
      label:
        scope.kind === "roots"
          ? scope.roots.join(" + ")
          : scope.kind === "project"
            ? scope.project
            : "All projects",
      generation: generation.id,
      publishedAt: iso(generation.publishedAt),
      refreshError: generation.refreshError,
      coverage,
    };
    this.bucketMs =
      Math.ceil((to - from) / (maxBuckets * activityResolutionMs)) * activityResolutionMs;
    this.bucketCount = Math.ceil((to - from) / this.bucketMs);
    this.bindings = { from, to, bucket: this.bucketMs };
    let filter = "";
    if (scope.kind === "project") {
      filter = "WHERE project = $project";
      this.bindings.project = scope.project;
    } else if (scope.kind === "roots") {
      filter = `WHERE issue_key IN (
        SELECT value FROM json_each($roots)
        UNION SELECT issue_key FROM issue_ancestors WHERE ancestor IN (
          SELECT issues.issue_key FROM issues JOIN json_each($roots) root ON root.value = issues.issue_key
        )
      )`;
      this.bindings.roots = JSON.stringify(scope.roots);
    }
    this.scoped = `scoped AS (SELECT issue_key, title, status FROM issues ${filter})`;
  }

  private all<T>(sql: string, extra: Bindings = {}): T[] {
    return this.db.query<T, Bindings>(sql).all({ ...this.bindings, ...extra });
  }

  private metrics(population: string, values: Bindings, density: boolean): Map<string, Measures> {
    const base = `WITH RECURSIVE ${this.scoped}, population AS (${population})`;
    const result = new Map<string, Measures>();
    for (const { rowKey, sessions } of this.all<{ rowKey: string; sessions: number }>(
      `${base}
      SELECT rowKey, count(*) AS sessions FROM population GROUP BY rowKey`,
      values
    )) {
      result.set(rowKey, {
        sessions,
        buckets: density ? Array<number>(this.bucketCount).fill(0) : [],
        work: null,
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
    const work = new Map<string, [string, number][]>();
    for (const row of this.all<{ rowKey: string; state: string; ms: number }>(
      `${base}, measured AS MATERIALIZED (
        SELECT p.* FROM population p WHERE EXISTS (
          SELECT 1 FROM coverage c WHERE c.source = 'intervals' AND c.host = p.host AND c.complete_through >= $to
        )
      )
      SELECT p.rowKey, i.state, sum(min(i.end_at, $to) - max(i.start_at, $from)) AS ms
      FROM measured p JOIN intervals i USING (host, session_id)
      WHERE i.start_at < $to AND i.end_at > $from GROUP BY p.rowKey, i.state
      UNION ALL
      SELECT p.rowKey, 'outside_classifier' AS state, sum(min(i.end_at, $to) - max(i.start_at, $from)) AS ms
      FROM measured p CROSS JOIN outside_intervals i USING (host, session_id)
      WHERE i.start_at < $to AND i.end_at > $from GROUP BY p.rowKey`,
      values
    )) {
      const entries = work.get(row.rowKey);
      if (entries) entries.push([row.state, row.ms]);
      else work.set(row.rowKey, [[row.state, row.ms]]);
    }
    for (const [key, entries] of work) {
      const measures = result.get(key);
      if (measures) measures.work = Object.fromEntries(entries);
    }
    return result;
  }

  totals(density: boolean): { totals: Summary["totals"]; buckets: number[] } {
    const counts = this.all<{ count: number }>(
      `WITH ${this.scoped} SELECT count(*) AS count FROM scoped`
    );
    const measures = this.metrics(
      `SELECT DISTINCT '' AS rowKey, host, session_id
      FROM memberships JOIN scoped USING (issue_key) WHERE ${overlap}`,
      {},
      density
    ).get("");
    return {
      totals: {
        issues: counts[0]?.count ?? 0,
        sessions: measures?.sessions ?? 0,
        work: measures?.work ?? null,
      },
      buckets: measures?.buckets ?? (density ? Array<number>(this.bucketCount).fill(0) : []),
    };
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

  emptyMeasures(): Measures {
    return { sessions: 0, buckets: Array<number>(this.bucketCount).fill(0), work: null };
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
      json_extract(value, '$[1]') AS session_id FROM json_each($keys)`,
      { keys: JSON.stringify(rows.map(({ host, sessionId }) => [host, sessionId])) },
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

const overlap = "started_at < $to AND (started_at >= $from OR ended_at > $from)";
