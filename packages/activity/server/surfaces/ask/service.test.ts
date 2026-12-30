import { expect } from "bun:test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { askJobSchema } from "../../../shared/ask";
import { type ApiRoute, apiRoutes } from "../../../shared/routes";
import { start } from "../../index";
import { processRow } from "../../process-row";
import { childProcesses } from "../../service.fixture";
import { createReader } from "../../sources/store";
import { storeAnswer, withReplicaFixture } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { loadSurfaceModules } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";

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

/** Starts the real service with one read worker over a read model of DEMO-1 and its child, and a
 * fake store that answers with `fetch`. */
async function startAsk(fetch: (request: Request) => Response | Promise<Response>) {
  const directory = temp();
  const web = join(directory, "web");
  await Bun.write(join(web, "index.html"), "<!doctype html>");
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    fetch: withReplicaFixture(fetch),
  });
  mkdirSync(join(directory, "data"), { mode: 0o700 });
  const database = join(directory, "data", "model.sqlite");
  const writer = registerSurfaces(
    await loadSurfaceModules(),
    createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href })
  ).openWriter(database);
  const to = Date.now();
  // A surface reads its refresh settings from the writer's environment, as the service's writer
  // process has them.
  const before = process.env.ACTIVITY_DB_PATH;
  process.env.ACTIVITY_DB_PATH = database;
  await writer
    .refresh(issues, { from: to - 3_600_000, to }, new AbortController().signal)
    .finally(() => {
      if (before === undefined) delete process.env.ACTIVITY_DB_PATH;
      else process.env.ACTIVITY_DB_PATH = before;
    });
  writer.close();
  const service = await start({
    ACTIVITY_WEB_DIST: web,
    ACTIVITY_DB_PATH: database,
    ACTIVITY_PORT: "0",
    ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
    ACTIVITY_REFRESH_HOURS: "1",
    ACTIVITY_REFRESH_SECONDS: "3600",
    ACTIVITY_READ_WORKERS: "1",
  });
  const at = (route: ApiRoute, query = "") => {
    const url = new URL(route, service.server.url);
    url.search = query;
    return url;
  };
  const selection = `root=DEMO-1&from=${new Date(to - 3_000_000).toISOString()}&to=${new Date(to - 1_000).toISOString()}`;
  return { service, store, at, selection };
}

// Fails if Ask's question runs on the service's event loop, if cancel leaves the question's
// process holding its store request open, or if the store read carries no query ID or limit.
processRow(
  "while an Ask store read is in flight the preview and Timeline answer within 300 ms, and cancel hangs up that read",
  async () => {
    const asked = Promise.withResolvers<URL>();
    const hungUp = Promise.withResolvers<number>();
    const { service, store, at, selection } = await startAsk(async (request) => {
      const query = String((await request.formData()).get("query") ?? "");
      if (!query.includes("activity.ask.pulls")) return storeAnswer("");
      asked.resolve(new URL(request.url));
      const closed = Promise.withResolvers<void>();
      request.signal.addEventListener("abort", () => closed.resolve(), { once: true });
      await closed.promise;
      hungUp.resolve(performance.now());
      return new Response("");
    });
    try {
      await service.ready;
      const started = await timed(at(apiRoutes.ask, selection), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ question: "Merged pull request number 999999999" }),
      });
      expect(started.status).toBe(200);
      expect(started.ms).toBeLessThan(300);
      const { id } = askJobSchema.parse(started.body);
      const read = await asked.promise;
      expect(read.searchParams.get("query_id")).toBe(`activity-ask-${id}-1`);
      const limit = Number(read.searchParams.get("max_execution_time") ?? Number.NaN);
      expect(limit).toBeGreaterThanOrEqual(1);
      expect(limit).toBeLessThanOrEqual(90);

      // The real service, not a handler built in the test, must serve the agent guide at GET /api.
      const guide = await fetch(at(apiRoutes.guide), { headers });
      expect(guide.headers.get("content-type")).toStartWith("text/markdown");
      expect(await guide.text()).toContain("# Activity for agents");

      const preview = await timed(at(apiRoutes.preview));
      const timeline = await timed(at(apiRoutes.timelineSummary, selection));
      expect(preview.status).toBe(200);
      expect(timeline.status).toBe(200);
      expect(preview.ms).toBeLessThan(300);
      expect(timeline.ms).toBeLessThan(300);
      expect((await timed(at(apiRoutes.askStatus, `id=${id}`))).body.status).toBe("reading");

      const cancelledAt = performance.now();
      const cancelled = await timed(at(apiRoutes.askCancel, `id=${id}`), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
      });
      expect(cancelled.body.status).toBe("cancelled");
      expect((await hungUp.promise) - cancelledAt).toBeLessThan(5_000);
    } finally {
      await service.stop();
      await store.stop(true);
    }
  }
);

// Fails if Ask depends on a read worker: while every read worker is kept stopped, the service
// reports itself not ready, but an Ask question runs in its own process and must still answer.
processRow("an Ask question answers while every read worker is kept stopped", async () => {
  const { service, store, at, selection } = await startAsk(() => storeAnswer(""));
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
    const started = await timed(at(apiRoutes.ask, selection), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ question: "How many issues are in scope?" }),
    });
    expect(started.status).toBe(200);
    const { id } = askJobSchema.parse(started.body);
    const job = await until("the question finishes with its read workers stopped", async () => {
      stopWorkers();
      await health();
      const state = askJobSchema.parse((await timed(at(apiRoutes.askStatus, `id=${id}`))).body);
      return state.status === "planning" || state.status === "reading" ? undefined : state;
    });
    expect(job).toMatchObject({ status: "complete", answer: { kind: "verified" } });
    expect([...states].some((state) => state !== "ready")).toBe(true);
  } finally {
    await service.stop();
    await store.stop(true);
  }
});
