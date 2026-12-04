/** The split of a sharded run by measured row time (`e2e/shard-split.ts`), and what the
 *  reporter gives each leg of the real config. Both selections' whole listings start together.
 *  Each leg test starts only its own shard listing, beside the whole listing it compares to.
 *  Every row of the real config is its own unit. `shard-split-fixtures.test.ts` covers grouping
 *  and title shapes the real config does not have.
 */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import {
  busProjectNames,
  busSpecPattern,
  pullRequestLaneProjects,
  rowsOfListing,
  tagged,
} from "../configurations";
import { legRowFaults } from "../leg-rows";
import {
  dependencyProjects,
  placeUnits,
  type Row,
  rowSeconds,
  type ShardWeights,
  tableWarnings,
  type Unit,
  unitKey,
} from "../shard-split";
import { listing, projectArguments, retained } from "./playwright-listing";

const weights = JSON.parse(
  readFileSync(new URL("../shard-weights.json", import.meta.url), "utf8")
) as ShardWeights;

const browserWorkflowPath = fileURLToPath(
  new URL("../../../../.github/workflows/dispatch-browser.yaml", import.meta.url)
);

/** The part of `.github/workflows/dispatch-browser.yaml` the leg count is read from: a part the
 *  file lacks reads as undefined, which `shardLegs` names. */
type BrowserWorkflow = {
  jobs?: { shard?: { strategy?: { matrix?: Record<string, unknown> | null } } };
} | null;

/** How many legs the shard job runs, read from its matrix. That is the count only while the
 *  matrix holds the one key `shard` listing 1 to N in order: an `include`, an `exclude` or a
 *  second key changes how many legs GitHub starts without changing the list, and a list with a
 *  hole leaves rows to a leg no job runs, since `--shard=N/M` numbers the legs 1 to M. Any other
 *  matrix is refused here rather than proved. */
function shardLegs(workflow: BrowserWorkflow): number {
  const matrix = workflow?.jobs?.shard?.strategy?.matrix;
  if (typeof matrix !== "object" || matrix === null) {
    throw new Error(`no jobs.shard.strategy.matrix in ${browserWorkflowPath}`);
  }
  const keys = Object.keys(matrix);
  if (keys.length !== 1 || keys[0] !== "shard") {
    throw new Error(
      `the shard job's matrix in ${browserWorkflowPath} holds ${keys.join(", ")}, not the one key shard`
    );
  }
  const listed = matrix.shard;
  if (
    !Array.isArray(listed) ||
    listed.length === 0 ||
    listed.some((leg, index) => leg !== index + 1)
  ) {
    throw new Error(
      `the shard matrix of ${browserWorkflowPath} is ${JSON.stringify(listed)}, not 1 to N`
    );
  }
  return listed.length;
}

const browserWorkflow = Bun.YAML.parse(
  readFileSync(browserWorkflowPath, "utf8")
) as BrowserWorkflow;
const legs = shardLegs(browserWorkflow);

test("the leg count is the shard matrix's one list of 1 to N", () => {
  // The controls: each plants one fault in a parsed copy of the workflow. An `include` or a second
  // key changes how many legs GitHub starts without changing the list; a hole or an empty list
  // numbers the legs other than `--shard` does.
  const planted = (change: (matrix: Record<string, unknown>) => void) => () => {
    const copy = structuredClone(browserWorkflow);
    const matrix = copy?.jobs?.shard?.strategy?.matrix;
    if (typeof matrix !== "object" || matrix === null) throw new Error("no matrix to plant in");
    change(matrix);
    return shardLegs(copy);
  };
  expect(planted((matrix) => Object.assign(matrix, { include: [{ shard: legs + 1 }] }))).toThrow(
    "not the one key shard"
  );
  expect(planted((matrix) => Object.assign(matrix, { browser: ["chromium", "webkit"] }))).toThrow(
    "not the one key shard"
  );
  expect(planted((matrix) => Object.assign(matrix, { shard: [1, 3] }))).toThrow("not 1 to N");
  expect(planted((matrix) => Object.assign(matrix, { shard: [] }))).toThrow("not 1 to N");
});

/** A table of three projects, one with a measured file and one measured row in it, for the
 *  placement's own rows. */
const table: ShardWeights = {
  files: { chromium: { "a.e2e.ts": 10 } },
  projects: { chromium: 2, iphone: 4, webkit: 9 },
  rows: { chromium: { "a.e2e.ts": { "a slow row": 30 } } },
  source: { command: "test", read: "test", runs: [] },
};

/** `row` as a unit of its own, keyed as the reporter keys one. */
function rowUnit(row: Row): Unit {
  return { key: unitKey("row", row.project, row.file, 0, [row.title]), rows: [row] };
}

/** `count` rows of `file` in `project`, each its own unit, titled `<prefix> <n>`. */
function rowUnits(project: string, file: string, prefix: string, count: number): Unit[] {
  return Array.from({ length: count }, (_, index) =>
    rowUnit({ file, project, runs: true, title: `${prefix} ${index + 1}` })
  );
}

