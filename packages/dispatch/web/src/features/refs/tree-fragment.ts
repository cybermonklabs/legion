import type { DisplayTree } from "@legion/contracts";
import { cutText } from "@legion/contracts/text-cut";

export function sameDisplayTree(a: DisplayTree | undefined, b: DisplayTree | undefined): boolean {
  if (a === b) return true;
  const pending: [unknown, unknown][] = [[a, b]];
  for (let pair = pending.pop(); pair !== undefined; pair = pending.pop()) {
    const [left, right] = pair;
    if (left === right) continue;
    if (
      typeof left !== "object" ||
      typeof right !== "object" ||
      left === null ||
      right === null ||
      Array.isArray(left) !== Array.isArray(right)
    ) {
      return false;
    }
    const keys = Object.keys(left);
    if (keys.length !== Object.keys(right).length) return false;
    for (const key of keys) {
      if (!Object.hasOwn(right, key)) return false;
      const child = Reflect.get(left, key);
      const other = Reflect.get(right, key);
      if (child !== other) pending.push([child, other]);
    }
  }
  return true;
}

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

function linkOf(node: DisplayTree): string | undefined {
  const marks: unknown = node.marks;
  const link: unknown = Array.isArray(marks)
    ? marks.find((mark: { readonly type?: unknown }) => mark.type === "link")
    : undefined;
  const href = (link as { readonly attrs?: { readonly href?: unknown } } | undefined)?.attrs?.href;
  return typeof href === "string" ? href : undefined;
}

const ADDRESS_ROOM = 500;

function blankLinksOf(
  node: DisplayTree,
  found = new Map<DisplayTree, string>()
): ReadonlyMap<DisplayTree, string> {
  let link: string | undefined;
  let blanks: DisplayTree[] = [];
  let worded = false;
  const endLink = (): void => {
    if (link === undefined || worded) return;
    for (const [at, run] of blanks.entries()) {
      found.set(run, at === 0 ? link.slice(0, ADDRESS_ROOM) : "");
    }
  };
  for (const child of childrenOf(node) ?? []) {
    const text = textOf(child);
    if (text === undefined) {
      blankLinksOf(child, found);
      continue;
    }
    const href = linkOf(child);
    if (href !== link) {
      endLink();
      link = href;
      blanks = [];
      worded = false;
    }
    if (text.trim() === "") blanks.push(child);
    else worded = true;
  }
  endLink();
  return found;
}

export function linkedWordsOf(node: DisplayTree): string {
  const addresses = blankLinksOf(node);
  return joinedRuns(node, (current) => addresses.get(current) ?? textOf(current));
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
  readonly splitWord?: boolean;
}

interface NodeBudget {
  left: number;
  readonly wholeWords?: boolean;
}

function textLength(node: DisplayTree, limit: number, nodes: NodeBudget): number {
  if (nodes.left-- <= 0) return limit;
  const text = textOf(node);
  if (text !== undefined) {
    return text.length;
  }
  let length = 0;
  for (const child of childrenOf(node) ?? []) {
    length += textLength(child, limit - length, nodes);
    if (length >= limit) {
      return length;
    }
  }
  return length;
}

export function textHead(text: string, max: number, wholeWords = false): string {
  if (text.length <= max) {
    return text;
  }
  const space = /\s\S*$/u.exec(text.slice(0, max + 1))?.index ?? -1;
  if (wholeWords) return space < 0 ? "" : text.slice(0, space).trimEnd();
  return cutText(text, space >= max / 2 ? space : max).trimEnd();
}

function trimLastWord(kept: DisplayTree[]): void {
  for (let at = kept.length - 1; at >= 0; at -= 1) {
    const node = kept[at];
    if (node === undefined) break;
    const text = textOf(node);
    if (text === undefined) break;
    const word = /\S+$/u.exec(text);
    if (word === null) break;
    if (word.index > 0) {
      kept[at] = { ...node, text: text.slice(0, word.index) };
      break;
    }
    kept.pop();
  }
}

function cutNode(node: DisplayTree, left: number, nodes: NodeBudget): CutNode {
  if (nodes.left-- <= 0) {
    return { left: 0, splitWord: nodes.wholeWords === true && /^\S/u.test(textOf(node) ?? "") };
  }
  const text = textOf(node);
  if (text !== undefined) {
    if (text.length <= left) {
      return { left: left - text.length, node };
    }
    const kept = textHead(text, left, nodes.wholeWords);
    return {
      left: 0,
      node: kept === "" ? undefined : { ...node, text: kept },
      splitWord: nodes.wholeWords === true && kept === "" && /^\S/u.test(text),
    };
  }
  const children = childrenOf(node);
  if (children === undefined) {
    return { left, node };
  }
  const kept: DisplayTree[] = [];
  let remaining = left;
  for (let index = 0; index < children.length; index += 1) {
    const child = children[index];
    if (child === undefined) continue;
    const cut = cutNode(child, remaining, nodes);
    remaining = cut.left;
    if (cut.node !== undefined) {
      kept.push(cut.node);
    }
    if (remaining <= 0) {
      const next = children[index + 1];
      const exactSplit =
        cut.node === child &&
        textOf(child) !== undefined &&
        next !== undefined &&
        /^\S/u.test(textOf(next) ?? "");
      if (nodes.wholeWords && (cut.splitWord || exactSplit)) trimLastWord(kept);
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

export function treeHead(
  tree: DisplayTree,
  max: number,
  { maxNodes = Infinity, wholeWords = false }: { maxNodes?: number; wholeWords?: boolean } = {}
): DisplayTree {
  if (textLength(tree, max + 1, { left: maxNodes }) <= max) {
    return tree;
  }
  const { node } = cutNode(tree, max, { left: maxNodes, wholeWords });
  if (node === undefined) {
    return tree;
  }
  return closedWithEllipsis(node) ?? node;
}
