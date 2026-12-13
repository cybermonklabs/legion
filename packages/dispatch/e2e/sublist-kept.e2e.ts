/** @stack real
 * A priority description's editor stores the Markdown of an item with words whose sublist's first
 * item opens with a code block or a quote, which Tab makes, and reopens it with that sublist kept.
 * A priority description stores the browser editor's own writing, so these rows exercise that
 * save. A document stores the server's writing (`pmdoc.Render`), which already keeps these shapes:
 * TestEachWriterKeepsASublistWhoseFirstItemOpensWithABlock in
 * packages/envoy/internal/dispatch/pmdoc/sublist_opening_with_a_block_test.go holds it to its
 * exact Markdown and to the exact tree that both Go's Parse and the browser editor's engine read
 * back from it, block ids left out. */
import type { Page } from "@playwright/test";

import { itemWords, type MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createPriority, listPriorities } from "./api";
import { type Item, listItems } from "./list-items";
import { engineSyntax } from "./read-back";
import { expect, type Locator, test } from "./test";

/** A list item as the one engine reads it in stored Markdown: its own words, its parent item's
 *  words, and the kinds of the blocks it holds after them. */
type StoredItem = [words: string, parent: string | null, blocks: string[]];

/** The list items the one engine reads in `markdown`, in document order. An item that opens with
 *  a block holds no paragraph before it, so its words are "". */
function storedItems(markdown: string): StoredItem[] {
  const items: StoredItem[] = [];
  const walk = (node: MarkdownNode, parent: string | null) => {
    for (const child of node.children ?? []) {
      if (child.type !== "listItem") walk(child, parent);
      else {
        const blocks = (child.children ?? []).map((block) => block.type);
        const after = blocks[0] === "paragraph" ? blocks.slice(1) : blocks;
        items.push([itemWords(child), parent, after]);
        walk(child, itemWords(child));
      }
    }
  };
  walk(engineSyntax(markdown) as unknown as MarkdownNode, null);
  return items;
}

/**
 * Puts the caret in the empty paragraph that opens the list item holding `selector`, and
 * dispatches the selectionchange ProseMirror's DOMObserver reads, as e2e/editor.ts's
 * `setEditorRange` does for a quote of text: an empty paragraph holds no text to quote.
 */
async function placeCaretInEmptyItem(editor: Locator, selector: string): Promise<void> {
  await editor.focus();
  await editor.evaluate((root, selector) => {
    const item = Array.from(root.querySelectorAll("li")).find((li) => {
      const first = li.firstElementChild;
      const opensEmpty = first?.tagName === "P" && first.textContent === "";
      return opensEmpty && li.querySelector(selector) !== null;
    });
    const paragraph = item?.firstElementChild;
    if (!paragraph)
      throw new Error(`no list item that opens with an empty paragraph holds a ${selector}`);
    const range = document.createRange();
    range.setStart(paragraph, 0);
    range.collapse(true);
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  }, selector);
}

/** The priority description's editor, opened on `markdown`, and how to read the Markdown
 *  Dispatch stores for it: the browser editor's own writing, which the editor saves. */
async function openPriorityDescription(
  page: Page,
  markdown: string
): Promise<{ editor: Locator; stored: () => Promise<string> }> {
  const priority = await createPriority({
    description: markdown,
    owner: "alice",
    title: "Sublist under an item's words",
  });
  await page.goto(`/priorities/${priority.id}`);
  const stored = async () =>
    (await listPriorities()).priorities?.find((row) => row.id === priority.id)?.description ?? "";
  return { editor: page.getByRole("textbox", { exact: true, name: "Description" }), stored };
}

// SLOW(>=2s): Opens a real priority description's task list and reads its stored block kinds with the engine.
test("a priority description's stored task boxes do not change its item words or blocks", async ({
  page,
}) => {
  const { editor, stored } = await openPriorityDescription(page, fixture("tasks").markdown);
  await expect(editor).toContainText("unchecked");
  expect(await listItems(editor)).toEqual([
    ["unchecked", null],
    ["checked", null],
  ]);
  expect(storedItems(await stored())).toEqual([
    ["unchecked", null, []],
    ["checked", null, []],
  ]);
});

for (const [label, name, selector, block] of [
  ["code block", "list-item-opening-with-a-code-block-after-words", "pre", "code"],
  ["quote", "list-item-opening-with-a-quote-after-words", "blockquote", "blockquote"],
] as const) {
  // SLOW(>=2s): Opens a real editor, presses Tab, waits for the save, then reloads the page.
  // Tab moves the second item, which opens with the block, into the first item's sublist, so the
  // sublist's first item holds an empty paragraph and then the block. A bare marker interrupts no
  // paragraph: written on the line after `Parent`, it would read back as `Parent *` holding the
  // block, and the sublist would be gone.
  test(`priority description: Tab keeps a ${label} as a sublist's first block under an item's words`, async ({
    page,
  }) => {
    const { editor, stored } = await openPriorityDescription(page, fixture(name).markdown);
    await expect(editor).toContainText("Parent");
    const flat: Item[] = [
      ["Parent", null],
      ["", null],
    ];
    expect(await listItems(editor)).toEqual(flat);
    await placeCaretInEmptyItem(editor, selector);
    await page.keyboard.press("Tab");
    const nested: Item[] = [
      ["Parent", null],
      ["", "Parent"],
    ];
    expect(await listItems(editor)).toEqual(nested);
    await expect(editor.locator(`li li ${selector}`)).toHaveCount(1);
    await editor.blur();
    // The editor saves after an edit, so the stored Markdown may hold an earlier step first;
    // once it has saved, CommonMark reads the sublist under `Parent`, its item holding the block.
    const kept: StoredItem[] = [
      ["Parent", null, ["list"]],
      ["", "Parent", [block]],
    ];
    await expect.poll(async () => storedItems(await stored())).toEqual(kept);
    await page.reload();
    await expect(editor).toContainText("Parent");
    expect(await listItems(editor)).toEqual(nested);
    await expect(editor.locator(`li li ${selector}`)).toHaveCount(1);
    expect(storedItems(await stored())).toEqual(kept);
  });
}
