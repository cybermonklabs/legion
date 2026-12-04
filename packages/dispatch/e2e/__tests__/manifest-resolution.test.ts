import { expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { fileURLToPath } from "node:url";

import * as ts from "typescript";
import type { Alias, AliasOptions } from "vite";

import viteConfig from "../../web/vite.config";

/**
 * Bun, Vite and tsc resolve `@legion/contracts`, `@legion/proof-editor` and the editor's fork
 * (`proof-sdk-upstream`) through the `exports` of each package's own manifest, so no consumer
 * restates where those packages' modules are. A Vite alias or a tsconfig `paths` map naming one of
 * them would resolve it for that one tool apart from what the package publishes, and a package's
 * new entry, or a fork module the tarball does not export, would resolve there and nowhere else.
 *
 * The dashboard's Vite config is read as Vite gets it, the object the module exports, and each
 * consumer's tsconfig as tsc reads it, with `extends` followed, so a comment that names a package
 * changes nothing here and a map inherited from a base config is still found.
 */

/** A key that names one of the packages each consumer resolves through its manifest. */
const PACKAGE_KEY = /@legion\/(?:contracts|proof-editor)|proof-sdk-upstream/;

const viteConfigFile = fileURLToPath(new URL("../../web/vite.config.ts", import.meta.url));
const tsconfigs = [
  "../../tsconfig.json",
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

/** The `compilerOptions.paths` tsc compiles the project of `file` with, `extends` followed. */
function compilerPaths(file: string): string[] {
  const parsed = ts.getParsedCommandLineOfConfigFile(
    file,
    {},
    {
      ...ts.sys,
      onUnRecoverableConfigFileDiagnostic: (diagnostic) => {
        throw new Error(ts.flattenDiagnosticMessageText(diagnostic.messageText, "\n"));
      },
    }
  );
  if (parsed === undefined) throw new Error(`tsc reads no project from ${file}`);
  return Object.keys(parsed.options.paths ?? {});
}

test("vite.config.ts resolve.alias and consumer tsconfigs hold no package aliases or proof-sdk-upstream path maps", () => {
  const read: string[] = [];
  const named: string[] = [];
  const alias = aliasEntries(viteConfig.resolve?.alias).map(([key]) => key);
  read.push(viteConfigFile);
  named.push(
    ...alias.filter((key) => PACKAGE_KEY.test(key)).map((key) => `${viteConfigFile}: ${key}`)
  );
  for (const file of tsconfigs) {
    const paths = compilerPaths(file);
    read.push(file);
    named.push(...paths.filter((key) => PACKAGE_KEY.test(key)).map((key) => `${file}: ${key}`));
  }
  // Four files at least, so a list that lost a consumer, or a read that found no file, fails
  // here rather than passing over nothing.
  expect(read.length).toBeGreaterThanOrEqual(4);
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
