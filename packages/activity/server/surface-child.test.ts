import { describe, expect, test } from "bun:test";
import { join, resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { openReadModel } from "./model";
import { processFixture, processRowMs } from "./process-row";
import { childProcesses, serviceEntry, serviceSettings, startService } from "./service.fixture";
import { storeAnswer } from "./sources/store.fixture";
import { residentBytes } from "./surface-child";
import type { MainRouteDependencies, SurfaceChild, SurfaceModule } from "./surface-modules";

const temp = temporaryDirectories("activity-surface-child");
const entries = temporaryDirectories("activity-surface-entry", { root: bunModuleRoot() });
const headers = { "Tailscale-User-Login": "operator@example.com" };

function alive(pid: number) {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

// Fails if the reading is not the process's resident memory, or if a process that is gone reads
// as zero instead of unknown.
test("residentBytes reads a live process's resident memory and nothing for a gone one", async () => {
  const own = residentBytes(process.pid);
  expect(own).toBeGreaterThan(10_000_000);
  expect(Math.abs((own ?? 0) - process.memoryUsage().rss)).toBeLessThan(200_000_000);
  const child = Bun.spawn([process.execPath, "-e", "0"]);
  await child.exited;
  expect(residentBytes(child.pid)).toBeUndefined();
});

describe("", () => {
  const getFixture = processFixture(
    "a main route starts its surface's child process, which answers over IPC from its own read model and store",
    async () => {
      const path = join(entries(), "entry.ts");
      await Bun.write(
        path,
        `import { isMainThread } from "node:worker_threads";
import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
import { serviceEntry } from ${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))};
await runService(async () => {
  if (!isMainThread) throw new Error("The launcher worker loaded the service entry.");
  return { ...(await serviceEntry()), path: import.meta.path };
});
`
      );
      return startService(temp(), { ...(await serviceEntry()), path });
    },
    (service) => service.stop()
  );
  test(
    "a main route starts its surface's child process, which answers over IPC from its own read model and store",
    async () => {
      restartRowGuard(processRowMs);
      const service = getFixture();
      try {
        const response = await service.get("/api/probe/ask?question=where");
        expect(response.status).toBe(200);
        const answer = await response.json();
        expect(answer).toEqual({
          type: "answer",
          pid: expect.any(Number),
          question: "where",
          database: resolve(service.settings.ACTIVITY_DB_PATH),
          store: "function",
          points: expect.any(Boolean),
        });
        expect(answer.pid).not.toBe(process.pid);
        await until("the answered child to exit", () => !alive(answer.pid));
      } finally {
        await service.stop();
      }
    },
    processRowMs
  );
});

test(
  "a surface child opens the read model without packed activity points, which no pool would refresh",
  async () => {
    useRowGuard(processRowMs);
    const service = await startService(temp());
    const view = openReadModel(resolve(service.settings.ACTIVITY_DB_PATH), { preload: false });
    try {
      // The writer's first publish prepares the Timeline's indexes, so a worker would load points.
      await until("the first generation with Timeline indexes", () => {
        const current = view.current();
        return current !== null && view.hasTimelineIndexes(current.id);
      });
      const worker = openReadModel(resolve(service.settings.ACTIVITY_DB_PATH));
      try {
        expect(worker.activityPointsFor(worker.current()?.id ?? "")).toBeDefined();
      } finally {
        worker.close();
      }
      const response = await service.get("/api/probe/ask?question=points");
      expect(response.status).toBe(200);
      expect((await response.json()).points).toBe(false);
    } finally {
      view.close();
      await service.stop();
    }
  },
  processRowMs
);

describe("", () => {
  const getFixture = processFixture(
    "a main route that kills its child on cancel stops the child when the caller hangs up",
    () => startService(temp()),
    (service) => service.stop()
  );
  test(
    "a main route that kills its child on cancel stops the child when the caller hangs up",
    async () => {
      restartRowGuard(processRowMs);
      const service = getFixture();
      try {
        const caller = new AbortController();
        const asked = service.get("/api/probe/ask?question=hang", caller.signal);
        const pid: number = await until(
          "the child to start",
          async () => (await (await service.get("/api/probe/running")).json())[0]
        );
        expect(alive(pid)).toBe(true);
        const cancelled = performance.now();
        caller.abort();
        await expect(asked).rejects.toThrow();
        await until("the cancelled child to exit", async () => {
          const running = await (await service.get("/api/probe/running")).json();
          return running.length === 0;
        });
        // Well before the 4 s request deadline, which also aborts the route's signal.
        expect(performance.now() - cancelled).toBeLessThan(2_000);
        expect(alive(pid)).toBe(false);
      } finally {
        await service.stop();
      }
    },
    processRowMs
  );
});

// Fails if a main route can start a child after the service has begun to stop, because the stop
// kills only the children it knows of when it begins.
test(
  "a main route cannot start a surface child once the service stops",
  async () => {
    useRowGuard(processRowMs);
    const entry = await serviceEntry();
    let deps: MainRouteDependencies | undefined;
    const capture: SurfaceModule = {
      routes: () => [],
      mainRoutes(given) {
        deps = given;
        return [];
      },
    };
    const service = await startService(temp(), {
      ...entry,
      surfaces: [...entry.surfaces, capture],
    });
    await service.stop();
    let child: SurfaceChild | undefined;
    try {
      expect(() => {
        child = deps?.spawnSurface("probe", () => undefined);
      }).toThrow("The Activity service is stopping.");
      expect(deps).toBeDefined();
    } finally {
      child?.kill("SIGKILL");
    }
  },
  processRowMs
);

test(
  "the service process exits on SIGTERM and stops the surface child processes it started",
  async () => {
    useRowGuard(processRowMs);
    const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => storeAnswer("") });
    const entry = await serviceEntry();
    const service = Bun.spawn({
      cmd: [process.execPath, entry.path],
      env: await serviceSettings(temp(), store.url),
      stdout: "pipe",
      stderr: "ignore",
    });
    const children = () => childProcesses(service.pid);
    try {
      const lines = service.stdout.getReader();
      let printed = "";
      // The service listens at once and serves data once it says it is ready.
      while (!printed.includes("Activity ready")) {
        const chunk = await lines.read();
        if (chunk.done) throw new Error("The service stopped before it was ready.");
        printed += new TextDecoder().decode(chunk.value);
      }
      const url = /Activity listening at (\S+)/.exec(printed)?.[1] ?? "";
      const kept = await fetch(new URL("/api/probe/keep", url), { headers });
      expect(kept.status).toBe(200);
      const pid: number = await kept.json();
      expect(children()).toContain(`--surface probe`);
      service.kill("SIGTERM");
      expect(await settled("the service to exit", service.exited)).toBe(0);
      expect(children()).toBe("");
      expect(alive(pid)).toBe(false);
    } finally {
      service.kill("SIGKILL");
      await store.stop(true);
    }
  },
  processRowMs
);
