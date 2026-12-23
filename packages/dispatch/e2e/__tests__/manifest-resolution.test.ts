import { expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { fileURLToPath } from "node:url";

import * as ts from "typescript";
import type { Alias, AliasOptions } from "vite";

import viteConfig from "../../web/vite.config";

const PACKAGE_KEY = /@legion\/(?:contracts|proof-editor)|proof-sdk-upstream/;

const viteConfigFile = fileURLToPath(new URL("../../web/vite.config.ts", import.meta.url));
const dispatchSolution = fileURLToPath(new URL("../../tsconfig.json", import.meta.url));
const otherTsconfigs = [
  "../../../proof-editor/tsconfig.json",
  "../../../envoy/internal/dispatch/pmdoc/gen/tsconfig.json",
].map((path) => fileURLToPath(new URL(path, import.meta.url)));

function isAliasList(alias: AliasOptions): alias is readonly Alias[] {
  return Array.isArray(alias);
}

function aliasEntries(alias: AliasOptions | undefined): [string, string][] {
  if (alias === undefined) return [];
  if (!isAliasList(alias)) return Object.entries(alias);
  return alias.map(({ find, replacement }) => [
    typeof find === "string" ? find : find.source.replaceAll("\\/", "/"),
    replacement,
  ]);
}

function readProject(file: string): ts.ParsedCommandLine {
  const parsed = ts.getParsedCommandLineOfConfigFile(
    file,
    {},
    {
      ...ts.sys,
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
  const { projectReferences = [] } = readProject(dispatchSolution);
  const tsconfigs = [
    dispatchSolution,
    ...projectReferences.map((reference) => ts.resolveProjectReferencePath(reference)),
    ...otherTsconfigs,
  ];
  for (const file of tsconfigs) {
    const paths = Object.keys(readProject(file).options.paths ?? {});
    named.push(...paths.filter((key) => PACKAGE_KEY.test(key)).map((key) => `${file}: ${key}`));
  }
  expect(tsconfigs).toHaveLength(7);
  expect(named).toEqual([]);
});

test("vite.config.ts keeps the decoder alias and prosemirror-model's dedupe", () => {
  const decoder = aliasEntries(viteConfig.resolve?.alias).find(
    ([key]) => key === "decode-named-character-reference"
  );
  expect(existsSync(decoder?.[1] ?? "")).toBe(true);
  expect(viteConfig.resolve?.dedupe).toContain("prosemirror-model");
});
