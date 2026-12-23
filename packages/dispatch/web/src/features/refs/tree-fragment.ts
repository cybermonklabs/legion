import { cutText } from "@legion/contracts/text-cut";

import type { DisplayTree } from "../../api/types";

function textOf(node: DisplayTree): string | undefined {
  return typeof node.text === "string" ? node.text : undefined;
}

function childrenOf(node: DisplayTree): readonly DisplayTree[] | undefined {
  const content = node.content;
  if (!Array.isArray(content)) {
    return undefined;
  }
  return content;
}

function htmlOf(node: DisplayTree): string | undefined {
  if (node.type !== "html") return undefined;
  const attrs = node.attrs as { readonly value?: unknown } | undefined;
  return typeof attrs?.value === "string" ? attrs.value : undefined;
}

function joinedRuns(node: DisplayTree, runOf: (node: DisplayTree) => string | undefined): string {
  let words = "";
  let apart = false;
  const read = (current: DisplayTree): void => {
    const text = runOf(current);
    if (text !== undefined) {
      words += apart && words !== "" ? ` ${text}` : text;
      apart = false;
      return;
    }
    apart = true;
    const children = childrenOf(current);
    if (children !== undefined) {
      for (const child of children) {
        read(child);
      }
      apart = true;
    }
  };
  read(node);
  return words;
}

export function wordsOf(node: DisplayTree): string {
  return joinedRuns(node, textOf);
}

export function bodyWordsOf(node: DisplayTree): string {
  return joinedRuns(node, (current) => textOf(current) ?? htmlOf(current));
}

function holdsWords(node: DisplayTree): boolean {
  const text = textOf(node);
  if (text !== undefined) return text.trim() !== "";
  return childrenOf(node)?.some(holdsWords) ?? false;
}

const CONTAINER_BLOCKS: ReadonlySet<string> = new Set([
  "blockquote",
  "bullet_list",
  "list_item",
  "ordered_list",
]);

export function firstWordedBlock(reading: DisplayTree): DisplayTree | undefined {
  const children = childrenOf(reading);
  if (children === undefined) return undefined;
  const at = children.findIndex(holdsWords);
  const block = children[at];
  if (block === undefined) return undefined;
  const kept = CONTAINER_BLOCKS.has(block.type) ? (firstWordedBlock(block) ?? block) : block;
  if (reading.type === "ordered_list" && at > 0) {
    const attrs = reading.attrs as { readonly order?: unknown } | undefined;
    const order = typeof attrs?.order === "number" ? attrs.order : 1;
    return { ...reading, attrs: { ...attrs, order: order + at }, content: [kept] };
  }
  return { ...reading, content: [kept] };
}

interface CutNode {
  readonly node?: DisplayTree;
  readonly left: number;
}

function textLength(node: DisplayTree, limit: number): number {
  const text = textOf(node);
  if (text !== undefined) {
    return text.length;
  }
  let length = 0;
  for (const child of childrenOf(node) ?? []) {
    length += textLength(child, limit - length);
    if (length >= limit) {
      return length;
    }
  }
  return length;
}

export function textHead(text: string, max: number): string {
  if (text.length <= max) {
    return text;
  }
  const space = /\s\S*$/u.exec(text.slice(0, max + 1))?.index ?? -1;
  return cutText(text, space >= max / 2 ? space : max).trimEnd();
}

function cutNode(node: DisplayTree, left: number): CutNode {
  const text = textOf(node);
  if (text !== undefined) {
    if (text.length <= left) {
      return { left: left - text.length, node };
    }
    const kept = textHead(text, left);
    return { left: 0, node: kept === "" ? undefined : { ...node, text: kept } };
  }
  const children = childrenOf(node);
  if (children === undefined) {
    return { left, node };
  }
  const kept: DisplayTree[] = [];
  let remaining = left;
  for (const child of children) {
    const cut = cutNode(child, remaining);
    remaining = cut.left;
    if (cut.node !== undefined) {
      kept.push(cut.node);
    }
    if (remaining <= 0) {
      break;
    }
  }
  return { left: remaining, node: { ...node, content: kept } };
}

function closedWithEllipsis(node: DisplayTree): DisplayTree | undefined {
  const children = childrenOf(node);
  if (children === undefined) {
    return undefined;
  }
  for (let at = children.length - 1; at >= 0; at -= 1) {
    const child = children[at];
    const text = textOf(child);
    const closed = text === undefined ? closedWithEllipsis(child) : { ...child, text: `${text}…` };
    if (closed !== undefined) {
      const written = [...children];
      written[at] = closed;
      return { ...node, content: written };
    }
  }
  return undefined;
}

export function treeHead(tree: DisplayTree, max: number): DisplayTree {
  if (textLength(tree, max + 1) <= max) {
    return tree;
  }
  const { node } = cutNode(tree, max);
  if (node === undefined) {
    return tree;
  }
  return closedWithEllipsis(node) ?? node;
}
