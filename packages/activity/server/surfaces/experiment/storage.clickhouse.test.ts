import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { routeRunner } from "../../http";
import { type Model, surfaceStepBudgetMs } from "../../model";
import { prepareSurfaces, writeSurfaces } from "../../model/surface-steps";
import { createReader, type StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import type { Experiment } from "./contract";
import { routes } from "./index";
import {
  at,
  experimentModel,
  fixtureProject,
  measured,
  mergesRead,
  proofMerged,
  workHour,
} from "./read.fixture";
import { withSettings } from "./settings.fixture";
import { refresh, toolHoursSql } from "./storage";

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
const database = `activity_calls_${crypto.randomUUID().replaceAll("-", "")}`;
const local = (sql: string) =>
  sql
    .replace(/\bevents\.tool_call_days_scoped\b/g, `${database}.tool_days`)
    .replace(/\bFROM usage\b/g, `FROM ${database}.usage`)
    .replace(/\btranscripts\.load_starts\b/g, `${database}.load_starts`)
    .replace(/\btranscripts\.loads\b/g, `${database}.loads`);
const reader = createReader({ TRANSCRIPT_STORE_URL: clickhouse ?? "http://127.0.0.1:1/" });
const store: StoreReader = (sql, params, decode, signal, seconds, id) =>
  reader(local(sql), params, decode, signal, seconds, id);

async function statement(sql: string) {
  const result = await fetch(clickhouse ?? "", {
    method: "POST",
    body: sql,
    signal: AbortSignal.timeout(15_000),
  });
  if (!result.ok) throw new Error(await result.text());
}

const window = { from: "2026-12-26T19:09:00.123Z", to: "2026-12-27T01:09:00.456Z" };
const span = { from: at("2026-12-26T18:00:00Z"), to: at("2026-12-27T02:00:00Z") };

async function publish(model: Model) {
  const steps = await prepareSurfaces(
    model.db,
    refresh(store),
    { ...span, previous: null, observedAt: span.to },
    AbortSignal.timeout(15_000),
    surfaceStepBudgetMs
  );
  model.db.transaction(() => writeSurfaces(model.db, steps, "g", span.to, surfaceStepBudgetMs))();
}

async function item(model: Model, bounds: { from: string; to: string }): Promise<Experiment> {
  const runner = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: fixtureProject }, () =>
    routeRunner(routes({ model } as unknown as SurfaceDependencies))
  );
  const params = new URLSearchParams({ experiment: "linux-exp-a", ...bounds });
  const reply = await runner.run(
    new Request(`http://activity.test/api/experiment?${params}`),
    "tester",
    AbortSignal.timeout(5_000)
  );
  expect(reply.status).toBe(200);
  return JSON.parse(reply.body);
}

