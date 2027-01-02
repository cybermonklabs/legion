import type { Database } from "bun:sqlite";
import {
  issueTimelineVisibilitySource,
  observationUtcCoverageSource,
  type Receipt,
} from "../../../shared/contract";
import { sessionMembershipGapReason } from "../../../shared/session-membership";
import type {
  IssueHours,
  MarkerAuthor,
  MarkerFilter,
  Summary,
  WorkStateDuration,
} from "../../../shared/timeline";
import {
  activityResolutionMs,
  finishedIssueStatus,
  markerLabelCharacters,
  workTimeParts,
} from "../../../shared/timeline";
import { HttpError } from "../../http";
import { type ReadModel, surfacePreparation } from "../../model";
import { type ActivityPointCache, readIndexedActivity } from "../../model/activity-index";
import {
  issueTimelineCheckpoint,
  issueTimelineMarkerTable,
  issueTimelineProjects,
  issueTimelineVisibility,
} from "../../model/issue-timeline";
import { belongingPeriods, sessionSpans } from "../../model/session-spans";
import {
  currentWorkHistory,
  readWork,
  remeasurementOverlaps,
  transcriptCoverage,
  verifiedWorkCoverage,
  type Work,
  workCutoffSql,
  workIncomplete,
} from "../../model/work-sums";
import {
  type Bindings,
  experimentScopeSql,
  idleHostMs,
  iso,
  markSurfaceAge,
  readHostCoverage,
  readProjectWorkFall,
  type SelectionRead,
} from "../../selection";
import { preparedIssueDensity, timelineBucketMs } from "./prepared-density";
import { timelineSurface } from "./storage";
import {
  effortByKey,
  preparedTargets,
  storedEffort,
  storedRoleEffort,
  type TargetKind,
  targetWork,
  unrecordedRole,
} from "./target-work";

/** The rule that every Timeline count, density and work sum follows, for a person to read. */
export const workRule =
  "Each session's work counts once in each issue, experiment and project that the session belongs to, and once in each total. " +
  "A session belongs from its first recorded event to its last. " +
  "When a claim is the only reason that a session belongs to an issue, it belongs only from the claim to the release.";

// Every number of a row reads one population: the row's sessions with the periods in which they
// belong to it (`rowKey, host, session_id, from_at, to_at`). Whole issues, experiments, projects
// and all projects read the periods prepared at publish. A root set combines the prepared
// issue periods. Other rows and reads without current preparation compute the periods as needed.
type Population = {
  sql: string;
  values: Bindings;
  target?: { kind: TargetKind; targets: readonly string[]; rowKey?: string };
};

export { unrecordedRole };
/** A session row: `startedAt` and `endedAt` bound the session's recorded time in the generation. */
export type Membership = {
  host: string;
  sessionId: string;
  title: string | null;
  startedAt: number;
  endedAt: number;
  evidence: string;
  workBeingMeasuredAgain?: true;
};
type Issue = {
  key: string;
  title: string | null;
  status: string | null;
  /** Active effort (model and tools) in the window, in milliseconds: the page's order. */
  effort: number;
};

function highestEffortFirst(
  a: { key: string; effort: number },
  b: { key: string; effort: number }
) {
  return b.effort - a.effort || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0);
}

/** The rows after `after` in effort order (highest first, then the key), at most `limit`. */
function afterPosition<T extends { key: string; effort: number }>(
  rows: readonly T[],
  after: readonly [number, string] | null,
  limit: number
): T[] {
  const start =
    after === null
      ? 0
      : rows.findIndex(
          ({ effort, key }) => effort < after[0] || (effort === after[0] && key > after[1])
        );
  return start < 0 ? [] : rows.slice(start, start + limit);
}
export type Mark = {
  id: string;
  at: number;
  kind: string;
  label: string;
  href: string | null;
  truncated?: true;
  author: MarkerAuthor | null;
};
type MarkRow = Omit<Mark, "author"> & {
  host: string | null;
  sessionId: string | null;
  actorKind: string | null;
  actorId: string | null;
  authorHost: string | null;
  authorRole: string | null;
};

const personActor = "user";
const sessionActor = "session";
const markerFilterSql: Record<MarkerFilter, string> = {
  all: "",
  comments: `AND kind = 'comment.created' AND actor_kind = '${personActor}' AND actor_id <> ''`,
  status: "AND kind IN ('issue.created', 'issue.updated', 'issue.closed')",
  asks: "AND kind GLOB 'ask.*'",
};

function markAuthor(row: MarkRow): MarkerAuthor | null {
  if (row.kind === "compaction" && row.host && row.sessionId)
    return {
      kind: "agent",
      host: row.host,
      sessionId: row.sessionId,
      role: row.authorRole || null,
    };
  if (!row.actorId) return null;
  if (row.actorKind === personActor) return { kind: "person", name: row.actorId };
  if (row.actorKind === sessionActor)
    return {
      kind: "agent",
      host: row.authorHost || null,
      sessionId: row.actorId,
      role: row.authorRole || null,
    };
  return null;
}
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

