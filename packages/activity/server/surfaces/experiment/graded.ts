import type { Database } from "bun:sqlite";
import { surfacePreparation } from "../../model/surface-steps";
import { iso } from "../../selection";
import type { Experiment } from "./contract";
import { type GradeFact, gradeBaselineMs, gradeRefreshReason, gradesSurfaceOf } from "./grades";
import { experimentIdOf } from "./merges";

type Graded = Experiment["graded"];
type MeasureGrades = NonNullable<Graded["measures"]>[number];
type GradeRun = NonNullable<MeasureGrades["before"]>;
type Run = Extract<GradeFact, { kind: "grade" }>;
interface Bounds {
  from: number;
  to: number;
  firstPoint?: number;
}
interface Piece {
  since: number;
  until: number;
  rows: GradeFact[];
}

const notConfigured = "no project is configured for the scoped grade read";
const notRead = "the selected experiment's scoped grades have not been read";
const uncheckedReplica = "replica status is unavailable for events.graded_runs";

interface Listing {
  coverage: MeasureGrades["coverage"];
  runs: Run[];
  reason: string | null;
}

const outsideWindow = "the scoped grade read does not cover the window";
const noMeasure = "the scoped grade read lists no measure for the selected experiment";
const competingRuns = "the experiment's saved mapping names more than one run";

function instant(value: number | null | undefined): string | null {
  return value == null ? null : iso(value);
}

function inWindow(row: GradeFact, from: number, to: number, firstPoint = from) {
  if (row.kind === "grade")
    return row.pushed_at !== null && row.pushed_at >= firstPoint && row.pushed_at < to;
  return (
    row.state !== "complete" ||
    row.covered_from === null ||
    row.covered_until === null ||
    (row.covered_from === row.covered_until
      ? row.covered_from >= firstPoint && row.covered_from < to
      : row.covered_from < to && row.covered_until > from)
  );
}

function reasons(...parts: (string | null)[]): string | null {
  const distinct = [...new Set(parts.filter((part): part is string => part !== null))];
  return (
    distinct
      .map((part, index) =>
        index < distinct.length - 1 && !/[.!?]$/.test(part) ? `${part}.` : part
      )
      .join(" ") || null
  );
}

function publicationOf(pieces: readonly Piece[], { from, to }: Bounds) {
  let publication: { listedAt: number | null } | null = null;
  for (const piece of pieces) {
    const partFrom = Math.max(from, piece.since);
    const partTo = Math.min(to, piece.until);
    if (partFrom >= partTo) continue;
    for (const row of piece.rows) {
      if (row.kind !== "coverage") continue;
      const coveredFrom = Math.max(partFrom, row.covered_from ?? partFrom);
      const coveredUntil = Math.min(partTo, row.covered_until ?? partTo);
      if (coveredFrom >= coveredUntil) continue;
      publication ??= { listedAt: null };
      if (row.listed_at !== null && row.listed_at > (publication.listedAt ?? -Infinity))
        publication.listedAt = row.listed_at;
    }
  }
  return publication;
}

function listing(
  pieces: readonly Piece[],
  { from, to, firstPoint = from }: Bounds,
  measure?: string
): Listing {
  let cursor = from;
  let reason: string | null = null;
  const runs: Run[] = [];
  const coverage: Listing["coverage"] = [];
  for (const piece of pieces) {
    if (piece.until <= from || piece.since >= to) continue;
    if (piece.since > cursor) reason ??= outsideWindow;
    if (piece.rows.length === 0) reason ??= noMeasure;
    const partFrom = Math.max(from, piece.since);
    const partTo = Math.min(to, piece.until);
    let hasCoverage = false;
    for (const row of piece.rows) {
      if (!inWindow(row, partFrom, partTo, Math.max(partFrom, firstPoint))) continue;
      if (measure !== row.measure) continue;
      if (row.kind === "grade") {
        runs.push(row);
        continue;
      }
      hasCoverage = true;
      coverage.push({
        coveredFrom: instant(row.covered_from),
        coveredUntil: instant(row.covered_until),
        listedAt: instant(row.listed_at),
        state: row.state,
        reason: row.reason?.trim() || null,
      });
      if (
        row.state !== "complete" ||
        row.covered_from === null ||
        row.covered_until === null ||
        row.covered_from > partFrom ||
        row.covered_until < partTo
      )
        reason ??= row.reason?.trim() || "a scoped grade listing does not cover the window";
    }
    if (!hasCoverage) reason ??= "the scoped grade read has no coverage listing";
    cursor = Math.max(cursor, partTo);
  }
  if (cursor < to) reason ??= outsideWindow;
  return { coverage, runs: runs.sort(compareRuns), reason };
}

function onlyRunKey(keys: ReadonlySet<string>) {
  return keys.size === 1 ? (keys.values().next().value ?? null) : null;
}

