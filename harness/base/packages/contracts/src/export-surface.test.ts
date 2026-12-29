import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { type ExportSurface, readExportSurface, SURFACE_ENTRIES } from "./export-surface";

const SNAPSHOT = path.join(import.meta.dir, "export-surface.main.json");

const MAIN = JSON.parse(readFileSync(SNAPSHOT, "utf8")) as ExportSurface;

const HEAD = await readExportSurface(import.meta.dir);

for (const entry of SURFACE_ENTRIES) {
  test(`${entry} keeps every name main exports, and reads a frame as main does`, () => {
    const main = MAIN[entry] ?? {};
    const head = HEAD[entry] ?? {};
    const changed = Object.entries(main)
      .filter(([name, kind]) => head[name] !== kind)
      .map(([name, kind]) => `${name}: main ${kind}, head ${head[name] ?? "absent"}`);
    expect(
      changed,
      `regenerate ${path.basename(SNAPSHOT)} only for a rename main has taken`
    ).toEqual([]);
  });
}
