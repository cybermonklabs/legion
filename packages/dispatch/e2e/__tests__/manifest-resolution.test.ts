/**
 * Job: Bun, Vite and tsc each take an alias or a `paths` map that restates where a package's
 * modules are without a word, so these rows read the dashboard's Vite config and each consumer's
 * tsconfig and hold that none of them restates it.
 *
 * Bun, Vite and tsc resolve `@legion/contracts`, `@legion/proof-editor` and the editor's fork
 * (`proof-sdk-upstream`) through the `exports` of each package's own manifest, so no consumer
 * restates where those packages' modules are. A Vite alias or a tsconfig `paths` map naming one of
 * them would resolve it for that one tool apart from what the package publishes, and a package's
 * new entry, or a fork module the tarball does not export, would resolve there and nowhere else.
 *
 * The dashboard's Vite config is read as Vite gets it, the object the module exports, and each
 * consumer's tsconfig as tsc reads it, with `extends` followed, so a comment that names a package
 * changes nothing here and a map inherited from a base config is still found. The dashboard's
 * tsconfigs are its solution (`tsconfig.json`) and the programs the solution names in
 * `references`, read from it, so a program added there is read here without an edit of this
 * list. `tsc -b` builds the programs and compiles no file of the solution (`"files": []`), but
 * Bun takes `paths` from the nearest file named `tsconfig.json`, and `web/` holds none, so Bun
 * reads the solution for every file under `web/`.
 */

import { expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { fileURLToPath } from "node:url";

import * as ts from "typescript";
import type { Alias, AliasOptions } from "vite";

import viteConfig from "../../web/vite.config";

/** A key that names one of the packages each consumer resolves through its manifest. */
const PACKAGE_KEY = /@legion\/(?:contracts|proof-editor)|proof-sdk-upstream/;

const viteConfigFile = fileURLToPath(new URL("../../web/vite.config.ts", import.meta.url));
/** The dashboard's solution: Bun's tsconfig for the files under `web/`, and whose `references`
 *  name the programs `tsc -b` builds. */
const dispatchSolution = fileURLToPath(new URL("../../tsconfig.json", import.meta.url));
/** The consumers outside the dashboard: the proof editor and pmdoc gen. */
const otherTsconfigs = [
  "../../../proof-editor/tsconfig.json",
  "../../../envoy/internal/dispatch/pmdoc/gen/tsconfig.json",
].map((path) => fileURLToPath(new URL(path, import.meta.url)));

/** Vite's list form of `resolve.alias`, as against its object form. */
function isAliasList(alias: AliasOptions): alias is readonly Alias[] {
  return Array.isArray(alias);
}

/**
 * Each alias as Vite matches imports by it, a key or an entry's `find` (a pattern's source, its
 * slashes unescaped), with the replacement it resolves them to.
 */
function aliasEntries(alias: AliasOptions | undefined): [string, string][] {
  if (alias === undefined) return [];
  if (!isAliasList(alias)) return Object.entries(alias);
  return alias.map(({ find, replacement }) => [
    typeof find === "string" ? find : find.source.replaceAll("\\/", "/"),
    replacement,
  ]);
}

/** The project tsc reads from `file`, `extends` followed. */
function readProject(file: string): ts.ParsedCommandLine {
  const parsed = ts.getParsedCommandLineOfConfigFile(
    file,
    {},
    {
      ...ts.sys,
      // Only `options.paths` and `projectReferences` are read, so the files a project includes
      // are never listed.
      readDirectory: () => [],
      onUnRecoverableConfigFileDiagnostic: (diagnostic) => {
        throw new Error(ts.flattenDiagnosticMessageText(diagnostic.messageText, "\n"));
      },
    }
  );
  if (parsed === undefined) throw new Error(`tsc reads no project from ${file}`);
  return parsed;
}

test("vite.config.ts resolve.alias and consumer tsconfigs hold no package aliases or proof-sdk-upstream path maps", () => {
  const named: string[] = [];
  const alias = aliasEntries(viteConfig.resolve?.alias).map(([key]) => key);
  named.push(
    ...alias.filter((key) => PACKAGE_KEY.test(key)).map((key) => `${viteConfigFile}: ${key}`)
  );
  // The solution, and each program it references, as `tsc -b` resolves the reference to its
  // tsconfig.
  const { projectReferences = [] } = readProject(dispatchSolution);
  const tsconfigs = [
    dispatchSolution,
    ...projectReferences.map((reference) => ts.resolveProjectReferencePath(reference)),
    ...otherTsconfigs,
  ];
  for (const file of tsconfigs) {
    // The `compilerOptions.paths` tsc compiles the project of `file` with.
    const paths = Object.keys(readProject(file).options.paths ?? {});
    named.push(...paths.filter((key) => PACKAGE_KEY.test(key)).map((key) => `${file}: ${key}`));
  }
  // Each consumer's tsconfig, the dashboard's solution and four programs and the two other
  // packages', so a list that lost a consumer fails here rather than passing over it; a tsconfig
  // tsc reads no project from throws in `readProject`.
  expect(tsconfigs).toHaveLength(7);
  expect(named).toEqual([]);
});

test("vite.config.ts keeps the decoder alias and prosemirror-model's dedupe", () => {
  const decoder = aliasEntries(viteConfig.resolve?.alias).find(
    ([key]) => key === "decode-named-character-reference"
  );
  expect(decoder?.[0]).toBe("decode-named-character-reference");
  // The replacement is the file the parse worker's decoder resolves to, and it is a file.
  expect(existsSync(decoder?.[1] ?? "")).toBe(true);
  expect(viteConfig.resolve?.dedupe).toContain("prosemirror-model");
});
