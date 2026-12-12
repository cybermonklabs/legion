/** @stack real */
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmItems, type MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import { expect, test } from "./test";
import { caret, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

function blocks(markdown: string) {
  const found: [string, string][] = [];
  const visit = (node: MarkdownNode) => {
    if (node.type === "code" || node.type === "html") found.push([node.type, node.value ?? ""]);
    for (const child of node.children ?? []) visit(child);
  };
  visit(fromMarkdown(markdown));
  return found;
}

const forms = [
  ["nested indented code", "-\tb\n\n\t\t    code"],
  ["nested pre", "-\tb\n\n\t\t<pre>\n\t\t\tx\n\t\t</pre>"],
  ["nested div", "-\tb\n\n\t\t<div>\n\t\tx\n\t\t</div>"],
  ["nested fence", "-\tb\n\n\t\t   ```\n\t\t   x\n\t\t   ```"],
  ["marker-line code", "-\t    code"],
  ["second cut tab", "-\t\tcode"],
  ["code indent after space padding", "- \t code"],
  ["whole code-owned tab", "-\t    \tcode"],
  ["quote before code", ">\t    code"],
  ["two markers", "- -\tb\n\n\t\t    code"],
  ["quote before marker", "> -\tb\n>\n>\t        code"],
  ["quoted fence blank tab", "> ```\n>\tx\n>\t\n> ```"],
] as const;

for (const key of ["Enter", "Tab"] as const) {
  for (const [label, form] of forms) {
    // SLOW(>=2s): Drives the real comment textarea and its native undo history.
    test(`marker padding preserves blocks: ${key}, ${label}`, async ({ page }) => {
      const indent = key === "Enter" ? "   " : "  ";
      const nested = form.replaceAll("\n>", `\n${indent}>`);
      const before = key === "Enter" ? `9. a\n${indent}${nested}` : `- z\n- a\n${indent}${nested}`;
      const world = await seedWritingBoxes();
      const { field } = await openBox(page, world, "comment");
      await field.fill(before);
      const at = key === "Enter" ? 4 : 6;
      await caret(field, at);
      const expectedBlocks = blocks(before);
      expect(expectedBlocks).toHaveLength(1);
      const initialItems = gfmItems(before);
      const expectedItems = key === "Enter"
        ? [initialItems[0], ["", null, 1, null], ...initialItems.slice(1).map(([words, parent, depth, checked]) => [words, parent === "a" ? "" : parent, depth, checked])]
        : initialItems.map(([words, parent, depth, checked], index) => index === 0 ? [words, parent, depth, checked] : [words, words === "a" ? "z" : parent, depth + 1, checked]);
      await field.press(key);
      const after = await field.inputValue();
      expect(after).not.toBe(before);
      expect(gfmItems(after)).toEqual(expectedItems);
      expect(blocks(after)).toEqual(expectedBlocks);
      await expect(field).toBeFocused();
      const selection = await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd]);
      expect(selection).toEqual(key === "Enter" ? [9, 9] : [8, 8]);
      if (label === "whole code-owned tab") expect(after).toContain("\tcode");
      if (key === "Enter" && label === "nested indented code") {
        await page.screenshot({ path: test.info().outputPath("marker-padding.png") });
      }
      console.log("MARKER_PADDING " + JSON.stringify({ key, label, before, after, selection, blocks: blocks(after) }));
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(before);
    });
  }
}
