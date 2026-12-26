import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";
import type { FullConfig, FullResult, Reporter, Suite, TestCase, TestError, TestResult } from "@playwright/test/reporter";

import { titleSeparator } from "../configurations";
import { legRowFaults, rowId } from "../leg-rows";
import { listsRows } from "../playwright-argv";
import { dependencyProjects, median, placeUnits, type Row, type ShardWeights, type Unit, type UnitKind, unitKey } from "../shard-split";

const parallelModes = ["default", "none", "parallel", "serial"] as const;

type ParallelMode = (typeof parallelModes)[number];

function isParallelMode(mode: unknown): mode is ParallelMode {
  return parallelModes.some((known) => known === mode);
}

function parallelModeOf(suite: Suite): ParallelMode {
  const mode = "_parallelMode" in suite ? suite._parallelMode : undefined;
  if (!isParallelMode(mode)) {
    throw new Error(
      `e2e/shard-reporter.ts cannot read how the suite "${suite.title}" runs its rows: ` +
        `Suite._parallelMode is ${JSON.stringify(mode)}, not one of ${parallelModes.join(", ")}, ` +
        "the modes Playwright 1.64.1's createTestGroups groups rows by; read that function in the " +
        "installed Playwright and write groupOf again from it"
    );
  }
  return mode;
}

function groupOf(test: TestCase): { holder: TestCase | Suite; kind: UnitKind } {
  let insideParallel = false;
  let outermostSequential: Suite | undefined;
  let file: Suite | undefined;
  for (let parent: Suite | undefined = test.parent; parent; parent = parent.parent) {
    const mode = parallelModeOf(parent);
    if (mode === "serial" || mode === "default") outermostSequential = parent;
    if (mode === "parallel") insideParallel = true;
    if (parent.type === "file") file = parent;
  }
  if (file === undefined) {
    throw new Error(`the row "${test.title}" is in no file suite, so it cannot be placed`);
  }
  if (!insideParallel) return { holder: file, kind: "file" };
  if (outermostSequential === undefined) return { holder: test, kind: "row" };
  return {
    holder: outermostSequential,
    kind: outermostSequential.type === "file" ? "file" : "describe",
  };
}

function titlesBelowFile(entry: Suite | TestCase): string[] {
  const titles: string[] = [];
  let at: Suite | TestCase = entry;
  while (at.type !== "file") {
    if (at.type !== "describe" || at.title !== "") titles.push(at.title);
    if (at.parent === undefined) {
      throw new Error(`"${entry.title}" is in no file suite, so it has no titles below one`);
    }
    at = at.parent;
  }
  return titles.reverse();
}

function projectOf(projectSuite: Suite): string {
  return projectSuite.project()?.name ?? projectSuite.title;
}

function rowOf(projectSuite: Suite, fileSuite: Suite, test: TestCase): Row {
  return {
    file: fileSuite.title.split(sep).join("/"),
    project: projectOf(projectSuite),
    runs: test.expectedStatus !== "skipped",
    title: titlesBelowFile(test).join(titleSeparator),
  };
}

function placementUnits(
  suite: Suite,
  setups: ReadonlySet<string>
): (Unit & { rows: Row[]; tests: TestCase[] })[] {
  const units = new Map<TestCase | Suite, Unit & { rows: Row[]; tests: TestCase[] }>();
  for (const projectSuite of suite.suites) {
    if (setups.has(projectOf(projectSuite))) continue;
    for (const fileSuite of projectSuite.suites) {
      for (const test of fileSuite.allTests()) {
        const row = rowOf(projectSuite, fileSuite, test);
        const { holder, kind } = groupOf(test);
        let unit = units.get(holder);
        if (unit === undefined) {
          unit = {
            key: unitKey(
              kind,
              row.project,
              row.file,
              test.repeatEachIndex,
              titlesBelowFile(holder)
            ),
            rows: [],
            tests: [],
          };
          units.set(holder, unit);
        }
        unit.rows.push(row);
        unit.tests.push(test);
      }
    }
  }
  return [...units.values()];
}

