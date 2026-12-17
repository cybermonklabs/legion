import { maxBlockNesting } from "@legion/proof-editor/block-nesting";
import { type Block, type Item, type List, lineEndAt } from "./textarea-list-reading";

/** Walks of a parsed Markdown tree that read no source: the item a line starts, where it stands
 *  among its containers and how many quotes hold it, and the block of an item that holds a line. */

/** Where `node`, a block of `text`, ends: at the end of the last line that holds any of it, as
 *  the plan reads a block's lines from the lines it holds. micromark can end a block past that
 *  line: an unclosed fence or HTML block that a later item's marker ends at the start of that
 *  marker's line, and the item that holds it inside that marker (`- c` after an item whose fence
 *  is unclosed). So an item and a list end where their last block ends, an item that holds none
 *  at its own end, and any other block that micromark ends right at the start of a line ends at
 *  the end of the line before. A block's own last line of only spaces or tabs, as code that runs
 *  to its item's end holds, stays the block's. Undefined where the block has no place in the
 *  source. */
export function blockEnd(text: string, node: Block): number | undefined {
  if (node.type === "list" || node.type === "listItem") {
    const last = node.children.at(-1);
    if (last !== undefined) return blockEnd(text, last);
  }
  const start = node.position?.start.offset;
  const end = node.position?.end.offset;
  if (start === undefined || end === undefined) return undefined;
  return end > start && text[end - 1] === "\n" ? lineEndAt(text, end - 1) : end;
}

export interface Located {
  readonly item: Item;
  readonly previous: Item | undefined;
  readonly parent: Item | undefined;
  readonly list: List;
  /** The block right before `list` in the blocks that hold it, and the blocks after it there. */
  readonly before: Block | undefined;
  readonly after: readonly Block[];
  readonly quotes: number;
  readonly depth: number;
  /** How many of the quotes around `item` its line goes on with from earlier lines rather than
   *  opens: those that a blank line before the line keeps (`quotedBlankLine`). */
  readonly lineQuotes: number;
}

/** Where `itemContexts` stands: the item whose blocks it walks, undefined in a quote or a
 *  definition, the quotes and footnote definitions that hold those blocks, their depth, and, past a
 *  quote that opens on the line a lookup asks for with no item since, the quotes outside it
 *  (`Located.lineQuotes`). */
interface Walk extends Pick<Located, "depth" | "parent" | "quotes"> {
  /** How many footnote definitions hold the node. */
  readonly definitions: number;
  readonly lineQuotes: number | undefined;
}

const OUTSIDE: Walk = {
  definitions: 0,
  depth: 0,
  lineQuotes: undefined,
  parent: undefined,
  quotes: 0,
};

type ItemContext = Omit<Walk, "lineQuotes"> &
  (
    | {
        readonly kind: "item";
        readonly node: Item;
        readonly list: List;
        readonly previous: Item | undefined;
        readonly nodes: readonly Block[];
        readonly lineQuotes: number | undefined;
      }
    | { readonly kind: "quote"; readonly node: Extract<Block, { type: "blockquote" }> }
  );

/** A block that holds blocks: a quote, a footnote's definition, a list, whose blocks are its items,
 *  or a list item. */
export type Holder = Extract<
  Block,
  { type: "blockquote" | "footnoteDefinition" | "list" | "listItem" }
>;

/** Whether `node` holds blocks (`Holder`): every walk of the blocks goes into such a node, and one
 *  that leaves a kind of them out says why. */
export function holdsBlocks(node: Block): node is Holder {
  return (
    node.type === "blockquote" ||
    node.type === "footnoteDefinition" ||
    node.type === "list" ||
    node.type === "listItem"
  );
}

function holdsOffset(node: Block, offset: number): boolean {
  const start = node.position?.start.offset;
  const end = node.position?.end.offset;
  return start !== undefined && end !== undefined && start <= offset && offset < end;
}

