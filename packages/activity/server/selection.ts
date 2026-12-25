import type { Database } from "bun:sqlite";
import type { Receipt, Scope, Selection } from "../shared/contract";
import { firstDataSetRetrySeconds, firstDataSetWords } from "./first-generation";
import { ageLimitSeconds } from "./freshness";
import { HttpError } from "./http";
import { type ReadModel, type SurfacePreparation, stageMarksMissingStart } from "./model";
import { belongingPeriods, StaleSessionSpansError, sessionSpans } from "./model/session-spans";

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

// The causes in `uncounted_work`. "Unmeasured" waits for no classifier result: the result is
// certified, but the refresh read no intervals of that revision, because the result changed
// during the read or no interval was read.
const uncountedWork = [
  ["waiting", "waiting for the classifier"],
  ["refused", "refused by the classifier"],
  ["unmeasured", "classified but not measured"],
  ["recovery_unavailable", "with a failed work recovery read"],
] as const;
type UncountedWork = Record<(typeof uncountedWork)[number][0], number>;

/**
 * A host is idle when its newest record and its import time are both this much older than the
 * window's end: its imports run and find nothing newer. The store keeps no record of an import
 * that loaded nothing, so this is inferred. A host whose import time is recent still imports,
 * even if none of its new records is linked to an issue, so it is not idle. The margin is larger
 * than the lag between a file's newest record and its import on a busy host.
 */
export const idleHostMs = 12 * 60 * 60_000;

const utc = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

/** The sentence that lists an idle host apart, its newest record at `newest`. */
export function idleHostDetail(newest: number) {
  return `No new records since ${utc.format(newest)} UTC; this host's imports find nothing newer, so its time is not in "measured through".`;
}

/**
 * Reads transcript and interval receipts for every host of the receipt's member sessions, and
 * counts the members whose work is not counted. `members.sql` selects the sessions that belong
 * to the selection in the window as `host, session_id` rows and may begin with WITH. The window
 * binds `$from` and `$to`. A transcript receipt of an idle host says so (`idleHostMs`).
 */
export function readHostCoverage(
  db: Database,
  window: { from: number; to: number },
  members: { sql: string; bindings: Bindings }
): Coverage[] {
  // The spans of the generation this transaction reads, or a refusal when they are stale.
  const generation = db.query<{ id: string }, []>("SELECT id FROM generation").get()?.id ?? "";
  const spans = sessionSpans(db, generation);
  return db
    .query<CoverageRow & UncountedWork & { known: number; newest: number | null }, Bindings>(`
    WITH member_hosts AS MATERIALIZED (
      SELECT DISTINCT m.host, u.session_id FROM (${members.sql}) m
      LEFT JOIN uncounted_work u USING (host, session_id)
    ),
    uncounted AS (
      SELECT m.host,
        count(*) FILTER (WHERE u.cause = 'waiting') AS waiting,
        count(*) FILTER (WHERE u.cause = 'refused') AS refused,
        count(*) FILTER (WHERE u.cause = 'unmeasured') AS unmeasured,
        count(*) FILTER (WHERE u.cause = 'recovery_unavailable') AS recovery_unavailable
      FROM member_hosts m JOIN uncounted_work u USING (host, session_id)
      GROUP BY m.host
    ),
    host_sources(source) AS (VALUES ('intervals'), ('transcripts'))
    SELECT s.source, h.host, c.through,
      coalesce(c.state, 'unknown') AS state, c.detail, c.complete_through, v.versions,
      coalesce(u.waiting, 0) AS waiting, coalesce(u.refused, 0) AS refused,
      coalesce(u.unmeasured, 0) AS unmeasured,
      coalesce(u.recovery_unavailable, 0) AS recovery_unavailable,
      s.source <> 'intervals' OR (SELECT uncounted_work_generation_id IS id FROM generation) AS known,
      -- Only a host whose import is older than idleHostMs before the window's end can be idle,
      -- so only such a host's records are read for its newest one.
      CASE WHEN s.source = 'transcripts' AND c.complete_through < $to - ${idleHostMs}
        THEN (SELECT max(sp.to_at) FROM ${spans} sp WHERE sp.host = h.host) END AS newest
    FROM (SELECT DISTINCT host FROM member_hosts) h CROSS JOIN host_sources s
    LEFT JOIN coverage c ON c.source = s.source AND c.host = h.host
    LEFT JOIN classifier_coverage v ON c.source = 'intervals' AND v.host = c.host
    LEFT JOIN uncounted u ON s.source = 'intervals' AND u.host = h.host
    ORDER BY s.source, h.host
  `)
    .all({ ...members.bindings, from: window.from, to: window.to })
    .map(({ waiting, refused, unmeasured, recovery_unavailable, known, newest, ...row }) => {
      const coverage = coverageAt(row, window.to);
      if (
        row.source === "transcripts" &&
        newest !== null &&
        row.complete_through !== null &&
        newest < window.to - idleHostMs &&
        row.complete_through < window.to - idleHostMs
      )
        return {
          ...coverage,
          detail: [
            idleHostDetail(newest),
            ...(coverage.detail === null ? [] : [coverage.detail]),
          ].join(" "),
        };
      const counts: UncountedWork = { waiting, refused, unmeasured, recovery_unavailable };
      const named =
        known === 1
          ? uncountedWork.flatMap(([cause, label]) =>
              counts[cause] === 0
                ? []
                : [`${counts[cause]} session${counts[cause] === 1 ? "" : "s"} ${label}.`]
            )
          : ["Sessions without counted work are not known for this generation."];
      if (named.length === 0) return coverage;
      return {
        ...coverage,
        state: coverage.state === "unknown" ? "unknown" : "partial",
        detail: [...named, ...(coverage.detail === null ? [] : [coverage.detail])].join(" "),
      };
    });
}

