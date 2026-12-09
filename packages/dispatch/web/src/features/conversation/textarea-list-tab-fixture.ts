import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import { itemWords, type MarkdownNode } from "../../__tests__/markdown-list-items";
import { listTabEdit } from "./textarea-list-tab";

/** The helpers the tests of the list keys share: `textarea-list-tab.test.ts`,
 *  `textarea-list-tab-selection.test.ts` and `textarea-list-newline.test.ts`. */

/** `text` with a list key's `edit` made to it: its `replacement` in place of `start`..`end`. */
export function applyEdit(
  text: string,
  edit: { readonly start: number; readonly end: number; readonly replacement: string }
): string {
  return text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
}

/** A node of the tree GFM reads, with a list item's box: checked, unchecked, or null for none. */
interface TaskNode extends MarkdownNode {
  readonly checked?: boolean | null;
  readonly children?: readonly TaskNode[];
}

/** A list item GFM reads: its own words, its parent item's words or null for an item in no other
 *  item, how many items hold it with itself counted, and its box: checked, unchecked, or null
 *  where it is no task. In document order, an item's depth also says which item holds it. */
export type GfmItem = readonly [
  words: string,
  parent: string | null,
  depth: number,
  checked: boolean | null,
];

/** The list items GFM reads in `markdown`, in document order. A task's box is no words of its
 *  item. */
export function gfmItems(markdown: string): readonly GfmItem[] {
  const items: GfmItem[] = [];
  const walk = (node: TaskNode, parent: string | null, depth: number) => {
    const words = node.type === "listItem" ? itemWords(node) : undefined;
    const inner = words === undefined ? depth : depth + 1;
    if (words !== undefined) items.push([words, parent, inner, node.checked ?? null]);
    for (const child of node.children ?? []) walk(child, words ?? parent, inner);
  };
  walk(
    fromMarkdown(markdown, {
      extensions: [gfmTaskListItem()],
      mdastExtensions: [gfmTaskListItemFromMarkdown()],
    }),
    null,
    0
  );
  return items;
}

/** How many list items CommonMark puts around the item whose own first line reads `text`, the item
 *  itself counted; 0 when no list item reads it, as when its line is another item's paragraph. */
export function itemDepth(markdown: string, text: string): number {
  return gfmItems(markdown).find(([words]) => words === text)?.[2] ?? 0;
}

/** `text` after Tab, or Shift+Tab where `outdent`, with the caret at `caret`, or undefined where
 *  the key is the browser's own. */
export function applyListKey(text: string, caret: number, outdent: boolean): string | undefined {
  const edit = listTabEdit(text, caret, outdent);
  if (edit === undefined) return undefined;
  return applyEdit(text, edit);
}
