import { expect, test } from "bun:test";

import { reportRowSeconds, resolveChange, summarize } from "./selection-replay";

const label = "//packages/dispatch:e2e_spec_example";
const target = "e2e_spec_example";

function bep(cachedLocally: boolean) {
  return JSON.stringify({ id: { testResult: { label } }, testResult: { cachedLocally } });
}

function report(results: readonly { status: string; duration?: number }[]) {
  return {
    config: { rootDir: "/workspace/packages/dispatch/e2e" },
    stats: {},
    suites: [
      {
        file: "example.e2e.ts",
        specs: [
          {
            file: "example.e2e.ts",
            title: "opens a document",
            tests: [{ projectName: "chromium", results }],
          },
        ],
      },
    ],
  };
}

function run(value: unknown) {
  return resolveChange({
    bazelExit: "0",
    bep: bep(false),
    jobExit: 0,
    reports: { [target]: value },
    selectExit: 0,
    selected: [label],
  });
}

for (const [name, value] of [
  ["no suites", { suites: [], stats: {} }],
  ["no attempts", report([])],
  ["skipped attempts only", report([{ status: "skipped", duration: 0 }])],
  ["an attempt without a duration", report([{ status: "passed" }])],
] as const) {
  test(`an executed target with ${name} has unknown row cost`, () => {
    expect(run(value)).toMatchObject({ kind: "unknown", cause: expect.stringContaining(label) });
    expect(reportRowSeconds(value)).toBeUndefined();
  });
}

test("a partial report has unknown cost unless its attemptless row was skipped", () => {
  const value = report([{ status: "passed", duration: 600 }]);
  const suite = value.suites[0];
  const secondRow = { ...suite.specs[0], title: "opens another document" };
  const mixed = (status?: string) => ({
    ...value,
    suites: [
      {
        ...suite,
        specs: [
          ...suite.specs,
          { ...secondRow, tests: [{ projectName: "chromium", status, results: [] }] },
        ],
      },
    ],
  });

  expect(reportRowSeconds(mixed())).toBeUndefined();
  expect(run(mixed())).toMatchObject({ kind: "unknown", cause: expect.stringContaining(label) });
  expect(reportRowSeconds(mixed("skipped"))).toBe(0.6);
  expect(run(mixed("skipped"))).toMatchObject({ kind: "resolved", executedSeconds: 0.6 });
});

test("readable non-skipped attempts supply row duration, including retry cost", () => {
  const value = report([
    { status: "failed", duration: 600 },
    { status: "passed", duration: 350 },
    { status: "skipped", duration: 800 },
  ]);
  expect(reportRowSeconds(value)).toBe(0.95);
  expect(run(value)).toMatchObject({ kind: "resolved", executedSeconds: 0.95 });
});

test("a measured zero-duration attempt resolves zero cost", () => {
  const value = report([{ status: "passed", duration: 0 }]);
  expect(reportRowSeconds(value)).toBe(0);
  expect(run(value)).toMatchObject({ executed: [label], kind: "resolved", executedSeconds: 0 });
});

test("an empty selection and a cache hit each resolve zero executed cost", () => {
  const result = { jobExit: 0, reports: {}, selectExit: 0 };
  expect(resolveChange({ ...result, selected: [] })).toMatchObject({
    kind: "resolved",
    executedSeconds: 0,
  });
  expect(
    resolveChange({ ...result, bazelExit: "0", bep: bep(true), selected: [label] })
  ).toMatchObject({
    kind: "resolved",
    executedSeconds: 0,
    reused: [label],
  });
});

test("a resolved zero-cost change has an executed share only against a positive fill", () => {
  const change = { set: "fixed", sha: "a".repeat(40), parents: [], number: undefined, subject: "" };
  const result = run(report([{ status: "passed", duration: 0 }]));
  const outcomes = [{ change, result, mode: "forward" as const }];
  expect(summarize(outcomes, { fixed: 1 }, 0)[0].executedShare).toBeUndefined();
  expect(
    summarize(outcomes, { fixed: 1 }, Number.POSITIVE_INFINITY)[0].executedShare
  ).toBeUndefined();
  expect(summarize(outcomes, { fixed: 1 }, 2)[0].executedShare).toBe(0);
});

test("a measured replay predicts a finite share of a positive fill", () => {
  const change = { set: "fixed", sha: "b".repeat(40), parents: [], number: undefined, subject: "" };
  const result = run(report([{ status: "passed", duration: 500 }]));
  const outcomes = [{ change, result, mode: "revert" as const }];
  expect(summarize(outcomes, { fixed: 1 }, 2)[0].executedShare).toBe(0.25);
});