export function iso(ms: number): string {
  return new Date(ms).toISOString();
}

/**
 * Says on a surface page's receipt how its own data stands (see surface-steps.ts): from when it
 * is and why, when it was not prepared in the receipt's generation; and from which UTC day it is
 * complete, when a first fill is still loading earlier days inside the window.
 */
export function markSurfaceAge(
  receipt: Receipt,
  preparation: SurfacePreparation | null,
  windowFrom: number = Date.parse(receipt.window.from)
): Receipt {
  if (preparation === null) return receipt;
  const behind = preparation.generation !== receipt.generation;
  const loading = preparation.completeFrom !== null && preparation.completeFrom > windowFrom;
  if (!behind && !loading) return receipt;
  receipt.surfaceData = {
    dataFrom: behind && preparation.observedAt !== null ? iso(preparation.observedAt) : null,
    reason: behind ? (preparation.reason ?? "the last refresh did not prepare it") : null,
    completeFrom:
      loading && preparation.completeFrom !== null ? iso(preparation.completeFrom) : null,
  };
  return receipt;
}

export function staleGeneration(): HttpError {
  return new HttpError(
    409,
    "stale_generation",
    "The data changed after this generation. Read again without a generation, or with the current one."
  );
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

/**
 * Keeps a project's "stage marks" note only in a selection that can hold that project's issues:
 * that project, an issue scope with an issue of it, or all projects. (Experiment scopes show no
 * such note.) The note's project is its `stage_marks_missing` row whose note start
 * (`stageMarksMissingStart`) begins the note, so the note is never parsed. A note that matches no
 * row is kept, so an unexpected note is shown rather than hidden. Without a note, nothing more
 * is read; a read model older than that table has no such note.
 */
function stageMarksNotesIn(db: Database, scope: Scope, rows: CoverageRow[]): CoverageRow[] {
  if (
    (scope.kind !== "project" && scope.kind !== "roots") ||
    !rows.some(({ source }) => source === "stage marks")
  )
    return rows;
  const missing = db
    .query<{ project: string; since: number }, []>("SELECT project, since FROM stage_marks_missing")
    .all()
    .map(({ project, since }) => ({ project, start: stageMarksMissingStart(project, since) }));
  // The projects of the selection's issues: the scope's own project, or its roots and their
  // descendants.
  const { sql, bindings } = scopeFilter(scope, { issue: "issue_key", project: "project" });
  const held = new Set(
    db
      .query<{ project: string }, Bindings>(`SELECT DISTINCT project FROM issues WHERE ${sql}`)
      .all(bindings)
      .map(({ project }) => project)
  );
  return rows.filter(({ source, detail }) => {
    if (source !== "stage marks" || detail === null) return true;
    const note = missing.find(({ start }) => detail.startsWith(start));
    return note === undefined || held.has(note.project);
  });
}

/** Defines `scoped_experiment_members`: the rows of `experiment_memberships` for the selected
 * experiments whose sessions belong to them in the window, with their `from_at` and `to_at`. */
export function experimentScopeSql(
  db: Database,
  generation: string,
  scope: Extract<Scope, { kind: "experiments" }>,
  from: number,
  to: number
): { members: string; bindings: Bindings } {
  return {
    members: `scoped_experiment_members AS (SELECT * FROM (${belongingPeriods(
      db,
      generation,
      "SELECT * FROM experiment_memberships WHERE experiment_id IN (SELECT value FROM json_each($experiments))",
      "experiment"
    )}) WHERE from_at < $to AND to_at > $from)`,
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
// A read of session spans that the generation's writer did not write (`StaleSessionSpansError`)
// answers 503; a reader that must answer it otherwise catches the error inside `read`.
export function withSelection<T>(
  model: ReadModel,
  selection: Selection,
  read: (selection: SelectionRead) => T,
  expectedGeneration?: string
): T {
  try {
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
  } catch (cause) {
    if (cause instanceof StaleSessionSpansError)
      throw new HttpError(
        503,
        "model_unavailable",
        "The Timeline needs the next refresh before it can count sessions."
      );
    throw cause;
  }
}

function resolveSelection(
  model: ReadModel,
  { scope, window }: Selection,
  expectedGeneration?: string
): SelectionRead {
  const generation = model.current();
  if (!generation) {
    // A recorded failure stays visible; only a model that has not failed is still building.
    const failure = model.failure();
    if (failure !== null) throw new HttpError(503, "model_unavailable", failure);
    throw new HttpError(503, "model_building", firstDataSetWords, firstDataSetRetrySeconds);
  }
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
  const rows = model.db
    .query<CoverageRow, [number]>(`
    SELECT *, NULL AS versions FROM coverage
    WHERE CASE
      WHEN source IN ('experiment membership', 'legacy trial membership') THEN ?1
      WHEN source IN ('dispatch', 'memberships', 'issue links', 'issue snapshots', 'stage_visits', 'stage marks', 'pull_requests')
        THEN NOT ?1 AND host IS NULL
      ELSE host IS NULL
    END
    ORDER BY source, host
  `)
    .all(scope.kind === "experiments" ? 1 : 0);
  const coverage = stageMarksNotesIn(model.db, scope, rows).map((row) => coverageAt(row, to));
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
      dataThrough: iso(generation.to),
      // A read model a writer from before the refresh times filled uses its generation's own time.
      ageLimitSeconds: ageLimitSeconds(
        model.usualRefreshMs() ?? generation.publishedAt - generation.observedAt
      ),
      coverage,
    },
    observedAt: generation.observedAt,
    from,
    to,
    scoped,
    bindings: { ...bindings, from, to },
  };
}
