import { mkdir, open } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { z } from "zod";
import { serveAssets } from "./assets";
import { createHandler, routeRunner, warmingHandler } from "./http";
import { openReadModel } from "./model";
import { serveReads, startReadPool } from "./read-pool";
import { fileResidency } from "./residency";
import { createSources } from "./sources";
import { createReader, refreshRetryDelaysMs } from "./sources/store";
import { spawnSurfaceChild } from "./surface-child";
import { loadSurfaceModules, type SurfaceChild, type SurfaceModule } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";
import { warmFile } from "./warm";
import { superviseWriter } from "./writer-process";

// A read needs the pages it touches in the page cache, not the whole file: the kernel keeps hot
// pages, and the all-projects day reads about 6 % of the file. So the service reads the file
// again at once only when most of it is gone, and otherwise after a read passed its deadline.
const evictedShare = 0.25;
const residentShare = 0.9;
const positiveInteger = z.coerce.number().int().positive();
const config = z.object({
  ACTIVITY_WEB_DIST: z
    .string()
    .min(1)
    .default(resolve(import.meta.dir, "../web/dist")),
  ACTIVITY_DB_PATH: z.string().min(1),
  ACTIVITY_PORT: z.coerce.number().int().min(0).max(65_535).default(8788),
  ACTIVITY_REVISION: z.string().min(1).optional(),
  ACTIVITY_DISPATCH_URL: z.url({ protocol: /^https?$/ }).optional(),
  ACTIVITY_REFRESH_HOURS: positiveInteger.default(192),
  ACTIVITY_REFRESH_SECONDS: positiveInteger.default(300),
  ACTIVITY_REFRESH_TO: z.iso.datetime().optional(),
  ACTIVITY_READ_WORKERS: positiveInteger.default(2),
  ACTIVITY_RESIDENCY_CHECK_SECONDS: positiveInteger.default(10),
});

/** The file that the service's child processes run, and the surfaces that every process serves. */
export type ServiceEntry = { path: string; surfaces: readonly SurfaceModule[] };

