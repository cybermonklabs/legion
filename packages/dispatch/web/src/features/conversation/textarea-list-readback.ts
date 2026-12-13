import { afterOpeners } from "./textarea-list-inline";
import {
  afterTaskBox,
  type Block,
  boxBlocks,
  caretLineItem,
  type Located,
  lineStart,
  markerAt,
  markerLineBox,
  readerBlocks,
  type SourceEdit,
  sourceLine,
} from "./textarea-list-source";

/**
 * The read-back each plan of a list key passes before the key writes it (`readsBack`): Tab and
 * Shift+Tab over a caret (`itemTabEdit` in `textarea-list-move.ts`) or a selection
 * (`selectionTabEdit` in `textarea-list-tab.ts`), and the newline key on an empty item
 * (`emptyItemEdit` in `textarea-list-newline.ts`). A new item whose marker line has no words
 * checks only later blocks originally outside the split item (`keepsLaterBlocks`), whether the
 * split ends the item or just its line. Its inside blocks can move into the new item. A blank line
 * the newline key puts before an empty marker's line checks every block outside the split item
 * (`keepsOtherBlocks`), and one it puts before the line of an empty chain item that holds that
 * marker checks every item too (`keepsChainItems`). Every newline edit is read again with words
 * typed at the caret it leaves (`keepsTypedBlocks`). The guards read the box's text through
 * `boxBlocks`. Where the newline key
 * leaves or writes an empty marker, a reading of the text it writes, Dispatch's readers'
 * (`readerBlocks`) or the box's, must hold that marker as the item the key means
 * (`intendedItem`), where Dispatch's readers read the split item, or the block that holds its
 * marker, in the text before the key (`intendedPlace`).
 */

/** How `blocks`, a reading of the whole of `written`, read the marker, `token` long, that starts at
 *  `at`, where they read it as the item the newline key means: as deep and in as many quotes as
 *  `place` counts, and in the item whose marker starts at `parent`, or in no item where that is
 *  undefined (`emptyMarkerEdit` in `textarea-list-newline.ts`). */
export function intendedItem(
  written: string,
  blocks: readonly Block[],
  at: number,
  token: number,
  place: Pick<Located, "depth" | "quotes">,
  parent: number | undefined
): Located | undefined {
  const read = caretLineItem(written, lineStart(written, at), at + token, blocks);
  return read?.head.at === at &&
    read.found.depth === place.depth &&
    read.found.quotes === place.quotes &&
    read.found.parent?.position?.start.offset === parent
    ? read.found
    : undefined;
}

/** Where Dispatch's readers must read the item the newline key means where it leaves or writes an
 *  empty marker for the item whose marker starts at `split` in `text`, from `blocks`, their
 *  reading of `text` before the key (`emptyMarkerEdit` in `textarea-list-newline.ts`): as deep,
 *  in as many quotes and in the same item (`parent`, where that item's marker starts) as the item
 *  they read at `split`, whichever item the box puts it in, since the box's can be an empty item
 *  of a line of markers that they read as words. Where they read no item at `split`, as in such a
 *  line or in the words that go on under it, the new item is one of a list right in the innermost
 *  item or quote that holds `split`, or at the top level where none does, so that block stays the
 *  one that holds the marker. */
export function intendedPlace(text: string, blocks: readonly Block[], split: number) {
  const raw = caretLineItem(text, lineStart(text, split), split + 1, blocks);
  if (raw?.head.at === split) {
    const { depth, parent, quotes } = raw.found;
    return { depth, parent: parent?.position?.start.offset, quotes };
  }
  const holds = (node: Block) => {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    return start !== undefined && end !== undefined && start <= split && split < end;
  };
  let nodes = blocks;
  let depth = 2;
  let quotes = 0;
  let parent: number | undefined;
  for (;;) {
    const node = nodes.find(holds);
    if (node?.type === "blockquote") {
      depth++;
      quotes++;
      parent = undefined;
      nodes = node.children;
      continue;
    }
    const item = node?.type === "list" ? node.children.find(holds) : undefined;
    if (item === undefined) return { depth, parent, quotes };
    depth += 2;
    parent = item.position?.start.offset;
    nodes = item.children;
  }
}

