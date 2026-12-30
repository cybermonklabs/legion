import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync } from "node:fs";
import { join } from "node:path";
import { markRow, restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { askJobSchema } from "../../../shared/ask";
import { start } from "../../index";
import { openModel } from "../../model";
import { processFixture, processRowMs } from "../../process-row";
import { childProcesses } from "../../service.fixture";
import { storeAnswer, withReplicaFixture } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { refresh as timelineRefresh } from "../timeline/storage";
import { type AskSpawnControl, controlAskSpawn } from "./launch.fixture";
import { askServiceEntry } from "./service.fixture";

const temp = temporaryDirectories("activity-ask-service", {
  root: memoryRoot({ need: 1024 * 1024 }),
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

async function timed(url: URL, init: RequestInit = {}) {
  const begun = performance.now();
  const response = await fetch(url, { ...init, headers: { ...headers, ...init.headers } });
  return { status: response.status, ms: performance.now() - begun, body: await response.json() };
}

/** Starts the real service over a saved generation and a store that answers with `fetch`. */
async function startAsk(fetch: (request: Request) => Response | Promise<Response>) {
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
  try {
    const service = await start(
      {
        ACTIVITY_WEB_DIST: web,
        ACTIVITY_DB_PATH: database,
        ACTIVITY_PORT: "0",
        ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
        ACTIVITY_REFRESH_HOURS: "1",
        ACTIVITY_REFRESH_SECONDS: "3600",
        ACTIVITY_READ_WORKERS: "1",
      },
      askServiceEntry
    );
    const at = (path: string) => new URL(path, service.server.url);
    const selection = `root=DEMO-1&from=${new Date(to - 3_000_000).toISOString()}&to=${new Date(to - 1_000).toISOString()}`;
    let closing: Promise<void> | undefined;
    async function close() {
      try {
        await service.stop();
      } finally {
        await store.stop(true);
      }
    }
    return {
      service,
      at,
      selection,
      stop: () => (closing ??= close()),
    };
  } catch (cause) {
    await store.stop(true);
    throw cause;
  }
}

describe("", () => {
  const getFixture = processFixture(
    "while an Ask store read is in flight the preview and Timeline answer within 300 ms, and cancel hangs up that read",
    async () => {
      const asked = Promise.withResolvers<{ url: URL; hungUp: Promise<number> }>();
      const fixture = await startAsk(async (request) => {
        const query = String((await request.formData()).get("query") ?? "");
        if (!query.includes("activity.ask.pulls")) return storeAnswer("");
        const hungUp = Promise.withResolvers<number>();
        const ended = () => hungUp.resolve(performance.now());
        if (request.signal.aborted) ended();
        else request.signal.addEventListener("abort", ended, { once: true });
        asked.resolve({ url: new URL(request.url), hungUp: hungUp.promise });
        await hungUp.promise;
        return storeAnswer("");
      });
      try {
        await settled("the Ask service to start serving", fixture.service.ready);
        await until("the Ask service to report all read workers loaded", async () => {
          const response = await fetch(fixture.at("/healthz"));
          return response.status === 200 && (await response.json()).state === "ready";
        });
        return { ...fixture, asked: asked.promise };
      } catch (cause) {
        await fixture.stop();
        throw cause;
      }
    },
    (fixture) => fixture.stop()
  );
  test(
    "while an Ask store read is in flight the preview and Timeline answer within 300 ms, and cancel hangs up that read",
    async () => {
      restartRowGuard(processRowMs);
      const { at, selection, asked, stop } = getFixture();
      try {
        const started = await timed(at(`/api/ask?${selection}`), {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ question: "Merged pull request number 999999999" }),
        });
        expect(started.status).toBe(200);
        expect(started.ms).toBeLessThan(300);
        const { id } = askJobSchema.parse(started.body);
        const { url: read, hungUp } = await settled("the Ask child to start its store read", asked);
        expect(read.searchParams.get("query_id")).toBe(`activity-ask-${id}-1`);
        const limit = Number(read.searchParams.get("max_execution_time") ?? Number.NaN);
        expect(limit).toBeGreaterThanOrEqual(1);
        expect(limit).toBeLessThanOrEqual(90);

        const guide = await fetch(at("/api"), { headers });
        expect(guide.headers.get("content-type")).toStartWith("text/markdown");
        expect(guide.status).toBe(200);
        expect(await guide.text()).toContain("# Activity for agents");

        const preview = await timed(at("/api/preview"));
        const timeline = await timed(at(`/api/timeline/summary?${selection}`));
        expect(preview.status).toBe(200);
        expect(timeline.status).toBe(200);
        expect(preview.ms).toBeLessThan(300);
        expect(timeline.ms).toBeLessThan(300);
        expect((await timed(at(`/api/ask/status?id=${id}`))).body.status).toBe("reading");

        const cancelledAt = performance.now();
        const cancelled = await timed(at(`/api/ask/cancel?id=${id}`), {
          method: "POST",
          headers: { "Content-Type": "application/json" },
        });
        expect(cancelled.body).toMatchObject({ id, status: "cancelled" });
        const closedAt = await settled("the same store read to hang up", hungUp);
        expect(closedAt).toBeGreaterThanOrEqual(cancelledAt);
        expect(closedAt - cancelledAt).toBeLessThan(5_000);
      } finally {
        await stop();
      }
    },
    processRowMs
  );
});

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

function ask(
  at: (path: string) => URL,
  selection: string,
  question = "How many issues are in scope?",
  caller = headers["Tailscale-User-Login"]
) {
  return timed(at(`/api/ask?${selection}`), {
    method: "POST",
    headers: { "Content-Type": "application/json", "Tailscale-User-Login": caller },
    body: JSON.stringify({ question }),
  });
}

async function terminalJob(
  at: (path: string) => URL,
  id: string,
  caller = headers["Tailscale-User-Login"]
) {
  return until("the question to reach a terminal state", async () => {
    const { body } = await timed(at(`/api/ask/status?id=${id}`), {
      headers: { "Tailscale-User-Login": caller },
    });
    const state = askJobSchema.parse(body);
    return state.status === "planning" || state.status === "reading" ? undefined : state;
  });
}

async function launchFixture() {
  const fixture = await startAsk(() => storeAnswer(""));
  try {
    await settled("the Ask service to start serving", fixture.service.ready);
    await until("the service to report its read workers ready", async () => {
      const response = await fetch(fixture.at("/healthz"));
      return response.status === 200 && (await response.json()).state === "ready";
    });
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
  } catch (cause) {
    await fixture.stop();
    throw cause;
  }
}

type LaunchFixture = Awaited<ReturnType<typeof launchFixture>>;

describe("", () => {
  const getFixture = processFixture(
    "the Ask POST answers within 300 ms while the process launch stalls",
    launchFixture,
    (fixture) => fixture.dispose()
  );
  test("the Ask POST answers within 300 ms while the process launch stalls", async () => {
    markRow();
    const fixture = getFixture();
    const receipt = join(temp(), "spawn.json");
    fixture.patchLaunch(() => restrictAskLaunch({ receipt }));
    try {
      const response = await ask(fixture.at, fixture.selection);
      const responded = Date.now();
      expect(response.status).toBe(200);
      expect(response.ms).toBeLessThan(300);
      const { id } = askJobSchema.parse(response.body);
      const job = await terminalJob(fixture.at, id);
      expect(job).toMatchObject({ status: "complete", answer: { kind: "verified" } });
      const { started, returned } = JSON.parse(await Bun.file(receipt).text());
      expect(returned - started).toBeGreaterThanOrEqual(350);
      expect(responded).toBeLessThan(returned);
    } finally {
      await fixture.dispose();
    }
  });
});

describe("", () => {
  const getFixture = processFixture(
    "Ask reports refused launches and releases their active slots",
    launchFixture,
    (fixture) => fixture.dispose()
  );
  test("Ask reports refused launches and releases their active slots", async () => {
    markRow();
    const { at, selection, patchLaunch, dispose } = getFixture();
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
      const response = await ask(at, selection);
      expect(response.status).toBe(200);
      expect(await terminalJob(at, askJobSchema.parse(response.body).id)).toMatchObject({
        status: "complete",
      });
    } finally {
      await dispose();
    }
  });
});

