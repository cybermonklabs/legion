import type { Locator, Page } from "@playwright/test";
import { fromMarkdown } from "mdast-util-from-markdown";

import { itemWords, type MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import { createIssue, createProject } from "./api";
import { documentEditor, openSpec } from "./editor";

/**
 * The list items of a Proof editor and the selection in them, as the list key rows of
 * `list-tab.e2e.ts` and `rich-list-tab.e2e.ts` read them, the items CommonMark reads in stored or
 * typed Markdown, and the document those rows open.
 */

/** A list item's own words, its parent item's words, and its number in an ordered list. */
export type Item = [text: string, parent: string | null, number?: number];

export function listItems(editor: Locator): Promise<Item[]> {
  return editor.locator("li").evaluateAll((items) => {
    const words = (item: Element) => item.querySelector(":scope > p")?.textContent ?? "";
    return items.map((item): Item => {
      const list = item.parentElement;
      const parent = list?.closest("li");
      const row: Item = [words(item), parent ? words(parent) : null];
      if (list instanceof HTMLOListElement) {
        row.push(list.start + Array.from(list.children).indexOf(item));
      }
      return row;
    });
  });
}

/** The list items CommonMark reads in `markdown`, as `listItems` reads an editor's: each item's
 *  own words, those of its first paragraph, and its parent item's. It reads no item numbers. */
export function markdownItems(markdown: string): Item[] {
  const items: Item[] = [];
  const walk = (node: MarkdownNode, parent: string | null) => {
    for (const child of node.children ?? []) {
      if (child.type !== "listItem") walk(child, parent);
      else {
        items.push([itemWords(child), parent]);
        walk(child, itemWords(child));
      }
    }
  };
  walk(fromMarkdown(markdown), null);
  return items;
}

export function selectionInEditor(editor: Locator) {
  return editor.evaluate(() => {
    const selection = window.getSelection();
    if (!selection) throw new Error("No browser selection");
    const point = (node: Node | null, offset: number) => {
      const paragraph = (node instanceof Element ? node : node?.parentElement)?.closest("p");
      if (!paragraph || !node) return null;
      const prefix = document.createRange();
      prefix.selectNodeContents(paragraph);
      prefix.setEnd(node, offset);
      return [paragraph.textContent, prefix.toString().length];
    };
    return {
      anchor: point(selection.anchorNode, selection.anchorOffset),
      focus: point(selection.focusNode, selection.focusOffset),
    };
  });
}

export async function openListSpec(page: Page, spec: string, text: string): Promise<Locator> {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", spec, title: "Editor indentation" });
  await openSpec(page, key, text);
  return documentEditor(page);
}
