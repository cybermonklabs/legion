import { expect } from "bun:test";
import { existsSync, mkdirSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { askJobSchema } from "../../../shared/ask";
import { type ApiRoute, apiRoutes } from "../../../shared/routes";
import { createHandler } from "../../http";
import { start } from "../../index";
import { openModel } from "../../model";
import { processRow, processRowWithSetup } from "../../process-row";
import { childProcesses } from "../../service.fixture";
import { storeAnswer, withReplicaFixture } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { checkSurfaceLauncher, spawnSurfaceChild } from "../../surface-child";
import type { SurfaceChild } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";
import { refresh as timelineRefresh } from "../timeline/storage";
import { type AskSpawnControl, controlAskSpawn } from "./launch.fixture";
import { askServiceEntry } from "./service.fixture";

const temp = temporaryDirectories("activity-ask-service", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
const headers = { "Tailscale-User-Login": "operator@example.com" };
const issues: Sources = {
  async *issues() {
    yield { key: "DEMO-1", title: "Root", status: "in_progress", project: "DEMO", ancestors: [] };
    yield { key: "DEMO-2", title: "Child", status: "todo", project: "DEMO", ancestors: ["DEMO-1"] };
  },
  async *memberships() {},
  async *experiments() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

async function answer(url: URL, init: RequestInit = {}) {
  const response = await fetch(url, { ...init, headers: { ...headers, ...init.headers } });
  return { status: response.status, body: await response.json() };
}

/** A saved generation, a store that answers with `fetch`, and the service settings that name them. */
async function askSettings(fetch: (request: Request) => Response | Promise<Response>) {
  const directory = temp();
  const web = join(directory, "web");
  await Bun.write(join(web, "index.html"), "<!doctype html>");
  mkdirSync(join(directory, "data"), { mode: 0o700 });
  const database = join(directory, "data", "model.sqlite");
  const { surfaces } = askServiceEntry;
  const writer = openModel(
    database,
    surfaces.flatMap((surface) => surface.migrations ?? [])
  );
  const to = Date.now();
  const controller = new AbortController();
  const publishing = writer.refresh(
    issues,
    { from: to - 3_600_000, to },
    controller.signal,
    timelineRefresh()
  );
  try {
    await settled("the Ask fixture's saved generation", publishing);
  } finally {
    controller.abort();
    await publishing.catch(() => undefined);
    writer.close();
  }
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    fetch: withReplicaFixture(fetch),
  });
  return {
    settings: {
      ACTIVITY_WEB_DIST: web,
      ACTIVITY_DB_PATH: database,
      ACTIVITY_PORT: "0",
      ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
      ACTIVITY_REFRESH_HOURS: "1",
      ACTIVITY_REFRESH_SECONDS: "3600",
      ACTIVITY_READ_WORKERS: "1",
    },
    selection: `root=DEMO-1&from=${new Date(to - 3_000_000).toISOString()}&to=${new Date(to - 1_000).toISOString()}`,
    stopStore: () => store.stop(true),
  };
}

function routesAt(server: { readonly url: URL }) {
  return (route: ApiRoute, query = "") => {
    const url = new URL(route, server.url);
    url.search = query;
    return url;
  };
}

/**
 * Stands in, in this process, for the processes that the service starts from `entry`: its writer,
 * and its read workers but the first `real` of the model lane, which start as processes. A stand-in
 * read worker answers no read. With no real one, it says at once that it has loaded the read
 * model, so that the service serves; beside a real one, it never says so, so that the pool sends
 * every read to the real one. The writer stand-in waits for its stop. Returns the undo, after
 * which every start is a real one again, also through a patch made over this one.
 */
function workersInThisProcess(entry: string, real: number) {
  const spawn = Bun.spawn;
  let active = true;
  let realLeft = real;
  const standIn = new Proxy(spawn, {
    apply(target, receiver, args) {
      const options = args[0];
      const [, path, mode, lane] = Array.isArray(options) ? options : options.cmd;
      if (!active || path !== entry || (mode !== "--read" && mode !== "--refresh")) {
        return Reflect.apply(target, receiver, args);
      }
      if (mode === "--read" && lane === "model" && realLeft > 0) {
        realLeft--;
        return Reflect.apply(target, receiver, args);
      }
      const exited = Promise.withResolvers<number>();
      const worker = {
        exited: exited.promise,
        send() {},
        kill() {
          exited.resolve(0);
        },
      };
      if (mode === "--read" && real === 0) {
        queueMicrotask(() => options.ipc({ type: "ready", operations: [] }, worker));
      }
      return worker;
    },
  });
  Bun.spawn = standIn;
  return () => {
    active = false;
    if (Bun.spawn === standIn) Bun.spawn = spawn;
  };
}

/**
 * Starts the real service over a saved generation and a store that answers with `fetch`. With
 * `realReadWorkers`, its writer and its other read workers stand in this process
 * (`workersInThisProcess`), for a row whose fact needs no more of them.
 */
async function startAsk(
  fetch: (request: Request) => Response | Promise<Response>,
  { realReadWorkers }: { realReadWorkers?: 0 | 1 } = {}
) {
  const { settings, selection, stopStore } = await askSettings(fetch);
  const restoreSpawn =
    realReadWorkers === undefined
      ? undefined
      : workersInThisProcess(askServiceEntry.path, realReadWorkers);
  async function release() {
    try {
      restoreSpawn?.();
    } finally {
      await stopStore();
    }
  }
  try {
    const service = await start(settings, askServiceEntry);
    // The service starts its read workers and writer before it is ready, so a row that patches
    // `Bun.spawn` after that patches the real one.
    if (restoreSpawn) void service.ready.then(restoreSpawn, restoreSpawn);
    let closing: Promise<void> | undefined;
    async function close() {
      try {
        await service.stop();
      } finally {
        await release();
      }
    }
    return {
      service,
      at: routesAt(service.server),
      selection,
      stop: () => (closing ??= close()),
    };
  } catch (cause) {
    await release();
    throw cause;
  }
}

/**
 * The service's Ask routes and its process launcher, as `start` builds them, on the same settings
 * but with no read workers and no writer. A row whose facts are the Ask job table's and the
 * launcher's runs on these routes, and so starts no process but its questions' own.
 */
async function askRoutes() {
  const { settings, selection, stopStore } = await askSettings(() => storeAnswer(""));
  try {
    checkSurfaceLauncher();
    const registry = registerSurfaces(askServiceEntry.surfaces, async function* () {});
    const children = new Set<SurfaceChild>();
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: createHandler(
        registry.mainRoutes({
          issueTimelineVisibility() {
            throw new Error("A question that never answered has no saved answer to check.");
          },
          spawnSurface(name, receive) {
            registry.surfaceProcess(name);
            const child = spawnSurfaceChild(askServiceEntry.path, settings, name, receive);
            children.add(child);
            void child.exited.then(() => children.delete(child));
            return child;
          },
        })
      ),
    });
    let closing: Promise<void> | undefined;
    async function close() {
      try {
        await server.stop(true);
        await Promise.all(
          [...children].map((child) => {
            child.kill("SIGKILL");
            return child.exited;
          })
        );
      } finally {
        await stopStore();
      }
    }
    return { at: routesAt(server), selection, stop: () => (closing ??= close()) };
  } catch (cause) {
    await stopStore();
    throw cause;
  }
}

