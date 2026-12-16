/** What `e2e/acceptance/timing-record-check.ts`, the run terms' check of the timing Jobs' records,
 *  passes. The stored records of `fixtures/timing-records` are a good record, one whose pod's CPU
 *  request was 2.75 CPU (2750m), two whose Jobs held one node in overlapping windows, and one whose
 *  pod carried no timing label: only the good one passes. The rows beside them hold the commit
 *  each side builds, a node a Job used again after the other Job ended, two records of one run,
 *  and a run that never ended or started too early. */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import {
  checkRecords,
  type Placement,
  type RunTerms,
  type StoredRecord,
} from "../acceptance/timing-record-check";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { dispatchPackage, printed, said } from "./production-look-fixture";

const fixtures = join(import.meta.dir, "fixtures/timing-records");
const head = "0123456789abcdef0123456789abcdef01234567";
const base = "89abcdef0123456789abcdef0123456789abcdef";
const control = "fedcba9876543210fedcba9876543210fedcba98";
const terms: RunTerms = { label: "linux-3826-onepass", head, base, controls: [control] };
const storedNames = [
  "good.json",
  "cpu-2750.json",
  "shared-node.json",
  "shared-node-other.json",
  "no-label.json",
];

const stored = (name: string): StoredRecord => ({
  name,
  record: JSON.parse(readFileSync(join(fixtures, name), "utf8")),
});

/** `good.json` as the record `name`, its placement changed by `change`. */
function variant(name: string, change: Partial<Placement>): StoredRecord {
  const good: { placement: Placement } = JSON.parse(
    readFileSync(join(fixtures, "good.json"), "utf8")
  );
  return { name, record: { ...good, placement: { ...good.placement, ...change } } };
}

const problemsOf = (records: readonly StoredRecord[], held: RunTerms = terms) =>
  Object.fromEntries(checkRecords(records, held).map(({ name, problems }) => [name, problems]));

test("of the stored records only the good one passes, and each other names its fault", () => {
  expect(problemsOf(storedNames.map(stored))).toEqual({
    "good.json": [],
    "cpu-2750.json": ["its CPU request was 2750m (2.75 CPU), not 6000m"],
    "shared-node.json": [
      "node node-c also ran shared-node-other.json (Job legion-rt-other) in an overlapping window",
    ],
    "shared-node-other.json": [
      "node node-c also ran shared-node.json (Job legion-rt-shared) in an overlapping window",
    ],
    "no-label.json": ["its pod carried no theorem.dev/timing-set label"],
  });
});

test(
  "the command line passes the good record alone, exits 1, and refuses terms it cannot hold a record to",
  async () => {
    const files = storedNames.map((name) => join(fixtures, name));
    const check = (args: readonly string[]) =>
      runBounded({
        argv: [process.execPath, "e2e/acceptance/timing-record-check.ts", ...args],
        bound: "short",
        cwd: dispatchPackage,
        env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
        from: import.meta.url,
      }).then(printed);
    const checked = await check(["--label", terms.label, "--head", head, "--base", base, ...files]);
    expect(
      { code: checked.code, lines: checked.lines.map((line) => line.split(":")[0]) },
      said(checked)
    ).toEqual({
      code: 1,
      lines: [
        `pass ${files[0]}`,
        `fail ${files[1]}`,
        `fail ${files[2]}`,
        `fail ${files[3]}`,
        `fail ${files[4]}`,
      ],
    });
    for (const args of [
      ["--head", head, files[0] ?? ""],
      ["--label", terms.label, "--head", head.slice(0, 12), files[0] ?? ""],
      ["--label", terms.label, "--head", head],
    ]) {
      const refused = await check(args);
      expect(
        { code: refused.code, usage: refused.stderr.startsWith("usage:") },
        said(refused)
      ).toEqual({ code: 2, usage: true });
    }
  },
  rowLimit("short", "short", "short", "short")
);

test("a node that one timing Job used after another Job had left it is not shared", () => {
  const later = variant("later.json", {
    job: "legion-rt-later",
    runId: "20261216T060000Z-0123456789ab-0006",
    startedAt: "2026-12-16T05:40:58Z",
    endedAt: "2026-12-16T06:20:00Z",
  });
  expect(problemsOf([stored("good.json"), later])).toEqual({ "good.json": [], "later.json": [] });
});

test("each side holds the commit it builds: the head or a posted control, or the frozen base", () => {
  const records = [
    variant("base-built-head.json", { runId: "r-1", node: "node-1", side: "base" }),
    variant("candidate-built-base.json", { runId: "r-2", node: "node-2", builtCommit: base }),
    variant("control.json", { runId: "r-3", node: "node-3", builtCommit: control }),
    variant("base.json", { runId: "r-4", node: "node-4", side: "base", builtCommit: base }),
  ];
  expect(problemsOf(records)).toEqual({
    "base-built-head.json": [`a base Job built ${head}, not the frozen base ${base}`],
    "candidate-built-base.json": [
      `a candidate Job built ${base}, which is neither the head ${head} nor a posted control`,
    ],
    "control.json": [],
    "base.json": [],
  });
  expect(problemsOf(records.slice(3), { ...terms, base: undefined })).toEqual({
    "base.json": ["a base Job ran, and no frozen base was posted"],
  });
});

test("two records of one run hold one placement, and their one node is not shared", () => {
  const placement = variant("placement.json", {});
  expect(problemsOf([stored("good.json"), placement])).toEqual({
    "good.json": [],
    "placement.json": [],
  });
  const other = variant("placement.json", { endedAt: "2026-12-16T05:45:00Z" });
  expect(problemsOf([stored("good.json"), other])).toEqual({
    "good.json": ["placement.json holds another placement of the same run"],
    "placement.json": ["good.json holds another placement of the same run"],
  });
});

test("a run that never ended, or that started before the posted moment, fails", () => {
  expect(problemsOf([variant("unended.json", { endedAt: null })])).toEqual({
    "unended.json": ["its run never ended"],
  });
  expect(problemsOf([stored("good.json")], { ...terms, after: "2026-12-16T05:10:00Z" })).toEqual({
    "good.json": ["it started at 2026-12-16T05:02:31Z, not after 2026-12-16T05:10:00Z"],
  });
});