/** The saved runs an experiment's pieces name: a grading retry keeps its run's key. */
function runKeysOf(pieces: readonly Piece[], { from, to }: Bounds) {
  const keys = new Set<string>();
  for (const piece of pieces) {
    if (piece.until <= from || piece.since >= to) continue;
    for (const { run_key } of piece.rows) keys.add(run_key);
  }
  return keys;
}

function compareRuns(a: Run, b: Run): number {
  return (
    (a.pushed_at ?? 0) - (b.pushed_at ?? 0) ||
    (a.graded_at ?? -Infinity) - (b.graded_at ?? -Infinity) ||
    (a.run_id ?? 0) - (b.run_id ?? 0) ||
    (a.run_attempt ?? 0) - (b.run_attempt ?? 0)
  );
}

/** A grade row, and why its counts are not its push's grade when they are not. */
type Reading = Run & { countsReason: string | null };
interface Attempts {
  /** Every saved result in run order, copies counted once. */
  rows: Reading[];
  /** One reading per push: its run's current grading attempt. */
  pushes: Reading[];
}

const unclearAttempt = "the scoped grade read does not say which grading attempt saved this result";

/**
 * A push's grade is the result of its run's highest grading attempt alone, the attempt that each
 * saved result names. A new grading job replaces the earlier result even when its own result is
 * unusable. A rerun of publication alone saves the original job's result again, which still names
 * that job's attempt. Copies of one result count once, and two different results of one attempt
 * leave the push unknown.
 */
function readAttempts(runs: readonly Run[]): Attempts {
  const byPush = new Map<string, Run[]>();
  for (const run of runs) {
    const push = JSON.stringify([
      run.repository_id === null ? null : String(run.repository_id),
      run.branch ?? null,
      run.commit,
      run.run_id,
    ]);
    byPush.set(push, [...(byPush.get(push) ?? []), run]);
  }
  const rows: Reading[] = [];
  const pushes: Reading[] = [];
  for (const group of byPush.values()) {
    // `run_attempt` is the attempt whose grading job made the result, null when unproved, and a new
    // grading job without a result still gets its own unknown row (LINUX-2194 plan v418, lines 306
    // and 308; an unplaceable run is incomplete coverage, line 322), so the attempt is taken as
    // given and never re-derived, nor inferred from a row that is absent.
    if (group.some(({ run_id, run_attempt }) => run_id === null || run_attempt === null)) {
      const unclear = group.map((run) => ({ ...run, countsReason: unclearAttempt }));
      rows.push(...unclear);
      pushes.push(...unclear.sort(compareRuns).slice(-1));
      continue;
    }
    const current = Math.max(...group.map(({ run_attempt }) => run_attempt ?? 0));
    const results = new Map<string, Run>();
    for (const run of group) {
      if (run.run_attempt !== current) {
        rows.push({
          ...run,
          countsReason: `grading attempt ${current} of this run replaced this result`,
        });
        continue;
      }
      // A copy from another storage generation or a publication-only rerun differs only in when
      // it was loaded.
      const { loaded_at: _, ...saved } = run;
      const result = JSON.stringify(saved, (_key, value: unknown) =>
        value !== null && typeof value === "object" && !Array.isArray(value)
          ? Object.fromEntries(Object.entries(value).sort(([a], [b]) => (a < b ? -1 : +(a > b))))
          : value
      );
      const copy = results.get(result);
      if (copy === undefined || (run.loaded_at ?? Infinity) < (copy.loaded_at ?? Infinity))
        results.set(result, run);
    }
    const countsReason =
      results.size > 1
        ? `the scoped grade read gives ${results.size} different results for grading attempt ${current} of this run`
        : null;
    const read = [...results.values()].map((run) => ({ ...run, countsReason }));
    rows.push(...read);
    pushes.push(...read.sort(compareRuns).slice(-1));
  }
  return { rows: rows.sort(compareRuns), pushes: pushes.sort(compareRuns) };
}

function nonnegativeInteger(raw: unknown) {
  const value = typeof raw === "string" && raw.trim() !== "" ? Number(raw) : raw;
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : null;
}

function gradeCount(run: Reading, key: string, evidence: "build" | "collector") {
  if (run.countsReason !== null) return { value: null, reason: run.countsReason };
  if (run.state !== "graded") return { value: null, reason: "the run has no standing grade" };
  if (run.grade_failed === null)
    return { value: null, reason: "whether the grade failed is unknown" };
  if (run.grade_failed === true || run.grade_failed === 1)
    return { value: null, reason: "the grade failed" };
  if (run.graded_at === null) return { value: null, reason: "the grade has no completion time" };
  if (run.evidence[evidence] !== "ok")
    return { value: null, reason: `the grade lacks complete ${evidence} evidence` };
  const value = nonnegativeInteger(run.checked[key]);
  return {
    value,
    reason: value === null ? `the grade has no usable checked count for ${key}` : null,
  };
}

