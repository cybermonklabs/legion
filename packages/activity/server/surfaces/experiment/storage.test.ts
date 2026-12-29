import { describe, expect, spyOn, test } from "bun:test";
import assert from "node:assert/strict";
import {
  openModel,
  type SurfacePreparation,
  surfacePreparation,
  surfaceStepBudgetMs,
} from "../../model";
import { prepareSurfaces, writeSurfaces } from "../../model/surface-steps";
import { createReader, StoreIncompleteError, type StoreReader } from "../../sources/store";
import { storeAnswer } from "../../sources/store.fixture";
import { experimentModel, read } from "./read.fixture";
import { experimentSurface, hourMs, migrations, planRead, refresh } from "./storage";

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

test.each([
  { cause: "missing", summary: null, expected: null, received: 0 },
  { cause: "short", summary: '{"result_rows":"3"}', expected: 3, received: 2 },
  { cause: "surplus", summary: '{"result_rows":"1"}', expected: 1, received: 2 },
])(
  "the calls refresh keeps the last good write after a $cause row count",
  async ({ summary, expected, received, cause }) => {
    const hour = at("2026-12-27T11:00:00Z");
    const cost = {
      host: "box-1",
      sessionId: "s0",
      hour,
      usd: 1.5,
      unpriced: 0,
      points: [[300, 1.5]],
    };
    const tool = {
      host: "box-1",
      sessionId: "s0",
      hour,
      class: "shell",
      ms: 2400,
      calls: 2,
      slices: [
        [100, 1300, 1],
        [2000, 3200, 1],
      ],
    };
    let refuseCost = false;
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const query = String((await request.formData()).get("query"));
        if (query.startsWith("/* experiment:host-loads */")) return storeAnswer("");
        if (query.startsWith("/* experiment:tools */"))
          return storeAnswer(JSON.stringify(refuseCost ? { ...tool, ms: 4800 } : tool));
        if (!query.startsWith("/* experiment:cost */")) return new Response(null, { status: 400 });
        if (!refuseCost) return storeAnswer(JSON.stringify(cost));
        const changes = [
          { ...cost, usd: 9 },
          { ...cost, sessionId: "s1", usd: 6 },
        ];
        const headers = summary === null ? undefined : { "X-ClickHouse-Summary": summary };
        return new Response(`${changes.map((row) => JSON.stringify(row)).join("\n")}\n`, {
          headers,
        });
      },
    });
    const model = openModel(":memory:", migrations);
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const { db } = model;
      db.run(
        `INSERT INTO experiment_memberships (experiment_id, host, session_id, started_at, evidence)
         VALUES ('exp-one', 'box-1', 's0', ?, '["experiment_path"]')`,
        [hour]
      );
      const steps = refresh(createReader({ TRANSCRIPT_STORE_URL: store.url.href }));
      const publish = async (generation: string, end: number, previous: number | null) => {
        const prepared = await prepareSurfaces(
          db,
          steps,
          { from: week.from, to: end, previous },
          new AbortController().signal,
          surfaceStepBudgetMs
        );
        db.transaction(() => writeSurfaces(db, prepared, generation, end, surfaceStepBudgetMs))();
        return prepared[0];
      };
      const costs = db.query(
        "SELECT session_id, usd, unpriced FROM experiment_cost_hours ORDER BY session_id"
      );
      const tools = db.query(
        "SELECT session_id, class, ms, calls FROM experiment_tool_hours ORDER BY session_id"
      );
      const savedTimes = () => [
        db.query("SELECT points FROM experiment_cost_points").all(),
        db.query("SELECT slices FROM experiment_tool_slices").all(),
        db.query("SELECT generation, through FROM experiment_call_snapshot").all(),
      ];

      await publish("g1", to, null);
      const keptCosts = costs.all();
      const keptTools = tools.all();
      expect(keptCosts).toEqual([{ session_id: "s0", usd: 1.5, unpriced: 0 }]);
      expect(keptTools).toEqual([{ session_id: "s0", class: "shell", ms: 2400, calls: 2 }]);
      const keptTimes = savedTimes();
      expect(keptTimes).toEqual([
        [{ points: "[[300,1.5]]" }],
        [{ slices: "[[100,1300,1],[2000,3200,1]]" }],
        [{ generation: "g1", through: to }],
      ]);
      const goodPreparation = surfacePreparation(db, experimentSurface);
      assert(goodPreparation);
      expect(goodPreparation).toEqual({
        generation: "g1",
        observedAt: to,
        completeFrom: at("2026-12-26T00:00:00Z"),
        failedAt: null,
        reason: null,
      });

      refuseCost = true;
      const failedAt = to + hourMs;
      const failure = await publish("g2", failedAt, to);
      expect(costs.all()).toEqual(keptCosts);
      expect(tools.all()).toEqual(keptTools);
      expect(savedTimes()).toEqual(keptTimes);
      expect(errors.mock.calls).toHaveLength(1);
      const error = errors.mock.calls[0]?.[1];
      expect(error).toBeInstanceOf(StoreIncompleteError);
      expect(error).toMatchObject({ rowCountFailure: cause, expected, received });
      const preparation = surfacePreparation(db, experimentSurface);
      assert(preparation?.reason);
      expect(failure).toHaveProperty("reason", preparation.reason);
      expect(preparation).toEqual({
        ...goodPreparation,
        failedAt,
        reason: preparation.reason,
      });
    } finally {
      errors.mockRestore();
      model.close();
      await store.stop(true);
    }
  }
);

