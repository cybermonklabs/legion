import { Database } from "bun:sqlite";
import { mkdir, open } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { z } from "zod";
import guide from "./agent-guide.md" with { type: "text" };
import { answerCachePath, openAnswerCache, resetAnswerCache } from "./answer-cache";
import { serveAssets } from "./assets";
import {
  firstGenerationGate,
  firstGenerationWatch,
  readFirstGeneration,
  type WriterMessage,
} from "./first-generation";
import { refreshSecondsSetting } from "./freshness";
import { createHandler, routeRunner, warmingHandler } from "./http";
import { openReadModel } from "./model";
import { issueTimelineReplayVisibility } from "./model/issue-timeline";
import { surfaceHistoryReserveMs } from "./model/surface-history";
import { restartDelayMs, serveReads, startReadPool } from "./read-pool";
import { selfCommand } from "./self-command";
import { createSources } from "./sources";
import { createReader, refreshRetryDelaysMs, surfaceRetryDelaysMs } from "./sources/store";
import { checkSurfaceLauncher, spawnSurfaceChild } from "./surface-child";
import { loadSurfaceModules, type SurfaceChild, type SurfaceModule } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";
import { warmFile } from "./warm";
import { superviseWriter } from "./writer-process";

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
  ACTIVITY_REFRESH_SECONDS: refreshSecondsSetting,
  ACTIVITY_REFRESH_TO: z.iso.datetime().optional(),
  ACTIVITY_READ_WORKERS: positiveInteger.default(2),
});

// Every process of one service opens the same answers file under the same revision.
const answersOf = (settings: z.output<typeof config>) =>
  openAnswerCache(
    answerCachePath(resolve(settings.ACTIVITY_DB_PATH)),
    settings.ACTIVITY_REVISION ?? "unversioned"
  );

// A background surface process that ran this long before it stopped starts again at once.
const backgroundSteadyMs = 60_000;

/** The file that the service's child processes run, and the surfaces that every process serves. */
export type ServiceEntry = { path: string; surfaces: readonly SurfaceModule[] };

/** What a test may change in a service it starts. */
export type StartOptions = {
  /** The wait before a background surface process that stopped starts again, after `failures`
   * stops in a row. */
  backgroundRestartMs?: (failures: number) => number;
};