// Fails if Ask's question runs on the service's event loop, if cancel leaves the question's
// process holding its store request open, or if the store read carries no query ID or limit.
processRowWithSetup(
  "while an Ask store read is held, its question runs in its own process, the preview and Timeline answer, and cancel hangs up that read",
  async () => {
    const asked = Promise.withResolvers<{ url: URL; hungUp: Promise<void> }>();
    const events: string[] = [];
    const fixture = await startAsk(
      async (request) => {
        const query = String((await request.formData()).get("query") ?? "");
        if (!query.includes("activity.ask.pulls")) return storeAnswer("");
        events.push("store read starts");
        const hungUp = Promise.withResolvers<void>();
        const ended = () => {
          events.push("store read hung up");
          hungUp.resolve();
        };
        if (request.signal.aborted) ended();
        else request.signal.addEventListener("abort", ended, { once: true });
        asked.resolve({ url: new URL(request.url), hungUp: hungUp.promise });
        await hungUp.promise;
        return storeAnswer("");
      },
      { realReadWorkers: 1 }
    );
    try {
      // The service serves once its one real read worker has loaded; that worker answers the
      // Timeline summary, and the preview needs none. Its other read workers, which never load,
      // and its writer stand in this process.
      await settled("the Ask service to start serving", fixture.service.ready);
      return { ...fixture, asked: asked.promise, events };
    } catch (cause) {
      await fixture.stop();
      throw cause;
    }
  },
  async ({ at, selection, asked, events, stop }) => {
    const askProcesses = () =>
      childProcesses(process.pid)
        .split("\n")
        .filter((line) => line.endsWith("--surface ask"));
    try {
      const started = await settled(
        "the answer that starts the question",
        answer(at(apiRoutes.ask, selection), {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ question: "Merged pull request number 999999999" }),
        })
      );
      expect(started.status).toBe(200);
      const { id } = askJobSchema.parse(started.body);
      const { url: read, hungUp } = await settled("the Ask child to start its store read", asked);
      expect(read.searchParams.get("query_id")).toBe(`activity-ask-${id}-1`);
      const limit = Number(read.searchParams.get("max_execution_time") ?? Number.NaN);
      expect(limit).toBeGreaterThanOrEqual(1);
      expect(limit).toBeLessThanOrEqual(90);
      expect(askProcesses()).toHaveLength(1);

      // The real service, not a handler built in the test, must serve the agent guide at GET /api.
      const guide = await fetch(at(apiRoutes.guide), { headers });
      expect(guide.headers.get("content-type")).toStartWith("text/markdown");
      expect(guide.status).toBe(200);
      expect(await guide.text()).toContain("# Activity for agents");

      const preview = await settled("the preview's answer", answer(at(apiRoutes.preview)));
      const timeline = await settled(
        "the Timeline summary's answer",
        answer(at(apiRoutes.timelineSummary, selection))
      );
      expect([preview.status, timeline.status, events]).toEqual([200, 200, ["store read starts"]]);

      events.push("cancel sent");
      const cancelled = await answer(at(apiRoutes.askCancel, `id=${id}`), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
      });
      expect(cancelled.body).toMatchObject({ id, status: "cancelled" });
      await settled("the store read hangs up after the cancel", hungUp);
      expect(events).toEqual(["store read starts", "cancel sent", "store read hung up"]);
      await until("the question's process stops", () => askProcesses().length === 0);
      expect((await answer(at(apiRoutes.askStatus, `id=${id}`))).body.status).toBe("cancelled");
    } finally {
      await stop();
    }
  },
  (fixture) => fixture.stop()
);

