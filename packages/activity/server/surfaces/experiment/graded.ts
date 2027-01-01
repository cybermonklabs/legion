import type { Database } from "bun:sqlite";
import { surfacePreparation } from "../../model/surface-steps";
import { iso } from "../../selection";
import type { Experiment } from "./contract";
import { type GradeFact, gradeBaselineMs, gradeRefresh, gradesSurfaceOf } from "./grades";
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

/**
 * A push of the CI grade listing, as the record finds it: by its commit and the time it was pushed
 * (a commit pushed twice is two pushes). `grade` is why the push's grade gives no count from its
 * collector (`gradeStanding`), such as a grade that failed or a push CI is still grading, and null
 * where the grade stands.
 */
export interface ListedPush {
  commit: string | null;
  at: number | null;
  grade: string | null;
}

/**
 * The pushes the CI grades' endpoint rule takes for the window (`readMeasure`): `prior`, the newest
 * push of the 7 days before it, whatever it holds; with no prior push, `oldest`, the window's
 * oldest graded push where the window lists two or more graded pushes; and `newest`, the window's
 * newest push, whatever it holds. The record takes its counts at these same pushes, and only where
 * each one's grade stands (`graderCountsOf`). `caveat` says what the count may miss where the grade
 * read itself says so: the 7 days before the window were not read, so the change starts inside the
 * window, or the listing may be incomplete. Where the listing cannot name the pushes, a reason
 * stands in their place.
 */
export type GradePushes =
  | {
      prior: ListedPush | null;
      oldest: ListedPush | null;
      newest: ListedPush | null;
      caveat: string | null;
    }
  | string;

function instant(value: number | null | undefined): string | null {
  return value == null ? null : iso(value);
}

/**
 * The projection's own reason exactly as it sent it, since reader reasons pass through verbatim;
 * null when it sent none or only blanks, which explain nothing, so the read words its own.
 */
function sentReason(reason: string | null | undefined): string | null {
  return reason?.trim() ? reason : null;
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
        reason: sentReason(row.reason),
      });
      if (
        row.state !== "complete" ||
        row.covered_from === null ||
        row.covered_until === null ||
        row.covered_from > partFrom ||
        row.covered_until < partTo
      )
        reason ??= sentReason(row.reason) ?? "a scoped grade listing does not cover the window";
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

/**
 * The scoped read sends one current row for each grading run, the result of the attempt whose
 * grading job made it, so a publication-only rerun still names the original attempt (the grade
 * read's plan). Each run's row is read as given and no attempt is chosen here,
 * since choosing among rows could return an earlier score. Copies of one row, which differ only in
 * when they were loaded, count once. A run with two different rows, or a row that names no run or
 * no attempt, leaves which job supplied the result unclear, so that push is unknown.
 */
function readPushes(runs: readonly Run[]): Reading[] {
  const byRun = new Map<string, Map<string, Run>>();
  for (const run of runs) {
    const { loaded_at: _, ...saved } = run;
    const result = JSON.stringify(saved, (_key, value: unknown) =>
      value !== null && typeof value === "object" && !Array.isArray(value)
        ? Object.fromEntries(Object.entries(value).sort(([a], [b]) => (a < b ? -1 : +(a > b))))
        : value
    );
    // A row that names no workflow run cannot be told from another run's row, only from its copies.
    const key =
      run.run_id === null
        ? result
        : JSON.stringify([
            run.repository_id === null ? null : String(run.repository_id),
            run.branch ?? null,
            run.commit,
            run.run_id,
          ]);
    const rows = byRun.get(key) ?? new Map<string, Run>();
    byRun.set(key, rows);
    const copy = rows.get(result);
    if (copy === undefined || (run.loaded_at ?? Infinity) < (copy.loaded_at ?? Infinity))
      rows.set(result, run);
  }
  return [...byRun.values()]
    .flatMap((rows) => {
      const given = [...rows.values()];
      const shared =
        given.length > 1
          ? `the scoped grade read gives ${given.length} different rows for this run, and it sends one current row for each run`
          : null;
      return given.map((run) => ({
        ...run,
        countsReason: reasons(
          shared,
          run.run_id === null
            ? "the scoped grade read does not name the workflow run of this push"
            : run.run_attempt === null
              ? "the scoped grade read does not say which grading attempt saved this result"
              : null
        ),
      }));
    })
    .sort(compareRuns);
}

