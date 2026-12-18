/** The one spelling of a browser row's identity, which every tool that names a row across reports
 *  reads: `planted-fault.ts`, `row-diff.ts`, `lane-cost.ts` and `e2e/row-moves.ts`'s keys.
 *
 *    <spec file> › <title path> › <project> › <parameterized case>
 *
 *  - the spec file is its path from `packages/dispatch` (`e2e/pipeline.e2e.ts`), whatever
 *    directory the run's checkout was in, so a report from CI and one from a dev box name a row
 *    alike;
 *  - the title path is each `describe` title below the file and the test's own title, as
 *    Playwright's list reporter joins them;
 *  - the project is the Playwright project the row ran in;
 *  - the case is the description of the row's own annotation of type `case`, and empty when it
 *    has none, so a row with no case ends in ` › `. Playwright refuses two tests of one title
 *    path in one file, so a row that loops over its inputs already differs by title; the case is
 *    for a move that pairs one original row with a new row whose title names its input
 *    differently, so that the pair keeps the input it was run with.
 *
 *  A rowId of `e2e/leg-rows.ts` is a different thing: the merge job's JSON spelling of a leg's
 *  row lists, which never leaves one run.
 *
 *  The module runs no command; it builds an identity from parts, parses one back, and reads every
 *  row of a merged Playwright JSON report (`bunx playwright merge-reports --reporter=json`). */
import { titleSeparator } from "../configurations";

/** The separator between the parts, which is also the one between titles. */
export const IDENTITY_SEPARATOR = titleSeparator;

export interface RowParts {
  /** From `packages/dispatch`: `e2e/x.e2e.ts`. */
  readonly spec: string;
  readonly titlePath: readonly string[];
  readonly project: string;
  /** Empty for a row with no case annotation. */
  readonly case: string;
}

export interface ReportError {
  readonly message?: string;
}

/** One attempt of a row, as the JSON report gives it. A field the report left out reads as -1 or
 *  "", never as a value that could pass for a real one. */
export interface ReportResult {
  readonly status: string;
  readonly duration: number;
  readonly retry: number;
  readonly startTime: string;
  readonly workerIndex: number;
  readonly parallelIndex: number;
  readonly errors: readonly ReportError[];
}

export interface ReportRow {
  readonly identity: string;
  readonly parts: RowParts;
  /** The line of the row's `test(` call in its spec file. */
  readonly line: number;
  /** Playwright's verdict over every attempt: expected, unexpected, flaky or skipped. */
  readonly status: string;
  readonly results: readonly ReportResult[];
}

interface Annotation {
  readonly type: string;
  readonly description?: string;
}

interface JsonResult {
  readonly status?: string;
  readonly duration?: number;
  readonly retry?: number;
  readonly startTime?: string;
  readonly workerIndex?: number;
  readonly parallelIndex?: number;
  readonly errors?: readonly ReportError[];
  readonly error?: ReportError;
}

interface JsonTest {
  readonly projectName?: string;
  readonly status?: string;
  readonly annotations?: readonly Annotation[];
  readonly results?: readonly JsonResult[];
}

interface JsonSpec {
  readonly title?: string;
  readonly file?: string;
  readonly line?: number;
  readonly tests?: readonly JsonTest[];
}

interface JsonSuite {
  readonly title?: string;
  readonly file?: string;
  readonly specs?: readonly JsonSpec[];
  readonly suites?: readonly JsonSuite[];
}

export interface JsonReport {
  readonly config?: { readonly rootDir?: string };
  readonly suites?: readonly JsonSuite[];
  readonly errors?: readonly ReportError[];
}

function refuseSeparator(name: string, value: string): void {
  if (value.includes(IDENTITY_SEPARATOR)) {
    throw new Error(
      `a row's ${name} may not hold "${IDENTITY_SEPARATOR}": ${JSON.stringify(value)}`
    );
  }
}

