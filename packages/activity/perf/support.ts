import assert from "node:assert/strict";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { type Generation, openModel } from "../server/model";
import { loadSurfaceModules } from "../server/surface-modules";
import { fixtureSources } from "./fixture";

export const callerHeader = "Tailscale-User-Login";
export const caller = "fixture-caller:opaque_17";
export const revision = "fixture-preview-revision-17";

export interface Fixture {
  dbPath: string;
  from: number;
  to: number;
  generation: string;
  publishedAt: string;
}

export function artifactDirectory(): string {
  const runfile = process.env.BUN_RUNNER_RUNFILE_ONLY_ACTIVITY_PREVIEW;
  if (runfile) {
    const root = process.env.TEST_SRCDIR;
    assert.ok(root, "Bazel did not supply TEST_SRCDIR");
    return join(root, runfile);
  }
  const directory = Bun.argv[2];
  assert.ok(directory, "Pass the Bazel preview output directory as the first argument");
  return resolve(directory);
}

export async function withFixture<T>(use: (fixture: Fixture) => Promise<T>): Promise<T> {
  const directory = await mkdtemp(join(tmpdir(), "activity-preview-"));
  try {
    // The public hours URLs take the wall clock. Pin one UTC minute per test run
    // and leave a ten-minute margin before the first recorded activity.
    const to = Math.floor(Date.now() / 60_000) * 60_000;
    const from = to - 168 * 3_600_000;
    const dbPath = join(directory, "activity.sqlite");
    const surfaces = await loadSurfaceModules();
    const model = openModel(
      dbPath,
      surfaces.flatMap((surface) => surface.migrations ?? [])
    );
    let generation: Generation;
    try {
      generation = await model.refresh(
        fixtureSources(from, to),
        { from, to, observedAt: to },
        AbortSignal.timeout(30_000),
        surfaces.flatMap((surface) => surface.refresh ?? [])
      );
    } finally {
      model.close();
    }
    return await use({
      dbPath,
      from,
      to,
      generation: generation.id,
      publishedAt: new Date(generation.publishedAt).toISOString(),
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

export async function withServer<T>(
  artifact: string,
  fixture: Fixture,
  use: (base: URL) => Promise<T>
): Promise<T> {
  // This unavailable source cannot overwrite the published generation or send requests to a live store.
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => new Response(null, { status: 503 }),
  });
  try {
    const process = Bun.spawn([join(artifact, "activity-server")], {
      cwd: dirname(fixture.dbPath),
      env: {
        ACTIVITY_WEB_DIST: join(artifact, "web"),
        ACTIVITY_DB_PATH: fixture.dbPath,
        ACTIVITY_PORT: "0",
        ACTIVITY_REVISION: revision,
        ACTIVITY_REFRESH_TO: new Date(fixture.to).toISOString(),
        ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
      },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "inherit",
    });
    const listening = Promise.withResolvers<URL>();
    const prefix = "Activity listening at ";
    const output = (async () => {
      let pending = "";
      for await (const text of process.stdout.pipeThrough(new TextDecoderStream())) {
        const lines = (pending + text).split("\n");
        pending = lines.pop() ?? "";
        for (const line of lines) {
          console.log(line);
          if (line.startsWith(prefix)) listening.resolve(new URL(line.slice(prefix.length).trim()));
        }
      }
      throw new Error(
        `activity-server stopped (exit ${await process.exited}) before reporting its listener`
      );
    })().catch(listening.reject);
    try {
      const base = await Promise.race([
        listening.promise,
        delay(10_000, undefined, { ref: false }).then(() => {
          throw new Error("activity-server did not report its listener within 10 seconds");
        }),
      ]);
      assert.equal(base.protocol, "http:");
      assert.equal(base.hostname, "127.0.0.1");
      assert.ok(base.port, "activity-server did not report its assigned port");
      return await use(base);
    } finally {
      process.kill();
      const exited = await Promise.race([process.exited, delay(2_000, null, { ref: false })]);
      if (exited === null) {
        process.kill("SIGKILL");
        await process.exited;
      }
      await output;
    }
  } finally {
    await store.stop(true);
  }
}
