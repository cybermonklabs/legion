import { Database } from "bun:sqlite";
import { appendFileSync, existsSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { settled, until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { createHandler, defineRoute, defineV2Route, type Route, routeRunner } from "./http";
import { openReadModel } from "./model";
import { ProblemError } from "./problem";
import { type ReadLane, serveReads, startReadPool } from "./read-pool";

/**
 * `gate`: a reader waits until this file exists before it loads, so a test can hold a restarted
 * worker for as long as it needs instead of racing its start. Each reader writes
 * `lane-<lane>-<pid>` once it has loaded, so a test can tell the lanes apart.
 */
export type FixtureConfig = {
  directory: string;
  startupMs?: number;
  database?: string;
  gate?: string;
  releaseReads?: string;
};

const echoSchema = z.strictObject({ changeAt: z.iso.datetime() });

function block(ms: number): number {
  const end = performance.now() + ms;
  let spins = 0;
  while (performance.now() < end) spins++;
  return spins;
}

async function waitForRelease(file: string, signal: AbortSignal) {
  while (!signal.aborted && !existsSync(file)) await Bun.sleep(10);
}

/** Counts its own calls, so a caller can tell whether every request reaches one process. */
export function fixtureMainRoutes(): Route[] {
  let calls = 0;
  return [
    defineRoute({
      path: "/api/fixture/main",
      schema: z.strictObject({ pid: z.int(), calls: z.int() }),
      handle: () => ({ pid: process.pid, calls: ++calls }),
    }),
  ];
}

export function fixtureRoutes({ directory, database, releaseReads }: FixtureConfig): Route[] {
  const scratch = new Database(":memory:");
  const model = database === undefined ? undefined : openReadModel(database);
  return [
    defineRoute({
      path: "/api/fixture/slow",
      schema: z.strictObject({ pid: z.int() }),
      async handle({ signal }) {
        writeFileSync(join(directory, `slow-${process.pid}`), "");
        if (releaseReads === undefined) block(2_000);
        else await waitForRelease(releaseReads, signal);
        return { pid: process.pid };
      },
    }),
    defineRoute({
      // Waits on the network as a transcript read does, without blocking its worker's event loop.
      // Its file holds its start and, once it ends, its end, in epoch milliseconds.
      path: "/api/fixture/store",
      readsStore: true,
      parameters: [
        { name: "id", required: true, description: "Name of this read." },
        { name: "ms", required: false, description: "How long the read waits; 2000 when absent." },
      ],
      schema: z.strictObject({ pid: z.int() }),
      async handle({ url, signal }) {
        const id = url.searchParams.get("id");
        const file = join(directory, `store-${id}-${process.pid}`);
        writeFileSync(file, String(Date.now()));
        if (releaseReads === undefined) {
          // A cancel ends the wait, as it ends a store query, and leaves `cancelled-<id>`.
          const cancelled = Promise.withResolvers<void>();
          signal.addEventListener("abort", () => cancelled.resolve(), { once: true });
          await Promise.race([
            Bun.sleep(Number(url.searchParams.get("ms") ?? 2_000)),
            cancelled.promise,
          ]);
        } else {
          await waitForRelease(releaseReads, signal);
        }
        if (signal.aborted) writeFileSync(join(directory, `cancelled-${id}`), "");
        appendFileSync(file, `,${Date.now()}`);
        return { pid: process.pid };
      },
    }),
    defineRoute({
      // A store read under a template, and a literal path of the model lane that the template also
      // matches, so a test can tell which lane each path finds.
      path: "/api/fixture/stored/{id}",
      readsStore: true,
      usesSelection: false,
      schema: z.strictObject({ pid: z.int(), id: z.string() }),
      handle: ({ params }) => ({ pid: process.pid, id: params.id ?? "" }),
    }),
    defineRoute({
      path: "/api/fixture/stored/latest",
      usesSelection: false,
      schema: z.strictObject({ pid: z.int(), id: z.string() }),
      handle: () => ({ pid: process.pid, id: "latest" }),
    }),
    defineV2Route({
      // A v2 store read, so a test can see its answers and refusals cross from the worker.
      path: "/api/v2/fixture/stored/{id}",
      readsStore: true,
      query: {},
      problems: ["NOT_FOUND"],
      schema: z.strictObject({ pid: z.int(), id: z.string() }),
      handle({ params }) {
        if (params.id === "missing")
          throw new ProblemError("NOT_FOUND", "No stored read has this ID.");
        return { pid: process.pid, id: params.id };
      },
    }),
    defineV2Route({
      // A v2 store read that holds its worker's event loop until `release-<id>` exists, as the
      // Experiment comparison holds it while it reads the read model. It leaves `held-<id>-<pid>`.
      path: "/api/v2/fixture/held/{id}",
      readsStore: true,
      holdsWorker: true,
      query: {},
      schema: z.strictObject({ pid: z.int() }),
      handle({ params }) {
        writeFileSync(join(directory, `held-${params.id}-${process.pid}`), "");
        while (!existsSync(join(directory, `release-${params.id}`))) block(5);
        return { pid: process.pid };
      },
    }),
    defineRoute({
      path: "/api/fixture/fast",
      schema: z.strictObject({ pid: z.int(), value: z.int() }),
      handle: () => ({
        pid: process.pid,
        value: scratch.query<{ value: number }, []>("SELECT 42 AS value").get()?.value,
      }),
    }),
    defineRoute({
      path: "/api/fixture/stuck",
      schema: z.null(),
      handle() {
        writeFileSync(join(directory, `stuck-${process.pid}`), "");
        scratch
          .query(
            "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT count(*) FROM c"
          )
          .get();
        return null;
      },
    }),
    defineRoute({
      path: "/api/fixture/exit",
      schema: z.null(),
      handle(): null {
        process.exit(9);
      },
    }),
    defineRoute({
      path: "/api/fixture/echo",
      method: "POST",
      requestSchema: echoSchema,
      schema: z.strictObject({ body: echoSchema, header: z.string().nullable() }),
      async handle({ request }) {
        return {
          body: echoSchema.parse(await request.json()),
          header: request.headers.get("X-Fixture"),
        };
      },
    }),
    defineRoute({
      path: "/api/fixture/generation",
      parameters: [{ name: "round", required: true, description: "Directory of the round." }],
      schema: z.strictObject({ pid: z.int(), generation: z.string().nullable() }),
      handle({ url }) {
        const round = join(directory, url.searchParams.get("round") ?? "");
        writeFileSync(join(round, String(process.pid)), "");
        // Hold this worker until a second worker joins, so the round reads from two processes.
        const end = performance.now() + 3_000;
        while (readdirSync(round).length < 2 && performance.now() < end) block(1);
        return { pid: process.pid, generation: model?.current()?.id ?? null };
      },
    }),
  ];
}

export function fixtureReader(config: FixtureConfig) {
  return (receive: (message: unknown) => void, lane: ReadLane = "model") =>
    Bun.spawn({
      cmd: [process.execPath, import.meta.path, "read", JSON.stringify(config), lane],
      serialization: "advanced",
      stdio: ["ignore", "inherit", "inherit"],
      ipc: (message) => receive(message),
    });
}

// `spawned`: the model lane's workers; `store`: the store lane's. `restartGate`: workers started
// after the first ones of both lanes wait for this file before they load.
export async function recordedPool(size: number, config: FixtureConfig, restartGate?: string) {
  const spawn = fixtureReader(config);
  const restart = fixtureReader({ ...config, gate: restartGate });
  const first = size + 1 + Math.max(1, size - 1) + size;
  const spawned: Bun.Subprocess[] = [];
  const store: Bun.Subprocess[] = [];
  let starts = 0;
  const startup = new AbortController();
  const starting = startReadPool({
    size,
    signal: startup.signal,
    spawn(receive, lane) {
      const reader = (starts++ >= first && restartGate ? restart : spawn)(receive, lane);
      (lane === "store" ? store : spawned).push(reader);
      return reader;
    },
  });
  try {
    const pool = await settled("the first model worker to load", starting);
    await until("every worker to load", () => pool.health().state === "ready");
    return { pool, spawned, store };
  } catch (cause) {
    startup.abort();
    const pool = await starting.catch(() => undefined);
    await pool?.close();
    throw cause;
  }
}

if (import.meta.main) {
  const [mode, raw, lane] = process.argv.slice(2);
  const config: FixtureConfig = JSON.parse(raw ?? "{}");
  if (mode === "read") {
    while (config.gate !== undefined && !existsSync(config.gate)) await Bun.sleep(10);
    block(config.startupMs ?? 0);
    writeFileSync(join(config.directory, `lane-${lane ?? "model"}-${process.pid}`), "");
    serveReads(fixtureRoutes(config));
  } else {
    const pool =
      mode === "inline"
        ? undefined
        : await startReadPool({ size: 2, spawn: fixtureReader(config) });
    // The stall probe needs a second warm worker, so it listens once every worker has loaded.
    while (pool && pool.health().state !== "ready") await Bun.sleep(10);
    const routes =
      pool === undefined
        ? [...fixtureMainRoutes(), ...fixtureRoutes(config)]
        : [routeRunner(fixtureMainRoutes()), pool];
    const server = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: createHandler(routes) });
    console.info(server.url.href);
  }
}
