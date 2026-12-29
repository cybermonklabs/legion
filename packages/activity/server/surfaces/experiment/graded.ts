import type { Database } from "bun:sqlite";
import { surfacePreparation } from "../../model/surface-steps";
import { iso } from "../../selection";
import type { Experiment, ExperimentSource } from "./contract";
import { type GradeFact, gradeBaselineMs, gradesSurfaceOf } from "./grades";
import { experimentIdOf } from "./merges";

type Graded = Experiment["graded"];
type Repository = Graded["repositories"][number];
type Grade = Repository["grades"][number];
type Run = Extract<GradeFact, { kind: "grade" }>;
interface Bounds {
  from: number;
  to: number;
}
interface Piece {
  since: number;
  until: number;
  rows: GradeFact[];
}

const notConfigured = "no project is configured for the scoped grade read";
const notRead = "the selected experiment's scoped grades have not been read";

function unknown(reason: string): Graded {
  return { repositories: [], functionsAdded: null, pointsAdded: null, coversWindow: false, reason };
}

function refreshReason(reason: string | null | undefined) {
  if (!reason) return null;
  const refusal = /the store refused the read \((ClickHouse|HTTP) (\d+)\)$/.exec(reason);
  if (refusal) {
    const [, source, code] = refusal;
    if (source === "ClickHouse" && (code === "46" || code === "60"))
      return `the store does not hold the scoped grade read (ClickHouse ${code})`;
    if (
      (source === "ClickHouse" && (code === "159" || code === "209")) ||
      (source === "HTTP" && (code === "408" || code === "504"))
    )
      return `the scoped grade read timed out (${source} ${code})`;
    return `the store refused the scoped grade read (${source} ${code})`;
  }
  if (reason.startsWith("its refresh took longer"))
    return `the scoped grade refresh timed out: ${reason}`;
  if (reason.endsWith("the store's answer could not be read"))
    return "the store returned a malformed scoped grade answer";
  return `the scoped grade refresh failed: ${reason.replace(/^its refresh failed: /, "")}`;
}

type Listing = { runKey: string; measure: string; runs: Run[]; reason: null } | { reason: string };

function listing(pieces: readonly Piece[], { from, to }: Bounds): Listing {
  let cursor = from;
  let runKey: string | undefined;
  let measure: string | undefined;
  const runs: Run[] = [];
  for (const piece of pieces) {
    if (piece.until <= from || piece.since >= to) continue;
    if (piece.since > cursor) return { reason: "the scoped grade read does not cover the window" };
    if (piece.rows.length === 0)
      return { reason: "the scoped grade read lists no measure for the selected experiment" };
    const partFrom = Math.max(from, piece.since);
    const partTo = Math.min(to, piece.until);
    let hasCoverage = false;
    for (const row of piece.rows) {
      runKey ??= row.run_key;
      measure ??= row.measure;
      if (runKey !== row.run_key)
        return { reason: "the scoped grade read names more than one saved attempt" };
      if (measure !== row.measure)
        return { reason: "the scoped grade read lists multiple measures for this experiment" };
      if (row.kind === "grade") {
        if (row.pushed_at !== null && row.pushed_at >= partFrom && row.pushed_at < partTo)
          runs.push(row);
        continue;
      }
      hasCoverage = true;
      if (
        row.state !== "complete" ||
        row.covered_from === null ||
        row.covered_until === null ||
        row.covered_from > partFrom ||
        row.covered_until < partTo
      )
        return { reason: row.reason?.trim() || "a scoped grade listing does not cover the window" };
    }
    if (!hasCoverage) return { reason: "the scoped grade read has no coverage listing" };
    cursor = partTo;
  }
  if (runKey === undefined || measure === undefined || cursor < to)
    return { reason: "the scoped grade read does not cover the window" };
  return { runKey, measure, runs: runs.sort(compareRuns), reason: null };
}

function compareRuns(a: Run, b: Run): number {
  return (
    (a.pushed_at ?? 0) - (b.pushed_at ?? 0) ||
    (a.graded_at ?? -Infinity) - (b.graded_at ?? -Infinity) ||
    (a.run_id ?? "").localeCompare(b.run_id ?? "") ||
    (a.run_attempt ?? 0) - (b.run_attempt ?? 0)
  );
}

function gradeOf(run: Run): Grade | null {
  if (!run.commit || run.pushed_at === null) return null;
  const reasons = new Set<string>();
  const reason = run.reason?.trim();
  if (reason) reasons.add(reason);
  if (run.state !== "graded") reasons.add("the run has no standing grade");
  else if (run.grade_failed === null) reasons.add("whether the grade failed is unknown");
  else if (run.grade_failed === true || run.grade_failed === 1) reasons.add("the grade failed");
  else if (run.graded_at === null) reasons.add("the grade has no completion time");
  const passed =
    run.state === "graded" &&
    run.graded_at !== null &&
    (run.grade_failed === false || run.grade_failed === 0);
  function count(key: string, evidence: "build" | "collector") {
    if (!passed) return null;
    if (run.evidence[evidence] !== "ok") {
      reasons.add(`the grade lacks complete ${evidence} evidence`);
      return null;
    }
    const raw = run.checked[key];
    const value = typeof raw === "string" && raw.trim() !== "" ? Number(raw) : raw;
    if (typeof value === "number" && Number.isSafeInteger(value) && value >= 0) return value;
    reasons.add(`the grade has no usable checked count for ${key}`);
    return null;
  }
  return {
    commit: run.commit,
    pushedAt: iso(run.pushed_at),
    gradedAt: run.graded_at === null ? null : iso(run.graded_at),
    functions: count("built.functions", "build"),
    proofs: count("built.proofs", "build"),
    links: count("built.links", "build"),
    points: count("points", "collector"),
    reason: [...reasons].join(". ") || null,
  };
}

