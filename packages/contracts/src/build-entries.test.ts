import { describe, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { join, resolve } from "node:path";
import { buildInto, underDist } from "@legion/test-fixtures/package-build";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { loadRegister } from "../scripts/contracts-register";
import { GENERATED } from "../scripts/contracts-stamp";

/**
 * Every file `package.json` names is a file the package has. The `types`, `bun` and `browser`
 * conditions of each `exports` entry, and the top-level `types`, name sources: `browser` is the
 * condition Vite's builds of the dashboard resolve, so they read the sources and need no `dist/`.
 * Each `default` condition and `main` name a file `build` writes under `dist/`: it is what Node,
 * Playwright's config loader and every other reader without the `bun` condition loads. Each build
 * runs into a scratch directory of its own, so it never touches the package's `dist`; the scratch
 * directory stands for `dist/`. The one pattern entry, `./generated/*`, stands for each directory
 * of packages/contracts/generated/ whose index the register names, as Node resolves a subpath
 * through it.
 */

const packageDir = resolve(import.meta.dir, "..");

type ExportEntry = {
  readonly types: string;
  readonly bun: string;
  readonly browser?: string;
  readonly default: string;
};
type Manifest = {
  readonly exports: Readonly<Record<string, ExportEntry>>;
  readonly main: string;
  readonly types: string;
};

const manifest = (await Bun.file(join(packageDir, "package.json")).json()) as Manifest;

/** The id of each generated directory whose index.ts a register entry names as an output. */
const generatedIds = [
  ...new Set(
    loadRegister(resolve(packageDir, "../.."))
      .flatMap((entry) => entry.steps.flatMap((step) => step.outputs.map((output) => output.path)))
      .filter((path) => path.startsWith(GENERATED) && path.endsWith("/index.ts"))
      .map((path) => path.slice(GENERATED.length).split("/")[0])
  ),
].sort();

/** Each entry of `exports` by the subpath it serves, a pattern entry once for each generated id
 * with every `*` of its key and its conditions replaced by that id. */
const exported: [string, ExportEntry][] = Object.entries(manifest.exports).flatMap(
  ([subpath, entry]): [string, ExportEntry][] =>
    subpath.includes("*")
      ? generatedIds.map((id) => [
          subpath.replaceAll("*", id),
          {
            types: entry.types.replaceAll("*", id),
            bun: entry.bun.replaceAll("*", id),
            browser: entry.browser?.replaceAll("*", id),
            default: entry.default.replaceAll("*", id),
          },
        ])
      : [[subpath, entry]]
);
const entries = exported.map(([, entry]) => entry);

const defaults = [...new Set(entries.map((entry) => underDist(entry.default)))].sort();

const scratch = temporaryDirectories("contracts-build");

describe("package.json's entry points", () => {
  test("one ./generated/* entry serves each generated index the register names", () => {
    expect(generatedIds.length).toBeGreaterThan(0);
    expect(exported.filter(([subpath]) => subpath.startsWith("./generated/")).length).toBe(
      generatedIds.length
    );
  });

  test("each source package.json names exists", () => {
    const sources = [manifest.types, ...entries.flatMap((entry) => [entry.types, entry.bun])];
    expect(sources.filter((path) => !existsSync(join(packageDir, path)))).toEqual([]);
  });

  test("each entry's browser condition names a source the package has", () => {
    const missing = exported
      .filter(([, entry]) => !entry.browser || !existsSync(join(packageDir, entry.browser)))
      .map(([subpath, entry]) => `${subpath}: ${entry.browser ?? "no browser condition"}`);
    expect(missing).toEqual([]);
  });

  test("build writes each default condition and main where package.json names it, and nothing else", async () => {
    const written = await buildInto(packageDir, "build", scratch());
    expect(written).toEqual(defaults);
    expect(written).toContain(underDist(manifest.main));
  }, 60_000);

  test("build:dispatch writes each of its entries where package.json names it", async () => {
    const written = await buildInto(packageDir, "build:dispatch", scratch());
    expect(written.length).toBeGreaterThan(0);
    expect(written.filter((path) => !defaults.includes(path))).toEqual([]);
  }, 60_000);
});
