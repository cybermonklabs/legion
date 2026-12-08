/** @stack real
 * Dispatch stores the Markdown of an item with words whose sublist's first item opens with a code
 * block or a quote, which Tab makes, and serves that Markdown again when the editor reopens. */
import type { Page } from "@playwright/test";
import { fromMarkdown } from "mdast-util-from-markdown";

import { itemWords, type MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import { createIssue, createPriority, createProject, getArtifactText, listPriorities } from "./api";
import { documentEditor, openSpec } from "./editor";
import { type Item, listItems } from "./list-items";
import { expect, type Locator, test } from "./test";

/** A list item as CommonMark reads it in stored Markdown: its own words, its parent item's words,
 *  and the kinds of the blocks it holds after them. */
type StoredItem = [words: string, parent: string | null, blocks: string[]];

/** The list items CommonMark reads in `markdown`, in document order. An item that opens with a
 *  block holds no paragraph before it, so its words are "". */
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
  walk(fromMarkdown(markdown), null);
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

/** The editor of `surface`, opened on `markdown`, and how to read the Markdown Dispatch stores
 *  for it. A document's stored Markdown is the Go renderer's writing of the live document; a
 *  priority description's is the browser editor's own writing, which the editor saves. */
async function openEditor(
  page: Page,
  surface: "document" | "priority description",
  markdown: string
): Promise<{ editor: Locator; stored: () => Promise<string> }> {
  if (surface === "priority description") {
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
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: markdown,
    title: "Sublist under an item's words",
  });
  await openSpec(page, issue.key, "Parent");
  const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  return { editor: documentEditor(page), stored };
}

for (const surface of ["document", "priority description"] as const) {
  for (const [label, markdown, selector, block] of [
    ["code block", "- Parent\n- ```\n  code text\n  ```\n", "pre", "code"],
    ["quote", "- Parent\n- > Quoted text\n", "blockquote", "blockquote"],
  ] as const) {
    // SLOW(>=2s): Opens a real editor, presses Tab, waits for the save, then reloads the page.
    // Tab moves the second item, which opens with the block, into the first item's sublist, so the
    // sublist's first item holds an empty paragraph and then the block. A bare marker interrupts no
    // paragraph: written on the line after `Parent`, it would read back as `Parent *` holding the
    // block, and the sublist would be gone.
    test(`${surface}: Tab keeps a ${label} as a sublist's first block under an item's words`, async ({
      page,
    }) => {
      const { editor, stored } = await openEditor(page, surface, markdown);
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
}