export async function start(env: NodeJS.ProcessEnv = process.env, entry?: ServiceEntry) {
  const settings = config.parse(env);
  const web = resolve(settings.ACTIVITY_WEB_DIST);
  if (!(await Bun.file(resolve(web, "index.html")).exists()))
    throw new Error("Build the Activity web app before starting the service.");
  const dbPath = resolve(settings.ACTIVITY_DB_PATH);
  await mkdir(dirname(dbPath), { recursive: true, mode: 0o700 });
  const { path: entryPath, surfaces } = entry ?? {
    path: import.meta.path,
    surfaces: await loadSurfaceModules(),
  };
  const registry = registerSurfaces(surfaces, createReader(env));
  try {
    await (await open(dbPath, "wx", 0o600)).close();
  } catch (cause) {
    if (!(cause instanceof Error && "code" in cause && cause.code === "EEXIST")) throw cause;
  }
  registry.openWriter(dbPath).close();

  const lifetime = new AbortController();
  const children = new Set<SurfaceChild>();
  const main = routeRunner(
    registry.mainRoutes({
      dispatchOrigin: settings.ACTIVITY_DISPATCH_URL,
      spawnSurface(name, receive) {
        registry.surfaceProcess(name);
        if (lifetime.signal.aborted) throw new Error("The Activity service is stopping.");
        const child = spawnSurfaceChild(entryPath, env, name, receive);
        children.add(child);
        void child.exited.then(() => children.delete(child));
        return child;
      },
    })
  );
  // The service listens at once and says it is warming. Reading the file in order first keeps a
  // read model on a network disk from answering each request with slow random reads.
  let progress = 0;
  const assets = serveAssets(web);
  const handlerOptions = {
    revision: settings.ACTIVITY_REVISION,
    asset: (_request: Request, path: string) => assets(path),
  };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: settings.ACTIVITY_PORT,
    fetch: warmingHandler({ ...handlerOptions, progress: () => progress }),
  });
  let reads: Awaited<ReturnType<typeof startReadPool>> | undefined;
  let writer: Promise<void> | undefined;
  // Reads need the file in the page cache: a cold read of the all-projects day takes longer than
  // the request deadline. When memory pressure evicts it, the service reads it again in order and
  // answers data requests with 503 "warming" meanwhile, never with 504.
  let rewarm: Promise<void> | undefined;
  let residencyWatch: Timer | undefined;
  // Set when a re-read left the file below the threshold: the pod's memory cannot hold it. The
  // service then serves as it is, says so in /healthz, and tries again after a doubling wait.
  let memoryShort: { resident: number; retryAt: number; waitMs: number } | undefined;
  function checkResidency(afterTimeout = false) {
    if (rewarm || lifetime.signal.aborted) return;
    const share = fileResidency(dbPath);
    if (share === null) return;
    if (share >= residentShare) {
      memoryShort = undefined;
      return;
    }
    if (memoryShort) memoryShort.resident = share;
    if (share >= (afterTimeout ? residentShare : evictedShare)) return;
    if (memoryShort && performance.now() < memoryShort.retryAt) return;
    console.warn(
      `Activity read model left the page cache (${Math.floor(share * 100)}% resident); reading it again`
    );
    const started = performance.now();
    progress = 0;
    rewarm = warmFile(
      dbPath,
      (fraction) => {
        progress = fraction;
      },
      lifetime.signal
    )
      .then(() => {
        const after = fileResidency(dbPath) ?? 1;
        console.log(
          `Activity read model read into memory again in ${Math.round(performance.now() - started)} ms (${Math.floor(after * 100)}% resident)`
        );
        if (after >= residentShare) {
          memoryShort = undefined;
          return;
        }
        const waitMs = Math.min((memoryShort?.waitMs ?? 5 * 60_000) * 2, 60 * 60_000);
        memoryShort = { resident: after, retryAt: performance.now() + waitMs, waitMs };
        console.warn(
          `Activity read model stays ${Math.floor(after * 100)}% resident after a read: the memory limit is too small to hold it; next try in ${waitMs / 60_000} min`
        );
      })
      .catch((cause: unknown) => {
        if (!lifetime.signal.aborted)
          console.error("Activity could not read its model again.", cause);
      })
      .finally(() => {
        rewarm = undefined;
      });
  }
  const ready = (async () => {
    const started = performance.now();
    // A stop during warm-up ends the read: the service is stopping, not failing to load.
    await warmFile(
      dbPath,
      (fraction) => {
        progress = fraction;
      },
      lifetime.signal
    ).catch((cause: unknown) => {
      if (!lifetime.signal.aborted) throw cause;
    });
    if (lifetime.signal.aborted) return;
    console.log(
      `Activity read model loaded into memory in ${Math.round(performance.now() - started)} ms`
    );
    // A synchronous SQLite read in a worker process cannot block the HTTP event loop.
    reads = await startReadPool({
      size: settings.ACTIVITY_READ_WORKERS,
      spawn: (receive) =>
        Bun.spawn({
          cmd: [process.execPath, entryPath, "--read"],
          env,
          serialization: "advanced",
          stdio: ["ignore", "inherit", "inherit"],
          ipc: (message) => receive(message),
        }),
      signal: lifetime.signal,
    }).catch((cause: unknown) => {
      if (lifetime.signal.aborted) return undefined;
      throw cause;
    });
    if (reads === undefined || lifetime.signal.aborted) return;
    const pool = reads;
    const serving = createHandler([main, pool], {
      ...handlerOptions,
      health: () => {
        const workers = pool.health();
        if (workers.state !== "ready" || !memoryShort) return workers;
        return {
          state: "degraded",
          resident: memoryShort.resident,
          detail: `${Math.floor(memoryShort.resident * 100)}% of the read model is in memory; the memory limit is too small to hold it, so some reads can pass their deadline.`,
        };
      },
    });
    const warmingAgain = warmingHandler({
      ...handlerOptions,
      progress: () => progress,
      serving: true,
    });
    server.reload({
      async fetch(request) {
        if (rewarm) return warmingAgain(request);
        const response = await serving(request);
        // A read past its deadline can be the first sign that the file left the page cache.
        if (response.status === 504) checkResidency(true);
        return response;
      },
    });
    residencyWatch = setInterval(
      () => checkResidency(),
      settings.ACTIVITY_RESIDENCY_CHECK_SECONDS * 1000
    );
    // SQLite's synchronous publish runs in a separate process so it cannot block the HTTP event
    // loop. The pages it writes go to the page cache; the residency watch covers the rest.
    writer = superviseWriter(
      {
        database: dbPath,
        retryMs: settings.ACTIVITY_REFRESH_SECONDS * 1000,
        spawn: () =>
          Bun.spawn({
            cmd: [process.execPath, entryPath, "--refresh"],
            env,
            stdio: ["ignore", "inherit", "inherit"],
            // The channel closes when the service exits, even by SIGKILL, so the writer stops too.
            ipc: () => undefined,
          }),
      },
      lifetime.signal
    );
  })();
  let closing: Promise<void> | undefined;
  async function close() {
    lifetime.abort();
    clearInterval(residencyWatch);
    await server.stop(true);
    await ready.catch(() => undefined);
    await rewarm;
    await Promise.all(
      [...children].map((child) => {
        child.kill("SIGKILL");
        return child.exited;
      })
    );
    await writer;
    await reads?.close();
  }
  return { server, ready, stop: () => (closing ??= close()) };
}