function nonnegativeInteger(raw: unknown) {
  const value = typeof raw === "string" && raw.trim() !== "" ? Number(raw) : raw;
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : null;
}

/**
 * Why a run's grade gives no count from the `evidence` source, before any count is read: no
 * standing grade (a push CI is still grading, or whose grading failed), not one output, a grade
 * that failed (a red grading run, also where its collector counted), no completion time, or
 * evidence that is not ok. Null where the grade stands.
 */
function gradeStanding(run: Reading, evidence: "build" | "collector"): string | null {
  if (run.countsReason !== null) return run.countsReason;
  if (run.state !== "graded") return "the run has no standing grade";
  // `result_count` counts the distinct outputs of the selected grading attempt alone (the grade
  // read's plan). More than one is ambiguous output for that attempt, which reads unknown,
  // and a count the projection could not verify cannot show that there was one.
  if (run.result_count == null)
    return "the scoped grade read does not count the outputs of this grading attempt";
  if (run.result_count !== 1)
    return `the scoped grade read counts ${run.result_count} outputs for this grading attempt`;
  if (run.grade_failed === null) return "whether the grade failed is unknown";
  if (run.grade_failed === true || run.grade_failed === 1) return "the grade failed";
  if (run.graded_at === null) return "the grade has no completion time";
  if (run.evidence[evidence] !== "ok") return `the grade lacks complete ${evidence} evidence`;
  return null;
}

function gradeCount(run: Reading, key: string, evidence: "build" | "collector") {
  const standing = gradeStanding(run, evidence);
  if (standing !== null) return { value: null, reason: standing };
  const value = nonnegativeInteger(run.checked[key]);
  return {
    value,
    reason: value === null ? `the grade has no usable checked count for ${key}` : null,
  };
}

/**
 * A run's counts, with the projection's own reason as it was sent; only when it sent none and a
 * count is null does the reason say why here.
 */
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
    reason:
      sentReason(run.reason) ??
      reasons(functions.reason, proofs.reason, links.reason, points.reason),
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
  pushes: GradePushes;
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
  const prior = readPushes(beforeProblem === null ? priorListing.runs : []);
  const read = readPushes(current.reason === null ? current.runs : []);
  const audited =
    current.reason === null && (current.runs.length > 0 || replicaReason === null)
      ? read.map(auditRun)
      : null;
  const supplies = (run: Reading) => {
    const { functions, proofs, links, points } = gradeCounts(run);
    return [functions, proofs, links, points].some((count) => count !== null);
  };
  // `before` and the window's end are the current attempts of the newest pushes. When either
  // supplies no counts the difference is unknown, and no older push or attempt stands in for it
  // (the grade read's plan). Only with no prior push to start from does the window's
  // oldest graded push start the difference.
  const newestPrior = prior.at(-1);
  const baseline = newestPrior !== undefined && supplies(newestPrior) ? newestPrior : undefined;
  const before = baseline ? auditRun(baseline) : null;
  const newest = read.at(-1);
  const last = newest !== undefined && supplies(newest) ? newest : undefined;
  const graded = read.filter(({ state }) => state === "graded");
  const oldest = newestPrior === undefined && graded.length > 1 ? graded[0] : undefined;
  const first =
    newestPrior === undefined
      ? oldest !== undefined && supplies(oldest)
        ? oldest
        : undefined
      : baseline;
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
        ? reasons("The newest push in this window supplies no counts", gradeCounts(newest).reason)
        : null);
  const missingBaseline =
    beforeProblem !== null
      ? beforeProblem === missingWindow
        ? null
        : reasons("The grade baseline is unknown", beforeProblem)
      : current.reason !== null
        ? null
        : newestPrior === undefined
          ? "The prior listing gives no push for this measure"
          : baseline === undefined
            ? reasons(
                "The newest push in the 7 days before the window supplies no counts",
                gradeCounts(newestPrior).reason
              )
            : null;
  const missingStart =
    oldest !== undefined && first === undefined
      ? reasons(
          "The oldest graded push in this window supplies no counts",
          gradeCounts(oldest).reason
        )
      : null;
  const endpointReasons = [first, last].flatMap((endpoint, index) => {
    if (added === null || endpoint === undefined) return [];
    const side = index === 0 ? "first" : "last";
    const provider = sentReason(endpoint.reason);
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
    reason: reasons(missingWindow, missingBaseline, missingStart, ...endpointReasons),
  };
  // A run with no standing grade also gives the projection's own reason, such as `result_missing`
  // for a push CI is still grading, so the record's reason can say which it is.
  const listed = (run: Reading | undefined): ListedPush | null => {
    if (run === undefined) return null;
    const standing = gradeStanding(run, "collector");
    const sent = sentReason(run.reason);
    return {
      commit: run.commit ?? null,
      at: run.pushed_at ?? null,
      grade:
        standing === null || run.state === "graded" || sent === null || sent === standing
          ? standing
          : `${standing}: ${[run.state, sent].filter((part) => part !== null).join(", ")}`,
    };
  };
  // A problem with the 7 days before the window leaves `newestPrior` undefined, so the grades and
  // the record both start at the window's oldest graded push, and the caveat says why.
  const caveat =
    [
      beforeProblem === null
        ? null
        : `the grades of the seven days before the window are not read (${beforeProblem}), so the change starts at the window's oldest graded push`,
      replicaReason === null
        ? null
        : `the CI grade listing of the window may be incomplete (${replicaReason}), so the count may miss a push it does not list`,
    ]
      .filter((part) => part !== null)
      .join("; ") || null;
  const pushes: GradePushes =
    audited === null
      ? (current.reason ?? replicaReason ?? "the grade listing of the window is not complete")
      : { prior: listed(newestPrior), oldest: listed(oldest), newest: listed(newest), caveat };
  return { item, problem: current.reason, pushes };
}

