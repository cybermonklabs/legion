import { expect, test } from "bun:test";
import { forecastThroughput, type ThroughputRecord } from "./throughput";

const hour = 3_600_000;
const day = 24 * hour;
const cut = 100 * day;

function receipt(
  key: string,
  inScope: boolean,
  filed: number,
  done: number | null
): ThroughputRecord {
  return {
    issue_key: key,
    in_scope: inScope ? 1 : 0,
    filed_ms: filed,
    project_observed_ms: null,
    completed_ms: done,
    states:
      done === null
        ? [[filed, "todo"]]
        : [
            [filed, "todo"],
            [done, "done"],
          ],
  };
}

test("forecasts a young tree in hours using its own completions, not project throughput", () => {
  const filed = cut - 4 * hour;
  const rows = Array.from({ length: 8 }, (_, i) => receipt(`open-${i}`, true, filed, null));
  for (let i = 0; i < 6; i++)
    rows.push(receipt(`done-${i}`, true, filed, cut - (i < 3 ? 1 : 2) * hour));
  const result = forecastThroughput(rows, cut);
  expect(result).toMatchObject({ basis: "tree", periodMs: hour, completions: 6, openCount: 8 });
  expect(result.rangeMs?.[0]).toBeGreaterThan(cut + 3 * hour);
  expect(result.rangeMs?.[1]).toBeGreaterThan(result.rangeMs?.[0] ?? cut);
});

test("falls back to 14 daily project periods and excludes completions outside the cut", () => {
  const rows = Array.from({ length: 6 }, (_, i) => receipt(`open-${i}`, true, cut - hour, null));
  for (let i = 0; i < 28; i++)
    rows.push(
      receipt(`project-${i}`, false, cut - 16 * day, cut - (Math.floor(i / 2) + 0.5) * day)
    );
  rows.push(
    receipt("later", false, cut - day, cut + day),
    receipt("earlier", false, cut - 20 * day, cut - 15 * day)
  );
  expect(forecastThroughput(rows, cut, cut - 14 * day)).toMatchObject({
    basis: "project",
    periodMs: day,
    completions: 28,
    openCount: 6,
    rangeMs: [cut + 3 * day, cut + 3 * day],
  });
  expect(forecastThroughput(rows, cut, cut - 5 * day)).toMatchObject({
    periods: 5,
    completions: 10,
    rangeMs: [cut + 3 * day, cut + 3 * day],
  });
});

test("withholds a forecast under five completions and shows the recorded open count", () => {
  const rows = [
    receipt("open", true, cut - 2 * day, null),
    ...Array.from({ length: 4 }, (_, i) => receipt(`done-${i}`, false, cut - 4 * day, cut - day)),
  ];
  const result = forecastThroughput(rows, cut, cut - 14 * day);
  expect(result.rangeMs).toBeNull();
  expect(result.completions).toBe(4);
  expect(result.chart.at(-1)).toEqual([cut, 0, 1]);
});

test("backtests without counting future issues or treating reopens as still done", () => {
  const opened = cut - 7 * day;
  const reopened = receipt("reopened", true, opened, cut - 4 * day);
  reopened.states.push([cut - hour, "todo"], [cut + day, "done"]);
  const rows = [
    reopened,
    receipt("closed", true, opened, cut - day),
    receipt("not-filed", true, cut + day, null),
  ];
  const result = forecastThroughput(rows, cut);
  expect(result.openCount).toBe(1);
  expect(result.chart.at(-1)).toEqual([cut, 1, 1]);
});

test("does not forecast an incomplete historical census", () => {
  const opened = cut - 7 * day;
  const missing = receipt("missing", true, opened, cut + day);
  missing.states.shift();
  const rows = [
    receipt("open", true, opened, null),
    missing,
    ...Array.from({ length: 6 }, (_, i) => receipt(`done-${i}`, false, opened, cut - day)),
  ];
  const result = forecastThroughput(rows, cut, cut - 14 * day);
  expect(result.unobservedCount).toBe(1);
  expect(result.rangeMs).toBeNull();
  expect(result.chart.at(-1)).toEqual([cut, null, null]);
});
