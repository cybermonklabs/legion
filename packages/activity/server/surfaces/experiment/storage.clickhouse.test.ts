import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createHandler } from "../../http";
import { proveMembership } from "../../membership-coverage.fixture";
import { type Model, surfaceStepBudgetMs } from "../../model";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import { createReader, type StoreReader } from "../../sources/store";
import type { Experiment } from "./contract";
import { readExperiment } from "./read";
import {
  at,
  experimentModel,
  fixtureProject,
  measured,
  mergesRead,
  proofMerged,
  tieOutside,
  workHour,
} from "./read.fixture";
import { refresh, toolHoursSql } from "./storage";
import { verifiedRoutes } from "./v2-tools.fixture";
import { withExperimentSelection } from "./window";

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
const database = `activity_calls_${crypto.randomUUID().replaceAll("-", "")}`;
const local = (sql: string) =>
  sql
    .replace(/\bevents\.tool_call_days_at_cut_v1\b/g, `${database}.tool_days`)
    .replace(/\bevents\.activity_replica_status_v1\b/g, `${database}.replica_status`)
    .replace(/\bFROM usage\b/g, `FROM ${database}.usage`)
    .replace(/\bevents\.session_batches\b/g, `${database}.session_batches`)
    .replace(/\btranscripts\.(load_starts|loads|usage|tool_calls|resets)\b/g, `${database}.$1`);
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

const experimentWindow = { ...span, previous: null, observedAt: span.to };

async function publish(model: Model, observedAt = experimentWindow.observedAt) {
  const steps = await prepareSurfaces(
    model.db,
    surfaceGenerationRead(model.db, "experiment_memberships"),
    refresh(store, { openLoadWait: null }),
    { ...experimentWindow, observedAt },
    AbortSignal.timeout(15_000),
    surfaceStepBudgetMs
  );
  model.db.transaction(() =>
    writeSurfaces(model.db, steps, "g", observedAt, surfaceStepBudgetMs)
  )();
}

function item(model: Model, bounds: { from: string; to: string }): Experiment {
  return withExperimentSelection(
    model,
    { scope: { kind: "experiments", ids: ["forest-exp-a"] }, window: bounds },
    (read) => readExperiment(model.db, read, { project: fixtureProject })
  );
}

