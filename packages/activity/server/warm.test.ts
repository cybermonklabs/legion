import { expect, spyOn, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { type ServiceEntry, start } from "./index";
import { processRow } from "./process-row";
import * as readPool from "./read-pool";
import {
  childProcesses,
  probeServiceEntry,
  type ServiceRoute,
  serviceSettings,
} from "./service.fixture";
import { storeAnswer, withReplicaFixture } from "./sources/store.fixture";
import * as warm from "./warm";

const chunk = 8 * 1024 * 1024;
// A busy shared disk must not set the time of a row that writes SQLite files. The rows keep up to
// three chunks under the root at once; the need is twice that, rounded up to a power of two.
// Each row makes its folders in one folder of the file, which is removed once after the last
// row: each removal starts a process, and one after each row took seconds of the file's time.
const tempRoot = temporaryDirectory("activity-warm", {
  root: memoryRoot({ need: 8 * chunk }),
});
const temp = (suffix?: string) => mkdtempSync(join(tempRoot, `${suffix ?? "row"}-`));
// The service's entry, written once in a folder of the file. Its processes load no Activity
// surface module, which took most of each one's start: the rows read only `/api/eager`.
const entryRoot = temporaryDirectory("activity-warm-entry", { root: bunModuleRoot() });
let entryWritten: Promise<ServiceEntry> | undefined;
const headers = { "Tailscale-User-Login": "operator@example.com" };

test("reads the whole file in order and reports progress up to one", async () => {
  const path = join(await temp(), "model.sqlite");
  // Larger than one read chunk, and not a multiple of it.
  await Bun.write(path, new Uint8Array(chunk * 2 + 12_345).fill(7));
  const progress: number[] = [];
  await warm.warmFile(path, (fraction) => progress.push(fraction), new AbortController().signal);
  expect(progress[0]).toBe(0);
  expect(progress.at(-1)).toBe(1);
  expect(progress).toHaveLength(4);
  expect(progress).toEqual([...progress].sort((a, b) => a - b));
});

test("an empty file is ready at once", async () => {
  const path = join(await temp(), "empty.sqlite");
  await Bun.write(path, "");
  const progress: number[] = [];
  await warm.warmFile(path, (fraction) => progress.push(fraction), new AbortController().signal);
  expect(progress).toEqual([1]);
});

test("a stop during warm-up ends the read before the next chunk", async () => {
  const path = join(await temp(), "model.sqlite");
  await Bun.write(path, new Uint8Array(chunk * 3).fill(7));
  const controller = new AbortController();
  const progress: number[] = [];
  const warming = warm.warmFile(
    path,
    (fraction) => {
      progress.push(fraction);
      if (fraction > 0) controller.abort(new Error("The service is stopping."));
    },
    controller.signal
  );
  await expect(warming).rejects.toThrow("The service is stopping.");
  expect(progress).toEqual([0, 1 / 3]);
});

/** Starts the service with a store that returns no rows. The caller stops both. */
async function startWithStore(extra: Record<string, string> = {}) {
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: withReplicaFixture(() => storeAnswer("")),
  });
  const settings = { ...(await serviceSettings(await temp(), store.url)), ...extra };
  entryWritten ??= probeServiceEntry(entryRoot);
  const service = await start(settings, await entryWritten);
  return {
    settings,
    service,
    get: (route: ServiceRoute) => fetch(new URL(route, service.server.url), { headers }),
    async stop() {
      await service.stop();
      await store.stop(true);
    },
  };
}

// The first step of `stop` is to stop the HTTP server. Once that has ended and one more event-loop
// turn has passed, a stop that does not wait for the warm-up or the worker start has ended too.
async function afterServerStop(server: { stop(closeActiveConnections: boolean): Promise<void> }) {
  await server.stop(true);
  await new Promise((resolve) => setImmediate(resolve));
}

processRow(
  "the service warms its read model file before it serves data or starts a read worker",
  async () => {
    const realWarm = warm.warmFile;
    const gate = Promise.withResolvers<void>();
    const warmed: string[] = [];
    const warmUp = spyOn(warm, "warmFile").mockImplementation(async (path, onProgress, signal) => {
      warmed.push(path);
      onProgress(0.4);
      await gate.promise;
      await realWarm(path, onProgress, signal);
    });
    const running = await startWithStore();
    try {
      const waiting = await running.get("/api/eager");
      expect([waiting.status, (await waiting.json()).error.code]).toEqual([503, "warming"]);
      expect(warmed).toEqual([running.settings.ACTIVITY_DB_PATH]);
      expect(childProcesses(process.pid)).not.toContain("--read");
      gate.resolve();
      await running.service.ready;
      const served = await running.get("/api/eager");
      expect([served.status, await served.json()]).toEqual([200, 1]);
    } finally {
      gate.resolve();
      warmUp.mockRestore();
      await running.stop();
    }
  }
);

processRow("a stop during warm-up ends the read and is not a failure to load", async () => {
  // A warm-up that ends only when its signal aborts, as a long read of a cold file does. The test
  // ends it itself when it cleans up, so a failure does not leave the stop waiting.
  const cleanup = new AbortController();
  const warmUp = spyOn(warm, "warmFile").mockImplementation((_path, _onProgress, signal) => {
    const ended = Promise.withResolvers<void>();
    for (const stop of [signal, cleanup.signal])
      stop?.addEventListener("abort", () => ended.reject(stop.reason), { once: true });
    return ended.promise;
  });
  const running = await startWithStore();
  try {
    expect(warmUp).toHaveBeenCalledTimes(1);
    await settled("the stop to end the warm-up", running.stop());
    await running.service.ready;
    expect(childProcesses(process.pid)).not.toContain("--read");
  } finally {
    cleanup.abort();
    warmUp.mockRestore();
    await running.stop();
  }
});

processRow("a stop during warm-up waits for the warm-up to end", async () => {
  // A warm-up that ends only when the test lets it, as a chunk read already in progress does.
  const gate = Promise.withResolvers<void>();
  const warmUp = spyOn(warm, "warmFile").mockImplementation(() => gate.promise);
  const running = await startWithStore();
  let stopped = false;
  try {
    const stopping = running.stop().then(() => {
      stopped = true;
    });
    await afterServerStop(running.service.server);
    expect(stopped).toBe(false);
    gate.resolve();
    await settled("the stop to end", stopping);
    await running.service.ready;
    expect(childProcesses(process.pid)).not.toContain("--read");
  } finally {
    gate.resolve();
    warmUp.mockRestore();
    await running.stop();
  }
});

processRow("a stop while read workers start waits for their start to end", async () => {
  const gate = Promise.withResolvers<void>();
  const warmUp = spyOn(warm, "warmFile").mockResolvedValue(undefined);
  // A read pool that is still starting, and that stops starting only when the test lets it.
  const pool = spyOn(readPool, "startReadPool").mockImplementation(async () => {
    await gate.promise;
    throw new Error("The read pool stopped before it started.");
  });
  const running = await startWithStore();
  let stopped = false;
  try {
    await until("the read workers to start", () => pool.mock.calls.length > 0);
    const stopping = running.stop().then(() => {
      stopped = true;
    });
    await afterServerStop(running.service.server);
    expect(stopped).toBe(false);
    gate.resolve();
    await settled("the stop to end", stopping);
    await running.service.ready;
  } finally {
    gate.resolve();
    pool.mockRestore();
    warmUp.mockRestore();
    await running.stop();
  }
});
