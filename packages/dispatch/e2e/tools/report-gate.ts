// Job: The CI merge step runs this to reject unmarked slow rows and excessive timeouts.
import {
  appendFileSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";
import ts from "typescript";
import { type BoundName, runBounded } from "../__tests__/bounded-subprocess";
import { listing } from "../__tests__/playwright-listing";
import { jobTags } from "../configurations";
import { downloadReport, type MainArtifact, mainArtifacts } from "./shard-weights";

const tags = ["no tag", ...jobTags] as const;
type JobTag = (typeof tags)[number];
const listNames = ["slow-rows.txt", "timeouts.txt"] as const;
const listsDirectory = "e2e/report-gate";
const recordFile = `${listsDirectory}/slowest.json`;
const slowMs = 2_000;
const timeoutPolicyMs = 60_000;
const timeoutProbeMs = 1;

/** `node` with every wrapper that changes no value taken off: parentheses, `await`, `!`, `as`,
 *  `satisfies` and a type assertion. */
function unwrapped(node: ts.Expression): ts.Expression {
  let inner = node;
  while (
    ts.isParenthesizedExpression(inner) ||
    ts.isAwaitExpression(inner) ||
    ts.isNonNullExpression(inner) ||
    ts.isAsExpression(inner) ||
    ts.isSatisfiesExpression(inner) ||
    ts.isTypeAssertionExpression(inner)
  ) {
    inner = inner.expression;
  }
  return inner;
}

interface Project {
  id?: string;
  name: string;
  timeout: number;
}

export interface Report {
  suites: ReportSuite[];
  config?: { projects?: Project[]; metadata?: unknown };
  stats?: { unexpected: number; flaky: number };
}

interface ReportSuite {
  title: string;
  specs?: ReportSpec[];
  suites?: ReportSuite[];
}

interface ReportSpec {
  title: string;
  file: string;
  line: number;
  column?: number;
  tags: string[];
  tests: ReportTest[];
}

interface ReportTest {
  projectId?: string;
  projectName: string;
  timeout: number;
  annotations?: { type: string }[];
  results: { duration: number; status: string }[];
}

export interface GateOptions {
  source: string;
  record: string;
  lists: string;
  earlierTree?: boolean;
  base?: string;
  /** The directory the command ran from, for --base, not the tree being listed. */
  cwd?: string;
  listingBound?: BoundName;
}

interface Observation {
  key: string;
  project: string;
  tag: JobTag;
  ms: number;
  reportTimeout: number;
  reportProjectTimeout: number | undefined;
  lastPassed: boolean;
}

interface ListedTest {
  path: string;
  line: number;
  column: number;
  test: ReportTest;
  projectTimeout: number | undefined;
}

export interface ResolvedRow extends Observation {
  file: ts.SourceFile;
  call: ts.CallExpression;
  listed: ListedTest;
}

interface UnresolvedRow extends Observation {
  reason: string;
}

export interface PassingRow {
  maxMs: number;
  observations: Observation[];
}

interface Resolution {
  resolved: ResolvedRow[];
  missing: UnresolvedRow[];
  files: number;
  listings: ReadonlyMap<JobTag, ListingPair>;
}

export interface GateResult {
  code: 0 | 1 | 2;
  lines: string[];
  resolved: ResolvedRow[];
  passedOver: UnresolvedRow[];
}

interface Violation {
  rule: string;
  key: string;
  projects: readonly string[];
  ms?: number;
  timeout?: number | string;
  detail?: string;
}

/** A top-level suite is the file. Its nested suites add the describe titles, not their lines. */
function* specsOf(suite: ReportSuite, path: string[]): Generator<[string, ReportSpec]> {
  for (const spec of suite.specs ?? []) yield [JSON.stringify([...path, spec.title]), spec];
  for (const child of suite.suites ?? []) yield* specsOf(child, [...path, child.title]);
}

export async function readReport(path: string): Promise<Report> {
  // census: checks how source is written: reads no code but the Playwright JSON report a run wrote
  return Bun.file(path).json();
}

function projectsOf(report: Report): Map<string, number> {
  return new Map(
    (report.config?.projects ?? []).map((project) => [project.id ?? project.name, project.timeout])
  );
}

function slowestPassing(test: ReportTest): number {
  let ms = -1;
  for (const result of test.results) {
    if (result.status === "passed") ms = Math.max(ms, result.duration);
  }
  return ms;
}

/** Pool passing durations by source key, keeping one observation per job and project. */
export function passingRows(
  report: Report,
  rows = new Map<string, PassingRow>()
): Map<string, PassingRow> {
  const projects = projectsOf(report);
  for (const suite of report.suites) {
    for (const [key, spec] of specsOf(suite, [suite.title])) {
      const tag = tags.find((tag) => tag !== "no tag" && spec.tags.includes(tag)) ?? "no tag";
      for (const test of spec.tests) {
        const ms = slowestPassing(test);
        if (ms < 0) continue;
        let row = rows.get(key);
        if (!row) {
          row = { maxMs: ms, observations: [] };
          rows.set(key, row);
        }
        row.maxMs = Math.max(row.maxMs, ms);
        const project = test.projectName;
        const index = row.observations.findIndex(
          (other) => other.tag === tag && other.project === project
        );
        if (index >= 0 && row.observations[index].ms > ms) continue;
        const observation = {
          key,
          tag,
          project,
          ms,
          reportTimeout: test.timeout,
          reportProjectTimeout: projects.get(test.projectId ?? project),
          lastPassed: test.results.at(-1)?.status === "passed",
        };
        if (index < 0) row.observations.push(observation);
        else row.observations[index] = observation;
      }
    }
  }
  return rows;
}

/** Direct files and downloaded artifacts are single reports; a parent of artifacts is a batch. */
function reportPaths(path: string): string[] {
  const kind = statSync(path, { throwIfNoEntry: false });
  if (kind?.isFile()) return [path];
  if (!kind?.isDirectory()) return [];
  const report = join(path, "report.json");
  if (statSync(report, { throwIfNoEntry: false })?.isFile()) return [report];
  const paths = [];
  for (const entry of readdirSync(path, { withFileTypes: true })) {
    if (!entry.isDirectory()) continue;
    const child = join(path, entry.name, "report.json");
    if (statSync(child, { throwIfNoEntry: false })?.isFile()) paths.push(child);
  }
  return paths.sort();
}

interface RecordRun {
  run: number | string;
  commit: string | null;
  branch: string | null;
  artifact: number | null;
}

interface RecordInputs {
  runs: RecordRun[];
  rows: Map<string, number>;
}

function recordTimes(report: Report, rows: Map<string, number>): void {
  for (const suite of report.suites) {
    for (const [key, spec] of specsOf(suite, [suite.title])) {
      const previous = rows.get(key) ?? -1;
      let ms = previous;
      for (const test of spec.tests) ms = Math.max(ms, slowestPassing(test));
      if (!Number.isSafeInteger(ms)) throw new Error(`${key}: invalid passing duration ${ms}`);
      if (ms > previous) rows.set(key, ms);
    }
  }
}

/** Write only the selected green reports to keepReports, in <run>/report.json. */
export async function recordMain(
  count: number,
  keepReports?: string,
  artifacts: Iterable<MainArtifact> = mainArtifacts(),
  download = downloadReport
): Promise<RecordInputs> {
  if (keepReports !== undefined) {
    mkdirSync(keepReports, { recursive: true });
    if (readdirSync(keepReports).length > 0) {
      throw new Error(`--keep-reports needs an empty directory: ${keepReports}`);
    }
  }
  const scratch = mkdtempSync(join(keepReports ?? tmpdir(), "report-gate-record-"));
  const runs: RecordRun[] = [];
  const rows = new Map<string, number>();
  const seen = new Set<number>();
  try {
    for (const { run, id, commit, branch } of artifacts) {
      if (seen.has(run)) continue;
      seen.add(run);
      const file = download({ id }, join(scratch, `${run}.json`));
      const report = await readReport(file);
      if (report.stats?.unexpected !== 0) {
        rmSync(file);
        continue;
      }
      recordTimes(report, rows);
      if (keepReports !== undefined) {
        const dir = join(keepReports, String(run));
        mkdirSync(dir);
        renameSync(file, join(dir, "report.json"));
      } else {
        rmSync(file);
      }
      runs.push({ run, commit, branch, artifact: id });
      if (runs.length === count) return { runs, rows };
    }
    throw new Error(`UNKNOWN: found ${runs.length} green runs of main; needed ${count}`);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

async function recordDirectory(dir: string, limit: number | undefined): Promise<RecordInputs> {
  if (!statSync(dir, { throwIfNoEntry: false })?.isDirectory()) {
    throw new Error(`UNKNOWN: no report directory at ${dir}`);
  }
  const paths = reportPaths(dir).map((file) => {
    const run = basename(resolve(dirname(file)));
    return { file, run, id: /^\d+$/.test(run) ? BigInt(run) : undefined };
  });
  // GitHub run ids increase numerically. Put other local directory names after them.
  paths.sort((a, b) => {
    if (a.id !== b.id) {
      if (a.id === undefined) return 1;
      if (b.id === undefined) return -1;
      return a.id < b.id ? 1 : -1;
    }
    return a.run < b.run ? 1 : a.run > b.run ? -1 : 0;
  });
  if (!paths.length) throw new Error(`UNKNOWN: no report at ${dir}`);
  const runs: RecordRun[] = [];
  const rows = new Map<string, number>();
  for (const { file, run } of paths) {
    recordTimes(await readReport(file), rows);
    runs.push({ run, commit: null, branch: null, artifact: null });
    if (runs.length === limit) break;
  }
  return { runs, rows };
}

const stockEnvironment = [{}];
const jobEnvironments: Record<JobTag, Record<string, string>[]> = {
  "no tag": stockEnvironment,
  "job-visual": stockEnvironment,
  "job-embedder": [{ DISPATCH_E2E_EMBEDDER: "fake" }],
  "job-multiprocess": [
    // The job's two-builds run names a B dist, which selects the two-builds spec. A listing serves
    // no build, so B names A's dist from packages/envoy (`webDistOf`): with no B binary, the
    // cross-build spec refuses any other dist at load.
    {
      DISPATCH_E2E_PROCESSES: "2",
      DISPATCH_E2E_EMBEDDER: "1",
      DISPATCH_E2E_WEB_DIST_B: "../dispatch/web/dist",
    },
    { DISPATCH_E2E_PROCESSES: "2", DISPATCH_E2E_EMBEDDER: "1" },
    { DISPATCH_E2E_PROCESSES: "2", DISPATCH_E2E_SIGNIN: "oidc" },
  ],
};

type JobListing = Map<string, Map<string, ListedTest>>;

interface ListingPair {
  first: PromiseSettledResult<JobListing>;
  probe: PromiseSettledResult<JobListing>;
}

/** Wait for every listing, then throw the first failure in the original listing order. */
async function listingsInOrder<T>(pending: Promise<T>[]): Promise<T[]> {
  return (await Promise.allSettled(pending)).map((result) => {
    if (result.status === "rejected") throw result.reason;
    return result.value;
  });
}

/** The wildcard includes projects Playwright excludes from its default run. */
async function listSource(
  source: string,
  tag: JobTag,
  files?: ReadonlySet<string>,
  probe = false,
  bound: BoundName = "listing"
): Promise<JobListing> {
  // Playwright treats a positional file argument as a regular expression on the absolute path.
  const filter = files
    ? `^(?:${[...files].map((file) => file.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("|")})$`
    : undefined;
  const extra = [
    "--project=*",
    ...(probe ? [`--timeout=${timeoutProbeMs}`] : []),
    "--pass-with-no-tests",
    ...(filter ? [filter] : []),
  ];
  const config = join(source, "playwright.config.ts");
  const cwd = dirname(source);
  const reports = await listingsInOrder(
    jobEnvironments[tag].map(async (env) => {
      const { HOME, PATH, TMPDIR } = process.env;
      // Playwright clears old transforms by source path, so siblings can delete a live source map.
      const cache = mkdtempSync(join(tmpdir(), "report-gate-listing-"));
      try {
        const environment = { HOME, PATH, TMPDIR, PWTEST_CACHE_DIR: cache, ...env };
        return (await listing(import.meta.url, config, environment, extra, [], bound, {
          cache: false,
          cwd,
        })) as Report;
      } finally {
        rmSync(cache, { recursive: true, force: true });
      }
    })
  );
  const listed: JobListing = new Map();
  for (const report of reports) {
    const projects = projectsOf(report);
    for (const suite of report.suites) {
      for (const [key, spec] of specsOf(suite, [suite.title])) {
        let tests = listed.get(key);
        if (!tests) {
          tests = new Map();
          listed.set(key, tests);
        }
        for (const test of spec.tests) {
          tests.set(test.projectName, {
            path: join(source, spec.file),
            line: spec.line,
            column: spec.column ?? 1,
            test,
            projectTimeout: projects.get(test.projectId ?? test.projectName),
          });
        }
      }
    }
  }
  return listed;
}

function callAt(file: ts.SourceFile, line: number, column: number): ts.CallExpression | undefined {
  const point = file.getPositionOfLineAndCharacter(line - 1, column - 1);
  function visit(node: ts.Node): ts.CallExpression | undefined {
    if (point < node.getFullStart() || point >= node.end) return;
    // Playwright's stack location can point to the callee or to the opening parenthesis.
    if (
      ts.isCallExpression(node) &&
      point >= node.expression.getStart(file) &&
      point < node.arguments.pos
    ) {
      return node;
    }
    return ts.forEachChild(node, visit);
  }
  return visit(file);
}

/** Find each passing row's call in this tree, never at a position reported by a test run. */
async function resolveRows(
  rows: ReadonlyMap<string, PassingRow>,
  source: string,
  bound: BoundName
): Promise<Resolution> {
  source = resolve(source);
  const filesByTag = new Map<JobTag, Set<string>>();
  for (const [key, row] of rows) {
    const path = join(source, (JSON.parse(key) as string[])[0]);
    for (const observation of row.observations) {
      const tag = listingTag(observation.tag);
      let paths = filesByTag.get(tag);
      if (!paths) {
        paths = new Set();
        filesByTag.set(tag, paths);
      }
      paths.add(path);
    }
  }
  const listings = new Map(
    await Promise.all(
      [...filesByTag].map(async ([tag, paths]) => {
        const [first, probe] = await Promise.allSettled([
          listSource(source, tag, tag === "no tag" ? undefined : paths, false, bound),
          listSource(source, tag, paths, true, bound),
        ]);
        return [tag, { first, probe }] as const;
      })
    )
  );
  const files = new Map<string, ts.SourceFile>();
  const resolved: ResolvedRow[] = [];
  const missing: UnresolvedRow[] = [];
  for (const [key, row] of rows) {
    for (const observation of row.observations) {
      // Surface a listing failure when its tag is first needed, just as with the source reads.
      const listing = listings.get(listingTag(observation.tag))?.first;
      if (listing?.status === "rejected") throw listing.reason;
      const candidates = listing?.value.get(key);
      // A renamed project does not rename the source row. Prefer the matching project's metadata.
      const listed = candidates?.get(observation.project) ?? candidates?.values().next().value;
      if (!listed) {
        missing.push({ ...observation, reason: "row missing from Playwright listing" });
        continue;
      }
      let file = files.get(listed.path);
      if (!file) {
        file = ts.createSourceFile(
          listed.path,
          // census: checks how source is written: parses the spec a row's listing names to find the test call at its line
          readFileSync(listed.path, "utf8"),
          {
            jsDocParsingMode: ts.JSDocParsingMode.ParseNone,
            languageVersion: ts.ScriptTarget.Latest,
          },
          true
        );
        files.set(listed.path, file);
      }
      const call = callAt(file, listed.line, listed.column);
      if (call) resolved.push({ ...observation, call, file, listed });
      else
        missing.push({
          ...observation,
          reason: `no call at ${listed.path}:${listed.line}:${listed.column}`,
        });
    }
  }
  return { resolved, missing, files: files.size, listings };
}

function groupByKey<Row extends Observation>(rows: readonly Row[]): Map<string, Row[]> {
  const groups = new Map<string, Row[]>();
  for (const row of rows) {
    const group = groups.get(row.key);
    if (group) group.push(row);
    else groups.set(row.key, [row]);
  }
  return groups;
}

const markerPattern = /^\/\/\s*SLOW\(>=2s\):\s*(?<reason>.+?)\s*$/u;

function markerAbove(call: ts.CallExpression, file: ts.SourceFile): boolean {
  const { text } = file;
  for (const { pos, end } of ts.getLeadingCommentRanges(text, call.getFullStart()) ?? []) {
    if (!markerPattern.exec(text.slice(pos, end))?.groups?.reason.trim()) continue;
    const { character } = file.getLineAndCharacterOfPosition(pos);
    if (text.slice(pos - character, pos).trim() === "") return true;
  }
  return false;
}

function hasMarker(row: ResolvedRow): boolean {
  if (markerAbove(row.call, row.file)) return true;
  for (let parent: ts.Node | undefined = row.call.parent; parent; parent = parent.parent) {
    if (!ts.isCallExpression(parent)) continue;
    let callee = parent.expression;
    while (ts.isPropertyAccessExpression(callee)) {
      if (
        callee.name.text === "describe" &&
        ts.isIdentifier(callee.expression) &&
        callee.expression.text === "test"
      ) {
        if (markerAbove(parent, row.file)) return true;
        break;
      }
      callee = callee.expression;
    }
  }
  return false;
}

function keysInList(text: string, path: string): Set<string> {
  if (text === "") return new Set();
  const lines = text.split(/\r?\n/);
  if (lines.at(-1) === "") lines.pop();
  let previous = "";
  for (const [index, line] of lines.entries()) {
    if (!line || line <= previous)
      throw new Error(`${path}:${index + 1}: allow-list keys must be nonempty, unique and sorted`);
    const parts: unknown = JSON.parse(line);
    if (
      !Array.isArray(parts) ||
      parts.length < 2 ||
      !parts.every((part) => typeof part === "string") ||
      JSON.stringify(parts) !== line
    ) {
      throw new Error(`${path}:${index + 1}: not a row key`);
    }
    previous = line;
  }
  return new Set(lines);
}

function readLists(
  options: GateOptions,
  lines: string[],
  violations: Violation[],
  rows: ReadonlyMap<string, PassingRow>
) {
  const lists = listNames.map((name) => resolve(options.lists, name));
  // census: checks how source is written: reads no code but the slow-rows and timeouts lists of row keys
  const [slow, timeouts] = lists.map((path) => keysInList(readFileSync(path, "utf8"), path));
  if (!options.base) {
    lines.push("The only-shrink check did not run: no --base was given.");
    return { slow, timeouts };
  }
  const cwd = options.cwd ?? process.cwd();
  const env = { ...process.env, LC_ALL: "C" };
  const git = (...args: string[]) => Bun.spawnSync(["git", ...args], { cwd, env });
  const root = git("rev-parse", "--show-toplevel");
  if (root.exitCode !== 0) throw new Error(root.stderr.toString().trim());
  const tree = git("rev-parse", "--verify", "--end-of-options", `${options.base}^{tree}`);
  if (tree.exitCode !== 0)
    throw new Error(`Cannot read base ${options.base}: ${tree.stderr.toString().trim()}`);
  for (const [index, head] of [slow, timeouts].entries()) {
    const path = relative(root.stdout.toString().trim(), lists[index]);
    const object = `${tree.stdout.toString().trim()}:${path}`;
    const base = git("show", object);
    if (base.exitCode !== 0) {
      const error = base.stderr.toString().trim();
      if (!error.includes("does not exist in") && !error.includes("exists on disk, but not in"))
        throw new Error(error);
      lines.push(`The only-shrink check did not run for ${path}: ${options.base} holds no list.`);
      continue;
    }
    const before = keysInList(base.stdout.toString(), `${options.base}:${path}`);
    for (const key of head) {
      if (before.has(key)) continue;
      const row = rows.get(key);
      violations.push({
        rule: "only-shrink",
        key,
        projects: row?.observations.map((row) => row.project) ?? [],
        ms: row?.maxMs,
        timeout:
          row && Math.max(...row.observations.map((observation) => observation.reportTimeout)),
        detail: `added to ${path}`,
      });
    }
  }
  return { slow, timeouts };
}

type TimeoutRef = { expression: ts.Expression; args?: TimeoutArguments };
type TimeoutArguments = ReadonlyMap<ts.ParameterDeclaration, TimeoutRef | "testInfo">;
type Scalar = boolean | number | string;
type TimeoutEffect = { kind: "slow" } | { kind: "set"; value?: TimeoutRef } | { kind: "unread" };
type TimeoutBody = ts.FunctionLikeDeclaration & { body: ts.ConciseBody };
type Site = { call: ts.CallExpression; guarded: boolean };

function constValue(node: ts.Declaration | undefined): ts.Expression | undefined {
  return node && ts.isVariableDeclaration(node) && (node.parent.flags & ts.NodeFlags.Const) !== 0
    ? node.initializer
    : undefined;
}

function typedBody(node: ts.Node | undefined): TimeoutBody | undefined {
  if (
    node &&
    (ts.isFunctionDeclaration(node) ||
      ts.isFunctionExpression(node) ||
      ts.isArrowFunction(node) ||
      ts.isMethodDeclaration(node)) &&
    node.body
  ) {
    return node as TimeoutBody;
  }
}

function numericOperator(kind: ts.SyntaxKind): ((a: number, b: number) => number) | undefined {
  switch (kind) {
    case ts.SyntaxKind.PlusToken:
      return (a, b) => a + b;
    case ts.SyntaxKind.MinusToken:
      return (a, b) => a - b;
    case ts.SyntaxKind.AsteriskToken:
      return (a, b) => a * b;
    case ts.SyntaxKind.SlashToken:
      return (a, b) => a / b;
  }
}

function mathOperator(expression: ts.Expression): ((...values: number[]) => number) | undefined {
  if (!ts.isPropertyAccessExpression(expression)) return;
  if (!ts.isIdentifier(expression.expression) || expression.expression.text !== "Math") return;
  if (expression.name.text === "min") return Math.min;
  if (expression.name.text === "max") return Math.max;
}

function shortCircuit(kind: ts.SyntaxKind): boolean {
  return (
    kind === ts.SyntaxKind.AmpersandAmpersandToken ||
    kind === ts.SyntaxKind.BarBarToken ||
    kind === ts.SyntaxKind.QuestionQuestionToken
  );
}

class TimeoutSource {
  readonly checker: ts.TypeChecker;
  readonly program: ts.Program;
  readonly sites = new Map<ts.Node, Site[]>();
  readonly registrations = new Map<ts.Node, TimeoutEffectOrHook[]>();
  readonly describeOwners = new Map<ts.SourceFile, Map<ts.Node, ts.Node | undefined>>();
  readonly evaluated = new Map<string, Promise<number | undefined>>();

  constructor(source: string, files: string[]) {
    const configPath = ts.findConfigFile(source, ts.sys.fileExists);
    let options: ts.CompilerOptions = {
      module: ts.ModuleKind.ESNext,
      moduleResolution: ts.ModuleResolutionKind.Bundler,
    };
    if (configPath) {
      const config = ts.readConfigFile(configPath, ts.sys.readFile);
      if (config.error)
        throw new Error(ts.flattenDiagnosticMessageText(config.error.messageText, "\n"));
      options = ts.parseJsonConfigFileContent(
        config.config,
        { ...ts.sys, readDirectory: () => [] },
        dirname(configPath)
      ).options;
    }
    // Bind names in the reported spec files and their dependencies; do not type-check the app.
    options = { ...options, types: [], skipLibCheck: true, noEmit: true };
    const host = ts.createCompilerHost(options, true);
    const readSource = host.getSourceFile;
    host.getSourceFile = (file, target, ...rest) =>
      readSource(
        file,
        typeof target === "number"
          ? { languageVersion: target, jsDocParsingMode: ts.JSDocParsingMode.ParseNone }
          : { ...target, jsDocParsingMode: ts.JSDocParsingMode.ParseNone },
        ...rest
      );
    this.program = ts.createProgram({ rootNames: files, options, host });
    this.checker = this.program.getTypeChecker();
  }

  declaration(expression: ts.Expression, followImport = true): ts.Declaration | undefined {
    let symbol = this.checker.getSymbolAtLocation(expression);
    if (symbol && followImport && (symbol.flags & ts.SymbolFlags.Alias) !== 0)
      symbol = this.checker.getAliasedSymbol(symbol);
    return symbol?.valueDeclaration ?? symbol?.declarations?.[0];
  }

  body(expression: ts.Expression | undefined): TimeoutBody | undefined {
    if (!expression) return;
    expression = unwrapped(expression);
    const declaration = this.declaration(expression);
    return typedBody(expression) ?? typedBody(declaration) ?? typedBody(constValue(declaration));
  }

  parameter(declaration: ts.Declaration | undefined, args: TimeoutArguments | undefined) {
    return declaration && ts.isParameter(declaration) ? args?.get(declaration) : undefined;
  }

  fold(ref: TimeoutRef, seen = new Set<ts.Expression>()): Scalar | undefined {
    const { args } = ref;
    const expression = unwrapped(ref.expression);
    if (seen.has(expression)) return;
    seen.add(expression);
    const fold = (expression: ts.Expression) => this.fold({ expression, args }, seen);
    let result: Scalar | undefined;
    if (ts.isNumericLiteral(expression)) result = Number(expression.text);
    else if (ts.isStringLiteralLike(expression)) result = expression.text;
    else if (expression.kind === ts.SyntaxKind.TrueKeyword) result = true;
    else if (expression.kind === ts.SyntaxKind.FalseKeyword) result = false;
    else if (ts.isIdentifier(expression) || ts.isPropertyAccessExpression(expression)) {
      const declaration = this.declaration(expression);
      const value = constValue(declaration);
      const binding = this.parameter(declaration, args);
      if (value) result = fold(value);
      else if (binding && binding !== "testInfo") result = this.fold(binding, seen);
    } else if (ts.isPrefixUnaryExpression(expression)) {
      const value = fold(expression.operand);
      if (expression.operator === ts.SyntaxKind.ExclamationToken && value !== undefined)
        result = !value;
      else if (typeof value === "number") {
        if (expression.operator === ts.SyntaxKind.PlusToken) result = value;
        if (expression.operator === ts.SyntaxKind.MinusToken) result = -value;
      }
    } else if (ts.isConditionalExpression(expression)) {
      const condition = fold(expression.condition);
      if (condition !== undefined)
        result = fold(condition ? expression.whenTrue : expression.whenFalse);
    } else if (ts.isBinaryExpression(expression)) {
      const a = fold(expression.left);
      const operator = expression.operatorToken.kind;
      if (a !== undefined) {
        if (
          (operator === ts.SyntaxKind.AmpersandAmpersandToken && !a) ||
          (operator === ts.SyntaxKind.BarBarToken && a) ||
          operator === ts.SyntaxKind.QuestionQuestionToken
        ) {
          result = a;
        } else {
          const b = fold(expression.right);
          if (b !== undefined) {
            if (shortCircuit(operator)) result = b;
            else if (operator === ts.SyntaxKind.EqualsEqualsEqualsToken) result = a === b;
            else if (operator === ts.SyntaxKind.ExclamationEqualsEqualsToken) result = a !== b;
            else if (operator === ts.SyntaxKind.LessThanToken) result = a < b;
            else if (operator === ts.SyntaxKind.GreaterThanToken) result = a > b;
            else if (operator === ts.SyntaxKind.LessThanEqualsToken) result = a <= b;
            else if (operator === ts.SyntaxKind.GreaterThanEqualsToken) result = a >= b;
            else if (
              operator === ts.SyntaxKind.PlusToken &&
              typeof a === "string" &&
              typeof b === "string"
            )
              result = a + b;
            else if (typeof a === "number" && typeof b === "number")
              result = numericOperator(operator)?.(a, b);
          }
        }
      }
    } else if (ts.isCallExpression(expression)) {
      const math = mathOperator(expression.expression);
      if (math) {
        const values = expression.arguments.map(fold);
        if (values.every((value): value is number => typeof value === "number"))
          result = math(...values);
      }
    }
    seen.delete(expression);
    return result;
  }

  isTestReceiver(ref: TimeoutRef, seen = new Set<ts.Declaration>()): boolean {
    const expression = unwrapped(ref.expression);
    if (!ts.isIdentifier(expression) && !ts.isPropertyAccessExpression(expression)) return false;
    const declaration = this.declaration(expression);
    const binding = this.parameter(declaration, ref.args);
    if (binding === "testInfo") return true;
    if (declaration && seen.has(declaration)) return false;
    if (declaration) seen.add(declaration);
    if (binding) return this.isTestReceiver(binding, seen);
    const type = this.checker.getTypeAtLocation(expression);
    const symbol = type.aliasSymbol ?? type.getSymbol();
    if (
      symbol?.declarations?.some(
        (node) =>
          /[/\\]playwright[/\\]types[/\\]test\.d\.ts$/.test(node.getSourceFile().fileName) &&
          (symbol.name === "TestType" || symbol.name === "TestInfo")
      )
    )
      return true;
    // Scratch specs and JS helpers need not annotate parameters named as in Playwright's API.
    return (
      ts.isIdentifier(expression) &&
      (expression.text === "test" || expression.text === "testInfo") &&
      (type.flags & ts.TypeFlags.Any) !== 0
    );
  }

  member(expression: ts.Expression, args?: TimeoutArguments) {
    expression = unwrapped(expression);
    if (ts.isPropertyAccessExpression(expression))
      return { receiver: expression.expression, name: expression.name.text };
    if (ts.isElementAccessExpression(expression)) {
      const key = this.fold({ expression: expression.argumentExpression, args });
      return { receiver: expression.expression, name: key === undefined ? undefined : String(key) };
    }
  }

  calls(node: ts.Node): Site[] {
    const cached = this.sites.get(node);
    if (cached) return cached;
    const sites: Site[] = [];
    const visit = (child: ts.Node, guarded: boolean) => {
      if (ts.isFunctionLike(child) || ts.isClassLike(child) || ts.isTypeNode(child)) return;
      if (ts.isIfStatement(child) || ts.isConditionalExpression(child)) {
        visit(ts.isIfStatement(child) ? child.expression : child.condition, guarded);
        if (ts.isIfStatement(child)) {
          visit(child.thenStatement, true);
          if (child.elseStatement) visit(child.elseStatement, true);
        } else {
          visit(child.whenTrue, true);
          visit(child.whenFalse, true);
        }
        return;
      }
      if (ts.isBinaryExpression(child) && shortCircuit(child.operatorToken.kind)) {
        visit(child.left, guarded);
        visit(child.right, true);
        return;
      }
      const conditional =
        guarded ||
        ts.isIterationStatement(child, false) ||
        ts.isCaseBlock(child) ||
        ts.isCatchClause(child);
      ts.forEachChild(child, (nested) => visit(nested, conditional));
      if (ts.isCallExpression(child)) sites.push({ call: child, guarded });
    };
    visit(node, false);
    this.sites.set(node, sites);
    return sites;
  }

  scopeEffects(scope: ts.Node): TimeoutEffectOrHook[] {
    const cached = this.registrations.get(scope);
    if (cached) return cached;
    const effects: TimeoutEffectOrHook[] = [];
    for (const { call } of this.calls(scope)) {
      const member = this.member(call.expression);
      if (member?.name !== "beforeEach" && member?.name !== "slow") continue;
      if (!this.isTestReceiver({ expression: member.receiver })) continue;
      const body = this.body(call.arguments.at(member.name === "slow" ? 0 : -1));
      if (body) effects.push(member.name === "slow" ? { kind: "unread" } : { kind: "hook", body });
    }
    this.registrations.set(scope, effects);
    return effects;
  }

  /** A describe can register a named callback, so syntax ancestors alone do not find its hooks. */
  enclosingScopes(file: ts.SourceFile, row: ts.CallExpression): ts.Node[] | undefined {
    let owners = this.describeOwners.get(file);
    if (!owners) {
      const found = new Map<ts.Node, ts.Node | undefined>();
      const visit = (scope: ts.Node) => {
        for (const { call } of this.calls(scope)) {
          const member = this.member(call.expression);
          if (!member) continue;
          const describe = member.name === "describe" ? member : this.member(member.receiver);
          if (
            describe?.name !== "describe" ||
            !this.isTestReceiver({ expression: describe.receiver })
          )
            continue;
          const body = this.body(call.arguments.at(-1))?.body;
          if (!body) continue;
          if (!found.has(body)) {
            found.set(body, scope);
            visit(body);
          } else if (found.get(body) !== scope) {
            // The same callback can inherit different hooks when registered under different suites.
            found.set(body, undefined);
          }
        }
      };
      visit(file);
      owners = found;
      this.describeOwners.set(file, owners);
    }
    let nearest: ts.Node = row.parent;
    while (nearest !== file && !owners.has(nearest)) nearest = nearest.parent;
    const scopes: ts.Node[] = [];
    for (let scope: ts.Node | undefined = nearest; scope; scope = owners.get(scope)) {
      scopes.push(scope);
      if (scope === file) return scopes.reverse();
    }
  }

  effects(row: ResolvedRow): TimeoutEffect[] {
    const file = this.program.getSourceFile(row.listed.path);
    const call = file && callAt(file, row.listed.line, row.listed.column);
    if (!file || !call) return [{ kind: "unread" }];
    const scopes = this.enclosingScopes(file, call);
    if (!scopes) return [{ kind: "unread" }];

    const effects: TimeoutEffect[] = [];
    const reached = new Map<TimeoutBody, { affectsTimeout: boolean; repeated: boolean }>();
    const stack: { affectsTimeout: boolean }[] = [];
    const emit = (effect: TimeoutEffect) => {
      effects.push(effect);
      for (const frame of stack) frame.affectsTimeout = true;
    };
    const walk = (body: TimeoutBody, guarded: boolean, args: TimeoutArguments) => {
      const visited = reached.get(body);
      if (visited) {
        visited.repeated = true;
        if (visited.affectsTimeout) for (const frame of stack) frame.affectsTimeout = true;
        return;
      }
      const frame = { affectsTimeout: false, repeated: false };
      reached.set(body, frame);
      stack.push(frame);
      for (const site of this.calls(body.body)) {
        const inner = site.call;
        const conditional = guarded || site.guarded;
        const member = this.member(inner.expression, args);
        if (
          member &&
          (member.name === undefined || member.name === "setTimeout" || member.name === "slow") &&
          this.isTestReceiver({ expression: member.receiver, args })
        ) {
          const expression = inner.arguments[0];
          if (member.name === "slow" && expression) {
            const condition = this.fold({ expression, args });
            if (condition !== undefined && !condition) continue;
            if (condition === undefined) {
              emit({ kind: "unread" });
              continue;
            }
          }
          if (conditional || member.name === undefined) emit({ kind: "unread" });
          else if (member.name === "slow") emit({ kind: "slow" });
          else emit({ kind: "set", value: expression && { expression, args } });
          continue;
        }
        // A callback passed to another API is not a helper called by name.
        const callee = unwrapped(inner.expression);
        if (!ts.isIdentifier(callee) && !ts.isPropertyAccessExpression(callee)) continue;
        const helper = this.body(callee);
        if (!helper) continue;
        const bindings = new Map<ts.ParameterDeclaration, TimeoutRef>();
        for (const [index, parameter] of helper.parameters.entries()) {
          const expression = inner.arguments[index];
          if (expression && !ts.isSpreadElement(expression))
            bindings.set(parameter, { expression, args });
        }
        walk(helper, conditional, bindings);
      }
      stack.pop();
    };
    const walkCallback = (body: TimeoutBody) => {
      const info = body.parameters[1];
      walk(body, false, info ? new Map([[info, "testInfo"]]) : new Map());
    };
    for (const scope of scopes) {
      for (const effect of this.scopeEffects(scope)) {
        if (effect.kind === "hook") walkCallback(effect.body);
        else emit(effect);
      }
    }
    const body = this.body(call.arguments.at(-1));
    if (body) walkCallback(body);
    return [...reached.values()].some((entry) => entry.affectsTimeout && entry.repeated)
      ? [{ kind: "unread" }]
      : effects;
  }

  /** Evaluate only closed expressions. Each name must come from a non-spec import, a spec
   * const defined by such an expression, or a helper argument meeting the same restriction. */
  bunExpression(ref: TimeoutRef, spec: ts.SourceFile): Promise<number | undefined> | undefined {
    const imports = new Map<string, string>();
    const visited = new Set<ts.Expression>();
    const render = (ref: TimeoutRef): string | undefined => {
      const { args } = ref;
      const expression = unwrapped(ref.expression);
      if (visited.has(expression)) return;
      visited.add(expression);
      const value = renderExpression(expression, args);
      visited.delete(expression);
      return value;
    };
    const renderExpression = (
      expression: ts.Expression,
      args?: TimeoutArguments
    ): string | undefined => {
      if (ts.isIdentifier(expression)) {
        const declaration = this.declaration(expression, false);
        if (!declaration) return;
        const argument = this.parameter(declaration, args);
        const local = declaration.getSourceFile() === spec && constValue(declaration);
        if (argument && argument !== "testInfo") return render(argument);
        if (local) return render({ expression: local, args });
        const imported = importedBinding(declaration);
        if (!imported) return;
        const location = dirname(declaration.getSourceFile().fileName);
        const target = JSON.stringify([imported.module, location]);
        const value = `(await load(${target}))${imported.name === undefined ? "" : `[${JSON.stringify(imported.name)}]`}`;
        let alias = imports.get(value);
        if (!alias) {
          alias = `binding${imports.size}`;
          imports.set(value, alias);
        }
        return alias;
      }
      if (
        ts.isLiteralExpression(expression) ||
        expression.kind === ts.SyntaxKind.TrueKeyword ||
        expression.kind === ts.SyntaxKind.FalseKeyword ||
        expression.kind === ts.SyntaxKind.NullKeyword
      )
        return expression.getText();
      if (
        mathOperator(expression) &&
        ts.isPropertyAccessExpression(expression) &&
        ts.isIdentifier(expression.expression) &&
        !this.declaration(expression.expression)?.getSourceFile().isDeclarationFile
      )
        return;
      const supported =
        ts.isPropertyAccessExpression(expression) ||
        ts.isElementAccessExpression(expression) ||
        ts.isCallExpression(expression) ||
        ts.isBinaryExpression(expression) ||
        ts.isPrefixUnaryExpression(expression) ||
        ts.isConditionalExpression(expression) ||
        ts.isTemplateExpression(expression);
      if (!supported) return;
      if (mathOperator(expression)) return expression.getText();
      if (
        ts.isBinaryExpression(expression) &&
        expression.operatorToken.kind >= ts.SyntaxKind.FirstAssignment &&
        expression.operatorToken.kind <= ts.SyntaxKind.LastAssignment
      )
        return;
      const file = expression.getSourceFile();
      let rendered = "";
      let offset = expression.getStart(file);
      const append = (node: ts.Node): boolean | undefined => {
        if (
          node.parent === expression &&
          ts.isPropertyAccessExpression(expression) &&
          expression.name === node
        )
          return;
        if (ts.isTemplateSpan(node)) return ts.forEachChild(node, append);
        if (!ts.isExpression(node)) return;
        const value = render({ expression: node, args });
        if (value === undefined) return true;
        const start = node.getStart(file);
        rendered += `${file.text.slice(offset, start)}(${value})`;
        offset = node.end;
      };
      if (ts.forEachChild(expression, append)) return;
      return rendered + file.text.slice(offset, expression.end);
    };
    const expression = render(ref);
    if (expression === undefined) return;
    const code = `
const load = async ([specifier, from]) => {
  const path = Bun.resolveSync(specifier, from);
  if (path.endsWith(".e2e.ts")) throw new Error("Cannot import a spec to read a timeout");
  return import(path);
};
${[...imports].map(([value, alias]) => `const ${alias} = (${value});`).join("\n")}
const value = (${expression});
if (typeof value === "number" && Number.isFinite(value) && value >= 0) console.log("timeout:" + value);
`;
    let pending = this.evaluated.get(code);
    if (!pending) {
      pending = runBounded({
        argv: [process.execPath, "--eval", code],
        bound: "harnessChild",
        cwd: dirname(spec.fileName),
        from: import.meta.url,
      }).then(({ code, stdout }) => {
        const value = /(?:^|\n)timeout:(\S+)\n?$/.exec(stdout)?.[1];
        return code === 0 && value !== undefined ? Number(value) : undefined;
      });
      this.evaluated.set(code, pending);
    }
    return pending;
  }

  async values(
    ref: TimeoutRef,
    spec: ts.SourceFile,
    seen = new Set<ts.Expression>()
  ): Promise<number[] | undefined> {
    const folded = this.fold(ref);
    if (typeof folded === "number") return [folded];
    const expression = unwrapped(ref.expression);
    if (seen.has(expression)) return;
    seen.add(expression);
    // Sibling reads run at once, each with its own copy of the expressions above it.
    const read = (expression: ts.Expression) =>
      this.values({ expression, args: ref.args }, spec, new Set(seen));
    let values: number[] | undefined;
    if (ts.isConditionalExpression(expression)) {
      const condition = this.fold({ expression: expression.condition, args: ref.args });
      if (condition !== undefined)
        values = await read(condition ? expression.whenTrue : expression.whenFalse);
      else {
        const [yes, no] = await Promise.all([
          read(expression.whenTrue),
          read(expression.whenFalse),
        ]);
        if (yes && no) values = [...yes, ...no];
      }
    } else if (ts.isBinaryExpression(expression)) {
      const operator = numericOperator(expression.operatorToken.kind);
      if (operator) {
        const [left, right] = await Promise.all([read(expression.left), read(expression.right)]);
        if (left && right) values = left.flatMap((a) => right.map((b) => operator(a, b)));
      }
    } else if (
      ts.isPrefixUnaryExpression(expression) &&
      (expression.operator === ts.SyntaxKind.PlusToken ||
        expression.operator === ts.SyntaxKind.MinusToken)
    ) {
      const operand = await read(expression.operand);
      values =
        expression.operator === ts.SyntaxKind.MinusToken
          ? operand?.map((value) => -value)
          : operand;
    } else if (ts.isCallExpression(expression)) {
      const math = mathOperator(expression.expression);
      if (math) {
        let combinations: number[][] = [[]];
        for (const result of await Promise.all(expression.arguments.map(read))) {
          if (!result) {
            combinations = [];
            break;
          }
          combinations = combinations.flatMap((list) => result.map((value) => [...list, value]));
        }
        if (combinations.length > 0) values = combinations.map((args) => math(...args));
      }
    } else if (ts.isIdentifier(expression) || ts.isPropertyAccessExpression(expression)) {
      const declaration = this.declaration(expression);
      const argument = this.parameter(declaration, ref.args);
      const initial = constValue(declaration);
      if (argument && argument !== "testInfo") values = await this.values(argument, spec, seen);
      else if (initial) values = await read(initial);
    }
    seen.delete(expression);
    if (values) return values;
    // An unresolved conditional is not a request to choose a branch in the subprocess.
    if (ts.isConditionalExpression(expression)) return;
    const value = await this.bunExpression(ref, spec);
    if (value !== undefined) return [value];
  }
}

type TimeoutEffectOrHook = TimeoutEffect | { kind: "hook"; body: TimeoutBody };

function importedBinding(declaration: ts.Declaration) {
  const clause = ts.isImportSpecifier(declaration)
    ? declaration.parent.parent.parent
    : ts.isNamespaceImport(declaration) || ts.isImportClause(declaration)
      ? declaration.parent
      : undefined;
  if (!clause || !ts.isImportDeclaration(clause) || !ts.isStringLiteral(clause.moduleSpecifier))
    return;
  const name = ts.isImportSpecifier(declaration)
    ? (declaration.propertyName ?? declaration.name).text
    : ts.isImportClause(declaration)
      ? "default"
      : undefined;
  return { module: clause.moduleSpecifier.text, name };
}

function listingTag(tag: JobTag): JobTag {
  return tag === "job-visual" ? "no tag" : tag;
}

function passingReportTimeout(row: ResolvedRow, ownTree: boolean): number | undefined {
  if (ownTree && row.lastPassed && typeof row.reportTimeout === "number") return row.reportTimeout;
}

function reportSetsTimeout(row: ResolvedRow, timeout: number | undefined): boolean {
  return (
    timeout !== undefined &&
    row.reportProjectTimeout !== undefined &&
    timeout !== row.reportProjectTimeout
  );
}

function slowAnnotated(test: ReportTest): boolean {
  return test.annotations?.some(({ type }) => type === "slow") === true;
}

function staticSetsTimeout(row: ResolvedRow): boolean {
  return row.listed.test.timeout !== row.listed.projectTimeout || slowAnnotated(row.listed.test);
}

function limitFailure(timeout: number, ms: number): string | undefined {
  if (timeout === 0) return "timeout is unbounded";
  if (ms <= timeoutPolicyMs) return `slowest passing run is ${timeoutPolicyMs} ms or less`;
  if (timeout > 2 * ms) return "timeout is more than twice the slowest passing run";
}

async function timeoutViolations(
  byKey: ReadonlyMap<string, ResolvedRow[]>,
  rows: ReadonlyMap<string, PassingRow>,
  record: Record<string, number>,
  allow: Set<string>,
  ownTree: boolean,
  source: string,
  listings: Resolution["listings"]
): Promise<Violation[]> {
  source = resolve(source);
  const probes = new Map<JobTag, JobListing>();
  const sourceFiles = new Set<string>();
  for (const [key, observations] of byKey) {
    if (allow.has(key)) continue;
    for (const row of observations) {
      const reportTimeout = passingReportTimeout(row, ownTree);
      if (reportSetsTimeout(row, reportTimeout)) continue;
      sourceFiles.add(row.listed.path);
      if (staticSetsTimeout(row)) continue;
      // Report only needed probe failures, in the order the resolved rows need them.
      const tag = listingTag(row.tag);
      if (probes.has(tag)) continue;
      const probe = listings.get(tag)?.probe;
      if (probe?.status === "rejected") throw probe.reason;
      if (probe) probes.set(tag, probe.value);
    }
  }
  // Undefined: the row is missing from the --timeout=1 listing, so its timeout is not read.
  const setsOwnTimeout = (row: ResolvedRow): boolean | undefined => {
    if (staticSetsTimeout(row)) return true;
    const second = probes.get(listingTag(row.tag))?.get(row.key)?.get(row.listed.test.projectName);
    if (
      !second ||
      second.path !== row.listed.path ||
      second.line !== row.listed.line ||
      second.column !== row.listed.column
    )
      return undefined;
    return second.test.timeout !== timeoutProbeMs;
  };
  let runtime: TimeoutSource | undefined;
  const effectsByCall = new Map<ts.CallExpression, TimeoutEffect[]>();
  const effectsOf = (row: ResolvedRow): TimeoutEffect[] => {
    let effects = effectsByCall.get(row.call);
    if (!effects) {
      runtime ??= new TimeoutSource(source, [...sourceFiles]);
      effects = runtime.effects(row);
      effectsByCall.set(row.call, effects);
    }
    return effects;
  };
  // Every evaluation starts before any is awaited, so the rows wait for one child bound in all.
  const pending = new Map<TimeoutEffect, Promise<number[] | undefined>>();
  for (const [key, observations] of byKey) {
    if (allow.has(key)) continue;
    for (const row of observations) {
      if (passingReportTimeout(row, ownTree) !== undefined) continue;
      if (setsOwnTimeout(row) === undefined) continue;
      for (const effect of effectsOf(row)) {
        if (effect.kind !== "set" || !effect.value || pending.has(effect)) continue;
        const spec = runtime?.program.getSourceFile(row.listed.path);
        if (runtime && spec) pending.set(effect, runtime.values(effect.value, spec));
      }
    }
  }
  const settled = await Promise.allSettled(pending.values());
  const evaluated = new Map([...pending.keys()].map((effect, index) => [effect, settled[index]]));
  const violations: Violation[] = [];
  for (const [key, observations] of byKey) {
    if (allow.has(key)) continue;
    const ms = Math.max(rows.get(key)?.maxMs ?? 0, record[key] ?? 0);
    let timeout: number | undefined;
    let invalid: string | undefined;
    let unread: string | undefined;
    const projects: string[] = [];
    for (const row of observations) {
      const reportTimeout = passingReportTimeout(row, ownTree);
      let values: number[];
      let failure: string | undefined;
      if (reportSetsTimeout(row, reportTimeout) && reportTimeout !== undefined) {
        values = [reportTimeout];
      } else {
        const setsTimeout = setsOwnTimeout(row);
        if (setsTimeout === undefined) {
          unread = "timeout not read: row missing from the --timeout=1 listing";
          projects.push(row.project);
          continue;
        }
        const effects = effectsOf(row);
        if (!setsTimeout && effects.length === 0) continue;
        if (reportTimeout !== undefined) values = [reportTimeout];
        else {
          let slow = slowAnnotated(row.listed.test);
          values = [row.listed.test.timeout * (slow ? 3 : 1)];
          for (const effect of effects) {
            if (effect.kind === "slow") {
              if (!slow) values = values.map((value) => value * 3);
              slow = true;
            } else if (effect.kind === "set" && effect.value) {
              // A child that passed its bound fails the gate here, where the row needs its value.
              const evaluation = evaluated.get(effect);
              if (evaluation?.status === "rejected") throw evaluation.reason;
              const read = evaluation?.value;
              if (!read?.every((value) => Number.isFinite(value) && value >= 0)) {
                failure = "timeout not read";
                break;
              }
              values = read;
            } else {
              failure = "timeout not read";
              break;
            }
          }
        }
      }
      const verdicts = values.map((value) => limitFailure(value, ms));
      if (!failure && verdicts.some(Boolean) && !verdicts.every(Boolean))
        failure = "timeout not read: branches disagree";
      if (failure) {
        if (failure !== "timeout not read" || !unread) unread = failure;
      } else if (verdicts[0]) {
        const highest = Math.max(...values);
        if (timeout === undefined || highest > timeout) {
          timeout = highest;
          invalid = limitFailure(highest, ms);
        }
      } else continue;
      projects.push(row.project);
    }
    if (unread || invalid) {
      violations.push({
        rule: "timeout",
        key,
        projects,
        ms,
        timeout: unread ? undefined : timeout,
        detail: unread ?? invalid,
      });
    }
  }
  return violations;
}

function errorLine(violation: Violation): string {
  const { key, rule, projects, ms, timeout, detail } = violation;
  const joinedProjects = [...new Set(projects)].sort().join(", ") || "none";
  return `::error::${escapeCommand(`${rule}: ${key} (projects: ${joinedProjects}; time: ${ms === undefined ? "unknown" : `${ms} ms`}; timeout: ${timeout === undefined ? "unknown" : `${timeout} ms`})${detail ? ` — ${detail}` : ""}`)}`;
}

function escapeCommand(text: string): string {
  return text.replaceAll("%", "%25").replaceAll("\r", "%0D").replaceAll("\n", "%0A");
}

function isRowTimes(value: unknown): value is Record<string, number> {
  return (
    value !== null &&
    typeof value === "object" &&
    !Array.isArray(value) &&
    Object.values(value).every((ms) => Number.isSafeInteger(ms) && ms >= 0)
  );
}

function readSlowest(path: string): Record<string, number> {
  // census: checks how source is written: reads no code but the JSON record of each row's slowest passing time
  const record: unknown = JSON.parse(readFileSync(path, "utf8"));
  if (record && typeof record === "object" && "rows" in record && isRowTimes(record.rows)) {
    return record.rows;
  }
  throw new Error(`${path}: expected a record of row times in milliseconds`);
}

export async function judgeReport(path: string, options: GateOptions): Promise<GateResult> {
  const result: GateResult = { code: 1, lines: [], resolved: [], passedOver: [] };
  const { lines } = result;
  try {
    const paths = reportPaths(path);
    if (!paths.length) {
      lines.push(`UNKNOWN: no report at ${path}`);
      return result;
    }
    const directory = paths.length > 1;
    if (directory && options.earlierTree) {
      result.code = 2;
      lines.push("Usage: --earlier-tree is only for a single report.");
      return result;
    }
    const ownTree = !directory && !options.earlierTree;
    const rows = new Map<string, PassingRow>();
    for (const file of paths) passingRows(await readReport(file), rows);
    const mode = directory
      ? "directory of reports"
      : ownTree
        ? "this tree's report"
        : "an earlier tree's report";
    lines.push(`Reading ${mode}.`, `Reports read: ${paths.length}`, ...paths);
    const counts = new Map<JobTag, number>();
    for (const row of rows.values()) {
      for (const tag of tags) {
        if (row.observations.some((observation) => observation.tag === tag)) {
          counts.set(tag, (counts.get(tag) ?? 0) + 1);
        }
      }
    }
    const byTag = tags.map((tag) => `${tag}: ${counts.get(tag) ?? 0}`);
    lines.push(`Rows read: ${rows.size} (${byTag.join(", ")})`);
    if (!rows.size) {
      lines.push("UNKNOWN: no passing row in the report(s)");
      return result;
    }
    const violations: Violation[] = [];
    const { slow, timeouts } = readLists(options, lines, violations, rows);
    const record = directory ? {} : readSlowest(options.record);
    const { resolved, missing, files, listings } = await resolveRows(
      rows,
      options.source,
      options.listingBound ?? "listing"
    );
    result.resolved = resolved;
    if (!ownTree) result.passedOver = missing;
    const byKey = groupByKey(resolved);
    lines.push(
      `Source files read: ${files}`,
      `Resolved: ${byKey.size} (${resolved.length} job/project observations)`
    );
    const unmatched = groupByKey(missing);
    lines.push(`Passed over: ${ownTree ? 0 : unmatched.size}`);
    for (const [key, observations] of unmatched) {
      if (ownTree) {
        violations.push({
          rule: "unresolved source",
          key,
          projects: observations.map((row) => row.project),
          ms: rows.get(key)?.maxMs,
          timeout: Math.max(...observations.map((row) => row.reportTimeout)),
          detail: observations.map((row) => `${row.tag}: ${row.reason}`).join("; "),
        });
      } else {
        lines.push(
          `  ${key}: ${observations.map((row) => `${row.tag}/${row.project}`).join(", ")}`
        );
      }
    }
    for (const [key, observations] of byKey) {
      if (slow.has(key)) continue;
      const observed = Math.max(...observations.map((row) => row.ms));
      const baseline = record[key];
      const regression = baseline !== undefined && observed >= slowMs && observed > 2 * baseline;
      const ms = regression ? observed : (baseline ?? observed);
      if (ms < slowMs || observations.every(hasMarker)) continue;
      violations.push({
        rule: "slow row",
        key,
        projects: observations.map((row) => row.project),
        ms,
        timeout: Math.max(
          ...observations.map((row) =>
            ownTree && row.lastPassed ? row.reportTimeout : row.listed.test.timeout
          )
        ),
        detail: regression
          ? `more than twice the ${baseline} ms record; no SLOW(>=2s) marker`
          : "no SLOW(>=2s) marker",
      });
    }
    violations.push(
      ...(await timeoutViolations(byKey, rows, record, timeouts, ownTree, options.source, listings))
    );
    lines.push(...violations.map(errorLine));
    result.code = violations.length > 0 ? 1 : 0;
  } catch (error) {
    lines.push(`::error::${escapeCommand(error instanceof Error ? error.message : String(error))}`);
  }
  return result;
}

const usage =
  "Usage: bun e2e/tools/report-gate.ts <path> [--earlier-tree] [--base <rev>] [--record <file>] [--lists <dir>] [--source <dir>]";

const recordCommand = "bun e2e/tools/report-gate.ts record";
const recordUsage =
  `Usage: ${recordCommand} [--runs 20] [--from <dir>] [--out <file>] [--keep-reports <dir>]\n` +
  `  Online writes ${recordFile} unless --out names another file.\n` +
  "  --keep-reports saves the selected online reports in an empty directory.\n" +
  "  --from reads local reports and writes to stdout unless --out is given.";

async function recordMainCommand(args: string[]): Promise<number> {
  let values: { from?: string; out?: string; "keep-reports"?: string };
  let limit: number | undefined;
  try {
    const parsed = parseArgs({
      args,
      options: {
        from: { type: "string" },
        "keep-reports": { type: "string" },
        out: { type: "string" },
        runs: { type: "string" },
      },
    }).values;
    values = parsed;
    if (parsed.runs !== undefined) {
      limit = Number(parsed.runs);
      if (!Number.isSafeInteger(limit) || limit < 1) throw new Error("--runs must be positive.");
    }
    if (values.from !== undefined && values["keep-reports"] !== undefined) {
      throw new Error("--keep-reports is only for online reads.");
    }
  } catch (error) {
    console.error(`${error instanceof Error ? error.message : error}\n${recordUsage}`);
    return 2;
  }
  try {
    const { from, out = from === undefined ? recordFile : undefined } = values;
    const { runs, rows } =
      from === undefined
        ? await recordMain(limit ?? 20, values["keep-reports"])
        : await recordDirectory(from, limit);
    if (!rows.size) throw new Error("UNKNOWN: no passing row in the report(s)");
    const command =
      recordCommand +
      (limit === undefined ? "" : ` --runs ${limit}`) +
      (from === undefined ? "" : ` --from '${from.replaceAll("'", "'\\''")}'`);
    const record = {
      source: { command, read: new Date().toISOString(), runs },
      rows: Object.fromEntries([...rows].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))),
    };
    const text = `${JSON.stringify(record, null, 2)}\n`;
    if (out === undefined) process.stdout.write(text);
    else {
      mkdirSync(dirname(out), { recursive: true });
      writeFileSync(out, text);
    }
    return 0;
  } catch (error) {
    console.error(error instanceof Error ? error.message : error);
    return 1;
  }
}

async function main(args: string[]): Promise<number> {
  if (args[0] === "record") return recordMainCommand(args.slice(1));
  let input: string;
  let options: GateOptions;
  try {
    const { positionals, values } = parseArgs({
      args,
      allowPositionals: true,
      options: {
        "earlier-tree": { type: "boolean" },
        base: { type: "string" },
        record: { type: "string", default: recordFile },
        lists: { type: "string", default: listsDirectory },
        source: { type: "string", default: "e2e" },
      },
    });
    if (positionals.length !== 1) throw new Error("Give exactly one report path.");
    [input] = positionals;
    options = { ...values, earlierTree: values["earlier-tree"] };
  } catch (error) {
    console.error(`${error instanceof Error ? error.message : error}\n${usage}`);
    return 2;
  }
  const { code, lines } = await judgeReport(input, options);
  const text = `${lines.join("\n")}\n`;
  process.stdout.write(text);
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, text);
  return code;
}

if (import.meta.main) process.exitCode = await main(process.argv.slice(2));
