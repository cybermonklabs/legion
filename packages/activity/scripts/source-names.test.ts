import { expect, test } from "bun:test";
import { realpathSync } from "node:fs";
import { join, relative } from "node:path";
import ts from "typescript";

const root = realpathSync(join(import.meta.dir, ".."));
const searches: Parameters<typeof ts.sys.readDirectory>[] = [];
const typeScriptMatches: string[] = [];
const { config } = ts.readConfigFile(join(root, "tsconfig.json"), ts.sys.readFile);
ts.parseJsonConfigFileContent(
  config,
  {
    ...ts.sys,
    readDirectory: (...search: Parameters<typeof ts.sys.readDirectory>) => {
      searches.push(search);
      const files = ts.sys.readDirectory(...search);
      typeScriptMatches.push(...files.filter((file) => !file.endsWith(ts.Extension.Json)));
      return files;
    },
  },
  root
);

test("every entry of the tsconfig.json include list matches a TypeScript file", () => {
  expect(searches).toHaveLength(1);
  const [path, extensions, excludes] = searches[0] ?? [];
  const empty = (config.include as string[]).filter(
    (entry) =>
      !ts.sys
        .readDirectory(path ?? root, extensions, excludes, [entry])
        .some((file) => !file.endsWith(ts.Extension.Json))
  );
  expect(empty).toEqual([]);
});

test("tsgo checks every file that the tsconfig.json include list matches", () => {
  expect(typeScriptMatches.length).toBeGreaterThan(0);
  const listing = Bun.spawnSync(
    [process.execPath, "x", "--no-install", "tsgo", "--noEmit", "--listFilesOnly"],
    { cwd: root }
  );
  expect(listing.stderr.toString()).toBe("");
  expect(listing.exitCode).toBe(0);
  const checked = new Set(
    listing.stdout
      .toString()
      .split("\n")
      .filter((file) => file.startsWith("/"))
      .map((file) => realpathSync(file))
  );
  const unchecked = typeScriptMatches
    .map((file) => realpathSync(file))
    .filter((file) => !checked.has(file))
    .map((file) => relative(root, file));
  expect(unchecked).toEqual([]);
});