/** Where the first of `nodes`, blocks side by side in document order, that ends on `line` or
 *  later stands: only it and those after it that start on `line` or earlier can hold that line, so
 *  a lookup of one line among many blocks visits those alone. */
export function firstEndingOn(nodes: readonly Pick<Block, "position">[], line: number): number {
  let low = 0;
  let high = nodes.length;
  while (low < high) {
    const mid = (low + high) >>> 1;
    if ((nodes[mid].position?.end.line ?? Number.NEGATIVE_INFINITY) < line) low = mid + 1;
    else high = mid;
  }
  return low;
}

/** Whether `node`, met in a lookup of `line` from `firstEndingOn` on, holds that line (`on`),
 *  starts past it, as every later block then does (`past`), or neither (`off`); every block is
 *  `on` for a walk of no one line. */
function besideLine(
  node: Pick<Block, "position">,
  line: number | undefined
): "past" | "on" | "off" {
  if (line === undefined) return "on";
  const span = node.position;
  if (span !== undefined && span.start.line > line) return "past";
  return span !== undefined && span.end.line >= line ? "on" : "off";
}

/** Whether `at` stands in a paragraph among `nodes`, through each block that holds blocks. */
export function inParagraph(nodes: readonly Block[], at: number): boolean {
  return nodes.some((node) =>
    holdsBlocks(node)
      ? inParagraph(node.children, at)
      : node.type === "paragraph" && holdsOffset(node, at)
  );
}

/** Quotes need contexts even where they hold no list item: a marker the raw reader treats as
 *  words can still stand inside them. A footnote's definition holds its blocks as a quote does,
 *  with no `>` of its own, so it counts no quote. A line lookup stops at its first item without
 *  building a tree map, and visits only the blocks whose lines include that line: an item that
 *  starts on it stands inside those alone. */
function* itemContexts(
  nodes: readonly Block[],
  query: { readonly line?: number; readonly offset?: number },
  walk: Walk = OUTSIDE
): Generator<ItemContext> {
  const { definitions, depth, lineQuotes, parent, quotes } = walk;
  const { line } = query;
  for (let at = line === undefined ? 0 : firstEndingOn(nodes, line); at < nodes.length; at++) {
    const node = nodes[at];
    const beside = besideLine(node, line);
    if (beside === "past") break;
    if (beside === "off") continue;
    if (query.offset !== undefined && !holdsOffset(node, query.offset)) continue;
    if (node.type === "list") {
      const items = node.children;
      for (
        let index = line === undefined ? 0 : firstEndingOn(items, line);
        index < items.length;
        index++
      ) {
        const item = items[index];
        const itemBeside = besideLine(item, line);
        if (itemBeside === "past") break;
        if (itemBeside === "off") continue;
        if (query.offset !== undefined && !holdsOffset(item, query.offset)) continue;
        yield {
          definitions,
          depth: depth + 2,
          kind: "item",
          lineQuotes,
          list: node,
          node: item,
          nodes,
          parent,
          previous: node.children[index - 1],
          quotes,
        };
        yield* itemContexts(item.children, query, {
          definitions,
          depth: depth + 2,
          lineQuotes: undefined,
          parent: item,
          quotes,
        });
        if (query.offset !== undefined) break;
      }
    } else if (node.type === "blockquote") {
      const opensHere = query.line !== undefined && node.position?.start.line === query.line;
      const outside = lineQuotes ?? (opensHere ? quotes : undefined);
      yield {
        definitions,
        depth: depth + 1,
        kind: "quote",
        node,
        parent: undefined,
        quotes: quotes + 1,
      };
      yield* itemContexts(node.children, query, {
        definitions,
        depth: depth + 1,
        lineQuotes: outside,
        parent: undefined,
        quotes: quotes + 1,
      });
    } else if (holdsBlocks(node)) {
      yield* itemContexts(node.children, query, {
        definitions: node.type === "footnoteDefinition" ? definitions + 1 : definitions,
        depth: depth + 1,
        lineQuotes,
        parent: undefined,
        quotes,
      });
    }
    if (query.offset !== undefined) break;
  }
}

