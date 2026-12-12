import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

/**
 * How a test reads the list items CommonMark finds in Markdown, from the tree
 * `mdast-util-from-markdown` builds, and with `gfmTree` and `gfmItems` GitHub's task items too, so
 * that every test that reads them names an item by the same words. `paragraphWords`, `blockWords`
 * and `firstItem` read the words and blocks of a tree each test parses with its own options, and
 * `codeValues` and `blockValues` the code and HTML that CommonMark reads in Markdown.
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

/** The value of each node in the tree of `node` whose kind `kinds` names, in document order. */
function nodeValues(node: MarkdownNode, kinds: readonly string[]): readonly string[] {
  return kinds.includes(node.type)
    ? [node.value ?? ""]
    : (node.children ?? []).flatMap((child) => nodeValues(child, kinds));
}

/** The code of each code block, fenced or indented, that CommonMark reads in `markdown`, in
 *  document order. */
export function codeValues(markdown: string): readonly string[] {
  return nodeValues(fromMarkdown(markdown), ["code"]);
}

/** The code of each code block and the HTML of each HTML node that CommonMark reads in
 *  `markdown`, in document order. */
export function blockValues(markdown: string): readonly string[] {
  return nodeValues(fromMarkdown(markdown), ["code", "html"]);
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
export interface TaskNode extends MarkdownNode {
  readonly checked?: boolean | null;
  readonly children?: readonly TaskNode[];
}

/** `markdown` as GFM reads it, with its task items: a task's box is none of its item's words. */
export function gfmTree(markdown: string): TaskNode {
  return fromMarkdown(markdown, {
    extensions: [gfmTaskListItem()],
    mdastExtensions: [gfmTaskListItemFromMarkdown()],
  });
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

/** The list items GFM reads in `markdown` (`gfmTree`), in document order. A task's box is no
 *  words of its item. */
export function gfmItems(markdown: string): readonly GfmItem[] {
  const items: GfmItem[] = [];
  const walk = (node: TaskNode, parent: string | null, depth: number) => {
    const words = node.type === "listItem" ? itemWords(node) : undefined;
    const inner = words === undefined ? depth : depth + 1;
    if (words !== undefined) items.push([words, parent, inner, node.checked ?? null]);
    for (const child of node.children ?? []) walk(child, words ?? parent, inner);
  };
  walk(gfmTree(markdown), null, 0);
  return items;
}
