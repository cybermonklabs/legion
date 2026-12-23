import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

import {
  linkedStylesheets,
  rootTokenNames,
  type SchemeTokenNames,
  themeTokenDeclarations,
} from "./built-css-tokens";

/** The branches of each function export of a module of classes: the argument that gives each, as
 *  written, and the class string it returns there. */
export type FunctionBranches = Readonly<
  Record<string, readonly (readonly [label: string, value: string])[]>
>;

/**
 * Each class string an export of the module of classes `mod` holds, by the path a reader writes
 * it at: a class string, a plain record of them at any depth (`pageComposer.chipOff.ask`), and
 * each branch `functionBranches` gives a function export (`inputClasses(true)`). An array (the
 * contrast checks, the tints, a list of other exports), a colour pair (`PAGE_COLORS` and
 * `THEME_COLORS` hold nothing else), a swatch and a function export with no branches given hold
 * none.
 */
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

/** Every class token produced by the supplied module exports and function branches. */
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

/**
 * A class name as the stylesheet spells it: a CSS identifier escapes every character outside
 * `[A-Za-z0-9_-]`, which for Tailwind's output is the colon of a variant, the slash of an
 * opacity, and every bracket, paren, comma, hash and percent an arbitrary property carries.
 * Escaping only `:` and `/` would look for `[mask-image:linear-gradient(...)]` verbatim and never
 * find the rule Tailwind emits.
 */
function escapeClassName(token: string): string {
  return token.replace(/[^A-Za-z0-9_-]/g, "\\$&");
}

/** Colour tokens from the consuming app's source sheet, by scheme. */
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
