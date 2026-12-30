import type { Database } from "bun:sqlite";
import { expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { setImmediate as nextTurn } from "node:timers/promises";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { eventReplicaStatusSources, replicaStatusUnavailable } from "../../shared/contract";
import { cutHostsSql } from "../sources/cut-guard";
import { createReader, StoreResponseError } from "../sources/store";
import { replicaStatusRows, storeAnswer } from "../sources/store.fixture";
import type { Sources } from "../sources/types";
import { registerSurfaces } from "../surface-registry";
import {
  migrations as experimentMigrations,
  refresh as refreshExperiment,
} from "../surfaces/experiment/storage";
import { migrations as pullsMigrations } from "../surfaces/pulls/schema";
import { queries as pullsQueries } from "../surfaces/pulls/source";
import { pullsStep } from "../surfaces/pulls/storage";
import { openReadModel, type RefreshStep, surfacePreparation } from "./index";

const directories = temporaryDirectories("activity-history", {
  root: memoryRoot({ need: 1024 * 1024 }),
});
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

function initialPart(): Awaited<ReturnType<RefreshStep["prepare"]>> {
  return {
    completeFrom: 2 * hour,
    write(db) {
      db.run("INSERT INTO probe_parts VALUES (?)", [2 * hour]);
      return undefined;
    },
  };
}

test.each(["experiment", "pulls"] as const)(
  "%s history lets the publisher commit provisional data and coverage together",
  async (surface) => {
    const day = 24 * hour;
    const window = { from: day, to: 3 * day + hour, observedAt: 3 * day + hour };
    const earlierHour = day + 12 * hour;
    const member = { host: "fixture-host", sessionId: "fixture-session" };
    const pull = { repo: "example/widgets", number: 7 };
    const notice = replicaStatusUnavailable;
    const unavailable = new Set(
      surface === "experiment"
        ? ["events.tool_call_days", "transcripts.resets"]
        : ["events.ci_jobs", "events.github_deliveries"]
    );
    const statusTables = eventReplicaStatusSources.filter(
      (table) => table !== "events.session_invalidations"
    );
    const path = join(await directories(), "replica-history.sqlite");
    let filling = false;
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        let rows: readonly object[] = [];
        if (sql.includes("FROM system.replicas"))
          rows = replicaStatusRows(
            sql,
            (table): Readonly<Record<string, string | number>> | null =>
              !filling || !unavailable.has(table)
                ? {}
                : table === "transcripts.resets"
                  ? { log_pointer: 0, log_max_index: 0 }
                  : null,
            statusTables
          );
        else if (sql === cutHostsSql)
          rows = [
            {
              host: member.host,
              state: "committed",
              loads: 1,
              batch: 1,
              at: 1,
              block: 1,
              hash: "1",
            },
          ];
        else if (sql.startsWith("/* experiment:tools */")) {
          const from = Number(form.get("param_from"));
          const to = Number(form.get("param_to"));
          if (from <= earlierHour && earlierHour < to)
            rows = [
              {
                ...member,
                hour: earlierHour,
                class: "git",
                ms: 2500,
                calls: 1,
                slices: [[0, 2500, 1]],
              },
            ];
        } else if (sql === pullsQueries.credits)
          rows = [
            { ...pull, issueKey: "DEMO-1", project: "DEMO", terminal: null, terminalAt: null },
          ];
        else if (sql === pullsQueries.newest) rows = [{ ...pull, newest: earlierHour }];
        else if (sql === pullsQueries.listed.github)
          rows = [
            {
              ...pull,
              kind: "pr",
              id: "pull-opened",
              action: "opened",
              label: "Fixture pull request",
              outcome: "open",
              revision: "fixture-head",
              reason: "",
              at: earlierHour,
              mergedAt: null,
              receivedAt: earlierHour,
            },
          ];
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), {
          headers: { "X-ClickHouse-Server-Display-Name": "history-fixture" },
        });
      },
    });
    const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: upstream.url.href });
    const [step] = surface === "experiment" ? refreshExperiment(store) : [pullsStep(store)];
    if (!step?.prepareHistory) throw new Error("The fixture surface has no history step.");
    const prepareHistory = step.prepareHistory.bind(step);
    const model = registerSurfaces(
      [
        {
          migrations: surface === "experiment" ? experimentMigrations : pullsMigrations,
          refresh: () => [
            {
              ...step,
              async prepareHistory(cut, historySignal, context) {
                const part = await prepareHistory(cut, historySignal, context);
                if (part === null) return null;
                const write = typeof part === "function" ? part : part.write;
                const surfaceWrite: typeof write = (db, generation) => {
                  db.run("UPDATE history_callback SET active = 1");
                  try {
                    return write(db, generation);
                  } finally {
                    db.run("UPDATE history_callback SET active = 0");
                  }
                };
                return typeof part === "function" ? surfaceWrite : { ...part, write: surfaceWrite };
              },
            },
          ],
          routes: () => [],
        },
      ],
      store
    ).openWriter(path);
    const input: Sources = {
      ...sources,
      proveReplica: store.proveReplica,
      async *experiments() {
        yield {
          ...member,
          experimentId: "fixture-exp",
          startedAt: day,
          endedAt: earlierHour,
          title: null,
          role: null,
          evidence: "experiment_path",
        };
      },
    };
    const stamps = model.db.query<{ proof: string | null; readCheckpoint: string | null }, []>(
      `SELECT replica_proof_generation_id AS proof, replica_read_generation_id AS readCheckpoint
       FROM generation`
    );
    const notices = model.db.query(
      "SELECT source, state, detail FROM coverage WHERE detail = ? ORDER BY source"
    );
    const dataTable = surface === "experiment" ? "experiment_tool_hours" : "pulls_snapshot";
    const data = model.db.query(
      surface === "experiment"
        ? `SELECT hour, ms FROM ${dataTable}`
        : `SELECT number, title FROM ${dataTable}`
    );
    const expectedRows =
      surface === "experiment" ? [[earlierHour, 2500]] : [[7, "Fixture pull request"]];
    const expectedNotices = [...unavailable].map((source) => [source, "unknown", notice]);
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const initial = await model.refresh(input, window, signal);
      const before = surfacePreparation(model.db, surface);
      expect(before?.completeFrom).toBeGreaterThan(window.from);
      const initialStamps = stamps.get();
      expect(initialStamps).toEqual({
        proof: expect.stringContaining(initial.id),
        readCheckpoint: initial.id,
      });
      expect(notices.values(notice)).toEqual([]);
      expect(data.values()).toEqual([]);

      filling = true;
      model.db.run("CREATE TEMP TABLE history_callback (active INTEGER NOT NULL)");
      model.db.run("INSERT INTO history_callback VALUES (0)");
      for (const table of ["coverage", "generation"]) {
        for (const operation of ["INSERT", "UPDATE", "DELETE"]) {
          model.db.run(`CREATE TEMP TRIGGER guard_${table}_${operation}
            BEFORE ${operation} ON main.${table}
            WHEN (SELECT active FROM history_callback) = 1
            BEGIN SELECT RAISE(ABORT, 'surface callback wrote ${table}'); END`);
        }
      }
      model.db.run(`CREATE TEMP TRIGGER refuse_history_checkpoint
        AFTER UPDATE OF complete_from ON main.surface_preparations
        WHEN NEW.surface = '${surface}' AND NEW.complete_from IS NULL
        BEGIN
          SELECT CASE
            WHEN NOT EXISTS (SELECT 1 FROM ${dataTable})
              OR (SELECT count(*) FROM coverage WHERE state = 'unknown' AND detail = '${notice}')
                <> ${unavailable.size}
              OR (SELECT replica_proof_generation_id FROM generation) IS NOT NULL
            THEN RAISE(ABORT, 'history results were missing at the checkpoint')
            ELSE RAISE(ABORT, 'history fixture refused the completed checkpoint')
          END;
        END`);

      await model.fillHistory(Date.now() + 30_000, signal);
      expect(errors.mock.calls.map(([, cause]) => cause)).toEqual([
        expect.objectContaining({ message: "history fixture refused the completed checkpoint" }),
      ]);
      expect(
        model.db
          .query("SELECT failed_waits, reason FROM surface_history_status WHERE surface = ?")
          .get(surface)
      ).toMatchObject({ failed_waits: 1, reason: expect.any(String) });
      expect(surfacePreparation(model.db, surface)).toEqual(before);
      expect(data.values()).toEqual([]);
      expect(notices.values(notice)).toEqual([]);
      expect(stamps.get()).toEqual(initialStamps);

      model.db.run("DROP TRIGGER refuse_history_checkpoint");
      errors.mockClear();
      await model.fillHistory(Date.now() + 30_000, signal);
      expect(errors.mock.calls).toEqual([]);
      expect(surfacePreparation(model.db, surface)).toMatchObject({
        generation: initial.id,
        completeFrom: null,
      });
      expect(data.values()).toEqual(expectedRows);
      expect(notices.values(notice)).toEqual(expectedNotices);
      expect(stamps.get()).toEqual({ proof: null, readCheckpoint: initial.id });

      if (surface === "experiment") {
        filling = false;
        const refreshed = await model.refresh(input, window, signal);
        expect(data.values()).toEqual(expectedRows);
        expect(notices.values(notice)).toEqual(expectedNotices);
        expect(stamps.get()).toEqual({ proof: null, readCheckpoint: refreshed.id });
      }
    } finally {
      errors.mockRestore();
      model.close();
      await upstream.stop(true);
    }
  }
);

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

