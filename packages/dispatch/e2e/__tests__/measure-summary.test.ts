import { expect, test } from "bun:test";

import type { MeasureRecord } from "../measure-reporter";
import { type PartSummary, type Summary, summarise } from "../tools/measure-summary";

let nextLine = 0;

function row(record: Partial<MeasureRecord> & { workerIndex: number }): MeasureRecord {
  nextLine += 1;
  return {
    project: "chromium",
    file: "e2e/smoke.e2e.ts",
    line: nextLine,
    title: `row ${nextLine}`,
    resetSqlMs: 0,
    resetFakesMs: 0,
    signInMs: 0,
    firstPageLoadMs: 0,
    ...record,
  };
}

function partRow(summary: Summary, part: string): PartSummary | undefined {
  return summary.parts.find((candidate) => candidate.part === part);
}

test("a part a row never runs is left out of that part's median, not counted as a zero", () => {
  const summary = summarise([
    row({ workerIndex: 0, firstPageLoadMs: 100, signInMs: 10 }),
    row({ workerIndex: 0, firstPageLoadMs: 200, signInMs: 20 }),
    row({ workerIndex: 0, firstPageLoadMs: 0, signInMs: 30 }),
    row({ workerIndex: 0, firstPageLoadMs: 300, signInMs: 40 }),
  ]);
  expect(partRow(summary, "first-page-load")).toEqual({
    part: "first-page-load",
    medianMs: 200,
    rows: 3,
  });
  expect(partRow(summary, "sign-in")).toEqual({ part: "sign-in", medianMs: 25, rows: 4 });
  expect(partRow(summary, "reset-fakes")).toEqual({ part: "reset-fakes", medianMs: 0, rows: 0 });
});

test("a part one row of a worker pays is divided evenly over all of that worker's rows", () => {
  const records = [
    row({ workerIndex: 0, resetSqlMs: 1000 }),
    ...Array.from({ length: 19 }, () => row({ workerIndex: 0 })),
    row({ workerIndex: 1, resetSqlMs: 2000 }),
    ...Array.from({ length: 19 }, () => row({ workerIndex: 1 })),
  ];
  expect(partRow(summarise(records), "reset-sql")).toEqual({
    part: "reset-sql",
    medianMs: 75,
    rows: 40,
  });
});

test("a part at the worker-scoped threshold counts only the rows that pay it", () => {
  const records = [
    row({ workerIndex: 0, signInMs: 300 }),
    row({ workerIndex: 0, signInMs: 500 }),
    ...Array.from({ length: 18 }, () => row({ workerIndex: 0 })),
  ];
  expect(partRow(summarise(records), "sign-in")).toEqual({
    part: "sign-in",
    medianMs: 400,
    rows: 2,
  });
});

test("the sum row is the median of each row's own parts, not the sum of the medians", () => {
  const summary = summarise([
    row({ workerIndex: 0, resetSqlMs: 100, resetFakesMs: 10, signInMs: 50, firstPageLoadMs: 300 }),
    row({ workerIndex: 0, resetSqlMs: 200, resetFakesMs: 20, signInMs: 0, firstPageLoadMs: 100 }),
    row({ workerIndex: 0, resetSqlMs: 300, resetFakesMs: 30, signInMs: 150, firstPageLoadMs: 200 }),
  ]);
  const medians = summary.parts.map((part) => part.medianMs);
  expect(medians).toEqual([200, 20, 100, 200]);
  expect(summary.sum).toEqual({ part: "sum", medianMs: 460, rows: 3 });
});

test("a worker's shared part lands in every one of its rows' own sums", () => {
  const records = [
    row({ workerIndex: 0, resetSqlMs: 400, signInMs: 10 }),
    ...Array.from({ length: 19 }, () => row({ workerIndex: 0, signInMs: 10 })),
  ];
  const summary = summarise(records);
  expect(partRow(summary, "reset-sql")).toEqual({ part: "reset-sql", medianMs: 20, rows: 20 });
  expect(summary.sum).toEqual({ part: "sum", medianMs: 30, rows: 20 });
});