/** Checks that the request's cancel, or the service's shutdown, stops a process that launches late. */
async function stopsLateLaunch(action: "cancel" | "shutdown", fixture: LaunchFixture) {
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
      const preview = await timed(fixture.at("/api/preview"));
      const timeline = await timed(fixture.at(`/api/timeline/summary?${fixture.selection}`));
      expect(preview.status).toBe(200);
      expect(preview.ms).toBeLessThan(300);
      expect(timeline.status).toBe(200);
      expect(timeline.ms).toBeLessThan(300);
      const cancelled = await timed(fixture.at(`/api/ask/cancel?id=${id}`), {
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
}

describe("", () => {
  const getFixture = processFixture(
    "Ask cancel stops a process that launches after the request",
    launchFixture,
    (fixture) => fixture.dispose()
  );
  test("Ask cancel stops a process that launches after the request", async () => {
    markRow();
    await stopsLateLaunch("cancel", getFixture());
  });
});

describe("", () => {
  const getFixture = processFixture(
    "Ask shutdown stops a process that launches after the request",
    launchFixture,
    (fixture) => fixture.dispose()
  );
  test("Ask shutdown stops a process that launches after the request", async () => {
    markRow();
    await stopsLateLaunch("shutdown", getFixture());
  });
});

/** Checks that a cancelled job keeps its caller or service slot until its launcher exits. */
async function keepsCancelledSlot(callers: string[], waiting: string, fixture: LaunchFixture) {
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
        const response = await timed(fixture.at(`/api/ask/cancel?id=${id}`), {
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
    const resumed = await submit(waiting);
    expect(resumed.status).toBe(200);
    const { id } = askJobSchema.parse(resumed.body);
    expect(await terminalJob(fixture.at, id, waiting)).toMatchObject({ status: "complete" });
  } finally {
    restoreLaunch();
    try {
      await Bun.write(gate, "");
    } finally {
      await fixture.dispose();
    }
  }
}

describe("", () => {
  const getFixture = processFixture(
    "Ask keeps the caller slot for a cancelled job until its launcher exits",
    launchFixture,
    (fixture) => fixture.dispose()
  );
  test("Ask keeps the caller slot for a cancelled job until its launcher exits", async () => {
    markRow();
    await keepsCancelledSlot(
      ["operator@example.com", "operator@example.com"],
      "operator@example.com",
      getFixture()
    );
  });
});

describe("", () => {
  const getFixture = processFixture(
    "Ask keeps the service slot for a cancelled job until its launcher exits",
    launchFixture,
    (fixture) => fixture.dispose()
  );
  test("Ask keeps the service slot for a cancelled job until its launcher exits", async () => {
    markRow();
    await keepsCancelledSlot(
      Array.from({ length: 8 }, (_, index) => `operator-${index}@example.com`),
      "waiting@example.com",
      getFixture()
    );
  });
});

// Fails if Ask depends on a read worker: while every read worker is kept stopped, the service
// reports itself not ready, but an Ask question runs in its own process and must still answer.
test(
  "an Ask question answers while every read worker is kept stopped",
  async () => {
    useRowGuard(processRowMs);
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
        const state = (await (await fetch(at("/healthz"))).json()).state;
        states.add(state);
        return state;
      };
      // The control: the pool noticed the stops, so read-worker routes cannot all be served.
      await until("the service reports its stopped read workers", async () => {
        stopWorkers();
        return (await health()) !== "ready";
      });
      const started = await timed(at(`/api/ask?${selection}`), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ question: "How many issues are in scope?" }),
      });
      expect(started.status).toBe(200);
      const { id } = askJobSchema.parse(started.body);
      const job = await until("the question finishes with its read workers stopped", async () => {
        stopWorkers();
        await health();
        const state = askJobSchema.parse((await timed(at(`/api/ask/status?id=${id}`))).body);
        return state.status === "planning" || state.status === "reading" ? undefined : state;
      });
      expect(job).toMatchObject({ status: "complete", answer: { kind: "verified" } });
      expect([...states].some((state) => state !== "ready")).toBe(true);
    } finally {
      await stop();
    }
  },
  processRowMs
);
