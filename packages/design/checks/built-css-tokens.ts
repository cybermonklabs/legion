import { ruleDeclarations, topLevelBlocks, withoutComments } from "./css-source";

// Tailwind emits light theme variables into @layer theme. Dark overrides are separate:
// a declaration there alone cannot make a variable available in the light scheme.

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
    if (attributes === undefined) throw new Error("LINK_TAG must capture the attributes");
    const values = new Map<string, string>();
    for (const [, name, double, single, bare] of attributes.matchAll(ATTRIBUTE)) {
      if (name === undefined) throw new Error("ATTRIBUTE must capture the attribute name");
      values.set(name.toLowerCase(), double ?? single ?? bare ?? "");
    }
    const rel = (values.get("rel") ?? "").toLowerCase().split(/\s+/);
    const href = values.get("href");
    if (rel.includes("stylesheet") && href !== undefined && href !== "") hrefs.push(href);
  }
  return hrefs;
}

/** A dark-scheme block's prelude, its white space collapsed to one space or none, since the
 *  minifier writes `@media (prefers-color-scheme:dark)`. */
const DARK_SCHEME_PRELUDE = /^@media ?\( ?prefers-color-scheme ?: ?dark ?\)$/;

/** Root selectors used for the built theme and the app's dark overrides. */
const ROOT_SELECTOR = /^:root(?:,:host)?$/;

function visitRootColorTokens(
  css: string,
  scheme: "light" | "dark",
  visit: (scheme: "light" | "dark", property: string, value: string) => void
): void {
  for (const rule of topLevelBlocks(css)) {
    if (!ROOT_SELECTOR.test(rule.prelude.replace(/\s+/g, ""))) continue;
    for (const { property, value } of ruleDeclarations(rule.body)) {
      if (property.startsWith("--color-")) visit(scheme, property, value);
    }
  }
}

/** The `--color-*` tokens a style sheet declares, by scheme: `light` and `dark`. */
export interface SchemeTokenNames {
  readonly light: ReadonlySet<string>;
  readonly dark: ReadonlySet<string>;
}

function visitBuiltColorTokens(
  css: string,
  visit: (scheme: "light" | "dark", property: string, value: string) => void
): void {
  for (const block of topLevelBlocks(withoutComments(css))) {
    const prelude = block.prelude.replace(/\s+/g, " ");
    if (prelude === "@layer theme") visitRootColorTokens(block.body, "light", visit);
    else if (DARK_SCHEME_PRELUDE.test(prelude)) visitRootColorTokens(block.body, "dark", visit);
  }
}

export function rootTokenNames(css: string): SchemeTokenNames {
  const names = { dark: new Set<string>(), light: new Set<string>() };
  visitBuiltColorTokens(css, (scheme, property) => names[scheme].add(property));
  return names;
}

export interface BuiltColorValues {
  readonly light: ReadonlyMap<string, string>;
  readonly dark: ReadonlyMap<string, string>;
}

/** Built declarations in stylesheet order; dark values are overrides, not an inherited palette. */
export function builtColorValues(css: string): BuiltColorValues {
  const values = { dark: new Map<string, string>(), light: new Map<string, string>() };
  visitBuiltColorTokens(css, (scheme, property, value) => values[scheme].set(property, value));
  return values;
}

/** A source color declaration with its scheme and Tailwind block kind. */
export interface ThemeTokenDeclaration {
  readonly block: "@theme" | "@theme static" | "dark :root";
  readonly property: string;
  readonly value: string;
}

/**
 * Each `--color-*` declaration of the source style sheet `css` (not the build), in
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
