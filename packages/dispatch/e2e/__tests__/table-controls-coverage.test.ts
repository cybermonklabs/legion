import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";

import {
  BASE_INVENTORY_FILE,
  type BaseInventory,
  CHECKS,
  type Check,
  type CoverageRecord,
  type CoverageRow,
  type CoverageTuple,
  compareCoverage,
  coverageOfReport,
  parseInventory,
  readBaseInventory,
  rowOf,
} from "../table-controls-coverage";

// The coverage of `table-controls.stub.e2e.ts`'s rows k-one-row, k-bar and k-no-growth
// (`e2e/table-controls-coverage.ts`): the base inventory as it was committed, and the comparison
// that holds a head's records to it, over records built from the inventory and over a report of
// the shape Playwright's JSON reporter writes. A browser run's own report goes through the same
// reader and comparison in `e2e/tools/check-table-controls-coverage.ts`.

const base = readBaseInventory();

/** A surface at a size, in a row and a project. */
interface Spot {
  readonly row: string;
  readonly project: string;
  readonly surface: string;
  readonly width: string;
}

/** `check` in `state` at `spot`, as one string a set holds. */
function placed(spot: Spot, state: string, check: string): string {
  return JSON.stringify([spot.row, spot.project, spot.surface, spot.width, state, check]);
}

/** The records of a head that ran every check of `inventory`, taking the first or the last way of
 *  each fork it reached, one record a row and project, under the inventory's titles. */
function headOf(inventory: BaseInventory, pick: "first" | "last"): CoverageRecord[] {
  const taken = new Set<string>();
  const reached = (spot: Spot, when: { state: string; check: string } | undefined) =>
    when === undefined || taken.has(placed(spot, when.state, when.check));
  const tuples = new Map<string, CoverageTuple[]>();
  const add = (spot: Spot, tuple: CoverageTuple) => {
    const id = rowOf(spot.row, spot.project);
    const list = tuples.get(id);
    if (list === undefined) tuples.set(id, [tuple]);
    else list.push(tuple);
  };
  // A fork reached only once a way of another is taken, so the forks are walked until a walk
  // takes no new way.
  const forks = new Set(inventory.forks);
  for (let grew = true; grew; ) {
    grew = false;
    for (const fork of forks) {
      if (!reached(fork, fork.when)) continue;
      const way = pick === "first" ? fork.ways[0] : fork.ways.at(-1);
      if (way === undefined) {
        throw new Error(`a fork with no way at ${placed(fork, fork.state, "")}`);
      }
      taken.add(placed(fork, fork.state, way));
      const { state, surface, width } = fork;
      add(fork, { check: way, state, surface, width });
      forks.delete(fork);
      grew = true;
    }
  }
  for (const check of inventory.checks) {
    if (!reached(check, check.when)) continue;
    const { state, surface, width } = check;
    add(check, { check: check.check, state, surface, width });
  }
  return [...inventory.titles].map(([id, title]) => {
    const [row = "", project = ""] = id.split(" in ");
    return { project, row: row as CoverageRow, title, tuples: tuples.get(id) ?? [] };
  });
}

/** `records` with every tuple `drop` holds taken out of the record of `row` in `project`. */
function without(
  records: readonly CoverageRecord[],
  row: string,
  project: string,
  drop: (tuple: CoverageTuple) => boolean
): CoverageRecord[] {
  return records.map((record) =>
    record.row === row && record.project === project
      ? { ...record, tuples: record.tuples.filter((tuple) => !drop(tuple)) }
      : record
  );
}

/** A tuple of `row` in `project` as a problem names it. */
function named(row: string, project: string, tuple: CoverageTuple): string {
  const { check, state, surface, width } = tuple;
  return `${rowOf(row, project)}: ${surface} at ${width}, ${state}: ${check}`;
}

/** The base checks of `row` in `project` that `which` holds and that follow no observation: each
 *  of them a head must run whichever way it takes at each fork. */
function unconditional(row: string, project: string, which: (tuple: CoverageTuple) => boolean) {
  return base.checks.filter(
    (check) =>
      check.row === row && check.project === project && check.when === undefined && which(check)
  );
}

/** The checks of `CHECKS` the base code did not run, each added to a row since the inventory's
 *  commit. The inventory stays as it was committed, so a new check's name goes here as well as in
 *  `CHECKS`. */
const ADDED_SINCE_BASE: readonly Check[] = [];