/** Uses CommonMark's containers, so code, thematic breaks and separate lists are not siblings. */
export function locate(nodes: readonly Block[], line: number): Located | undefined {
  for (const context of itemContexts(nodes, { line })) {
    if (context.kind !== "item" || context.node.position?.start.line !== line) continue;
    const {
      depth,
      lineQuotes,
      list,
      nodes: siblings,
      node: item,
      parent,
      previous,
      quotes,
    } = context;
    return {
      after: siblings.slice(siblings.indexOf(list) + 1),
      before: siblings[siblings.indexOf(list) - 1],
      depth,
      item,
      lineQuotes: lineQuotes ?? quotes,
      list,
      parent,
      previous,
      quotes,
    };
  }
  return undefined;
}

/** How many quotes and how many footnote definitions hold `offset` in the text whose blocks are
 *  `blocks`, as `locate` counts them (`itemContexts`): those around the innermost item or quote
 *  that holds it, that quote counted too, or none where no item or quote holds it. */
export function holdersAt(
  blocks: readonly Block[],
  offset: number
): { readonly quotes: number; readonly definitions: number } {
  let holders = { definitions: 0, quotes: 0 };
  for (const { definitions, quotes } of itemContexts(blocks, { offset })) {
    holders = { definitions, quotes };
  }
  return holders;
}

/** How many quotes hold each item and each quote of `blocks`, by where it starts, as `locate`
 *  counts them (`itemContexts`): a quote counts itself. */
export function quoteCounts(blocks: readonly Block[]): ReadonlyMap<number, number> {
  const counts = new Map<number, number>();
  for (const context of itemContexts(blocks, {})) {
    const at = context.node.position?.start.offset;
    if (at !== undefined) counts.set(at, context.quotes);
  }
  return counts;
}

/** The item that contains each item of `blocks`, by where their markers start, or undefined for an
 *  item in no other item: the nearest item around it, through any quote between them. A quote
 *  inside an item ends `Located`'s `parent`, but not this containment. */
export function containingItems(blocks: readonly Block[]): ReadonlyMap<number, number | undefined> {
  const containers = new Map<number, number | undefined>();
  const open: { readonly at: number; readonly depth: number }[] = [];
  for (const context of itemContexts(blocks, {})) {
    while (open.length > 0 && open[open.length - 1].depth >= context.depth) open.pop();
    const at = context.node.position?.start.offset;
    if (context.kind !== "item" || at === undefined) continue;
    containers.set(at, open.at(-1)?.at);
    open.push({ at, depth: context.depth });
  }
  return containers;
}

/** Where the paragraph `item` ends with ends; undefined where the item ends with another block,
 *  or with a paragraph that holds no more than a probe. */
export function endingParagraph(item: Item): number | undefined {
  const last = item.children.at(-1);
  const start = last?.type === "paragraph" ? last.position?.start.offset : undefined;
  const end = last?.position?.end.offset;
  if (start === undefined || end === undefined) return undefined;
  return start < end ? end : undefined;
}

/** The list item of `nodes` whose marker stands at `at`. */
export function itemAt(nodes: readonly Block[], at: number): Item | undefined {
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined) continue;
    if (start > at || end < at) continue;
    if (node.type === "listItem" && start === at) return node;
    if (holdsBlocks(node)) {
      const found = itemAt(node.children, at);
      if (found !== undefined) return found;
    }
  }
  return undefined;
}

/** Each list item of `nodes`, in document order, and whether it stands in another item: a quote
 *  or a footnote's definition starts afresh, as `locate` counts an item's parent. */
export function* itemsInItems(
  nodes: readonly Block[],
  inItem = false
): Generator<{ readonly item: Item; readonly nested: boolean }> {
  for (const node of nodes) {
    if (node.type === "list") {
      for (const item of node.children) {
        yield { item, nested: inItem };
        yield* itemsInItems(item.children, true);
      }
    } else if (holdsBlocks(node)) {
      yield* itemsInItems(node.children, false);
    }
  }
}