/** Where a block a key moves stands once the key is made: in the item whose marker stands at
 *  `item` in the text before the key (`into`), an item that stood beside it there; where that
 *  item stands, in the item or quote that holds it or at the top level (`beside`), where that item
 *  held it before the key; or nowhere (`gone`), as an empty item whose marker the newline key
 *  takes off (`emptyItemEdit`), where its line keeps only what stood before that marker: its
 *  quotes and indent, or the marker of the item that held it on that line, as `- - ` becomes
 *  `- `. */
export type Destination =
  | { readonly kind: "into"; readonly item: number }
  | { readonly kind: "beside"; readonly item: number }
  | { readonly kind: "gone" };

/** A block a key's plan moves: the one that starts at `at` in the text before the key, an item at
 *  its marker, and where it then stands (`to`). A list is no block of its own here: its items
 *  are, and it holds no words. */
export interface MovedBlock {
  readonly at: number;
  readonly to: Destination;
}

/** A block as the read-back reads it (`outline`). `at` is where it starts in its text: an item at
 *  its marker, a quote at its first `>`, any other block where CommonMark starts it, which can be
 *  in its line's indent; `end` is where it ends there. `holds` is whether it is an item or a quote,
 *  the blocks that hold others. `reading` is what it reads as wherever it stands: an item's kind,
 *  numbered or not, a quote's, and any other block's kind and words. `holder` is the item or quote
 *  it stands right in, undefined at the top level. `wordsAt` is a paragraph's first content
 *  position, past a task box and opening mark delimiters; undefined for any other block. */
interface ReadBlock {
  readonly at: number;
  readonly end: number;
  readonly holds: boolean;
  readonly reading: string;
  readonly holder: ReadBlock | undefined;
  readonly wordsAt: number | undefined;
}

/** What `node`, a block that holds no other and starts at `start` in `text`, reads as wherever it
 *  stands: its kind and its words, with a line break inside the words read as the space the Proof
 *  editor holds there, so a line that a key puts on the line before it, as `itemOpening` puts an
 *  item's words on its marker line, keeps its words. An HTML block's value opens with its first
 *  line's indent past the content column of the item that holds it, which CommonMark reads only as
 *  columns: that indent reads as its width, tabs expanded from the column the block starts at in
 *  its line, which mdast's column does not count, and the rest of the value as written, so a key
 *  that writes that indent as spaces at its new place keeps the block, and one that changes a
 *  later line's tab or the tag does not. */
function leafReading(text: string, node: Block, start: number): string {
  if (node.type === "html") {
    const indent = sourceLine(text, start).pieces.find((piece) => piece.role === "html");
    return JSON.stringify({
      indent: indent?.columns ?? 0,
      type: node.type,
      value: node.value.slice(indent?.valueLength ?? 0),
    });
  }
  return JSON.stringify(node, function (this: { readonly type?: unknown }, key: string, value) {
    if (key === "position") return undefined;
    if (key !== "value" || this.type !== "text" || typeof value !== "string") return value;
    return value.replace(/[ \t]*\r?\n[ \t]*/g, " ");
  });
}

/** Each block of `text` as the box reads it (`boxBlocks`), in document order, so an item or a quote
 *  comes before the blocks it holds: every block but a list, whose items stand right in the item
 *  or quote that holds the list. Undefined where a block has no place in the source. */
function outline(text: string): readonly ReadBlock[] | undefined {
  const blocks = boxBlocks(text);
  const read: ReadBlock[] = [];
  const visit = (
    nodes: readonly Block[],
    holder: ReadBlock | undefined,
    numbered: boolean
  ): boolean => {
    for (const node of nodes) {
      if (node.type === "list") {
        if (!visit(node.children, holder, node.ordered === true)) return false;
        continue;
      }
      const start = node.position?.start.offset;
      const end = node.position?.end.offset;
      if (start === undefined || end === undefined) return false;
      if (node.type === "listItem" || node.type === "blockquote") {
        const reading = node.type === "listItem" ? `listItem ${numbered}` : node.type;
        const block = { at: start, end, holder, holds: true, reading, wordsAt: undefined };
        read.push(block);
        if (!visit(node.children, block, false)) return false;
      } else {
        let wordsAt: number | undefined;
        if (node.type === "paragraph") {
          let words = start;
          const head =
            node === nodes[0] && holder !== undefined && holder.reading !== "blockquote"
              ? markerAt(text, holder.at)
              : undefined;
          if (head !== undefined && start === head.at + head.token.length + head.padding.length) {
            const box = markerLineBox(text, head, end > head.end);
            if (box !== undefined) {
              words = Math.max(start + box.length, afterTaskBox(text, start, end));
            }
          }
          wordsAt = afterOpeners(text, node.children, words);
        }
        read.push({
          at: start,
          end,
          holder,
          holds: false,
          wordsAt,
          reading: leafReading(text, node, start),
        });
      }
    }
    return true;
  };
  return visit(blocks, undefined, false) ? read : undefined;
}

