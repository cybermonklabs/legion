// e2e/browser-reads.bzl lists what a browser harness module reads by path beside its imports, and
// each browser spec group's inputs (e2e/import-closure.bzl) hold the entries of every module its
// import closure holds. A read the table misses is no input of the group's target, so Bazel would
// serve a cached pass over a change to that file. These tests hold the table to every file of
// this package that an e2e/ module names by `new URL("<path>", import.meta.url)`.
import { expect, test } from "bun:test";
import { existsSync, readFileSync, statSync } from "node:fs";
import { dirname, join, normalize } from "node:path";
import { fileURLToPath } from "node:url";
import { harnessModules } from "../browser-imports";

/** packages/dispatch, the directory the graph and the table name paths from. */
const packageDir = fileURLToPath(new URL("../..", import.meta.url));

/** A Starlark dict of strings and string lists, written as the table writes it, read as JSON: its
 *  comment lines and trailing commas dropped. */
function starlarkDict(text: string, name: string): Record<string, string[]> {
  const start = text.indexOf(`${name} = {`);
  if (start < 0) throw new Error(`the file defines no ${name}`);
  const body = text.slice(text.indexOf("{", start));
  const literal = body
    .slice(0, body.indexOf("\n}") + 2)
    .split("\n")
    .filter((line) => !line.trim().startsWith("#"))
    .join("\n")
    .replace(/,(\s*[\]}])/gu, "$1");
  return JSON.parse(literal) as Record<string, string[]>;
}

const URL_READ = /new URL\(\s*(["'`])([^"'`$]+)\1\s*,\s*import\.meta\.url\s*\)/gu;

type Tree = {
  readonly source: (path: string) => string | undefined;
  readonly isFile: (path: string) => boolean;
};

/** Each e2e/ module's literal URL reads that need a table entry: a file of this package that is
 *  no module of the graph and no spec (a spec named by URL is a sentinel its caller matches, and
 *  its own group declares it), or a directory named with a trailing slash. A path outside this
 *  package is another package's file, which the group inputs' filegroups declare; a directory
 *  named without the slash is an anchor a path is joined to (`..`, `../__recordings__`), and what
 *  is read below it is declared where it is read. */
function literalReads(modules: readonly string[], tree: Tree): Map<string, string[]> {
  const graph = new Set(modules);
  const reads = new Map<string, string[]>();
  for (const module of modules) {
    if (!module.startsWith("e2e/")) continue;
    const text = tree.source(module);
    if (text === undefined) continue;
    for (const match of text.matchAll(URL_READ)) {
      const literal = match[2] as string;
      const target = normalize(join(dirname(module), literal));
      if (target.startsWith("..")) continue;
      const directory = literal.endsWith("/");
      if (!directory && (!tree.isFile(target) || graph.has(target))) continue;
      if (/\.(?:e2e|spec)\.ts$/u.test(target)) continue;
      const path = directory ? target.replace(/\/?$/u, "/") : target;
      reads.set(module, [...(reads.get(module) ?? []), path]);
    }
  }
  return reads;
}

/** Each read the table does not cover, as a sentence naming the module and the path: an entry
 *  covers a path it equals, and `<dir>/**` covers every path under `<dir>/`. */
function undeclared(reads: Map<string, string[]>, table: Record<string, string[]>): string[] {
  return [...reads].flatMap(([module, paths]) =>
    paths
      .filter(
        (path) =>
          !(table[module] ?? []).some(
            (entry) =>
              entry === path || (entry.endsWith("/**") && path.startsWith(entry.slice(0, -2)))
          )
      )
      .map((path) => `${module} reads ${path}, which e2e/browser-reads.bzl does not list for it`)
  );
}

const realTree: Tree = {
  source: (path) => {
    const at = join(packageDir, path);
    return existsSync(at) && statSync(at).isFile() ? readFileSync(at, "utf8") : undefined;
  },
  isFile: (path) => {
    const at = join(packageDir, path);
    return existsSync(at) && statSync(at).isFile();
  },
};
const graph = harnessModules(join(packageDir, "e2e"));
const table = starlarkDict(
  readFileSync(join(packageDir, "e2e/browser-reads.bzl"), "utf8"),
  "E2E_READS"
);

test("every file of this package an e2e module reads by a literal URL is in the table", () => {
  const reads = literalReads(graph, realTree);
  // Not a check that read nothing: the graph's modules hold reads the table names.
  expect(graph.length).toBeGreaterThan(100);
  expect(reads.get("e2e/verified-identity.ts")).toEqual([
    "e2e/testdata/identity/dev-oidc-id-token.reused-email-new-subject.runtime-verified.json",
  ]);
  expect(reads.get("e2e/backlink-count-pages-helpers.ts")).toEqual([
    "e2e/backlink-count-catalog-difference.sql",
  ]);
  expect(undeclared(reads, table)).toEqual([]);
});

test("each table entry names a module of the graph and inputs that exist", () => {
  const modules = new Set(graph);
  const stale = Object.entries(table).flatMap(([module, entries]) => [
    ...(modules.has(module) ? [] : [`${module} is no module of the browser import graph`]),
    ...entries
      .filter((entry) => !entry.startsWith("//") && !entry.includes("*"))
      .filter((entry) => !realTree.isFile(entry))
      .map((entry) => `${module}'s entry ${entry} is no file of this package`),
    ...entries
      .filter((entry) => entry.endsWith("/**"))
      .filter((entry) => !existsSync(join(packageDir, entry.slice(0, -3))))
      .map((entry) => `${module}'s entry ${entry} names no directory of this package`),
  ]);
  expect(stale).toEqual([]);
});

test("a read the table misses is named, and the entry that covers it clears it", () => {
  const files: Record<string, string> = {
    "e2e/reader.ts": `const a = readFileSync(new URL("./fixtures/a.json", import.meta.url));
      const b = new URL("./data/", import.meta.url); const m = new URL("./helper.ts", import.meta.url);
      const up = new URL("..", import.meta.url); const other = new URL("../../envoy/x.json", import.meta.url);
      const spec = new URL("./other.e2e.ts", import.meta.url);`,
    "e2e/helper.ts": "",
    "e2e/fixtures/a.json": "{}",
    "e2e/other.e2e.ts": "",
  };
  const tree: Tree = { source: (path) => files[path], isFile: (path) => path in files };
  const reads = literalReads(["e2e/reader.ts", "e2e/helper.ts"], tree);
  expect(reads.get("e2e/reader.ts")).toEqual(["e2e/fixtures/a.json", "e2e/data/"]);
  expect(undeclared(reads, {})).toEqual([
    "e2e/reader.ts reads e2e/fixtures/a.json, which e2e/browser-reads.bzl does not list for it",
    "e2e/reader.ts reads e2e/data/, which e2e/browser-reads.bzl does not list for it",
  ]);
  expect(undeclared(reads, { "e2e/reader.ts": ["e2e/fixtures/a.json", "e2e/data/**"] })).toEqual(
    []
  );
});