const diagnosticSchema = "dispatch-dashboard-placement-capture/v1";
const root = resolve(fileURLToPath(new URL("../../../../", import.meta.url)));
const relativeReporter = "packages/dispatch/e2e/tools/dashboard-placement-capture.ts";
const expectedFiles = [
  ["board-rolling.multiprocess.e2e.ts", 1],
  ["coedit.multiprocess.e2e.ts", 1],
  ["cross-build.multiprocess.e2e.ts", 34],
  ["document-delete-outlived-room.multiprocess.e2e.ts", 1],
  ["document-delete-stale-readers.multiprocess.e2e.ts", 3],
  ["newer-content.multiprocess.e2e.ts", 2],
  ["ordinary-edits-checked.multiprocess.e2e.ts", 10],
  ["read-marker-disk-stall.multiprocess.e2e.ts", 1],
  ["rum.multiprocess.e2e.ts", 2],
  ["schema-switch.multiprocess.e2e.ts", 1],
  ["task-comment-drawing.multiprocess.e2e.ts", 65],
  ["update-refused.multiprocess.e2e.ts", 4],
] as const;
const sixMissingLeaves = [
  ["cross-build.multiprocess.e2e.ts", "safe delete: store across processes: held append: no socket on B receives E before doc_updates holds E"],
  ["cross-build.multiprocess.e2e.ts", "safe delete: store across processes: receipt on B: a socket on B gets no receipt for its edit before doc_updates holds it, and none of 1 when B's append fails"],
  ["cross-build.multiprocess.e2e.ts", "safe delete: flag and capability: other callers: a page of this tree's build (Dispatch A) and a request with no page build store what they write to a restored document at count 1, and are refused DOCUMENT_DELETED_SINCE_READ at count 0"],
  ["cross-build.multiprocess.e2e.ts", "safe delete: unknown event type: a page of this tree's build draws an event of a type no build knows as a readable line naming the type in Pins, History and Activity, with no TypeError"],
  ["ordinary-edits-checked.multiprocess.e2e.ts", "reconnect after an unstored edit: a second page on A receives nothing of an edit A never stored, gets it once the author's reconnect to B stores it, and its own edit made on it is stored after it"],
  ["ordinary-edits-checked.multiprocess.e2e.ts", "reconnect after an unstored paragraph added and then deleted: a second page on A receives nothing of it, B applies the author's reconnect SyncStep2 that carries it and its removal, and the second page then holds both and has its own edit stored"],
] as const;
const identity = (row: Pick<Row, "project" | "file" | "title">) =>
  JSON.stringify([row.project, row.file, row.title]);
const allowedChanges = new Set(sixMissingLeaves.map(([file, title]) => identity({project: "chromium", file, title})));

type Member = {
  readonly id: string;
  readonly titlePath: readonly string[];
  readonly titlesBelowFile: readonly string[];
  readonly expectedStatus: string;
  readonly repeatEachIndex: number;
  readonly location: { file: string; line: number; column: number };
  readonly ancestors: readonly { title: string; type: string; parallelMode: ParallelMode }[];
};
type CapturedUnit = Unit & { readonly rowIds: readonly string[]; readonly members: readonly Member[] };
type Capture = {
  readonly schema: typeof diagnosticSchema;
  readonly diagnosticOnly: true;
  readonly sourceBinding: unknown;
  readonly sourceHashes: Readonly<Record<string, string>>;
  readonly units: readonly CapturedUnit[];
  readonly baseline: ShardWeights;
};
type Approval = {
  readonly project: string;
  readonly file: string;
  readonly title: string;
  readonly seconds: number;
  readonly provenance: Readonly<Record<string, unknown>>;
};

function sha(text: string | Buffer): string {
  return createHash("sha256").update(text).digest("hex");
}

function readJSON(path: string): unknown {
  return JSON.parse(readFileSync(path, "utf8"));
}

