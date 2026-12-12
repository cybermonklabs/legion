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

// Plan item 34: the newline key at the end of an item's words writes the new
// item's marker with one space, and the blocks the new item takes keep their
// values under the change of content column. A task item's padding stands
// either between its marker and its box or after its box; only the first is
// the marker's.
const markers = [
  ["bullet", "-", "-"],
  ["numbered", "1.", "2."],
  ["task", "- [ ]", "- [ ]"],
  ["task marker", "-", "- [ ]"],
] as const;
const paddings = [
  ["tab", "\t"],
  ["2 spaces", "  "],
  ["3 spaces", "   "],
  ["4 spaces", "    "],
] as const;

function lead(column: number, tab: boolean) {
  return tab && column >= 4 ? `\t${" ".repeat(column - 4)}` : " ".repeat(column);
}

function laterBlock(kind: "code" | "fence" | "html", content: number, tab: boolean) {
  if (kind === "code") return `${lead(content + 4, tab)}code`;
  if (kind === "fence") return ["```", "x", "```"].map((line) => `${lead(content + 3, tab)}${line}`).join("\n");
  return `${lead(content, tab)}<pre>\n${lead(content + 1, tab)}x\n${lead(content, tab)}</pre>`;
}

for (const [kindLabel, marker, nextMarker] of markers) {
  for (const [paddingLabel, padding] of paddings) {
    for (const kind of ["code", "fence", "html"] as const) {
      // SLOW(>=2s): Drives the real comment textarea and its native undo history.
      test(`new item marker keeps later blocks: ${kindLabel}, ${paddingLabel}, ${kind}`, async ({ page }) => {
        const tab = padding === "\t";
        const firstLine = kindLabel === "task marker" ? `${marker}${padding}[ ] b` : `${marker}${padding}b`;
        const content = kindLabel === "task" ? 2 : tab ? 4 : marker.length + padding.length;
        const before = `${firstLine}\n\n${laterBlock(kind, content, tab)}`;
        const world = await seedWritingBoxes();
        const { field } = await openBox(page, world, "comment");
        await field.fill(before);
        await caret(field, firstLine.length);
        const expectedBlocks = blocks(before);
        expect(expectedBlocks).toHaveLength(1);
        // An empty task item's bare box reads as the item's words until words follow it.
        const expectedItems = [...gfmItems(before), [kindLabel.startsWith("task") ? "[ ]" : "", null, 1, null]];
        await field.press("Enter");
        const after = await field.inputValue();
        expect(gfmItems(after)).toEqual(expectedItems);
        expect(blocks(after)).toEqual(expectedBlocks);
        await expect(field).toBeFocused();
        const selection = await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd]);
        expect(selection[0]).toBe(selection[1]);
        const end = selection[0];
        expect(end === after.length || after[end] === "\n").toBe(true);
        const newLine = after.slice(after.lastIndexOf("\n", end - 1) + 1, end);
        if (kindLabel === "task") expect(newLine.startsWith(nextMarker)).toBe(true);
        else expect(newLine).toBe(`${nextMarker} `);
        if (kindLabel === "bullet" && tab && kind === "code") {
          await page.screenshot({ path: test.info().outputPath("new-item-marker.png") });
        }
        console.log("NEW_ITEM_MARKER " + JSON.stringify({ kindLabel, paddingLabel, kind, before, after, selection, blocks: blocks(after) }));
        await field.press("ControlOrMeta+z");
        await expect(field).toHaveValue(before);
      });
    }
  }
}

// Plan item 34: the `>` of a quote that holds the whole list is followed by
// spaces on a line the key moves, as is the `>` of a quote the key moves.
const quoteForms = [
  ["Tab", "outer quote tab before marker", ">\t- z\n>\t- b", ">     - b", 2],
  ["Shift+Tab", "outer quote tab before nested marker", ">\t- z\n>\t  - b", ">   - b", 1],
  ["Tab", "outer quote tab before continuation", "> - z\n> - b\n>\tmore", ">   - b", 2],
] as const;

for (const [key, label, before, second, depth] of quoteForms) {
  // SLOW(>=2s): Drives the real comment textarea and its native undo history.
  test(`outer quote padding becomes spaces: ${key}, ${label}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    const at = before.lastIndexOf("b");
    await caret(field, at);
    const expectedItems = gfmItems(before).map(([words, parent, itemDepth, checked], index) =>
      index === 0 ? [words, parent, itemDepth, checked] : [words, depth === 2 ? "z" : null, depth, checked],
    );
    await field.press(key);
    const after = await field.inputValue();
    expect(gfmItems(after)).toEqual(expectedItems);
    expect(after.split("\n")[0]).toBe(before.split("\n")[0]);
    expect(after.split("\n")[1]).toBe(second);
    for (const line of after.split("\n").slice(1)) expect(line).not.toContain("\t");
    await expect(field).toBeFocused();
    const selection = await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd]);
    expect(selection[0]).toBe(selection[1]);
    expect(after[selection[0]]).toBe("b");
    console.log("OUTER_QUOTE " + JSON.stringify({ label, before, after, selection }));
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}