export async function start(
  env: NodeJS.ProcessEnv = process.env,
  entry?: ServiceEntry,
  { backgroundRestartMs = restartDelayMs }: StartOptions = {}
) {
  checkSurfaceLauncher();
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
  resetAnswerCache(answerCachePath(dbPath));
  // Until the first generation is published, health and data reads say how its build goes: the
  // writer's last stage, or the refresh that failed and when the next try runs.
  const firstGeneration = firstGenerationWatch();

  const lifetime = new AbortController();
  const children = new Set<SurfaceChild>();
  const main = routeRunner(
    registry.mainRoutes({
      dispatchOrigin: settings.ACTIVITY_DISPATCH_URL,
      issueTimelineVisibility(projects, saved) {
        using metadata = new Database(dbPath, { readonly: true });
        metadata.run("PRAGMA busy_timeout = 0");
        return metadata.transaction(() =>
          issueTimelineReplayVisibility(metadata, projects, saved)
        )();
      },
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
  // Set when a read worker stopped before any worker loaded the read model: the start is failing,
  // so health and data requests say so instead of "warming".
  let startFailures = 0;
  const assets = serveAssets(web);
  const handlerOptions = {
    revision: settings.ACTIVITY_REVISION,
    guide,
    asset: (_request: Request, path: string) => assets(path),
  };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: settings.ACTIVITY_PORT,
    fetch: warmingHandler({
      ...handlerOptions,
      progress: () => progress,
      unavailable: () =>
        startFailures > 0
          ? `No read worker could load the read model (${startFailures} tries). The service is starting them again.`
          : undefined,
    }),
  });
  let reads: Awaited<ReturnType<typeof startReadPool>> | undefined;
  let writer: Promise<void> | undefined;
  // Reads need the pages they touch in memory: a read of the all-projects day from a cold disk
  // takes longer than the request deadline, so the service reads the file in order before it
  // starts read workers. A deployment keeps the read model on a memory-backed path, so its pages
  // stay in memory after that.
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
      spawn: (receive, lane) =>
        Bun.spawn({
          cmd: selfCommand(entryPath, "--read", lane),
          env,
          serialization: "advanced",
          stdio: ["ignore", "inherit", "inherit"],
          ipc: (message) => receive(message),
        }),
      signal: lifetime.signal,
      onLoadFailure: (failures) => {
        startFailures = failures;
      },
    }).catch((cause: unknown) => {
      if (lifetime.signal.aborted) return undefined;
      throw cause;
    });
    if (reads === undefined || lifetime.signal.aborted) return;
    const pool = reads;
    server.reload({
      fetch: firstGenerationGate(
        createHandler([main, pool], { ...handlerOptions, health: pool.health }),
        firstGeneration,
        () => readFirstGeneration(dbPath)
      ),
    });
    // Work that outlives requests, such as warming answers, starts once reads are served.
    const runInBackground = (name: string, failures = 0) => {
      if (lifetime.signal.aborted) return;
      const startedAt = performance.now();
      const child = spawnSurfaceChild(entryPath, env, name, () => undefined);
      children.add(child);
      void child.exited.then(() => {
        children.delete(child);
        if (lifetime.signal.aborted) return;
        const inRow = performance.now() - startedAt < backgroundSteadyMs ? failures + 1 : 1;
        console.error("An Activity background process stopped.", name);
        setTimeout(() => runInBackground(name, inRow), backgroundRestartMs(inRow)).unref();
      });
    };
    for (const { name } of registry.backgroundProcesses()) runInBackground(name);
    // SQLite's synchronous publish runs in a separate process so it cannot block the HTTP event
    // loop.
    writer = superviseWriter(
      {
        database: dbPath,
        retryMs: settings.ACTIVITY_REFRESH_SECONDS * 1000,
        spawn: () =>
          Bun.spawn({
            cmd: selfCommand(entryPath, "--refresh"),
            env,
            stdio: ["ignore", "inherit", "inherit"],
            // The channel closes when the service exits, even by SIGKILL, so the writer stops too.
            ipc: (message) => firstGeneration.observe(message),
          }),
        onStop: (reason, nextAt) =>
          firstGeneration.observe({ kind: "refresh-failed", reason, nextAt }),
      },
      lifetime.signal
    );
  })();
  let closing: Promise<void> | undefined;
  async function close() {
    lifetime.abort();
    await server.stop(true);
    await ready.catch(() => undefined);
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

/**
 * The writer's two store readers: the core's reads wait about two minutes over their tries; a
 * surface step has a 60 s budget for its preparation and its write, so its reads wait 17 s at
 * most, and a refused read past them fails only that surface.
 */
export function writerStores(env: NodeJS.ProcessEnv, create = createReader) {
  const warn =
    (reads: string) => (cause: unknown, attempt: number, attempts: number, delayMs: number) =>
      console.warn(
        `${reads} failed (${(cause as Error).message}); try ${attempt + 1} of ${attempts} in ${delayMs / 1000} s at the same cut`
      );
  return {
    store: create(env, {
      retry: { delaysMs: refreshRetryDelaysMs, onRetry: warn("Activity store read") },
    }),
    surfaceStore: create(env, {
      retry: {
        delaysMs: surfaceRetryDelaysMs,
        onRetry: warn("Activity surface step's store read"),
      },
    }),
  };
}

/** The writer's sources (the core's reads) and its surfaces, which read with the short retries. */
export function writerSetup(
  env: NodeJS.ProcessEnv,
  surfaces: readonly SurfaceModule[],
  { create = createReader, register = registerSurfaces } = {}
) {
  const { store, surfaceStore } = writerStores(env, create);
  return { sources: createSources(env, store), registry: register(surfaces, surfaceStore) };
}

async function refresh(env: NodeJS.ProcessEnv, surfaces: readonly SurfaceModule[]) {
  const settings = config.parse(env);
  const { sources, registry } = writerSetup(env, surfaces);
  // Without a revision the process's own start stands for the release: a restart then asks again
  // for every issue the store refused, which costs one read each and never holds one back.
  const model = registry.openWriter(
    resolve(settings.ACTIVITY_DB_PATH),
    settings.ACTIVITY_REVISION ?? `start-${Math.round(performance.timeOrigin)}`
  );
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
    model.sameExperimentSource(sources) &&
    model.hasCertifiedGeneration() &&
    saved.to - saved.from === retainedMs &&
    (fixedEnd === undefined || saved.to === fixedEnd);
  let nextRefreshAt = sameWindow ? saved.publishedAt + refreshMs : Date.now();
  console.info("Activity next refresh at", new Date(nextRefreshAt).toISOString());
  // The service shows the first build's stage, or its failure and the next try, until a
  // generation serves. A report that cannot be sent is dropped: a closed channel stops the writer.
  const report = (message: WriterMessage) => {
    try {
      process.send?.(message);
    } catch {}
  };
  try {
    while (!lifetime.signal.aborted) {
      const historyEndsAt = nextRefreshAt - surfaceHistoryReserveMs;
      if (Date.now() < historyEndsAt) {
        try {
          await model.fillHistory(historyEndsAt, lifetime.signal);
        } catch (cause) {
          if (!lifetime.signal.aborted) console.error("Activity history fill failed", cause);
        }
      }
      const waitMs = nextRefreshAt - Date.now();
      if (waitMs > 0) {
        await delay(waitMs, undefined, { signal: lifetime.signal });
      }
      lifetime.signal.throwIfAborted();
      const to = fixedEnd ?? Date.now();
      let failure: string | undefined;
      try {
        const generation = await model.refresh(
          sources,
          { from: to - retainedMs, to },
          lifetime.signal,
          (operation) => report({ kind: "refresh-operation", operation })
        );
        console.info(
          "Activity published generation",
          generation.id,
          "SQLite transaction ms",
          model.lastPublishMs()
        );
      } catch (cause) {
        if (!lifetime.signal.aborted) {
          console.error("Activity refresh failed", cause);
          // The model's refresh names only its stage and an SQLite code, never source data.
          failure = cause instanceof Error ? cause.message : "The refresh failed.";
        }
      }
      // After a failure as after a publish, the next try is one interval on; the log, the report
      // and the wait all take this one time.
      nextRefreshAt = Date.now() + refreshMs;
      if (failure !== undefined)
        report({ kind: "refresh-failed", reason: failure, nextAt: nextRefreshAt });
      if (!lifetime.signal.aborted)
        console.info("Activity next refresh at", new Date(nextRefreshAt).toISOString());
    }
  } catch (cause) {
    if (!lifetime.signal.aborted) throw cause;
  } finally {
    model.close();
    // An open IPC channel keeps this process alive after its work ends.
    process.disconnect?.();
  }
}

// How often a model worker checks for a newer generation's points to load.
const pointsCheckMs = 1_000;

async function read(
  env: NodeJS.ProcessEnv,
  surfaces: readonly SurfaceModule[],
  lane: "model" | "store"
) {
  const settings = config.parse(env);
  const store = createReader(env);
  const registry = registerSurfaces(surfaces, store);
  // A store worker serves only routes that wait on the transcript store, so it keeps no points.
  const model = openReadModel(resolve(settings.ACTIVITY_DB_PATH), { preload: lane !== "store" });
  serveReads(
    registry.routes({
      model,
      sources: createSources(env, store),
      dispatchOrigin: settings.ACTIVITY_DISPATCH_URL,
      answers: answersOf(settings),
    })
  );
  // After a publish, the worker loads the new generation's points in slices while it serves.
  const check = setInterval(() => {
    if (model.pointsBehind())
      model.loadPoints().catch((cause: unknown) => {
        console.error("An Activity read worker could not load the new activity points.", cause);
      });
  }, pointsCheckMs);
  check.unref();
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
      model: openReadModel(resolve(settings.ACTIVITY_DB_PATH), { preload: false }),
      sources: createSources(env, store),
      store,
      dispatchOrigin: settings.ACTIVITY_DISPATCH_URL,
      answers: answersOf(settings),
    },
    { send, receive: (handler) => process.on("message", handler) }
  );
}

/** Runs the mode named by `argv`. */
export async function runService(
  loadEntry: () => ServiceEntry | Promise<ServiceEntry>,
  argv: readonly string[] = process.argv,
  env: NodeJS.ProcessEnv = process.env
) {
  const mode = argv[2];
  switch (mode) {
    case "--refresh":
      await refresh(env, (await loadEntry()).surfaces);
      return;
    case "--read": {
      const lane = argv[3];
      if (lane !== "model" && lane !== "store")
        throw new Error(`A read worker's lane is "model" or "store", not ${JSON.stringify(lane)}.`);
      await read(env, (await loadEntry()).surfaces, lane);
      return;
    }
    case "--surface":
      await surfaceChild(env, (await loadEntry()).surfaces, argv[3] ?? "");
      return;
    case undefined:
    case "":
      break;
    default:
      throw new Error(`Unknown Activity process mode ${JSON.stringify(mode)}.`);
  }

  const { server, ready, stop } = await start(env, await loadEntry());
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

if (import.meta.main) {
  await runService(async () => ({ path: import.meta.path, surfaces: await loadSurfaceModules() }));
}
