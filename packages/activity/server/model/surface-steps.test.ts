import type { Database } from "bun:sqlite";
import { expect, jest, spyOn, test } from "bun:test";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { writerSetup, writerStores } from "../index";
import type { StoreReader } from "../sources/store";
import { refreshRetryDelaysMs, StoreResponseError, surfaceRetryDelaysMs } from "../sources/store";
import type { Sources } from "../sources/types";
import { loadSurfaceModules } from "../surface-modules";
import { gradesSurfaceOf } from "../surfaces/experiment/grades";
import { mergeFactsSurface } from "../surfaces/experiment/merges";
import { recordSurface } from "../surfaces/experiment/record";
import { withSettings } from "../surfaces/experiment/settings.fixture";
import {
  type Generation,
  openModel,
  type RefreshStep,
  surfacePreparation,
  surfaceStepBudgetMs,
  type TimeRange,
} from "./index";
import { prepareSurfaces, surfaceGenerationRead } from "./surface-steps";

const day = 86_400_000;
const signal = () => new AbortController().signal;
// Each refresh ends three days after the first; observations an hour apart.
const cut = (n: number): TimeRange => ({
  from: 0,
  to: 3 * day,
  observedAt: 3 * day + n * 3_600_000,
});
const migrations = [
  { id: "probe.001", sql: "CREATE TABLE probe (surface TEXT NOT NULL, generation TEXT NOT NULL)" },
  { id: "probe.002", sql: "CREATE TABLE probe_days (day INTEGER PRIMARY KEY) STRICT" },
];