function gradeCounts(run: Reading) {
  const functions = gradeCount(run, "built.functions", "build");
  const proofs = gradeCount(run, "built.proofs", "build");
  const links = gradeCount(run, "built.links", "build");
  const points = gradeCount(run, "points", "collector");
  return {
    functions: functions.value,
    proofs: proofs.value,
    links: links.value,
    points: points.value,
    reason: reasons(
      run.reason?.trim() || null,
      functions.reason,
      proofs.reason,
      links.reason,
      points.reason
    ),
  };
}

function auditRun(run: Reading): GradeRun {
  return {
    repositoryId: run.repository_id === null ? null : String(run.repository_id),
    repo: run.repo,
    branch: run.branch ?? null,
    commit: run.commit,
    releaseSlug: run.release_slug ?? null,
    releaseCommit: run.release_commit ?? null,
    runId: run.run_id === null ? null : String(run.run_id),
    runAttempt: run.run_attempt,
    pushedAt: instant(run.pushed_at),
    gradedAt: instant(run.graded_at),
    loadedAt: instant(run.loaded_at),
    state: run.state,
    decisionUrl: run.decision_url ?? null,
    totals: {
      functions: nonnegativeInteger(run.totals?.functions),
      proofs: nonnegativeInteger(run.totals?.proofs),
      links: nonnegativeInteger(run.totals?.links),
      points: nonnegativeInteger(run.totals?.points),
    },
    ...gradeCounts(run),
  };
}

type Endpoint = Pick<GradeRun, "pushedAt" | "functions" | "points">;

function change(from: Endpoint | null, through: Endpoint | null, coversWindow: boolean) {
  if (from?.pushedAt == null || through?.pushedAt == null) return null;
  return {
    from: from.pushedAt,
    through: through.pushedAt,
    coversWindow,
    functions:
      from.functions === null || through.functions === null
        ? null
        : through.functions - from.functions,
    points: from.points === null || through.points === null ? null : through.points - from.points,
  };
}

interface MeasureRead {
  item: MeasureGrades;
  problem: string | null;
}

function readMeasure(
  pieces: readonly Piece[],
  window: Bounds,
  earlier: Bounds,
  measure: string,
  runKey: string,
  priorRunKeys: ReadonlySet<string>,
  replicaReason: string | null
): MeasureRead {
  const current = listing(pieces, window, measure);
  const priorListing = listing(pieces, earlier, measure);
  const beforeProblem =
    priorRunKeys.size > 1
      ? competingRuns
      : (priorListing.reason ??
        (runKey !== onlyRunKey(priorRunKeys)
          ? "the prior listing belongs to another run of the experiment"
          : null));
  const prior = readAttempts(beforeProblem === null ? priorListing.runs : []).pushes;
  const read = readAttempts(current.reason === null ? current.runs : []);
  // The baseline and a window's first push only start a difference, so either is the newest or
  // oldest graded push; the window's end is its newest push, and no older result stands in.
  const priorRun = prior.filter(({ state }) => state === "graded").at(-1);
  const before = priorRun ? auditRun(priorRun) : null;
  const audited =
    current.reason === null && (current.runs.length > 0 || replicaReason === null)
      ? read.rows.map(auditRun)
      : null;
  const graded = read.pushes.filter(({ state }) => state === "graded");
  const newest = read.pushes.at(-1);
  const last = newest?.state === "graded" ? newest : undefined;
  const first = priorRun ?? (graded.length > 1 ? graded[0] : undefined);
  const added = change(
    first ? auditRun(first) : null,
    last ? auditRun(last) : null,
    before !== null
  );
  const missingWindow =
    current.reason ??
    (newest === undefined
      ? (replicaReason ?? "no graded run was pushed in this window")
      : last === undefined
        ? reasons("The newest push in this window has no graded result", gradeCounts(newest).reason)
        : null);
  const missingBaseline =
    beforeProblem !== null
      ? beforeProblem === missingWindow
        ? null
        : reasons("The grade baseline is unknown", beforeProblem)
      : before === null && current.reason === null
        ? "The prior listing gives no usable graded run for this measure"
        : null;
  const endpointReasons = [first, last].flatMap((endpoint, index) => {
    if (added === null || endpoint === undefined) return [];
    const side = index === 0 ? "first" : "last";
    const provider = endpoint.reason?.trim() || null;
    const functions = gradeCount(endpoint, "built.functions", "build").reason;
    const points = gradeCount(endpoint, "points", "collector").reason;
    if (functions === null && points === null) return [];
    const note = provider === functions || provider === points ? null : provider;
    if (functions !== null && functions === points)
      return [
        reasons(`build_functions and points at the ${side} endpoint are unknown`, functions),
        note,
      ];
    return [
      functions === null
        ? null
        : reasons(`build_functions at the ${side} endpoint is unknown`, functions),
      points === null ? null : reasons(`points at the ${side} endpoint is unknown`, points),
      note,
    ];
  });
  const item: MeasureGrades = {
    measure,
    coverage: current.coverage,
    before,
    runs: audited,
    added,
    reason: reasons(missingWindow, missingBaseline, ...endpointReasons),
  };
  return { item, problem: current.reason };
}

