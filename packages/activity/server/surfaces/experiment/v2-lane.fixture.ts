import { afterEach } from "bun:test";
import { existsSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { z } from "zod";
import { defineRoute, type Route } from "../../http";
import { openReadModel } from "../../model";
import {
  type ReadLane,
  type ReadPool,
  type ReadPoolOptions,
  serveReads,
  startReadPool,
} from "../../read-pool";
import { fixtureRoutes } from "../../read-pool.fixture";
import type { StoreReader } from "../../sources/store";
import { routes } from "./index";
import { verifyingStore } from "./v2-tools.fixture";

/**
 * `database`: the read model each worker opens. `holdMs`: how long each store read holds its
 * worker's event loop before `verifyingStore` answers it. Each holding worker writes
 * `held-<pid>` in `directory` when the hold starts.
 */
export type LaneConfig = { directory: string; database: string; holdMs: number };

/** Holds the event loop for `ms`; returns its spins, so the loop is not dead code. */
function hold(ms: number): number {
  const end = performance.now() + ms;
  let spins = 0;
  while (performance.now() < end) spins++;
  return spins;
}

/**
 * A store that holds the event loop, as a real-size read of the read model does after the store
 * answers: a test cannot build a model of that size, and the pool sees only a busy worker.
 */
function holdingStore({ directory, holdMs }: LaneConfig): StoreReader {
  return async function* (sql, params, decode, signal) {
    writeFileSync(join(directory, `held-${process.pid}`), "");
    hold(holdMs);
    yield* verifyingStore(sql, params, decode, signal);
  };
}

/**
 * A store read that waits, without holding its worker's event loop, until `release-<id>` exists
 * in `directory`, so a test decides when it ends instead of racing a timer. It writes
 * `reading-<id>-<pid>` when it starts.
 */
function releasedStoreRoute(directory: string): Route {
  return defineRoute({
    path: "/api/fixture/released-store",
    readsStore: true,
    parameters: [{ name: "id", required: true, description: "Name of this read." }],
    schema: z.strictObject({ pid: z.int() }),
    async handle({ url, signal }) {
      const id = url.searchParams.get("id");
      writeFileSync(join(directory, `reading-${id}-${process.pid}`), "");
      while (!signal.aborted && !existsSync(join(directory, `release-${id}`))) await Bun.sleep(10);
      return { pid: process.pid };
    },
  });
}

/** Spawns a read worker that serves the Experiment routes and the read pool's fixture routes. */
export function laneReader(config: LaneConfig) {
  return (receive: (message: unknown) => void, lane: ReadLane) =>
    Bun.spawn({
      cmd: [process.execPath, import.meta.path, JSON.stringify(config), lane],
      serialization: "advanced",
      stdio: ["ignore", "inherit", "inherit"],
      ipc: (message) => receive(message),
    });
}

/**
 * Starts read pools that close when their row ends, also when Bun ends the row at its timeout
 * without its `finally`. A pool left open starts its workers again after the row, and once the
 * row's directory is removed each new worker fails to open the read model, for the rest of the
 * run. Call it at the top of the test file, before `temporaryDirectories`: Bun runs `afterEach`
 * hooks in the order they were made, so each pool closes before its directory is removed.
 */
export function lanePools(): (options: Omit<ReadPoolOptions, "signal">) => Promise<ReadPool> {
  const open: { stop: AbortController; start: Promise<ReadPool> }[] = [];
  afterEach(async () => {
    const rows = open.splice(0);
    // The abort ends a start that still waits for its first loaded worker, and stops its workers.
    for (const row of rows) row.stop.abort();
    await Promise.allSettled(rows.map(({ start }) => start.then((pool) => pool.close())));
  });
  return (options) => {
    const stop = new AbortController();
    const start = startReadPool({ ...options, signal: stop.signal });
    open.push({ stop, start });
    // A start aborted at the row's end leaves the ended row waiting: Bun would report its error
    // between tests.
    return start.catch((cause) =>
      stop.signal.aborted ? new Promise<never>(() => {}) : Promise.reject(cause)
    );
  };
}

if (import.meta.main) {
  const [raw, lane] = process.argv.slice(2);
  const config: LaneConfig = JSON.parse(raw ?? "{}");
  // As the service's read worker opens it (`index.ts`): only the model lane keeps the points.
  const model = openReadModel(config.database, { preload: lane !== "store" });
  serveReads([
    ...routes({ model, store: holdingStore(config) }),
    ...fixtureRoutes({ directory: config.directory }),
    releasedStoreRoute(config.directory),
  ]);
}