function restrictAskLaunch(control: AskSpawnControl, onClose?: () => void) {
  const WorkerClass = globalThis.Worker;
  const restoreSpawn = controlAskSpawn(control);
  globalThis.Worker = class extends WorkerClass {
    constructor(script: string | URL, options?: WorkerOptions) {
      super(script, {
        ...options,
        env: { ...process.env, ACTIVITY_FIXTURE_ASK_SPAWN_CONTROL: JSON.stringify(control) },
        preload: new URL("./launch.fixture.ts", import.meta.url).pathname,
      });
      if (onClose) this.addEventListener("close", onClose, { once: true });
    }
  };
  return () => {
    globalThis.Worker = WorkerClass;
    restoreSpawn();
  };
}

type At = (route: ApiRoute, query?: string) => URL;

function ask(
  at: At,
  selection: string,
  question = "How many issues are in scope?",
  caller = headers["Tailscale-User-Login"]
) {
  return answer(at(apiRoutes.ask, selection), {
    method: "POST",
    headers: { "Content-Type": "application/json", "Tailscale-User-Login": caller },
    body: JSON.stringify({ question }),
  });
}

async function terminalJob(at: At, id: string, caller = headers["Tailscale-User-Login"]) {
  return until("the question to reach a terminal state", async () => {
    const { body } = await answer(at(apiRoutes.askStatus, `id=${id}`), {
      headers: { "Tailscale-User-Login": caller },
    });
    const state = askJobSchema.parse(body);
    return state.status === "planning" || state.status === "reading" ? undefined : state;
  });
}

