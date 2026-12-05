import { readFileSync } from "node:fs";
import { join } from "node:path";

import {
  type CssBlock,
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "../../theme/css-source";

/** One rule of `styles.css`: its selector list, kept whole, since a comma inside `:is(…)`
 *  separates no selectors, its body as written, and its declarations, each written
 *  `property: value`. */
interface StyleRule {
  readonly body: string;
  readonly declared: ReadonlySet<string>;
  readonly selectors: string;
}

/** Every rule of `styles.css` at any depth - an at-rule's block (`@media`, `@supports`) holds
 *  rules of its own - with its selector list kept whole. */
function styleRules(): StyleRule[] {
  const css = withoutComments(
    readFileSync(join(import.meta.dir, "..", "..", "styles.css"), "utf8")
  );
  const rulesOf = (sheet: string): CssBlock[] =>
    topLevelBlocks(sheet).flatMap((block) =>
      block.prelude.startsWith("@") ? rulesOf(block.body) : [block]
    );
  return rulesOf(css).map(({ body, prelude }) => ({
    body,
    declared: new Set(ruleDeclarations(body).map(({ property, value }) => `${property}: ${value}`)),
    selectors: prelude,
  }));
}

/**
 * Rules of `styles.css` that give blocks in a node's words their own sideways scroll
 * (decision 282). Keep the row's rule and the shared Markdown rules: the latter reach a
 * table through its `.dispatch-markdown` wrapper. The unit test DOM loads none of
 * `styles.css`, so tests append this sheet and read the computed styles on the actual blocks.
 */
export function wordsScrollSheet(): HTMLStyleElement {
  const rules = styleRules().filter(
    ({ declared, selectors }) =>
      (selectors.includes("[data-node-words]") || selectors.includes(".dispatch-markdown")) &&
      declared.has("overflow-x: auto")
  );
  if (rules.length === 0)
    throw new Error("no rule of styles.css scrolls a block in a node's words");
  const sheet = document.createElement("style");
  sheet.textContent = rules.map(({ body, selectors }) => `${selectors} { ${body} }`).join("\n");
  return sheet;
}

/** The selectors, one by one, of every rule of `styles.css` that declares `overflow-x: auto`,
 *  which `RowText.tsx` decides that a block scrolls from by name (`SCROLLED_BY_RULE`). */
export function autoScrollSelectors(): string[] {
  return styleRules()
    .filter(({ declared }) => declared.has("overflow-x: auto"))
    .flatMap(({ selectors }) => selectorList(selectors));
}

/** The selectors of a selector list, each trimmed, split at its top-level commas: a comma inside
 *  `:is(…)` or an attribute selector's brackets does not split, so
 *  `:is(.dispatch-doc .milkdown, .dispatch-markdown) table` is one selector. */
export function selectorList(selectors: string): string[] {
  const parts: string[] = [];
  let depth = 0;
  let from = 0;
  for (let at = 0; at < selectors.length; at += 1) {
    const char = selectors[at];
    if (char === "(" || char === "[") depth += 1;
    else if (char === ")" || char === "]") depth -= 1;
    else if (char === "," && depth === 0) {
      parts.push(selectors.slice(from, at).trim());
      from = at + 1;
    }
  }
  parts.push(selectors.slice(from).trim());
  return parts;
}

/**
 * Lays the content of each element `selectors` names out past its box sideways, until the answer
 * is called, as a wide table's or a long line of code's is laid out in the browser. A unit test's
 * DOM lays nothing out, so there every box holds its content (its scroll width and its client
 * width both 0) and none has anywhere to scroll.
 */
export function overflowing(selectors: string): () => void {
  const own = Object.getOwnPropertyDescriptor(Element.prototype, "scrollWidth");
  Object.defineProperty(Element.prototype, "scrollWidth", {
    configurable: true,
    get(this: Element) {
      return this.matches(selectors) ? 1 : (own?.get?.call(this) ?? 0);
    },
  });
  return () => {
    if (own === undefined) Reflect.deleteProperty(Element.prototype, "scrollWidth");
    else Object.defineProperty(Element.prototype, "scrollWidth", own);
  };
}