describe.skipIf(!clickhouse)("Experiment exact call windows on ClickHouse", () => {
  let created = false;
  beforeAll(async () => {
    await statement(`CREATE DATABASE ${database}`);
    created = true;
    await statement(`CREATE TABLE ${database}.facts (
      host String, session_id String, class String, started UInt8,
      started_at DateTime64(3, 'UTC'), ended_at DateTime64(3, 'UTC'),
      day Date MATERIALIZED toDate(started_at),
      seconds Float64 MATERIALIZED dateDiff('millisecond', started_at, ended_at) / 1000
    ) ENGINE = Memory`);
    await statement(`CREATE VIEW ${database}.tool_days AS
      SELECT host, session_id, class, started, started_at, ended_at, day, seconds FROM ${database}.facts
      WHERE day BETWEEN toDate(parseDateTime64BestEffort({since:String}, 3, 'UTC'))
                    AND toDate(parseDateTime64BestEffort({until:String}, 3, 'UTC'))
        AND host IN {hosts:Array(String)}
        AND (empty({days:Array(Date)}) OR day IN {days:Array(Date)})
        AND (NOT {starts_only:Bool} OR started = 1)`);
    await statement(`CREATE TABLE ${database}.usage (
      host String, session_id String, ts DateTime64(3, 'UTC'), cost_usd Nullable(Float64)
    ) ENGINE = Memory`);
    for (const table of ["load_starts", "loads"])
      await statement(
        `CREATE TABLE ${database}.${table} (host String, batch UInt64) ENGINE = Memory`
      );
    await statement(`INSERT INTO ${database}.usage VALUES
      ('box-1', 'measured', '2026-12-26 19:05:00.000', 37),
      ('box-1', 'measured', '2026-12-26 19:09:00.123', 2),
      ('box-1', 'measured', '2026-12-26 19:15:00.000', 3),
      ('box-1', 'measured', '2026-12-26 20:01:00.000', 5),
      ('box-1', 'measured', '2026-12-27 01:05:00.000', 7),
      ('box-1', 'measured', '2026-12-27 01:09:00.456', NULL),
      ('box-1', 'outside', '2026-12-26 19:05:00.000', 41),
      ('box-1', 'outside', '2026-12-26 19:15:00.000', 11)`);
    await statement(`INSERT INTO ${database}.facts VALUES
      ('box-1', 'measured', 'straddles', 1, '2026-12-26 19:09:00.122', '2026-12-26 19:09:00.126'),
      ('box-1', 'measured', 'ends at start', 1, '2026-12-26 19:09:00.121', '2026-12-26 19:09:00.123'),
      ('box-1', 'measured', 'starts inside', 1, '2026-12-26 19:09:00.124', '2026-12-26 19:09:00.125'),
      ('box-1', 'measured', 'midnight', 1, '2026-12-26 23:59:59.999', '2026-12-27 00:00:00.000'),
      ('box-1', 'measured', 'midnight', 0, '2026-12-27 00:00:00.000', '2026-12-27 00:00:00.004'),
      ('box-1', 'measured', 'upper edge', 1, '2026-12-27 01:09:00.450', '2026-12-27 01:09:00.460'),
      ('box-1', 'measured', 'starts at end', 1, '2026-12-27 01:09:00.456', '2026-12-27 01:09:00.458')`);
  }, 30_000);
  afterAll(async () => {
    if (created) await statement(`DROP DATABASE ${database}`);
  }, 20_000);

  test("an open load on a selected host withholds the item cost and tool time", async () => {
    using model = experimentModel(span);
    model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
    await statement(`INSERT INTO ${database}.load_starts VALUES ('box-2', 1)`);
    await publish(model);
    const before = await item(model, window);
    model.db.run("DELETE FROM experiment_read_hosts WHERE host = 'box-1'");
    const unread = await item(model, window);
    model.db.run("INSERT INTO experiment_read_hosts VALUES ('box-1')");
    await statement(`INSERT INTO ${database}.load_starts VALUES ('box-1', 1)`);
    await publish(model);
    const during = await item(model, window);
    await statement(`INSERT INTO ${database}.loads VALUES ('box-1', 1)`);
    await publish(model);
    const after = await item(model, window);
    expect(before.cost?.usd).toBe(17);
    expect(before.tools.state).toBe("costed");
    expect(during.cost).toBeNull();
    expect(during.tools).toMatchObject({ state: "notRead", hosts: ["box-1"] });
    expect(unread.tools).toMatchObject({ state: "notRead", hosts: ["box-1"] });
    const duringReason = during.tools.state === "notRead" ? during.tools.reason : null;
    const unreadReason = unread.tools.state === "notRead" ? unread.tools.reason : null;
    expect(typeof duringReason).toBe("string");
    expect(duringReason).not.toBe(unreadReason);
    expect(after.cost).toEqual(before.cost);
    expect(after.tools).toEqual(before.tools);
  }, 30_000);

  test("the store writer clips both edges and counts a start only within the window", async () => {
    const rows = await Array.fromAsync(
      store(
        toolHoursSql,
        {
          hosts: ["box-1"],
          from: at(window.from),
          to: at(window.from) + 2,
          since: "2026-12-26 19:09:00",
          until: "2026-12-26 19:09:00",
        },
        (raw) => raw as { class: string; ms: number | string; calls: number | string },
        AbortSignal.timeout(15_000),
        15
      )
    );
    expect(rows.map((row) => [row.class, Number(row.ms), Number(row.calls)]).sort()).toEqual([
      ["starts inside", 1, 1],
      ["straddles", 2, 0],
    ]);
  });

  test("the item uses cached hours and timed edges for work, cost, tools and one proof divisor", async () => {
    using model = experimentModel(span);
    model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
    model.db.run("DELETE FROM uncounted_work");
    workHour(model, measured, at("2026-12-26T20:00:00Z"), 1_800_000);
    mergesRead(model);
    model.db.run("UPDATE experiment_merge_reads SET requested_until = ?, run_at = ?", [
      span.to,
      span.to,
    ]);
    model.db.run("UPDATE experiment_merge_coverage SET covered_until = ?", [span.to]);
    proofMerged(model, 11, at(window.from) - 1);
    proofMerged(model, 12, at(window.from));
    proofMerged(model, 13, at(window.to) - 1);
    proofMerged(model, 14, at(window.to));
    await publish(model);

    const result = await item(model, window);
    expect(result.receipt.window).toEqual(window);
    expect(result.delivered.pulls.map((pull) => pull.number)).toEqual([12, 13]);
    expect(result.total.parts?.work).toBe(1_800_000);
    expect(result.cost).toEqual({ usd: 17, unpriced: 0, uncosted: 0, usdReason: null });
    expect(result.perProof).toEqual({
      proofs: 2,
      usd: 8.5,
      workMs: 900_000,
      usdReason: null,
      workMsReason: null,
    });
    expect(result.roles[0]?.usd).toBe(17);
    expect(result.roles[0]?.top[0]?.usd).toBe(17);
    expect(result.others).toMatchObject({ sessions: 1, usd: 11, usdReason: null });
    expect(
      result.tools.state === "costed" &&
        result.tools.classes.map((row) => [row.class, row.ms, row.calls])
    ).toEqual([
      ["upper edge", 6, 1],
      ["midnight", 5, 1],
      ["straddles", 3, 0],
      ["starts inside", 1, 1],
    ]);
    expect(result.roles[0]?.top[0]?.tools).toEqual([
      { class: "upper edge", ms: 6 },
      { class: "midnight", ms: 5 },
      { class: "straddles", ms: 3 },
    ]);

    const short = await item(model, { from: window.from, to: "2026-12-26T19:09:00.125Z" });
    expect(short.cost?.usd).toBe(2);
    expect(
      short.tools.state === "costed" &&
        short.tools.classes.map((row) => [row.class, row.ms, row.calls])
    ).toEqual([
      ["straddles", 2, 0],
      ["starts inside", 1, 1],
    ]);
    const includesUnpriced = await item(model, { ...window, to: "2026-12-27T01:09:00.457Z" });
    expect(includesUnpriced.cost).toMatchObject({ usd: null, unpriced: 1, uncosted: 0 });
    expect(includesUnpriced.perProof.usdReason).toBe(includesUnpriced.cost?.usdReason ?? null);
  }, 30_000);
});
