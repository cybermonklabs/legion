import type { Database } from "bun:sqlite";
import { expect, spyOn, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { setImmediate as nextTurn } from "node:timers/promises";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { eventReplicaStatusSources, replicaStatusUnavailable } from "../../shared/contract";
import { withSelection } from "../selection";
import { cutHostsSql } from "../sources/cut-guard";
import { createReader, type Params, type StoreReader, StoreResponseError } from "../sources/store";
import { readyReplicaProjection, replicaStatusRows, storeAnswer } from "../sources/store.fixture";
import type { Sources } from "../sources/types";
import { loadSurfaceModules } from "../surface-modules";
import { registerSurfaces } from "../surface-registry";
import {
  migrations as experimentMigrations,
  hostLoadsSql,
  refresh as refreshExperiment,
} from "../surfaces/experiment/storage";
import { migrations as pullsMigrations } from "../surfaces/pulls/schema";
import { queries as pullsQueries } from "../surfaces/pulls/source";
import { pullsStep } from "../surfaces/pulls/storage";
import {
  type Generation,
  openModel,
  openReadModel,
  type RefreshStep,
  surfacePreparation,
} from "./index";
import { surfaceGenerationRead, surfaceStepBudgetMs } from "./surface-steps";

// Each row makes its folders in one folder of the file, which is removed once after the last
// row: each removal starts a process, and one after each row took seconds of the file's time.
const directoriesRoot = temporaryDirectory("activity-history", {
  root: memoryRoot({ need: 8 * 1024 * 1024 }),
});
const directories = (suffix?: string) => mkdtempSync(join(directoriesRoot, `${suffix ?? "row"}-`));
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

test.each(["unchanged frontier", "completed frontier"] as const)(
  "an older history write revokes only its saved surface with %s",
  async (frontier) => {
    const path = join(await directories(), "inherited-history.sqlite");
    let replacing: "receipt" | "rejected" | "ready" = "receipt";
    const owner: RefreshStep = {
      surface: "probe",
      async prepare(_cut, _signal, { last }) {
        if (last?.generation != null || replacing === "receipt")
          return { write: () => undefined, completeFrom: null, receiptOnly: true };
        return {
          completeFrom: range.from,
          replacesHistory: true,
          write(db) {
            db.run("DELETE FROM probe_parts");
            db.run("INSERT INTO probe_parts VALUES (0)");
            return undefined;
          },
        };
      },
    };
    const other: RefreshStep = {
      surface: "other",
      async prepare() {
        return () => undefined;
      },
    };
    const model = writer(path, [owner, other]);
    const input = { ...sources, async proveReplica() {} };
    const proof = model.db.query<{ stamp: string | null; core: string | null }, []>(
      `SELECT replica_proof_generation_id AS stamp, replica_recovery_generation_id AS core
       FROM generation`
    );
    const warnings = () =>
      withSelection(model, { scope: { kind: "all" }, window: { hours: 24 } }, ({ receipt }) =>
        receipt.coverage.filter(
          ({ source, state }) => source === "probe history" && state === "unknown"
        )
      );
    const checkpoint = () => surfacePreparation(model.db, "probe");
    const history = () => parts(model.db);
    const observed = (offset: number) => ({ ...range, observedAt: range.observedAt + offset });
    try {
      const seed = await model.refresh(input, range, signal);
      model.db.run("INSERT INTO surface_preparations VALUES ('probe', ?, ?, ?, NULL, NULL)", [
        seed.id,
        seed.observedAt,
        2 * hour,
      ]);
      model.db.run("INSERT INTO surface_replica_reads VALUES ('probe', ?)", [seed.id]);
      expect(history()).toEqual([]);
      expect(warnings()).toEqual([]);
      expect(proof.get()).toEqual({ stamp: expect.stringContaining(seed.id), core: seed.id });
      model.db
        .transaction(() => {
          model.db.run("INSERT INTO probe_parts VALUES (?)", [hour]);
          model.db.run(
            "UPDATE surface_preparations SET complete_from = ? WHERE surface = 'probe'",
            [frontier === "unchanged frontier" ? 2 * hour : null]
          );
        })
        .immediate();
      const inherited = checkpoint();
      expect(inherited?.generation).toBe(seed.id);
      expect(inherited?.completeFrom).toBe(frontier === "unchanged frontier" ? 2 * hour : null);
      expect(history()).toEqual([hour]);
      expect(warnings()).toEqual([expect.objectContaining({ detail: expect.any(String) })]);
      expect(proof.get()).toEqual({ stamp: null, core: seed.id });
      expect(
        model.db.query("SELECT surface FROM surface_replica_reads ORDER BY surface").values()
      ).toEqual([["other"]]);

      const receipt = await model.refresh(input, observed(1), signal);
      expect(checkpoint()).toEqual(inherited);
      expect(history()).toEqual([hour]);
      expect(warnings()).toHaveLength(1);
      expect(surfacePreparation(model.db, "other")?.generation).toBe(receipt.id);

      replacing = "rejected";
      model.db.run(`CREATE TEMP TRIGGER refuse_probe_replacement
        BEFORE UPDATE OF generation_id ON main.surface_preparations
        WHEN NEW.surface = 'probe'
        BEGIN SELECT RAISE(ABORT, 'refused probe replacement'); END`);
      const rejected = await model.refresh(input, observed(2), signal);
      expect(checkpoint()).toMatchObject({
        generation: seed.id,
        completeFrom: inherited?.completeFrom,
      });
      expect(history()).toEqual([hour]);
      expect(warnings()).toHaveLength(1);
      expect(proof.get()).toEqual({ stamp: null, core: rejected.id });

      replacing = "ready";
      model.db.run("DROP TRIGGER refuse_probe_replacement");
      const replacement = await model.refresh(input, observed(3), signal);
      expect(checkpoint()?.generation).toBe(replacement.id);
      expect(history()).toEqual([0]);
      expect(warnings()).toEqual([]);
      expect(proof.get()).toEqual({
        stamp: expect.stringContaining(replacement.id),
        core: replacement.id,
      });
    } finally {
      model.close();
    }
  }
);

test("upgrading saved replica stamps invalidates only Store-backed history owners", async () => {
  const path = join(await directories(), "pre-trigger-history.sqlite");
  const day = 24 * hour;
  const cut = { from: day, to: 3 * day + hour, observedAt: 3 * day + hour, previous: null };
  const member = { host: "fixture-host", sessionId: "fixture-session" };
  const pull = { repo: "example/widgets", number: 7 };
  const store: StoreReader = Object.assign(
    async function* <Row>(sql: string, _params: Params, decode: (row: unknown) => Row) {
      if (sql.includes("FROM events.activity_replica_status_v1"))
        yield decode(readyReplicaProjection);
      else if (sql === cutHostsSql)
        yield decode({
          host: member.host,
          state: "committed",
          loads: 1,
          batch: 1,
          at: 1,
          block: 1,
          hash: "1",
        });
      else if (sql === hostLoadsSql)
        yield decode({ host: member.host, starts: "1", latest: "1", open: 0 });
      else if (sql === pullsQueries.credits)
        yield decode({
          ...pull,
          issueKey: "DEMO-1",
          project: "DEMO",
          terminal: null,
          terminalAt: null,
        });
      else if (sql === pullsQueries.newest) yield decode({ ...pull, newest: null });
      else if (
        !sql.startsWith("/* experiment:tools */") &&
        !sql.startsWith("/* experiment:cost */") &&
        !Object.values(pullsQueries.listed).includes(sql)
      )
        throw new Error(`Unexpected Store read in the migration fixture: ${sql}`);
    },
    { async proveReplica() {} }
  );
  const modules = await loadSurfaceModules();
  const migrations = modules.flatMap((surface) => surface.migrations ?? []);
  const priorPath = process.env.ACTIVITY_DB_PATH;
  process.env.ACTIVITY_DB_PATH = path;
  let historySteps: RefreshStep[];
  try {
    historySteps = modules
      .flatMap((surface) => surface.refresh?.(store) ?? [])
      .filter((step) => step.prepareHistory);
  } finally {
    if (priorPath === undefined) delete process.env.ACTIVITY_DB_PATH;
    else process.env.ACTIVITY_DB_PATH = priorPath;
  }
  const replicaStampsSql = "SELECT surface FROM surface_replica_reads ORDER BY surface";
  const replicaProof = (db: Database) =>
    db
      .query<{ stamp: string | null; core: string | null }, []>(
        `SELECT replica_proof_generation_id AS stamp, replica_recovery_generation_id AS core
         FROM generation`
      )
      .get();
  const storeBackedOwners: string[] = [];
  const committedOwners: string[] = [];
  const before = openModel(path, migrations);
  let seeded: Generation;
  try {
    before.db.run("INSERT INTO timeline_write_cost VALUES (1, ?, 0)", [surfaceStepBudgetMs]);
    seeded = await before.refresh(
      {
        ...sources,
        proveReplica: store.proveReplica,
        async *experiments() {
          yield {
            ...member,
            experimentId: "fixture-exp",
            startedAt: day,
            endedAt: day + hour,
            title: null,
            role: null,
            evidence: "experiment_path",
          };
        },
      },
      cut,
      signal,
      historySteps
    );
    expect(replicaProof(before.db)).toEqual({
      stamp: expect.stringContaining(seeded.id),
      core: seeded.id,
    });
    expect(before.db.query(replicaStampsSql).values()).toEqual(
      historySteps
        .map(({ surface }) => surface)
        .sort()
        .map((surface) => [surface])
    );
    for (const step of historySteps) {
      const part = await step.prepareHistory?.(cut, signal, {
        db: before.db,
        generation: surfaceGenerationRead(before.db, "experiment_memberships"),
        last: surfacePreparation(before.db, step.surface),
        budgetEndsAt: Date.now() + 30_000,
      });
      if (!part || typeof part === "function" || part.proof === undefined)
        throw new Error(`${step.surface} did not prepare history with proof for the saved cut.`);
      if (part.proof === "committed") committedOwners.push(step.surface);
      else storeBackedOwners.push(step.surface);
    }
    expect(storeBackedOwners.length).toBeGreaterThan(0);
    expect(committedOwners.length).toBeGreaterThan(0);
    before.db.run("DROP TRIGGER IF EXISTS revoke_surface_history_proof");
    before.db.run("DROP TRIGGER IF EXISTS mark_surface_history_unverified");
    before.db.run("DROP TRIGGER IF EXISTS retain_unverified_surface_history");
    before.db.run("DROP TABLE IF EXISTS surface_history_unverified");
    before.db.run("DELETE FROM schema_migrations WHERE id = 'core.039'");
  } finally {
    before.close();
  }
  const expectedNotices = storeBackedOwners.sort().map((surface) => `${surface} history`);
  const upgraded = openModel(path, migrations);
  try {
    expect(upgraded.current()).toEqual(seeded);
    expect(replicaProof(upgraded.db)).toEqual({ stamp: null, core: seeded.id });
    expect(upgraded.db.query(replicaStampsSql).values()).toEqual(
      committedOwners.sort().map((surface) => [surface])
    );
    expect(
      withSelection(upgraded, { scope: { kind: "all" }, window: { hours: 24 } }, ({ receipt }) =>
        receipt.coverage
          .filter(({ source, state }) => state === "unknown" && source.endsWith(" history"))
          .map(({ source }) => source)
      )
    ).toEqual(expectedNotices);

    upgraded.db
      .transaction(() => {
        upgraded.db.run("DELETE FROM coverage");
        upgraded.db.run(
          "UPDATE generation SET published_at = published_at + 1, replica_proof_generation_id = ?",
          [`value-parts-v1:${seeded.id}`]
        );
      })
      .immediate();
    expect(
      upgraded.db
        .query("SELECT source FROM coverage WHERE state = 'unknown' ORDER BY source")
        .values()
    ).toEqual(expectedNotices.map((source) => [source]));
    expect(replicaProof(upgraded.db)).toEqual({ stamp: null, core: seeded.id });
  } finally {
    upgraded.close();
  }
});

test.each(["preflight", "postflight", "missing identity"] as const)(
  "Pulls history refuses a missing projection without the serving backend's identity (%s)",
  async (fault) => {
    const pull = { repo: "example/widgets", number: 7 };
    const earlier = hour;
    const path = join(await directories(), "pulls-unpinned-status.sqlite");
    const pin = { "X-ClickHouse-Server-Display-Name": "pulls-history-fixture" };
    let filling = false;
    const historyRequests: string[] = [];
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const sql = String((await request.formData()).get("query")).replaceAll("\r\n", "\n");
        let rows: readonly object[] = [];
        if (sql.includes("FROM events.activity_replica_status_v1")) {
          if (filling) {
            const afterRead = historyRequests.includes("listed");
            historyRequests.push("projection");
            if (afterRead === (fault === "postflight"))
              return new Response("Code: 60. UNKNOWN_TABLE", {
                status: 404,
                headers: {
                  "X-ClickHouse-Exception-Code": "60",
                  ...(fault !== "missing identity" && {
                    "X-ClickHouse-Server-Display-Name": "other-backend",
                  }),
                },
              });
          }
          rows = [readyReplicaProjection];
        } else if (sql.includes("FROM system.replicas"))
          rows = replicaStatusRows(sql, undefined, eventReplicaStatusSources);
        else if (sql === pullsQueries.credits)
          rows = [
            { ...pull, issueKey: "DEMO-1", project: "DEMO", terminal: null, terminalAt: null },
          ];
        else if (sql === pullsQueries.newest) rows = [{ ...pull, newest: earlier }];
        else if (sql === pullsQueries.listed.github) {
          historyRequests.push("listed");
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
              at: earlier,
              mergedAt: null,
              receivedAt: earlier,
            },
          ];
        }
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers: pin });
      },
    });
    const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: upstream.url.href });
    const step = pullsStep(store);
    const model = registerSurfaces(
      [{ migrations: pullsMigrations, refresh: () => [step], routes: () => [] }],
      store
    ).openWriter(path);
    try {
      const initial = await model.refresh(
        { ...sources, proveReplica: store.proveReplica },
        range,
        signal
      );
      expect(surfacePreparation(model.db, "pulls")?.completeFrom).toBe(earlier + 1);
      filling = true;
      await model.fillHistory(Date.now() + 30_000, signal);
      expect(historyRequests).toEqual(
        fault === "postflight" ? ["projection", "listed", "projection"] : ["projection"]
      );
      expect(surfacePreparation(model.db, "pulls")).toMatchObject({
        generation: initial.id,
        completeFrom: earlier + 1,
        historyError: expect.stringContaining(
          fault === "missing identity" ? "missing backend identity" : "backend changed"
        ),
      });
      expect(model.db.query("SELECT history_revision FROM pulls_newest_cut").values()).toEqual([
        [0],
      ]);
      expect(model.db.query("SELECT id FROM pulls_snapshot").values()).toEqual([]);
    } finally {
      model.close();
      await upstream.stop(true);
    }
  }
);