const inWindow = "from_at < $to AND to_at > $from";

/** Work coverage by host for the distinct sessions in each row of the `population` CTE. */
export function workCoverageByHost(spans: string) {
  return `${transcriptCoverage}, ${verifiedWorkCoverage}, present AS (
    SELECT DISTINCT rowKey, host, session_id FROM population WHERE ${inWindow}
  ), hosts AS (
    SELECT p.rowKey, p.host, count(*) AS sessions,
      count(*) FILTER (WHERE ${workIncomplete}) AS unmeasured
    FROM present p LEFT JOIN verified_work_coverage w USING (host, session_id)
      LEFT JOIN ${spans} s USING (host, session_id)
    GROUP BY p.rowKey, p.host
  ), work_coverage_by_host AS (
    -- A host with no confirmed transcript cutoff marks each of its sessions incomplete.
    SELECT rowKey, host, sessions, transcript_through,
      CASE WHEN transcript_through IS NULL THEN sessions ELSE unmeasured END AS partialWorkSessions
    FROM hosts LEFT JOIN transcript_coverage USING (host)
  )`;
}

const sessionKeys = "SELECT value ->> '$[0]', value ->> '$[1]' FROM json_each($keys)";

export class TimelineRead {
  readonly receipt: Receipt;
  readonly bucketMs: number;
  readonly visibilityRevision: string;
  private readonly bucketCount: number;
  private readonly scoped: string;
  private readonly bindings: Bindings;
  private readonly db: Database;
  /** The generation's session spans; reading them refuses a generation whose spans are stale. */
  private readonly spans: string;
  private readonly indexesReady: boolean;
  private preparedRows?: boolean;
  private readonly points?: ActivityPointCache;
  private readonly memberTable: "memberships" | "experiment_memberships";
  private readonly memberKey: "issue_key" | "experiment_id";
  private readonly selection: SelectionRead;
  private readonly markerTable: string;
  private readonly issueVisibilityCertified: boolean;

  constructor(
    model: ReadModel,
    selection: SelectionRead,
    private readonly visibilityIssue?: string
  ) {
    const { from, to } = selection;
    this.selection = selection;
    this.receipt = {
      ...selection.receipt,
      coverage: selection.receipt.coverage.filter(
        ({ source }) =>
          source !== issueTimelineVisibilitySource && source !== observationUtcCoverageSource
      ),
      workRule,
    };
    // Says on every Timeline page when its own rows are older than the generation, or when a
    // fill in parts does not reach the start of the window yet.
    markSurfaceAge(this.receipt, surfacePreparation(model.db, timelineSurface), from);
    this.db = model.db;
    this.markerTable = issueTimelineMarkerTable(this.db);
    const issueScope = this.receipt.scope.kind !== "experiments";
    this.issueVisibilityCertified =
      issueScope && issueTimelineCheckpoint(this.db)?.observedAt === selection.observedAt;
    const visibility = issueScope ? this.readIssueVisibility(visibilityIssue) : null;
    this.visibilityRevision = visibility?.held ? visibility.revision : "";
    const issueCoverage = visibility && this.issueVisibilityCoverage(visibility.held);
    if (issueCoverage) this.receipt.coverage.push(issueCoverage);
    const observedAt = iso(selection.observedAt);
    const utcProof = selection.receipt.coverage.find(
      ({ source, host, through, state }) =>
        source === observationUtcCoverageSource &&
        host === null &&
        state === "complete" &&
        through === observedAt
    );
    this.receipt.coverage.push(
      utcProof ?? {
        source: observationUtcCoverageSource,
        host: null,
        through: null,
        state: "unknown",
        code: "utc_unbound",
        detail: "No trusted UTC clock bound is available for this observation.",
      }
    );
    // Every count reads session spans, also with prepared rows (the incomplete-work check reads
    // each session's end), so the read refuses stale spans before it reads anything else.
    this.spans = sessionSpans(this.db, this.receipt.generation);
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
    this.memberTable = scope.kind === "experiments" ? "experiment_memberships" : "memberships";
    this.memberKey = scope.kind === "experiments" ? "experiment_id" : "issue_key";
    if (scope.kind === "experiments") {
      if (!this.receipt.coverage.some(({ source }) => source === "experiment membership")) {
        throw new HttpError(
          503,
          "experiment_model_unavailable",
          "No experiment refresh has finished."
        );
      }
      const { members, bindings } = experimentScopeSql(
        this.db,
        this.receipt.generation,
        scope,
        from,
        to
      );
      this.scoped = `${members}, scoped AS (SELECT DISTINCT experiment_id FROM scoped_experiment_members)`;
      this.bindings = { ...bindings, bucket: this.bucketMs };
    } else {
      this.scoped = selection.scoped;
      this.bindings = { ...selection.bindings, bucket: this.bucketMs };
    }
  }