test.each(["open", "started"] as const)(
  "a load that is %s withholds calls for its host and pauses history",
  async (kind) => {
    using model = experimentModel(week);
    model.db.run(
      "DELETE FROM experiment_memberships WHERE session_id NOT IN ('measured', 'elsewhere')"
    );
    const hour = at("2026-12-27T11:00:00Z");
    const window = { from: hour, to: hour + hourMs };
    let blocked = false;
    let observations = 0;
    const callReads: string[][] = [];
    const store: StoreReader = async function* (sql, params, decode) {
      const hosts = params.hosts as string[];
      if (sql.startsWith("/* experiment:host-loads */")) {
        observations++;
        for (const host of hosts) {
          const held = blocked && host === "box-1";
          yield decode({
            host,
            open: held && kind === "open" ? 1 : 0,
            starts: held && kind === "started" && observations === 2 ? "8" : "7",
            latest: "9",
          });
        }
        return;
      }
      callReads.push(hosts);
      const rowHour =
        Math.max(hour, Number(params.from)) < Number(params.to) ? hour : Number(params.from);
      for (const [host, sessionId, usd, ms] of [
        ["box-1", "measured", 11, 2000],
        ["box-3", "elsewhere", 23, 3000],
      ] as const) {
        if (!hosts.includes(host)) continue;
        if (sql.startsWith("/* experiment:cost */")) {
          yield decode({ host, sessionId, hour: rowHour, usd, unpriced: 0, points: [[100, usd]] });
        } else if (sql.startsWith("/* experiment:tools */")) {
          yield decode({
            host,
            sessionId,
            hour: rowHour,
            class: "shell",
            ms,
            calls: 1,
            slices: [[100, 100 + ms, 1]],
          });
        } else {
          throw new Error("Unexpected query in the call fixture.");
        }
      }
    };
    const steps = refresh(store);
    const publish = async () => {
      observations = 0;
      callReads.length = 0;
      const prepared = await prepareSurfaces(
        model.db,
        steps,
        { ...week, previous: null },
        AbortSignal.timeout(5000),
        surfaceStepBudgetMs
      );
      writeSurfaces(model.db, prepared, "g", week.to, surfaceStepBudgetMs);
    };
    await publish();
    const step = steps[0];
    const first = surfacePreparation(model.db, experimentSurface);
    assert(step?.prepareHistory && first);
    const history = () =>
      step.prepareHistory?.({ ...week, previous: null }, AbortSignal.timeout(5000), {
        db: model.db,
        last: first,
        budgetEndsAt: Date.now() + 5000,
      });
    expect(await history()).not.toBeNull();
    expect(read(model, window).cost?.usd).toBe(11);

    blocked = true;
    observations = 0;
    callReads.length = 0;
    expect(await history()).toBeNull();
    expect(callReads).toHaveLength(kind === "open" ? 0 : 2);
    await publish();
    expect(
      model.db.query("SELECT host FROM experiment_held_call_hosts ORDER BY host").all()
    ).toEqual([{ host: "box-1" }]);
    const held = read(model, window);
    const unaffected = read(model, window, ["linux-exp-b"]);
    expect(held.cost).toBeNull();
    expect(held.tools).toMatchObject({
      state: "notRead",
      hosts: ["box-1"],
    });
    if (held.tools.state !== "notRead") throw new Error("Expected unread calls for the held host.");
    expect(held.tools.reason.trim()).toBeTruthy();
    expect(unaffected.cost?.usd).toBe(23);
    expect(unaffected.tools).toMatchObject({
      state: "costed",
      classes: [{ class: "shell", ms: 3000, calls: 1 }],
    });
    expect(callReads).toEqual(
      kind === "open"
        ? [["box-3"], ["box-3"]]
        : [
            ["box-1", "box-3"],
            ["box-1", "box-3"],
          ]
    );
    model.db.run("DELETE FROM experiment_held_call_hosts");
    const unread = read(model, window);
    if (unread.tools.state !== "notRead")
      throw new Error("Expected unread calls for the missing host.");
    expect(held.tools.reason).not.toBe(unread.tools.reason);

    blocked = false;
    await publish();
    expect(read(model, window).cost?.usd).toBe(11);
  }
);

test("a negative model call withholds cost only in windows containing it", async () => {
  using model = experimentModel(week);
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  const hour = at("2026-12-27T11:00:00Z");
  const store: StoreReader = async function* (sql, _params, decode) {
    if (!sql.startsWith("/* experiment:cost */")) return;
    yield decode({
      host: "box-1",
      sessionId: "measured",
      hour,
      usd: 4.9999995,
      unpriced: 0,
      points: [
        [100, -0.0000005],
        [1000, 5],
      ],
    });
  };
  const prepared = await prepareSurfaces(
    model.db,
    refresh(store),
    { ...week, previous: null },
    AbortSignal.timeout(5000),
    surfaceStepBudgetMs
  );
  writeSurfaces(model.db, prepared, "g", week.to, surfaceStepBudgetMs);
  const whole = read(model, { from: hour, to: hour + hourMs });
  const both = read(model, { from: hour + 100, to: hour + 1001 });
  const positive = read(model, { from: hour + 101, to: hour + 1001 });
  expect(whole.tools.state).toBe("costed");
  expect(whole.cost?.usd).toBeNull();
  expect(whole.cost?.usdReason?.trim()).toBeTruthy();
  expect(both.cost).toEqual(whole.cost);
  expect(positive.cost).toMatchObject({ usd: 5, usdReason: null });
});
