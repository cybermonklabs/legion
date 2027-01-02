import { expect } from "bun:test";
import { inline, runOn, storeTest } from "../../sources/store-fixture.test-helper";
import { toolHoursSql } from "./storage";

storeTest("the literal fixture sends both integer bounds to the store", async () => {
  const rows = await runOn(
    "SELECT {from:Int64} AS lo, {to:Int64} AS hi FROM events.fixture",
    { "events.fixture": inline("n UInt8", ["(1)"]) },
    { from: 3_600_200, to: 3_600_550 }
  );
  expect(rows.map(({ lo, hi }) => [Number(lo), Number(hi)])).toEqual([[3_600_200, 3_600_550]]);
});

const dayRows =
  "host String, session_id String, class String, started UInt8, started_at DateTime64(3, 'UTC'), ended_at DateTime64(3, 'UTC'), day Date";
const hourRows = inline(dayRows, [
  "('h', 's', 'a', 1, '1970-01-01 01:00:00.100', '1970-01-01 01:00:00.700', '1970-01-01')",
  "('h', 's', 'b', 1, '1970-01-01 01:00:00.200', '1970-01-01 01:00:00.300', '1970-01-01')",
  "('h', 's', 'c', 1, '1970-01-01 01:00:00.550', '1970-01-01 01:00:00.600', '1970-01-01')",
  "('h', 's', 'd', 1, '1970-01-01 01:00:00.050', '1970-01-01 01:00:00.200', '1970-01-01')",
]);

async function toolHours(from: number, to: number, rows: string) {
  const hours = await runOn(
    toolHoursSql,
    { "events.tool_call_days_at_cut_v1": rows },
    { from, to }
  );
  return hours
    .map(({ host, sessionId, class: kind, hour, ms, calls }) => ({
      host,
      sessionId,
      kind,
      hour: Number(hour),
      ms: Number(ms),
      calls: Number(calls),
    }))
    .sort((a, b) => a.hour - b.hour || String(a.kind).localeCompare(String(b.kind)));
}

storeTest("experiment tool hours clip both edges and exclude boundary-only calls", async () => {
  expect(await toolHours(3_600_200, 3_600_550, hourRows)).toEqual([
    { host: "h", sessionId: "s", kind: "a", hour: 3_600_000, ms: 350, calls: 0 },
    { host: "h", sessionId: "s", kind: "b", hour: 3_600_000, ms: 100, calls: 1 },
  ]);
});

storeTest("experiment tool hours retain the measured totals for aligned windows", async () => {
  expect(await toolHours(3_600_000, 7_200_000, hourRows)).toEqual([
    { host: "h", sessionId: "s", kind: "a", hour: 3_600_000, ms: 600, calls: 1 },
    { host: "h", sessionId: "s", kind: "b", hour: 3_600_000, ms: 100, calls: 1 },
    { host: "h", sessionId: "s", kind: "c", hour: 3_600_000, ms: 50, calls: 1 },
    { host: "h", sessionId: "s", kind: "d", hour: 3_600_000, ms: 150, calls: 1 },
  ]);
});

storeTest("experiment tool hours count a call that crosses midnight once", async () => {
  const rows = inline(dayRows, [
    "('h', 's', 'a', 1, '1970-01-01 23:59:59.900', '1970-01-02 00:00:00.000', '1970-01-01')",
    "('h', 's', 'a', 0, '1970-01-02 00:00:00.000', '1970-01-02 00:00:00.400', '1970-01-02')",
  ]);
  expect(await toolHours(86_399_850, 86_400_250, rows)).toEqual([
    { host: "h", sessionId: "s", kind: "a", hour: 82_800_000, ms: 100, calls: 1 },
    { host: "h", sessionId: "s", kind: "a", hour: 86_400_000, ms: 250, calls: 0 },
  ]);
});

storeTest(
  "experiment tool hours count a call over an hour boundary in its first hour only",
  async () => {
    const rows = inline(dayRows, [
      "('h', 's', 'a', 1, '1970-01-01 00:59:59.900', '1970-01-01 01:00:00.400', '1970-01-01')",
    ]);
    expect(await toolHours(0, 7_200_000, rows)).toEqual([
      { host: "h", sessionId: "s", kind: "a", hour: 0, ms: 100, calls: 1 },
      { host: "h", sessionId: "s", kind: "a", hour: 3_600_000, ms: 400, calls: 0 },
    ]);
  }
);
