/**
 * How a test reads the list items CommonMark finds in Markdown, from the tree
 * `mdast-util-from-markdown` builds, so that every test that reads them names an item by the
 * same words.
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
