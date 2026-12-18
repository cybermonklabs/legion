/** `bun e2e/tools/planted-fault.ts (--patch <file> | --transplant <sha>) --expect <json> [--base <sha>] [--via job|local]`:
 *  a planted fault fails the tests it is planted for, each with the failure it is planted to cause.
 *
 *  - `--patch <file>`: the fault, a patch that applies from the repository root with
 *    `patch --batch --forward --fuzz=0 -p1`, as `e2e_planted_faults_apply` applies it.
 *  - `--transplant <sha>`: the fault is that commit's change, `git diff <sha>^1 <sha>`, applied with
 *    `git apply --3way`: the merge-group change of a defect that once reached the queue.
 *  - `--expect <json>`: a file, or the JSON itself, naming each destination and the tests the fault
 *    must fail there, one object or a list:
 *      {"runner": "playwright" | "bun" | "go", "target": "//<package>:<name>",
 *       "tests": [{"id": <identity>, "assertion": <text the failure holds>}]}
 *    A Playwright identity is `<spec file> › <title path> › <project> › <case>`
 *    (`e2e/tools/row-identity.ts`). A Bun identity is `<test file> › <test name>` of its JUnit
 *    case, with the describe titles between them where a name alone is ambiguous. A Go identity is
 *    the test's name with its subtest, `TestName/subtest`.
 *  - `--base <sha>`: the tree the fault is planted in, the head whose test harness stays the
 *    head's (default: HEAD). `--via job` runs at that commit as GitHub has it, so push it first.
 *  - `--via job` (default): one build Job runs every destination's target, through
 *    `e2e/tools/browser-job.sh`. `--via local` runs `bazel test` of each target on this machine,
 *    with its own output base under the run's temporary directory; the Bun and Go targets with a
 *    `--test_filter` of the expected tests. A whole browser suite runs only through a Job.
 *
 *  The tool makes a private worktree at `--base` under a temporary directory, applies the change
 *  there (to its index alone for a Job, which checks the base out itself, so a change that does
 *  not apply stops the run before any Job), runs the targets, and reads
 *  each one with its own runner's record: a browser target's blob reports merged with
 *  `bunx playwright merge-reports --reporter=json`, a Bun or Go target's `test.xml`. The worktree
 *  and the directory are removed at exit.
 *
 *  Exit 0 only when every expected test matched at least one result, every target's setup
 *  succeeded, and each expected test failed with its declared assertion on every attempt. Exit 1
 *  names each expected test that matched nothing, passed (a row that failed and then passed on
 *  retry passed), or failed some other way. Exit 2 on a setup failure, which outranks the rest:
 *  a bad command line, a change that does not apply, a Job that did not run, a target with no
 *  test result or one Bazel ended other than PASSED, FAILED or FLAKY, a report that holds an error
 *  outside every row or no row at all, a skipped expected test. */
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs, stripVTControlCharacters } from "node:util";

import {
  IDENTITY_SEPARATOR,
  type JsonReport,
  parseRowIdentity,
  type ReportResult,
  type ReportRow,
  reportRows,
  rowIdentity,
} from "./row-identity";

const usage =
  "usage: bun e2e/tools/planted-fault.ts (--patch <file> | --transplant <sha>) --expect <json> [--base <sha>] [--via job|local]\n" +
  "  --patch       the fault: a patch applied from the repository root with patch -p1 --fuzz=0\n" +
  "  --transplant  the fault: that commit's change, git diff <sha>^1 <sha>, applied with git apply --3way\n" +
  '  --expect      a file or JSON: {"runner": "playwright"|"bun"|"go", "target": "//<package>:<name>",\n' +
  '                "tests": [{"id": <identity>, "assertion": <text of the failure>}]}, or a list of them\n' +
  "  --base        the commit the fault is planted in (default HEAD; --via job needs it pushed)\n" +
  "  --via         job (default): one build Job through e2e/tools/browser-job.sh; local: bazel test here";

const runners = ["playwright", "bun", "go"] as const;
export type Runner = (typeof runners)[number];

