import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

import {
  linkedStylesheets,
  rootTokenNames,
  type SchemeTokenNames,
  themeTokenDeclarations,
} from "./built-css-tokens";

export type FunctionBranches = Readonly<
  Record<string, readonly (readonly [label: string, value: string])[]>
>;

export function classStringsOf(
  mod: Readonly<Record<string, unknown>>,
  functionBranches: FunctionBranches = {}
): [path: string, value: string][] {
  const found: [path: string, value: string][] = [];
  const visit = (path: string, value: unknown): void => {
    if (typeof value === "string") {
      found.push([path, value]);
    } else if (
      typeof value === "object" &&
      value !== null &&
      !Array.isArray(value) &&
      !("oklch" in value) &&
      !("light" in value && "dark" in value)
    ) {
      for (const [key, nested] of Object.entries(value)) {
        visit(`${path}.${key}`, nested);
      }
    }
  };
  for (const [name, value] of Object.entries(mod)) {
    if (typeof value !== "function") {
      visit(name, value);
      continue;
    }
    for (const [label, branch] of functionBranches[name] ?? []) {
      found.push([`${name}(${label})`, branch]);
    }
  }
  return found;
}

export function collectClassTokens(
  ...modules: readonly (readonly [
    exports: Readonly<Record<string, unknown>>,
    branches?: FunctionBranches,
  ])[]
): Set<string> {
  const tokens = new Set<string>();
  for (const [mod, branches] of modules) {
    for (const [, classString] of classStringsOf(mod, branches)) {
      for (const token of classString.split(/\s+/)) {
        if (token.length > 0) tokens.add(token);
      }
    }
  }
  return tokens;
}

function escapeClassName(token: string): string {
  return token.replace(/[^A-Za-z0-9_-]/g, "\\$&");
}

export function sourceTokenNames(css: string): SchemeTokenNames {
  const light = new Set<string>();
  const dark = new Set<string>();
  for (const { block, property } of themeTokenDeclarations(css)) {
    (block === "dark :root" ? dark : light).add(property);
  }
  return { dark, light };
}

export function readBuiltStyles(
  distDir: string,
  missingPageHelp = ""
): {
  readonly css: string;
  readonly hrefs: readonly string[];
} {
  const indexHtml = join(distDir, "index.html");
  if (!existsSync(indexHtml)) {
    throw new Error(`No built page found at ${indexHtml}.${missingPageHelp}`);
  }
  const hrefs = linkedStylesheets(readFileSync(indexHtml, "utf8"));
  assert.ok(hrefs.length > 0, `${indexHtml} links no stylesheet.`);
  const css = hrefs
    .map((href) => {
      assert.ok(
        !/^(?:[a-z][a-z\d+.-]*:|\/\/)/i.test(href),
        `${indexHtml} links the stylesheet ${href}, which is no file of this build.`
      );
      return readFileSync(join(distDir, href), "utf8");
    })
    .join("\n");
  return { css, hrefs };
}

export function missingBuiltClasses(css: string, tokens: Iterable<string>): string[] {
  const missing: string[] = [];
  for (const token of tokens) {
    if (!css.includes(escapeClassName(token))) missing.push(token);
  }
  return missing;
}

export function missingBuiltColorTokens(css: string, source: SchemeTokenNames): string[] {
  const built = rootTokenNames(css);
  return [
    ...[...source.light]
      .filter((token) => !built.light.has(token))
      .map((token) => `${token}, of a @theme block, is not in the built @layer theme`),
    ...[...source.dark]
      .filter((token) => !built.dark.has(token))
      .map((token) => `${token}, of the dark scheme's :root, is not in the built dark scheme`),
  ];
}
