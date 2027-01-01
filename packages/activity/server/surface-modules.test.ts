import { expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join, resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Selection } from "../shared/contract";
import { apiRoutes } from "../shared/routes";
import type { FirstRead } from "../web/src/surface";
import { surfaceIndexPlugin } from "./build";
import { loadFirstReads } from "./first-reads";
import { createHandler } from "./http";
import { surfacePreparation } from "./model";
import { createReader } from "./sources/store";
import { storeAnswer } from "./sources/store.fixture";
import type { Sources } from "./sources/types";
import { loadSurfaceModules } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";
import * as timeline from "./surfaces/timeline";

// Each row makes its folders in one folder of the file, which is removed once after the last
// row: each removal starts a process, and one after each row took seconds of the file's time.
const directoryRoot = temporaryDirectory("activity-surfaces", { root: bunModuleRoot() });
const directory = (suffix?: string) => mkdtempSync(join(directoryRoot, `${suffix ?? "row"}-`));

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
          { path: ${JSON.stringify(apiRoutes.overview)}, schema: z.object({ id: z.string(), value: z.int() }),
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
    plugins: [surfaceIndexPlugin({ surfaces: entries })],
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
    new Request(`http://localhost${apiRoutes.overview}`, {
      headers: { "Tailscale-User-Login": "tester" },
    });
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
    const summaryUrl = `http://localhost${apiRoutes.timelineSummary}?from=1970-01-01T00:00:00.100Z&to=1970-01-01T00:00:00.200Z`;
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
      new Request(`http://localhost${apiRoutes.openapi}`, { headers: request().headers })
    );
    expect(await spec.json()).toMatchObject({
      paths: { [apiRoutes.overview]: { get: {} }, [apiRoutes.timelineSummary]: { get: {} } },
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

// Fails if a page's first-read.ts is missed by a source run or by the built server, whose HTML
// answer would then start no read for that page, or if a file that is not one is taken.
test("a page's first read appears in the built server without editing a list", async () => {
  const root = await directory();
  const pages = resolve(root, "pages");
  await Bun.write(
    resolve(root, "app.ts"),
    `import { loadFirstReads } from ${JSON.stringify(resolve(import.meta.dir, "first-reads.ts"))}; export const firstReads = await loadFirstReads();`
  );
  await Bun.write(resolve(pages, "first-read.ts"), 'throw Error("Not a page");');
  await Bun.write(resolve(pages, "plain/index.tsx"), 'throw Error("Not a first read");');
  await Bun.write(resolve(pages, "probe/nested/first-read.ts"), 'throw Error("Not a page");');
  await Bun.write(
    resolve(pages, "probe/first-read.ts"),
    `export const probeFirstRead = {
      path: "/probe",
      read: (selection, parameters) => ({ path: "/api/probe", selection, query: { at: parameters.get("at") } }),
    };
    export { probeFirstRead as firstRead };`
  );
  const selection: Selection = { scope: { kind: "all" }, window: { hours: 24 } };
  const source = await loadFirstReads(pages);
  const built = await Bun.build({
    entrypoints: [resolve(root, "app.ts")],
    target: "bun",
    plugins: [surfaceIndexPlugin({ pages })],
  });
  expect(built.success).toBe(true);
  const output = built.outputs[0];
  if (!output) throw new Error("No built test app");
  const bundled = resolve(root, "bundle.js");
  await Bun.write(bundled, output);
  const { firstReads }: { firstReads: FirstRead[] } = await import(bundled);
  for (const [run, found] of [
    ["source", source],
    ["built", firstReads],
  ] as const) {
    const reads = found.map((page) => [
      page.path,
      page.read(selection, new URLSearchParams("at=7")),
    ]);
    expect([run, reads]).toEqual([
      run,
      [["/probe", { path: "/api/probe", selection, query: { at: "7" } }]],
    ]);
  }
});

test("source and bundle both refuse a first read whose read export is not callable", async () => {
  const root = await directory();
  const pages = resolve(root, "pages");
  const file = resolve(pages, "probe/first-read.ts");
  await Bun.write(file, 'export const firstRead = { path: "/probe", read: 42 };');
  const entry = resolve(root, "app.ts");
  await Bun.write(
    entry,
    `export { loadFirstReads } from ${JSON.stringify(resolve(import.meta.dir, "first-reads.ts"))};`
  );
  const source = await loadFirstReads(pages).catch((error: unknown) => error);
  expect(source).toBeInstanceOf(Error);
  if (!(source instanceof Error)) throw new Error("Source accepted a non-callable first read");
  expect(source.message).toContain(file);
  const built = await Bun.build({
    entrypoints: [entry],
    target: "bun",
    plugins: [surfaceIndexPlugin({ pages })],
  });
  const output = built.outputs[0];
  if (!output) throw new Error("No built test app");
  const bundled = resolve(root, "bundle.js");
  await Bun.write(bundled, output);
  const { loadFirstReads: loadBundle }: { loadFirstReads: typeof loadFirstReads } = await import(
    bundled
  );
  await expect(loadBundle()).rejects.toThrow(source.message);
});
