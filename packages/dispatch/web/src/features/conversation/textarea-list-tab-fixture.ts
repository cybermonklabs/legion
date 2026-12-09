import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmAutolinkLiteralFromMarkdown } from "mdast-util-gfm-autolink-literal";
import { gfmStrikethroughFromMarkdown } from "mdast-util-gfm-strikethrough";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmAutolinkLiteral } from "micromark-extension-gfm-autolink-literal";
import { gfmStrikethrough } from "micromark-extension-gfm-strikethrough";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import { gfmItems, type MarkdownNode } from "../../__tests__/markdown-list-items";
import { listTabEdit } from "./textarea-list-tab";

/** The helpers the tests of the list keys and list typing share: `textarea-list-tab.test.ts`,
 *  `textarea-list-tab-selection.test.ts`, `textarea-list-newline.test.ts` and
 *  `textarea-list-typing.test.ts`. */

/** `text` with a list key's `edit` made to it: its `replacement` in place of `start`..`end`. */
export function applyEdit(
  text: string,
  edit: { readonly start: number; readonly end: number; readonly replacement: string }
): string {
  return text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
}

/** Puts in `document.execCommand`, which happy-dom lacks, a stand-in that does to `field` what the
 *  browser's insertText and delete do. An insertText fires its own `beforeinput` on the field
 *  first, and a listener that cancels it stops the command. Otherwise the text, none for delete,
 *  takes the selection's place, and the caret goes after it. Returns the commands it ran and the
 *  step that takes it out. */
export function standInExecCommand(field: HTMLTextAreaElement) {
  const commands: (readonly [string, string | undefined])[] = [];
  const original = document.execCommand;
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (command: string, _showUi?: boolean, value?: string) => {
      commands.push([command, value]);
      if (command === "insertText") {
        const input = new InputEvent("beforeinput", {
          cancelable: true,
          data: value,
          inputType: "insertText",
        });
        if (!field.dispatchEvent(input)) return false;
      }
      field.setRangeText(value ?? "", field.selectionStart, field.selectionEnd, "end");
      return true;
    },
  });
  const restore = () => {
    Object.defineProperty(document, "execCommand", { configurable: true, value: original });
  };
  return { commands, restore };
}

/** How many list items GFM puts around the item whose own first line reads `text`, the item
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

/** A run of an item's words as GFM reads them: its text, and its marks sorted and joined by `+`
 *  (`delete`, `emphasis`, `inlineCode`, `link <address>`, `strong`), or "" for none. A picture
 *  is a run of its alternative text marked `image <address>`, and an inline HTML tag a run of
 *  its source marked `html`. */
export type Run = readonly [text: string, marks: string];

/** A node of GFM's tree as far as `itemRuns` reads it: a link's or a picture's address, a
 *  picture's alternative text and a task's box too. */
interface InlineNode extends MarkdownNode {
  readonly url?: string;
  readonly alt?: string | null;
  readonly checked?: boolean | null;
  readonly children?: readonly InlineNode[];
}

/** Each list item GFM reads in `markdown`, bare web addresses included, in document order: its
 *  box (checked, unchecked, or null where it is no task) and the runs of its first paragraph's
 *  words. */
export function itemRuns(markdown: string): readonly (readonly [boolean | null, readonly Run[]])[] {
  const items: (readonly [boolean | null, readonly Run[]])[] = [];
  const addRuns = (nodes: readonly InlineNode[], marks: readonly string[], runs: Run[]) => {
    const run = (text: string, mark?: string) =>
      runs.push([text, (mark === undefined ? [...marks] : [...marks, mark]).sort().join("+")]);
    for (const node of nodes) {
      if (node.type === "text") run(node.value ?? "");
      else if (node.type === "inlineCode") run(node.value ?? "", "inlineCode");
      else if (node.type === "html") run(node.value ?? "", "html");
      else if (node.type === "image") run(node.alt ?? "", `image ${node.url}`);
      else {
        const mark = node.type === "link" ? `link ${node.url}` : node.type;
        addRuns(node.children ?? [], [...marks, mark], runs);
      }
    }
  };
  const walk = (node: InlineNode) => {
    if (node.type === "listItem") {
      const runs: Run[] = [];
      const first = node.children?.[0];
      if (first?.type === "paragraph") addRuns(first.children ?? [], [], runs);
      items.push([node.checked ?? null, runs]);
    }
    for (const child of node.children ?? []) walk(child);
  };
  walk(
    fromMarkdown(markdown, {
      extensions: [gfmStrikethrough(), gfmTaskListItem(), gfmAutolinkLiteral()],
      mdastExtensions: [
        gfmStrikethroughFromMarkdown(),
        gfmTaskListItemFromMarkdown(),
        gfmAutolinkLiteralFromMarkdown(),
      ],
    })
  );
  return items;
}