/** For each line an item starts on, whether the first item there in document order, the one
 *  `locate` finds, stands in another item. */
export function itemLines(nodes: readonly Block[]): Map<number, boolean> {
  const lines = new Map<number, boolean>();
  for (const { item, nested } of itemsInItems(nodes)) {
    const line = item.position?.start.line;
    if (line !== undefined && !lines.has(line)) lines.set(line, nested);
  }
  return lines;
}

/** The first list item of `nodes`, from the outside in, that spans the line `line` and holds right
 *  among its own blocks one that `words` takes, given its index there and the line the item's
 *  marker stands on, and that block: through the quotes, footnote definitions and lists that span
 *  the line, and into an item that holds no such block. Undefined where a block other than a
 *  quote, a footnote's definition, a list or an item spans the line first. `words` takes only a
 *  block whose lines include `line`, so only those are asked. */
export function itemBlockOnLine(
  nodes: readonly Block[],
  line: number,
  words: (block: Block, index: number, markerLine: number) => boolean
): { readonly item: Item; readonly words: Block } | undefined {
  for (let at = firstEndingOn(nodes, line); at < nodes.length; at++) {
    const node = nodes[at];
    const beside = besideLine(node, line);
    if (beside === "past") return undefined;
    // Blocks side by side share no line: only the one that spans `line` can hold it.
    if (beside === "off") continue;
    if (node.type !== "listItem") {
      return holdsBlocks(node) ? itemBlockOnLine(node.children, line, words) : undefined;
    }
    const markerLine = node.position?.start.line ?? line;
    const blocks = node.children;
    for (let index = firstEndingOn(blocks, line); index < blocks.length; index++) {
      const block = blocks[index];
      const blockBeside = besideLine(block, line);
      if (blockBeside === "past") break;
      if (blockBeside === "on" && words(block, index, markerLine))
        return { item: node, words: block };
    }
    return itemBlockOnLine(blocks, line, words);
  }
  return undefined;
}

/** The list item whose words the line `line` stands in after their first line, and the block of
 *  those words that holds it: a line of one of the item's own paragraphs, or the underline of its
 *  setext heading, after that block's first. CommonMark reads such a line as more of those words
 *  also where it looks like a list marker that cannot interrupt a paragraph, an empty item's or
 *  one numbered other than 1, and the Proof editor holds it as those words. Where `opening`, the
 *  first line of the item's first block counts too, where that block is a paragraph that starts
 *  after the item's marker line, which then holds nothing after its marker: those words are the
 *  item's own, which the editor holds as its first paragraph. Undefined where `line` is no such
 *  line. */
export function continuedItem(
  nodes: readonly Block[],
  line: number,
  opening: boolean
): { readonly item: Item; readonly words: Block } | undefined {
  return itemBlockOnLine(
    nodes,
    line,
    (child, index, markerLine) =>
      (child.type === "paragraph" || child.type === "heading") &&
      child.position !== undefined &&
      (child.position.start.line < line ||
        (opening &&
          index === 0 &&
          child.type === "paragraph" &&
          child.position.start.line === line &&
          markerLine < line)) &&
      line <= child.position.end.line
  );
}

/** The marker offsets of the items of `nodes` that stand in another item. */
export function nestedItems(nodes: readonly Block[]): Set<number> {
  const found = new Set<number>();
  for (const { item, nested } of itemsInItems(nodes)) {
    const at = item.position?.start.offset;
    if (nested && at !== undefined) found.add(at);
  }
  return found;
}

/** Whether `node` and every block in it stay within `maxBlockNesting` with `node` `depth` blocks
 *  deep, where a quote, a footnote's definition, a list and a list item each count one, as the
 *  Proof editor's `subtreeFits` counts them. */
export function fits(node: Block, depth: number): boolean {
  if (!holdsBlocks(node)) return true;
  if (depth > maxBlockNesting) return false;
  for (const child of node.children) if (!fits(child, depth + 1)) return false;
  return true;
}