function source(): Sources {
  return {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}

/** A surface that writes one row with the generation, after `before` runs in its preparation. */
function step(surface: string, before: (signal: AbortSignal) => Promise<void> = async () => {}) {
  return {
    surface,
    async prepare(_cut, stepSignal) {
      await before(stepSignal);
      return (db: Database, generation: string) => {
        db.run("INSERT INTO probe VALUES (?, ?)", [surface, generation]);
        return undefined;
      };
    },
  } satisfies RefreshStep;
}
const rows = (model: ReturnType<typeof openModel>) =>
  model.db
    .query<{ surface: string; generation: string }, []>(
      "SELECT surface, generation FROM probe ORDER BY rowid"
    )
    .all();
const quiet = () => spyOn(console, "error").mockImplementation(() => undefined);

test("a surface whose read fails publishes nothing of its own; the core and the other surfaces publish", async () => {
  const model = openModel(":memory:", migrations);
  const errors = quiet();
  try {
    const first = await model.refresh(source(), cut(1), signal(), [step("a"), step("b")]);
    const failing = step("b", async () => {
      throw new StoreResponseError(500, 241);
    });
    const second = await model.refresh(source(), cut(2), signal(), [step("a"), failing]);
    expect(model.current()).toEqual(second);
    expect(rows(model)).toEqual([
      { surface: "a", generation: first.id },
      { surface: "b", generation: first.id },
      { surface: "a", generation: second.id },
    ]);
    expect(surfacePreparation(model.db, "b")).toEqual({
      generation: first.id,
      observedAt: cut(1).observedAt ?? 0,
      completeFrom: null,
      failedAt: cut(2).observedAt ?? 0,
      reason:
        "its refresh failed: the store refused the read because it ran out of memory (ClickHouse 241)",
    });
    expect(surfacePreparation(model.db, "a")).toMatchObject({
      generation: second.id,
      reason: null,
    });
    // A second failure keeps the time of the first; a kept write clears both.
    await model.refresh(source(), cut(3), signal(), [step("a"), failing]);
    expect(surfacePreparation(model.db, "b")).toMatchObject({
      generation: first.id,
      failedAt: cut(2).observedAt ?? 0,
    });
    const fourth = await model.refresh(source(), cut(4), signal(), [step("a"), step("b")]);
    expect(surfacePreparation(model.db, "b")).toMatchObject({
      generation: fourth.id,
      failedAt: null,
      reason: null,
    });
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("a surface whose write fails half way is rolled back to its savepoint", async () => {
  const model = openModel(":memory:", migrations);
  const errors = quiet();
  try {
    const first = await model.refresh(source(), cut(1), signal(), [step("a"), step("b")]);
    const halfWay: RefreshStep = {
      surface: "b",
      async prepare() {
        return (db, generation) => {
          db.run("DELETE FROM probe WHERE surface = 'b'");
          db.run("INSERT INTO probe VALUES ('b', ?)", [generation]);
          throw new Error("failed after writing");
        };
      },
    };
    const second = await model.refresh(source(), cut(2), signal(), [step("a"), halfWay]);
    expect(rows(model)).toEqual([
      { surface: "a", generation: first.id },
      { surface: "b", generation: first.id },
      { surface: "a", generation: second.id },
    ]);
    expect(surfacePreparation(model.db, "b")).toMatchObject({
      generation: first.id,
      reason: "its write failed",
    });
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("a surface past its budget counts as failed, even if it ignores its signal", async () => {
  const model = openModel(":memory:", migrations);
  const errors = quiet();
  // The budget runs on a clock that moves only when the test moves it. A stall of this process
  // then cannot push surface "a" past its budget, and the slow surface times out without a wait.
  jest.useFakeTimers();
  try {
    let aborted = false;
    let preparing = false;
    const waits = step("slow", (stepSignal) => {
      preparing = true;
      stepSignal.addEventListener("abort", () => {
        aborted = true;
      });
      return new Promise<void>(() => undefined);
    });
    const refreshing = model.refresh(source(), cut(1), signal(), [step("a"), waits], {
      surfaceBudgetMs: 200,
    });
    await turnsUntil("the slow surface to start its preparation", () => preparing);
    // One more turn lets surface "a" finish its preparation before the clock moves.
    await turn();
    jest.advanceTimersByTime(199);
    expect(aborted).toBe(false);
    jest.advanceTimersByTime(1);
    expect(aborted).toBe(true);
    const published = await refreshing;
    expect(rows(model)).toEqual([{ surface: "a", generation: published.id }]);
    expect(surfacePreparation(model.db, "slow")).toMatchObject({
      generation: null,
      reason: "its refresh took longer than 200 ms",
    });
    // A write that ends past the budget is rolled back too; one that ends at it is kept.
    const writes = (surface: string, ms: number): RefreshStep => ({
      surface,
      async prepare() {
        return (db, generation) => {
          db.run("INSERT INTO probe VALUES (?, ?)", [surface, generation]);
          jest.advanceTimersByTime(ms);
          return undefined;
        };
      },
    });
    const second = await model.refresh(
      source(),
      cut(2),
      signal(),
      [writes("at", 200), writes("past", 201)],
      { surfaceBudgetMs: 200 }
    );
    expect(rows(model).filter(({ surface }) => surface !== "a")).toEqual([
      { surface: "at", generation: second.id },
    ]);
  } finally {
    jest.useRealTimers();
    errors.mockRestore();
    model.close();
  }
});

test("surfaces prepare at the same time, read only, with their own last preparation", async () => {
  const model = openModel(":memory:", migrations);
  const errors = quiet();
  try {
    const first = await model.refresh(source(), cut(1), signal(), [step("a")]);
    // Each waits for the other: prepared one after the other, both would pass the budget.
    const gate = { a: Promise.withResolvers<void>(), b: Promise.withResolvers<void>() };
    const seen: Record<string, unknown> = {};
    const paired = (surface: "a" | "b", other: "a" | "b"): RefreshStep => ({
      surface,
      async prepare(_cut, _signal, context) {
        seen[surface] = context.last?.generation ?? null;
        gate[surface].resolve();
        await gate[other].promise;
        return (db, generation) => {
          db.run("INSERT INTO probe VALUES (?, ?)", [surface, generation]);
          return undefined;
        };
      },
    });
    const writesWhilePreparing: RefreshStep = {
      surface: "c",
      async prepare(_cut, _signal, { db }) {
        db.run("INSERT INTO probe VALUES ('c', 'during prepare')");
        return () => undefined;
      },
    };
    const second = await model.refresh(
      source(),
      cut(2),
      signal(),
      [paired("a", "b"), paired("b", "a"), writesWhilePreparing],
      { surfaceBudgetMs: 5_000 }
    );
    expect(seen).toEqual({ a: first.id, b: null });
    expect(rows(model)).toEqual([
      { surface: "a", generation: first.id },
      { surface: "a", generation: second.id },
      { surface: "b", generation: second.id },
    ]);
    expect(surfacePreparation(model.db, "c")?.reason).toStartWith("its refresh failed");
  } finally {
    errors.mockRestore();
    model.close();
  }
});

// Fails if a surface that needs no store replica starts again from an empty checkpoint when the
// replica check cannot vouch for its stored read, or if one such step, first or last, spares its
// whole surface.
test("only a surface whose every step needs no store replica keeps its checkpoint when its stored read is unverified", async () => {
  const model = openModel(":memory:", migrations);
  const errors = quiet();
  try {
    // No replica check ran here, so no stored read below is verified on the replica.
    const first = await model.refresh(source(), cut(1), signal(), [
      step("a"),
      step("b"),
      step("c"),
      step("d"),
    ]);
    const seen: Record<string, { last: string | null; reset: boolean | undefined }[]> = {};
    const watch = (surface: string, needsStoreReplica?: false): RefreshStep => ({
      surface,
      ...(needsStoreReplica === false && { needsStoreReplica }),
      async prepare(_cut, _signal, { last, resetCheckpoint }) {
        seen[surface] = [
          ...(seen[surface] ?? []),
          { last: last?.generation ?? null, reset: resetCheckpoint },
        ];
        return () => undefined;
      },
    });
    await prepareSurfaces(
      model.db,
      surfaceGenerationRead(model.db, "experiment_memberships"),
      [watch("a", false), watch("b"), watch("c", false), watch("c"), watch("d"), watch("d", false)],
      { ...cut(2), previous: null },
      signal(),
      5_000,
      new Set()
    );
    expect(seen).toEqual({
      a: [{ last: first.id, reset: false }],
      b: [{ last: null, reset: true }],
      c: [
        { last: null, reset: true },
        { last: null, reset: true },
      ],
      d: [
        { last: null, reset: true },
        { last: null, reset: true },
      ],
    });
  } finally {
    errors.mockRestore();
    model.close();
  }
});

// No program can tell whether a surface's data comes from neither the store nor the core's store
// data, so this pins the reviewed answer: a surface that opts out of the replica rules changes it.
test("of every registered surface, only the Experiment record opts out of the store's replica rules", async () => {
  const store: StoreReader = async function* <T>(): AsyncIterable<T> {};
  const project = "fixture-project";
  // Building the steps reads only these settings: the change-effect surface's path, where no file
  // is opened, and the project that the merge-fact and grade steps are built for.
  const modules = await loadSurfaceModules();
  const steps = withSettings(
    { ACTIVITY_DB_PATH: "fixture-data/activity.sqlite", ACTIVITY_EXPERIMENT_PROJECT: project },
    () => modules.flatMap((surface) => surface.refresh?.(store) ?? [])
  );
  expect(steps.map(({ surface }) => surface)).toEqual(
    expect.arrayContaining([mergeFactsSurface(project), gradesSurfaceOf(project)])
  );
  const optedOut = steps.filter((step) => step.needsStoreReplica === false);
  expect(optedOut.map(({ surface }) => surface)).toEqual([recordSurface]);
});

test("a step that needs three refreshes fills three days in order, and a failure in the second keeps the first", async () => {
  const model = openModel(":memory:", migrations);
  const errors = quiet();
  let fail = false;
  // One UTC day per refresh, newest first; the checkpoint is the oldest day stored.
  const fill: RefreshStep = {
    surface: "days",
    async prepare(refreshCut, _signal, { db, last }) {
      if (fail) throw new Error("the second part fails");
      const stored = db
        .query<{ oldest: number | null }, []>("SELECT min(day) AS oldest FROM probe_days")
        .get()?.oldest;
      expect(stored ?? null).toBe(last?.completeFrom ?? null);
      const next = (stored ?? refreshCut.to) - day;
      const write = (written: Database) => {
        written.run("INSERT INTO probe_days VALUES (?)", [next]);
        return undefined;
      };
      return next <= refreshCut.from ? write : { write, completeFrom: next };
    },
  };
  const days = () =>
    model.db
      .query<{ day: number }, []>("SELECT day FROM probe_days ORDER BY day DESC")
      .all()
      .map((row) => row.day / day);
  const state = () => surfacePreparation(model.db, "days");
  try {
    let published: Generation = await model.refresh(source(), cut(1), signal(), [fill]);
    expect(days()).toEqual([2]);
    expect(state()).toMatchObject({
      generation: published.id,
      completeFrom: 2 * day,
      reason: null,
    });
    fail = true;
    published = await model.refresh(source(), cut(2), signal(), [fill]);
    expect(days()).toEqual([2]);
    expect(state()).toMatchObject({
      completeFrom: 2 * day,
      reason: "its refresh failed: the read failed",
    });
    fail = false;
    published = await model.refresh(source(), cut(3), signal(), [fill]);
    expect(days()).toEqual([2, 1]);
    expect(state()).toMatchObject({ generation: published.id, completeFrom: day, reason: null });
    published = await model.refresh(source(), cut(4), signal(), [fill]);
    expect(days()).toEqual([2, 1, 0]);
    expect(state()).toMatchObject({ generation: published.id, completeFrom: null, reason: null });
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test.each([
  [
    "keeps the earlier checkpoint after a plain write",
    { completeFrom: null, expected: 86_400_017, keepsHistoryError: true },
  ],
  [
    "keeps the earlier checkpoint after a later partial write",
    { completeFrom: 2 * day + 17, expected: 86_400_017, keepsHistoryError: true },
  ],
  [
    "retracts coverage after a partial write explicitly invalidates it",
    {
      completeFrom: 2 * day + 17,
      invalidates: true,
      expected: 172_800_017,
      keepsHistoryError: true,
    },
  ],
  [
    "advances coverage after an earlier partial write",
    { completeFrom: day - 17, expected: 86_399_983, keepsHistoryError: false },
  ],
  [
    "completes when the earlier checkpoint reaches the new retention start",
    { completeFrom: 2 * day + 17, from: day + 17, expected: null, keepsHistoryError: false },
  ],
] as const)("an opted-in foreground refresh %s", async (_, scenario) => {
  const model = openModel(":memory:", migrations);
  const probe = step("history");
  const foreground = (completeFrom: number | null, invalidates?: true): RefreshStep => ({
    ...probe,
    async prepare(readCut, stepSignal) {
      const write = await probe.prepare(readCut, stepSignal);
      if (completeFrom === null) return write;
      if (invalidates) return { write, completeFrom, invalidates: true as const };
      return { write, completeFrom };
    },
    async prepareHistory() {
      return null;
    },
  });
  try {
    const first = await model.refresh(source(), cut(1), signal(), [foreground(day + 17)]);
    const historyError = "no earlier part was ready";
    model.db.run(
      `INSERT INTO surface_history_status
        (surface, last_attempt_at, failed_waits, last_failed_at, reason)
        VALUES ('history', ?, 3, ?, ?)`,
      [first.observedAt, first.observedAt, historyError]
    );
    expect(surfacePreparation(model.db, "history")).toMatchObject({
      completeFrom: 86_400_017,
      historyError,
    });

    const nextCut = { ...cut(2), from: "from" in scenario ? scenario.from : 0 };
    const invalidates = "invalidates" in scenario ? scenario.invalidates : undefined;
    const next = await model.refresh(source(), nextCut, signal(), [
      foreground(scenario.completeFrom, invalidates),
    ]);
    expect(rows(model)).toEqual([
      { surface: "history", generation: first.id },
      { surface: "history", generation: next.id },
    ]);
    expect(surfacePreparation(model.db, "history")).toEqual({
      generation: next.id,
      observedAt: next.observedAt,
      completeFrom: scenario.expected,
      failedAt: null,
      reason: null,
      ...(scenario.keepsHistoryError ? { historyError } : {}),
    });
    if (scenario.expected === null)
      expect(
        model.db.query("SELECT 1 FROM surface_history_status WHERE surface = 'history'").get()
      ).toBeNull();
  } finally {
    model.close();
  }
});

test("only a kept surface hears that its write was published, after the commit", async () => {
  const model = openModel(":memory:", migrations);
  const errors = quiet();
  const heard: string[] = [];
  const listening = (surface: string, fails: boolean): RefreshStep => ({
    surface,
    async prepare() {
      return () => {
        if (fails) throw new Error("write fails");
        return undefined;
      };
    },
    published(generation) {
      expect(model.db.inTransaction).toBe(false);
      heard.push(`${surface} ${generation}`);
    },
  });
  try {
    const published = await model.refresh(source(), cut(1), signal(), [
      listening("kept", false),
      listening("dropped", true),
    ]);
    expect(heard).toEqual([`kept ${published.id}`]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("an abort of the refresh still stops it while surfaces prepare", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const first = await model.refresh(source(), cut(1), signal(), [step("a")]);
    const controller = new AbortController();
    const aborting = step("a", async () => {
      controller.abort();
    });
    await expect(model.refresh(source(), cut(2), controller.signal, [aborting])).rejects.toThrow();
    expect(model.current()?.id).toBe(first.id);
    expect(surfacePreparation(model.db, "a")).toMatchObject({ generation: first.id, reason: null });
  } finally {
    model.close();
  }
});

test("a surface step's read retries wait well inside its budget, unlike the core's", () => {
  const total = (delays: readonly number[]) => delays.reduce((sum, delay) => sum + delay, 0);
  expect(total(surfaceRetryDelaysMs)).toBeLessThanOrEqual(surfaceStepBudgetMs / 3);
  // The core's reads wait about two minutes, which would pass any surface's budget.
  expect(total(refreshRetryDelaysMs)).toBeGreaterThan(surfaceStepBudgetMs);
});

test("the writer gives surface steps the short retries and its own reads the long ones", () => {
  const made: unknown[] = [];
  const stores = writerStores({}, ((_env: unknown, options: unknown) => {
    made.push(options);
    return made.length;
  }) as never);
  expect(made).toEqual([
    { retry: { delaysMs: refreshRetryDelaysMs, onRetry: expect.any(Function) } },
    { retry: { delaysMs: surfaceRetryDelaysMs, onRetry: expect.any(Function) } },
  ]);
  expect(stores).toEqual({ store: 1, surfaceStore: 2 } as never);
});

test("a surface's other steps stop when one of them fails", async () => {
  const model = openModel(":memory:", migrations);
  const errors = quiet();
  try {
    let siblingStopped = false;
    const failing: RefreshStep = {
      surface: "pair",
      async prepare() {
        throw new Error("fails at once");
      },
    };
    const sibling = step("pair", (stepSignal) => {
      return new Promise<void>((_, reject) => {
        stepSignal.addEventListener("abort", () => {
          siblingStopped = true;
          reject(stepSignal.reason);
        });
      });
    });
    await model.refresh(source(), cut(1), signal(), [failing, sibling], {
      surfaceBudgetMs: 20_000,
    });
    expect(siblingStopped).toBe(true);
    expect(surfacePreparation(model.db, "pair")?.reason).toBe(
      "its refresh failed: the read failed"
    );
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("a partial step whose checkpoint is not a time fails only its surface", async () => {
  const model = openModel(":memory:", migrations);
  const errors = quiet();
  try {
    const odd: RefreshStep = {
      surface: "odd",
      async prepare() {
        return { write: () => undefined, completeFrom: 2 * day + 0.5 };
      },
    };
    const published = await model.refresh(source(), cut(1), signal(), [step("a"), odd]);
    expect(rows(model)).toEqual([{ surface: "a", generation: published.id }]);
    expect(surfacePreparation(model.db, "odd")).toMatchObject({
      generation: null,
      reason: "its step returned a checkpoint that is not a time",
    });
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("the writer's surfaces get the reader with the short retries", () => {
  const made: { delaysMs: readonly number[] }[] = [];
  const registered: unknown[] = [];
  writerSetup({}, [], {
    create: ((_env: unknown, options: { retry: { delaysMs: readonly number[] } }) => {
      made.push(options.retry);
      return options.retry.delaysMs;
    }) as never,
    register: ((_surfaces: unknown, store: unknown) => {
      registered.push(store);
      return {};
    }) as never,
  });
  expect(made.map(({ delaysMs }) => delaysMs)).toEqual([
    refreshRetryDelaysMs,
    surfaceRetryDelaysMs,
  ]);
  expect(registered).toEqual([surfaceRetryDelaysMs]);
});

test("when SQLite rolls back the whole transaction in a surface's write, the publish fails with SQLite's cause", async () => {
  const model = openModel(":memory:", migrations);
  const errors = quiet();
  try {
    const first = await model.refresh(source(), cut(1), signal(), [step("a")]);
    // As on a full disk: the statement fails and SQLite ends the transaction itself.
    const ends: RefreshStep = {
      surface: "ends",
      async prepare() {
        return (db) => {
          db.run("ROLLBACK");
          db.run("INSERT INTO probe_days VALUES (1)");
          db.run("INSERT INTO probe_days VALUES (1)");
          return undefined;
        };
      },
    };
    await expect(model.refresh(source(), cut(2), signal(), [step("a"), ends])).rejects.toThrow(
      "Activity refresh failed while publishing the generation (SQLITE_CONSTRAINT_PRIMARYKEY)."
    );
    expect(model.current()?.id).toBe(first.id);
  } finally {
    errors.mockRestore();
    model.close();
  }
});
