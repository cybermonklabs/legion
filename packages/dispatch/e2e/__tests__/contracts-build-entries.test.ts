import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { buildInto, underDist } from "@legion/test-fixtures/package-build";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const contracts = fileURLToPath(new URL("../../../contracts/", import.meta.url));
const importers = ["../../", "../../../proof-editor/"].map((tree) =>
  fileURLToPath(new URL(tree, import.meta.url))
);
const scratch = temporaryDirectories("contracts-build-entries");

const specifier = /\b(?:from|import)\s*\(?\s*["']@legion\/contracts(?:\/([^"']+))?["']/g;

function importedSubpaths(tree: string): Set<string> {
  const subpaths = new Set<string>();
  for (const path of new Bun.Glob("**/*.{ts,tsx,mts,js,mjs}").scanSync({ cwd: tree })) {
    if (path.split("/").some((part) => part === "node_modules" || part.startsWith("dist"))) {
      continue;
    }
    for (const match of readFileSync(`${tree}${path}`, "utf8").matchAll(specifier)) {
      subpaths.add(match[1] === undefined ? "." : `./${match[1]}`);
    }
  }
  return subpaths;
}

test(
  "build:dispatch writes the file of every contracts subpath the dashboard and the proof editor import",
  async () => {
    const manifest = JSON.parse(readFileSync(`${contracts}package.json`, "utf8")) as {
      exports: Record<string, { default: string }>;
    };
    const imported = [...new Set(importers.flatMap((tree) => [...importedSubpaths(tree)]))].sort();
    expect(imported).toContain(".");
    const unexported = imported.filter((subpath) => manifest.exports[subpath] === undefined);
    expect(unexported).toEqual([]);

    const written = new Set(await buildInto(contracts, "build:dispatch", scratch()));
    const missing = imported
      .map((subpath) => ({ subpath, file: underDist(manifest.exports[subpath].default) }))
      .filter(({ file }) => !written.has(file));
    expect(missing).toEqual([]);
  },
  {
    timeout: 60_000,
  }
);
