import { ruleDeclarations, topLevelBlocks, withoutComments } from "./css-source";

const LINK_TAG = /<link\b([^>]*)>/gi;
const ATTRIBUTE = /([^\s"'>/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;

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

const DARK_SCHEME_PRELUDE = /^@media ?\( ?prefers-color-scheme ?: ?dark ?\)$/;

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

export function builtColorValues(css: string): BuiltColorValues {
  const values = { dark: new Map<string, string>(), light: new Map<string, string>() };
  visitBuiltColorTokens(css, (scheme, property, value) => values[scheme].set(property, value));
  return values;
}

export interface ThemeTokenDeclaration {
  readonly block: "@theme" | "@theme static" | "dark :root";
  readonly property: string;
  readonly value: string;
}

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
