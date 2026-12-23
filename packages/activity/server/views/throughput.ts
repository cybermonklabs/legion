import { minimumSamples } from "./when-done-model";

const hour = 3_600_000;
const day = 24 * hour;
const projectDays = 14;
const trialCount = 10_000;
const chartIntervals = 36;

export interface ThroughputRecord {
  issue_key: string;
  in_scope: 0 | 1;
  filed_ms: number;
  completed_ms: number | null;
  project_observed_ms: number | null;
  states: [number, string][];
}

export interface ThroughputForecast {
  basis: "tree" | "project";
  periodMs: number;
  periods: number;
  completions: number;
  openCount: number;
  scopeCount: number;
  unobservedCount: number;
  rangeMs: [number, number] | null;
  chart: [atMs: number, done: number | null, open: number | null][];
}

export function issueState(status: string): "done" | "open" | "excluded" {
  if (status === "done") return "done";
  if (["canceled", "cancelled", "closed", ""].includes(status)) return "excluded";
  return "open";
}

function observations(
  rows: readonly ThroughputRecord[],
  end: number,
  period: number,
  periods: number
) {
  const bins = new Map<number, number>();
  const start = end - period * periods;
  let completions = 0;
  if (periods > 0) {
    for (const { completed_ms: value } of rows) {
      if (value == null) continue;
      const completed = Number(value);
      if (completed < start || completed > end) continue;
      const index = Math.min(periods - 1, Math.floor((completed - start) / period));
      bins.set(index, (bins.get(index) ?? 0) + 1);
      completions++;
    }
  }
  return { completions, positive: [...bins.values()] };
}

function sampleFinish(
  at: number,
  open: number,
  positive: number[],
  periods: number,
  periodMs: number
): [number, number] {
  const elapsed = new Float64Array(trialCount);
  const logQuiet = Math.log1p(-positive.length / periods);
  let seed = 0x5e0c8dd;
  function next() {
    seed ^= seed << 13;
    seed ^= seed >>> 17;
    seed ^= seed << 5;
    return (seed >>> 0) / 2 ** 32;
  }
  for (let i = 0; i < trialCount; i++) {
    let remaining = open;
    let count = 0;
    while (remaining > 0) {
      // A geometric draw skips quiet periods without dropping them from the bootstrap.
      count += 1 + Math.floor(Math.log1p(-next()) / logQuiet);
      remaining -= positive[Math.floor(next() * positive.length)] ?? 1;
    }
    elapsed[i] = at + count * periodMs;
  }
  elapsed.sort();
  return [
    elapsed[Math.ceil(trialCount * 0.5) - 1] ?? at,
    elapsed[Math.ceil(trialCount * 0.85) - 1] ?? at,
  ];
}

export function forecastThroughput(
  rows: readonly ThroughputRecord[],
  at: number,
  projectObservedAt: number | null = null
): ThroughputForecast {
  const scope = rows.filter((row) => row.in_scope === 1 && Number(row.filed_ms) <= at);
  const start = scope.reduce((earliest, row) => Math.min(earliest, Number(row.filed_ms)), at);
  const chart: ThroughputForecast["chart"] = [];
  let unobservedCount = 0;
  for (let i = 0; i <= chartIntervals; i++) {
    const time = Math.round(start + (at - start) * (i / chartIntervals));
    let done = 0;
    let open = 0;
    unobservedCount = 0;
    for (const row of scope) {
      if (Number(row.filed_ms) > time) continue;
      const recorded = row.states.findLast(([timestamp]) => Number(timestamp) <= time)?.[1];
      if (!recorded) {
        unobservedCount++;
        continue;
      }
      const state = issueState(recorded);
      if (state === "done") done++;
      if (state === "open") open++;
    }
    chart.push(unobservedCount ? [time, null, null] : [time, done, open]);
  }
  const openCount = chart.at(-1)?.[2] ?? 0;
  let basis: ThroughputForecast["basis"] = "tree";
  let periodMs = at - start < 2 * day ? hour : day;
  const treeObservedAt = scope.reduce(
    (earliest, row) => Math.min(earliest, Number(row.states[0]?.[0] ?? at)),
    at
  );
  let periods = Math.max(0, Math.floor((at - Math.max(start, treeObservedAt)) / periodMs));
  let history = observations(scope, at, periodMs, periods);
  if (history.completions < minimumSamples && projectObservedAt !== null) {
    basis = "project";
    periodMs = day;
    // Before the first lifecycle record, an empty period is missing data, not a quiet day.
    periods = Math.max(0, Math.min(projectDays, Math.floor((at - projectObservedAt) / day)));
    history = observations(rows, at, periodMs, periods);
  }
  return {
    basis,
    periodMs,
    periods,
    completions: history.completions,
    openCount,
    scopeCount: scope.length,
    unobservedCount,
    chart,
    rangeMs:
      unobservedCount === 0 && history.completions >= minimumSamples && openCount > 0
        ? sampleFinish(at, openCount, history.positive, periods, periodMs)
        : null,
  };
}