test("a row the table holds costs its own time, else its file's mean row, else its project's median", () => {
  expect(rowSeconds({ file: "a.e2e.ts", project: "chromium", title: "a slow row" }, table)).toEqual(
    { by: "row", seconds: 30 }
  );
  expect(rowSeconds({ file: "a.e2e.ts", project: "chromium", title: "a new row" }, table)).toEqual({
    by: "file",
    seconds: 10,
  });
  expect(rowSeconds({ file: "new.e2e.ts", project: "chromium", title: "a row" }, table)).toEqual({
    by: "project",
    seconds: 2,
  });
  // A project the table has no row of takes the median of every project's median row.
  expect(rowSeconds({ file: "a.e2e.ts", project: "firefox", title: "a slow row" }, table)).toEqual({
    by: "project",
    seconds: 4,
  });
});

test("the heaviest unit goes first, each onto the leg with the least time so far", () => {
  const skipped: Row = { file: "e.e2e.ts", project: "iphone", runs: false, title: "skipped" };
  const units: Unit[] = [
    // 30 s: the row the table holds.
    {
      key: "a",
      rows: [{ file: "a.e2e.ts", project: "chromium", runs: true, title: "a slow row" }],
    },
    // 20 s: a describe of two rows the table does not hold, in its measured file.
    {
      key: "b",
      rows: [
        { file: "a.e2e.ts", project: "chromium", runs: true, title: "kept › one" },
        { file: "a.e2e.ts", project: "chromium", runs: true, title: "kept › two" },
      ],
    },
    // 16 s: four rows of a file the table has no entry for, by the project median.
    {
      key: "c",
      rows: Array.from({ length: 4 }, (_, index) => ({
        file: "d.e2e.ts",
        project: "iphone",
        runs: true,
        title: `row ${index}`,
      })),
    },
    // 0 s: a row skipped where it is declared weighs nothing and is still placed.
    { key: "d", rows: [skipped] },
  ];
  const { loads, placed } = placeUnits(units, table, 2);
  expect(placed.map((unit) => [unit.key, unit.seconds, unit.estimated, unit.shard])).toEqual([
    ["a", 30, 0, 1],
    ["b", 20, 0, 2],
    ["c", 16, 4, 2],
    ["d", 0, 0, 1],
  ]);
  expect(loads).toEqual([30, 36]);
});

test("a file's rows the table has no entry for spread over every leg, not onto one", () => {
  // The shape that set the legs apart on 2026-11-26: a new file of many rows, each placed by its
  // project's median, beside measured rows that already fill the legs evenly.
  const measured: Unit[] = [1, 2, 3, 4].map((leg) => ({
    key: `measured ${leg}`,
    rows: [{ file: "a.e2e.ts", project: "chromium", runs: true, title: "a slow row" }],
  }));
  const fresh = rowUnits("chromium", "new.e2e.ts", "new row", 36);
  const { placed } = placeUnits([...measured, ...fresh], table, 4);
  const perLeg = [1, 2, 3, 4].map(
    (leg) =>
      placed.filter(
        (unit) => unit.shard === leg && unit.rows.some((row) => row.file === "new.e2e.ts")
      ).length
  );
  expect(perLeg).toEqual([9, 9, 9, 9]);
});

test("the placement is the same whatever order the units come in, so every leg computes one", () => {
  const units: Unit[] = [
    ...rowUnits("chromium", "a.e2e.ts", "row", 13),
    ...rowUnits("iphone", "b.e2e.ts", "row", 11),
    ...rowUnits("webkit", "c.e2e.ts", "row", 16),
  ];
  const key = (unit: Unit & { shard: number }) => `${unit.key}:${unit.shard}`;
  const forward = placeUnits(units, table, 4).placed.map(key).sort();
  const backward = placeUnits([...units].reverse(), table, 4)
    .placed.map(key)
    .sort();
  expect(backward).toEqual(forward);
  expect(forward).toHaveLength(units.length);
});

test("a unit's key tells a describe from a row of its title, and one copy of a row from another", () => {
  const keys = [
    unitKey("row", "chromium", "a.e2e.ts", 0, ["sign-in"]),
    unitKey("describe", "chromium", "a.e2e.ts", 0, ["sign-in"]),
    unitKey("row", "chromium", "a.e2e.ts", 1, ["sign-in"]),
    unitKey("file", "chromium", "a.e2e.ts", 0, []),
  ];
  expect(new Set(keys).size).toBe(keys.length);
});

test("a leg count that is no whole number above zero, or a table of no project, is refused", () => {
  expect(() => placeUnits([], table, 0)).toThrow("a whole number of legs");
  expect(() => placeUnits([], { ...table, projects: {} }, 4)).toThrow("holds no project");
});

