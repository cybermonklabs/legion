import type { Database } from "bun:sqlite";
import type { Receipt } from "../../../shared/contract";
import type { Summary, WorkStateDuration } from "../../../shared/timeline";
import {
  activityResolutionMs,
  markerLabelCharacters,
  workTimeParts,
} from "../../../shared/timeline";
import { HttpError } from "../../http";
import type { ReadModel } from "../../model";
import { type ActivityPointCache, readIndexedActivity } from "../../model/activity-index";
import { belongingPeriods, hasSessionSpans } from "../../model/session-spans";
import { readWork, verifiedWorkCoverage } from "../../model/work-sums";
import {
  type Bindings,
  experimentScopeSql,
  idleHostMs,
  iso,
  readHostCoverage,
  type SelectionRead,
} from "../../selection";
import { preparedIssueDensity, timelineBucketMs } from "./prepared-density";
import {
  effortByKey,
  preparedTargets,
  storedEffort,
  type TargetKind,
  targetWork,
} from "./target-work";

/** The rule that every Timeline count, density and work sum follows, for a person to read. */
export const workRule =
  "Each session's work counts once in each issue, experiment and project that the session belongs to, and once in each total. " +
  "A session belongs from its first recorded event to its last. " +
  "When a claim is the only reason that a session belongs to an issue, it belongs only from the claim to the release.";

// Every number of a row reads one population: the row's sessions with the periods in which they
// belong to it (`rowKey, host, session_id, from_at, to_at`). Whole issues, experiments, projects
// and all projects read the periods prepared at publish; other rows, and a generation whose
// prepared rows are not written, apply the same rule at read time.
type Population = {
  sql: string;
  values: Bindings;
  target?: { kind: TargetKind; targets: readonly string[]; rowKey?: string };
};

export const unrecordedRole = "(not recorded)";
/** A session row: `startedAt` and `endedAt` bound the session's recorded time in the generation. */
export type Membership = {
  host: string;
  sessionId: string;
  title: string | null;
  startedAt: number;
  endedAt: number;
  evidence: string;
};
type Issue = {
  key: string;
  title: string | null;
  status: string | null;
  /** Active effort (model and tools) in the window, in milliseconds: the page's order. */
  effort: number;
};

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
};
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
const inWindow = "from_at < $to AND to_at > $from";

/**
 * A session whose last record is this close to its certified time may still be running. Replayed
 * on 16 earlier import cuts of the INFRA sessions, with the hour of lag the preview has: of the
 * sessions with a record in the hour after the cut, a 15-minute margin caught 73 %, and this one
 * 89 %; 0.49 % of the sessions it called complete had such a record.
 */
export const openSessionMs = 60 * 60_000;

/**
 * A session's work inside the window may be missing, so it is incomplete, when it has no certified
 * time, or when the window reaches past its certified time and its last record is later than, or
 * within `openSessionMs` of, that time: its certification stops before its own last record, or it
 * may have run on after the import's newest record. The import's lag alone marks no session: the
 * page states it once as the time activity is measured through. `w` is the session's verified work
 * coverage and `s` its span; a session with no span counts as running to the window's end.
 */
const workIncomplete = `w.complete_through IS NULL
  OR ($to > w.complete_through AND coalesce(s.to_at, $to) > w.complete_through - ${openSessionMs})`;
const sessionKeys = "SELECT value ->> '$[0]', value ->> '$[1]' FROM json_each($keys)";

export class TimelineRead {
  readonly receipt: Receipt;
  readonly bucketMs: number;
  private readonly bucketCount: number;
  private readonly scoped: string;
  private readonly bindings: Bindings;
  private readonly db: Database;
  private readonly indexesReady: boolean;
  private preparedRows?: boolean;
  private readonly points?: ActivityPointCache;
  private readonly memberTable: "memberships" | "experiment_memberships";
  private readonly memberKey: "issue_key" | "experiment_id";
  private readonly selection: SelectionRead;