interface GradeRead {
  graded: Graded;
  source: Experiment["sources"]["grades"];
  /** The pushes the record takes its counts at, or why the listing cannot name them. */
  pushes: GradePushes;
}

function gradeSource(
  reason: string | null,
  observedAt: string | null,
  publishedAt: string | null
): GradeRead["source"] {
  return { observedAt, publishedAt, version: publishedAt, reason };
}

function unread(reason: string): GradeRead {
  return { graded: { reason }, source: gradeSource(reason, null, null), pushes: reason };
}

/**
 * The record's pushes where the read lists `measures`. The record holds one count, so every
 * measure's listing must name the same endpoint pushes; a push's grade stands only where it stands
 * in each measure, and a measure whose grade does not stand names itself in the reason.
 */
function sharedPushes(measures: readonly { measure: string; pushes: GradePushes }[]): GradePushes {
  const [first, ...rest] = measures;
  if (first === undefined) return "the scoped grade read lists no measure";
  if (rest.length === 0) return first.pushes;
  const listings: { measure: string; pushes: Exclude<GradePushes, string> }[] = [];
  for (const { measure, pushes } of measures) {
    if (typeof pushes === "string")
      return `the scoped grade read lists ${measures.length} measures, and the listing of ${measure} cannot name the window's pushes (${pushes})`;
    listings.push({ measure, pushes });
  }
  const endpoint = (key: "prior" | "oldest" | "newest"): ListedPush | null | undefined => {
    const named = listings.map(({ pushes }) => pushes[key]);
    const [one] = named;
    if (!named.every((push) => push?.commit === one?.commit && push?.at === one?.at))
      return undefined;
    if (one === null || one === undefined) return null;
    const failed = listings.flatMap(({ measure, pushes }) => {
      const grade = pushes[key]?.grade ?? null;
      return grade === null ? [] : [`${measure}: ${grade}`];
    });
    return { ...one, grade: failed.length === 0 ? null : failed.join("; ") };
  };
  const prior = endpoint("prior");
  const oldest = endpoint("oldest");
  const newest = endpoint("newest");
  if (prior === undefined || oldest === undefined || newest === undefined)
    return `the scoped grade read lists ${measures.length} measures whose listings name different pushes, so no one listing names the record's pushes`;
  const caveats = [
    `the CI grades list ${measures.length} measures (${measures.map(({ measure }) => measure).join(", ")}) and the record holds one count, so it gives the change of at most one of them`,
    ...listings.flatMap(({ pushes }) => (pushes.caveat === null ? [] : [pushes.caveat])),
  ];
  return { prior, oldest, newest, caveat: [...new Set(caveats)].join("; ") };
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
  const refresh = gradeRefresh(preparation?.reason);
  if (!refresh.keepsRead) return unread(refresh.reason);
  const refreshReason = refresh.reason;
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
      pushes: reason ?? notRead,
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
    pushes: sharedPushes(results.map(({ item, pushes }) => ({ measure: item.measure, pushes }))),
  };
}
