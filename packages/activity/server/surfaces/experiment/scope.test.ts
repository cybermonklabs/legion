import { expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { apiRoutes } from "../../../shared/routes";
import { callerHeader, createHandler } from "../../http";
import { openModel, surfacePreparation } from "../../model";
import { cutHostsSql } from "../../sources/cut-guard";
import type { ExperimentMembership } from "../../sources/experiments";
import {
  HostCoverageError,
  openLoadReason,
  type Params,
  type StoreReader,
} from "../../sources/store";
import { readyReplicaProjection } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { migrations as pullsMigrations } from "../pulls/schema";
import { type Experiment, experimentSchema, toolCostCoverageSource } from "./contract";
import { routes as experimentRoutes, migrations } from "./index";
import { hostLoadsSql, refresh } from "./storage";

const cut = {
  from: Date.parse("2026-12-27T06:00:00Z"),
  to: Date.parse("2026-12-27T07:00:00Z"),
  observedAt: Date.parse("2026-12-27T07:15:00Z"),
};
const members: ExperimentMembership[] = [
  ["host-a", "session-a", "trial-a"],
  ["host-b", "session-b", "trial-b"],
].map(([host, sessionId, experimentId]) => ({
  host: host as string,
  sessionId: sessionId as string,
  experimentId: experimentId as string,
  title: null,
  role: null,
  startedAt: cut.from,
  endedAt: cut.to,
  evidence: "experiment_path" as const,
}));

function sources(population = members): Sources {
  return {
    async *issues() {},
    async *memberships() {},
    async *experiments() {
      yield* population;
    },
    async *transcriptSpans() {
      for (const { host, sessionId, startedAt, endedAt } of population)
        if (endedAt !== null) yield { host, sessionId, from: startedAt, to: endedAt };
    },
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

const toolMs = (item: Experiment) =>
  item.tools.state === "costed" ? (item.tools.classes[0]?.ms ?? null) : null;

test.each(["before", "after", "core"] as const)(
  "Round 06 holds only selected hosts when the load appears at the %s check",
  async (fence) => {
    let phase: "baseline" | "open" | "recovered" = "baseline";
    let toolReads = 0;
    const store: StoreReader = async function* <T>(
      sql: string,
      params: Params,
      decode: (row: unknown) => T
    ) {
      const hosts = (params.hosts as string[] | undefined) ?? [];
      if (sql === cutHostsSql) {
        for (const host of hosts)
          yield decode({
            host,
            state: "committed",
            loads: 1,
            batch: 1,
            at: 1,
            block: 1,
            hash: "1",
          });
        if (phase === "open" && (fence === "before" || toolReads > 1) && hosts.includes("host-b"))
          yield decode({
            host: "host-b",
            state: "open",
            loads: 1,
            batch: 2,
            at: 2,
            block: 0,
            hash: "",
          });
        return;
      }
      if (sql === hostLoadsSql) return;
      if (sql.includes("FROM events.activity_replica_status_v1")) {
        yield decode(readyReplicaProjection);
        return;
      }
      if (sql.startsWith("/* experiment:tool-cut */")) {
        if (
          phase === "open" &&
          hosts.includes("host-b") &&
          (fence === "before" || fence === "core" || toolReads > 1)
        )
          throw new Error("The selected host has an open load.");
        yield decode({ rows: 0 });
        return;
      }
      if (sql.startsWith("/* experiment:tools */")) {
        toolReads += 1;
        for (const { host, sessionId } of members) {
          if (!hosts.includes(host)) continue;
          const ms =
            phase === "baseline"
              ? host === "host-a"
                ? 1500
                : 3500
              : host === "host-a"
                ? 2500
                : 4500;
          yield decode({
            host,
            sessionId,
            hour: cut.from,
            class: "git",
            ms,
            calls: 1,
            slices: [[0, ms, 1]],
          });
        }
        return;
      }
      if (sql.startsWith("/* experiment:cost */")) {
        for (const { host, sessionId } of members) {
          if (!hosts.includes(host)) continue;
          const usd =
            phase === "baseline"
              ? host === "host-a"
                ? 2.75
                : 4.5
              : host === "host-a"
                ? 3.75
                : 5.5;
          yield decode({ host, sessionId, hour: cut.from, usd, unpriced: 0, points: [[0, usd]] });
        }
        return;
      }
      throw new Error(`Unexpected Experiment read: ${sql.slice(0, 60)}`);
    };
    const model = openModel(":memory:", [...migrations, ...pullsMigrations]);
    const handle = createHandler(experimentRoutes({ model, store }));
    const api = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        return handle(
          new Request(request.url, { headers: { [callerHeader]: "fixture@example.test" } })
        );
      },
    });
    const read = async (...experiments: string[]) => {
      const query = new URLSearchParams({
        from: new Date(cut.from).toISOString(),
        to: new Date(cut.to).toISOString(),
      });
      for (const experiment of experiments) query.append("experiment", experiment);
      const reply = await fetch(new URL(`${apiRoutes.experiment}?${query}`, api.url));
      expect(reply.status).toBe(200);
      return experimentSchema.parse(await reply.json());
    };
    const readAll = () =>
      Promise.all([read("trial-a"), read("trial-b"), read("trial-a", "trial-b")]);
    const values = (rows: Experiment[]) =>
      rows.map((row) => ({
        ms: toolMs(row),
        usd: row.cost?.usd ?? null,
      }));
    const steps = refresh(store, { openLoadWait: null });
    const signal = new AbortController().signal;
    try {
      const initial = await model.refresh(sources(), cut, signal, steps);
      const before = await readAll();
      phase = "open";
      const older = { ...cut, from: cut.from - 3_600_000, observedAt: cut.observedAt + 1 };
      if (fence === "core") {
        const refused = sources();
        refused.experiments = () => {
          throw new HostCoverageError([
            { host: "host-a", status: "generation_changed" },
            { host: "host-b", status: "open_load" },
          ]);
        };
        await expect(model.refresh(refused, older, signal, steps)).rejects.toThrow();
      } else {
        await model.refresh(sources(), older, signal, steps);
      }
      const held = await readAll();
      const heldPreparation = surfacePreparation(model.db, "experiment");
      const savedRefusal = model.db
        .query<[string, string, number, string], []>(
          "SELECT kind, generation_id, observed_at, refusals FROM experiment_read_refusals"
        )
        .values()[0];
      if (!savedRefusal) throw new Error("The refused read recorded no scoped evidence.");
      const refusedReads = toolReads;
      phase = "recovered";
      await model.refresh(sources(), { ...older, observedAt: older.observedAt + 1 }, signal, steps);
      const recovered = await readAll();
      expect(values(before)).toEqual([
        { ms: 1500, usd: 2.75 },
        { ms: 3500, usd: 4.5 },
        { ms: 5000, usd: 7.25 },
      ]);
      expect(values(recovered)).toEqual([
        { ms: 2500, usd: 3.75 },
        { ms: 4500, usd: 5.5 },
        { ms: 7000, usd: 9.25 },
      ]);
      expect(refusedReads).toBe(fence === "after" ? 2 : 1);
      expect(heldPreparation?.generation).toBe(initial.id);
      expect(values(held)).toEqual([
        { ms: 1500, usd: 2.75 },
        { ms: null, usd: null },
        { ms: null, usd: null },
      ]);
      expect(held[0]?.tools).toEqual(before[0]?.tools);
      expect(
        held[0]?.receipt.coverage.find(({ source }) => source === toolCostCoverageSource)
      ).toBeUndefined();
      expect(
        held[1]?.receipt.coverage.find(({ source }) => source === toolCostCoverageSource)
      ).toMatchObject({
        state: "unknown",
        through: "2026-12-27T07:00:00.000Z",
        detail: expect.any(String),
      });
      expect(surfacePreparation(model.db, "experiment")?.completeFrom).toBe(
        heldPreparation?.completeFrom
      );
      expect(
        recovered[1]?.receipt.coverage.find(({ source }) => source === toolCostCoverageSource)
      ).toBeUndefined();
      model.db.run(
        "INSERT OR REPLACE INTO experiment_read_refusals VALUES (?, ?, ?, ?)",
        savedRefusal
      );
      expect(values(await readAll())).toEqual(values(recovered));
      model.db.run("DELETE FROM experiment_read_refusals");
      model.db.run("UPDATE surface_preparations SET reason = ? WHERE surface = 'experiment'", [
        openLoadReason,
      ]);
      const legacy = await readAll();
      expect(values(legacy)).toEqual(recovered.map(() => ({ ms: null, usd: null })));
      expect(legacy[0]?.receipt.window).toEqual(recovered[0]?.receipt.window);
      await model.refresh(
        sources(),
        {
          ...older,
          from: older.from - 3_600_000,
          observedAt: older.observedAt + 2,
        },
        signal,
        steps
      );
      expect(values(await readAll())).toEqual(values(recovered));
      expect(held[0]?.receipt.window).toEqual(before[0]?.receipt.window);
    } finally {
      model.close();
      await api.stop(true);
    }
  }
);