test("a table more than seven days old, or a tenth of a leg's rows estimated, warns; a fresh one does not", () => {
  const now = new Date("2026-11-22T12:00:00.000Z");
  expect(tableWarnings("2026-11-15T12:00:00.000Z", now, 400, 39)).toEqual([]);
  const old = tableWarnings("2026-11-15T11:00:00.000Z", now, 400, 0);
  expect(old).toHaveLength(1);
  expect(old[0]).toContain("7.0 days ago");
  expect(old[0]).toContain("bun e2e/tools/shard-weights.ts --main 17");
  const estimated = tableWarnings("2026-11-22T00:00:00.000Z", now, 400, 40);
  expect(estimated).toHaveLength(1);
  expect(estimated[0]).toStartWith("40 of this leg's 400 rows");
  // A read the table does not hold as a date warns rather than passing as fresh.
  expect(tableWarnings("test", now, 400, 0)[0]).toContain("at no date it names");
});

test("a project another names as a dependency or teardown is a setup project, and no other", () => {
  expect(
    dependencyProjects([
      { dependencies: ["setup"], teardown: "cleanup" },
      { dependencies: [] },
      {},
      { dependencies: ["setup", "seed"] },
    ])
  ).toEqual(new Set(["setup", "cleanup", "seed"]));
  expect(dependencyProjects([{}, { dependencies: [] }])).toEqual(new Set());
});

const rowKey = (row: Pick<Row, "project" | "file" | "title">) =>
  `${row.project} › ${row.file} › ${row.title}`;

const configPath = "e2e/playwright.config.ts";
const selections = [
  { name: "the default selection", args: [] },
  {
    name: "the pull-request lane",
    args: [...projectArguments(pullRequestLaneProjects), "--grep", tagged("pr").source],
  },
].map(({ name, args }) => ({
  name,
  args,
  whole: retained(listing(import.meta.url, configPath, {}, args)),
}));

for (const { name, args, whole } of selections) {
  for (let leg = 1; leg <= legs; leg += 1) {
    test(`leg ${leg} of ${legs} of ${name} holds the rows the placement gives it`, async () => {
      const [wholeReport, legReport] = await Promise.all([
        whole,
        listing(
          import.meta.url,
          configPath,
          {},
          [...args, `--shard=${leg}/${legs}`],
          ["./e2e/shard-reporter.ts"]
        ),
      ]);
      const rows = rowsOfListing(wholeReport);
      expect(rows.length).toBeGreaterThan(0);
      const selection = rows.map(rowKey);
      expect(new Set(selection).size, `${name} has duplicate row keys`).toBe(selection.length);
      const { placed } = placeUnits(
        rows.map((row) =>
          rowUnit({
            file: row.file,
            project: row.project,
            runs: row.expectedStatus !== "skipped",
            title: row.title,
          })
        ),
        weights,
        legs
      );
      expect(
        placed.flatMap((unit) => unit.rows.map(rowKey)).sort(),
        `the placement partitions ${name}`
      ).toEqual(selection.slice().sort());
      expect(
        placed.every(({ shard }) => Number.isInteger(shard) && shard >= 1 && shard <= legs)
      ).toBe(true);

      const expected: string[] = [];
      const otherLegs: string[] = [];
      for (const unit of placed) {
        for (const row of unit.rows) (unit.shard === leg ? expected : otherLegs).push(rowKey(row));
      }
      const ran = rowsOfListing(legReport).map(rowKey).sort();
      expect(new Set(ran).size, `duplicates on leg ${leg} of ${name}`).toBe(ran.length);
      // Account for the other legs by their placement, so the partition check reports only
      // rows this leg omitted, added or took from another leg.
      expect(
        legRowFaults([
          { leg: `shard-${leg}`, selection, ran },
          { leg: "other legs (expected)", selection, ran: otherLegs },
        ])
      ).toEqual([]);
      expect(ran).toEqual(expected.sort());
    });
  }
}

/** The shard job's browser step's script, which this file holds to naming no bus project. */
const shardSuiteScript = readFileSync(
  new URL("../../../../.github/scripts/dispatch-browser-shard-suite.sh", import.meta.url),
  "utf8"
);

// The bus project's row of the split, which is that it has none. Its rows read the frames their
// stack's bus carried, and a shard leg's stacks have no bus: a run that selected the bus project
// beside the lane's other projects would be refused before it started (`busRunOf`,
// e2e/configurations.ts). So it is out of the default selection, every default project that
// would see a bus file ignores it (`busSpecPattern`), and it runs on a leg of its own, the alone
// job's `chromium-bus`; neither selection the legs above split holds a row of it or of its files,
// and no lane of the shard job's script names it.
test("no leg of the shard job holds a row of the bus project or of a bus file", async () => {
  for (const project of busProjectNames) {
    expect(
      shardSuiteScript.includes(`--project=${project}`),
      `.github/scripts/dispatch-browser-shard-suite.sh names --project=${project}`
    ).toBe(false);
  }
  const reports = await Promise.all(selections.map(({ whole }) => whole));
  for (const [index, { name }] of selections.entries()) {
    const rows = rowsOfListing(reports[index]);
    expect(rows.length).toBeGreaterThan(0);
    expect(
      rows
        .filter((row) => busProjectNames.includes(row.project) || busSpecPattern.test(row.file))
        .map(rowKey),
      `the rows of ${name} that are the bus project's or in a bus file`
    ).toEqual([]);
  }
});