test("the fixture has the expected digest, each row has a title in both projects, checks and forks have the expected counts, and every CHECKS name is listed or added since", () => {
  const digest = createHash("sha256").update(readFileSync(BASE_INVENTORY_FILE)).digest("hex");
  expect(digest).toBe("1b13ebd5e3692e203e9b10253cd069c48b93540d96c71685995e174b8e6530a6");
  expect([...base.titles.keys()].sort()).toEqual(
    ["k-bar", "k-no-growth", "k-one-row"].flatMap((row) =>
      ["stub", "stub-phone"].map((project) => rowOf(row, project))
    )
  );
  expect([base.checks.length, base.forks.length]).toEqual([1899, 169]);
  // Every check a row records is one the base code ran somewhere or one added since, so no name
  // stands unused.
  const listed = new Set<string>([
    ...base.checks.map((check) => check.check),
    ...base.forks.flatMap((fork) => fork.ways),
  ]);
  expect(CHECKS.filter((check) => !listed.has(check))).toEqual([...ADDED_SINCE_BASE]);
});

test("the inventory lists the priority page's word search and its Unclaimed flag apart, each with its own acts", () => {
  for (const [project, width] of [
    ["stub", "1440x900"],
    ["stub", "1280x800"],
    ["stub-phone", "390x664"],
  ] as const) {
    const states = base.checks
      .filter(
        (check) =>
          check.row === "k-no-growth" &&
          check.project === project &&
          check.surface === "priority page" &&
          check.width === width
      )
      .map((check) => check.state);
    expect([...new Set(states)].sort()).toEqual([
      "the Unclaimed flag picked",
      "the Unclaimed flag picked, a row selected",
      "the Unclaimed flag picked, the display menu opened",
      "the Unclaimed flag picked, the filter panel opened",
      "the word audit searched",
      "the word audit searched, a row selected",
      "the word audit searched, the display menu opened",
      "the word audit searched, the filter panel opened",
    ]);
  }
});

test("a head that ran every base check passes, whichever way it took at each fork", () => {
  expect(compareCoverage(base, headOf(base, "first"))).toEqual([]);
  expect(compareCoverage(base, headOf(base, "last"))).toEqual([]);
});

test("a head with one surface left out of a row's pass fails, naming each base tuple of it", () => {
  const head = headOf(base, "first");
  for (const { project, row, tuples } of head) {
    for (const surface of new Set(tuples.map((tuple) => tuple.surface))) {
      const left = (tuple: CoverageTuple) => tuple.surface === surface;
      const problems = compareCoverage(base, without(head, row, project, left));
      expect(problems.filter((problem) => !problem.includes(`: ${surface} at `))).toEqual([]);
      const missing = unconditional(row, project, left).map(
        (tuple) => `${named(row, project, tuple)}: not run`
      );
      expect(missing.length).toBeGreaterThan(0);
      expect(missing.filter((one) => !problems.includes(one))).toEqual([]);
    }
  }
});

test("a head with one width left out of a row's pass fails, naming each base tuple of it", () => {
  const head = headOf(base, "first");
  for (const { project, row, tuples } of head) {
    for (const width of new Set(tuples.map((tuple) => tuple.width))) {
      const left = (tuple: CoverageTuple) => tuple.width === width;
      const problems = compareCoverage(base, without(head, row, project, left));
      expect(problems.filter((problem) => !problem.includes(` at ${width}, `))).toEqual([]);
      const missing = unconditional(row, project, left).map(
        (tuple) => `${named(row, project, tuple)}: not run`
      );
      expect(missing.length).toBeGreaterThan(0);
      expect(missing.filter((one) => !problems.includes(one))).toEqual([]);
    }
  }
});

test("a head with one check left out of a row's pass fails, naming that check at each place", () => {
  for (const pick of ["first", "last"] as const) {
    const head = headOf(base, pick);
    for (const { project, row, tuples } of head) {
      for (const check of new Set(tuples.map((tuple) => tuple.check))) {
        const problems = compareCoverage(
          base,
          without(head, row, project, (tuple) => tuple.check === check)
        );
        expect(problems.length).toBeGreaterThan(0);
        expect(problems.filter((problem) => !problem.includes(check))).toEqual([]);
      }
    }
  }
});

/** The checks a row made only in its first traversal at the base commit, each with its row and
 *  project: each, left out alone, is the one problem the comparison names. */
