import assert from "node:assert/strict";
import { readdirSync, readFileSync, readlinkSync } from "node:fs";
import { mkdtemp, rm } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type { Generation } from "../server/model";
import type { StoreReader } from "../server/sources/store";
import type { Sources } from "../server/sources/types";
import { loadSurfaceModules } from "../server/surface-modules";
import { registerSurfaces } from "../server/surface-registry";
import { fixtureSources, fixtureStore } from "./fixture";

export { callerHeader } from "../server/http";
export const caller = "fixture-caller:opaque_17";
export const revision = "fixture-preview-revision-17";
const listeningPrefix = "Activity listening at ";
const writerStartMs = 5_000;

/** Listening TCP sockets held by a process and its descendants, read from /proc. */
export function listeningSockets(root: number): number {
  const children = new Map<number, number[]>();
  for (const name of readdirSync("/proc")) {
    if (!/^\d+$/.test(name)) continue;
    let stat: string;
    try {
      stat = readFileSync(`/proc/${name}/stat`, "utf8");
    } catch {
      continue;
    }
    // The fields after the command name: state, then the parent's process ID.
    const parent = Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]);
    children.set(parent, [...(children.get(parent) ?? []), Number(name)]);
  }
  const tree = [root];
  for (let i = 0; i < tree.length; i++) tree.push(...(children.get(tree[i] ?? -1) ?? []));
  const sockets = new Set<string>();
  for (const pid of tree) {
    let descriptors: string[] = [];
    try {
      descriptors = readdirSync(`/proc/${pid}/fd`);
    } catch {
      continue;
    }
    for (const descriptor of descriptors) {
      try {
        const inode = /^socket:\[(\d+)\]$/.exec(readlinkSync(`/proc/${pid}/fd/${descriptor}`))?.[1];
        if (inode) sockets.add(inode);
      } catch {}
    }
  }
  let count = 0;
  for (const table of ["/proc/net/tcp", "/proc/net/tcp6"]) {
    let text = "";
    try {
      text = readFileSync(table, "utf8");
    } catch {
      continue;
    }
    for (const line of text.split("\n").slice(1)) {
      const fields = line.trim().split(/\s+/);
      // State 0A is LISTEN; field 10 is the socket's inode.
      if (fields[3] === "0A" && sockets.has(fields[9] ?? "")) count++;
    }
  }
  return count;
}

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

// The surface modules load once, as this file loads. Their first load reads hundreds of files;
// a fixture made in a test row then reads none of them in the row's time.
const surfaceModules = await loadSurfaceModules();

/** Builds the route registry with the same synthetic store for fixture writes and reads. */
export async function fixtureRegistry(store: StoreReader) {
  return registerSurfaces(surfaceModules, store);
}

interface FixtureOptions {
  sources?: (from: number, to: number) => Sources;
  store?: (from: number, to: number) => StoreReader;
}