test.each(["full turn", "spare turn"] as const)(
  "history keeps published rows and records a later refusal in a %s",
  async (turn) => {
    const path = join(await directories(), "part-then-refusal.sqlite");
    const refusal = new StoreResponseError(500, 241);
    let recover = false;
    const checkpoints: (number | null | undefined)[] = [];
    const step: RefreshStep = {
      surface: "probe",
      async prepare() {
        return initialPart();
      },
      async prepareHistory(_cut, _signal, { last }) {
        checkpoints.push(last?.completeFrom);
        if (last?.completeFrom === 2 * hour)
          return {
            completeFrom: hour,
            write(db) {
              db.run("INSERT INTO probe_parts VALUES (?)", [hour]);
              return undefined;
            },
          };
        if (!recover) throw refusal;
        return (db) => {
          db.run("INSERT INTO probe_parts VALUES (0)");
          return undefined;
        };
      },
    };
    const first: RefreshStep = {
      surface: "first",
      async prepare() {
        return { completeFrom: hour, write: () => undefined };
      },
      async prepareHistory() {
        return () => undefined;
      },
    };
    const model = writer(path, turn === "full turn" ? [step] : [first, step]);
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const current = await model.refresh(sources, range, signal);
      const status = model.db.query(
        `SELECT reason, last_failed_at AS lastFailedAt, failed_waits AS failedWaits,
                last_attempt_at AS lastAttemptAt
         FROM surface_history_status WHERE surface = 'probe'`
      );
      await model.fillHistory(Date.now() + 1000, signal);
      expect(checkpoints).toEqual([2 * hour, hour]);
      expect(errors.mock.calls.map(([, cause]) => cause)).toEqual([refusal]);
      expect(parts(model.db)).toEqual([hour, 2 * hour]);
      expect(surfacePreparation(model.db, "probe")).toMatchObject({
        generation: current.id,
        observedAt: range.observedAt,
        completeFrom: hour,
      });
      expect(status.get()).toEqual({
        reason: expect.stringContaining(`ClickHouse ${refusal.clickHouseCode}`),
        lastFailedAt: expect.any(Number),
        failedWaits: 0,
        lastAttemptAt: turn === "full turn" ? expect.any(Number) : null,
      });

      recover = true;
      await model.fillHistory(Date.now() + 1000, signal);
      expect(checkpoints).toEqual([2 * hour, hour, hour]);
      expect(parts(model.db)).toEqual([0, hour, 2 * hour]);
      expect(surfacePreparation(model.db, "probe")?.completeFrom).toBeNull();
      expect(status.get()).toMatchObject({ reason: null, lastFailedAt: null, failedWaits: 0 });
    } finally {
      errors.mockRestore();
      model.close();
    }
  }
);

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