export interface ExpectedTest {
  readonly id: string;
  readonly assertion: string;
}

export interface Destination {
  readonly runner: Runner;
  readonly target: string;
  readonly tests: readonly ExpectedTest[];
}

export type Verdict = "failed-as-expected" | "matched-nothing" | "passed" | "failed-otherwise";

export interface TestOutcome {
  readonly id: string;
  readonly verdict: Verdict;
  readonly detail: string;
}

export interface DestinationOutcome {
  readonly destination: Destination;
  /** The target's overall status in the BEP, absent where the BEP holds none. */
  readonly status?: string;
  /** Each way the run failed to test the destination; any one makes the exit 2. */
  readonly setup: readonly string[];
  readonly tests: readonly TestOutcome[];
}

const labelPattern = /^\/\/[\w./+-]*:[\w./+-]+$/u;

export function parseExpectations(value: unknown): readonly Destination[] {
  const list = Array.isArray(value) ? value : [value];
  if (list.length === 0) throw new Error("the expectations name no destination");
  return list.map((entry): Destination => {
    const shown = JSON.stringify(entry);
    const { runner, target, tests } = (entry ?? {}) as Record<string, unknown>;
    if (!runners.includes(runner as Runner)) {
      throw new Error(`a destination's runner is one of ${runners.join(", ")}: ${shown}`);
    }
    if (typeof target !== "string" || !labelPattern.test(target)) {
      throw new Error(`a destination's target is a Bazel label, //<package>:<name>: ${shown}`);
    }
    if (!Array.isArray(tests) || tests.length === 0) {
      throw new Error(`a destination names no test it expects to fail: ${shown}`);
    }
    return {
      runner: runner as Runner,
      target,
      tests: tests.map((candidate): ExpectedTest => {
        const { id, assertion } = (candidate ?? {}) as Record<string, unknown>;
        const test = JSON.stringify(candidate);
        if (typeof assertion !== "string" || assertion === "") {
          throw new Error(
            `an expected test names an assertion, the text of the failure it expects: ${test}`
          );
        }
        if (typeof id !== "string" || id === "")
          throw new Error(`an expected test names its id: ${test}`);
        if (runner === "playwright") return { assertion, id: rowIdentity(parseRowIdentity(id)) };
        if (runner === "bun" && id.split(IDENTITY_SEPARATOR).length < 2) {
          throw new Error(`a Bun identity is <test file> › <test name of its JUnit case>: ${test}`);
        }
        return { assertion, id };
      }),
    };
  });
}

/** Bazel's statuses of a test that ran its tests; any other is a setup failure. */
const testedStatuses = ["PASSED", "FAILED", "FLAKY"];

interface BepEvent {
  readonly id?: Record<string, { readonly label?: string } | undefined>;
  readonly testSummary?: { readonly overallStatus?: string };
  readonly testResult?: { readonly status?: string };
  readonly aborted?: { readonly reason?: string; readonly description?: string };
}

/** Each label's overall test status, and why Bazel aborted a label it gave no status. */
function readBep(text: string): { statuses: Map<string, string>; aborted: Map<string, string> } {
  const statuses = new Map<string, string>();
  const summarized = new Set<string>();
  const aborted = new Map<string, string>();
  for (const line of text.split("\n")) {
    if (line.trim() === "") continue;
    const event = JSON.parse(line) as BepEvent;
    const label = Object.values(event.id ?? {}).find((part) => part?.label !== undefined)?.label;
    if (label === undefined) continue;
    // A bzlmod BEP may spell a main-repository label `@@//...`; an expectation never does.
    const named = label.replace(/^@@?(?=\/\/)/u, "");
    if (event.testSummary?.overallStatus !== undefined) {
      statuses.set(named, event.testSummary.overallStatus);
      summarized.add(named);
    } else if (event.testResult?.status !== undefined && !summarized.has(named)) {
      statuses.set(named, event.testResult.status);
    }
    if (event.aborted !== undefined) {
      aborted.set(
        named,
        [event.aborted.reason, event.aborted.description].filter(Boolean).join(": ")
      );
    }
  }
  return { aborted, statuses };
}