const FIRST_TRAVERSAL_ONLY: readonly (readonly [CoverageRow, string, CoverageTuple])[] = [
  // k-one-row's first traversal: one control row, its height, the header line's search box, no
  // stray control above the first row, the census naming the probe outside the card alone, and
  // the page within the phone's width, which it reads on the phone's Inbox too.
  [
    "k-one-row",
    "stub",
    { check: "one control row", state: "no narrowing on", surface: "Inbox", width: "1440x900" },
  ],
  [
    "k-one-row",
    "stub",
    {
      check: "the control row has a height",
      state: "no narrowing on",
      surface: "project List",
      width: "1280x800",
    },
  ],
  [
    "k-one-row",
    "stub",
    {
      check: "the header line holds a search box",
      state: "no narrowing on",
      surface: "Inbox drawer",
      width: "1280x800",
    },
  ],
  [
    "k-one-row",
    "stub-phone",
    {
      check: "no stray control outside the control row",
      state: "no narrowing on",
      surface: "search bar",
      width: "390x664",
    },
  ],
  [
    "k-one-row",
    "stub",
    {
      check: "the census names the probe outside the card alone",
      state: "no narrowing on",
      surface: "Inbox",
      width: "1280x800",
    },
  ],
  [
    "k-one-row",
    "stub-phone",
    {
      check: "the page fits the phone",
      state: "no narrowing on",
      surface: "Inbox",
      width: "390x664",
    },
  ],
  // k-no-growth's first traversal: the first row at its narrowed top as the options panel opens
  // and shuts and as the filter panel opens, and the priority page's word search moving it at most
  // 1 px.
  [
    "k-no-growth",
    "stub-phone",
    {
      check: "the first row stays at its narrowed top",
      state: "the project CORE picked, the options panel opened",
      surface: "Inbox",
      width: "390x664",
    },
  ],
  [
    "k-no-growth",
    "stub-phone",
    {
      check: "the first row stays at its narrowed top",
      state: "the project CORE picked, the options panel shut",
      surface: "Inbox",
      width: "390x664",
    },
  ],
  [
    "k-no-growth",
    "stub",
    {
      check: "the first row stays at its narrowed top",
      state: "Needs you picked, the filter panel opened",
      surface: "project List",
      width: "1440x900",
    },
  ],
  [
    "k-no-growth",
    "stub",
    {
      check: "the narrowing moves the first row at most 1 px, naming the control row and the gap",
      state: "the word audit searched",
      surface: "priority page",
      width: "1440x900",
    },
  ],
];

test("each check a row made only in its first traversal at the base commit is a base tuple, and a head without it fails on that tuple alone", () => {
  const head = headOf(base, "first");
  for (const [row, project, tuple] of FIRST_TRAVERSAL_ONLY) {
    const same = (one: CoverageTuple) =>
      one.surface === tuple.surface &&
      one.width === tuple.width &&
      one.state === tuple.state &&
      one.check === tuple.check;
    expect(unconditional(row, project, same)).toHaveLength(1);
    expect(compareCoverage(base, without(head, row, project, same))).toEqual([
      `${named(row, project, tuple)}: not run`,
    ]);
  }
});

test("a fork holds exactly one way: none fails, and both fail", () => {
  const head = headOf(base, "first");
  const fork = base.forks.find((one) => one.when === undefined && one.row === "k-bar");
  if (fork === undefined) throw new Error("no k-bar fork without a when");
  const { project, row, state, surface, width } = fork;
  const [taken, other] = fork.ways;
  if (taken === undefined || other === undefined) throw new Error("a fork of one way");
  const forked = `${rowOf(row, project)}: ${surface} at ${width}, ${state}: ${fork.ways.join(" | ")}`;
  const here = (tuple: CoverageTuple) =>
    tuple.surface === surface && tuple.width === width && tuple.state === state;
  const none = without(head, row, project, (tuple) => here(tuple) && tuple.check === taken);
  expect(compareCoverage(base, none)).toContain(`${forked}: records none of these`);
  const both = head.map((record) =>
    record.row === row && record.project === project
      ? { ...record, tuples: [...record.tuples, { check: other, state, surface, width }] }
      : record
  );
  expect(compareCoverage(base, both)).toContain(`${forked}: records 2 of these`);
});

test("a head's records stand for the base's rows and projects under their titles", () => {
  const head = headOf(base, "first");
  const [one, ...rest] = head;
  if (one === undefined) throw new Error("no record");
  const id = rowOf(one.row, one.project);
  // A row with no record ran none of its checks, so each of them is named after the record.
  const unrecorded = compareCoverage(base, rest);
  expect(unrecorded[0]).toBe(`${id}: no coverage record`);
  expect(unrecorded.filter((problem) => !problem.startsWith(`${id}: `))).toEqual([]);
  expect(compareCoverage(base, [...head, one])).toEqual([`${id}: 2 coverage records`]);
  expect(compareCoverage(base, [{ ...one, title: "k-one-row: another" }, ...rest])).toEqual([
    `${id}: the row's title is "k-one-row: another", not "${one.title}"`,
  ]);
  expect(compareCoverage(base, [...head, { ...one, project: "chromium" }])).toEqual([
    `${rowOf(one.row, "chromium")}: a record of a row the inventory does not hold`,
  ]);
});

/** One attachment of a report, its body in base64 as `--reporter=json` writes it. */
interface Attachment {
  readonly name: string;
  readonly contentType: string;
  readonly body: string;
}