/** `text` once `edits`, in order of `start` and apart, are made to it. */
function editedText(text: string, edits: readonly SourceEdit[]): string {
  const pieces: string[] = [];
  let copied = 0;
  for (const edit of edits) {
    pieces.push(text.slice(copied, edit.start), edit.text);
    copied = edit.end;
  }
  pieces.push(text.slice(copied));
  return pieces.join("");
}

/** Where each offset of a text stands once `edits`, in order of `start` and apart, are made to it:
 *  past each edit that ends at or before it, so an offset where text is put in stands after that
 *  text, as a marker or a line a key puts an indent or a blank line before does; an offset inside
 *  the text an edit replaces stands where the edit's text then starts, as far into it as it stood
 *  in what it replaced. */
function placeAfter(edits: readonly SourceEdit[]): (offset: number) => number {
  return (offset) => {
    let shift = 0;
    for (const edit of edits) {
      if (edit.start > offset) break;
      if (offset < edit.end) {
        return edit.start + shift + Math.min(offset - edit.start, edit.text.length);
      }
      shift += edit.text.length - (edit.end - edit.start);
    }
    return offset + shift;
  };
}

/** All three guards share block identities: marker offsets for items, source lines for leaves and
 *  enclosing quote spans for quotes, including a quote whose first line the key changed. */
function readPlan(text: string, edits: readonly SourceEdit[], before = outline(text)) {
  if (before === undefined) return undefined;
  const written = editedText(text, edits);
  const after = outline(written);
  if (after === undefined) return undefined;
  const place = placeAfter(edits);
  const holders = new Map<number, ReadBlock>();
  const leaves = new Map<number, ReadBlock>();
  const quotes: ReadBlock[] = [];
  for (const block of after) {
    if (block.holds) holders.set(block.at, block);
    else leaves.set(lineStart(written, block.at), block);
    if (block.reading === "blockquote") quotes.push(block);
  }
  const startsAt = (block: ReadBlock) =>
    block.holds ? holders.get(place(block.at)) : leaves.get(lineStart(written, place(block.at)));
  const image = (block: ReadBlock, holder: ReadBlock | undefined) => {
    if (block.reading !== "blockquote") return startsAt(block);
    const at = place(block.at);
    return quotes.find((quote) => quote.holder === holder && quote.at <= at && at < quote.end);
  };
  const match = (block: ReadBlock, holder: ReadBlock | undefined) => {
    const found = image(block, holder);
    if (found === undefined || found.reading !== block.reading || found.holder !== holder) {
      return undefined;
    }
    return found;
  };
  return { after, before, match, place, startsAt };
}

/** Whether `text`, once `edits`, in order of `start` and apart, are made to it, reads as the key's
 *  plan means it to, as the box reads both texts (`outline`). A block keeps its identity by the
 *  source lines it stood on before the key: an item by its marker, which must start an item where
 *  the edits put it; a quote by the line of its first `>`, which must stand in a quote of the
 *  block that holds it there, as a quoted blank line a key puts before that line starts the same
 *  quote a line earlier, also where the key takes an empty item's marker off that line; and any
 *  other block by the line it starts on, where a block must start once the edits are made, as
 *  CommonMark starts no two such blocks on one line. Each block must read as it did, with its kind
 *  and words, an HTML block's opening indent by its width (`leafReading`), and stand right in the
 *  item or quote that its holder became, or at the top level where it stood there: a list, or an
 *  item or a quote, that moved blocks enter or leave does not count as changed for that. Each
 *  block of `moved`, which the plan names by where it starts before the key, as an item does and
 *  each of its blocks, stands where the plan puts it instead (`Destination`), one level from where
 *  it stood: out of the item that held it, or into an item that stood beside it; where it goes, it
 *  is no block, nor is any block it holds, as a task's box that goes with its marker. No two blocks
 *  may stand as one, and no block may stand where none stood: each block of the new text is one
 *  block of the text before. False where any block reads otherwise, where the key changes nothing:
 *  this is the key's whole guard of what it writes, so a plan moves no line of a block outside the
 *  items and blocks it moves to keep it in place. The writing of a moved item's own marker line
 *  that a key makes after its plan, as the space after a bare marker or a task's box
 *  (`spaceAfterMarker` in `textarea-list-tab.ts`) or the box of a task the newline key lifts
 *  (`emptyItemEdit`), is no move and is not read here. */
