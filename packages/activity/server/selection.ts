import type { Receipt, Scope, Selection } from "../shared/contract";
import { HttpError } from "./http";
import type { ReadModel } from "./model";

export type Bindings = Record<string, number | string | null>;

export function iso(ms: number): string {
  return new Date(ms).toISOString();
}

export function staleGeneration(): HttpError {
  return new HttpError(409, "stale_generation", "The data changed. Reload the activity view.");
}

function scopeSql(scope: Scope): { scoped: string; bindings: Bindings } {
  let filter = "";
  const bindings: Bindings = {};
  if (scope.kind === "project") {
    filter = "WHERE project = $project";
    bindings.project = scope.project;
  } else if (scope.kind === "roots") {
    filter = `WHERE issue_key IN (
      SELECT value FROM json_each($roots)
      UNION SELECT issue_key FROM issue_ancestors WHERE ancestor IN (SELECT value FROM json_each($roots))
    )`;
    bindings.roots = JSON.stringify(scope.roots);
  }
  return { scoped: `scoped AS (SELECT issue_key, title, status FROM issues ${filter})`, bindings };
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
export function readSelection<T>(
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
  const requestedFrom = Date.parse(window.from);
  const requestedTo = Date.parse(window.to);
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
      })
    );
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
