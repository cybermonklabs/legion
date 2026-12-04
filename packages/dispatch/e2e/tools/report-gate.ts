// Job: Read Playwright reports and refuse unmarked slow rows and excessive row timeouts.
import { appendFileSync, readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";
import ts from "typescript";
import { runBounded } from "../__tests__/bounded-subprocess";

const tags = ["no tag", "job-visual", "job-embedder", "job-multiprocess"] as const;
type JobTag = (typeof tags)[number];
const listNames = ["slow-rows.txt", "timeouts.txt"] as const;
const slowMs = 2_000;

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
  return Bun.file(path).json();
}

function projectsOf(report: Report): Map<string, number> {
  return new Map(
    (report.config?.projects ?? []).map((project) => [project.id ?? project.name, project.timeout])
  );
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
        let ms = -1;
        for (const result of test.results) {
          if (result.status === "passed") ms = Math.max(ms, result.duration);
        }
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
export function reportPaths(path: string): string[] {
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

const stockEnvironment = [{}];
const jobEnvironments: Record<JobTag, Record<string, string>[]> = {
  "no tag": stockEnvironment,
  "job-visual": stockEnvironment,
  "job-embedder": [{ DISPATCH_E2E_EMBEDDER: "fake" }],
  "job-multiprocess": [
    { DISPATCH_E2E_PROCESSES: "2", DISPATCH_E2E_EMBEDDER: "1" },
    { DISPATCH_E2E_PROCESSES: "2", DISPATCH_E2E_SIGNIN: "oidc" },
  ],
};

type JobListing = Map<string, Map<string, ListedTest>>;

/** The wildcard includes projects Playwright excludes from its default run. */
async function listSource(source: string, tag: JobTag, extra: string[]): Promise<JobListing> {
  const listing: JobListing = new Map();
  for (const env of jobEnvironments[tag]) {
    // Run in the source tree's package, including when it is a separate worktree.
    // Like playwright-listing.ts, pass only the environment the listing needs.
    const { code, named, stderr, stdout } = await runBounded({
      argv: [
        "bunx",
        "playwright",
        "test",
        "--config",
        join(source, "playwright.config.ts"),
        "--project=*",
        ...extra,
        "--list",
        "--pass-with-no-tests",
        "--reporter=json",
      ],
      bound: "listing",
      cwd: dirname(source),
      env: { HOME: process.env.HOME, PATH: process.env.PATH, TMPDIR: process.env.TMPDIR, ...env },
      from: import.meta.url,
    });
    if (code !== 0) throw new Error(`listing ${named} exited ${code}:\n${stderr}\n${stdout}`);
    const report = JSON.parse(stdout) as Report;
    const projects = projectsOf(report);
    for (const suite of report.suites) {
      for (const [key, spec] of specsOf(suite, [suite.title])) {
        let tests = listing.get(key);
        if (!tests) {
          tests = new Map();
          listing.set(key, tests);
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
  return listing;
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
export async function resolveRows(
  rows: ReadonlyMap<string, PassingRow>,
  source: string
): Promise<Resolution> {
  source = resolve(source);
  const listings = new Map<JobTag, JobListing>();
  const files = new Map<string, ts.SourceFile>();
  const resolved: ResolvedRow[] = [];
  const missing: UnresolvedRow[] = [];
  for (const [key, row] of rows) {
    for (const observation of row.observations) {
      const tag = observation.tag === "job-visual" ? "no tag" : observation.tag;
      let listing = listings.get(tag);
      if (!listing) {
        listing = await listSource(source, tag, []);
        listings.set(tag, listing);
      }
      const candidates = listing.get(key);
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
  return { resolved, missing, files: files.size };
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
  // The parser separates real trivia from strings, templates and expressions. Scan only that trivia.
  const start = call.getFullStart();
  const length = call.getStart(file) - start;
  if (length === 0) return false;
  const scanner = ts.createScanner(
    ts.ScriptTarget.Latest,
    false,
    undefined,
    file.text,
    undefined,
    start,
    length
  );
  for (let token = scanner.scan(); token !== ts.SyntaxKind.EndOfFileToken; token = scanner.scan()) {
    if (
      token !== ts.SyntaxKind.SingleLineCommentTrivia ||
      !markerPattern.exec(scanner.getTokenText())?.groups?.reason.trim()
    )
      continue;
    const point = scanner.getTokenStart();
    const { character } = file.getLineAndCharacterOfPosition(point);
    if (file.text.slice(point - character, point).trim() === "") return true;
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

function timeoutViolations(
  _rows: ResolvedRow[],
  _record: Record<string, number>,
  _allow: Set<string>,
  _ownTree: boolean
): Violation[] {
  // The timeout-rule part of T4 replaces this with the rule 5 and 6 judgments.
  return [];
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
    const { resolved, missing, files } = await resolveRows(rows, options.source);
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
    violations.push(...timeoutViolations(resolved, record, timeouts, ownTree));
    lines.push(...violations.map(errorLine));
    result.code = violations.length > 0 ? 1 : 0;
  } catch (error) {
    lines.push(`::error::${escapeCommand(error instanceof Error ? error.message : String(error))}`);
  }
  return result;
}

const usage =
  "Usage: bun e2e/tools/report-gate.ts <path> [--earlier-tree] [--base <rev>] [--record <file>] [--lists <dir>] [--source <dir>]";

async function main(args: string[]): Promise<number> {
  let input: string;
  let options: GateOptions;
  try {
    const { positionals, values } = parseArgs({
      args,
      allowPositionals: true,
      options: {
        "earlier-tree": { type: "boolean" },
        base: { type: "string" },
        record: { type: "string", default: "e2e/report-gate/slowest.json" },
        lists: { type: "string", default: "e2e/report-gate" },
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
