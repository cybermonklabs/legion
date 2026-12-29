import postcss, { AtRule, type Node, Rule } from "postcss";

export interface CssDeclaration {
  readonly property: string;
  readonly value: string;
  readonly important: boolean;
  readonly context: readonly string[];
  readonly line: number;
}

export interface CssStatement {
  readonly name: string;
  readonly prelude: string;
  readonly line: number;
}

export interface ParsedCss {
  readonly declarations: CssDeclaration[];
  readonly statements: CssStatement[];
}

function atRulePrelude(at: AtRule): string {
  const name = at.name.toLowerCase();
  const params = name === "property" ? unescapeCss(at.params).toLowerCase() : at.params;
  return `@${name} ${params}`.trim();
}

function contextOf(node: Node): string[] {
  const context: string[] = [];
  for (let at = node.parent; at !== undefined; at = at.parent) {
    const prelude =
      at instanceof Rule ? at.selector : at instanceof AtRule ? atRulePrelude(at) : undefined;
    if (prelude !== undefined) context.unshift(prelude.replace(/\s+/g, " "));
  }
  return context;
}

export const ESCAPE = String.raw`\\(?:([0-9a-fA-F]{1,6})\s?|([^\n\r\f]))`;

export function unescapeCss(name: string): string {
  return name.replace(new RegExp(ESCAPE, "g"), (_, hex: string | undefined, character: string) => {
    if (hex === undefined) return character;
    const code = Number.parseInt(hex, 16);
    const none = code === 0 || (code >= 0xd800 && code <= 0xdfff) || code > 0x10ffff;
    return String.fromCodePoint(none ? 0xfffd : code);
  });
}

export const declarationText = ({
  property,
  value,
  important,
}: Pick<CssDeclaration, "property" | "value" | "important">) =>
  `${property}: ${value}${important ? " !important" : ""}`;

export const unprefixed = (property: string) => property.replace(/^-(webkit|moz|ms|epub)-/, "");

export function varNames(value: string): string[] {
  return [...value.matchAll(/var\(\s*(--[\w-]+)/g)].map((match) => match[1] as string);
}

export function withoutFallbacks(value: string): string {
  let kept = "";
  let at = 0;
  for (const match of value.matchAll(/(?<![\w-])var\(/g)) {
    const start = match.index;
    if (start < at) continue;
    let depth = 0;
    let end = start + "var".length;
    for (; end < value.length; end++) {
      if (value[end] === "(") depth++;
      else if (value[end] === ")" && --depth === 0) break;
    }
    const name =
      value
        .slice(start + "var(".length, end)
        .split(",")[0]
        ?.trim() ?? "";
    kept += `${value.slice(at, start)}var(${name})`;
    at = end + 1;
  }
  return kept + value.slice(at);
}

export function parseCss(text: string): ParsedCss {
  const root = postcss.parse(text);
  const declarations: CssDeclaration[] = [];
  const statements: CssStatement[] = [];
  root.walkDecls((decl) => {
    declarations.push({
      property: unescapeCss(decl.prop).toLowerCase(),
      value: decl.value,
      important: decl.important === true,
      context: contextOf(decl),
      line: decl.source?.start?.line ?? 0,
    });
  });
  root.walkAtRules((rule) => {
    if (rule.nodes !== undefined) return;
    statements.push({ name: rule.name, prelude: rule.params, line: rule.source?.start?.line ?? 0 });
  });
  return { declarations, statements };
}
