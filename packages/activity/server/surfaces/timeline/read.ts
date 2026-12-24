import type { Database } from "bun:sqlite";
import type { Receipt } from "../../../shared/contract";
import type { Summary, WorkStateDuration } from "../../../shared/timeline";
import { activityResolutionMs, workTimeParts } from "../../../shared/timeline";
import { HttpError } from "../../http";
import type { ReadModel } from "../../model";
import { type ActivityPointCache, readIndexedActivity } from "../../model/activity-index";
import { readWork, verifiedWorkCoverage } from "../../model/work-sums";
import {
  type Bindings,
  experimentScopeSql,
  iso,
  readHostCoverage,
  type SelectionRead,
} from "../../selection";
import { issueMembershipOverlap, preparedIssueDensity, timelineBucketMs } from "./prepared-density";
import {
  memberOverlap,
  type TargetKind,
  targetCounts,
  targetWork,
  tiedFrom,
  tiedPeriod,
  tiedTo,
} from "./target-work";

// Work counts while a session is tied to the row. `population` lists each row's sessions with
// their tied periods (`from_at`, `to_at`). Prepared target sums answer whole issues, experiments,
// projects and all projects; the population answers any other row, or a generation whose
// prepared sums are not written yet.
type WorkSource = {
  population: string;
  target?: { kind: TargetKind; targets: readonly string[]; rowKey?: string };
};

export const unrecordedRole = "(not recorded)";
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
type Measures = Omit<Summary["totals"], "issues" | "experiments"> & { buckets: number[] };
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
const workTimeRule: Receipt["coverage"][number] = {
  source: "work time",
  host: null,
  through: null,
  state: "complete",
  detail:
    "Work counts while a session is tied to the selected issue, experiment or project; a tie from a claim alone lasts the claim, other evidence ties the whole session.",
};

export class TimelineRead {
  readonly receipt: Receipt;
  readonly bucketMs: number;
  private readonly bucketCount: number;
  private readonly scoped: string;
  private readonly bindings: Bindings;
  private readonly db: Database;
  private readonly indexesReady: boolean;
  private readonly points?: ActivityPointCache;
  private readonly members: string;
  private readonly memberKey: "issue_key" | "experiment_id";
  private readonly selection: SelectionRead;

  constructor(model: ReadModel, selection: SelectionRead) {
    const { from, to } = selection;
    this.selection = selection;
    this.receipt = selection.receipt;
    this.db = model.db;
    this.indexesReady = model.hasTimelineIndexes(this.receipt.generation);
    this.points = model.activityPointsFor(this.receipt.generation);
    if (to - from < activityResolutionMs) {
      this.receipt.coverage.push({
        source: "activity buckets",
        host: null,
        through: null,
        state: "partial",
        detail: "Density can miss activity in windows shorter than one minute.",
      });
    }
    this.bucketMs = timelineBucketMs(from, to);
    this.bucketCount = Math.ceil((to - from) / this.bucketMs);
    const scope = this.receipt.scope;
    this.members =
      scope.kind === "experiments"
        ? "scoped_experiment_members"
        : `(SELECT * FROM memberships WHERE ${issueMembershipOverlap})`;
    this.memberKey = scope.kind === "experiments" ? "experiment_id" : "issue_key";
    if (scope.kind === "experiments") {
      if (!this.receipt.coverage.some(({ source }) => source === "experiment membership")) {
        throw new HttpError(
          503,
          "experiment_model_unavailable",
          "No experiment refresh has finished."
        );
      }
      const { members, bindings } = experimentScopeSql(scope, from, to);
      this.scoped = `${members}, scoped AS (SELECT DISTINCT experiment_id FROM scoped_experiment_members)`;
      this.bindings = { ...bindings, bucket: this.bucketMs };
    } else {
      this.scoped = selection.scoped;
      this.bindings = { ...selection.bindings, bucket: this.bucketMs };
    }
  }

  private all<T>(sql: string, extra: Bindings = {}): T[] {
    return this.db.query<T, Bindings>(sql).all({ ...this.bindings, ...extra });
  }

  coverage(target?: CoverageTarget): Receipt {
    let filter = "";
    const values: Bindings = {};
    if (target !== undefined) {
      filter = ` WHERE ${this.memberKey} = $group`;
      values.group = target.issue;
      if ("role" in target) {
        filter += " AND role IS $role";
        values.role = target.role === unrecordedRole ? null : target.role;
      } else if ("host" in target) {
        filter += " AND host = $host AND session_id = $sessionId";
        values.host = target.host;
        values.sessionId = target.sessionId;
      }
    }
    const coverage = readHostCoverage(this.db, this.selection, {
      sql: `WITH ${this.scoped} SELECT host, session_id FROM ${this.members} JOIN scoped USING (${this.memberKey})${filter}`,
      bindings: { ...this.bindings, ...values },
    });
    return {
      ...this.receipt,
      coverage: [...this.receipt.coverage, workTimeRule, ...coverage],
    };
  }