/** Lets a row patch the Ask launch, and undoes the patch when the fixture stops. */
function patchable<T extends { stop: () => Promise<void> }>(fixture: T) {
  let restoreLaunch: (() => void) | undefined;
  let disposing: Promise<void> | undefined;
  function patchLaunch(install: () => () => void) {
    if (disposing) throw new Error("The Ask launch fixture has stopped.");
    const undo = install();
    function restore() {
      if (restoreLaunch !== restore) return;
      restoreLaunch = undefined;
      undo();
    }
    restoreLaunch = restore;
    return restore;
  }
  async function dispose() {
    try {
      restoreLaunch?.();
    } finally {
      await fixture.stop();
    }
  }
  return { ...fixture, patchLaunch, dispose: () => (disposing ??= dispose()) };
}

/**
 * The real service, whose read workers and writer stand in this process, so that it starts no
 * process but its Ask children: a row whose fact is how the service stops those children.
 */
async function launchFixture() {
  const fixture = await startAsk(() => storeAnswer(""), { realReadWorkers: 0 });
  try {
    await settled("the Ask service to start serving", fixture.service.ready);
    return patchable(fixture);
  } catch (cause) {
    await fixture.stop();
    throw cause;
  }
}

async function routesFixture() {
  return patchable(await askRoutes());
}

processRowWithSetup(
  "the Ask POST answers while the process launch is held",
  routesFixture,
  async (fixture) => {
    const receipt = join(temp(), "spawn.json");
    const gate = join(temp(), "launch");
    fixture.patchLaunch(() => restrictAskLaunch({ receipt, gate }));
    try {
      const response = await settled(
        "the Ask POST's answer while the launch is held",
        ask(fixture.at, fixture.selection)
      );
      expect(response.status).toBe(200);
      expect(askJobSchema.parse(response.body).status).toBe("planning");
      // The launch had not returned when the POST answered: it is held at its gate, with no PID.
      await until("the native launch to reach its gate", () =>
        Bun.file(`${receipt}.entered`).exists()
      );
      expect(await Bun.file(receipt).exists()).toBe(false);
    } finally {
      try {
        await Bun.write(gate, "");
      } finally {
        await fixture.dispose();
      }
    }
  },
  (fixture) => fixture.dispose(),
  { useDefaultTimeout: true }
);

processRowWithSetup(
  "Ask reports refused launches and releases their active slots",
  routesFixture,
  async ({ at, selection, patchLaunch, dispose }) => {
    const WorkerClass = globalThis.Worker;
    const handoffWorkers = new Set<Worker>();
    const terminationRequests = new Set<Worker>();
    const failed = { status: "failed", error: { code: "answer_unavailable" } };
    try {
      expect((await ask(at, selection, "")).status).toBe(400);
      const restoreHandoff = patchLaunch(() => {
        globalThis.Worker = class extends WorkerClass {
          constructor(script: string | URL, options?: WorkerOptions) {
            super(script, options);
            handoffWorkers.add(this);
            this.addEventListener("close", () => handoffWorkers.delete(this), { once: true });
          }
          postMessage() {
            throw new Error("Fixture launch handoff refused");
          }
          terminate() {
            terminationRequests.add(this);
          }
        };
        return () => {
          globalThis.Worker = WorkerClass;
          for (const worker of handoffWorkers) WorkerClass.prototype.terminate.call(worker);
        };
      });
      try {
        for (const _ of [1, 2]) {
          const response = await ask(at, selection);
          expect(response.status).toBe(200);
          expect(askJobSchema.parse(response.body)).toMatchObject(failed);
        }
        expect(handoffWorkers.size).toBe(2);
        expect((await ask(at, selection)).status).toBe(429);
        expect(terminationRequests.size).toBe(2);
        for (const worker of terminationRequests) WorkerClass.prototype.terminate.call(worker);
        await until("both refused handoff launchers to close", () => handoffWorkers.size === 0);
      } finally {
        restoreHandoff();
        await until("the refused launchers to finish cleanup", () => handoffWorkers.size === 0);
      }

      const receipt = join(temp(), "spawn.json");
      const startupClosed = Promise.withResolvers<void>();
      const restoreStartup = patchLaunch(() =>
        restrictAskLaunch({ receipt, failWorker: true }, () => startupClosed.resolve())
      );
      try {
        const response = await ask(at, selection);
        expect(response.status).toBe(200);
        const { id, status } = askJobSchema.parse(response.body);
        expect(status).toBe("planning");
        expect(await terminalJob(at, id)).toMatchObject(failed);
        await settled("the refused launcher to close", startupClosed.promise);
      } finally {
        restoreStartup();
      }

      const gate = join(temp(), "launch");
      let nativeClosed = 0;
      const restoreNative = patchLaunch(() =>
        restrictAskLaunch({ receipt, gate, executable: `${receipt}.missing` }, () => nativeClosed++)
      );
      try {
        const ids = [];
        for (let round = 0; round < 2; round++) {
          const response = await ask(at, selection);
          expect(response.status).toBe(200);
          const { id, status } = askJobSchema.parse(response.body);
          expect(status).toBe("planning");
          ids.push(id);
        }
        expect((await ask(at, selection)).status).toBe(429);
        await Bun.write(gate, "");
        for (const id of ids) expect(await terminalJob(at, id)).toMatchObject(failed);
        await until("both failed native launchers to close", () => nativeClosed === 2);
        const errors = (await Bun.file(receipt).text())
          .trim()
          .split("\n")
          .map((row) => JSON.parse(row));
        expect(errors).toEqual([{ code: "ENOENT" }, { code: "ENOENT" }]);
      } finally {
        restoreNative();
        await Bun.write(gate, "");
      }
      // The refused launches freed their slots: the next question is taken, not refused with 429.
      const response = await ask(at, selection);
      expect(response.status).toBe(200);
      expect(askJobSchema.parse(response.body).status).toBe("planning");
    } finally {
      await dispose();
    }
  },
  (fixture) => fixture.dispose(),
  { useDefaultTimeout: true }
);

