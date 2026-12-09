import { fromMarkdown } from "mdast-util-from-markdown";

/**
 * How a test reads the list items CommonMark finds in Markdown, from the tree
 * `mdast-util-from-markdown` builds: `e2e/rich-list-tab.e2e.ts` reads a stored description with
 * it, `e2e/textarea-list-tab.e2e.ts` and the tests of `features/conversation/textarea-list-tab.ts`
 * a writing box's text, and `features/conversation/list-item-writers.test.ts` the textarea's text
 * and the Markdown the Proof engine writes, so each names an item by the same words.
 */

/** A node of the tree `fromMarkdown` builds, as far as a list reader looks into it. */
export interface MarkdownNode {
  readonly type: string;
  readonly value?: string;
  readonly children?: readonly MarkdownNode[];
}

/** A list item's own words: those of its first paragraph, or "" when it opens with none. */
export function itemWords(item: MarkdownNode): string {
  const first = item.children?.[0];
  if (first?.type !== "paragraph") return "";
  return (first.children ?? []).map((child) => child.value ?? "").join("");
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
