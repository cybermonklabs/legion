import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

import {
  linkedStylesheets,
  rootTokenNames,
  type SchemeTokenNames,
  themeTokenDeclarations,
} from "./built-css-tokens";
import * as classes from "./classes";
import * as shellClasses from "./shell-classes";

const DIST_DIR = join(import.meta.dir, "..", "..", "dist");
const STYLES_CSS = join(import.meta.dir, "..", "styles.css");

type FunctionBranches = Readonly<
  Record<string, readonly (readonly [label: string, value: string])[]>
>;

export const SHELL_CLASS_FUNCTION_BRANCHES: FunctionBranches = {
  inputClasses: [
    ["true", shellClasses.inputClasses(true)],
    ["false", shellClasses.inputClasses(false)],
  ],
};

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

export function collectClassTokens(): Set<string> {
  const tokens = new Set<string>();
  for (const [, classString] of [
    ...classStringsOf(classes),
    ...classStringsOf(shellClasses, SHELL_CLASS_FUNCTION_BRANCHES),
  ]) {
    for (const token of classString.split(/\s+/)) {
      if (token.length > 0) {
        tokens.add(token);
      }
    }
  }
  return tokens;
}

function escapeClassName(token: string): string {
  return token.replace(/[^A-Za-z0-9_-]/g, "\\$&");
}

function sourceTokenNames(css: string): SchemeTokenNames {
  const light = new Set<string>();
  const dark = new Set<string>();
  for (const { block, property } of themeTokenDeclarations(css)) {
    (block === "dark :root" ? dark : light).add(property);
  }
  return { dark, light };
}

function main(): void {
  const indexHtml = join(DIST_DIR, "index.html");
  if (!existsSync(indexHtml)) {
    throw new Error(
      `No built page found at ${indexHtml}. Run "bun run build:web" before "bun run check:classes".`
    );
  }
  const hrefs = linkedStylesheets(readFileSync(indexHtml, "utf8"));
  assert.ok(hrefs.length > 0, `${indexHtml} links no stylesheet.`);
  const css = hrefs
    .map((href) => {
      assert.ok(
        !/^(?:[a-z][a-z\d+.-]*:|\/\/)/i.test(href),
        `${indexHtml} links the stylesheet ${href}, which is no file of this build.`
      );
      return readFileSync(join(DIST_DIR, href), "utf8");
    })
    .join("\n");

  const tokens = [...collectClassTokens()].sort();
  assert.ok(
    tokens.length > 50,
    "Expected classes.ts and shell-classes.ts to expose more than 50 class tokens."
  );
  for (const token of tokens) {
    assert.ok(
      css.includes(escapeClassName(token)),
      `"${token}" has no rule in the built stylesheet.`
    );
  }

  const source = sourceTokenNames(readFileSync(STYLES_CSS, "utf8"));
  const built = rootTokenNames(css);
  const missing = [
    ...[...source.light]
      .filter((token) => !built.light.has(token))
      .map((token) => `${token}, of a @theme block, is not in the built @layer theme`),
    ...[...source.dark]
      .filter((token) => !built.dark.has(token))
      .map((token) => `${token}, of the dark scheme's :root, is not in the built dark scheme`),
  ];
  assert.deepEqual(
    missing,
    [],
    `The built stylesheet lacks colour tokens styles.css declares; a @theme token no class or var() reads is kept only under @theme static:\n${missing.join("\n")}`
  );

  console.log(
    `Checked ${tokens.length} class tokens, ${source.light.size} light and ${source.dark.size} dark colour tokens across ${hrefs.length} linked stylesheet(s).`
  );
}

if (import.meta.main) {
  main();
}
