import { mkdir, open } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { z } from "zod";
import { serveAssets } from "./assets";
import { createHandler } from "./http";
import { openReadModel } from "./model";
import { createSources } from "./sources";
import { createReader } from "./sources/store";
import { loadSurfaceModules } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";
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
  ACTIVITY_REFRESH_SECONDS: positiveInteger.default(300),
  ACTIVITY_REFRESH_TO: z.iso.datetime().optional(),
});

export async function start(env: NodeJS.ProcessEnv = process.env) {
  const settings = config.parse(env);
  const web = resolve(settings.ACTIVITY_WEB_DIST);
  if (!(await Bun.file(resolve(web, "index.html")).exists()))
    throw new Error("Build the Activity web app before starting the service.");
  const dbPath = resolve(settings.ACTIVITY_DB_PATH);
  await mkdir(dirname(dbPath), { recursive: true, mode: 0o700 });
  const store = createReader(env);
  const sources = createSources(env, store);
  const registry = registerSurfaces(await loadSurfaceModules(), store);
  try {
    await (await open(dbPath, "wx", 0o600)).close();
  } catch (cause) {
    if (!(cause instanceof Error && "code" in cause && cause.code === "EEXIST")) throw cause;
  }
  registry.openWriter(dbPath).close();
  const model = openReadModel(dbPath);
  const routes = registry.routes({
    model,
    sources,
    dispatchOrigin: settings.ACTIVITY_DISPATCH_URL,
  });

  const assets = serveAssets(web);
  const fetch = createHandler(routes, {
    revision: settings.ACTIVITY_REVISION,
    asset: (_request, path) => assets(path),
  });
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: settings.ACTIVITY_PORT,
    fetch,
  });

  // SQLite's synchronous publish runs in a separate process so it cannot block the HTTP event loop.
  const lifetime = new AbortController();
  const writer = superviseWriter(
    {
      database: dbPath,
      retryMs: settings.ACTIVITY_REFRESH_SECONDS * 1000,
      spawn: () =>
        Bun.spawn({
          cmd: [process.execPath, import.meta.path, "--refresh"],
          env,
          stdout: "inherit",
          stderr: "inherit",
        }),
    },
    lifetime.signal
  );
  let closing: Promise<void> | undefined;
  async function close() {
    lifetime.abort();
    await server.stop(true);
    await writer;
    model.close();
  }
  return { server, stop: () => (closing ??= close()) };
}

async function refresh(env: NodeJS.ProcessEnv) {
  const settings = config.parse(env);
  const store = createReader(env);
  const sources = createSources(env, store);
  const registry = registerSurfaces(await loadSurfaceModules(), store);
  const model = registry.openWriter(resolve(settings.ACTIVITY_DB_PATH));
  const lifetime = new AbortController();
  const stop = () => lifetime.abort();
  process.once("SIGINT", stop);
  process.once("SIGTERM", stop);
  const fixedEnd =
    settings.ACTIVITY_REFRESH_TO === undefined
      ? undefined
      : Date.parse(settings.ACTIVITY_REFRESH_TO);
  const retainedMs = settings.ACTIVITY_REFRESH_HOURS * 3_600_000;
  const refreshMs = settings.ACTIVITY_REFRESH_SECONDS * 1_000;
  const saved = model.current();
  const sameWindow =
    saved &&
    saved.refreshError === null &&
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
  }
}

if (import.meta.main) {
  if (process.argv[2] === "--refresh") {
    await refresh(process.env);
  } else {
    const { server, stop } = await start();
    const onSignal = () => {
      void stop();
    };
    process.once("SIGINT", onSignal);
    process.once("SIGTERM", onSignal);
    console.info(`Activity listening at ${server.url}`);
  }
}
