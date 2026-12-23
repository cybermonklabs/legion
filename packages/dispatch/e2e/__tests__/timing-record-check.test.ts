/** What `e2e/acceptance/timing-record-check.ts`, the run terms' check of the records of the
 *  issue's Jobs, passes. The stored records of `fixtures/timing-records` are a good record, one
 *  whose pod's CPU request was 2.75 CPU (2750m), two whose Jobs held one node in overlapping
 *  windows, one whose pod carried no timing label, one whose pod carried another issue's, and an
 *  untimed record: only the good one passes, and the untimed one is never of record. The rows
 *  beside them hold the commit each side builds, the machine type, processor model and CPU
 *  calibrations of a timed record, the node of a neighbour that carried no label, another label
 *  value, no end at all or only the manager's end, a node a Job used again after the other Job
 *  ended, two records of one run, the posted start, and untimed records beside timed ones. */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import {
  checkRecords,
  type Placement,
  type RunTerms,
  type StoredRecord,
  TIMING_INSTANCE_TYPE,
} from "../acceptance/timing-record-check";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { dispatchPackage, printed, said } from "./production-look-fixture";

const fixtures = join(import.meta.dir, "fixtures/timing-records");
const head = "0123456789abcdef0123456789abcdef01234567";
const base = "89abcdef0123456789abcdef0123456789abcdef";
const control = "fedcba9876543210fedcba9876543210fedcba98";
const terms: RunTerms = { head, base, controls: [control] };
const storedNames = [
  "good.json",
  "cpu-2750.json",
  "shared-node.json",
  "shared-node-other.json",
  "no-label.json",
  "other-label.json",
  "untimed.json",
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

test("of the stored records only the good one passes, each other names its fault, and the untimed one is never of record", () => {
  const verdicts = checkRecords(storedNames.map(stored), terms);
  expect(Object.fromEntries(verdicts.map(({ name, problems }) => [name, problems]))).toEqual({
    "good.json": [],
    "cpu-2750.json": ["its CPU request was 2750m (2.75 CPU), not 6000m"],
    "shared-node.json": [
      "node node-c also ran shared-node-other.json (Job legion-rt-other) in an overlapping window",
    ],
    "shared-node-other.json": [
      "node node-c also ran shared-node.json (Job legion-rt-shared) in an overlapping window",
    ],
    "no-label.json": ["its pod carried no theorem.dev/timing-set label"],
    "other-label.json": [
      "its pod carried theorem.dev/timing-set=linux-9999-other, not linux-3826-onepass",
    ],
    "untimed.json": [],
  });
  expect(verdicts.filter(({ timed }) => timed === false).map(({ name }) => name)).toEqual([
    "untimed.json",
  ]);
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
    const checked = await check(["--head", head, "--base", base, ...files]);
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
        `fail ${files[5]}`,
        `untimed ${files[6]}`,
      ],
    });
    const bounded = await check(["--head", head, "--calibration-bound", "50,75", files[0] ?? ""]);
    expect(bounded.code, said(bounded)).toBe(0);
    const outside = await check(["--head", head, "--calibration-bound", "70,90", files[0] ?? ""]);
    expect(
      { code: outside.code, outside: outside.lines[0]?.includes("outside the posted bound") },
      said(outside)
    ).toEqual({ code: 1, outside: true });
    for (const [args, says] of [
      [["--head", head.slice(0, 12), files[0] ?? ""], "usage:"],
      [["--head", head], "usage:"],
      [["--head", head, "--after", "2026-12-15T19:42:41Z", files[0] ?? ""], "usage:"],
      [["--head", head, "--calibration-bound", "75,50", files[0] ?? ""], "usage:"],
      [["--head", head, "--calibration-bound", "fast", files[0] ?? ""], "usage:"],
      [
        ["--label", "linux-3826-typo", "--head", head, files[0] ?? ""],
        "every Job of the issue carries the committed label value of timing-label, linux-3826-onepass",
      ],
    ] as const) {
      const refused = await check(args);
      expect({ code: refused.code, says: refused.stderr.startsWith(says) }, said(refused)).toEqual({
        code: 2,
        says: true,
      });
    }
  },
  rowLimit("short", "short", "short", "short", "short", "short", "short", "short", "short")
);

