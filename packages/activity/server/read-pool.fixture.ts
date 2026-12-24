import { Database } from "bun:sqlite";
import { existsSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { z } from "zod";
import { createHandler, defineRoute, type Route, routeRunner } from "./http";
import { openReadModel } from "./model";
import { serveReads, startReadPool } from "./read-pool";

/**
 * `gate`: a reader waits until this file exists before it loads, so a test can hold a restarted
 * worker for as long as it needs instead of racing its start.
 */
export type FixtureConfig = {
  directory: string;
  startupMs?: number;
  database?: string;
  gate?: string;
};

const echoSchema = z.strictObject({ changeAt: z.iso.datetime() });

function block(ms: number): number {
  const end = performance.now() + ms;
  let spins = 0;
  while (performance.now() < end) spins++;
  return spins;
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

export function fixtureRoutes({ directory, database }: FixtureConfig): Route[] {
  const scratch = new Database(":memory:");
  const model = database === undefined ? undefined : openReadModel(database);
  return [
    defineRoute({
      path: "/api/fixture/slow",
      schema: z.strictObject({ pid: z.int() }),
      handle() {
        writeFileSync(join(directory, `slow-${process.pid}`), "");
        block(2_000);
        return { pid: process.pid };
      },
    }),
    defineRoute({
      // Waits on the network as a transcript read does, without blocking its worker's event loop.
      path: "/api/fixture/store",
      readsStore: true,
      parameters: [{ name: "id", required: true, description: "Name of this read." }],
      schema: z.strictObject({ pid: z.int() }),
      async handle({ url }) {
        writeFileSync(join(directory, `store-${url.searchParams.get("id")}-${process.pid}`), "");
        await Bun.sleep(2_000);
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
  return (receive: (message: unknown) => void) =>
    Bun.spawn({
      cmd: [process.execPath, import.meta.path, "read", JSON.stringify(config)],
      serialization: "advanced",
      stdio: ["ignore", "inherit", "inherit"],
      ipc: (message) => receive(message),
    });
}

if (import.meta.main) {
  const [mode, raw] = process.argv.slice(2);
  const config: FixtureConfig = JSON.parse(raw ?? "{}");
  if (mode === "read") {
    while (config.gate !== undefined && !existsSync(config.gate)) await Bun.sleep(10);
    block(config.startupMs ?? 0);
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