/** Where a records directory keeps a target's outputs: `testlogs/<package>/<name>`. */
export function testlogsOf(records: string, label: string): string {
  const [pkg, name] = label.slice(2).split(":");
  return join(records, "testlogs", pkg, name);
}

function firstLine(text: string): string {
  return (
    text
      .split("\n")
      .map((line) => line.trim())
      .find((line) => line !== "" && !/^(Failed|=== RUN\b|--- FAIL\b)/u.test(line)) ?? ""
  );
}

const errorText = (result: ReportResult): string =>
  result.errors.map((error) => stripVTControlCharacters(error.message ?? "")).join("\n");

const attempts = (count: number): string =>
  count === 1 ? "1 attempt, failed" : `${count} attempts, each failed`;

function judgeRow(
  test: ExpectedTest,
  results: readonly ReportResult[],
  setup: string[]
): TestOutcome | undefined {
  const tried = results.filter((result) => result.status !== "skipped");
  if (tried.length === 0) {
    setup.push(`${test.id} was skipped, so the run did not test it`);
    return undefined;
  }
  if (tried.some((result) => result.status === "interrupted")) {
    setup.push(`${test.id} was interrupted, so the run did not finish testing it`);
    return undefined;
  }
  const passed = tried.filter((result) => result.status === "passed");
  const failed = tried.filter((result) => result.status !== "passed");
  if (passed.length > 0) {
    const detail =
      failed.length === 0
        ? `passed on ${passed.length === 1 ? "its one attempt" : `all ${passed.length} attempts`}`
        : `failed on attempt ${failed.map((result) => result.retry).join(", ")}, then passed on attempt ` +
          passed.map((result) => result.retry).join(", ");
    return { detail, id: test.id, verdict: "passed" };
  }
  const other = failed.find((result) => !errorText(result).includes(test.assertion));
  if (other !== undefined) {
    const shown = firstLine(errorText(other)) || `${other.status} with no error`;
    return { detail: `attempt ${other.retry}: ${shown}`, id: test.id, verdict: "failed-otherwise" };
  }
  return {
    detail: `${attempts(failed.length)} with the declared assertion`,
    id: test.id,
    verdict: "failed-as-expected",
  };
}

function judgePlaywright(
  destination: Destination,
  reportPath: string | undefined,
  setup: string[]
): TestOutcome[] {
  const label = destination.target;
  if (reportPath === undefined) {
    setup.push(`${label} left no blob report to merge, so its rows cannot be read`);
    return [];
  }
  let report: JsonReport;
  let rows: readonly ReportRow[];
  try {
    report = JSON.parse(readFileSync(reportPath, "utf8")) as JsonReport;
    rows = reportRows(report);
  } catch (error) {
    setup.push(
      `UNKNOWN: could not read the merged report of ${label} (${reportPath}): ${(error as Error).message}`
    );
    return [];
  }
  const outside = report.errors ?? [];
  if (outside.length > 0) {
    setup.push(
      `the run reported an error outside any row: ${firstLine(stripVTControlCharacters(outside[0].message ?? ""))}`
    );
    return [];
  }
  if (rows.length === 0) {
    setup.push(`UNKNOWN: the merged report of ${label} holds no row, so it tested nothing`);
    return [];
  }
  const outcomes: TestOutcome[] = [];
  for (const test of destination.tests) {
    const matches = rows.filter((row) => row.identity === test.id);
    if (matches.length === 0) {
      outcomes.push({
        detail: "no row of the report has this identity",
        id: test.id,
        verdict: "matched-nothing",
      });
      continue;
    }
    const outcome = judgeRow(
      test,
      matches.flatMap((row) => row.results),
      setup
    );
    if (outcome !== undefined) outcomes.push(outcome);
  }
  return outcomes;
}