test.each([
  "unknown",
  "absent",
  "raw recovery",
  "raw recovery loses proof",
  "projection-only warning",
  "inherited history",
  "unchecked history",
] as const)(
  "Pulls history with %s uses the checked policy to recover its source rows",
  async (fault) => {
    const rawRecovery = fault === "raw recovery" || fault === "raw recovery loses proof";
    const projectionOnlyWarning = fault === "projection-only warning";
    const inherited = fault === "inherited history";
    const unchecked = fault === "unchecked history";
    let rawUnknown = false;
    let losePostflight = false;
    let fullNewestReads = 0;
    let ownerStatusReads = 0;
    let preparingRecovery = false;
    let retryFromNewest = false;
    const openedAt = hour;
    const reviewedAt = hour + 60_000;
    const pull = { repo: "example/widgets", number: 7 };
    const delivery = {
      ...pull,
      kind: "pr",
      id: "pull-opened",
      action: "opened",
      label: "Fixture pull request",
      outcome: "open",
      revision: "fixture-head",
      reason: "",
      at: openedAt,
      mergedAt: null,
      receivedAt: openedAt,
    };
    let projection: "ready" | "unknown" | "absent" = rawRecovery ? "absent" : "ready";
    let reviewVisible = fault === "absent" || inherited || unchecked;
    const headers = { "X-ClickHouse-Server-Display-Name": "pulls-history-fixture" };
    const path = join(await directories(), "pulls-projection.sqlite");
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const sql = String((await request.formData()).get("query")).replaceAll("\r\n", "\n");
        let rows: readonly object[] = [];
        if (sql.includes("FROM events.activity_replica_status_v1")) {
          if (projection === "absent")
            return new Response("Code: 60. UNKNOWN_TABLE", {
              status: 404,
              headers: { ...headers, "X-ClickHouse-Exception-Code": "60" },
            });
          rows = [{ ...readyReplicaProjection, github_ci: projection }];
        } else if (sql.includes("FROM system.replicas")) {
          if (sql.includes("'github_deliveries'")) ownerStatusReads++;
          rows = replicaStatusRows(
            sql,
            (table): Readonly<Record<string, number>> =>
              table === "events.github_deliveries" &&
              (rawUnknown || (losePostflight && retryFromNewest))
                ? { log_pointer: 0, log_max_index: 0 }
                : {},
            eventReplicaStatusSources.filter((table) => table !== "events.session_invalidations")
          );
        } else if (sql === pullsQueries.credits)
          rows = [
            { ...pull, issueKey: "DEMO-1", project: "DEMO", terminal: null, terminalAt: null },
          ];
        else if (sql === pullsQueries.newest) {
          fullNewestReads++;
          if (preparingRecovery) retryFromNewest = true;
          rows = [{ ...pull, newest: reviewedAt }];
        } else if (sql === pullsQueries.listed.github)
          rows = reviewVisible
            ? [
                delivery,
                {
                  ...delivery,
                  kind: "review",
                  id: "6021",
                  action: "submitted",
                  label: "Reviewer",
                  outcome: "approved",
                  at: reviewedAt,
                  receivedAt: reviewedAt,
                },
              ]
            : [delivery];
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
      },
    });
    const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: upstream.url.href });
    const step = pullsStep(unchecked ? store.bind(undefined) : store);
    const model = registerSurfaces(
      [{ migrations: pullsMigrations, refresh: () => [step], routes: () => [] }],
      store
    ).openWriter(path);
    const snapshot = () => model.db.query("SELECT id FROM pulls_snapshot").values();
    const reviews = () =>
      model.db.query("SELECT id FROM pulls_event WHERE kind = 'review'").values();
    const loaded = model.db.query("SELECT repo, number FROM pulls_load ORDER BY repo, number");
    const proof = model.db.query<{ stamp: string | null }, []>(
      "SELECT replica_proof_generation_id AS stamp FROM generation"
    );
    const warnings = () =>
      withSelection(model, { scope: { kind: "all" }, window: { hours: 24 } }, ({ receipt }) =>
        receipt.coverage.filter(({ detail }) => detail === replicaStatusUnavailable)
      );
    const input = { ...sources, proveReplica: store.proveReplica };
    const historyNotices = () =>
      model.db
        .query("SELECT source FROM replica_coverage_notices WHERE surface = 'pulls'")
        .values();
    try {
      const initial = await model.refresh(input, range, signal);
      expect(surfacePreparation(model.db, "pulls")?.completeFrom).toBe(reviewedAt + 1);
      expect(proof.get()).toEqual({
        stamp: rawRecovery ? null : expect.stringContaining(initial.id),
      });
      expect(snapshot()).toEqual([]);
      expect(loaded.values()).toEqual([]);

      if (inherited)
        model.db.run(
          "UPDATE surface_preparations SET complete_from = complete_from WHERE surface = 'pulls'"
        );
      if (rawRecovery || fault === "absent") projection = "absent";
      else if (fault === "unknown" || projectionOnlyWarning) projection = "unknown";
      rawUnknown = rawRecovery;
      await model.fillHistory(Date.now() + 30_000, signal);
      if (fault === "absent" || inherited || unchecked) {
        expect(surfacePreparation(model.db, "pulls")?.completeFrom).toBeNull();
        expect(snapshot()).toEqual([["pull-opened"]]);
        expect(loaded.values()).toEqual([[pull.repo, pull.number]]);
      } else {
        expect(surfacePreparation(model.db, "pulls")?.completeFrom).toBe(reviewedAt + 1);
        expect(snapshot()).toEqual([]);
        expect(loaded.values()).toEqual([]);
      }
      if (fault === "absent") {
        expect(reviews()).toEqual([["review:6021"]]);
        expect(warnings()).toEqual([]);
        expect(proof.get()).toEqual({ stamp: expect.stringContaining(initial.id) });
        return;
      }
      if (inherited || unchecked) {
        expect(reviews()).toEqual([["review:6021"]]);
        expect(proof.get()).toEqual({ stamp: null });
        expect(model.db.query("SELECT surface FROM surface_replica_reads").values()).toEqual([]);
        expect(
          withSelection(model, { scope: { kind: "all" }, window: { hours: 24 } }, ({ receipt }) =>
            receipt.coverage.find(({ source }) => source === "pulls history")
          )
        ).toMatchObject({ state: "unknown", detail: expect.any(String) });
        return;
      }

      expect(reviews()).toEqual([]);
      expect(proof.get()).toEqual({ stamp: null });
      expect(warnings()).toContainEqual({
        source: "events.github_deliveries",
        host: null,
        through: null,
        state: "unknown",
        detail: replicaStatusUnavailable,
      });

      projection = rawRecovery || projectionOnlyWarning ? "absent" : "ready";
      reviewVisible = true;
      if (rawRecovery) {
        const checkpoint = surfacePreparation(model.db, "pulls");
        expect(historyNotices()).toEqual([["events.github_deliveries"]]);
        if (fault === "raw recovery loses proof") {
          rawUnknown = false;
          losePostflight = true;
          preparingRecovery = true;
          await model.refresh(input, { ...range, observedAt: range.observedAt + 1 }, signal);
          expect(fullNewestReads).toBe(2);
          expect(surfacePreparation(model.db, "pulls")).toMatchObject({
            generation: checkpoint?.generation,
            completeFrom: reviewedAt + 1,
          });
          expect(reviews()).toEqual([]);
          expect(historyNotices()).toEqual([["events.github_deliveries"]]);
        }
        rawUnknown = false;
        losePostflight = false;
      }
      const next = await model.refresh(
        input,
        { ...range, observedAt: range.observedAt + 2 },
        signal
      );
      expect(surfacePreparation(model.db, "pulls")?.completeFrom).toBe(reviewedAt + 1);
      await model.fillHistory(Date.now() + 30_000, signal);
      expect(surfacePreparation(model.db, "pulls")).toMatchObject({
        generation: next.id,
        completeFrom: null,
      });
      expect(loaded.values()).toEqual([[pull.repo, pull.number]]);
      expect(reviews()).toEqual([["review:6021"]]);
      if (rawRecovery || projectionOnlyWarning) {
        expect(historyNotices()).toEqual(projectionOnlyWarning ? [["events.ci_markers"]] : []);
        expect(proof.get()).toEqual({ stamp: null });
        expect(
          model.db
            .query("SELECT surface FROM replica_pending_reads WHERE source = ? ORDER BY surface")
            .values("events.github_deliveries")
        ).toEqual([[""], ["pulls"]]);
        const settledStatusReads = ownerStatusReads;
        const settledFullReads = fullNewestReads;
        await model.refresh(input, { ...range, observedAt: range.observedAt + 3 }, signal);
        expect(ownerStatusReads).toBe(settledStatusReads + (projectionOnlyWarning ? 2 : 0));
        expect(fullNewestReads).toBe(settledFullReads);
      } else {
        expect(warnings()).toEqual([]);
        expect(proof.get()).toEqual({ stamp: expect.stringContaining(next.id) });
      }
    } finally {
      model.close();
      await upstream.stop(true);
    }
  }
);

