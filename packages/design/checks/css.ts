import postcss, { AtRule, type Node, Rule } from "postcss";

/** A declaration, with the preludes of the blocks around it, outermost first. */
export interface CssDeclaration {
  readonly property: string;
  /** The value without its important mark, which `important` holds. */
  readonly value: string;
  readonly important: boolean;
  readonly context: readonly string[];
  readonly line: number;
}

/** An at-rule that ends in `;` (`@apply p-4;`). */
export interface CssStatement {
  readonly name: string;
  readonly prelude: string;
  readonly line: number;
}

export interface ParsedCss {
  readonly declarations: CssDeclaration[];
  readonly statements: CssStatement[];
}

/** An at-rule's prelude, its name in lower case; an `@property` name is read as a declaration's. */
function atRulePrelude(at: AtRule): string {
  const name = at.name.toLowerCase();
  const params = name === "property" ? unescapeCss(at.params).toLowerCase() : at.params;
  return `@${name} ${params}`.trim();
}

/** The preludes of the blocks around a node, outermost first, with whitespace collapsed. */
function contextOf(node: Node): string[] {
  const context: string[] = [];
  for (let at = node.parent; at !== undefined; at = at.parent) {
    const prelude =
      at instanceof Rule ? at.selector : at instanceof AtRule ? atRulePrelude(at) : undefined;
    if (prelude !== undefined) context.unshift(prelude.replace(/\s+/g, " "));
  }
  return context;
}

/** A CSS escape, as a regular expression's source: a backslash and 1 to 6 hex digits (the first
 *  group) with one optional whitespace, or a backslash and any other character (the second), but
 *  not a newline, which CSS does not escape. */
export const ESCAPE = String.raw`\\(?:([0-9a-fA-F]{1,6})\s?|([^\n\r\f]))`;

/** A CSS identifier with its escapes read: `\6c ayer` gives `layer`. An escape that names no
 *  character (0, a surrogate, past U+10FFFF) gives U+FFFD, as CSS reads it. */
export function unescapeCss(name: string): string {
  return name.replace(new RegExp(ESCAPE, "g"), (_, hex: string | undefined, character: string) => {
    if (hex === undefined) return character;
    const code = Number.parseInt(hex, 16);
    const none = code === 0 || (code >= 0xd800 && code <= 0xdfff) || code > 0x10ffff;
    return String.fromCodePoint(none ? 0xfffd : code);
  });
}

/** A declaration as its stylesheet writes it, the important mark included. */
export const declarationText = ({
  property,
  value,
  important,
}: Pick<CssDeclaration, "property" | "value" | "important">) =>
  `${property}: ${value}${important ? " !important" : ""}`;

/** A CSS property without its vendor prefix. */
export const unprefixed = (property: string) => property.replace(/^-(webkit|moz|ms|epub)-/, "");

/** The custom properties a value reads: `var(--a, var(--b))` gives `--a` and `--b`. */
export function varNames(value: string): string[] {
  return [...value.matchAll(/var\(\s*(--[\w-]+)/g)].map((match) => match[1] as string);
}

/**
 * `value` with each `var()`'s fallback taken out: `var(--a, #fff)` gives `var(--a)`. A class
 * compiled against a referenced theme carries each theme key's value as the fallback of its
 * `var()`, which is the theme's own text, not the class's.
 */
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

/** Reads a stylesheet into its declarations and its at-rule statements, nesting included. */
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