  /** Whether the prepared target periods and sums describe this generation and cover the window:
   * while a fill in parts is not complete, an earlier window is read from the core tables. */
  private get prepared(): boolean {
    this.preparedRows ??=
      this.db
        .query(
          "SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'timeline_work_generation'"
        )
        .get() !== null && preparedTargets(this.db, this.receipt.generation, this.selection.from);
    return this.preparedRows;
  }

  private all<T>(sql: string, extra: Bindings = {}): T[] {
    return this.db.query<T, Bindings>(sql).all({ ...this.bindings, ...extra });
  }

  /** Membership rows that match `filter`, one for each period in which its session belongs. */
  private members(filter: string): string {
    return belongingPeriods(
      this.db,
      this.receipt.generation,
      `SELECT * FROM ${this.memberTable} WHERE ${filter}`,
      this.memberKey === "issue_key" ? "issue" : "experiment"
    );
  }

  private targets(kind: TargetKind, targets: readonly string[], rowKey?: string): Population {
    return {
      sql: `SELECT ${rowKey === undefined ? "target" : "$tieRowKey"} AS rowKey, host, session_id, from_at, to_at
        FROM timeline_ties WHERE kind = $tieKind AND target IN (SELECT value FROM json_each($tieTargets))`,
      values: {
        tieKind: kind,
        tieTargets: JSON.stringify(targets),
        ...(rowKey !== undefined && { tieRowKey: rowKey }),
      },
      target: { kind, targets, rowKey },
    };
  }

  private scopePopulation(): Population {
    const scope = this.receipt.scope;
    if (scope.kind === "all" && this.prepared) return this.targets("all", [""]);
    if (scope.kind === "project" && this.prepared)
      return this.targets("project", [scope.project], "");
    if (scope.kind === "roots" && this.prepared) {
      return {
        sql: `SELECT '' AS rowKey, t.host, t.session_id, t.from_at, t.to_at
          FROM scoped s CROSS JOIN timeline_ties t
          ON t.kind = 'issue' AND t.target = s.issue_key`,
        values: {},
      };
    }
    return {
      sql:
        scope.kind === "experiments"
          ? "SELECT '' AS rowKey, host, session_id, from_at, to_at FROM scoped_experiment_members"
          : `SELECT '' AS rowKey, host, session_id, from_at, to_at
            FROM (${this.members("issue_key IN (SELECT issue_key FROM scoped)")})`,
      values: {},
    };
  }

  private rowPopulation(keys: readonly string[]): Population {
    if (this.prepared)
      return this.targets(this.memberKey === "issue_key" ? "issue" : "experiment", keys);
    return {
      sql: `SELECT ${this.memberKey} AS rowKey, host, session_id, from_at, to_at
        FROM (${this.members(`${this.memberKey} IN (SELECT value FROM json_each($keys))`)})`,
      values: { keys: JSON.stringify(keys) },
    };
  }

  private rolePopulation(issue: string, roles?: readonly string[]): Population {
    const listed =
      roles === undefined
        ? ""
        : " AND coalesce(role, $unknown) IN (SELECT value FROM json_each($roles))";
    return {
      sql: `SELECT coalesce(role, $unknown) AS rowKey, host, session_id, from_at, to_at
        FROM (${this.members(`${this.memberKey} = $issue${listed}`)})`,
      values: {
        issue,
        unknown: unrecordedRole,
        ...(roles !== undefined && { roles: JSON.stringify(roles) }),
      },
    };
  }

  private sessionPopulation(issue: string, sessions: readonly [string, string][]): Population {
    return {
      sql: `SELECT json_array(host, session_id) AS rowKey, host, session_id, from_at, to_at
        FROM (${this.members(`${this.memberKey} = $issue AND (host, session_id) IN (${sessionKeys})`)})`,
      values: { issue, keys: JSON.stringify(sessions) },
    };
  }

  private readIssueVisibility(issue?: string) {
    const { scope } = this.receipt;
    const active = issueTimelineVisibility(this.db);
    if (!active.held) return active;
    const projects = issueTimelineProjects(
      this.db,
      `WITH ${this.selection.scoped}, selected AS (
        SELECT issue_key FROM scoped ${issue === undefined ? "" : "WHERE issue_key = $visibilityIssue"}
      )`,
      { ...this.selection.bindings, ...(issue !== undefined && { visibilityIssue: issue }) },
      issue === undefined && scope.kind === "project" ? scope.project : undefined
    );
    return issueTimelineVisibility(this.db, projects);
  }

