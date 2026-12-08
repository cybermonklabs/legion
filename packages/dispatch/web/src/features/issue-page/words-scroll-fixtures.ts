import { readFileSync } from "node:fs";
import { join } from "node:path";

import {
  type CssBlock,
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks/css-source";

/**
 * Rules of `styles.css` that give blocks in a node's words their own sideways scroll
 * (decision 282). Keep the row's rule and the shared Markdown rules: the latter reach a
 * table through its `.dispatch-markdown` wrapper. The unit test DOM loads none of
 * `styles.css`, so tests append this sheet and read the computed styles on the actual blocks.
 */
export function wordsScrollSheet(): HTMLStyleElement {
  const css = withoutComments(
    readFileSync(join(import.meta.dir, "..", "..", "styles.css"), "utf8")
  );
  // Each rule at any depth: an at-rule's block (`@media`, `@supports`) holds rules of its own.
  const rulesOf = (sheet: string): CssBlock[] =>
    topLevelBlocks(sheet).flatMap((block) =>
      block.prelude.startsWith("@") ? rulesOf(block.body) : [block]
    );
  const rules = rulesOf(css).flatMap(({ body, prelude }) => {
    const inWords = prelude.includes("[data-node-words]") || prelude.includes(".dispatch-markdown");
    const scrolls = ruleDeclarations(body).some(
      ({ property, value }) => property === "overflow-x" && value === "auto"
    );
    // Keep the whole selector: a comma inside :is(…) does not split a selector list.
    return inWords && scrolls ? [`${prelude} { ${body} }`] : [];
  });
  if (rules.length === 0)
    throw new Error("no rule of styles.css scrolls a block in a node's words");
  const sheet = document.createElement("style");
  sheet.textContent = rules.join("\n");
  return sheet;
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