test(
  "the command line fails records none of which is timed, since an untimed record is never of record",
  async () => {
    const untimed = join(fixtures, "untimed.json");
    const checked = await runBounded({
      argv: [
        process.execPath,
        "e2e/acceptance/timing-record-check.ts",
        "--head",
        head,
        "--base",
        base,
        untimed,
      ],
      bound: "short",
      cwd: dispatchPackage,
      env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
      from: import.meta.url,
    }).then(printed);
    expect({ code: checked.code, lines: checked.lines }, said(checked)).toEqual({
      code: 1,
      lines: [`untimed ${untimed}: never of record`, "fail: no record is timed"],
    });
  },
  rowLimit("short")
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

test("a timed record holds the pinned machine type and one processor model with every other timed record; an untimed one takes neither rule", () => {
  const records = [
    stored("good.json"),
    variant("n4d.json", { runId: "r-1", node: "node-1", instanceType: "n4d-standard-48" }),
    variant("no-type.json", { runId: "r-2", node: "node-2", instanceType: null }),
    variant("no-model.json", { runId: "r-3", node: "node-3", cpuModel: null }),
  ];
  expect(problemsOf(records)).toEqual({
    "good.json": [],
    "n4d.json": [`it ran on n4d-standard-48, not ${TIMING_INSTANCE_TYPE}`],
    "no-type.json": [
      `it names no machine type, so its Job was not pinned to ${TIMING_INSTANCE_TYPE}`,
    ],
    "no-model.json": ["it names no CPU model"],
  });
  const intel = variant("intel.json", {
    runId: "r-4",
    node: "node-4",
    cpuModel: "INTEL(R) XEON(R) PLATINUM 8581C CPU @ 2.10GHz",
  });
  expect(problemsOf([stored("good.json"), intel])).toEqual({
    "good.json": [
      "its CPU model AMD EPYC 9B45 is not INTEL(R) XEON(R) PLATINUM 8581C CPU @ 2.10GHz, which intel.json (Job legion-rt-good) ran on",
    ],
    "intel.json": [
      "its CPU model INTEL(R) XEON(R) PLATINUM 8581C CPU @ 2.10GHz is not AMD EPYC 9B45, which good.json (Job legion-rt-good) ran on",
    ],
  });
  const untimedIntel = {
    ...intel,
    name: "untimed-intel.json",
    record: {
      placement: {
        ...(intel.record as { placement: Placement }).placement,
        timed: false,
        instanceType: null,
        cpuRequestMillis: 2000,
      },
    },
  };
  expect(problemsOf([stored("good.json"), untimedIntel])).toEqual({
    "good.json": [],
    "untimed-intel.json": [],
  });
});

test("a timed record holds both CPU calibrations, each inside the posted bound where one is posted, and an untimed record takes no calibration rule", () => {
  const bound: RunTerms = { ...terms, calibration: { high: 75, low: 50 } };
  const unit = (ms: number) => ({ check: 105824335, ms, runs: [ms, ms, ms, ms, ms] });
  const outside = (words: string, ms: number) =>
    `its CPU calibration ${words} took ${ms} ms, outside the posted bound of 50 to 75 ms: the run is never judged, and its Job is launched once more at the same head and terms`;
  const records = [
    stored("good.json"),
    variant("no-before.json", {
      calibration: { after: unit(62), before: null },
      node: "node-1",
      runId: "r-1",
    }),
    variant("slow-after.json", {
      calibration: { after: unit(76), before: unit(61) },
      node: "node-2",
      runId: "r-2",
    }),
    variant("fast-before.json", {
      calibration: { after: unit(62), before: unit(49.9) },
      node: "node-3",
      runId: "r-3",
    }),
  ];
  expect(problemsOf(records, bound)).toEqual({
    "fast-before.json": [outside("before its browser started", 49.9)],
    "good.json": [],
    "no-before.json": ["it names no CPU calibration before its browser started"],
    "slow-after.json": [outside("after its last press", 76)],
  });
  expect(problemsOf(records.slice(2))).toEqual({ "fast-before.json": [], "slow-after.json": [] });
  expect(problemsOf([stored("good.json"), stored("untimed.json")], bound)).toEqual({
    "good.json": [],
    "untimed.json": [],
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

test("a record that started before 2026-12-16T04:14:04Z fails without a posted moment", () => {
  const early = variant("early.json", {
    startedAt: "2026-12-15T19:42:41Z",
    endedAt: "2026-12-15T20:21:00Z",
  });
  expect(problemsOf([early], { ...terms, after: undefined })).toEqual({
    "early.json": ["it started at 2026-12-15T19:42:41Z, not after 2026-12-16T04:14:04Z"],
  });
});

test("a neighbour whose pod carried no label shares the good record's node, and both fail", () => {
  const unlabelled = variant("unlabelled.json", {
    job: "legion-rt-unlabelled",
    runId: "r-unlabelled",
    label: { key: "theorem.dev/timing-set", value: "" },
    startedAt: "2026-12-16T05:20:00Z",
    endedAt: "2026-12-16T05:50:00Z",
  });
  expect(problemsOf([stored("good.json"), unlabelled])).toEqual({
    "good.json": [
      "node node-a also ran unlabelled.json (Job legion-rt-unlabelled) in an overlapping window",
    ],
    "unlabelled.json": [
      "its pod carried no theorem.dev/timing-set label",
      "node node-a also ran good.json (Job legion-rt-good) in an overlapping window",
    ],
  });
});

test("a neighbour the manager never showed, with no end at all, holds its node from its start on, and both fail", () => {
  const unended = variant("unended.json", {
    job: "legion-rt-unended",
    runId: "r-unended",
    startedAt: "2026-12-16T04:30:00Z",
    endedAt: null,
  });
  expect(problemsOf([stored("good.json"), unended])).toEqual({
    "good.json": [
      "node node-a also ran unended.json (Job legion-rt-unended) in an overlapping window",
    ],
    "unended.json": [
      "its run never ended",
      "node node-a also ran good.json (Job legion-rt-good) in an overlapping window",
    ],
  });
});

test("a neighbour whose command never ended holds its node until the manager's end: it fails, and so does a Job on its node before that end", () => {
  const killed = (end: string) =>
    variant("killed.json", {
      job: "legion-rt-killed",
      runId: "r-killed",
      startedAt: "2026-12-16T04:30:00Z",
      endedAt: end,
      endedFrom: "manager.Failed.lastTransitionTime",
    });
  const neverEnded = (end: string) =>
    `its command never ended: its window ends at ${end}, the manager.Failed.lastTransitionTime`;
  expect(problemsOf([stored("good.json"), killed("2026-12-16T05:20:00Z")])).toEqual({
    "good.json": [
      "node node-a also ran killed.json (Job legion-rt-killed) in an overlapping window",
    ],
    "killed.json": [
      neverEnded("2026-12-16T05:20:00Z"),
      "node node-a also ran good.json (Job legion-rt-good) in an overlapping window",
    ],
  });
  expect(problemsOf([stored("good.json"), killed("2026-12-16T04:50:00Z")])).toEqual({
    "good.json": [],
    "killed.json": [neverEnded("2026-12-16T04:50:00Z")],
  });
});

test("a record whose pod carried another label value shares a timed record's node, and both fail", () => {
  const typo = variant("typo.json", {
    job: "legion-rt-typo",
    runId: "r-typo",
    label: { key: "theorem.dev/timing-set", value: "linux-3826-onepas" },
    cpuRequestMillis: 2000,
    timed: false,
    startedAt: "2026-12-16T05:20:00Z",
    endedAt: "2026-12-16T05:50:00Z",
  });
  expect(problemsOf([stored("good.json"), typo])).toEqual({
    "good.json": ["node node-a also ran typo.json (Job legion-rt-typo) in an overlapping window"],
    "typo.json": [
      "its pod carried theorem.dev/timing-set=linux-3826-onepas, not linux-3826-onepass",
      "node node-a also ran good.json (Job legion-rt-good) in an overlapping window",
    ],
  });
});

test("an untimed Job takes no CPU rule, may share a node with another untimed Job, and none with a timed one", () => {
  const untimed = (name: string, change: Partial<Placement> = {}) =>
    variant(name, {
      job: `legion-rt-${name}`,
      runId: `r-${name}`,
      cpuRequestMillis: 2000,
      timed: false,
      ...change,
    });
  expect(problemsOf([untimed("go-test"), untimed("functional")])).toEqual({
    "go-test": [],
    functional: [],
  });
  expect(problemsOf([stored("good.json"), untimed("smoke")])).toEqual({
    "good.json": ["node node-a also ran smoke (Job legion-rt-smoke) in an overlapping window"],
    smoke: ["node node-a also ran good.json (Job legion-rt-good) in an overlapping window"],
  });
  const unsaid: { placement: Record<string, unknown> } = JSON.parse(
    readFileSync(join(fixtures, "good.json"), "utf8")
  );
  delete unsaid.placement.timed;
  expect(problemsOf([{ name: "unsaid.json", record: unsaid }])).toEqual({
    "unsaid.json": ["it does not say whether its Job was timed"],
  });
});
