import { Database } from "bun:sqlite";
import { spyOn } from "bun:test";
import { appendFileSync, existsSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { LONGEST_TIMER_MS, settled, until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { createHandler, defineRoute, type Route, requestDeadline, routeRunner } from "./http";
import type { ReadModel } from "./model";
import { type ReadLane, type ReadProcess, serveReads, startReadPool } from "./read-pool";

/**
 * `gate`: a reader waits until this file exists before it loads, so a test can hold a restarted
 * worker for as long as it needs instead of racing its start. Each reader writes
 * `lane-<lane>-<pid>` once it has loaded, so a test can tell the lanes apart. `holdSlow`: the
 * slow read blocks its worker's event loop until this file exists, instead of for two seconds.
 * `deadlineMs`: the fixture server's request deadline, so a test can hold a read past the
 * default one.
 */
export type FixtureConfig = {
  directory: string;
  database?: string;
  gate?: string;
  releaseReads?: string;
  holdSlow?: string;
  deadlineMs?: number;
};

export const fixturePoolRoutes = {
  main: "/api/fixture/main",
  slow: "/api/fixture/slow",
  store: "/api/fixture/store",
  fast: "/api/fixture/fast",
  stuck: "/api/fixture/stuck",
  exit: "/api/fixture/exit",
  echo: "/api/fixture/echo",
  generation: "/api/fixture/generation",
} as const;
export type FixturePoolRoute = (typeof fixturePoolRoutes)[keyof typeof fixturePoolRoutes];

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

// Blocks the event loop until `file` exists. It gives up after 30 s, past a row's guard, so a
// worker that no test releases still ends.
function blockUntil(file: string) {
  const end = performance.now() + 30_000;
  while (!existsSync(file) && performance.now() < end) block(1);
}

/** Counts its own calls, so a caller can tell whether every request reaches one process. */
export function fixtureMainRoutes(): Route[] {
  let calls = 0;
  return [
    defineRoute({
      path: fixturePoolRoutes.main,
      schema: z.strictObject({ pid: z.int(), calls: z.int() }),
      handle: () => ({ pid: process.pid, calls: ++calls }),
    }),
  ];
}

export function fixtureRoutes(
  { directory, releaseReads, holdSlow }: FixtureConfig,
  model?: ReadModel
): Route[] {
  const scratch = new Database(":memory:");
  return [
    defineRoute({
      path: fixturePoolRoutes.slow,
      schema: z.strictObject({ pid: z.int() }),
      async handle({ signal }) {
        writeFileSync(join(directory, `slow-${process.pid}`), "");
        if (holdSlow !== undefined) blockUntil(holdSlow);
        else if (releaseReads === undefined) block(2_000);
        else await waitForRelease(releaseReads, signal);
        return { pid: process.pid };
      },
    }),
    defineRoute({
      // Waits on the network as a transcript read does, without blocking its worker's event loop.
      // Its file holds its start and, once it ends, its end, in epoch milliseconds.
      path: fixturePoolRoutes.store,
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
      path: fixturePoolRoutes.fast,
      schema: z.strictObject({ pid: z.int(), value: z.int() }),
      handle: () => ({
        pid: process.pid,
        value: scratch.query<{ value: number }, []>("SELECT 42 AS value").get()?.value,
      }),
    }),
    defineRoute({
      path: fixturePoolRoutes.stuck,
      schema: z.null(),
      handle({ signal }) {
        writeFileSync(join(directory, `stuck-${process.pid}`), String(requestDeadline(signal)));
        scratch
          .query(
            "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT count(*) FROM c"
          )
          .get();
        return null;
      },
    }),
    defineRoute({
      path: fixturePoolRoutes.exit,
      schema: z.null(),
      handle(): null {
        process.exit(9);
      },
    }),
    defineRoute({
      path: fixturePoolRoutes.echo,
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
      path: fixturePoolRoutes.generation,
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
// after the first ones of both lanes wait for this file before they load. `kills`: each signal
// the pool sent a worker, with the time it sent it in epoch milliseconds, the clock of a
// request's deadline. `onKill`: listeners called with the worker's pid as the pool sends each
// signal, before the pool goes on.
export async function recordedPool(size: number, config: FixtureConfig, restartGate?: string) {
  const spawn = fixtureReader(config);
  const restart = fixtureReader({ ...config, gate: restartGate });
  const first = size + 1 + Math.max(1, size - 1);
  const spawned: Bun.Subprocess[] = [];
  const store: Bun.Subprocess[] = [];
  const kills: { pid: number; signal: NodeJS.Signals; at: number }[] = [];
  const onKill: ((pid: number) => void)[] = [];
  let starts = 0;
  const startup = new AbortController();
  const starting = startReadPool({
    size,
    signal: startup.signal,
    spawn(receive, lane): ReadProcess {
      const reader = (starts++ >= first && restartGate ? restart : spawn)(receive, lane);
      (lane === "store" ? store : spawned).push(reader);
      return {
        pid: reader.pid,
        exited: reader.exited,
        send: (message) => reader.send(message),
        kill(signal) {
          kills.push({ pid: reader.pid, signal, at: performance.timeOrigin + performance.now() });
          for (const listener of onKill) listener(reader.pid);
          reader.kill(signal);
        },
      };
    },
  });
  try {
    const pool = await settled("the first model worker to load", starting);
    await until("every worker to load", () => pool.health().state === "ready");
    return { pool, spawned, store, kills, onKill };
  } catch (cause) {
    startup.abort();
    const pool = await starting.catch(() => undefined);
    await pool?.close();
    throw cause;
  }
}

/**
 * Holds each restart timer the pool sets after a worker stopped before it loaded, so no real
 * delay passes: the pool logs the stop with its restart delay, then sets a timer of that delay,
 * and this holds that timer until the row calls its `release`. Each held timer keeps its delay
 * and `mark()` as read when the pool set it. `errors` records every console.error call and
 * prints none. `restore` puts setTimeout and console.error back.
 */
export function holdRestartTimers<Mark = undefined>(mark?: () => Mark) {
  let announced: number | undefined;
  const errors = spyOn(console, "error").mockImplementation((message: unknown, detail: unknown) => {
    if (
      message === "An Activity read worker stopped before it loaded the read model." &&
      typeof detail === "object" &&
      detail !== null &&
      "restartInMs" in detail &&
      typeof detail.restartInMs === "number"
    )
      announced = detail.restartInMs;
  });
  const held: { ms: number; mark: Mark; release(): void }[] = [];
  const setTimer = globalThis.setTimeout;
  const timers = spyOn(globalThis, "setTimeout").mockImplementation(((
    run: () => void,
    ms?: number,
    ...rest: unknown[]
  ) => {
    if (announced === undefined || ms !== announced) return setTimer(run, ms, ...rest);
    announced = undefined;
    // A handle the pool can clear when it closes; it never fires by itself.
    const handle = setTimer(() => undefined, LONGEST_TIMER_MS);
    handle.unref();
    held.push({
      ms,
      mark: mark?.() as Mark,
      release() {
        clearTimeout(handle);
        run();
      },
    });
    return handle;
  }) as unknown as typeof setTimeout);
  return {
    errors,
    held,
    restore() {
      timers.mockRestore();
      errors.mockRestore();
    },
  };
}

// Only a worker that a row gives a database loads the read model's modules: they take most of
// this file's import time, which every worker's start waits for.
async function fixtureModel(database: string | undefined) {
  if (database === undefined) return undefined;
  const { openReadModel } = await import("./model");
  return openReadModel(database);
}

if (import.meta.main) {
  const [mode, raw, lane] = process.argv.slice(2);
  const config: FixtureConfig = JSON.parse(raw ?? "{}");
  if (mode === "read") {
    while (config.gate !== undefined && !existsSync(config.gate)) await Bun.sleep(10);
    const model = await fixtureModel(config.database);
    writeFileSync(join(config.directory, `lane-${lane ?? "model"}-${process.pid}`), "");
    serveReads(fixtureRoutes(config, model));
  } else {
    const pool =
      mode === "inline"
        ? undefined
        : await startReadPool({ size: 2, spawn: fixtureReader(config) });
    // The stall probe needs a second warm worker, so it listens once every worker has loaded.
    while (pool && pool.health().state !== "ready") await Bun.sleep(10);
    const routes =
      pool === undefined
        ? [...fixtureMainRoutes(), ...fixtureRoutes(config, await fixtureModel(config.database))]
        : [routeRunner(fixtureMainRoutes()), pool];
    const handler = createHandler(routes, { deadlineMs: config.deadlineMs });
    const server = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: handler });
    console.info(server.url.href);
  }
}
