import { expect, test } from "bun:test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { askJobSchema } from "../../../shared/ask";
import { start } from "../../index";
import { createReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { loadSurfaceModules } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";

const temp = temporaryDirectories("activity-ask-service");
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

// Fails if Ask's question runs on the service's event loop, if cancel leaves the question's
// process holding its store request open, or if the store read carries no query ID or limit.
test("while an Ask store read is in flight the preview and Timeline answer within 300 ms, and cancel hangs up that read", async () => {
  const directory = temp();
  const web = join(directory, "web");
  await Bun.write(join(web, "index.html"), "<!doctype html>");
  const asked = Promise.withResolvers<URL>();
  const hungUp = Promise.withResolvers<number>();
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      const query = String((await request.formData()).get("query") ?? "");
      if (!query.includes("activity.ask.pulls")) return new Response("");
      asked.resolve(new URL(request.url));
      const closed = Promise.withResolvers<void>();
      request.signal.addEventListener("abort", () => closed.resolve(), { once: true });
      await closed.promise;
      hungUp.resolve(performance.now());
      return new Response("");
    },
  });
  mkdirSync(join(directory, "data"), { mode: 0o700 });
  const database = join(directory, "data", "model.sqlite");
  const writer = registerSurfaces(
    await loadSurfaceModules(),
    createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href })
  ).openWriter(database);
  const to = Date.now();
  await writer.refresh(issues, { from: to - 3_600_000, to }, new AbortController().signal);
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
  const at = (path: string) => new URL(path, service.server.url);
  const selection = `root=DEMO-1&from=${new Date(to - 3_000_000).toISOString()}&to=${new Date(to - 1_000).toISOString()}`;
  try {
    await service.ready;
    const started = await timed(at(`/api/ask?${selection}`), {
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
    const guide = await fetch(at("/api"), { headers });
    expect(guide.headers.get("content-type")).toStartWith("text/markdown");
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
    expect(cancelled.body.status).toBe("cancelled");
    expect((await hungUp.promise) - cancelledAt).toBeLessThan(5_000);
  } finally {
    await service.stop();
    await store.stop(true);
  }
}, 30_000);
