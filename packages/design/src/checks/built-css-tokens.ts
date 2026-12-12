import { readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { ruleDeclarations, topLevelBlocks, withoutComments } from "./css-source";

/**
 * What an app's production build wrote, read from the `builtDir` its `DesignApp` names, as the
 * built-class check (`classes-in-build-css.ts`) and the font-hash check (`font-hash.ts`) read it:
 * the stylesheets the build's `index.html` links, and the `--color-*` tokens of a linked sheet.
 * Tailwind writes each `@theme` token it keeps as a custom property of `:root,:host` inside
 * `@layer theme`, and Vite keeps the source stylesheet's dark-scheme `:root` as a top-level
 * `@media (prefers-color-scheme:dark){:root{…}}`. The fixtures under `tests/fixtures/` are
 * excerpts of one such build, which `tests/theme/built-css-tokens.test.ts` reads. Beside them,
 * the `--color-*` declarations of the source stylesheet itself (`themeTokenDeclarations`), which
 * the build's tokens are held to and the tests read the source's values from.
 */

/** A `<link …>` tag, and each attribute of one: its name and its value, double-quoted,
 *  single-quoted or bare. */
const LINK_TAG = /<link\b([^>]*)>/gi;
const ATTRIBUTE = /([^\s"'>/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;

/** The HTML page `html` with its comments taken out, read from left to right: a comment opens at
 *  `<!--` and closes at the first `-->` after it, and one left unclosed runs to the end. It finds
 *  each comment by index rather than by a pattern's `replace`, which CodeQL reads as an incomplete
 *  sanitization (`js/incomplete-multi-character-sanitization`). */
function withoutHtmlComments(html: string): string {
  let kept = "";
  let cursor = 0;
  while (cursor < html.length) {
    const open = html.indexOf("<!--", cursor);
    if (open === -1) return kept + html.slice(cursor);
    kept += html.slice(cursor, open);
    const close = html.indexOf("-->", open + 4);
    if (close === -1) return kept;
    cursor = close + 3;
  }
  return kept;
}

/** The `href` of each `<link rel="stylesheet">` of the HTML page `html`, in the order written; a
 *  link inside a comment is none. */
export function linkedStylesheets(html: string): string[] {
  const hrefs: string[] = [];
  for (const [, attributes] of withoutHtmlComments(html).matchAll(LINK_TAG)) {
    const values = new Map<string, string>();
    for (const [, name, double, single, bare] of attributes.matchAll(ATTRIBUTE)) {
      values.set(name.toLowerCase(), double ?? single ?? bare ?? "");
    }
    const rel = (values.get("rel") ?? "").toLowerCase().split(/\s+/);
    const href = values.get("href");
    if (rel.includes("stylesheet") && href !== undefined && href !== "") hrefs.push(href);
  }
  return hrefs;
}

/** Resolves a local asset URL from its referring file, or from the root for a leading slash. */
export function localAsset(root: string, from: string, asset: string): string {
  if (/^(?:[a-z][a-z\d+.-]*:|\/\/)/i.test(asset))
    throw new Error(`${from} names a non-local asset: ${asset}`);
  const path = decodeURIComponent(asset.split(/[?#]/)[0]);
  return path.startsWith("/") ? resolve(root, `.${path}`) : resolve(dirname(from), path);
}

/** Reads the build's linked stylesheets in link order, resolving each local URL. */
export function* builtStylesheets(builtDir: string): Generator<{ path: string; text: string }> {
  const index = join(builtDir, "index.html");
  for (const href of linkedStylesheets(readFileSync(index, "utf8"))) {
    const path = localAsset(builtDir, index, href);
    yield { path, text: readFileSync(path, "utf8") };
  }
}

/** A dark-scheme block's prelude, its white space collapsed to one space or none, since the
 *  minifier writes `@media (prefers-color-scheme:dark)`. */
const DARK_SCHEME_PRELUDE = /^@media ?\( ?prefers-color-scheme ?: ?dark ?\)$/;

/** The selectors a token's rule has, less their white space: `:root` (`styles.css`'s dark
 *  scheme) and `:root,:host` (Tailwind's theme layer). */
const ROOT_SELECTOR = /^:root(?:,:host)?$/;

/** Adds to `tokens` each `--color-*` property declared directly inside a `:root` rule of `css`,
 *  a block's body. */
function addRootColorTokens(css: string, tokens: Set<string>): void {
  for (const rule of topLevelBlocks(css)) {
    if (!ROOT_SELECTOR.test(rule.prelude.replace(/\s+/g, ""))) continue;
    for (const { property } of ruleDeclarations(rule.body)) {
      if (property.startsWith("--color-")) tokens.add(property);
    }
  }
}

/** The `--color-*` tokens a style sheet declares, by scheme: `light` and `dark`. */
export interface SchemeTokenNames {
  readonly light: ReadonlySet<string>;
  readonly dark: ReadonlySet<string>;
}

/**
 * The `--color-*` tokens the built stylesheet `css` declares. `light`: each declared in a `:root`
 * or `:root,:host` rule directly inside `@layer theme`, where Tailwind writes every `@theme` token
 * it keeps. `dark`: each declared in the `:root` of a top-level `@media (prefers-color-scheme:
 * dark)`. The build's top-level `:root` rules declare no colour token (they read two), so neither
 * set reads them, and a token the dark block alone declares is no light token.
 */
export function rootTokenNames(css: string): SchemeTokenNames {
  const light = new Set<string>();
  const dark = new Set<string>();
  for (const block of topLevelBlocks(withoutComments(css))) {
    const prelude = block.prelude.replace(/\s+/g, " ");
    if (prelude === "@layer theme") addRootColorTokens(block.body, light);
    else if (DARK_SCHEME_PRELUDE.test(prelude)) addRootColorTokens(block.body, dark);
  }
  return { dark, light };
}

/** A `--color-*` declaration of `styles.css`: the block it is in (a top-level `@theme` or
 *  `@theme static` block, or the `:root` of a top-level dark-scheme block), its property, and its
 *  value as `ruleDeclarations` reads it. */
export interface ThemeTokenDeclaration {
  readonly block: "@theme" | "@theme static" | "dark :root";
  readonly property: string;
  readonly value: string;
}

/**
 * Each `--color-*` declaration of the source style sheet `css` (`styles.css`, not the build), in
 * the order written: of each top-level `@theme` or `@theme static` block, and of the `:root` of
 * each top-level `@media (prefers-color-scheme: dark)`. A value keeps its inner white space
 * (`ruleDeclarations` trims only its ends), for a reader that compares it exactly.
 */
export function themeTokenDeclarations(css: string): ThemeTokenDeclaration[] {
  const rules: [block: ThemeTokenDeclaration["block"], body: string][] = [];
  for (const block of topLevelBlocks(withoutComments(css))) {
    const prelude = block.prelude.replace(/\s+/g, " ");
    if (prelude === "@theme" || prelude === "@theme static") {
      rules.push([prelude, block.body]);
    } else if (DARK_SCHEME_PRELUDE.test(prelude)) {
      for (const rule of topLevelBlocks(block.body)) {
        if (rule.prelude === ":root") rules.push(["dark :root", rule.body]);
      }
    }
  }
  return rules.flatMap(([block, body]) =>
    ruleDeclarations(body)
      .filter(({ property }) => property.startsWith("--color-"))
      .map(({ property, value }) => ({ block, property, value }))
  );
}