for (const action of ["cancel", "shutdown"] as const) {
  processRowWithSetup(
    `Ask ${action} stops a process that launches after the request`,
    // A shutdown stops the whole service; a cancel needs only the Ask routes and their launcher.
    async () => (action === "cancel" ? await routesFixture() : await launchFixture()),
    async (fixture) => {
      const receipt = join(temp(), "spawn.json");
      const gate = join(temp(), "launch");
      const restoreLaunch = fixture.patchLaunch(() => restrictAskLaunch({ receipt, gate }));
      try {
        const response = await ask(fixture.at, fixture.selection);
        expect(response.status).toBe(200);
        const { id } = askJobSchema.parse(response.body);
        await until("the native launch to reach its gate", () =>
          Bun.file(`${receipt}.entered`).exists()
        );
        expect(await Bun.file(receipt).exists()).toBe(false);

        let stopping: Promise<void> | undefined;
        if (action === "cancel") {
          // The launch holds a worker thread, not the thread that answers requests.
          const held = await settled(
            "the question's status while the launch is held",
            answer(fixture.at(apiRoutes.askStatus, `id=${id}`))
          );
          expect([held.status, held.body.status]).toEqual([200, "planning"]);
          expect(await Bun.file(receipt).exists()).toBe(false);
          const cancelled = await answer(fixture.at(apiRoutes.askCancel, `id=${id}`), {
            method: "POST",
            headers: { "Content-Type": "application/json" },
          });
          expect(cancelled.status).toBe(200);
          expect(cancelled.body).toMatchObject({ id, status: "cancelled" });
          expect(await Bun.file(receipt).exists()).toBe(false);
        } else {
          stopping = fixture.stop();
        }
        await Bun.write(gate, "");

        const { pid } = await until("the kernel to return the child PID", async () => {
          const file = Bun.file(receipt);
          const text = (await file.exists()) ? await file.text() : "";
          return text.endsWith("\n") ? JSON.parse(text) : undefined;
        });
        expect(pid).toBeGreaterThan(0);
        const childStatus = `/proc/${pid}/stat`;
        if (stopping) {
          await settled("the service to reap its late child during shutdown", stopping);
          expect(existsSync(childStatus)).toBe(false);
        } else {
          await until("the late Ask child to exit", () => !existsSync(childStatus));
          expect(await terminalJob(fixture.at, id)).toMatchObject({ id, status: "cancelled" });
        }
      } finally {
        restoreLaunch();
        try {
          await Bun.write(gate, "");
        } finally {
          await fixture.dispose();
        }
      }
    },
    (fixture) => fixture.dispose(),
    { useDefaultTimeout: true }
  );
}

