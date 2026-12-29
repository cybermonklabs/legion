import { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import type { SurfacePreparation } from "../../model";
import type { Params, StoreReader } from "../../sources/store";
import { inline, runOn, storeTest } from "../../sources/store-fixture.test-helper";
import { migrations, planRead, refresh, toolHoursSql } from "./storage";

const at = (iso: string) => Date.parse(iso);
const to = at("2026-12-27T12:15:00Z");
const week = { from: to - 192 * 3_600_000, to };
const kept = (observedAt: number, generation: string | null = "g1"): SurfacePreparation => ({
  generation,
  observedAt,
  completeFrom: null,
  failedAt: null,
  reason: null,
});

describe("where an Experiment refresh starts reading", () => {
  test("with no kept read, it reads yesterday and today, replacing every kept hour", () => {
    expect(planRead(week, null, true)).toEqual({ from: at("2026-12-26T00:00:00Z"), fresh: true });
  });

  test("after a kept read, it reads again from the start of the day before that read", () => {
    expect(planRead(week, kept(at("2026-12-27T12:00:00Z")), true)).toEqual({
      from: at("2026-12-26T00:00:00Z"),
      fresh: false,
    });
    expect(planRead(week, kept(at("2026-12-26T23:50:00Z")), true)).toEqual({
      from: at("2026-12-25T00:00:00Z"),
      fresh: false,
    });
  });

  test("a change of hosts reads from the newest days again", () => {
    expect(planRead(week, kept(at("2026-12-27T12:00:00Z")), false)).toEqual({
      from: at("2026-12-26T00:00:00Z"),
      fresh: true,
    });
  });

  test("after a gap of more than three days, it reads from the newest days again", () => {
    expect(planRead(week, kept(at("2026-12-24T12:00:00Z")), true)).toEqual({
      from: at("2026-12-26T00:00:00Z"),
      fresh: true,
    });
    expect(planRead(week, kept(at("2026-12-24T12:15:00Z")), true).fresh).toBe(false);
  });

  test("a surface whose refreshes only ever failed has no kept read", () => {
    expect(planRead(week, kept(at("2026-12-27T12:00:00Z"), null), true).fresh).toBe(true);
  });

  test("a window shorter than a day starts at its first hour", () => {
    const short = { from: at("2026-12-27T06:40:00Z"), to };
    expect(planRead(short, null, true)).toEqual({ from: at("2026-12-27T06:00:00Z"), fresh: true });
    expect(planRead(short, kept(at("2026-12-27T12:00:00Z")), true)).toEqual({
      from: at("2026-12-27T06:00:00Z"),
      fresh: false,
    });
  });
});

test("the literal fixture refuses an unsubstituted production relation before opening the store", async () => {
  await expect(runOn(toolHoursSql, {})).rejects.toThrow(
    "literal SQL fixture still names a production relation"
  );
});

storeTest("the literal fixture sends both integer bounds to the store", async () => {
  const rows = await runOn(
    "SELECT {from:Int64} AS lo, {to:Int64} AS hi FROM events.fixture",
    { "events.fixture": inline("n UInt8", ["(1)"]) },
    { from: 3_600_200, to: 3_600_550 }
  );
  expect(rows.map(({ lo, hi }) => [Number(lo), Number(hi)])).toEqual([[3_600_200, 3_600_550]]);
});

test("experiment refresh binds whole milliseconds when the window starts inside an hour", async () => {
  const captured: Params[] = [];
  const store: StoreReader = async function* (sql, params) {
    if (sql === toolHoursSql) captured.push(params);
    yield* [];
  };
  using db = new Database(":memory:");
  for (const migration of migrations) db.exec(migration.sql);
  db.exec(
    "CREATE TABLE experiment_memberships (host TEXT); INSERT INTO experiment_memberships VALUES ('h')"
  );
  for (const step of refresh(store)) {
    await step.prepare(
      { from: 3_600_200, to: 3_600_550, previous: null },
      new AbortController().signal,
      { db, last: null, budgetEndsAt: Number.POSITIVE_INFINITY }
    );
  }
  const bounds = captured.map(({ from, to }) => [from, to]);
  expect(bounds).toEqual([[3_600_000, 3_600_550]]);
  expect(bounds.every(([from, to]) => Number.isInteger(from) && Number.isInteger(to))).toBe(true);
});

const dayRows =
  "host String, session_id String, class String, started UInt8, started_at DateTime64(3, 'UTC'), day Date, seconds Float64";
const hourRows = inline(dayRows, [
  "('h', 's', 'a', 1, '1970-01-01 01:00:00.100', '1970-01-01', 0.600)",
  "('h', 's', 'b', 1, '1970-01-01 01:00:00.200', '1970-01-01', 0.100)",
  "('h', 's', 'c', 1, '1970-01-01 01:00:00.550', '1970-01-01', 0.050)",
  "('h', 's', 'd', 1, '1970-01-01 01:00:00.050', '1970-01-01', 0.150)",
]);

async function toolHours(from: number, to: number, rows: string) {
  const hours = await runOn(toolHoursSql, { "events.tool_call_days_scoped": rows }, { from, to });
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
    "('h', 's', 'a', 1, '1970-01-01 23:59:59.900', '1970-01-01', 0.100)",
    "('h', 's', 'a', 0, '1970-01-01 23:59:59.900', '1970-01-02', 0.400)",
  ]);
  expect(await toolHours(86_399_850, 86_400_250, rows)).toEqual([
    { host: "h", sessionId: "s", kind: "a", hour: 82_800_000, ms: 100, calls: 1 },
    { host: "h", sessionId: "s", kind: "a", hour: 86_400_000, ms: 250, calls: 0 },
  ]);
});
