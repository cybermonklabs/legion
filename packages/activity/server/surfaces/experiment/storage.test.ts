import { describe, expect, spyOn, test } from "bun:test";
import assert from "node:assert/strict";
import {
  openModel,
  type SurfacePreparation,
  surfacePreparation,
  surfaceStepBudgetMs,
} from "../../model";
import { prepareSurfaces, writeSurfaces } from "../../model/surface-steps";
import { createReader, StoreIncompleteError } from "../../sources/store";
import { storeAnswer } from "../../sources/store.fixture";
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