for (const { limit, callers, waiting } of [
  {
    limit: "caller",
    callers: ["operator@example.com", "operator@example.com"],
    waiting: "operator@example.com",
  },
  {
    limit: "service",
    callers: Array.from({ length: 8 }, (_, index) => `operator-${index}@example.com`),
    waiting: "waiting@example.com",
  },
]) {
  processRowWithSetup(
    `Ask keeps the ${limit} slot for a cancelled job until its launcher exits`,
    routesFixture,
    async (fixture) => {
      const receipt = join(temp(), "spawn.json");
      const gate = join(temp(), "launch");
      let closed = 0;
      const restoreLaunch = fixture.patchLaunch(() =>
        restrictAskLaunch({ receipt, gate }, () => closed++)
      );
      const submit = (caller: string) => ask(fixture.at, fixture.selection, undefined, caller);
      try {
        const jobs = await Promise.all(
          callers.map(async (caller) => {
            const response = await submit(caller);
            expect(response.status).toBe(200);
            return { id: askJobSchema.parse(response.body).id, caller };
          })
        );
        await until("every launcher to reach native spawn", async () => {
          const entered = Bun.file(`${receipt}.entered`);
          return (await entered.exists()) && entered.size === callers.length;
        });

        await Promise.all(
          jobs.map(async ({ id, caller }) => {
            const response = await answer(fixture.at(apiRoutes.askCancel, `id=${id}`), {
              method: "POST",
              headers: { "Content-Type": "application/json", "Tailscale-User-Login": caller },
            });
            expect(response.status).toBe(200);
            expect(response.body).toMatchObject({ id, status: "cancelled" });
          })
        );
        expect(closed).toBe(0);
        expect(await Bun.file(receipt).exists()).toBe(false);
        const blocked = await submit(waiting);
        expect(blocked.status).toBe(429);

        await Bun.write(gate, "");
        await until("every cancelled launcher to close", () => closed === callers.length);
        restoreLaunch();
        // The slot is free: the waiting caller's question is taken, not refused with 429.
        const resumed = await submit(waiting);
        expect(resumed.status).toBe(200);
        expect(askJobSchema.parse(resumed.body).status).toBe("planning");
      } finally {
        restoreLaunch();
        try {
          await Bun.write(gate, "");
        } finally {
          await fixture.dispose();
        }
      }
    },
    (fixture) => fixture.dispose(),
    { useDefaultTimeout: true }
  );
}

// Fails if Ask depends on a read worker: while every read worker is kept stopped, the service
// reports itself not ready, but an Ask question runs in its own process and must still answer.
processRow("an Ask question answers while every read worker is kept stopped", async () => {
  const { service, at, selection, stop } = await startAsk(() => storeAnswer(""));
  const stopWorkers = () => {
    const workers = childProcesses(process.pid)
      .split("\n")
      .filter((line) => line.includes("--read"));
    for (const line of workers) process.kill(Number(line.split(" ")[0]), "SIGKILL");
    return workers.length;
  };
  try {
    await service.ready;
    expect(stopWorkers()).toBeGreaterThan(0);
    const states = new Set<string>();
    const health = async () => {
      const state = (await (await fetch(at(apiRoutes.health))).json()).state;
      states.add(state);
      return state;
    };
    // The control: the pool noticed the stops, so read-worker routes cannot all be served.
    await until("the service reports its stopped read workers", async () => {
      stopWorkers();
      return (await health()) !== "ready";
    });
    const started = await answer(at(apiRoutes.ask, selection), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ question: "How many issues are in scope?" }),
    });
    expect(started.status).toBe(200);
    const { id } = askJobSchema.parse(started.body);
    const job = await until("the question finishes with its read workers stopped", async () => {
      stopWorkers();
      await health();
      const state = askJobSchema.parse((await answer(at(apiRoutes.askStatus, `id=${id}`))).body);
      return state.status === "planning" || state.status === "reading" ? undefined : state;
    });
    expect(job).toMatchObject({ status: "complete", answer: { kind: "verified" } });
    expect([...states].some((state) => state !== "ready")).toBe(true);
  } finally {
    await stop();
  }
});
