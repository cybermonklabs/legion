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

/** How many list items CommonMark puts around the item whose own first line reads `text`, the item
 *  itself counted; 0 when no list item reads it, as when its line is another item's paragraph. */
export function itemDepth(markdown: string, text: string): number {
  let found = 0;
  const walk = (node: MarkdownNode, depth: number) => {
    const inner = node.type === "listItem" ? depth + 1 : depth;
    if (node.type === "listItem" && found === 0 && itemWords(node) === text) found = inner;
    for (const child of node.children ?? []) walk(child, inner);
  };
  walk(
    fromMarkdown(markdown, {
      extensions: [gfmTaskListItem()],
      mdastExtensions: [gfmTaskListItemFromMarkdown()],
    }),
    0
  );
  return found;
}

/** `text` after Tab, or Shift+Tab where `outdent`, with the caret at `caret`, or undefined where
 *  the key is the browser's own. */
export function applyListKey(text: string, caret: number, outdent: boolean): string | undefined {
  const edit = listTabEdit(text, caret, outdent);
  if (edit === undefined) return undefined;
  return applyEdit(text, edit);
}
