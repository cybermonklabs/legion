import { readFileSync } from "node:fs";
import { join } from "node:path";

import {
  type CssBlock,
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "../../theme/css-source";

/**
 * The rules of `styles.css` that give a block in a node's words a sideways scroll of its own
 * (decision 282): each names a Markdown body (`.dispatch-markdown`, which a node's words draw
 * their text in) or the row itself, and declares `overflow-x: auto`. The rule covered
 * `[data-node-words]` alone until step 9's review, fix 28, where a code block clipped at a
 * card's edge moved it onto every Markdown body - a comment, an ask, a message, a node's words
 * - so one rule now scrolls them all, a table among them, which reaches the rule through its
 * `.dispatch-markdown` wrapper. A unit test's DOM applies the rules a test gives it, and
 * `getComputedStyle` reads them back, but it never loads `styles.css`: a case that reads what
 * these rules do appends this sheet itself (`wordsScrollSheet`) and reads the computed styles
 * on the blocks themselves. Throws where `styles.css` holds none, so no case passes on no
 * rules.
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