describe.skipIf(!clickhouse)("Experiment exact call windows on ClickHouse", () => {
  let created = false;
  beforeAll(async () => {
    await statement("CREATE DATABASE IF NOT EXISTS transcripts");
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
        AND (NOT {starts_only:Bool} OR started = 1)
        AND (empty({key_hosts:Array(String)}) OR (host, session_id) IN (
          SELECT arrayJoin(arrayZip({key_hosts:Array(String)}, {key_sessions:Array(String)}))))
        AND {observed_at:DateTime64(3, 'UTC')} > toDateTime64('2026-12-27 01:30:00', 3, 'UTC')`);
    await statement(`CREATE VIEW ${database}.replica_status AS
      SELECT 'ready' AS dispatch, 'ready' AS github_ci, 'ready' AS issue_timeline,
        'ready' AS experiment_tool_days, 'ready' AS session_changes,
        'ready' AS experiment_tool_days_at_cut`);
    await statement(`CREATE TABLE ${database}.usage (
      host String, session_id String, ts Nullable(DateTime64(3, 'UTC')),
      cost_usd Nullable(Float64), batch UInt64, raw_file String, raw_line Int64,
      response_id Nullable(String)
    ) ENGINE = Memory`);
    await statement(`CREATE TABLE ${database}.load_starts (
      host String, batch UInt64, started_at DateTime64(3, 'UTC')
    ) ENGINE = Memory`);
    await statement(`CREATE TABLE ${database}.loads (
      host String, batch UInt64, loaded_at DateTime64(3, 'UTC')
    ) ENGINE = ReplacingMergeTree ORDER BY (host, batch) SETTINGS enable_block_number_column = 1`);
    await statement(`CREATE TABLE ${database}.session_batches (
      host String, session_id String, batch UInt64
    ) ENGINE = Memory`);
    await statement(`CREATE TABLE ${database}.tool_calls (
      host String, session_id String, batch UInt64,
      started_at Nullable(DateTime64(3, 'UTC')), ended_at Nullable(DateTime64(3, 'UTC'))
    ) ENGINE = Memory`);
    await statement(`CREATE TABLE ${database}.resets (
      host String, session_id String, batch UInt64, scope Nullable(String)
    ) ENGINE = Memory`);
    await statement(`INSERT INTO ${database}.load_starts VALUES
      ('box-1', 1, '2026-12-27 01:20:00.000'),
      ('box-1', 2, '2026-12-27 01:50:00.000')`);
    await statement(`INSERT INTO ${database}.loads VALUES
      ('box-1', 1, '2026-12-27 01:30:00.000'),
      ('box-1', 2, '2026-12-27 02:00:00.000')`);
    await statement(`INSERT INTO ${database}.usage
      (host, session_id, ts, cost_usd, batch, raw_file, raw_line) VALUES
      ('box-1', 'measured', '2026-12-26 19:05:00.000', 37, 1, 'fixture.jsonl', 1),
      ('box-1', 'measured', '2026-12-26 19:09:00.123', 2, 1, 'fixture.jsonl', 2),
      ('box-1', 'measured', '2026-12-26 19:15:00.000', 3, 1, 'fixture.jsonl', 3),
      ('box-1', 'measured', '2026-12-26 20:01:00.000', 5, 1, 'fixture.jsonl', 4),
      ('box-1', 'measured', '2026-12-27 01:05:00.000', 7, 1, 'fixture.jsonl', 5),
      ('box-1', 'measured', '2026-12-27 01:09:00.456', NULL, 1, 'fixture.jsonl', 6),
      ('box-1', 'outside', '2026-12-26 19:05:00.000', 41, 1, 'fixture.jsonl', 1),
      ('box-1', 'outside', '2026-12-26 19:15:00.000', 11, 1, 'fixture.jsonl', 2),
      ('box-1', 'measured', '2026-12-26 20:02:00.000', 101, 2, 'fixture.jsonl', 7)`);
    await statement(`INSERT INTO ${database}.facts VALUES
      ('box-1', 'measured', 'straddles', 1, '2026-12-26 19:09:00.122', '2026-12-26 19:09:00.126'),
      ('box-1', 'measured', 'ends at start', 1, '2026-12-26 19:09:00.121', '2026-12-26 19:09:00.123'),
      ('box-1', 'measured', 'starts inside', 1, '2026-12-26 19:09:00.124', '2026-12-26 19:09:00.125'),
      ('box-1', 'measured', 'midnight', 1, '2026-12-26 23:59:59.999', '2026-12-27 00:00:00.000'),
      ('box-1', 'measured', 'midnight', 0, '2026-12-27 00:00:00.000', '2026-12-27 00:00:00.004'),
      ('box-1', 'measured', 'upper edge', 1, '2026-12-27 01:09:00.450', '2026-12-27 01:09:00.460'),
      ('box-1', 'measured', 'starts at end', 1, '2026-12-27 01:09:00.456', '2026-12-27 01:09:00.458')`);
  });
  afterAll(async () => {
    if (created) await statement(`DROP DATABASE ${database}`);
  });

  // One model goes through an open load's steps, one case per step, so that no single case does
  // every publication and item read within its own time limit. Each step needs the ones before it.
  describe("an open load", () => {
    let model: Model;
    let before: Experiment | undefined;
    let unreadReason: string | null = null;
    beforeAll(() => {
      model = experimentModel(span);
      model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
    });
    afterAll(() => model?.close());
    const first = () => {
      if (!before) throw new Error("The first step read no item.");
      return before;
    };

    test("on a host outside the experiment leaves the item cost and tool time", async () => {
      await statement(`INSERT INTO ${database}.load_starts VALUES
        ('box-2', 1, '2026-12-27 01:55:00.000')`);
      await publish(model);
      expect(model.db.query("SELECT host FROM experiment_read_hosts ORDER BY host").all()).toEqual([
        { host: "box-1" },
      ]);
      before = await item(model, window);
      expect(before.cost?.usd).toBe(17);
      expect(before.tools).toMatchObject({
        state: "costed",
        from: window.from,
        through: window.to,
      });
      expect(before.total.sessions).toBe(1);
    });

    test("a host that the publication did not read withholds the item cost and tool time", async () => {
      model.db.run("DELETE FROM experiment_read_hosts WHERE host = 'box-1'");
      let unread: Experiment;
      try {
        unread = await item(model, window);
      } finally {
        model.db.run("INSERT INTO experiment_read_hosts VALUES ('box-1')");
      }
      expect(unread.cost).toBeNull();
      expect(unread.tools).toMatchObject({ state: "notRead", hosts: ["box-1"] });
      unreadReason = unread.tools.state === "notRead" ? unread.tools.reason : null;
      expect(typeof unreadReason).toBe("string");
    });

    test("on a selected host withholds the item cost and tool time, for a reason of its own", async () => {
      await statement(`INSERT INTO ${database}.load_starts VALUES
        ('box-1', 3, '2026-12-27 01:57:00.000')`);
      await publish(model);
      const during = await item(model, window);
      expect(during.cost).toBeNull();
      expect(during.tools).toMatchObject({ state: "notRead", hosts: ["box-1"] });
      const duringReason = during.tools.state === "notRead" ? during.tools.reason : null;
      expect(typeof duringReason).toBe("string");
      expect(typeof unreadReason).toBe("string");
      expect(duringReason).not.toBe(unreadReason);
    });

    test("that commits after the publication's time leaves the item as before the load", async () => {
      await statement(`INSERT INTO ${database}.loads VALUES
        ('box-1', 3, '2026-12-27 02:00:00.001')`);
      await publish(model);
      const after = await item(model, window);
      expect(after.cost).toEqual(first().cost);
      expect(after.tools).toEqual(first().tools);
    });

    test("a later publication counts the usage that a committed load wrote", async () => {
      await publish(model, experimentWindow.observedAt + 1);
      const advanced = await item(model, window);
      expect(advanced.cost).toEqual({ usd: 118, usdReason: null, unpriced: 0, uncosted: 0 });
      expect(advanced.tools).toEqual(first().tools);
    });
  });

  test("the store writer clips both edges and counts a start only within the window", async () => {
    const rows = await Array.fromAsync(
      store(
        toolHoursSql,
        {
          hosts: ["box-1"],
          from: at(window.from),
          to: at(window.from) + 2,
          since: "2026-12-26T19:09:00.123Z",
          until: "2026-12-26T19:09:00.125Z",
          observed: experimentWindow.observedAt,
        },
        (raw) =>
          raw as {
            class: string;
            ms: number | string;
            calls: number | string;
            slices: [number, number, 0 | 1][];
          },
        AbortSignal.timeout(15_000),
        15
      )
    );
    expect(rows.map((row) => [row.class, Number(row.ms), Number(row.calls)]).sort()).toEqual([
      ["starts inside", 1, 1],
      ["straddles", 2, 0],
    ]);
    expect(rows.map(({ class: name, slices }) => [name, slices]).sort()).toEqual([
      ["starts inside", [[540124, 540125, 1]]],
      ["straddles", [[540123, 540125, 0]]],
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
    tieOutside(model, ["box-1", "outside"]);

    const result = await item(model, window);
    expect(result.receipt.window).toEqual(window);
    expect(result.delivered.pulls.map((pull) => pull.number)).toEqual([12, 13]);
    expect(result.total.sessions).toBe(1);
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
  });

  test("a model call is one raw file and response ID, dated at its first row, summing its rows, and priced when any row is", async () => {
    using model = experimentModel(span);
    model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'no-coverage'");
    // Call r1 starts unpriced at 20:59:59.900 and is priced in its second row. Call r2 has two
    // rows. Lines 5 and 6 name no response, so each line is a call. b.jsonl's r2 is its own call.
    // The refresh reads the store from 18:00 to 02:00, and c.jsonl's r3 and r4 each have a row on
    // both sides of one edge, so only a read beyond that edge dates and prices them.
    await statement(`INSERT INTO ${database}.usage
      (host, session_id, ts, cost_usd, batch, raw_file, raw_line, response_id) VALUES
      ('box-1', 'no-coverage', '2026-12-26 20:59:59.900', NULL, 1, 'a.jsonl', 1, 'r1'),
      ('box-1', 'no-coverage', '2026-12-26 21:00:00.100', 3, 1, 'a.jsonl', 2, 'r1'),
      ('box-1', 'no-coverage', '2026-12-26 21:10:00.000', 1, 1, 'a.jsonl', 3, 'r2'),
      ('box-1', 'no-coverage', '2026-12-26 21:10:00.500', 2, 1, 'a.jsonl', 4, 'r2'),
      ('box-1', 'no-coverage', '2026-12-26 21:20:00.000', 1, 1, 'a.jsonl', 5, NULL),
      ('box-1', 'no-coverage', '2026-12-26 21:20:00.000', 1, 1, 'a.jsonl', 6, NULL),
      ('box-1', 'no-coverage', '2026-12-26 21:30:00.000', 5, 1, 'b.jsonl', 1, 'r2'),
      ('box-1', 'no-coverage', '2026-12-26 17:59:59.900', NULL, 1, 'c.jsonl', 1, 'r3'),
      ('box-1', 'no-coverage', '2026-12-26 18:00:00.100', 3, 1, 'c.jsonl', 2, 'r3'),
      ('box-1', 'no-coverage', '2026-12-26 18:30:00.000', 1, 1, 'c.jsonl', 3, 'r5'),
      ('box-1', 'no-coverage', '2026-12-27 01:59:59.900', 1, 1, 'c.jsonl', 4, 'r4'),
      ('box-1', 'no-coverage', '2026-12-27 02:00:00.100', 2, 1, 'c.jsonl', 5, 'r4')`);
    await publish(model);
    // Membership proved through the generation's end, so the v2 route sums the sessions.
    proveMembership(model);
    const handler = createHandler(verifiedRoutes(model));
    const calls = async (from: string, to: string) => {
      const url = new URL("http://activity.test/api/v2/activity/experiments/forest-exp-a");
      for (const [key, value] of Object.entries({ from, to, include: "sessions" }))
        url.searchParams.set(key, value);
      const response = await handler(
        new Request(url, { headers: { "Tailscale-User-Login": "operator@example.com" } })
      );
      const body = await response.json();
      const [session] = body.sessions;
      return {
        status: response.status,
        cost: [body.cost.model_calls, body.cost.unpriced, body.cost.usd],
        session: [session.model_calls, session.unpriced, session.usd],
      };
    };
    expect(await calls("2026-12-26T20:00:00Z", "2026-12-26T21:00:00Z")).toEqual({
      status: 200,
      cost: [1, 0, 3],
      session: [1, 0, 3],
    });
    expect(await calls("2026-12-26T21:00:00Z", "2026-12-26T22:00:00Z")).toEqual({
      status: 200,
      cost: [4, 0, 10],
      session: [4, 0, 10],
    });
    // An edge hour keeps the call at its first row: r1 is inside a window that ends 1 ms later.
    expect(await calls("2026-12-26T20:59:59.900Z", "2026-12-26T20:59:59.901Z")).toEqual({
      status: 200,
      cost: [1, 0, 3],
      session: [1, 0, 3],
    });
    // r3 began before the read, so the hour holds only r5; r4 began inside it and sums both rows.
    expect(await calls("2026-12-26T18:00:00Z", "2026-12-26T19:00:00Z")).toEqual({
      status: 200,
      cost: [1, 0, 1],
      session: [1, 0, 1],
    });
    expect(await calls("2026-12-27T01:00:00Z", "2026-12-27T02:00:00Z")).toEqual({
      status: 200,
      cost: [1, 0, 3],
      session: [1, 0, 3],
    });
  });
});