  constructor(model: ReadModel, selection: SelectionRead) {
    const { from, to } = selection;
    this.selection = selection;
    this.receipt = { ...selection.receipt, workRule };
    this.db = model.db;
    if (!hasSessionSpans(this.db, this.receipt.generation))
      throw new HttpError(
        503,
        "model_unavailable",
        "The Timeline needs the next refresh before it can count sessions."
      );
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
      const { members, bindings } = experimentScopeSql(scope, from, to);
      this.scoped = `${members}, scoped AS (SELECT DISTINCT experiment_id FROM scoped_experiment_members)`;
      this.bindings = { ...bindings, bucket: this.bucketMs };
    } else {
      this.scoped = selection.scoped;
      this.bindings = { ...selection.bindings, bucket: this.bucketMs };
    }
  }

  /** Whether the prepared target periods and sums describe this generation. */
  private get prepared(): boolean {
    this.preparedRows ??= preparedTargets(this.db, this.receipt.generation);
    return this.preparedRows;
  }

  private all<T>(sql: string, extra: Bindings = {}): T[] {
    return this.db.query<T, Bindings>(sql).all({ ...this.bindings, ...extra });
  }

  /** Membership rows that match `filter`, one for each period in which its session belongs. */
  private members(filter: string): string {
    return belongingPeriods(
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

  private rolePopulation(issue: string): Population {
    return {
      sql: `SELECT coalesce(role, $unknown) AS rowKey, host, session_id, from_at, to_at
        FROM (${this.members(`${this.memberKey} = $issue`)})`,
      values: { issue, unknown: unrecordedRole },
    };
  }

  private sessionPopulation(issue: string, sessions: readonly [string, string][]): Population {
    return {
      sql: `SELECT json_array(host, session_id) AS rowKey, host, session_id, from_at, to_at
        FROM (${this.members(`${this.memberKey} = $issue AND (host, session_id) IN (${sessionKeys})`)})`,
      values: { issue, keys: JSON.stringify(sessions) },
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
    const coverage = readHostCoverage(this.db, this.selection, {
      sql: `WITH ${this.scoped}, population AS (${population.sql})
        SELECT host, session_id FROM population WHERE ${inWindow}${filter}`,
      bindings: { ...this.bindings, ...population.values },
    });
    return { ...this.receipt, coverage: [...this.receipt.coverage, ...coverage] };
  }

  private metrics({ sql, values, target }: Population, density: boolean): Map<string, Measures> {
    const base = `WITH RECURSIVE ${this.scoped}, population AS (${sql})`;
    const bindings = { ...this.bindings, ...values };
    const result = new Map<string, Measures>();
    for (const {
      rowKey,
      sessions,
      partialWorkSessions,
      activityThrough,
    } of this.all<CoverageCounts>(
      `${base}, ${transcriptCoverage}, ${verifiedWorkCoverage}, present AS (
        SELECT DISTINCT rowKey, host, session_id FROM population WHERE ${inWindow}
      ), hosts AS (
        SELECT p.rowKey, p.host, count(*) AS sessions,
          count(*) FILTER (WHERE ${workIncomplete}) AS unmeasured
        FROM present p LEFT JOIN verified_work_coverage w USING (host, session_id)
          LEFT JOIN session_spans s USING (host, session_id)
        GROUP BY p.rowKey, p.host
      ), newest AS MATERIALIZED (
        -- Each host's newest record, read once per host, not once per row and host.
        SELECT sp.host, max(sp.to_at) AS newest FROM session_spans sp
        WHERE sp.host IN (SELECT DISTINCT host FROM hosts) GROUP BY sp.host
      ), cuts AS (
        -- An idle host (no record and no import in the last idleHostMs of the window) has
        -- imports that find nothing newer, so its import time does not bound the row's
        -- "measured through". A host that still imports is not idle, even if none of its new
        -- records is linked to an issue.
        SELECT hosts.*, h.transcript_through,
          coalesce(n.newest < $to - ${idleHostMs} AND h.transcript_through < $to - ${idleHostMs}, 0)
            AS idle
        FROM hosts LEFT JOIN transcript_coverage h USING (host) LEFT JOIN newest n USING (host)
      )
      -- Counted per host first, so each host's transcript cut joins once, not once per session.
      -- A host with no transcript import marks each of its sessions incomplete.
      SELECT rowKey, sum(sessions) AS sessions,
        sum(CASE WHEN transcript_through IS NULL THEN sessions ELSE unmeasured END) AS partialWorkSessions,
        -- When every host is idle, nothing bounds it, and the page states no lag.
        CASE WHEN count(*) = count(transcript_through)
          THEN min(transcript_through) FILTER (WHERE NOT idle)
        END AS activityThrough
      FROM cuts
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

  totals(density: boolean): { totals: Summary["totals"]; buckets: number[] } {
    const counts = this.all<{ count: number }>(
      `WITH ${this.scoped} SELECT count(*) AS count FROM scoped`
    );
    const measures = this.metrics(this.scopePopulation(), density).get("");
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
      .sort((a, b) => b.effort - a.effort || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
  }

  /** The scope's issues by active effort in the window, highest first, after `after`. */
  issues(after: readonly [number, string] | null, limit: number): Issue[] {
    const all = this.all<Omit<Issue, "effort">>(
      `WITH ${this.scoped} SELECT issue_key AS key, title, status
      FROM scoped JOIN issue_ranks USING (issue_key)`
    );
    return afterPosition(this.byEffort(all), after, limit);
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
    const roles = this.metrics(this.rolePopulation(issue), true);
    return new Map([...roles].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)));
  }

  sessions(
    issue: string,
    role: string,
    after: [number, string, string] | null,
    limit: number
  ): Membership[] {
    const [at, host, sessionId] = after ?? [Number.MIN_SAFE_INTEGER, "", ""];
    return this.all<Membership>(
      // A row with several claim periods in the window is one session row.
      `SELECT DISTINCT p.host, p.session_id AS sessionId, p.title, s.from_at AS startedAt, s.to_at AS endedAt,
        p.evidence
      FROM (${this.members(`${this.memberKey} = $issue AND role IS $role`)}) p
      JOIN session_spans s USING (host, session_id)
      WHERE p.from_at < $to AND p.to_at > $from AND (s.from_at, p.host, p.session_id) > ($at, $host, $sessionId)
      ORDER BY s.from_at, p.host, p.session_id LIMIT $limit`,
      { issue, role: role === unrecordedRole ? null : role, at, host, sessionId, limit }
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

  checkSession(issue: string, host: string, sessionId: string): void {
    if (
      this.all(
        `SELECT 1 FROM (${this.members(
          `${this.memberKey} = $issue AND host = $host AND session_id = $sessionId`
        )}) WHERE ${inWindow}`,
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
    ).map((mark) => {
      // The source reads one character past the limit so that a cut shows.
      const characters = [...mark.label];
      return characters.length > markerLabelCharacters
        ? { ...mark, label: characters.slice(0, markerLabelCharacters).join(""), truncated: true }
        : mark;
    });
  }
}