// A busy shared disk must not set the time of a row that writes SQLite files.
// Each row makes its folders in one folder of the file, which is removed once after the last
// row: each removal starts a process, and one after each row took seconds of the file's time.
const directoriesRoot = temporaryDirectory("experiment-history-scope", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
const directories = (suffix?: string) => mkdtempSync(join(directoriesRoot, `${suffix ?? "row"}-`));

test.each([false, true])(
  "an earlier Experiment history refusal keeps newer served values (after progress: %s)",
  async (afterProgress) => {
    const historyHour = Date.parse("2026-12-25T23:00:00Z");
    const failedCut = { ...cut, from: cut.from - 3 * 24 * 3_600_000 };
    const historySources = sources(
      members.map((member) => ({ ...member, startedAt: failedCut.from }))
    );
    let historyReads = 0;
    let historyOpened = false;
    const store: StoreReader = async function* <T>(
      sql: string,
      params: Params,
      decode: (row: unknown) => T
    ) {
      const hosts = (params.hosts as string[] | undefined) ?? [];
      if (sql === cutHostsSql) {
        for (const host of hosts)
          yield decode({
            host,
            state: "committed",
            loads: 1,
            batch: 1,
            at: 1,
            block: 1,
            hash: "1",
          });
        if (historyOpened && (!afterProgress || historyReads >= 2) && hosts.includes("host-b"))
          yield decode({
            host: "host-b",
            state: "open",
            loads: 1,
            batch: 2,
            at: 2,
            block: 0,
            hash: "",
          });
        return;
      }
      if (sql === hostLoadsSql || sql.startsWith("/* experiment:changes */")) return;
      if (sql.includes("FROM events.activity_replica_status_v1")) {
        yield decode(readyReplicaProjection);
        return;
      }
      if (sql.startsWith("/* experiment:tool-cut */")) {
        yield decode({ rows: 0 });
        return;
      }
      const tools = sql.startsWith("/* experiment:tools */");
      if (!tools && !sql.startsWith("/* experiment:cost */"))
        throw new Error(`Unexpected read: ${sql.slice(0, 60)}`);
      if (tools && historyOpened) historyReads++;
      for (const { host, sessionId } of members) {
        if (!hosts.includes(host)) continue;
        for (const hour of [cut.from, historyHour]) {
          if (hour < Number(params.from) || hour >= Number(params.to)) continue;
          const ms = host === "host-a" ? 1500 : 3500;
          const usd = host === "host-a" ? 2.75 : 4.5;
          yield decode(
            tools
              ? { host, sessionId, hour, class: "git", ms, calls: 1, slices: [[0, ms, 1]] }
              : { host, sessionId, hour, usd, unpriced: 0, points: [[0, usd]] }
          );
        }
      }
    };
    const model = registerSurfaces(
      [
        {
          migrations: [...migrations, ...pullsMigrations],
          refresh: (reader) => refresh(reader, { openLoadWait: null }),
          routes: () => [],
        },
      ],
      store
    ).openWriter(join(await directories(), "model.sqlite"));
    const handle = createHandler(experimentRoutes({ model, store }));
    const read = async (from = cut.from, ...experiments: string[]) => {
      const params = new URLSearchParams({
        from: new Date(from).toISOString(),
        to: new Date(cut.to).toISOString(),
      });
      for (const id of experiments.length ? experiments : ["trial-a", "trial-b"])
        params.append("experiment", id);
      const response = await handle(
        new Request(`http://localhost${apiRoutes.experiment}?${params}`, {
          headers: { [callerHeader]: "fixture@example.test" },
        })
      );
      expect(response.status).toBe(200);
      return experimentSchema.parse(await response.json());
    };
    try {
      const signal = new AbortController().signal;
      await model.refresh(historySources, failedCut, signal);
      const before = await read();
      expect(toolMs(before)).toBe(5000);
      expect(before.cost?.usd).toBe(7.25);
      const preparation = surfacePreparation(model.db, "experiment");
      expect(preparation?.completeFrom).toBe(Date.parse("2026-12-26T00:00:00Z"));

      historyOpened = true;
      await model.fillHistory(Date.now() + 5000, signal);
      const after = await read();
      const held = surfacePreparation(model.db, "experiment");
      expect(held?.generation).toBe(preparation?.generation);
      expect(held?.completeFrom).toBe(
        Date.parse(afterProgress ? "2026-12-25T00:00:00Z" : "2026-12-26T00:00:00Z")
      );
      expect(historyReads).toBe(afterProgress ? 2 : 0);
      expect(after.tools).toEqual(before.tools);
      expect(after.cost).toEqual(before.cost);
      expect(held?.historyError).toEqual(expect.any(String));
      const details = (answer: Experiment) =>
        answer.receipt.coverage.filter(({ source }) => source === toolCostCoverageSource);
      expect(details(after)).toEqual([]);
      if (held?.completeFrom == null) throw new Error("The refused history became complete.");
      const covered = await read(held.completeFrom, "trial-b");
      expect(details(covered)).toEqual([]);
      expect(toolMs(covered)).toBe(afterProgress ? 7000 : 3500);
      expect(covered.cost?.usd).toBe(afterProgress ? 9 : 4.5);
      expect(details(await read(failedCut.from, "trial-a"))).toEqual([]);
      const wide = await read(failedCut.from, "trial-b");
      expect(details(wide)).toMatchObject([{ state: "partial", detail: expect.any(String) }]);
      expect(wide.tools).toEqual({
        state: "partial",
        from: new Date(held.completeFrom).toISOString(),
        through: "2026-12-27T07:00:00.000Z",
        reason: expect.any(String),
      });
      expect(wide.cost).toBeNull();
      historyOpened = false;
      await model.refresh(
        historySources,
        { ...failedCut, observedAt: failedCut.observedAt + 1 },
        signal
      );
      expect(details(await read(failedCut.from, "trial-b"))).toEqual(details(wide));
      expect(surfacePreparation(model.db, "experiment")?.completeFrom).toBe(held.completeFrom);
      await model.fillHistory(Date.now() + 5000, signal);
      const recovered = await read(failedCut.from, "trial-b");
      expect(details(recovered)).toEqual([]);
      expect(toolMs(recovered)).toBe(7000);
      expect(recovered.cost?.usd).toBe(9);
      expect(surfacePreparation(model.db, "experiment")?.completeFrom).toBeNull();
    } finally {
      model.close();
    }
  }
);
