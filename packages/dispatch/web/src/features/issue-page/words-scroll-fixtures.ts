import { readFileSync } from "node:fs";
import { join } from "node:path";

import {
  type CssBlock,
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks";

export function wordsScrollSheet(): HTMLStyleElement {
  const css = withoutComments(
    readFileSync(join(import.meta.dir, "..", "..", "styles.css"), "utf8")
  );
  const rulesOf = (sheet: string): CssBlock[] =>
    topLevelBlocks(sheet).flatMap((block) =>
      block.prelude.startsWith("@") ? rulesOf(block.body) : [block]
    );
  const rules = rulesOf(css).flatMap(({ body, prelude }) => {
    const inWords =
      prelude.includes("[data-node-words]") ||
      prelude.includes(".dispatch-markdown") ||
      prelude.includes("[data-markdown-table-scroll]");
    const scrolls = ruleDeclarations(body).some(
      ({ property, value }) => property === "overflow-x" && value === "auto"
    );
    const framedTable = prelude.includes("[data-markdown-table-scroll] > table");
    return inWords && (scrolls || framedTable) ? [`${prelude} { ${body} }`] : [];
  });
  if (rules.length === 0)
    throw new Error("no rule of styles.css scrolls a block in a node's words");
  const sheet = document.createElement("style");
  sheet.textContent = rules.join("\n");
  return sheet;
}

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