function outputJSON(path: string, value: unknown): void {
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`, { flag: "wx" });
}

function object(value: unknown, what: string): asserts value is Record<string, unknown> {
  assert(value !== null && typeof value === "object" && !Array.isArray(value), `${what} must be an object`);
}

function groupBody(text: string, end: string): string {
  const start = text.indexOf("const parallelModes = [");
  const stop = text.indexOf(end, start);
  assert(start >= 0 && stop > start, "cannot bind original grouping block");
  return text.slice(start, stop).trim();
}

function sourceHashes(): Record<string, string> {
  const paths = [
    "packages/dispatch/BUILD.bazel",
    "packages/dispatch/package.json",
    "packages/dispatch/e2e/playwright.config.ts",
    "packages/dispatch/e2e/playwright-argv.ts",
    "packages/dispatch/e2e/configurations.ts",
    "packages/dispatch/e2e/shard-reporter.ts",
    "packages/dispatch/e2e/shard-split.ts",
    "packages/dispatch/e2e/leg-rows.ts",
    "packages/dispatch/e2e/multiprocess-shard-weights.json",
    "packages/dispatch/e2e/task-drawing/transitions.ts",
    "packages/dispatch/e2e/task-drawing/fixtures.ts",
    "packages/dispatch/web/src/features/refs/task-form-drawing-fixture.ts",
    relativeReporter,
    ...expectedFiles.map(([file]) => `packages/dispatch/e2e/${file}`),
  ];
  return Object.fromEntries(paths.map(path => [path, sha(readFileSync(join(root, path)))]));
}

function assertCurrentHashes(hashes: Readonly<Record<string, string>>): void {
  for (const [path, expected] of Object.entries(hashes)) {
    assert.equal(sha(readFileSync(join(root, path))), expected, `frozen input changed: ${path}`);
  }
}

function finiteWeights(weights: ShardWeights): void {
  const input: unknown = weights;
  object(input, "weights");
  const projects: unknown = input.projects;
  const files: unknown = input.files;
  const rows: unknown = input.rows;
  object(projects, "weights.projects");
  object(files, "weights.files");
  object(rows, "weights.rows");
  const check = (value: unknown) => assert(typeof value === "number" && Number.isFinite(value) && value >= 0, "weight must be finite nonnegative seconds");
  for (const seconds of Object.values(projects)) check(seconds);
  for (const projectFiles of Object.values(files)) {
    object(projectFiles, "weights.files project");
    for (const seconds of Object.values(projectFiles)) check(seconds);
  }
  for (const projectRows of Object.values(rows)) {
    object(projectRows, "weights.rows project");
    for (const fileRows of Object.values(projectRows)) {
      object(fileRows, "weights.rows file");
      for (const seconds of Object.values(fileRows)) check(seconds);
    }
  }
}

function fallbackRows(units: readonly CapturedUnit[], weights: ShardWeights) {
  return units.flatMap(unit => unit.rows.flatMap((row, index) => {
    if (weights.rows[row.project]?.[row.file]?.[row.title] !== undefined) return [];
    const file = weights.files[row.project]?.[row.file];
    const by = file !== undefined ? "file" : "project";
    const seconds = file ?? weights.projects[row.project] ?? median(Object.values(weights.projects));
    return [{
      unitKey: unit.key,
      memberIndex: index,
      rowId: unit.rowIds[index],
      row,
      by,
      seconds,
      discoveryRunnable: row.runs,
      approvedMeasurementCandidate: allowedChanges.has(identity(row)),
    }];
  }));
}

function tableOnlyRows(units: readonly CapturedUnit[], weights: ShardWeights) {
  const actual = new Set(units.flatMap(unit => unit.rows.map(identity)));
  return Object.entries<ShardWeights["rows"][string]>(weights.rows).flatMap(([project, files]) =>
    Object.entries<ShardWeights["rows"][string][string]>(files).flatMap(([file, rows]) => Object.entries<number>(rows).flatMap(([title, seconds]) =>
      actual.has(identity({project, file, title})) ? [] : [{project, file, title, seconds}]
    ))
  );
}

function populationFaults(units: readonly CapturedUnit[]): string[] {
  const faults: string[] = [];
  const rows = units.flatMap(unit => unit.rows);
  const ids = units.flatMap(unit => unit.rowIds);
  if (units.length !== 125) faults.push(`expected 125 units, discovered ${units.length}`);
  if (rows.length !== 125) faults.push(`expected 125 rows, discovered ${rows.length}`);
  if (new Set(ids).size !== ids.length) faults.push("discovery contains repeated row IDs");
  if (new Set(units.map(unit => unit.key)).size !== units.length) faults.push("discovery contains repeated unit keys");
  const counts = new Map<string, number>();
  for (const row of rows) {
    counts.set(row.file, (counts.get(row.file) ?? 0) + 1);
    if (row.project !== "chromium") faults.push(`unexpected project ${row.project}`);
  }
  if (counts.size !== expectedFiles.length) faults.push(`expected 12 spec files, discovered ${counts.size}`);
  for (const [file, count] of expectedFiles) if (counts.get(file) !== count) faults.push(`${file}: expected ${count} rows, discovered ${counts.get(file) ?? 0}`);
  for (const file of counts.keys()) if (!expectedFiles.some(([known]) => known === file)) faults.push(`unexpected spec ${file}`);
  for (const unit of units) {
    if (unit.rows.length !== unit.members.length || unit.rows.length !== unit.rowIds.length) faults.push(`member cardinality differs: ${unit.key}`);
    if (unit.rows.length !== 1) faults.push(`source singleton census disagrees with actual Suite grouping: ${unit.key}`);
    for (let i = 0; i < unit.rows.length; i++) {
      const row = unit.rows[i];
      const member = unit.members[i];
      if (!member) continue;
      if (member.repeatEachIndex !== 0) faults.push(`unexpected repeat: ${unit.key}`);
      if (rowId(member.titlePath) !== member.id || member.id !== unit.rowIds[i]) faults.push(`rowId differs: ${unit.key}`);
      if (row.title !== member.titlesBelowFile.join(titleSeparator)) faults.push(`title differs: ${unit.key}`);
      if (row.runs !== (member.expectedStatus !== "skipped")) faults.push(`runs differs: ${unit.key}`);
      if (unit.rows.length === 1 && unit.key !== unitKey("row", row.project, row.file, member.repeatEachIndex, member.titlesBelowFile)) faults.push(`singleton key differs: ${unit.key}`);
    }
  }
  return faults;
}

function placement(units: readonly CapturedUnit[], weights: ShardWeights) {
  finiteWeights(weights);
  const snapshot = JSON.stringify(units);
  const byKey = new Map(units.map(unit => [unit.key, unit]));
  assert.equal(byKey.size, units.length, "duplicate unit key");
  const selection = units.flatMap(unit => unit.rowIds);
  assert.equal(new Set(selection).size, selection.length, "duplicate selection identity");
  const { placed, loads } = placeUnits(units, weights, 12);
  assert.equal(loads.length, 12);
  assert.equal(placed.length, units.length);
  assert.equal(JSON.stringify(units), snapshot, "placement mutated its input");
  const seen = new Set<string>();
  for (const unit of placed) {
    assert(!seen.has(unit.key), `duplicate placed key ${unit.key}`);
    seen.add(unit.key);
    const original = byKey.get(unit.key);
    assert(original, `extra unit ${unit.key}`);
    assert.deepEqual(unit.rows, original.rows, `changed ordered rows ${unit.key}`);
    assert.deepEqual(unit.rowIds, original.rowIds, `changed ordered identities ${unit.key}`);
    assert.deepEqual(unit.members, original.members, `changed ordered members ${unit.key}`);
    assert(Number.isInteger(unit.shard) && unit.shard >= 1 && unit.shard <= 12, "invalid shard");
  }
  assert.equal(seen.size, byKey.size, "omitted units");
  const legs = Array.from({ length: 12 }, (_, index) => ({
    leg: `dashboard-${index + 1}`,
    selection,
    ran: placed.filter(unit => unit.shard === index + 1).flatMap(unit => unit.rowIds),
  }));
  const faults = legRowFaults(legs);
  assert.deepEqual(faults, [], "row conservation failed");
  return {
    predictedOnly: true,
    loads,
    maximum: Math.max(...loads),
    placed,
    legs,
    legRowFaults: faults,
    missingExactTitles: fallbackRows(units, weights),
    tableOnlyRows: tableOnlyRows(units, weights),
  };
}

function allLeaves(weights: ShardWeights): Map<string, number> {
  return new Map(Object.entries<ShardWeights["rows"][string]>(weights.rows).flatMap(([project, files]) =>
    Object.entries<ShardWeights["rows"][string][string]>(files).flatMap(([file, rows]) => Object.entries<number>(rows).map(([title, seconds]) =>
      [identity({project, file, title}), seconds] as const
    ))
  ));
}

function validateCandidate(baseline: ShardWeights, candidate: ShardWeights, approvals: readonly Approval[]): void {
  finiteWeights(baseline);
  finiteWeights(candidate);
  assert.equal(approvals.length, 6, "need exactly six independently approved measurement records");
  const approved = new Map<string, Approval>();
  for (const approval of approvals) {
    const key = identity(approval);
    assert(allowedChanges.has(key), `unapproved identity ${key}`);
    assert(!approved.has(key), `duplicate approval ${key}`);
    assert(typeof approval.seconds === "number" && Number.isFinite(approval.seconds) && approval.seconds >= 0, `invalid approved duration ${key}`);
    object(approval.provenance, `provenance ${key}`);
    assert(Object.keys(approval.provenance).length > 0, `missing provenance ${key}`);
    approved.set(key, approval);
  }
  assert.deepEqual(new Set(approved.keys()), allowedChanges);
  assert.deepEqual(candidate.projects, baseline.projects, "project fallback changed");
  assert.deepEqual(candidate.files, baseline.files, "file fallback changed");
  const before = allLeaves(baseline);
  const after = allLeaves(candidate);
  for (const key of allowedChanges) assert(!before.has(key), `baseline no longer misses ${key}`);
  const changed = new Set<string>();
  for (const [key, seconds] of before) assert.equal(after.get(key), seconds, `existing qualified leaf changed or removed ${key}`);
  for (const [key, seconds] of after) {
    if (before.has(key)) continue;
    const approval = approved.get(key);
    assert(approval, `candidate adds an unapproved row ${key}`);
    assert.equal(seconds, approval.seconds, `candidate differs from approved measured value ${key}`);
    changed.add(key);
  }
  assert.deepEqual(changed, allowedChanges, "candidate must add exactly the six approved missing leaves");
  object(candidate.source, "candidate source");
  assert(typeof candidate.source.command === "string" && candidate.source.command.length > 0, "candidate names no source command");
  assert(typeof candidate.source.read === "string" && candidate.source.read.length > 0, "candidate names no source read");
}

function compare(capturePath: string, candidatePath: string, approvalsPath: string, outputPath: string): void {
  const capture = readJSON(capturePath) as Capture;
  assert.equal(capture.schema, diagnosticSchema);
  assert.equal(capture.diagnosticOnly, true);
  assertCurrentHashes(capture.sourceHashes);
  assert.deepEqual(populationFaults(capture.units), []);
  const candidate = readJSON(candidatePath) as ShardWeights;
  const approvals = readJSON(approvalsPath) as readonly Approval[];
  assert(Array.isArray(approvals), "approvals must be an array");
  validateCandidate(capture.baseline, candidate, approvals);
  const baselinePlacement = placement(capture.units, capture.baseline);
  const candidatePlacement = placement(capture.units, candidate);
  assert.equal(baselinePlacement.missingExactTitles.length, 11, "baseline fallback census differs");
  assert.equal(candidatePlacement.missingExactTitles.length, 5, "candidate fallback census differs");
  const before = new Map(baselinePlacement.placed.map(unit => [unit.key, unit.shard]));
  const moved = candidatePlacement.placed.flatMap(unit => before.get(unit.key) === unit.shard ? [] : [{key: unit.key, from: before.get(unit.key), to: unit.shard, rowIds: unit.rowIds}]);
  outputJSON(outputPath, {
    schema: "dispatch-dashboard-placement-comparison/v1",
    diagnosticOnly: true,
    predictedOnly: true,
    inputs: {
      capture: { path: resolve(capturePath), sha256: sha(readFileSync(capturePath)) },
      candidate: { path: resolve(candidatePath), sha256: sha(readFileSync(candidatePath)) },
      approvals: { path: resolve(approvalsPath), sha256: sha(readFileSync(approvalsPath)) },
    },
    sourceBinding: capture.sourceBinding,
    units: capture.units,
    approvals,
    baseline: baselinePlacement,
    candidate: candidatePlacement,
    moved,
    notClaimed: ["row execution", "target pass", "end-to-end speedup", "60-second fit"],
  });
}

export default class DashboardPlacementCapture implements Reporter {
  private output?: string;
  private preprocessed = false;
  private began = false;
  private errors: string[] = [];

  printsToStdio(): boolean {
    return false;
  }

  async preprocess({config, suite}: {config: FullConfig; suite: Suite}): Promise<void> {
    assert(listsRows(process.argv), "diagnostic reporter refuses any invocation without a real --list option");
    assert(!this.preprocessed, "duplicate preprocess");
    this.preprocessed = true;
    assert.equal(config.shard, null, "discovery must be unsharded");
    assert.equal(config.workers, 1, "discovery worker count differs");
    assert.equal(process.env.DISPATCH_E2E_PROCESSES, "2");
    assert.equal(process.env.DISPATCH_E2E_DASHBOARD_SHARD, "1");
    for (const name of ["DISPATCH_E2E_BINARY_B", "DISPATCH_E2E_WEB_DIST_B", "DISPATCH_E2E_TWO_PROCESS_WITNESS", "DISPATCH_E2E_SIGNIN", "PLAYWRIGHT_BASE_URL", "DISPATCH_E2E_REUSE_SERVERS"]) assert(!process.env[name], `unexpected ${name}`);
    const prefix = process.env.DISPATCH_DASHBOARD_CAPTURE_PREFIX;
    const bindingPath = process.env.DISPATCH_DASHBOARD_SOURCE_BINDING;
    assert(prefix, "DISPATCH_DASHBOARD_CAPTURE_PREFIX is required");
    assert(bindingPath, "DISPATCH_DASHBOARD_SOURCE_BINDING is required");
    this.output = resolve(prefix);
    const sourceBinding = readJSON(bindingPath);
    object(sourceBinding, "immutable source/runtime binding");
    assert(Object.keys(sourceBinding).length > 0, "empty immutable source/runtime binding");
    const originalText = readFileSync(join(root, "packages/dispatch/e2e/shard-reporter.ts"), "utf8");
    const diagnosticText = readFileSync(fileURLToPath(import.meta.url), "utf8");
    const originalGrouping = groupBody(originalText, "\nexport default class ShardReporter");
    const diagnosticGrouping = groupBody(diagnosticText, "\nconst diagnosticSchema");
    assert.equal(diagnosticGrouping, originalGrouping, "scratch groupOf/placementUnits no longer match the frozen shipping reporter exactly");
    const setups = dependencyProjects(suite.suites.map(projectSuite => projectSuite.project() ?? {}));
    const actual = placementUnits(suite, setups);
    const units: CapturedUnit[] = actual.map(unit => ({
      key: unit.key,
      rows: unit.rows,
      rowIds: unit.tests.map(test => rowId(test.titlePath())),
      members: unit.tests.map(test => {
        const ancestors: {title: string; type: string; parallelMode: ParallelMode}[] = [];
        for (let parent: Suite | undefined = test.parent; parent; parent = parent.parent) ancestors.push({title: parent.title, type: parent.type, parallelMode: parallelModeOf(parent)});
        return {
          id: rowId(test.titlePath()),
          titlePath: test.titlePath(),
          titlesBelowFile: titlesBelowFile(test),
          expectedStatus: test.expectedStatus,
          repeatEachIndex: test.repeatEachIndex,
          location: test.location,
          ancestors,
        };
      }),
    }));
    const baseline = readJSON(join(root, "packages/dispatch/e2e/multiprocess-shard-weights.json")) as ShardWeights;
    finiteWeights(baseline);
    const faults = populationFaults(units);
    const missingExactTitles = fallbackRows(units, baseline);
    if (missingExactTitles.length !== 11) faults.push(`expected 11 missing exact titles, discovered ${missingExactTitles.length}`);
    const capture: Capture = {
      schema: diagnosticSchema,
      diagnosticOnly: true,
      sourceBinding,
      sourceHashes: sourceHashes(),
      units,
      baseline,
    };
    outputJSON(`${this.output}.json`, {
      ...capture,
      invocation: {argv: process.argv, node: process.version, versions: process.versions, cwd: process.cwd()},
      sourceBindingInput: {path: resolve(bindingPath), sha256: sha(readFileSync(bindingPath))},
      groupingSourceSha256: sha(originalGrouping),
      expectedFiles,
      counts: {rows: units.reduce((sum, unit) => sum + unit.rows.length, 0), units: units.length, files: new Set(units.flatMap(unit => unit.rows.map(row => row.file))).size},
      dependencyProjects: [...setups],
      faults,
      missingExactTitles,
      tableOnlyRows: tableOnlyRows(units, baseline),
      notClaimed: ["body execution", "runtime precondition outcome", "new timing", "target pass", "current latency"],
    });
    writeFileSync(`${this.output}.rows.jsonl`, `${units.flatMap(unit => unit.rows.map((row, index) => JSON.stringify({unitKey: unit.key, memberIndex: index, row, member: unit.members[index]}))).join("\n")}\n`, {flag: "wx"});
    writeFileSync(`${this.output}.units.jsonl`, `${units.map(unit => JSON.stringify(unit)).join("\n")}\n`, {flag: "wx"});
    assert.deepEqual(faults, [], "actual Suite census differs; full capture was retained");
    assert.equal(setups.size, 0, "unexpected dependency projects");
    for (const project of suite.suites) {
      const entry = project.project();
      assert(entry, "missing project config");
      assert.equal(entry.name, "chromium");
      assert.equal(entry.retries, 0);
      assert.equal(entry.repeatEach, 1);
    }
    outputJSON(`${this.output}.baseline.json`, placement(units, baseline));
  }

  onBegin(_config: FullConfig, suite: Suite): void {
    assert(this.preprocessed, "onBegin without preprocess");
    assert.equal(suite.allTests().length, 125, "onBegin selection changed after capture");
    this.began = true;
  }

  onTestBegin(_test: TestCase, _result: TestResult): void {
    throw new Error("diagnostic --list capture must never execute a test body");
  }

  onError(error: TestError): void {
    this.errors.push(error.message ?? error.value ?? "unrendered Playwright error");
  }

  onEnd(result: FullResult): void {
    if (this.output) outputJSON(`${this.output}.receipt.json`, {
      schema: "dispatch-dashboard-list-receipt/v1",
      diagnosticOnly: true,
      listMode: listsRows(process.argv),
      preprocessed: this.preprocessed,
      onBegin: this.began,
      listStatus: result.status,
      errors: this.errors,
      notClaimed: ["browser row pass", "executed assertions", "measured timing", "final qualification"],
    });
  }
}

if (import.meta.main) {
  const [mode, capturePath, candidatePath, approvalsPath, outputPath, ...extra] = process.argv.slice(2);
  assert(mode === "compare" && capturePath && candidatePath && approvalsPath && outputPath && extra.length === 0,
    "usage: bun e2e/tools/dashboard-placement-capture.ts compare <capture.json> <candidate.json> <approved-six.json> <comparison.json>");
  compare(capturePath, candidatePath, approvalsPath, outputPath);
}
