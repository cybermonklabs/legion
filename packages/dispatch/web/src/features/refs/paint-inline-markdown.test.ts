import { beforeAll, expect, test } from "bun:test";

import type { DisplayTree } from "../../api/types";
import { loadedEngine, warmMarkdownRenderer } from "./markdown-engine";
import { paintInlineMarkdown } from "./paint-inline-markdown";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function paragraph(text: string) {
  return { content: [{ text, type: "text" }], type: "paragraph" };
}

test("a compact paint keeps a display formula in its line, between the words around it", () => {
  const engine = loadedEngine();
  if (engine === undefined) throw new Error("the Markdown engine did not load");
  const tree = {
    content: [
      paragraph("before"),
      { content: [{ text: "x^2", type: "text" }], type: "math_block" },
      paragraph("after"),
    ],
    type: "doc",
  } as unknown as DisplayTree;
  const doc = engine.draw(tree);
  if (doc === undefined) throw new Error("the engine refused the tree");
  const element = document.createElement("span");
  paintInlineMarkdown(element, doc, engine.serializer, WHOLE_TEXT);
  const formulas = element.querySelectorAll("[data-math-display]");
  expect(formulas).toHaveLength(1);
  const [formula] = formulas;
  expect(formula?.previousSibling?.textContent).toBe("before ");
  expect(formula?.nextSibling?.textContent).toBe(" after");
});