export function readsBack(
  text: string,
  edits: readonly SourceEdit[],
  moved: readonly MovedBlock[]
): boolean {
  const plan = readPlan(text, edits);
  if (plan === undefined) return false;
  const { after, before, match, startsAt } = plan;
  const destinations = new Map<ReadBlock, Destination>();
  for (const { at, to } of moved) {
    const block = before.find((other) => other.at === at);
    if (block === undefined) return false;
    destinations.set(block, to);
  }
  // The block of `after` that each block of `before` stands as, and those blocks.
  const images = new Map<ReadBlock, ReadBlock>();
  const taken = new Set<ReadBlock>();
  const gone = new Set<ReadBlock>();
  for (const block of before) {
    const to = destinations.get(block);
    if (to?.kind === "gone" || (block.holder !== undefined && gone.has(block.holder))) {
      if (startsAt(block) !== undefined) return false;
      gone.add(block);
      continue;
    }
    // The block of `before` whose block in `after` must hold this one's, undefined for the top
    // level: a moved block goes one level only, out of the item that held it or into an item
    // beside it.
    let holder = block.holder;
    if (to !== undefined) {
      const item = before.find((other) => other.holds && other.at === to.item);
      if (item === undefined) return false;
      if (to.kind === "beside" ? block.holder !== item : item.holder !== block.holder) {
        return false;
      }
      holder = to.kind === "into" ? item : item.holder;
    }
    const expected = holder === undefined ? undefined : images.get(holder);
    if (holder !== undefined && expected === undefined) return false;
    const found = match(block, expected);
    if (found === undefined || taken.has(found)) return false;
    images.set(block, found);
    taken.add(found);
  }
  return taken.size === after.length;
}

/** A new marker line without words has a one-space content column, even when its paragraph goes
 *  on below it. It may take the split item's inside blocks, but no later block from outside it.
 *  Only those outside blocks are compared; their ancestors anchor ownership without adding a
 *  whole-document count or reading check to a normal newline split. */
export function keepsLaterBlocks(
  text: string,
  edits: readonly SourceEdit[],
  splitItemAt: number
): boolean {
  return keepsOutsideBlocks(text, edits, splitItemAt, false);
}

/** Whether every block outside the item whose marker stands at `splitItemAt` in `text`, before it
 *  and after it, the blocks that hold it included, reads as before once `edits` are made, as
 *  `keepsLaterBlocks` reads the later ones: the blank line the newline key puts before the line of
 *  an empty marker it leaves or writes (`emptyMarkerEdit` in `textarea-list-newline.ts`) may
 *  change no reading but that item's. */
export function keepsOtherBlocks(
  text: string,
  edits: readonly SourceEdit[],
  splitItemAt: number
): boolean {
  return keepsOutsideBlocks(text, edits, splitItemAt, true);
}

/** Whether each block outside the item whose marker stands at `splitItemAt`, after it, and before
 *  it where `earlier`, keeps its reading and stands in the image of its holder once `edits` are
 *  made. */
function keepsOutsideBlocks(
  text: string,
  edits: readonly SourceEdit[],
  splitItemAt: number,
  earlier: boolean
): boolean {
  const before = outline(text);
  if (before === undefined) return false;
  const split = before.find((block) => block.holds && block.at === splitItemAt);
  if (split === undefined) return false;
  const outside = (block: ReadBlock) => block.at >= split.end || (earlier && block.at < split.at);
  if (!before.some(outside)) return true;
  const plan = readPlan(text, edits, before);
  if (plan === undefined) return false;
  const images = new Map<ReadBlock, ReadBlock>();
  const imageOf = (block: ReadBlock): ReadBlock | undefined => {
    const kept = images.get(block);
    if (kept !== undefined) return kept;
    const holder = block.holder === undefined ? undefined : imageOf(block.holder);
    if (block.holder !== undefined && holder === undefined) return undefined;
    const found = plan.match(block, holder);
    if (found !== undefined) images.set(block, found);
    return found;
  };
  for (const block of before) {
    if (outside(block) && imageOf(block) === undefined) return false;
  }
  return true;
}