/** Publishes a synthetic model and rejects reported surface preparation and write failures. */
export async function withFixture<T>(
  use: (fixture: Fixture) => Promise<T>,
  { sources = fixtureSources, store = fixtureStore }: FixtureOptions = {}
): Promise<T> {
  const originalDatabase = process.env.ACTIVITY_DB_PATH;
  // The refresh commits a model file of about 44 MB many times, and on a busy shared disk each
  // commit's sync can take seconds, so the file is kept in memory where there is room.
  const directory = await mkdtemp(
    join(memoryRoot({ need: 128 * 1024 * 1024 }), "activity-preview-")
  );
  try {
    // A rolling hours window ends at the generation's cut. Pin the cut to one UTC minute per run.
    const to = Math.floor(Date.now() / 60_000) * 60_000;
    const from = to - 168 * 3_600_000;
    const dbPath = join(directory, "activity.sqlite");
    const model = (await fixtureRegistry(store(from, to))).openWriter(dbPath);
    let generation: Generation;
    const failures: string[] = [];
    const logError = console.error;
    try {
      process.env.ACTIVITY_DB_PATH = dbPath;
      console.error = (...args) => {
        const [message] = args;
        if (typeof message === "string" && /^Activity could not (?:prepare|write) /u.test(message))
          failures.push(message);
        logError(...args);
      };
      generation = await model.refresh(
        sources(from, to),
        { from, to, observedAt: to },
        AbortSignal.timeout(30_000)
      );
    } finally {
      console.error = logError;
      if (originalDatabase === undefined) delete process.env.ACTIVITY_DB_PATH;
      else process.env.ACTIVITY_DB_PATH = originalDatabase;
      model.close();
    }
    if (failures.length > 0) throw new Error(failures.join("\n"));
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

async function* lines(stream: ReadableStream<Uint8Array>) {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let pending = "";
  for (let next = await reader.read(); !next.done; next = await reader.read()) {
    const split = (pending + decoder.decode(next.value, { stream: true })).split("\n");
    pending = split.pop() ?? "";
    yield* split;
  }
  pending += decoder.decode();
  if (pending) yield pending;
}

export async function withServer<T>(
  artifact: string,
  fixture: Fixture,
  use: (base: URL, elapsed: () => number) => Promise<T>
): Promise<T> {
  // The store never answers, so while the server runs the writer can neither replace the fixture
  // generation nor record a refresh failure. Only the writer reads the store, so a request shows the
  // writer runs in refresh mode.
  const firstStoreRequest = Promise.withResolvers<{ request: string; at: number }>();
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    fetch(request) {
      firstStoreRequest.resolve({
        request: `${request.method} ${new URL(request.url).pathname}`,
        at: elapsed(),
      });
      return Promise.withResolvers<Response>().promise;
    },
  });
  const started = performance.now();
  function elapsed() {
    return performance.now() - started;
  }
  try {
    const server = Bun.spawn([join(artifact, "activity-server")], {
      cwd: dirname(fixture.dbPath),
      env: {
        ACTIVITY_WEB_DIST: join(artifact, "web"),
        ACTIVITY_DB_PATH: fixture.dbPath,
        ACTIVITY_PORT: "0",
        ACTIVITY_REVISION: revision,
        // The writer keeps 192 hours, not the fixture's 168, so it starts a refresh at once.
        ACTIVITY_REFRESH_HOURS: "192",
        ACTIVITY_REFRESH_TO: new Date(fixture.to).toISOString(),
        ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
      },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
    const listeners: URL[] = [];
    const listening = Promise.withResolvers<URL>();
    const output = (async () => {
      for await (const line of lines(server.stdout)) {
        console.log(`[${elapsed().toFixed(1)} ms] ${line}`);
        if (line.startsWith(listeningPrefix)) {
          const url = new URL(line.slice(listeningPrefix.length).trim());
          listeners.push(url);
          listening.resolve(url);
        }
      }
      listening.reject(
        new Error(
          `activity-server stopped (exit ${await server.exited}) before reporting its listener`
        )
      );
    })();
    const errors = (async () => {
      for await (const line of lines(server.stderr))
        console.error(`[${elapsed().toFixed(1)} ms] ${line}`);
    })();
    let result: T;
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
      const writing = await Promise.race([
        firstStoreRequest.promise,
        delay(Math.max(0, writerStartMs - elapsed()), null, { ref: false }),
      ]);
      assert.ok(
        writing,
        `The writer sent no store request within ${writerStartMs} ms of the server start, and ${listeners.length} servers reported a listener. The writer child did not start in refresh mode.`
      );
      console.log(
        `[${writing.at.toFixed(1)} ms] Writer in refresh mode: first store request ${writing.request}`
      );
      // A child that starts another server listens without printing anything first, so count the
      // sockets, not only the lines.
      const sockets = listeningSockets(server.pid);
      assert.equal(
        sockets,
        1,
        `Expected one listening socket in the service's processes, got ${sockets}`
      );
      result = await use(base, elapsed);
    } finally {
      server.kill();
      const exited = await Promise.race([server.exited, delay(2_000, null, { ref: false })]);
      if (exited === null) {
        server.kill("SIGKILL");
        await server.exited;
      }
      await Promise.all([output, errors]);
    }
    // Read after the process exits: a second server prints its line after the first one starts.
    assert.equal(
      listeners.length,
      1,
      `Expected one listener, got ${listeners.length}: ${listeners.map(String).join(", ")}`
    );
    return result;
  } finally {
    await store.stop(true);
  }
}
