import type { Database } from "bun:sqlite";
import type { Receipt, Scope, Selection } from "../shared/contract";
import { HttpError } from "./http";
import type { ReadModel } from "./model";
import { experimentOverlap } from "./model/experiments";

export type Bindings = Record<string, number | string | null>;

type Coverage = Receipt["coverage"][number];
type CoverageRow = Omit<Coverage, "through" | "classifierVersions"> & {
  through: number | null;
  complete_through: number | null;
  versions: string | null;
};

function coverageAt(
  { through, complete_through, state, versions, detail, ...row }: CoverageRow,
  to: number
): Coverage {
  return {
    ...row,
    through: through === null ? null : iso(through),
    state:
      state === "unknown"
        ? state
        : complete_through !== null && complete_through >= to
          ? "complete"
          : "partial",
    ...(versions === null
      ? {}
      : {
          classifierVersions: versions
            .split(",")
            .map((version) => version.trim())
            .sort(),
        }),
    detail:
      versions === null
        ? detail
        : `${detail === null ? "" : `${detail} `}Classifier versions in this generation: ${versions}.`,
  };
}

export function readHostCoverage(db: Database, to: number, hosts: readonly string[]): Coverage[] {
  if (hosts.length === 0) return [];
  return db
    .query<CoverageRow, [string]>(`
    WITH host_sources(source) AS (VALUES ('intervals'), ('transcripts'))
    SELECT s.source, h.value AS host, c.through,
      coalesce(c.state, 'unknown') AS state, c.detail, c.complete_through, v.versions
    FROM json_each(?) h CROSS JOIN host_sources s
    LEFT JOIN coverage c ON c.source = s.source AND c.host = h.value
    LEFT JOIN classifier_coverage v ON c.source = 'intervals' AND v.host = c.host
    ORDER BY s.source, h.value
  `)
    .all(JSON.stringify(hosts))
    .map((row) => coverageAt(row, to));
}

export function iso(ms: number): string {
  return new Date(ms).toISOString();
}

export function staleGeneration(): HttpError {
  return new HttpError(409, "stale_generation", "The data changed. Reload the activity view.");
}

// A surface filters its own rows with the same scope rule. Name a row's own project column
// when the row can belong to an issue that has no snapshot in `issues`.
export function scopeFilter(
  scope: Scope,
  columns: { issue: string; project?: string }
): { sql: string; bindings: Bindings } {
  if (scope.kind === "project") {
    return {
      sql:
        columns.project === undefined
          ? `${columns.issue} IN (SELECT issue_key FROM issues WHERE project = $project)`
          : `${columns.project} = $project`,
      bindings: { project: scope.project },
    };
  }
  if (scope.kind === "roots") {
    return {
      sql: `${columns.issue} IN (
        SELECT value FROM json_each($roots)
        UNION SELECT issue_key FROM issue_ancestors WHERE ancestor IN (SELECT value FROM json_each($roots))
      )`,
      bindings: { roots: JSON.stringify(scope.roots) },
    };
  }
  // An issue-only read must not widen an experiment selection to all issues.
  if (scope.kind === "experiments") return { sql: "0", bindings: {} };
  return { sql: "1", bindings: {} };
}

function scopeSql(scope: Scope): { scoped: string; bindings: Bindings } {
  const { sql, bindings } = scopeFilter(scope, { issue: "issue_key", project: "project" });
  return {
    scoped: `scoped AS (SELECT issue_key, title, status FROM issues WHERE ${sql})`,
    bindings,
  };
}

/** Defines `scoped_experiment_members` with the same columns as `experiment_memberships`. */
export function experimentScopeSql(
  scope: Extract<Scope, { kind: "experiments" }>,
  from: number,
  to: number
): { members: string; bindings: Bindings } {
  return {
    members: `scoped_experiment_members AS (SELECT * FROM experiment_memberships
      WHERE experiment_id IN (SELECT value FROM json_each($experiments)) AND ${experimentOverlap})`,
    bindings: { experiments: JSON.stringify(scope.ids), from, to },
  };
}

export type SelectionRead = {
  receipt: Receipt;
  observedAt: number;
  from: number;
  to: number;
  scoped: string;
  bindings: Bindings;
};

// Read the selection and its data in the same SQLite transaction so the receipt describes those rows.
export function withSelection<T>(
  model: ReadModel,
  selection: Selection,
  read: (selection: SelectionRead) => T,
  expectedGeneration?: string
): T {
  return model.db.transaction(() => {
    const result = read(resolveSelection(model, selection, expectedGeneration));
    if (
      result != null &&
      (typeof result === "object" || typeof result === "function") &&
      "then" in result &&
      typeof result.then === "function"
    )
      throw new TypeError("The selection reader must return synchronously.");
    return result;
  })();
}

function resolveSelection(
  model: ReadModel,
  { scope, window }: Selection,
  expectedGeneration?: string
): SelectionRead {
  const generation = model.current();
  if (!generation)
    throw new HttpError(503, "model_unavailable", model.failure() ?? "No refresh has finished.");
  if (expectedGeneration !== undefined && expectedGeneration !== generation.id)
    throw staleGeneration();
  const rolling = "hours" in window;
  const requestedTo = rolling ? generation.to : Date.parse(window.to);
  const requestedFrom = rolling ? requestedTo - window.hours * 3_600_000 : Date.parse(window.from);
  const from = Math.max(requestedFrom, generation.from);
  const to = Math.min(requestedTo, generation.to);
  if (from >= to) {
    throw new HttpError(
      416,
      "window_unavailable",
      `The read model covers ${iso(generation.from)} to ${iso(generation.to)}.`
    );
  }
  const coverage = model.db
    .query<CoverageRow, [number]>(`
    SELECT *, NULL AS versions FROM coverage
    WHERE CASE
      WHEN source IN ('experiment membership', 'legacy trial membership') THEN ?1
      WHEN source IN ('dispatch', 'memberships', 'issue links', 'issue snapshots', 'stage_visits', 'pull_requests')
        THEN NOT ?1 AND host IS NULL
      ELSE host IS NULL
    END
    ORDER BY source, host
  `)
    .all(scope.kind === "experiments" ? 1 : 0)
    .map((row) => coverageAt(row, to));
  const clipped = from !== requestedFrom || to !== requestedTo;
  const available = { from: iso(from), to: iso(to) };
  coverage.push({
    source: "read model",
    host: null,
    through: iso(generation.to),
    state: clipped ? "partial" : "complete",
    detail: clipped ? `The available window is ${available.from} to ${available.to}.` : null,
  });
  const { scoped, bindings } = scopeSql(scope);
  return {
    receipt: {
      scope,
      window: available,
      label:
        scope.kind === "roots"
          ? scope.roots.join(" + ")
          : scope.kind === "project"
            ? scope.project
            : scope.kind === "experiments"
              ? `Experiments: ${scope.ids.join(" + ")}`
              : "All projects",
      generation: generation.id,
      publishedAt: iso(generation.publishedAt),
      refreshError: generation.refreshError,
      coverage,
    },
    observedAt: generation.observedAt,
    from,
    to,
    scoped,
    bindings: { ...bindings, from, to },
  };
}
