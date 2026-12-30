import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { surfaceIndexPlugin } from "./build";
import { createHandler } from "./http";
import { surfacePreparation } from "./model";
import { createReader } from "./sources/store";
import { storeAnswer } from "./sources/store.fixture";
import type { Sources } from "./sources/types";
import { loadSurfaceModules } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";
import * as timeline from "./surfaces/timeline";

const directory = temporaryDirectories("activity-surfaces", { root: bunModuleRoot() });

test("a conventional surface appears in the built app without editing a list", async () => {
  const root = await directory();
  const entries = resolve(root, "surfaces");
  const loads = resolve(root, "surface-loads");
  await Bun.write(
    resolve(root, "app.ts"),
    `export { loadSurfaceModules } from ${JSON.stringify(resolve(import.meta.dir, "surface-modules.ts"))};`
  );
  await Bun.write(resolve(entries, "ignored.ts"), 'throw Error("Not a surface");');
  await Bun.write(
    resolve(entries, "probe/index.ts"),
    `import { appendFileSync } from "node:fs";
      import { z } from ${JSON.stringify(await Bun.resolve("zod", import.meta.dir))};
      appendFileSync(${JSON.stringify(loads)}, "surface loaded\\n");
      export const migrations = [{ id: "probe.001", sql: "CREATE TABLE probe (id TEXT NOT NULL, value INTEGER NOT NULL)" }];
      export const refresh = (store) => [{ surface: "probe", async prepare(cut, signal) {
        let value;
        for await (const row of store("SELECT {to:Int64} AS value", { to: cut.to },
          (raw) => z.object({ value: z.int() }).parse(raw), signal)) value = row.value;
        if (value === undefined) throw Error("No source row");
        return (db, id) => {
          db.run("DELETE FROM probe");
          db.run("INSERT INTO probe VALUES (?, ?)", [id, value]);
          if (cut.to === 300) throw Error("Failed after writing probe");
        };
      } }];
      export const routes = function probeRoutes({ model, store }) {
        return [
          { path: "/api/overview", schema: z.object({ id: z.string(), value: z.int() }),
            handle: () => model.db.query("SELECT id, value FROM probe").get() },
          { path: "/api/probe/live", parameters: [{ name: "value", description: "Probe number." }],
            schema: z.object({ value: z.int() }), async handle({ url, signal }) {
              for await (const row of store("SELECT {to:Int64} AS value", { to: Number(url.searchParams.get("value")) },
                (raw) => z.object({ value: z.int() }).parse(raw), signal)) return row;
              throw Error("No live row");
          } },
        ];
      };`
  );
  await Bun.write(
    resolve(entries, "probe/nested/index.ts"),
    'throw Error("Not a direct surface");'
  );
  expect((await loadSurfaceModules(entries)).map((module) => module.routes.name)).toEqual([
    "probeRoutes",
  ]);
  const built = await Bun.build({
    entrypoints: [resolve(root, "app.ts")],
    target: "bun",
    plugins: [surfaceIndexPlugin(entries)],
  });
  expect(built.success).toBe(true);
  const output = built.outputs[0];
  if (!output) throw new Error("No built test app");
  const bundled = resolve(root, "bundle.js");
  await Bun.write(bundled, output);
  const { loadSurfaceModules: loadBundledSurfaces } = await import(bundled);
  expect(await Bun.file(loads).text()).toBe("surface loaded\n");
  const surfaces = await loadBundledSurfaces();
  expect(await Bun.file(loads).text()).toBe("surface loaded\nsurface loaded\n");
  let queryInvalid = false;
  const parameters: string[] = [];
  const upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      const value = form.get("param_to");
      if (form.get("query") !== "SELECT {to:Int64} AS value" || typeof value !== "string")
        return new Response(null, { status: 400 });
      parameters.push(value);
      return storeAnswer(
        `${JSON.stringify({ value: queryInvalid ? "invalid" : Number(value) })}\n`
      );
    },
  });
  const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: upstream.url.href });
  const registry = registerSurfaces([...surfaces, timeline], store);
  const writer = registry.openWriter(":memory:");
  const sources: Sources = {
    async *issues() {},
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
  const signal = new AbortController().signal;
  const request = () =>
    new Request("http://localhost/api/overview", { headers: { "Tailscale-User-Login": "tester" } });
  try {
    const handle = createHandler(registry.routes({ model: writer, sources }));
    const published = await writer.refresh(
      sources,
      { from: 100, to: 200, observedAt: 300 },
      signal
    );
    expect(await (await handle(request())).json()).toEqual({ id: published.id, value: 200 });
    const timelineOnly = createHandler(timeline.routes({ model: writer, sources }));
    expect((await timelineOnly(request())).status).toBe(404);
    const summaryUrl =
      "http://localhost/api/timeline/summary?from=1970-01-01T00:00:00.100Z&to=1970-01-01T00:00:00.200Z";
    const summary = await handle(new Request(summaryUrl, { headers: request().headers }));
    expect(summary.status).toBe(200);
    expect(await summary.json()).toMatchObject({
      receipt: { generation: published.id },
      totals: { issues: 0 },
    });
    const live = await handle(
      new Request("http://localhost/api/probe/live?value=17", { headers: request().headers })
    );
    expect(await live.json()).toEqual({ value: 17 });
    const spec = await handle(
      new Request("http://localhost/api/openapi.json", { headers: request().headers })
    );
    expect(await spec.json()).toMatchObject({
      paths: { "/api/overview": { get: {} }, "/api/timeline/summary": { get: {} } },
    });
    // A surface whose write or read fails does not stop the generation: the core publishes, and
    // the surface keeps the data of its last good preparation.
    const afterWrite = await writer.refresh(
      sources,
      { from: 200, to: 300, observedAt: 400 },
      signal
    );
    expect(afterWrite.id).not.toBe(published.id);
    expect(await (await handle(request())).json()).toEqual({ id: published.id, value: 200 });
    expect(surfacePreparation(writer.db, "probe")).toEqual({
      generation: published.id,
      observedAt: 300,
      completeFrom: null,
      failedAt: 400,
      reason: "its write failed",
    });
    queryInvalid = true;
    const afterRead = await writer.refresh(
      sources,
      { from: 300, to: 400, observedAt: 500 },
      signal
    );
    expect(afterRead.id).not.toBe(afterWrite.id);
    expect(await (await handle(request())).json()).toEqual({ id: published.id, value: 200 });
    expect(surfacePreparation(writer.db, "probe")).toMatchObject({
      generation: published.id,
      failedAt: 400,
      reason: "its refresh failed: the read failed",
    });
    expect(parameters).toEqual(["200", "17", "300", "400"]);
  } finally {
    writer.close();
    await upstream.stop(true);
  }
});
