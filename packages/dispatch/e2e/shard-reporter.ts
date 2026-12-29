import { readFileSync, writeFileSync } from "node:fs";
import * as nodeModule from "node:module";
import { join, sep } from "node:path";
import type { FullConfig, Reporter, Suite, TestCase, TestRun } from "@playwright/test/reporter";

import { titleSeparator } from "./configurations";
import { prepareBrowserStacks, prepareLayoutAfterSharding } from "./global-setup";
import { named, rowId, shownRow } from "./leg-rows";
import {
  dependencyProjects,
  placeUnits,
  type Row,
  type ShardWeights,
  tableWarnings,
  type Unit,
  type UnitKind,
  unitKey,
} from "./shard-split";

const weightsFile = new URL("./shard-weights.json", import.meta.url);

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

function refuseOtherCases(rows: readonly Row[], weights: ShardWeights, table: string): void {
  const selected = new Set(
    rows.map(({ project, file, title }) => [project, file, title].join(titleSeparator))
  );
  const listed = new Set(
    Object.entries(weights.rows).flatMap(([project, files]) =>
      Object.entries(files).flatMap(([file, titles]) =>
        Object.keys(titles).map((title) => [project, file, title].join(titleSeparator))
      )
    )
  );
  const onlyListed = [...listed].filter((name) => !selected.has(name));
  const onlySelected = [...selected].filter((name) => !listed.has(name));
  if (onlyListed.length === 0 && onlySelected.length === 0) return;
  throw new Error(
    `e2e/${table} lists ${listed.size} cases and this run selected ${selected.size}. ` +
      `Listed and not selected, so no shard runs them: ${named(onlyListed) || "none"}. ` +
      `Selected and not listed: ${named(onlySelected) || "none"}. ` +
      "Select each listed case again, or change the list with the spec"
  );
}

export default class ShardReporter implements Reporter {
  private lists?: { readonly dir: string; readonly leg: string; readonly setups: Set<string> };
  private placed: TestCase[] = [];

  constructor(
    private readonly options: {
      readonly listsEveryCase?: boolean;
      readonly weightsFile?: string;
    } = {}
  ) {}

  printsToStdio(): boolean {
    return false;
  }

  async preprocess({
    config,
    suite,
    testRun,
  }: {
    config: FullConfig;
    suite: Suite;
    testRun: TestRun;
  }): Promise<void> {
    const shard = config.shard;
    if (!shard) return;
    testRun.skipSharding();
    const setups = dependencyProjects(
      suite.suites.map((projectSuite) => projectSuite.project() ?? {})
    );
    const dir = process.env.DISPATCH_E2E_LEG_ROWS_DIR;
    if (dir) {
      const leg = process.env.DISPATCH_E2E_LEG_NAME || `shard-${shard.current}`;
      this.lists = { dir, leg, setups };
      this.writeList("selection", this.testsOf(suite));
    }
    if (shard.total === 1) {
      await this.prepareLayout(config, suite);
      return;
    }
    const table = this.options.weightsFile ?? "shard-weights.json";
    const input = this.options.weightsFile ? new URL(table, import.meta.url) : weightsFile;
    const weights = JSON.parse(readFileSync(input, "utf8")) as ShardWeights;
    const units = placementUnits(suite, setups);
    if (this.options.listsEveryCase) {
      refuseOtherCases(
        units.flatMap((unit) => unit.rows),
        weights,
        table
      );
    }
    const { loads, placed } = placeUnits(units, weights, shard.total);
    const assignmentFile = process.env.DISPATCH_E2E_SHARD_ASSIGNMENT_FILE;
    if (assignmentFile && process.argv.includes("--list")) {
      writeFileSync(
        assignmentFile,
        JSON.stringify(placed.flatMap(({ rows, shard }) => rows.map((row) => ({ ...row, shard }))))
      );
    }
    const mine = placed.filter((unit) => unit.shard === shard.current);
    const kept = new Set(mine.flatMap((unit) => unit.tests));
    const isMine = (test: TestCase) => kept.has(test);
    const keepMine = (entry: Suite | TestCase): void => {
      if (entry.type === "test") {
        if (!isMine(entry)) testRun.exclude(entry);
        return;
      }
      const tests = entry.allTests();
      if (!tests.some(isMine)) testRun.exclude(entry);
      else if (!tests.every(isMine)) {
        for (const child of [...entry.entries()]) keepMine(child);
      }
    };
    for (const projectSuite of suite.suites) {
      if (setups.has(projectOf(projectSuite))) continue;
      for (const fileSuite of [...projectSuite.suites]) keepMine(fileSuite);
    }
    const rows = mine.reduce((sum, unit) => sum + unit.rows.length, 0);
    const estimated = mine.reduce((sum, unit) => sum + unit.estimated, 0);
    const total = loads.reduce((sum, load) => sum + load, 0);
    process.stderr.write(
      `shard ${shard.current} of ${shard.total}, placed by measured row time: ${rows} rows in ` +
        `${mine.length} units, ${Math.round(loads[shard.current - 1] ?? 0)} s of row time ` +
        `expected of the run's ${Math.round(total)} s; ${estimated} of these rows are in files ` +
        `e2e/${table} has no entry for, placed by their project's median row\n`
    );
    if (!this.options.weightsFile) {
      for (const warning of tableWarnings(weights.source.read, new Date(), rows, estimated)) {
        process.stderr.write(`::warning title=shard ${shard.current} row-time table::${warning}\n`);
      }
    }
    await this.prepareLayout(config, suite);
  }

  private async prepareLayout(config: FullConfig, suite: Suite): Promise<void> {
    if (!prepareLayoutAfterSharding) return;
    const rows = suite.allTests().length;
    if (rows === 0) return;
    config.workers = Math.min(config.workers, rows);
    if (nodeModule.getCompileCacheDir?.() !== undefined) nodeModule.flushCompileCache();
    await prepareBrowserStacks(config);
  }

  onBegin(_config: FullConfig, suite: Suite): void {
    this.placed = this.testsOf(suite);
    if (!this.options.listsEveryCase) this.writeList("ran", this.placed);
  }

  async onEnd(): Promise<{ status: "failed" } | undefined> {
    if (!this.lists || !this.options.listsEveryCase) return undefined;
    const endedAs = (test: TestCase) => test.results.at(-1)?.status ?? "not run";
    this.writeList(
      "ran",
      this.placed.filter((test) => endedAs(test) === "passed")
    );
    const others = this.placed.filter((test) => endedAs(test) !== "passed");
    if (others.length === 0) return undefined;
    process.stderr.write(
      `::error title=${this.lists.leg}::${others.length} of its ${this.placed.length} cases did not pass: ` +
        `${named(others.map((test) => `${shownRow(rowId(test.titlePath()))} (${endedAs(test)})`))}\n`
    );
    return { status: "failed" };
  }

  private testsOf(suite: Suite): TestCase[] {
    const setups = this.lists?.setups;
    return suite.suites
      .filter((projectSuite) => !setups?.has(projectOf(projectSuite)))
      .flatMap((projectSuite) => projectSuite.allTests());
  }

  private writeList(kind: "selection" | "ran", tests: readonly TestCase[]): void {
    if (!this.lists) return;
    const { dir, leg } = this.lists;
    const rows = tests.map((test) => rowId(test.titlePath())).sort();
    writeFileSync(join(dir, `${leg}.${kind}.jsonl`), rows.length > 0 ? `${rows.join("\n")}\n` : "");
  }
}