  private issueVisibilityCoverage(held: boolean): Receipt["coverage"][number] | null {
    if (!held && this.issueVisibilityCertified) return null;
    return {
      source: issueTimelineVisibilitySource,
      host: null,
      through: null,
      state: "unknown",
      code: held ? "visibility_proof_lost" : "no_coverage_record",
      detail: held
        ? "Activity cannot prove visibility for some saved stage visits or pull openings. The marks are withheld."
        : "Visibility of stage visits and historical pull openings is unknown at this observation. This snapshot has no certified visibility checkpoint.",
    };
  }

  coverage(target?: CoverageTarget): Receipt {
    let population = this.scopePopulation();
    let filter = "";
    if (target !== undefined) {
      if ("host" in target) {
        population = this.sessionPopulation(target.issue, [[target.host, target.sessionId]]);
      } else if ("role" in target) {
        population = this.rolePopulation(target.issue);
        filter = " AND rowKey = $role";
        population.values.role = target.role;
      } else {
        population = this.rowPopulation([target.issue]);
      }
    }
    const periods = `WITH ${this.scoped}, population AS (${population.sql})
      SELECT host, session_id, from_at, to_at FROM population WHERE ${inWindow}${filter}`;
    const coverage = readHostCoverage(this.db, this.selection, {
      sql: `SELECT host, session_id FROM (${periods})`,
      periods,
      bindings: { ...this.bindings, ...population.values },
    });
    const targetCoverage =
      this.receipt.scope.kind !== "experiments" &&
      target !== undefined &&
      target.issue !== this.visibilityIssue
        ? this.issueVisibilityCoverage(this.readIssueVisibility(target.issue).held)
        : undefined;
    return {
      ...this.receipt,
      coverage: [
        ...(targetCoverage === undefined
          ? this.receipt.coverage
          : [
              ...this.receipt.coverage.filter(
                ({ source }) => source !== issueTimelineVisibilitySource
              ),
              ...(targetCoverage ? [targetCoverage] : []),
            ]),
        ...coverage,
        ...(target === undefined ? readProjectWorkFall(this.db, this.selection) : []),
      ],
    };
  }

