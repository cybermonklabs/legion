import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { surfaceIndexPlugin } from "./build";
import { createHandler } from "./http";
import type { Sources } from "./sources/types";
import { loadSurfaceModules } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";

const directory = temporaryDirectories("activity-surfaces", { root: bunModuleRoot() });

test("a conventional surface appears in the built app without editing a list", async () => {
  const root = await directory();
  const entries = resolve(root, "surfaces");
  await Bun.write(
    resolve(root, "app.ts"),
    `import { loadSurfaceModules } from ${JSON.stringify(resolve(import.meta.dir, "surface-modules.ts"))}; export const surfaces = await loadSurfaceModules();`
  );
  await Bun.write(resolve(entries, "ignored.ts"), 'throw Error("Not a surface");');
  await Bun.write(
    resolve(entries, "probe/index.ts"),
    `import { z } from ${JSON.stringify(await Bun.resolve("zod", import.meta.dir))};
      export const migrations = [{ id: "probe.001", sql: "CREATE TABLE probe (id TEXT NOT NULL)" }];
      export const refresh = [{ async prepare(cut) {
        return (db, id) => {
          db.run("DELETE FROM probe");
          db.run("INSERT INTO probe VALUES (?)", [id]);
          if (cut.previous !== null) throw Error("Failed after writing probe");
        };
      } }];
      export const routes = function probeRoutes({ model }) {
        return [{ path: "/api/probe", schema: z.object({ id: z.string() }),
          handle: () => model.db.query("SELECT id FROM probe").get() }];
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
  const { surfaces } = await import(bundled);
  const registry = registerSurfaces(surfaces);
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
    new Request("http://localhost/api/probe", { headers: { "Tailscale-User-Login": "tester" } });
  try {
    const handle = createHandler(registry.routes({ model: writer, sources }));
    const published = await writer.refresh(
      sources,
      { from: 100, to: 200, observedAt: 300 },
      signal
    );
    expect(await (await handle(request())).json()).toEqual({ id: published.id });
    await expect(
      writer.refresh(sources, { from: 200, to: 300, observedAt: 400 }, signal)
    ).rejects.toThrow("publishing the generation");
    expect(await (await handle(request())).json()).toEqual({ id: published.id });
  } finally {
    writer.close();
  }
});