async function refresh(env: NodeJS.ProcessEnv, surfaces: readonly SurfaceModule[]) {
  const settings = config.parse(env);
  const store = createReader(env, {
    retry: {
      delaysMs: refreshRetryDelaysMs,
      onRetry: (cause, attempt, attempts, delayMs) =>
        console.warn(
          `Activity store read failed (${(cause as Error).message}); try ${attempt + 1} of ${attempts} in ${delayMs / 1000} s at the same cut`
        ),
    },
  });
  const sources = createSources(env, store);
  const registry = registerSurfaces(surfaces, store);
  const model = registry.openWriter(resolve(settings.ACTIVITY_DB_PATH));
  const lifetime = new AbortController();
  const stop = () => lifetime.abort();
  process.once("SIGINT", stop);
  process.once("SIGTERM", stop);
  process.once("disconnect", stop);
  const fixedEnd =
    settings.ACTIVITY_REFRESH_TO === undefined
      ? undefined
      : Date.parse(settings.ACTIVITY_REFRESH_TO);
  const retainedMs = settings.ACTIVITY_REFRESH_HOURS * 3_600_000;
  const refreshMs = settings.ACTIVITY_REFRESH_SECONDS * 1_000;
  const saved = model.current();
  if (saved && !model.hasTimelineIndexes(saved.id)) {
    try {
      if (model.ensureTimelineIndexes())
        console.info("Activity initialized saved Timeline indexes", saved.id);
    } catch (cause) {
      console.error("Activity could not initialize saved Timeline indexes", cause);
    }
  }
  const sameWindow =
    saved &&
    saved.refreshError === null &&
    model.hasTimelineIndexes(saved.id) &&
    model.db
      .query("SELECT 1 FROM coverage WHERE source = 'legacy trial membership' AND host IS ?")
      .get(sources.experimentHosts?.legacy ?? null) !== null &&
    model.hasCertifiedGeneration() &&
    saved.to - saved.from === retainedMs &&
    (fixedEnd === undefined || saved.to === fixedEnd);
  let waitMs = sameWindow ? Math.max(0, saved.publishedAt + refreshMs - Date.now()) : 0;
  try {
    while (!lifetime.signal.aborted) {
      if (waitMs > 0) {
        await delay(waitMs, undefined, { signal: lifetime.signal });
      }
      const to = fixedEnd ?? Date.now();
      try {
        const generation = await model.refresh(
          sources,
          { from: to - retainedMs, to },
          lifetime.signal
        );
        console.info(
          "Activity published generation",
          generation.id,
          "SQLite transaction ms",
          model.lastPublishMs()
        );
      } catch (cause) {
        if (!lifetime.signal.aborted) console.error("Activity refresh failed", cause);
      }
      waitMs = refreshMs;
    }
  } catch (cause) {
    if (!lifetime.signal.aborted) throw cause;
  } finally {
    model.close();
    // An open IPC channel keeps this process alive after its work ends.
    process.disconnect?.();
  }
}

async function read(env: NodeJS.ProcessEnv, surfaces: readonly SurfaceModule[]) {
  const settings = config.parse(env);
  const store = createReader(env);
  const registry = registerSurfaces(surfaces, store);
  serveReads(
    registry.routes({
      model: openReadModel(resolve(settings.ACTIVITY_DB_PATH)),
      sources: createSources(env, store),
      dispatchOrigin: settings.ACTIVITY_DISPATCH_URL,
    })
  );
}

async function surfaceChild(
  env: NodeJS.ProcessEnv,
  surfaces: readonly SurfaceModule[],
  name: string
) {
  const send = process.send?.bind(process);
  if (!send) throw new Error("Start an Activity surface process from the service.");
  const settings = config.parse(env);
  const store = createReader(env);
  const surface = registerSurfaces(surfaces, store).surfaceProcess(name);
  // The channel closes when the service exits, even by SIGKILL, so this child stops too.
  process.once("disconnect", () => process.exit(0));
  await surface.run(
    {
      model: openReadModel(resolve(settings.ACTIVITY_DB_PATH)),
      sources: createSources(env, store),
      store,
      dispatchOrigin: settings.ACTIVITY_DISPATCH_URL,
    },
    { send, receive: (handler) => process.on("message", handler) }
  );
}

/** Runs the process mode that `argv` names: the service, its writer, a read worker or a surface
 * process. */
export async function runService(
  entry: ServiceEntry,
  argv: readonly string[] = process.argv,
  env: NodeJS.ProcessEnv = process.env
) {
  if (argv[2] === "--refresh") {
    await refresh(env, entry.surfaces);
  } else if (argv[2] === "--read") {
    await read(env, entry.surfaces);
  } else if (argv[2] === "--surface") {
    await surfaceChild(env, entry.surfaces, argv[3] ?? "");
  } else {
    const { server, ready, stop } = await start(env, entry);
    const onSignal = () => {
      void stop();
    };
    process.once("SIGINT", onSignal);
    process.once("SIGTERM", onSignal);
    console.info(`Activity listening at ${server.url}`);
    ready.then(
      () => console.info("Activity ready"),
      async (cause: unknown) => {
        console.error("Activity could not load its read model.", cause);
        process.exitCode = 1;
        await stop();
      }
    );
  }
}

if (import.meta.main) {
  await runService({ path: import.meta.path, surfaces: await loadSurfaceModules() });
}
