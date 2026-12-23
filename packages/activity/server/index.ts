import { mkdir } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { z } from "zod";
import { serveAssets } from "./assets";
import { createHandler } from "./http";
import { openModel, openReadModel } from "./model";
import { createSources } from "./sources";
import { loadSurfaceModules } from "./surface-modules";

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
  const sources = createSources(env);
  const surfaces = await loadSurfaceModules();
  if (!surfaces.length) throw new Error("The Activity build has no registered surfaces.");
  openModel(
    dbPath,
    surfaces.flatMap((surface) => surface.migrations ?? [])
  ).close();
  const model = openReadModel(dbPath);
  const routes = surfaces.flatMap((surface) =>
    surface.routes({ model, sources, dispatchOrigin: settings.ACTIVITY_DISPATCH_URL })
  );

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
  const writer = Bun.spawn({
    cmd: [process.execPath, import.meta.path, "--refresh"],
    env,
    stdout: "inherit",
    stderr: "inherit",
  });
  let closing: Promise<void> | undefined;
  void writer.exited.then((code) => {
    if (closing === undefined) console.error("The Activity writer stopped.", code);
  });
  async function close() {
    if (writer.exitCode === null) writer.kill("SIGTERM");
    await server.stop(true);
    await writer.exited;
    model.close();
  }
  return { server, stop: () => (closing ??= close()) };
}

async function refresh(env: NodeJS.ProcessEnv) {
  const settings = config.parse(env);
  const sources = createSources(env);
  const surfaces = await loadSurfaceModules();
  const steps = surfaces.flatMap((surface) => surface.refresh ?? []);
  const model = openModel(
    resolve(settings.ACTIVITY_DB_PATH),
    surfaces.flatMap((surface) => surface.migrations ?? [])
  );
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
          lifetime.signal,
          steps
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