interface GradeRead {
  graded: Graded;
  source: Experiment["sources"]["grades"];
}

function gradeSource(
  reason: string | null,
  observedAt: string | null,
  publishedAt: string | null
): GradeRead["source"] {
  return { observedAt, publishedAt, version: publishedAt, reason };
}

function unread(reason: string): GradeRead {
  return { graded: { reason }, source: gradeSource(reason, null, null) };
}

/** The selected experiment's scoped grade listing and last kept observation. */
export function readGraded(
  db: Database,
  experiments: readonly string[],
  bounds: Bounds,
  project: string | undefined,
  replicaUnavailable?: boolean
): GradeRead;
/** The unknown result for a reader with no grade source. */
export function readGraded(): Graded;
export function readGraded(
  db?: Database,
  experiments?: readonly string[],
  bounds?: Bounds,
  project?: string,
  replicaUnavailable = false
): GradeRead | Graded {
  if (db === undefined || experiments === undefined || bounds === undefined)
    return { reason: notConfigured };
  if (project === undefined) return unread(notConfigured);
  const preparation = surfacePreparation(db, gradesSurfaceOf(project));
  const refreshReason = gradeRefreshReason(preparation?.reason);
  if (experiments.length !== 1)
    return unread(refreshReason ?? "grades are shown for one selected experiment at a time");
  const id = experimentIdOf(db, experiments[0] ?? "");
  if (id.experimentId === null) return unread(id.reason);
  const replicaReason = replicaUnavailable
    ? `the grade read for ${id.experimentId} may be incomplete: ${uncheckedReplica}`
    : null;
  if (!preparation?.generation) return unread(refreshReason ?? replicaReason ?? notRead);
  const { from, to, firstPoint = from } = bounds;
  const coverageFrom = firstPoint === to ? firstPoint - 1 : firstPoint;
  const earlier = { from: firstPoint - gradeBaselineMs, to: firstPoint };
  const pieces = db
    .query<{ since: number; until: number; rows: string }, [string, string]>(
      `SELECT since, until, rows FROM experiment_scoped_grade_pieces
       WHERE project = ?1 AND experiment_id = ?2 ORDER BY since`
    )
    .all(project, id.experimentId)
    .map((piece) => ({ ...piece, rows: JSON.parse(piece.rows) as GradeFact[] }));
  const observedAt =
    preparation.observedAt !== null &&
    pieces.some((piece) => piece.until > coverageFrom && piece.since < to)
      ? iso(preparation.observedAt)
      : null;
  // The coverage probe for a window between stored points still needs its containing interval.
  const currentBounds = { from: coverageFrom, to, firstPoint };
  const publication = publicationOf(pieces, currentBounds);
  const publishedAt = publication?.listedAt == null ? null : iso(publication.listedAt);
  const missingTimestamp =
    publication !== null && publishedAt === null
      ? "the scoped grade listing has no publication time"
      : null;
  const currentRunKeys = runKeysOf(pieces, bounds);
  const priorRunKeys = runKeysOf(pieces, { from: from - gradeBaselineMs, to: firstPoint });
  const runKeys = currentRunKeys.size > 0 ? currentRunKeys : priorRunKeys;
  const runKey = onlyRunKey(runKeys);
  if (runKey === null) {
    const problem = runKeys.size > 1 ? competingRuns : listing(pieces, currentBounds).reason;
    const reason = reasons(
      refreshReason,
      problem === noMeasure
        ? `the scoped grade read lists no measure for ${id.experimentId}`
        : problem,
      replicaReason,
      missingTimestamp
    );
    return {
      graded: { reason: reason ?? notRead },
      source: gradeSource(reason, observedAt, publishedAt),
    };
  }
  const measures = new Set<string>();
  for (const piece of pieces) {
    for (const row of piece.rows) {
      if (row.run_key === runKey) measures.add(row.measure);
    }
  }
  const results = [...measures]
    .sort()
    .map((measure) =>
      readMeasure(pieces, currentBounds, earlier, measure, runKey, priorRunKeys, replicaReason)
    );
  const reason = reasons(refreshReason, missingTimestamp, replicaReason);
  return {
    graded: { measures: results.map(({ item }) => item), reason },
    source: gradeSource(
      reasons(reason, ...results.map(({ problem }) => problem)),
      observedAt,
      publishedAt
    ),
  };
}
