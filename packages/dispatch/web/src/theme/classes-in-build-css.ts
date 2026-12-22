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

/**
 * The exact regression this check exists to catch: a class string in `classes.ts` or
 * `shell-classes.ts` that Tailwind's static content scanner cannot see (because it was
 * assembled at runtime instead of written as a literal) silently produces no CSS rule.
 * `no-raw-colors.test.ts` rejects the construction pattern that causes this; this script
 * independently verifies the *outcome* — every class token every export of either module can
 * produce must have a matching rule in the real, currently-built stylesheet the page links.
 *
 * It holds the build's colour tokens to `styles.css` too: Tailwind writes a `@theme` token only
 * where a class or a `var()` reads it, so a token a script alone reads (`getComputedStyle`) is
 * pruned from the build unless it is in `@theme static`, and the script then reads an empty
 * string. Each `--color-*` token `styles.css` declares must be in the built sheet by name, in the
 * light scheme's theme layer and in the dark scheme's `:root`; the values are not compared,
 * since the minifier rewrites them (`#ffffff` is `#fff`).
 */
const DIST_DIR = join(import.meta.dir, "..", "..", "dist");
const STYLES_CSS = join(import.meta.dir, "..", "styles.css");

/** The branches of each function export of a module of classes: the argument that gives each, as
 *  written, and the class string it returns there. */
type FunctionBranches = Readonly<
  Record<string, readonly (readonly [label: string, value: string])[]>
>;

/** `shell-classes.ts`'s function exports, by their branches. `inputClasses(recessed)` returns one
 *  of two literal strings chosen at runtime — both are static text in shell-classes.ts
 *  (Tailwind's scanner sees both), but neither is reachable by iterating the module's own
 *  exports, since the function itself is the export. */
export const SHELL_CLASS_FUNCTION_BRANCHES: FunctionBranches = {
  inputClasses: [
    ["true", shellClasses.inputClasses(true)],
    ["false", shellClasses.inputClasses(false)],
  ],
};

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

/** Every class token an export of `classes.ts` or `shell-classes.ts` can produce. */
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

/** The `--color-*` tokens `styles.css` declares (`themeTokenDeclarations`): `light`, each of a
 *  top-level `@theme` or `@theme static` block; `dark`, each of the `:root` of a top-level
 *  dark-scheme block. */
function sourceTokenNames(css: string): SchemeTokenNames {
  const light = new Set<string>();
  const dark = new Set<string>();
  for (const { block, property } of themeTokenDeclarations(css)) {
    (block === "dark :root" ? dark : light).add(property);
  }
  return { dark, light };
}

function main(distDir = DIST_DIR): void {
  const indexHtml = join(distDir, "index.html");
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
      return readFileSync(join(distDir, href), "utf8");
    })
    .join("\n");

  // An attribute selector for this class invalidates the editor subtree on unrelated class
  // changes, including the focus class ProseMirror removes when the comment box takes focus.
  assert.ok(
    !/\[class~=["']?not-prose["']?\]/.test(css),
    "Typography must not invalidate descendants on unrelated class changes."
  );
  assert.ok(
    /\.prose :where\(p\):not\(:where\(\.not-prose,\s*\.not-prose \*\)\)/.test(css),
    "Typography must still exclude content inside not-prose."
  );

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
  main(process.argv[2]);
}