interface JUnitCase {
  /** The `<testsuite>` names around the case, outermost first. */
  readonly suites: readonly string[];
  readonly name: string;
  readonly file?: string;
  status: "passed" | "failed" | "skipped";
  text: string;
}

function decodeXml(text: string): string {
  return text.replace(/&(#x[0-9a-f]+|#\d+|lt|gt|amp|quot|apos);/giu, (_, entity: string) => {
    if (entity.startsWith("#x") || entity.startsWith("#X"))
      return String.fromCodePoint(Number.parseInt(entity.slice(2), 16));
    if (entity.startsWith("#")) return String.fromCodePoint(Number.parseInt(entity.slice(1), 10));
    return { amp: "&", apos: "'", gt: ">", lt: "<", quot: '"' }[entity.toLowerCase()] ?? "";
  });
}

function attributesOf(text: string): Record<string, string> {
  const attributes: Record<string, string> = {};
  for (const match of text.matchAll(/([\w:-]+)\s*=\s*"([^"]*)"/gu))
    attributes[match[1]] = decodeXml(match[2]);
  return attributes;
}

/** Every `<testcase>` of a JUnit report, as Bun's junit reporter and rules_go write them. A
 *  CDATA section's text is escaped first, so a test log that prints a tag cannot read as one. */