/** `value` as the body of an attachment named `name`. */
function attached(name: string, value: unknown): Attachment {
  const body = Buffer.from(JSON.stringify(value)).toString("base64");
  return { body, contentType: "application/json", name };
}

/** A Playwright JSON report of `records` as `--reporter=json` writes one: a suite of the file
 *  holding a spec a title, each with a test a project, whose first attempt failed and whose last,
 *  of `status`, attached the row's record beside another attachment; and a row of the file that
 *  attached none. */
function reportOf(records: readonly CoverageRecord[], status = "passed") {
  const titles = [...new Set(records.map((record) => record.title))];
  const specs = titles.map((title) => ({
    tests: records
      .filter((record) => record.title === title)
      .map((record) => ({
        projectName: record.project,
        results: [
          { attachments: [] as Attachment[], status: "failed" },
          {
            attachments: [
              attached("control row heights", ""),
              attached("table-controls coverage", record),
            ],
            status,
          },
        ],
      })),
    title,
  }));
  const phoneRow = {
    tests: [{ projectName: "stub-phone", results: [{ attachments: [], status: "passed" }] }],
    title: "k-bar: the phone Inbox lists its controls in Options and badges three narrowings",
  };
  return { suites: [{ specs: [], suites: [{ specs: [...specs, phoneRow] }] }] };
}

test("a report's records are read from each row's last attempt, and a record that lacks a base tuple fails on it", () => {
  const head = headOf(base, "last");
  const read = coverageOfReport(reportOf(head));
  expect(read.problems).toEqual([]);
  // A report holds one spec a title, its tests by project, so it lists the records by row.
  const byRow = (records: readonly CoverageRecord[]) =>
    [...records].sort((a, b) => rowOf(a.row, a.project).localeCompare(rowOf(b.row, b.project)));
  expect(byRow(read.records)).toEqual(byRow(head));
  expect(compareCoverage(base, read.records)).toEqual([]);

  const [one] = head;
  if (one === undefined) throw new Error("no record");
  const [dropped] = unconditional(one.row, one.project, () => true);
  if (dropped === undefined) throw new Error("no check");
  const same = (tuple: CoverageTuple) =>
    tuple.surface === dropped.surface &&
    tuple.width === dropped.width &&
    tuple.state === dropped.state &&
    tuple.check === dropped.check;
  const short = coverageOfReport(reportOf(without(head, one.row, one.project, same)));
  expect(short.problems).toEqual([]);
  expect(compareCoverage(base, short.records)).toEqual([
    `${named(one.row, one.project, dropped)}: not run`,
  ]);
});

test("a report's row whose last attempt did not pass is a problem, its record still read, and a record that is another project's or is no record is refused", () => {
  const [one] = headOf(base, "first");
  if (one === undefined) throw new Error("no record");
  const at = `"${one.title}" in ${one.project}`;
  const failed = coverageOfReport(reportOf([one], "failed"));
  expect(failed.problems).toEqual([`${at}: its last attempt failed`]);
  expect(failed.records).toEqual([one]);
  const elsewhere = reportOf([{ ...one, project: "stub-other" }]);
  const ran = elsewhere.suites[0]?.suites[0]?.specs[0]?.tests[0];
  if (ran === undefined) throw new Error("no test in the report");
  ran.projectName = one.project;
  expect(coverageOfReport(elsewhere).problems).toEqual([
    `${at}: it attached the record of "${one.title}" in stub-other`,
  ]);
  const broken = reportOf([{ ...one, tuples: [{ check: "one control row" } as CoverageTuple] }]);
  expect(coverageOfReport(broken).problems).toEqual([
    `${at}: ${rowOf(one.row, one.project)}: a tuple names its surface, size, state and check`,
  ]);
});

test("the inventory refuses a line it cannot read as the comparison reads it", () => {
  const title = "row\tk-bar\tstub\tk-bar: a title";
  const place = "k-bar\tstub\tInbox\t1440x900\tat rest";
  const drawn = `check\t${place}\tthe bar is drawn`;
  const refusals: readonly (readonly [string, string])[] = [
    [`${title}\n${drawn}\n${drawn}`, `inventory line 3: a second "${drawn}"`],
    [`${title}\ncheck\t${place}\tno such check`, 'no such check "no such check"'],
    [`${title}\ncheck\t${place}\tthe bar takes the wide layout`, "is an observation"],
    [
      `${title}\n${drawn}\tat rest\tthe bar takes the wide layout`,
      "no fork of the inventory observes it",
    ],
    [`fork\t${place}\tthe bar is drawn|one control row`, "a fork's ways are two observations"],
    [drawn, "k-bar in stub: the inventory names no title"],
    ["cheque\tk-bar", 'no such kind of line "cheque"'],
  ];
  for (const [text, refusal] of refusals) expect(() => parseInventory(text)).toThrow(refusal);
});
