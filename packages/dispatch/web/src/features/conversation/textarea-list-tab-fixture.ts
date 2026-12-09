import { gfmItems } from "../../__tests__/markdown-list-items";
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
  return gfmItems(markdown).find(([words]) => words === text)?.[2] ?? 0;
}

/** `text` after Tab, or Shift+Tab where `outdent`, with the caret at `caret`, or undefined where
 *  the key is the browser's own. */
export function applyListKey(text: string, caret: number, outdent: boolean): string | undefined {
  const edit = listTabEdit(text, caret, outdent);
  if (edit === undefined) return undefined;
  return applyEdit(text, edit);
}