  private metrics(
    { sql, values, target }: Population,
    density: boolean,
    work?: readonly Work[]
  ): Map<string, Measures> {
    const base = `WITH RECURSIVE ${this.scoped}, population AS (${sql})`;
    const bindings = { ...this.bindings, ...values };
    const cutoff = workCutoffSql(this.spans, idleHostMs);
    const result = new Map<string, Measures>();
    for (const {
      rowKey,
      sessions,
      partialWorkSessions,
      activityThrough,
    } of this.all<CoverageCounts>(
      `${base}, ${workCoverageByHost(this.spans)}, ${cutoff.idleHosts}
      SELECT rowKey, sum(sessions) AS sessions, sum(partialWorkSessions) AS partialWorkSessions,
        ${cutoff.activityThrough} AS activityThrough
      FROM work_coverage_by_host LEFT JOIN idle_hosts i USING (host)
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
    const asRow = <T extends { rowKey: string }>(row: T) =>
      target?.rowKey === undefined ? row : { ...row, rowKey: target.rowKey };
    if (density) {
      const preparedDensity =
        target?.kind === "issue"
          ? preparedIssueDensity(
              this.db,
              this.receipt.generation,
              this.selection.from,
              this.selection.to,
              this.bucketMs,
              target.targets
            )
          : undefined;
      // Seek to the next bucket instead of sorting every recorded point. A session counts once in
      // a bucket, also with several periods in one row.
      const firstPoint = (lower: string) => `(SELECT a.at FROM activity a
        WHERE a.host = s.host AND a.session_id = s.session_id AND a.at >= ${lower} AND a.at < s.hi
        ORDER BY a.at LIMIT 1)`;
      const activity =
        preparedDensity ??
        (this.indexesReady
          ? readIndexedActivity(this.db, base, bindings, this.points)
          : this.all<{ rowKey: string; bucket: number; count: number }>(
              `${base},
              periods AS (
                SELECT rowKey, host, session_id, max(from_at, $from) AS lo, min(to_at, $to) AS hi
                FROM population WHERE ${inWindow}
              ),
              seen(rowKey, host, session_id, hi, at) AS (
                SELECT s.rowKey, s.host, s.session_id, s.hi, ${firstPoint("s.lo")} FROM periods s
                UNION ALL
                SELECT s.rowKey, s.host, s.session_id, s.hi,
                  ${firstPoint("($from + ((s.at - $from) / $bucket + 1) * $bucket)")}
                FROM seen s WHERE s.at IS NOT NULL
              )
              SELECT rowKey, (at - $from) / $bucket AS bucket,
                count(DISTINCT json_array(host, session_id)) AS count
              FROM seen WHERE at IS NOT NULL GROUP BY rowKey, bucket`,
              values
            ));
      for (const row of activity) {
        const key = result.get(asRow(row).rowKey);
        if (key) key.buckets[row.bucket] = row.count;
      }
    }
    const stateTotals = new Map<string, WorkStateDuration[]>();
    const rows =
      work ??
      (target &&
        targetWork(
          this.db,
          this.receipt.generation,
          target.kind,
          target.targets,
          this.selection.from,
          this.selection.to
        )?.map(asRow)) ??
      readWork(this.db, base, bindings);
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

  private preparedRootWork() {
    if (this.receipt.scope.kind !== "roots" || !this.prepared) return undefined;
    const partition = this.all<{ issue_key: string; shared: number }>(`WITH ${this.scoped},
      scoped_ties AS MATERIALIZED (
        SELECT t.target, t.host, t.session_id
        FROM scoped s CROSS JOIN timeline_ties t ON t.kind = 'issue' AND t.target = s.issue_key
        WHERE t.from_at < $to AND t.to_at > $from
      ),
      shared_sessions AS (
        SELECT host, session_id FROM scoped_ties GROUP BY host, session_id
        HAVING min(target) <> max(target)
      ),
      shared_issues AS (
        SELECT DISTINCT t.target
        FROM shared_sessions s CROSS JOIN scoped_ties t USING (host, session_id)
      )
      SELECT s.issue_key, i.target IS NOT NULL AS shared
      FROM scoped s LEFT JOIN shared_issues i ON i.target = s.issue_key`);
    const independent: string[] = [];
    const shared: string[] = [];
    for (const { issue_key, shared: sharesSession } of partition)
      (sharesSession ? shared : independent).push(issue_key);

    const { from, to } = this.selection;
    const prepared =
      independent.length === 0
        ? []
        : targetWork(this.db, this.receipt.generation, "issue", independent, from, to);
    if (prepared === undefined) return undefined;
    const work = prepared.map((row) => ({ ...row, rowKey: "" }));
    if (shared.length > 0) {
      const { sql, values } = this.targets("issue", shared, "");
      work.push(...readWork(this.db, `WITH population AS (${sql})`, { ...values, from, to }));
    }
    return { count: partition.length, work };
  }

  totals(density: boolean): { totals: Summary["totals"]; buckets: number[] } {
    const root = this.preparedRootWork();
    const count =
      root?.count ??
      this.all<{ count: number }>(`WITH ${this.scoped} SELECT count(*) AS count FROM scoped`)[0]
        ?.count ??
      0;
    const measures = this.metrics(this.scopePopulation(), density, root?.work).get("");
    const { buckets, ...totals } = measures ?? this.emptyMeasures(density);
    return {
      totals:
        this.memberKey === "experiment_id"
          ? { issues: 0, experiments: count, ...totals }
          : { issues: count, ...totals },
      buckets,
    };
  }

  /**
   * Active effort (model and tools) in the window of each row key, in milliseconds. A key with
   * no counted work is left out (zero).
   */
  private effortByRow(keys: readonly string[]): Map<string, number> {
    const kind = this.memberKey === "issue_key" ? "issue" : "experiment";
    const stored =
      this.prepared &&
      storedEffort(
        this.db,
        this.receipt.generation,
        kind,
        keys,
        this.selection.from,
        this.selection.to
      );
    if (stored) return stored;
    const population = this.rowPopulation(keys);
    return effortByKey(
      (population.target &&
        targetWork(
          this.db,
          this.receipt.generation,
          population.target.kind,
          population.target.targets,
          this.selection.from,
          this.selection.to
        )) ??
        readWork(this.db, `WITH RECURSIVE ${this.scoped}, population AS (${population.sql})`, {
          ...this.bindings,
          ...population.values,
        })
    );
  }

  /** Rows ordered by active effort in the window, highest first, then by key. */
  private byEffort<T extends { key: string }>(rows: readonly T[]): (T & { effort: number })[] {
    const effort = this.effortByRow(rows.map(({ key }) => key));
    return rows
      .map((row) => ({ ...row, effort: Math.round(effort.get(row.key) ?? 0) }))
      .sort(highestEffortFirst);
  }

  /**
   * The scope's issues by active effort in the window, highest first, after `after`. Every issue
   * in the scope is listed: none waits for the Timeline step's own tables, which a failed write
   * leaves behind the generation.
   */
  issues(after: readonly [number, string] | null, limit: number, finished = false): Issue[] {
    const all = this.all<Omit<Issue, "effort">>(
      `WITH ${this.scoped} SELECT issue_key AS key, title, status FROM scoped
      WHERE status IS ${finished ? "" : "NOT "}$finishedStatus`,
      { finishedStatus: finishedIssueStatus }
    );
    return afterPosition(this.byEffort(all), after, limit);
  }

  finishedIssues(): number {
    return (
      this.all<{ count: number }>(
        `WITH ${this.scoped} SELECT count(*) AS count FROM scoped WHERE status = $finishedStatus`,
        { finishedStatus: finishedIssueStatus }
      )[0]?.count ?? 0
    );
  }

  /** The scope's experiments by active effort in the window, highest first, after `after`. */
  experiments(
    after: readonly [number, string] | null,
    limit: number
  ): { key: string; effort: number }[] {
    const all = this.all<{ key: string }>(
      `WITH ${this.scoped} SELECT experiment_id AS key FROM scoped`
    );
    return afterPosition(this.byEffort(all), after, limit);
  }

  issueMeasures(keys: string[]): Map<string, Measures> {
    return this.metrics(this.rowPopulation(keys), true);
  }

  issueMarks(keys: string[]): { key: string; bucket: number; kind: string }[] {
    return this.all(
      `SELECT DISTINCT issue_key AS key, (at - $from) / $bucket AS bucket, kind
      FROM ${this.markerTable} JOIN json_each($keys) k ON k.value = issue_key
      WHERE at >= $from AND at < $to ORDER BY key, bucket, kind`,
      { keys: JSON.stringify(keys) }
    );
  }

  private compactionPeriods(): string {
    return this.prepared
      ? `SELECT from_at, to_at FROM timeline_ties
          WHERE kind = 'issue' AND (target, host, session_id) =
            (marker.issue_key, marker.host, marker.session_id)`
      : this.members(
          "(issue_key, host, session_id) = (marker.issue_key, marker.host, marker.session_id)"
        );
  }

  recordedCompactions(): number {
    return (
      this.all<{ count: number }>(`WITH ${this.scoped}
        SELECT count(*) AS count FROM (
          SELECT DISTINCT marker.host, marker.session_id, marker.id
          FROM scoped s CROSS JOIN ${this.markerTable} marker ON marker.issue_key = s.issue_key
          WHERE marker.kind = 'compaction' AND marker.at >= $from AND marker.at < $to
            AND EXISTS (
              SELECT 1 FROM (${this.compactionPeriods()}) p
              WHERE marker.at >= p.from_at AND marker.at < p.to_at
            )
        )`)[0]?.count ?? 0
    );
  }

  sessionCompactions(issue: string, rows: readonly Membership[]): Map<string, number[]> {
    const result = new Map<string, number[]>();
    for (const { host, sessionId, bucket } of this.all<{
      host: string;
      sessionId: string;
      bucket: number;
    }>(
      `SELECT DISTINCT marker.host, marker.session_id AS sessionId,
        (marker.at - $from) / $bucket AS bucket
      FROM ${this.markerTable} marker
      WHERE marker.issue_key = $issue AND marker.kind = 'compaction'
        AND marker.at >= $from AND marker.at < $to
        AND (marker.host, marker.session_id) IN (${sessionKeys})
        AND EXISTS (
          SELECT 1 FROM (${this.compactionPeriods()}) p
          WHERE marker.at >= p.from_at AND marker.at < p.to_at
        )
      ORDER BY marker.host, marker.session_id, bucket`,
      { issue, keys: JSON.stringify(rows.map(({ host, sessionId }) => [host, sessionId])) }
    )) {
      const key = JSON.stringify([host, sessionId]);
      const buckets = result.get(key);
      if (buckets) buckets.push(bucket);
      else result.set(key, [bucket]);
    }
    return result;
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
      this.all(
        `WITH ${this.scoped} SELECT 1 FROM scoped WHERE ${this.memberKey} = $issue LIMIT 1`,
        { issue }
      ).length === 0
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

  private issueRoleWork(issue: string) {
    const periods = this.rowPopulation([issue]);
    const shared = this.prepared
      ? `EXISTS (
          SELECT 1 FROM timeline_ties INDEXED BY timeline_ties_session
          WHERE kind = 'issue' AND host = p.host AND session_id = p.session_id
            AND target <> $issue AND ${inWindow}
        )`
      : `(p.host, p.session_id) IN (
          SELECT host, session_id FROM (${this.members(
            "issue_key <> $issue AND (host, session_id) IN (SELECT host, session_id FROM issue_periods)"
          )}) WHERE ${inWindow}
        )`;
    const inherited = `EXISTS (SELECT 1 FROM json_each(m.evidence) WHERE value = 'parent')
      AND NOT EXISTS (SELECT 1 FROM json_each(m.evidence) WHERE value IN ('title', 'claim'))`;
    const members = `FROM issue_periods p JOIN memberships m
      ON m.issue_key = $issue AND m.host = p.host AND m.session_id = p.session_id`;
    const inIssueWindow = "p.from_at < $to AND p.to_at > $from";
    const issuePeriods = `WITH issue_periods AS MATERIALIZED (${periods.sql})`;
    const bindings = { ...this.bindings, ...periods.values, issue, unknown: unrecordedRole };
    const rows = readWork(
      this.db,
      `${issuePeriods}, population AS MATERIALIZED (
        SELECT json_array(coalesce(m.role, $unknown), p.host, p.session_id,
          ${inherited}, ${shared}) AS rowKey,
          p.host, p.session_id, p.from_at, p.to_at
        ${members} WHERE ${inIssueWindow}
      )`,
      bindings
    );
    const sessions = new Map<
      string,
      { role: string; inherited: number; shared: number; entries: Work[] }
    >();
    const work = rows.map((row) => {
      let session = sessions.get(row.rowKey);
      if (!session) {
        const [role, , , inherited, shared] = JSON.parse(row.rowKey) as [
          string,
          string,
          string,
          number,
          number,
        ];
        session = { role, inherited, shared, entries: [] };
        sessions.set(row.rowKey, session);
      }
      session.entries.push(row);
      return { ...row, rowKey: session.role };
    });
    const own = { activeMs: 0, sessions: 0, incomplete: false };
    const subagents = { activeMs: 0, sessions: 0, incomplete: false };
    let sharedSessionMs = 0;
    for (const { inherited, shared, entries } of sessions.values()) {
      const time = workTimeParts(entries);
      const part = inherited ? subagents : own;
      if (time?.unknown) part.incomplete = true;
      if (!time?.work) continue;
      part.activeMs += time.work;
      part.sessions++;
      if (shared) sharedSessionMs += time.work;
    }
    if (own.activeMs === 0 || subagents.activeMs === 0) {
      // A membership can have no work rows at all. Verify coverage before reporting a zero.
      for (const { inherited: inheritedTie } of this.all<{ inherited: number }>(
        `${issuePeriods}, ${verifiedWorkCoverage}, ${transcriptCoverage}
        SELECT DISTINCT ${inherited} AS inherited
        ${members}
        LEFT JOIN verified_work_coverage w ON w.host = p.host AND w.session_id = p.session_id
        LEFT JOIN ${this.spans} s ON s.host = p.host AND s.session_id = p.session_id
        LEFT JOIN transcript_coverage h ON h.host = p.host
        WHERE ${inIssueWindow} AND (${workIncomplete} OR h.transcript_through IS NULL)`,
        bindings
      )) {
        (inheritedTie ? subagents : own).incomplete = true;
      }
    }
    const membershipReason = sessionMembershipGapReason(this.receipt);
    const workReason = "Activity could not verify work hours for some sessions.";
    const reasonFor = ({ activeMs, incomplete }: typeof own) => {
      if (activeMs !== 0) return undefined;
      if (!incomplete) return membershipReason;
      return membershipReason === undefined ? workReason : `${membershipReason} ${workReason}`;
    };
    const ownReason = reasonFor(own);
    const subagentsReason = reasonFor(subagents);
    const hours: IssueHours = {
      own: ownReason === undefined ? { activeMs: own.activeMs, sessions: own.sessions } : null,
      subagents:
        subagentsReason === undefined
          ? { activeMs: subagents.activeMs, sessions: subagents.sessions }
          : null,
      ...(ownReason !== undefined && { ownReason }),
      ...(subagentsReason !== undefined && { subagentsReason }),
      sharedSessionMs,
    };
    return { work, hours: rows.length > 0 ? hours : undefined };
  }

  /**
   * The roles of `issue` or an experiment by active effort in the window, highest first, then
   * by name: at most `limit` after `after`, each measured over all its sessions, with the total
   * number of roles. For an experiment, ranks published for this generation and exact window
   * let the reader measure work only for the listed roles. Otherwise the rank uses every
   * role's work. Each experiment member belongs for its session's whole span.
   */
  roles(issue: string, after: readonly [number, string] | null, limit: number) {
    const issueWork = this.memberKey === "issue_key" ? this.issueRoleWork(issue) : undefined;
    const population = this.rolePopulation(issue);
    const oneSpan = this.memberKey === "experiment_id";
    const roleWork = (roles?: readonly string[]) => {
      const rows = roles === undefined ? population : this.rolePopulation(issue, roles);
      return readWork(
        this.db,
        `WITH RECURSIVE ${this.scoped}, population AS (${rows.sql})`,
        { ...this.bindings, ...rows.values },
        { oneSpan }
      );
    };
    const stored =
      this.memberKey === "experiment_id" && this.prepared
        ? storedRoleEffort(
            this.db,
            this.receipt.generation,
            issue,
            this.selection.from,
            this.selection.to
          )
        : undefined;
    const work = stored ? undefined : (issueWork?.work ?? roleWork());
    const effort = stored ?? effortByKey(work ?? []);
    const all = this.all<{ key: string }>(
      `WITH ${this.scoped}, population AS (${population.sql})
      SELECT DISTINCT rowKey AS key FROM population WHERE ${inWindow}`,
      population.values
    )
      .map(({ key }) => ({ key, effort: effort.get(key) ?? 0 }))
      .sort(highestEffortFirst);
    const listed = afterPosition(all, after, limit);
    const keys = new Set(listed.map(({ key }) => key));
    const measures = this.metrics(
      this.rolePopulation(issue, [...keys]),
      true,
      work?.filter(({ rowKey }) => keys.has(rowKey)) ?? roleWork([...keys])
    );
    const roles = listed.map(({ key, effort }) => {
      const measured = measures.get(key);
      if (measured === undefined) throw new Error("Measures missing for a listed role.");
      return { role: key, effort, ...measured };
    });
    return { roles, total: all.length, issueHours: issueWork?.hours };
  }

  sessions(
    issue: string,
    role: string,
    after: [number, string, string] | null,
    limit: number
  ): Membership[] {
    const [at, host, sessionId] = after ?? [Number.MIN_SAFE_INTEGER, "", ""];
    return this.all<Membership & { measuringAgain: number | null }>(
      `WITH ${currentWorkHistory}
      SELECT p.host, p.session_id AS sessionId, p.title, s.from_at AS startedAt, s.to_at AS endedAt,
        p.evidence, max(${remeasurementOverlaps}) AS measuringAgain
      FROM (${this.members(`${this.memberKey} = $issue AND role IS $role`)}) p
      JOIN ${this.spans} s USING (host, session_id)
      LEFT JOIN current_work_history h USING (host, session_id)
      LEFT JOIN session_work_coverage w USING (host, session_id)
      WHERE p.from_at < $to AND p.to_at > $from AND (s.from_at, p.host, p.session_id) > ($at, $host, $sessionId)
      GROUP BY p.host, p.session_id
      ORDER BY s.from_at, p.host, p.session_id LIMIT $limit`,
      { issue, role: role === unrecordedRole ? null : role, at, host, sessionId, limit }
    ).map(({ measuringAgain, ...row }) =>
      measuringAgain === 1 ? { ...row, workBeingMeasuredAgain: true } : row
    );
  }

  /** Measures of each listed session while it belongs to `issue`, keyed by `[host, sessionId]`. */
  sessionMeasures(issue: string, rows: Membership[]): Map<string, Measures> {
    return this.metrics(
      this.sessionPopulation(
        issue,
        rows.map(({ host, sessionId }) => [host, sessionId])
      ),
      true
    );
  }

  checkSession(issue: string, host: string, sessionId: string): string | null {
    const [member] = this.all<{ role: string | null }>(
      `SELECT role FROM (${this.members(
        `${this.memberKey} = $issue AND host = $host AND session_id = $sessionId`
      )}) WHERE ${inWindow} LIMIT 1`,
      { issue, host, sessionId }
    );
    if (!member) {
      throw new HttpError(
        404,
        "session_not_in_scope",
        "The session is not in this row and window."
      );
    }
    return member.role;
  }

  markers(
    issue: string,
    host: string | null,
    sessionId: string | null,
    after: [number, string] | null,
    limit: number,
    filter: MarkerFilter = "all"
  ): Mark[] {
    const [at, id] = after ?? [0, ""];
    const members = "FROM memberships r WHERE r.issue_key = $issue AND r.session_id = p.actorId";
    return this.all<MarkRow>(
      `WITH page AS (
        SELECT id, at, kind, label, href, host, session_id AS sessionId,
          actor_kind AS actorKind, actor_id AS actorId
        FROM ${this.markerTable} WHERE issue_key = $issue AND at >= $from AND at < $to
        ${after === null ? "" : "AND (at, id) < ($at, $id)"}
        ${host === null ? "" : "AND host = $host AND session_id = $sessionId"}
        ${markerFilterSql[filter]}
        ORDER BY at DESC, id DESC LIMIT $limit
      )
      SELECT p.*,
        CASE WHEN p.actorKind = '${sessionActor}' AND p.actorId <> ''
          THEN (SELECT CASE WHEN count(*) = 1 THEN max(r.host) END ${members}) END AS authorHost,
        CASE WHEN p.kind = 'compaction'
          THEN (SELECT r.role FROM memberships r
            WHERE r.issue_key = $issue AND r.host = p.host AND r.session_id = p.sessionId)
          WHEN p.actorKind = '${sessionActor}' AND p.actorId <> ''
          THEN (SELECT CASE WHEN count(*) = 1 THEN max(r.role) END ${members}) END AS authorRole
      FROM page p ORDER BY p.at DESC, p.id DESC`,
      { issue, host, sessionId, at, id, limit }
    ).map((row) => {
      const mark: Mark = {
        id: row.id,
        at: row.at,
        kind: row.kind,
        label: row.label,
        href: row.href,
        author: markAuthor(row),
      };
      // The source reads one character past the limit so that a cut shows.
      const characters = [...mark.label];
      return characters.length > markerLabelCharacters
        ? { ...mark, label: characters.slice(0, markerLabelCharacters).join(""), truncated: true }
        : mark;
    });
  }
}
