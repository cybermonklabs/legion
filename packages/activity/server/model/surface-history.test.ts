import type { Database } from "bun:sqlite";
import { expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { setImmediate as nextTurn } from "node:timers/promises";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { StoreResponseError } from "../sources/store";
import type { Sources } from "../sources/types";
import { registerSurfaces } from "../surface-registry";
import { openReadModel, type RefreshStep, surfacePreparation } from "./index";

const directories = temporaryDirectories("activity-history");
const hour = 3_600_000;
const range = { from: 0, to: 3 * hour, observedAt: 4 * hour };
const signal = new AbortController().signal;
const sources: Sources = {
  async *issues() {},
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

function writer(path: string, steps: readonly RefreshStep[]) {
  return registerSurfaces(
    [
      {
        migrations: [
          {
            id: "history-probe.001",
            sql: "CREATE TABLE probe_parts (at INTEGER PRIMARY KEY) STRICT",
          },
          {
            id: "history-probe.002",
            sql: `CREATE TABLE probe_repairs (
              surface TEXT NOT NULL, generation TEXT NOT NULL, at INTEGER NOT NULL,
              PRIMARY KEY (surface, generation, at)
            ) STRICT`,
          },
        ],
        refresh: () => steps,
        routes: () => [],
      },
    ],
    () => {
      throw new Error("No store reads in the scheduler fixture.");
    }
  ).openWriter(path);
}

function parts(db: Database) {
  return db
    .query<{ at: number }, []>("SELECT at FROM probe_parts ORDER BY at")
    .all()
    .map(({ at }) => at);
}

function queueRepair(db: Database, surface: string, generation: string, at: number) {
  db.run("INSERT INTO probe_repairs VALUES (?, ?, ?)", [surface, generation, at]);
}

function nextRepair(db: Database, surface: string, generation: string) {
  return db
    .query<{ at: number }, [string, string]>(
      "SELECT at FROM probe_repairs WHERE surface = ? AND generation = ? ORDER BY at LIMIT 1"
    )
    .get(surface, generation)?.at;
}

function applyRepair(db: Database, surface: string, generation: string, at: number) {
  db.run("INSERT INTO probe_parts VALUES (?)", [at]);
  db.run("DELETE FROM probe_repairs WHERE surface = ? AND generation = ? AND at = ?", [
    surface,
    generation,
    at,
  ]);
}

function initialPart(): Awaited<ReturnType<RefreshStep["prepare"]>> {
  return {
    completeFrom: 2 * hour,
    write(db) {
      db.run("INSERT INTO probe_parts VALUES (?)", [2 * hour]);
      return undefined;
    },
  };
}

test("history exposes its rows and exact checkpoint together in the same generation", async () => {
  const path = join(await directories(), "model.sqlite");
  let observedWhileWriting: number[] | undefined;
  let checkpointWhileWriting: number | null | undefined;
  let reader: ReturnType<typeof openReadModel> | undefined;
  let historyCalls = 0;
  let finish = false;
  const step: RefreshStep = {
    surface: "probe",
    async prepare() {
      return initialPart();
    },
    async prepareHistory(cut, historySignal, context) {
      historyCalls++;
      expect(cut).toMatchObject(range);
      expect(historySignal.aborted).toBe(false);
      expect(() => context.db.run("DELETE FROM probe_parts")).toThrow();
      const completeFrom = context.last?.completeFrom;
      if (completeFrom === 2 * hour)
        return {
          completeFrom: hour,
          write(db) {
            db.run("INSERT INTO probe_parts VALUES (?)", [hour]);
            if (!reader) throw new Error("Missing independent SQLite reader.");
            observedWhileWriting = parts(reader.db);
            checkpointWhileWriting = surfacePreparation(reader.db, "probe")?.completeFrom;
            return undefined;
          },
        };
      if (completeFrom !== hour) throw new Error("The history prepare call missed a checkpoint.");
      if (!finish) return null;
      return (db) => {
        db.run("INSERT INTO probe_parts VALUES (0)");
        return undefined;
      };
    },
  };
  const model = writer(path, [step]);
  try {
    const current = await model.refresh(sources, range, signal);
    reader = openReadModel(path, { preload: false });
    expect(parts(reader.db)).toEqual([2 * hour]);
    await model.fillHistory(Date.now() + 1000, signal);
    expect(parts(reader.db)).toEqual([hour, 2 * hour]);
    expect(surfacePreparation(reader.db, "probe")?.completeFrom).toBe(hour);
    expect(observedWhileWriting).toEqual([2 * hour]);
    expect(checkpointWhileWriting).toBe(2 * hour);
    finish = true;
    await model.fillHistory(Date.now() + 1000, signal);
    expect(parts(reader.db)).toEqual([0, hour, 2 * hour]);
    expect(surfacePreparation(reader.db, "probe")).toMatchObject({
      generation: current.id,
      observedAt: range.observedAt,
      completeFrom: null,
      failedAt: null,
    });
    expect(reader.current()).toEqual(current);
    expect(historyCalls).toBe(3);
    await model.fillHistory(Date.now() + 1000, signal);
    expect(historyCalls).toBe(3);
  } finally {
    reader?.close();
    model.close();
  }
});

test.each(["deadline", "new generation"] as const)(
  "history cannot publish after %s",
  async (event) => {
    const path = join(await directories(), "superseded.sqlite");
    const started = Promise.withResolvers<AbortSignal>();
    const release = Promise.withResolvers<void>();
    let writeCalled = false;
    const step: RefreshStep = {
      surface: "probe",
      async prepare(cut) {
        const observedAt = cut.observedAt;
        if (observedAt === undefined) throw new Error("Missing test observation.");
        return {
          completeFrom: 2 * hour,
          write(db) {
            db.run("DELETE FROM probe_parts");
            db.run("INSERT INTO probe_parts VALUES (?)", [observedAt]);
            return undefined;
          },
        };
      },
      async prepareHistory(_cut, historySignal) {
        started.resolve(historySignal);
        await release.promise;
        return (db) => {
          writeCalled = true;
          db.run("INSERT INTO probe_parts VALUES (0)");
          return undefined;
        };
      },
    };
    const model = writer(path, [step]);
    try {
      const first = await model.refresh(sources, range, signal);
      const waiting = model.fillHistory(Date.now() + (event === "deadline" ? 150 : 1500), signal);
      const historySignal = await started.promise;
      if (event === "deadline") await waiting;
      expect(historySignal.aborted).toBe(event === "deadline");
      expect(surfacePreparation(model.db, "probe")?.generation).toBe(first.id);
      const next = await model.refresh(
        sources,
        { ...range, observedAt: range.observedAt + hour },
        signal
      );
      release.resolve();
      await waiting;
      await nextTurn();
      expect(writeCalled).toBe(false);
      expect(parts(model.db)).toEqual([range.observedAt + hour]);
      expect(surfacePreparation(model.db, "probe")).toMatchObject({
        generation: next.id,
        completeFrom: 2 * hour,
      });
    } finally {
      release.resolve();
      model.close();
    }
  }
);

test("three history failures keep the visible checkpoint and record the last history error", async () => {
  const path = join(await directories(), "stalled.sqlite");
  let attempts = 0;
  let invalidWriteCalled = false;
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const step: RefreshStep = {
    surface: "probe",
    async prepare() {
      return initialPart();
    },
    async prepareHistory(_cut, _signal, { last }) {
      attempts++;
      if (attempts === 1)
        return {
          write(db) {
            db.run("INSERT INTO probe_parts VALUES (0)");
            throw new Error("fixture rolls back after a row has been written");
          },
          completeFrom: hour,
        };
      if (attempts === 2)
        return {
          completeFrom: 2 * hour,
          write() {
            invalidWriteCalled = true;
            return undefined;
          },
        };
      if (attempts <= 3) throw new StoreResponseError(500, 241);
      if (last?.completeFrom === hour) return null;
      return {
        completeFrom: hour,
        write(db) {
          db.run("INSERT INTO probe_parts VALUES (?)", [hour]);
          return undefined;
        },
      };
    },
  };
  const model = writer(path, [step]);
  try {
    const published = await model.refresh(sources, range, signal);
    const original = surfacePreparation(model.db, "probe");
    if (!original) throw new Error("Missing initial history probe checkpoint.");
    for (let wait = 1; wait <= 2; wait++) {
      await model.fillHistory(Date.now() + 1000, signal);
      expect(parts(model.db)).toEqual([2 * hour]);
      expect(surfacePreparation(model.db, "probe")).toEqual(original);
    }
    expect(invalidWriteCalled).toBe(false);
    await model.fillHistory(Date.now() + 1000, signal);
    expect(parts(model.db)).toEqual([2 * hour]);
    expect(surfacePreparation(model.db, "probe")).toEqual({
      ...original,
      historyError: "the store refused the read because it ran out of memory (ClickHouse 241)",
    });
    expect(model.current()).toEqual(published);
    await model.fillHistory(Date.now() + 1000, signal);
    expect(parts(model.db)).toEqual([hour, 2 * hour]);
    expect(surfacePreparation(model.db, "probe")).toEqual({ ...original, completeFrom: hour });
    expect(model.current()).toEqual(published);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("each partial surface gets a full turn when a part takes more than half a wait", async () => {
  const path = join(await directories(), "fairness.sqlite");
  function step(surface: string): RefreshStep {
    return {
      surface,
      async prepare() {
        return { completeFrom: 2 * hour, write: () => undefined };
      },
      async prepareHistory(_cut, _signal, { budgetEndsAt, last }) {
        const previous = last?.completeFrom;
        if (previous == null) throw new Error("Expected a partial surface.");
        if (budgetEndsAt - time <= 150) {
          time = budgetEndsAt;
          return null;
        }
        time += 150;
        return {
          completeFrom: previous - hour / 4,
          write(db) {
            db.run("INSERT INTO probe_parts VALUES (?)", [time]);
            return undefined;
          },
        };
      },
    };
  }
  const model = writer(path, [step("alpha"), step("beta")]);
  let time = Date.now();
  const clock = spyOn(Date, "now").mockImplementation(() => time);
  try {
    await model.refresh(sources, range, signal);
    await model.fillHistory(time + 280, signal);
    expect(surfacePreparation(model.db, "alpha")?.completeFrom).toBe(6_300_000);
    expect(surfacePreparation(model.db, "beta")?.completeFrom).toBe(7_200_000);
    await model.fillHistory(time + 280, signal);
    expect(surfacePreparation(model.db, "beta")?.completeFrom).toBe(6_300_000);
    expect(surfacePreparation(model.db, "alpha")?.completeFrom).toBe(6_300_000);
    expect(parts(model.db)).toHaveLength(2);
  } finally {
    clock.mockRestore();
    model.close();
  }
});

test("the writer rejects duplicate history callbacks before reading the first refresh", async () => {
  const path = join(await directories(), "duplicate.sqlite");
  const step: RefreshStep = {
    surface: "probe",
    async prepare() {
      return initialPart();
    },
    async prepareHistory() {
      return null;
    },
  };
  let reads = 0;
  const model = writer(path, [step, { ...step }]);
  try {
    const traced: Sources = {
      ...sources,
      async *issues() {
        reads++;
        yield* sources.issues({ ...range, previous: null }, signal);
      },
    };
    await expect(model.refresh(traced, range, signal)).rejects.toThrow(
      "Activity refresh failed while reading the surface settings."
    );
    expect(reads).toBe(0);
    expect(model.current()).toBeNull();
    await model.fillHistory(Date.now() + 1000, signal);
    expect(model.current()).toBeNull();
  } finally {
    model.close();
  }
});

test("a completed surface hands off spare time without counting a failed full turn", async () => {
  const path = join(await directories(), "spare-time.sqlite");
  let time = Date.now();
  const betaBudgets: number[] = [];
  function step(surface: string, duration: number): RefreshStep {
    return {
      surface,
      async prepare() {
        return { completeFrom: 2 * hour, write: () => undefined };
      },
      async prepareHistory(_cut, _signal, { budgetEndsAt }) {
        if (surface === "beta") betaBudgets.push(budgetEndsAt - time);
        if (budgetEndsAt - time <= duration) return null;
        time += duration;
        return (db) => {
          db.run("INSERT INTO probe_parts VALUES (?)", [time]);
          return undefined;
        };
      },
    };
  }
  const model = writer(path, [step("alpha", 200), step("beta", 150)]);
  const clock = spyOn(Date, "now").mockImplementation(() => time);
  try {
    await model.refresh(sources, range, signal);
    await model.fillHistory(time + 280, signal);
    expect(betaBudgets).toEqual([80]);
    expect(surfacePreparation(model.db, "alpha")?.completeFrom).toBeNull();
    expect(surfacePreparation(model.db, "beta")?.completeFrom).toBe(2 * hour);
    expect(
      model.db.query("SELECT failed_waits FROM surface_history_status WHERE surface = 'beta'").get()
    ).toBeNull();
    await model.fillHistory(time + 280, signal);
    expect(surfacePreparation(model.db, "beta")?.completeFrom).toBeNull();
    expect(betaBudgets).toEqual([80, 280]);
    expect(parts(model.db)).toHaveLength(2);
  } finally {
    clock.mockRestore();
    model.close();
  }
});

test("a complete surface drains queued repairs before the next partial surface fills history", async () => {
  const path = join(await directories(), "repair-handoff.sqlite");
  let repairReads = 0;
  let rowsAtHandoff: number[] | undefined;
  const repairing: RefreshStep = {
    surface: "repairing",
    async prepare() {
      return (db, generation) => {
        db.run("INSERT INTO probe_parts VALUES (?)", [2 * hour]);
        queueRepair(db, this.surface, generation, hour);
        queueRepair(db, this.surface, generation, hour + 1);
        return undefined;
      };
    },
    hasHistoryRepairs(db: Database, generation: string) {
      return nextRepair(db, this.surface, generation) !== undefined;
    },
    async prepareHistory(_cut, _signal, { db, last }) {
      repairReads++;
      const at = last?.generation ? nextRepair(db, this.surface, last.generation) : undefined;
      if (at === undefined) return null;
      return {
        repair: (db: Database, generation: string) => {
          applyRepair(db, this.surface, generation, at);
          return undefined;
        },
      };
    },
  };
  const partial: RefreshStep = {
    surface: "partial",
    async prepare() {
      return { completeFrom: 2 * hour, write: () => undefined };
    },
    async prepareHistory(_cut, _signal, { db }) {
      rowsAtHandoff = parts(db);
      return (db) => {
        db.run("INSERT INTO probe_parts VALUES (0)");
        return undefined;
      };
    },
  };
  const model = writer(path, [repairing, partial]);
  try {
    const generation = await model.refresh(sources, range, signal);
    const before = surfacePreparation(model.db, repairing.surface);
    expect(before).toMatchObject({ generation: generation.id, completeFrom: null });
    await model.fillHistory(Date.now() + 1000, signal);
    expect(rowsAtHandoff).toEqual([hour, hour + 1, 2 * hour]);
    expect(parts(model.db)).toEqual([0, hour, hour + 1, 2 * hour]);
    expect(nextRepair(model.db, repairing.surface, generation.id)).toBeUndefined();
    expect(surfacePreparation(model.db, repairing.surface)).toEqual(before);
    expect(surfacePreparation(model.db, partial.surface)?.completeFrom).toBeNull();
    expect(
      model.db
        .query("SELECT failed_waits FROM surface_history_status WHERE surface = 'repairing'")
        .get()
    ).toEqual({ failed_waits: 0 });
    await model.fillHistory(Date.now() + 1000, signal);
    expect(repairReads).toBe(2);
  } finally {
    model.close();
  }
});

test.each(["deadline", "new generation"] as const)(
  "a history repair cannot publish after %s",
  async (event) => {
    const path = join(await directories(), "repair-refused.sqlite");
    const release = Promise.withResolvers<void>();
    const started = Promise.withResolvers<boolean>();
    let writeCalled = false;
    const step: RefreshStep = {
      surface: "probe",
      async prepare() {
        return (db, generation) => {
          db.run("INSERT OR IGNORE INTO probe_parts VALUES (?)", [2 * hour]);
          queueRepair(db, this.surface, generation, hour);
          return undefined;
        };
      },
      hasHistoryRepairs(db: Database, generation: string) {
        return nextRepair(db, this.surface, generation) !== undefined;
      },
      async prepareHistory() {
        started.resolve(true);
        await release.promise;
        return {
          repair: (db: Database, generation: string) => {
            writeCalled = true;
            applyRepair(db, this.surface, generation, hour);
            return undefined;
          },
        };
      },
    };
    const model = writer(path, [step]);
    let time = Date.now();
    const clock = spyOn(Date, "now").mockImplementation(() => time);
    let waiting: Promise<void> | undefined;
    try {
      const first = await model.refresh(sources, range, signal);
      const deadline = time + 1000;
      waiting = model.fillHistory(deadline, signal);
      expect(await Promise.race([started.promise, waiting.then(() => false)])).toBe(true);
      let current = first;
      if (event === "deadline") time = deadline;
      else {
        current = await model.refresh(
          sources,
          { ...range, observedAt: range.observedAt + hour },
          signal
        );
        expect(current.id).not.toBe(first.id);
      }
      release.resolve();
      await waiting;
      expect(writeCalled).toBe(false);
      expect(parts(model.db)).toEqual([2 * hour]);
      expect(nextRepair(model.db, step.surface, first.id)).toBe(hour);
      expect(surfacePreparation(model.db, step.surface)).toMatchObject({
        generation: current.id,
        observedAt: current.observedAt,
        completeFrom: null,
      });
    } finally {
      release.resolve();
      await waiting?.catch(() => undefined);
      clock.mockRestore();
      model.close();
    }
  }
);

test("a failed repair write keeps the old rows, queue and checkpoint for the next turn", async () => {
  const path = join(await directories(), "repair-rollback.sqlite");
  let fail = true;
  let changedBeforeFailure = false;
  let checkpointAfterRepair: number | null | undefined;
  const step: RefreshStep = {
    surface: "probe",
    async prepare() {
      return {
        completeFrom: 2 * hour,
        write: (db, generation) => {
          db.run("INSERT INTO probe_parts VALUES (?)", [2 * hour]);
          queueRepair(db, this.surface, generation, hour);
          return undefined;
        },
      };
    },
    hasHistoryRepairs(db: Database, generation: string) {
      return nextRepair(db, this.surface, generation) !== undefined;
    },
    async prepareHistory(_cut, _signal, { db, last }) {
      if (last?.generation && nextRepair(db, this.surface, last.generation) !== undefined)
        return {
          repair: (db: Database, generation: string) => {
            applyRepair(db, this.surface, generation, hour);
            if (fail) {
              db.run("DELETE FROM probe_parts WHERE at = ?", [2 * hour]);
              changedBeforeFailure = true;
              throw new Error("fixture fails after changing the rows and queue");
            }
            return undefined;
          },
        };
      checkpointAfterRepair = last?.completeFrom;
      return (db) => {
        db.run("INSERT INTO probe_parts VALUES (0)");
        return undefined;
      };
    },
  };
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const model = writer(path, [step]);
  try {
    const generation = await model.refresh(sources, range, signal);
    const before = surfacePreparation(model.db, step.surface);
    await model.fillHistory(Date.now() + 1000, signal);
    expect(changedBeforeFailure).toBe(true);
    expect(parts(model.db)).toEqual([2 * hour]);
    expect(nextRepair(model.db, step.surface, generation.id)).toBe(hour);
    expect(surfacePreparation(model.db, step.surface)).toEqual(before);
    fail = false;
    await model.fillHistory(Date.now() + 1000, signal);
    expect(checkpointAfterRepair).toBe(2 * hour);
    expect(parts(model.db)).toEqual([0, hour, 2 * hour]);
    expect(nextRepair(model.db, step.surface, generation.id)).toBeUndefined();
    expect(surfacePreparation(model.db, step.surface)?.completeFrom).toBeNull();
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("a foreground refresh preserves turn order for a complete surface with recurring repairs", async () => {
  const path = join(await directories(), "repair-turn-order.sqlite");
  const turns: string[] = [];
  let time = Date.now();
  const repairing: RefreshStep = {
    surface: "alpha",
    async prepare() {
      return (db, generation) => {
        db.run("DELETE FROM probe_repairs WHERE surface = ?", [this.surface]);
        queueRepair(db, this.surface, generation, hour);
        return undefined;
      };
    },
    hasHistoryRepairs(db, generation) {
      return nextRepair(db, this.surface, generation) !== undefined;
    },
    async prepareHistory(_cut, _signal, { budgetEndsAt }) {
      turns.push(this.surface);
      time = budgetEndsAt;
      return null;
    },
  };
  const partial: RefreshStep = {
    surface: "beta",
    async prepare() {
      return { completeFrom: 2 * hour, write: () => undefined };
    },
    async prepareHistory() {
      turns.push(this.surface);
      return () => undefined;
    },
  };
  const model = writer(path, [repairing, partial]);
  const clock = spyOn(Date, "now").mockImplementation(() => time);
  try {
    await model.refresh(sources, range, signal);
    await model.fillHistory(time + 1_000, signal);
    expect(turns).toEqual(["alpha"]);

    await model.refresh(sources, { ...range, observedAt: range.observedAt + 1 }, signal);
    await model.fillHistory(time + 1_000, signal);
    expect(turns).toEqual(["alpha", "beta", "alpha"]);
    expect(surfacePreparation(model.db, "beta")?.completeFrom).toBeNull();
  } finally {
    clock.mockRestore();
    model.close();
  }
});