test.each(["experiment", "pulls"] as const)(
  "%s history keeps a refused part pending and publishes a verified retry atomically",
  async (surface) => {
    const day = 24 * hour;
    const window = { from: day, to: 3 * day + hour, observedAt: 3 * day + hour };
    const earlierHour = day + 12 * hour;
    const replacementHour = 2 * day + 12 * hour;
    const member = { host: "fixture-host", sessionId: "fixture-session" };
    const pull = { repo: "example/widgets", number: 7 };
    const notice = replicaStatusUnavailable;
    const unavailable = new Set(
      surface === "experiment"
        ? ["transcripts.resets"]
        : ["events.ci_jobs", "events.github_deliveries"]
    );
    const statusTables = eventReplicaStatusSources.filter(
      (table) => table !== "events.session_invalidations"
    );
    const path = join(await directories(), "replica-history.sqlite");
    let filling = false;
    let replacing = false;
    const healthyCheckpoints: (number | null)[] = [];
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        let rows: readonly object[] = [];
        if (sql.includes("FROM events.activity_replica_status_v1")) rows = [readyReplicaProjection];
        else if (sql.includes("FROM system.replicas"))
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
        else if (sql.startsWith("/* experiment:tool-cut */")) rows = [{ rows: 0 }];
        else if (
          sql.startsWith("/* experiment:tools */") ||
          sql.startsWith("/* experiment:cost */")
        ) {
          const from = Number(form.get("param_from"));
          const to = Number(form.get("param_to"));
          const hour = replacing ? replacementHour : earlierHour;
          const ms = replacing ? 4500 : 2500;
          const usd = replacing ? 4.5 : 2.5;
          if (from <= hour && hour < to)
            rows = sql.startsWith("/* experiment:tools */")
              ? [{ ...member, hour, class: "git", ms, calls: 1, slices: [[0, ms, 1]] }]
              : [{ ...member, hour, usd, unpriced: 0, points: [[0, usd]] }];
          if (replacing && from <= earlierHour && earlierHour < to)
            rows = [
              ...rows,
              sql.startsWith("/* experiment:tools */")
                ? {
                    ...member,
                    hour: earlierHour,
                    class: "git",
                    ms: 1500,
                    calls: 1,
                    slices: [[0, 1500, 1]],
                  }
                : { ...member, hour: earlierHour, usd: 1.5, unpriced: 0, points: [[0, 1.5]] },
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
            {
              surface: "healthy",
              async prepare(_cut, _signal, { last }) {
                healthyCheckpoints.push(last?.observedAt ?? null);
                return () => undefined;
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
    const expectedNotices = [...unavailable].map((source) => [source, "unknown", notice]);
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const initial = await model.refresh(input, window, signal);
      const before = surfacePreparation(model.db, surface);
      expect(before?.completeFrom).toBeGreaterThan(window.from);
      expect(stamps.get()).toEqual({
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
      await model.fillHistory(Date.now() + 30_000, signal);
      expect(surfacePreparation(model.db, surface)).toMatchObject({
        generation: initial.id,
        observedAt: window.observedAt,
        completeFrom: before?.completeFrom,
      });
      expect(data.values()).toEqual([]);
      expect(notices.values(notice)).toEqual(expectedNotices);
      expect(stamps.get()).toEqual({ proof: null, readCheckpoint: initial.id });

      filling = false;
      errors.mockClear();
      const next = { ...window, to: window.to + 60_000, observedAt: window.observedAt + 60_000 };
      model.db.run(`CREATE TEMP TRIGGER refuse_replacement
        BEFORE UPDATE ON main.surface_preparations
        WHEN NEW.surface = '${surface}' AND NEW.generation_id <> OLD.generation_id
        BEGIN SELECT RAISE(ABORT, 'history replacement write refused'); END`);
      replacing = true;
      const refreshed = await model.refresh(input, next, signal);
      expect(data.values()).toEqual([]);
      expect(notices.values(notice)).toEqual(expectedNotices);
      expect(stamps.get()).toEqual({ proof: null, readCheckpoint: refreshed.id });
      if (surface === "experiment") {
        expect(model.db.query("SELECT hour, usd FROM experiment_cost_hours").values()).toEqual([]);
        expect(model.db.query("SELECT hour, slices FROM experiment_tool_slices").values()).toEqual(
          []
        );
        expect(model.db.query("SELECT hour, points FROM experiment_cost_points").values()).toEqual(
          []
        );
      }
      expect(surfacePreparation(model.db, surface)).toMatchObject({
        generation: initial.id,
        observedAt: window.observedAt,
        completeFrom: before?.completeFrom,
        failedAt: next.observedAt,
      });
      expect(healthyCheckpoints).toEqual([null, window.observedAt]);
      expect(errors.mock.calls.map(([, cause]) => cause)).toEqual([
        expect.objectContaining({ message: "history replacement write refused" }),
      ]);

      model.db.run("DROP TRIGGER refuse_replacement");
      const rebuilt = await model.refresh(input, next, signal);
      expect(healthyCheckpoints).toEqual([null, window.observedAt, next.observedAt]);
      const rebuiltCheckpoint = {
        generation: rebuilt.id,
        observedAt: next.observedAt,
        completeFrom: surface === "experiment" ? 2 * day : earlierHour + 1,
        failedAt: null,
      };
      expect(surfacePreparation(model.db, surface)).toMatchObject(rebuiltCheckpoint);
      expect(notices.values(notice)).toEqual([]);

      const beforeHistoryRows = data.values();
      const beforeHistoryStamps = stamps.get();
      const historyStatus = model.db.query<
        { failed_waits: number; reason: string | null },
        [string]
      >("SELECT failed_waits, reason FROM surface_history_status WHERE surface = ?");
      const failedWaits = historyStatus.get(surface)?.failed_waits ?? 0;
      const earlierRow =
        surface === "experiment"
          ? `hour = ${earlierHour} AND ms = 1500`
          : `number = ${pull.number} AND title = 'Fixture pull request'`;
      model.db.run(`CREATE TEMP TRIGGER refuse_history_checkpoint
        AFTER UPDATE OF complete_from ON main.surface_preparations
        WHEN NEW.surface = '${surface}' AND NEW.complete_from IS NULL
        BEGIN
          SELECT CASE
            WHEN NOT EXISTS (SELECT 1 FROM ${dataTable} WHERE ${earlierRow})
            THEN RAISE(ABORT, 'history results were missing at the checkpoint')
            ELSE RAISE(ABORT, 'history fixture refused the completed checkpoint')
          END;
        END`);
      errors.mockClear();
      await model.fillHistory(Date.now() + 30_000, signal);
      expect(errors.mock.calls.map(([, cause]) => cause)).toEqual([
        expect.objectContaining({ message: "history fixture refused the completed checkpoint" }),
      ]);
      expect(historyStatus.get(surface)).toMatchObject({
        failed_waits: failedWaits + 1,
        reason: expect.any(String),
      });
      expect(surfacePreparation(model.db, surface)).toMatchObject(rebuiltCheckpoint);
      expect(data.values()).toEqual(beforeHistoryRows);
      expect(notices.values(notice)).toEqual([]);
      expect(stamps.get()).toEqual(beforeHistoryStamps);

      model.db.run("DROP TRIGGER refuse_history_checkpoint");
      errors.mockClear();
      if (surface === "experiment") {
        const costs = model.db.query("SELECT hour, usd FROM experiment_cost_hours ORDER BY hour");
        const slices = model.db.query(
          "SELECT hour, slices FROM experiment_tool_slices ORDER BY hour"
        );
        const points = model.db.query(
          "SELECT hour, points FROM experiment_cost_points ORDER BY hour"
        );
        expect(data.values()).toEqual([[replacementHour, 4500]]);
        expect(costs.values()).toEqual([[replacementHour, 4.5]]);
        expect(slices.values()).toEqual([[replacementHour, "[[0,4500,1]]"]]);
        expect(points.values()).toEqual([[replacementHour, "[[0,4.5]]"]]);
        await model.fillHistory(Date.now() + 30_000, signal);
        expect(data.values()).toEqual([
          [earlierHour, 1500],
          [replacementHour, 4500],
        ]);
        expect(costs.values()).toEqual([
          [earlierHour, 1.5],
          [replacementHour, 4.5],
        ]);
        expect(slices.values()).toEqual([
          [earlierHour, "[[0,1500,1]]"],
          [replacementHour, "[[0,4500,1]]"],
        ]);
        expect(points.values()).toEqual([
          [earlierHour, "[[0,1.5]]"],
          [replacementHour, "[[0,4.5]]"],
        ]);
      } else {
        expect(data.values()).toEqual([]);
        await model.fillHistory(Date.now() + 30_000, signal);
        expect(data.values()).toEqual([[7, "Fixture pull request"]]);
      }
      expect(errors.mock.calls).toEqual([]);
      expect(surfacePreparation(model.db, surface)?.completeFrom).toBeNull();
      expect(stamps.get()).toEqual({
        proof: expect.stringContaining(rebuilt.id),
        readCheckpoint: rebuilt.id,
      });
    } finally {
      errors.mockRestore();
      model.close();
      await upstream.stop(true);
    }
  }
);

test.each([
  ["an earlier frontier", hour],
  ["completion", null],
] as const)(
  "history with unavailable replica proof keeps the certified frontier when it proposes %s",
  async (_case, proposedFrontier) => {
    const path = join(await directories(), "unavailable-history.sqlite");
    const source = "events.github_deliveries";
    const checkpoints: (number | null | undefined)[] = [];
    let ready = false;
    const step: RefreshStep = {
      surface: "probe",
      async prepare() {
        return initialPart();
      },
      async prepareHistory(_cut, _signal, { db, last }) {
        checkpoints.push(last?.completeFrom);
        if (!ready && checkpoints.length > 1) return null;
        if (db.query("SELECT at FROM probe_pending").get() === null) return null;
        return {
          completeFrom: proposedFrontier,
          proof: { unavailable: ready ? [] : [source] },
          write(db) {
            db.run("DELETE FROM probe_pending WHERE at = ?", [hour]);
            db.run("INSERT INTO probe_parts VALUES (?)", [hour]);
            return undefined;
          },
        };
      },
    };
    const model = writer(path, [step]);
    const reader = openReadModel(path, { preload: false });
    const checkpoint = () => surfacePreparation(reader.db, "probe");
    const pending = () => reader.db.query("SELECT at FROM probe_pending").values();
    const warning = () =>
      withSelection(reader, { scope: { kind: "all" }, window: { hours: 24 } }, ({ receipt }) =>
        receipt.coverage.find((row) => row.source === source)
      );
    const proof = reader.db.query<{ stamp: string | null }, []>(
      "SELECT replica_proof_generation_id AS stamp FROM generation"
    );
    try {
      model.db.run("CREATE TABLE probe_pending (at INTEGER PRIMARY KEY) STRICT");
      model.db.run("INSERT INTO probe_pending VALUES (?)", [hour]);
      const initial = await model.refresh({ ...sources, async proveReplica() {} }, range, signal);
      expect(checkpoint()).toMatchObject({ generation: initial.id, completeFrom: 2 * hour });
      expect(parts(reader.db)).toEqual([2 * hour]);
      expect(pending()).toEqual([[hour]]);
      expect(warning()).toBeUndefined();
      expect(proof.get()?.stamp).toEqual(expect.stringContaining(initial.id));

      await model.fillHistory(Date.now() + 30_000, signal);
      expect({
        frontier: checkpoint()?.completeFrom,
        parts: parts(reader.db),
        pending: pending(),
        attempts: checkpoints,
      }).toEqual({
        frontier: 2 * hour,
        parts: [2 * hour],
        pending: [[hour]],
        attempts: [2 * hour],
      });
      expect(reader.current()).toEqual(initial);
      expect(warning()).toMatchObject({ state: "unknown", detail: replicaStatusUnavailable });
      expect(proof.get()?.stamp).toBeNull();

      ready = true;
      await model.fillHistory(Date.now() + 30_000, signal);
      expect(checkpoints).toEqual(
        proposedFrontier === null ? [2 * hour, 2 * hour] : [2 * hour, 2 * hour, hour]
      );
      expect(checkpoint()).toMatchObject({
        generation: initial.id,
        completeFrom: proposedFrontier,
      });
      expect(parts(reader.db)).toEqual([hour, 2 * hour]);
      expect(pending()).toEqual([]);
      expect(reader.current()).toEqual(initial);
      expect(warning()).toMatchObject({ state: "unknown", detail: replicaStatusUnavailable });
      expect(proof.get()?.stamp).toBeNull();
    } finally {
      reader.close();
      model.close();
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