export function rowIdentity(parts: {
  readonly spec: string;
  readonly titlePath: readonly string[];
  readonly project: string;
  readonly case?: string;
}): string {
  if (parts.titlePath.length === 0) {
    throw new Error(`a row of ${parts.spec} in ${parts.project} has no title`);
  }
  // A title may hold the separator, since it splits back into titles that join to the same
  // identity; the spec, the project and the case are found by their place, so they may not.
  refuseSeparator("spec file", parts.spec);
  refuseSeparator("project", parts.project);
  refuseSeparator("case", parts.case ?? "");
  return [parts.spec, ...parts.titlePath, parts.project, parts.case ?? ""].join(IDENTITY_SEPARATOR);
}

/** The parts of an identity: the first is the spec file, the last the case, the one before it the
 *  project, and the rest the titles. An identity whose empty case lost its trailing space, as a
 *  hand-written one often does, reads the same. */
export function parseRowIdentity(identity: string): RowParts {
  const spelled = identity.endsWith(IDENTITY_SEPARATOR.trimEnd()) ? `${identity} ` : identity;
  const parts = spelled.split(IDENTITY_SEPARATOR);
  if (parts.length < 4) {
    throw new Error(
      `a row identity has four parts, <spec file> › <title path> › <project> › <case>, ` +
        `the case empty for a row with none: ${JSON.stringify(identity)}`
    );
  }
  return {
    spec: parts[0],
    titlePath: parts.slice(1, -2),
    project: parts[parts.length - 2],
    case: parts[parts.length - 1],
  };
}

/** A report's file, which Playwright gives relative to the config's `rootDir`, as a path from
 *  `packages/dispatch`. */
export function specPath(rootDir: string, file: string): string {
  const absolute = `${rootDir.replace(/\/+$/u, "")}/${file}`;
  const marker = "/packages/dispatch/";
  const at = absolute.lastIndexOf(marker);
  if (at < 0) {
    throw new Error(
      `the report's rootDir ${rootDir} is not under packages/dispatch, so its file ${file} has no ` +
        "path from packages/dispatch"
    );
  }
  return absolute.slice(at + marker.length);
}

export function caseOf(annotations: readonly Annotation[] | undefined): string {
  return annotations?.find((annotation) => annotation.type === "case")?.description ?? "";
}

function resultOf(result: JsonResult): ReportResult {
  return {
    duration: result.duration ?? -1,
    errors: result.errors ?? (result.error === undefined ? [] : [result.error]),
    parallelIndex: result.parallelIndex ?? -1,
    retry: result.retry ?? -1,
    startTime: result.startTime ?? "",
    status: result.status ?? "",
    workerIndex: result.workerIndex ?? -1,
  };
}

/** Every row of a merged JSON report, one for each test of each spec: a row in each project it
 *  was listed in, skipped or not. */
export function reportRows(report: unknown): readonly ReportRow[] {
  const { config, suites } = (report ?? {}) as JsonReport;
  const rootDir = config?.rootDir;
  if (typeof rootDir !== "string" || rootDir === "") {
    throw new Error(
      "the report has no config.rootDir, so its files have no path from packages/dispatch; read a " +
        "report that `playwright merge-reports --reporter=json` or the json reporter wrote"
    );
  }
  const rows: ReportRow[] = [];
  const walk = (suite: JsonSuite, titles: readonly string[]): void => {
    for (const spec of suite.specs ?? []) {
      const file = spec.file ?? suite.file ?? "";
      for (const test of spec.tests ?? []) {
        const parts: RowParts = {
          case: caseOf(test.annotations),
          project: test.projectName ?? "",
          spec: specPath(rootDir, file),
          titlePath: [...titles, spec.title ?? ""],
        };
        rows.push({
          identity: rowIdentity(parts),
          line: spec.line ?? 0,
          parts,
          results: (test.results ?? []).map(resultOf),
          status: test.status ?? "",
        });
      }
    }
    // A describe with no title adds nothing to a row's titles, as Playwright's titlePath() and
    // main's row readers (e2e/configurations.ts rowsOfListing, e2e/tools/shard-weights.ts) leave it.
    for (const child of suite.suites ?? [])
      walk(child, child.title ? [...titles, child.title] : titles);
  };
  // A top-level suite is a file; its title is the file's path, not a describe title.
  for (const file of suites ?? []) walk(file, []);
  return rows;
}