  private metrics(
    population: string,
    values: Bindings,
    density: boolean,
    work: WorkSource
  ): Map<string, Measures> {
    const base = `WITH RECURSIVE ${this.scoped}, population AS (${population})`;
    const bindings = { ...this.bindings, ...values };
    const result = new Map<string, Measures>();
    const { target } = work;
    const prepared =
      target &&
      targetCounts(
        this.db,
        this.receipt.generation,
        target.kind,
        target.targets,
        this.selection.from,
        this.selection.to
      )?.map((row) => (target.rowKey === undefined ? row : { ...row, rowKey: target.rowKey }));
    for (const { rowKey, sessions, partialWorkSessions, activityThrough } of prepared ??
      this.all<CoverageCounts>(
        `${base}, ${transcriptCoverage}, ${verifiedWorkCoverage}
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
      const issues = work.target?.kind === "issue" ? work.target.targets : undefined;
      const preparedDensity =
        issues &&
        preparedIssueDensity(
          this.db,
          this.receipt.generation,
          this.selection.from,
          this.selection.to,
          this.bucketMs,
          issues
        );
      // A prepared target lists its member sessions once each, without re-deriving the scope.
      const densityBase =
        prepared && target
          ? `WITH population AS (
              SELECT ${target.rowKey === undefined ? "target" : "$densityRowKey"} AS rowKey, host, session_id
              FROM timeline_target_members
              WHERE kind = $densityKind AND target IN (SELECT value FROM json_each($densityTargets))
                AND ${memberOverlap(target.kind)}
              GROUP BY target, host, session_id
            )`
          : base;
      const densityBindings =
        prepared && target
          ? {
              from: this.selection.from,
              to: this.selection.to,
              bucket: this.bucketMs,
              densityKind: target.kind,
              densityTargets: JSON.stringify(target.targets),
              ...(target.rowKey !== undefined && { densityRowKey: target.rowKey }),
            }
          : bindings;
      const activity =
        preparedDensity ??
        (this.indexesReady
          ? readIndexedActivity(this.db, densityBase, densityBindings, this.points)
          : this.all<{ rowKey: string; bucket: number; count: number }>(
              `${base},
        seen(rowKey, host, session_id, at) AS (
          SELECT p.rowKey, p.host, p.session_id, ${firstPoint("p", "$from")} FROM population p
          UNION ALL
          SELECT s.rowKey, s.host, s.session_id, ${firstPoint("s", "($from + ((s.at - $from) / $bucket + 1) * $bucket)")}
          FROM seen s WHERE s.at IS NOT NULL
        ) SELECT rowKey, (at - $from) / $bucket AS bucket, count(*) AS count
        FROM seen WHERE at IS NOT NULL GROUP BY rowKey, bucket`,
              values
            ));
      for (const row of activity) {
        const key = result.get(row.rowKey);
        if (key) key.buckets[row.bucket] = row.count;
      }
    }
    const stateTotals = new Map<string, WorkStateDuration[]>();
    const preparedWork =
      target &&
      targetWork(
        this.db,
        this.receipt.generation,
        target.kind,
        target.targets,
        this.selection.from,
        this.selection.to
      )?.map((row) => (target.rowKey === undefined ? row : { ...row, rowKey: target.rowKey }));
    const rows =
      preparedWork ??
      readWork(
        this.db,
        `WITH RECURSIVE ${this.scoped}, population AS (${work.population})`,
        bindings
      );
    for (const row of rows) {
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
    const scope = this.receipt.scope;
    const scopedMembers = `FROM ${this.members} m ${this.memberKey === "issue_key" ? "JOIN scoped USING (issue_key)" : ""}`;
    const measures = this.metrics(
      `SELECT '' AS rowKey, host, session_id ${scopedMembers} GROUP BY host, session_id`,
      {},
      density,
      {
        population: `SELECT '' AS rowKey, host, session_id, ${tiedFrom("m")} AS from_at,
          ${tiedTo("m")} AS to_at ${scopedMembers}`,
        target:
          scope.kind === "all"
            ? { kind: "all", targets: [""] }
            : scope.kind === "project"
              ? { kind: "project", targets: [scope.project], rowKey: "" }
              : undefined,
      }
    ).get("");
    const { buckets, ...totals } = measures ?? this.emptyMeasures(density);
    const count = counts[0]?.count ?? 0;
    return {
      totals:
        this.memberKey === "experiment_id"
          ? { issues: 0, experiments: count, ...totals }
          : { issues: count, ...totals },
      buckets,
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

  experiments(after: [string] | null, limit: number): string[] {
    return this.all<{ experiment_id: string }>(
      `WITH ${this.scoped} SELECT experiment_id FROM scoped WHERE experiment_id > $after ORDER BY experiment_id LIMIT $limit`,
      { after: after?.[0] ?? "", limit }
    ).map(({ experiment_id }) => experiment_id);
  }

  issueMeasures(keys: string[]): Map<string, Measures> {
    const kind = this.memberKey === "issue_key" ? "issue" : "experiment";
    return this.metrics(
      `SELECT m.${this.memberKey} AS rowKey, host, session_id
      FROM ${this.members} m JOIN json_each($keys) k ON k.value = m.${this.memberKey}`,
      { keys: JSON.stringify(keys) },
      true,
      {
        population: `SELECT m.${this.memberKey} AS rowKey, host, session_id,
          ${tiedFrom("m")} AS from_at, ${tiedTo("m")} AS to_at
          FROM ${this.members} m JOIN json_each($keys) k ON k.value = m.${this.memberKey}`,
        target: { kind, targets: keys },
      }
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
    const experimentFrontier =
      this.memberKey === "experiment_id"
        ? this.all<{ frontier: number | null }>(`
          SELECT CASE WHEN count(*) = 2 AND count(imports.complete_through) = 2
            THEN min(imports.complete_through) END AS frontier
          FROM coverage membership LEFT JOIN coverage imports
            ON imports.source = 'transcripts' AND imports.host = membership.host
          WHERE membership.source IN ('experiment membership', 'legacy trial membership')
        `)[0]?.frontier
        : undefined;
    return {
      sessions: 0,
      buckets: density ? Array<number>(this.bucketCount).fill(0) : [],
      timeByState: null,
      timeByPart: null,
      partialWorkSessions: 0,
      activityThrough:
        this.memberKey !== "experiment_id"
          ? this.receipt.window.to
          : experimentFrontier == null
            ? null
            : iso(experimentFrontier),
    };
  }

  checkIssue(issue: string): void {
    if (
      this.all(`WITH ${this.scoped} SELECT 1 FROM scoped WHERE ${this.memberKey} = $issue`, {
        issue,
      }).length === 0
    ) {
      if (this.memberKey === "experiment_id")
        throw new HttpError(
          404,
          "experiment_not_in_scope",
          "The experiment is not in the selected scope."
        );
      throw new HttpError(404, "issue_not_in_scope", "The issue is not in the selected scope.");
    }
  }

  roles(issue: string): Map<string, Measures> {
    return this.metrics(
      `SELECT COALESCE(role, $unknown) AS rowKey, host, session_id
      FROM ${this.members} WHERE ${this.memberKey} = $issue ORDER BY rowKey`,
      { issue, unknown: unrecordedRole },
      true,
      {
        population: `SELECT COALESCE(role, $unknown) AS rowKey, host, session_id,
          ${tiedFrom("m")} AS from_at, ${tiedTo("m")} AS to_at
          FROM ${this.members} m WHERE ${this.memberKey} = $issue`,
      }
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
      `WITH ${this.scoped}
      SELECT host, session_id AS sessionId, title, started_at AS startedAt, ended_at AS endedAt, evidence
      FROM ${this.members} WHERE ${this.memberKey} = $issue AND role IS $role
      AND (started_at, host, session_id) > ($at, $host, $sessionId)
      ORDER BY started_at, host, session_id LIMIT $limit`,
      { issue, role: role === unrecordedRole ? null : role, at, host, sessionId, limit }
    );
  }

  sessionMeasures(rows: Membership[]): Map<string, Measures> {
    // A session's measures cover the period it is tied to the issue it is listed under.
    const key = `json_array(json_extract(value, '$[0]'), json_extract(value, '$[1]'))`;
    return this.metrics(
      `SELECT ${key} AS rowKey, json_extract(value, '$[0]') AS host,
      json_extract(value, '$[1]') AS session_id
      FROM json_each($keys)`,
      {
        keys: JSON.stringify(
          rows.map(({ host, sessionId, startedAt, endedAt, evidence }) => [
            host,
            sessionId,
            ...tiedPeriod(JSON.parse(evidence), startedAt, endedAt),
          ])
        ),
      },
      true,
      {
        population: `SELECT ${key} AS rowKey, json_extract(value, '$[0]') AS host,
          json_extract(value, '$[1]') AS session_id, json_extract(value, '$[2]') AS from_at,
          json_extract(value, '$[3]') AS to_at
          FROM json_each($keys)`,
      }
    );
  }

  checkSession(issue: string, host: string, sessionId: string): void {
    if (
      this.all(
        `WITH ${this.scoped}
        SELECT 1 FROM ${this.members} WHERE ${this.memberKey} = $issue AND host = $host AND session_id = $sessionId`,
        { issue, host, sessionId }
      ).length === 0
    ) {
      throw new HttpError(
        404,
        "session_not_in_scope",
        "The session is not in this row and window."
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
