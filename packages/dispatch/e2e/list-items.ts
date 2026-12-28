import type { Locator, Page } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { documentEditor, openSpec } from "./editor";

export type Item = [text: string, parent: string | null, number?: number];

export function listItems(editor: Locator): Promise<Item[]> {
  return editor.evaluateAll((roots) => {
    const owned = new Set<Element>();
    for (const root of roots) {
      for (const item of root.querySelectorAll("li")) {
        const box = item.closest("[contenteditable]");
        const chrome =
          box !== null &&
          box !== root &&
          root.contains(box) &&
          box.getAttribute("contenteditable") === "false";
        if (!chrome) owned.add(item);
      }
    }
    const words = (item: Element) => item.querySelector(":scope > p")?.textContent ?? "";
    return Array.from(owned)
      .sort((a, b) => (a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1))
      .map((item): Item => {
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