export function junitCases(xml: string): readonly JUnitCase[] {
  const source = xml.replace(/<!\[CDATA\[([\s\S]*?)\]\]>/gu, (_, body: string) =>
    body.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
  );
  const tag = /<(\/?)(testsuite|testcase|failure|error|skipped)\b((?:[^>"]|"[^"]*")*?)(\/?)>/gu;
  const suites: string[] = [];
  const cases: JUnitCase[] = [];
  let current: JUnitCase | undefined;
  for (let match = tag.exec(source); match !== null; match = tag.exec(source)) {
    const [, closing, element, attributeText, selfClosing] = match;
    const attributes = attributesOf(attributeText);
    if (element === "testsuite") {
      if (closing) suites.pop();
      else if (!selfClosing) suites.push(attributes.name ?? "");
    } else if (element === "testcase") {
      if (closing) {
        current = undefined;
      } else {
        const found: JUnitCase = {
          file: attributes.file,
          name: attributes.name ?? "",
          status: "passed",
          suites: [...suites],
          text: "",
        };
        cases.push(found);
        current = selfClosing ? undefined : found;
      }
    } else if (!closing && current !== undefined) {
      let body = "";
      if (!selfClosing) {
        const end = source.indexOf(`</${element}>`, tag.lastIndex);
        body = source.slice(tag.lastIndex, end < 0 ? undefined : end);
        if (end >= 0) tag.lastIndex = end + element.length + 3;
      }
      if (element !== "skipped") current.status = "failed";
      else if (current.status === "passed") current.status = "skipped";
      current.text = [current.text, attributes.message ?? "", decodeXml(body)]
        .filter((part) => part !== "")
        .join("\n");
    }
  }
  return cases;
}

/** A JUnit case's file and the identity's name the same file when one path ends with the other,
 *  so an identity may name it from `packages/dispatch` or from the repository root. */
const sameFile = (a: string, b: string): boolean =>
  a === b || a.endsWith(`/${b}`) || b.endsWith(`/${a}`);

function casesOf(
  destination: Destination,
  test: ExpectedTest,
  cases: readonly JUnitCase[]
): JUnitCase[] {
  if (destination.runner === "go") return cases.filter((found) => found.name === test.id);
  const parts = test.id.split(IDENTITY_SEPARATOR);
  const [file, name, describes] = [parts[0], parts[parts.length - 1], parts.slice(1, -1)];
  return cases.filter(
    (found) =>
      sameFile(found.file ?? found.suites[0] ?? "", file) &&
      found.name === name &&
      (describes.length === 0 ||
        describes.join(IDENTITY_SEPARATOR) === found.suites.slice(1).join(IDENTITY_SEPARATOR))
  );
}

function judgeJUnit(destination: Destination, logs: string, setup: string[]): TestOutcome[] {
  const label = destination.target;
  const path = join(logs, "test.xml");
  if (!existsSync(path)) {
    setup.push(`UNKNOWN: ${label} left no test.xml (${path}), so none of its tests can be read`);
    return [];
  }
  const cases = junitCases(readFileSync(path, "utf8"));
  if (cases.length === 0) {
    setup.push(`UNKNOWN: the test.xml of ${label} holds no test case, so it tested nothing`);
    return [];
  }
  const own = label.slice(2).replace(":", "/");
  if (cases.every((found) => found.name === own && found.file === undefined)) {
    setup.push(
      `the test.xml of ${label} is Bazel's own summary of the target, not a JUnit case for each test: ` +
        "the target's rule must write one (Bun's --reporter=junit, the junit option of bazel/bun/defs.bzl)"
    );
    return [];
  }
  const outcomes: TestOutcome[] = [];
  for (const test of destination.tests) {
    const matches = casesOf(destination, test, cases);
    if (matches.length === 0) {
      outcomes.push({
        detail: `no JUnit case of ${label} has this name`,
        id: test.id,
        verdict: "matched-nothing",
      });
      continue;
    }
    if (matches.some((found) => found.status === "skipped")) {
      setup.push(`${test.id} was skipped, so the run did not test it`);
      continue;
    }
    const passed = matches.filter((found) => found.status === "passed");
    if (passed.length > 0) {
      const detail =
        matches.length === 1
          ? "the case passed"
          : `${passed.length} of its ${matches.length} cases passed: ` +
            passed
              .map((found) => [...found.suites.slice(1), found.name].join(IDENTITY_SEPARATOR))
              .join("; ");
      outcomes.push({ detail, id: test.id, verdict: "passed" });
      continue;
    }
    const other = matches.find((found) => !found.text.includes(test.assertion));
    outcomes.push(
      other === undefined
        ? {
            detail:
              matches.length === 1
                ? "failed with the declared assertion"
                : `${matches.length} cases, each failed with the declared assertion`,
            id: test.id,
            verdict: "failed-as-expected",
          }
        : {
            detail: firstLine(other.text) || "failed with no message",
            id: test.id,
            verdict: "failed-otherwise",
          }
    );
  }
  return outcomes;
}

/** What a run's records say of each destination. `records` holds `bep.json`, `bazel-exit` and
 *  `testlogs/<package>/<name>/`; `reports` gives each browser target's merged report. */
export function judgeRecords(
  destinations: readonly Destination[],
  records: string,
  reports: ReadonlyMap<string, string>
): readonly DestinationOutcome[] {
  const bepPath = join(records, "bep.json");
  if (!existsSync(bepPath)) {
    return destinations.map((destination) => ({
      destination,
      setup: [`UNKNOWN: no bep.json in ${records}, so no target's result can be read`],
      tests: [],
    }));
  }
  const { aborted, statuses } = readBep(readFileSync(bepPath, "utf8"));
  const exitPath = join(records, "bazel-exit");
  const bazelExit = existsSync(exitPath)
    ? readFileSync(exitPath, "utf8").trim()
    : "with a code it did not record";
  return destinations.map((destination): DestinationOutcome => {
    const label = destination.target;
    const status = statuses.get(label);
    const setup: string[] = [];
    if (status === undefined) {
      const cause = aborted.get(label);
      setup.push(
        `${label} has no test result in the BEP: Bazel exited ${bazelExit}${cause ? ` (${cause})` : ""}`
      );
      return { destination, setup, tests: [] };
    }
    if (!testedStatuses.includes(status)) {
      setup.push(`${label} ended ${status} in Bazel, so its tests did not all run`);
      return { destination, setup, status, tests: [] };
    }
    const tests =
      destination.runner === "playwright"
        ? judgePlaywright(destination, reports.get(label), setup)
        : judgeJUnit(destination, testlogsOf(records, label), setup);
    return { destination, setup, status, tests };
  });
}

export function exitCodeOf(outcomes: readonly DestinationOutcome[]): 0 | 1 | 2 {
  if (outcomes.some((outcome) => outcome.setup.length > 0)) return 2;
  return outcomes.every((outcome) =>
    outcome.tests.every((test) => test.verdict === "failed-as-expected")
  )
    ? 0
    : 1;
}

const verdictWords: Record<Verdict, string> = {
  "failed-as-expected": "failed as expected",
  "failed-otherwise": "failed some other way",
  "matched-nothing": "matched nothing",
  passed: "passed",
};

export function outcomeLines(outcomes: readonly DestinationOutcome[]): string[] {
  const lines: string[] = [];
  for (const outcome of outcomes) {
    const { runner, target } = outcome.destination;
    lines.push(`${target} (${runner}; Bazel: ${outcome.status ?? "no test result"})`);
    for (const failure of outcome.setup) lines.push(`  setup failure: ${failure}`);
    for (const test of outcome.tests)
      lines.push(`  ${verdictWords[test.verdict]}: ${test.id}`, `      ${test.detail}`);
  }
  return lines;
}

interface Arguments {
  readonly change: { readonly patch: string } | { readonly transplant: string };
  readonly destinations: readonly Destination[];
  readonly base: string;
  readonly via: "job" | "local";
}

function refuse(message: string): never {
  console.error(`planted-fault: ${message}`);
  process.exit(2);
}

function readArguments(): Arguments {
  let values: Record<string, string | undefined>;
  try {
    values = parseArgs({
      options: {
        base: { type: "string" },
        expect: { type: "string" },
        patch: { type: "string" },
        transplant: { type: "string" },
        via: { type: "string" },
      },
      strict: true,
    }).values;
  } catch {
    console.error(usage);
    process.exit(2);
  }
  if (values.expect === undefined || !["job", "local", undefined].includes(values.via)) {
    console.error(usage);
    process.exit(2);
  }
  if ((values.patch === undefined) === (values.transplant === undefined)) {
    refuse(`give exactly one of --patch and --transplant\n${usage}`);
  }
  let destinations: readonly Destination[];
  try {
    const text = /^\s*[[{]/u.test(values.expect)
      ? values.expect
      : readFileSync(values.expect, "utf8");
    destinations = parseExpectations(JSON.parse(text));
  } catch (error) {
    refuse(`--expect: ${(error as Error).message}`);
  }
  return {
    base: values.base ?? "HEAD",
    change:
      values.patch !== undefined
        ? { patch: resolve(values.patch) }
        : { transplant: values.transplant as string },
    destinations,
    via: (values.via ?? "job") as "job" | "local",
  };
}

function run(
  command: readonly string[],
  cwd: string,
  env?: Record<string, string>
): { code: number; out: string } {
  const spawned = Bun.spawnSync([...command], {
    cwd,
    env: { ...process.env, ...env },
    stderr: "pipe",
    stdout: "pipe",
  });
  return { code: spawned.exitCode ?? -1, out: `${spawned.stdout}${spawned.stderr}`.trimEnd() };
}

function output(command: readonly string[], cwd: string): string {
  const result = run(command, cwd);
  if (result.code !== 0) refuse(`${command.join(" ")} exited ${result.code}:\n${result.out}`);
  return result.out.trim();
}

const packageDirectory = fileURLToPath(new URL("../../", import.meta.url));
const browserJob = fileURLToPath(new URL("./browser-job.sh", import.meta.url));

/** The merged JSON report of one target's blob reports, written beside the run. */
function mergedReport(logs: string, label: string, scratch: string): string | undefined {
  const blobs = join(logs, "test.outputs", "blob-report");
  if (!existsSync(blobs) || !readdirSync(blobs).some((name) => name.endsWith(".zip")))
    return undefined;
  const merged = join(scratch, `${label.replace(/\W+/gu, "_")}.report.json`);
  const result = run(
    ["bunx", "playwright", "merge-reports", "--reporter=json", blobs],
    packageDirectory,
    {
      PLAYWRIGHT_JSON_OUTPUT_NAME: merged,
    }
  );
  if (result.code !== 0 || !existsSync(merged)) {
    refuse(
      `setup failure: bunx playwright merge-reports over ${blobs} exited ${result.code}:\n${result.out}`
    );
  }
  return merged;
}

function testFilter(destination: Destination): string | undefined {
  const escaped = (text: string): string => text.replace(/[\\^$.*+?()[\]{}|/]/gu, "\\$&");
  if (destination.runner === "go") {
    // `-test.run` matches each level of a subtest name apart; a parent alone runs all of its subtests.
    const parents = [...new Set(destination.tests.map((test) => test.id.split("/")[0]))];
    return `^(?:${parents.map(escaped).join("|")})$`;
  }
  if (destination.runner === "bun") {
    return destination.tests
      .map((test) => escaped(test.id.split(IDENTITY_SEPARATOR).at(-1) ?? ""))
      .join("|");
  }
  return undefined;
}

if (import.meta.main) {
  const args = readArguments();
  const repository = output(["git", "rev-parse", "--show-toplevel"], process.cwd());
  const base = output(["git", "rev-parse", "--verify", `${args.base}^{commit}`], repository);
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "planted-fault-"));
  const tree = join(scratch, "tree");
  const outputBase = join(scratch, "output-base");
  const cleanUp = (): void => {
    if (existsSync(outputBase)) run(["bazel", `--output_base=${outputBase}`, "shutdown"], tree);
    // Twice forced, so a worktree that git or a wrapper of it locked on add is removed as well.
    if (existsSync(tree))
      run(["git", "worktree", "remove", "--force", "--force", tree], repository);
    // Bazel's outputs, and the records a Job copies back, are read-only.
    run(["chmod", "-R", "u+w", scratch], repository);
    try {
      rmSync(scratch, { force: true, recursive: true });
    } catch (error) {
      console.error(`planted-fault: could not remove ${scratch}: ${(error as Error).message}`);
    }
  };
  process.on("exit", cleanUp);
  for (const signal of ["SIGINT", "SIGTERM"] as const) process.on(signal, () => process.exit(130));

  const change = join(scratch, "change.patch");
  let named: string;
  if ("patch" in args.change) {
    copyFileSync(args.change.patch, change);
    named = `the patch ${args.change.patch}`;
  } else {
    const sha = output(
      ["git", "rev-parse", "--verify", `${args.change.transplant}^{commit}`],
      repository
    );
    writeFileSync(change, `${output(["git", "diff", "--binary", `${sha}^1`, sha], repository)}\n`);
    named = `the change of ${sha} (git diff ${sha.slice(0, 12)}^1 ${sha.slice(0, 12)})`;
  }
  if (readFileSync(change, "utf8").trim() === "")
    refuse(`setup failure: ${named} is empty, so it plants nothing`);
  // A Job checks out the base itself and applies the change with `git apply --3way`, so a run via
  // a Job needs only the worktree's index, read at the base, to learn that the change applies: a
  // checkout of the whole tree is half a gigabyte of files nothing here reads.
  const indexOnly = args.via === "job";
  output(
    [
      "git",
      "worktree",
      "add",
      "--detach",
      "--quiet",
      ...(indexOnly ? ["--no-checkout"] : []),
      tree,
      base,
    ],
    repository
  );
  if (indexOnly) output(["git", "read-tree", base], tree);
  const applied = indexOnly
    ? run(["git", "apply", "--cached", ...("patch" in args.change ? [] : ["--3way"]), change], tree)
    : "patch" in args.change
      ? run(["patch", "--batch", "--forward", "--fuzz=0", "-p1", "-i", change], tree)
      : run(["git", "apply", "--3way", change], tree);
  const transplantHint =
    "Write a patch that puts the same defect back at the base, as e2e/planted-faults/defects/<pr>.patch, and pass it with --patch.";
  if (applied.code !== 0) {
    refuse(
      // `git apply` names every file it applied cleanly too; only the files that failed matter.
      `setup failure: ${named} does not apply to ${base}:\n` +
        `${applied.out
          .split("\n")
          .filter(
            (line) =>
              !/^(Applied patch to .* cleanly\.|Performing three-way merge\.\.\.|Checking patch )/u.test(
                line
              )
          )
          .join("\n")}\n` +
        ("patch" in args.change ? "Rebase the patch onto the base." : transplantHint)
    );
  }
  // A three-way apply of a change the base already holds succeeds and changes nothing; its run
  // would test the base and could only pass. A checkout's new files are staged first, since a
  // diff of the working tree does not see an untracked file.
  if (!indexOnly) output(["git", "add", "--all"], tree);
  const changed = run(["git", "diff", "--cached", "--quiet", base], tree);
  if (changed.code === 0) {
    refuse(
      `setup failure: ${named} applies to ${base} and changes nothing there, since the base already ` +
        `holds it, so it plants nothing.\n${"patch" in args.change ? "" : transplantHint}`
    );
  }
  console.error(`planted-fault: ${named}, planted in ${base}, run via ${args.via}`);

  const outcomes: DestinationOutcome[] = [];
  const browsers = args.destinations.filter((destination) => destination.runner === "playwright");
  if (args.via === "job") {
    const records = join(scratch, "out");
    const labels = [...new Set(args.destinations.map((destination) => destination.target))];
    const job = Bun.spawnSync(
      [
        "bash",
        browserJob,
        "--commit",
        base,
        "--targets",
        labels.join(","),
        "--patch",
        change,
        "--out",
        records,
      ],
      { cwd: repository, stderr: "inherit", stdout: "inherit" }
    );
    if (job.exitCode !== 0)
      refuse(`setup failure: e2e/tools/browser-job.sh exited ${job.exitCode}, so no target ran`);
    const reports = new Map<string, string>();
    for (const destination of browsers) {
      // browser-job.sh merges each target's blob reports in the pod, with the image's own
      // Playwright, into reports/<name>.json.
      const own = join(records, "reports", `${destination.target.split(":")[1]}.json`);
      const merged = existsSync(own)
        ? own
        : mergedReport(testlogsOf(records, destination.target), destination.target, scratch);
      if (merged !== undefined) reports.set(destination.target, merged);
    }
    outcomes.push(...judgeRecords(args.destinations, records, reports));
  } else {
    for (const [index, destination] of args.destinations.entries()) {
      const records = join(scratch, `local-${index}`);
      mkdirSync(records);
      const filter = testFilter(destination);
      const bazel = Bun.spawnSync(
        [
          "bazel",
          `--output_base=${outputBase}`,
          "test",
          `--build_event_json_file=${join(records, "bep.json")}`,
          "--nozip_undeclared_test_outputs",
          ...(filter === undefined ? [] : [`--test_filter=${filter}`]),
          destination.target,
        ],
        { cwd: tree, stderr: "inherit", stdout: "inherit" }
      );
      writeFileSync(join(records, "bazel-exit"), `${bazel.exitCode}\n`);
      symlinkSync(
        output(["bazel", `--output_base=${outputBase}`, "info", "bazel-testlogs"], tree),
        join(records, "testlogs")
      );
      const reports = new Map<string, string>();
      if (destination.runner === "playwright") {
        const merged = mergedReport(
          testlogsOf(records, destination.target),
          destination.target,
          scratch
        );
        if (merged !== undefined) reports.set(destination.target, merged);
      }
      outcomes.push(...judgeRecords([destination], records, reports));
    }
  }

  for (const line of outcomeLines(outcomes)) console.log(line);
  const code = exitCodeOf(outcomes);
  const expected = outcomes.flatMap((outcome) => outcome.tests);
  console.log(
    code === 0
      ? `every one of the ${expected.length} expected tests failed with its declared assertion`
      : code === 1
        ? `${expected.filter((test) => test.verdict !== "failed-as-expected").length} of ${expected.length} expected tests did not fail as declared`
        : "a setup failure: the run did not test what the fault is planted for, so nothing is judged"
  );
  process.exit(code);
}