/** A list item as `itemTree` reads it: how deep it stands, as `Located` counts it, where the item
 *  it stands right in starts, none where a quote stands between them or no item holds it, and
 *  where it ends. */
interface TreeItem {
  readonly depth: number;
  readonly parent: number | undefined;
  readonly end: number;
}

/** Each list item of `blocks`, by where its marker starts. */
function itemTree(blocks: readonly Block[]): ReadonlyMap<number, TreeItem> {
  const items = new Map<number, TreeItem>();
  const visit = (nodes: readonly Block[], parent: number | undefined, depth: number) => {
    for (const node of nodes) {
      if (node.type === "blockquote") visit(node.children, undefined, depth + 1);
      if (node.type !== "list") continue;
      for (const item of node.children) {
        const at = item.position?.start.offset;
        const end = item.position?.end.offset;
        if (at === undefined || end === undefined) continue;
        items.set(at, { depth: depth + 2, end, parent });
        visit(item.children, at, depth + 2);
      }
    }
  };
  visit(blocks, undefined, 0);
  return items;
}

/** Whether `edits` to `text`, the newline key's with the blank line it puts before the line of an
 *  empty item of a chain under an item's words that holds its new or emptied marker
 *  (`emptyMarkerEdit` in `textarea-list-newline.ts`), keep the box's reading of every item of
 *  `text` at its depth and in its holder and add exactly one item, and make Dispatch's readers
 *  (`readerBlocks`) read that chain item, whose marker starts at `holder` in `text`, and each item
 *  in it as the box does. Without that blank line they read the chain's line as words of the item
 *  above, so they hold none of the chain's items. */
export function keepsChainItems(
  text: string,
  edits: readonly SourceEdit[],
  holder: number
): boolean {
  const written = editedText(text, edits);
  const place = placeAfter(edits);
  const before = itemTree(boxBlocks(text));
  const after = itemTree(boxBlocks(written));
  if (after.size !== before.size + 1) return false;
  for (const [at, item] of before) {
    const kept = after.get(place(at));
    const parent = item.parent === undefined ? undefined : place(item.parent);
    if (kept === undefined || kept.depth !== item.depth || kept.parent !== parent) return false;
  }
  const from = place(holder);
  const chain = after.get(from);
  if (chain === undefined) return false;
  const read = itemTree(readerBlocks(written));
  for (const [at, item] of after) {
    if (at < from || at >= chain.end) continue;
    const raw = read.get(at);
    if (raw === undefined || raw.depth !== item.depth || raw.parent !== item.parent) return false;
  }
  for (const at of read.keys()) if (at >= from && at < chain.end && !after.has(at)) return false;
  return true;
}

/** Whether words typed at the caret a newline key leaves keep every block of `text`, the key's
 *  own result, but the paragraph they stand in. `typing` puts those words in as the box takes
 *  them, its text opening with them, so they start at its `start` in the typed text. A block keeps
 *  its identity by the source lines it stood on before the typing, so a block swallowed into the
 *  typed paragraph, or a later line that becomes the underline of the typed words' heading, no
 *  longer stands. The typed words must begin their paragraph's content. They may join only a
 *  paragraph of the same item or quote whose content starts at or after the caret before typing:
 *  a paragraph already begun before the caret is not theirs to change. */
export function keepsTypedBlocks(text: string, typing: SourceEdit): boolean {
  const plan = readPlan(text, [typing]);
  if (plan === undefined) return false;
  const { after, before, match, place } = plan;
  const typed = after.find((block) => block.wordsAt === typing.start);
  const images = new Map<ReadBlock, ReadBlock>();
  const taken = new Set<ReadBlock>();
  let joined = false;
  for (const block of before) {
    const holder = block.holder === undefined ? undefined : images.get(block.holder);
    if (block.holder !== undefined && holder === undefined) return false;
    const at = place(block.at);
    if (
      !joined &&
      typed !== undefined &&
      block.wordsAt !== undefined &&
      block.wordsAt >= typing.start &&
      typed.holder === holder &&
      typed.at <= at &&
      at < typed.end
    ) {
      joined = true;
      continue;
    }
    const found = match(block, holder);
    if (found === undefined || found === typed || taken.has(found)) return false;
    images.set(block, found);
    taken.add(found);
  }
  return taken.size + (typed === undefined ? 0 : 1) === after.length;
}