function change(from: Grade | null, through: Grade | null, coversWindow: boolean) {
  if (from === null || through === null) return null;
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

function readRepositories(runs: readonly Run[], prior: readonly Run[]) {
  const byRepository = new Map<string, { repo: string; runs: Run[] }>();
  const idsByName = new Map<string, string>();
  const unlistedReasons = new Set<string>();
  for (const run of runs) {
    if (!run.repo || run.repository_id === null || !run.commit) {
      unlistedReasons.add("the scoped grade read does not identify every graded run and its times");
      const reason = run.reason?.trim();
      if (reason) unlistedReasons.add(reason);
      continue;
    }
    const id = String(run.repository_id);
    const repository = byRepository.get(id);
    const namedId = idsByName.get(run.repo);
    if ((repository && repository.repo !== run.repo) || (namedId && namedId !== id))
      return {
        repositories: [],
        reason: "the scoped grade read names a repository inconsistently",
      };
    if (repository === undefined) byRepository.set(id, { repo: run.repo, runs: [run] });
    else repository.runs.push(run);
    idsByName.set(run.repo, id);
  }
  const repositories: Repository[] = [];
  for (const [id, { repo, runs: repositoryRuns }] of byRepository) {
    const earlier = prior.findLast(
      (run) => run.state === "graded" && String(run.repository_id) === id
    );
    const before = earlier ? gradeOf(earlier) : null;
    const standing = repositoryRuns.filter((run) => run.state === "graded");
    const first = standing[0];
    const last = standing.at(-1);
    const grades = repositoryRuns.flatMap((run) => gradeOf(run) ?? []);
    const baseline = earlier ? before : first && first !== last ? gradeOf(first) : null;
    repositories.push({
      repo,
      before,
      grades,
      added: change(baseline, last ? gradeOf(last) : null, before !== null),
    });
  }
  return {
    repositories: repositories.sort((a, b) => a.repo.localeCompare(b.repo)),
    reason: [...unlistedReasons].join(". ") || null,
  };
}

function total(repositories: readonly Repository[], field: "functions" | "points") {
  let sum = 0;
  for (const repository of repositories) {
    const value = repository.added?.[field];
    if (value == null) return null;
    sum += value;
  }
  return Number.isSafeInteger(sum) ? sum : null;
}

interface GradeRead {
  graded: Graded;
  source: ExperimentSource;
}

/** The selected experiment's scoped grade listing and last kept observation. */
export function readGraded(
  db: Database,
  experiments: readonly string[],
  bounds: Bounds,
  project: string | undefined
): GradeRead;
/** The unknown result for a reader with no grade source. */
export function readGraded(): Graded;
export function readGraded(
  db?: Database,
  experiments?: readonly string[],
  bounds?: Bounds,
  project?: string
): GradeRead | Graded {
  if (db === undefined || experiments === undefined || bounds === undefined)
    return unknown(notConfigured);
  const unread = (reason: string, observedAt: string | null = null) => ({
    graded: unknown(reason),
    source: { observedAt, reason },
  });
  if (project === undefined) return unread(notConfigured);
  const preparation = surfacePreparation(db, gradesSurfaceOf(project));
  const failure = refreshReason(preparation?.reason);
  if (experiments.length !== 1)
    return unread(failure ?? "grades are shown for one selected experiment at a time");
  const id = experimentIdOf(db, experiments[0] ?? "");
  if (id.experimentId === null) return unread(id.reason);
  if (!preparation?.generation) return unread(failure ?? notRead);
  const { from, to } = bounds;
  const coverageFrom = from === to ? from - 1 : from;
  const earlier = { from: from - gradeBaselineMs, to: from };
  const pieces = db
    .query<{ since: number; until: number; rows: string }, [string, string, number, number]>(
      `SELECT since, until, rows FROM experiment_scoped_grade_pieces
       WHERE project = ?1 AND experiment_id = ?2 AND until > ?3 AND since < ?4 ORDER BY since`
    )
    .all(project, id.experimentId, earlier.from, to)
    .map((piece) => ({ ...piece, rows: JSON.parse(piece.rows) as GradeFact[] }));
  const observedAt =
    preparation.observedAt !== null &&
    pieces.some((piece) => piece.until > coverageFrom && piece.since < to)
      ? iso(preparation.observedAt)
      : null;
  const current = listing(pieces, { from: coverageFrom, to });
  if (current.reason !== null)
    return unread([failure, current.reason].filter(Boolean).join(". "), observedAt);

  const before = listing(pieces, earlier);
  const prior =
    before.reason === null && before.runKey === current.runKey && before.measure === current.measure
      ? before.runs
      : [];
  const { repositories, reason: gap } = readRepositories(from === to ? [] : current.runs, prior);
  const functionsAdded = gap === null ? total(repositories, "functions") : null;
  const pointsAdded = gap === null ? total(repositories, "points") : null;
  const missingChange =
    gap === null && (functionsAdded === null || pointsAdded === null)
      ? "the scoped grades do not establish a change in every checked count"
      : null;
  const reason = [failure, gap, missingChange].filter(Boolean).join(". ") || null;
  return {
    graded: {
      scoped: true,
      repositories,
      functionsAdded,
      pointsAdded,
      coversWindow:
        gap === null &&
        repositories.length > 0 &&
        repositories.every((row) => row.added?.coversWindow),
      reason,
    },
    source: { observedAt, reason },
  };
}
