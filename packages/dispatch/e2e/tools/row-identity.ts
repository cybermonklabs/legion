import { titleSeparator } from "../configurations";

export const IDENTITY_SEPARATOR = titleSeparator;

export interface RowParts {
  readonly spec: string;
  readonly titlePath: readonly string[];
  readonly project: string;
  readonly case: string;
}

export interface ReportError {
  readonly message?: string;
}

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
  readonly line: number;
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
  refuseSeparator("spec file", parts.spec);
  refuseSeparator("project", parts.project);
  refuseSeparator("case", parts.case ?? "");
  return [parts.spec, ...parts.titlePath, parts.project, parts.case ?? ""].join(IDENTITY_SEPARATOR);
}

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
    for (const child of suite.suites ?? [])
      walk(child, child.title ? [...titles, child.title] : titles);
  };
  for (const file of suites ?? []) walk(file, []);
  return rows;
}
