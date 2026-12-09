import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

/**
 * How a test reads the list items CommonMark finds in Markdown, from the tree
 * `mdast-util-from-markdown` builds, and with `gfmItems` GitHub's task items too:
 * `e2e/rich-list-tab.e2e.ts` reads a stored description with it, `e2e/textarea-list-tab.e2e.ts`
 * a writing box's text and the Markdown a document stores, the tests of
 * `features/conversation/textarea-list-tab.ts` a writing box's text, and
 * `features/conversation/list-item-writers.test.ts` the textarea's text and the Markdown the Proof
 * engine writes, so each names an item by the same words. `paragraphWords`, `blockWords` and
 * `firstItem` read the words and blocks of a tree each test parses with its own options.
 */

/** A node of the tree `fromMarkdown` builds, as far as a list reader looks into it. */
export interface MarkdownNode {
  readonly type: string;
  readonly value?: string;
  readonly children?: readonly MarkdownNode[];
}

/** A paragraph's words: the value of each node right in it, joined. */
export function paragraphWords(paragraph: MarkdownNode): string {
  return (paragraph.children ?? []).map((child) => child.value ?? "").join("");
}

/** A list item's own words: those of its first paragraph, or "" when it opens with none. */
export function itemWords(item: MarkdownNode): string {
  const first = item.children?.[0];
  return first?.type === "paragraph" ? paragraphWords(first) : "";
}

/** The blocks right in `node`, in order, none where it is undefined: each paragraph as its words,
 *  and each other block as its type. */
export function blockWords(node: MarkdownNode | undefined): string[] {
  return (node?.children ?? []).map((block) =>
    block.type === "paragraph" ? paragraphWords(block) : block.type
  );
}

/** The first list item in document order in the tree of `node`, `node` itself included, that
 *  `matches`, any item where none is given, or undefined where none does. */
export function firstItem(
  node: MarkdownNode,
  matches: (item: MarkdownNode) => boolean = () => true
): MarkdownNode | undefined {
  if (node.type === "listItem" && matches(node)) return node;
  for (const child of node.children ?? []) {
    const found = firstItem(child, matches);
    if (found !== undefined) return found;
  }
  return undefined;
}

/** List items in document order, each with its own words and its parent item's words, or null
 *  for an item in no other item. */
export type MarkdownItems = readonly (readonly [words: string, parent: string | null])[];

/** The list items CommonMark reads in `markdown`, in document order: each item's own words and
 *  its parent item's, or null for an item in no other item. It reads no item numbers. */
export function markdownItems(markdown: string): MarkdownItems {
  const items: (readonly [string, string | null])[] = [];
  const walk = (node: MarkdownNode, parent: string | null) => {
    const words = node.type === "listItem" ? itemWords(node) : undefined;
    if (words !== undefined) items.push([words, parent]);
    for (const child of node.children ?? []) walk(child, words ?? parent);
  };
  walk(fromMarkdown(markdown), null);
  return items;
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
