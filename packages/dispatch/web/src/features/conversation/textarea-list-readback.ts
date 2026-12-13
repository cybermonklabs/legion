import {
  type Block,
  boxBlocks,
  lineStart,
  type SourceEdit,
  sourceLine,
} from "./textarea-list-source";

/**
 * The read-back each plan of a list key passes before the key writes it (`readsBack`): Tab and
 * Shift+Tab over a caret (`itemTabEdit` in `textarea-list-move.ts`) or a selection
 * (`selectionTabEdit` in `textarea-list-tab.ts`), and the newline key on an empty item
 * (`emptyItemEdit` in `textarea-list-newline.ts`). A new item whose marker line has no words
 * checks only later blocks originally outside the split item (`keepsLaterBlocks`), whether the
 * split ends the item or just its line. Its inside blocks can move into the new item. Every
 * newline edit is read again with words typed at the caret it leaves (`keepsTypedBlocks`). The
 * guards read the box's text through `boxBlocks`.
 */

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
 *  it stands right in, undefined at the top level. `paragraph` is whether it is a paragraph, the
 *  one kind of block that words typed at a caret can join (`keepsTypedBlocks`). */
interface ReadBlock {
  readonly at: number;
  readonly end: number;
  readonly holds: boolean;
  readonly reading: string;
  readonly paragraph: boolean;
  readonly holder: ReadBlock | undefined;
}

/** What `node`, a block that holds no other and starts at `start` in `text`, reads as wherever it
 *  stands: its kind and its words, with a line break inside the words read as the space the Proof
 *  editor holds there, so a line that a key puts on the line before it, as `itemOpening` puts an
 *  item's words on its marker line, keeps its words. An HTML block's value opens with its first
 *  line's indent past the content column of the item that holds it, which CommonMark reads only as
 *  columns: that indent reads as its width, tabs expanded from the column the block starts at in
 *  its line, which mdast's column does not count, and the rest of the value as written, so a key
 *  that writes that indent as spaces at its new place keeps the block, and one that changes a
 *  later line's tab or the tag does not. Where `exact`, every value reads as written: words typed
 *  at a caret write no other block's bytes, so they may change none of its value
 *  (`keepsTypedBlocks`). */
function leafReading(text: string, node: Block, start: number, exact = false): string {
  if (!exact && node.type === "html") {
    const indent = sourceLine(text, start).pieces.find((piece) => piece.role === "html");
    return JSON.stringify({
      indent: indent?.columns ?? 0,
      type: node.type,
      value: node.value.slice(indent?.valueLength ?? 0),
    });
  }
  return JSON.stringify(node, function (this: { readonly type?: unknown }, key: string, value) {
    if (key === "position") return undefined;
    if (exact || key !== "value" || this.type !== "text" || typeof value !== "string") return value;
    return value.replace(/[ \t]*\r?\n[ \t]*/g, " ");
  });
}

/** Each block of `text` as the box reads it (`boxBlocks`), in document order, so an item or a quote
 *  comes before the blocks it holds: every block but a list, whose items stand right in the item
 *  or quote that holds the list. Undefined where a block has no place in the source. */
function outline(text: string, exact = false): readonly ReadBlock[] | undefined {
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
        const block = { at: start, end, holder, holds: true, paragraph: false, reading };
        read.push(block);
        if (!visit(node.children, block, false)) return false;
      } else {
        read.push({
          at: start,
          end,
          holder,
          holds: false,
          paragraph: node.type === "paragraph",
          reading: leafReading(text, node, start, exact),
        });
      }
    }
    return true;
  };
  return visit(blocks, undefined, false) ? read : undefined;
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

/** Both guards need the same block identities: marker offsets for items, source lines for leaves
 *  and enclosing quote spans for quotes, including a quote whose first line the key changed. */
function readPlan(
  text: string,
  edits: readonly SourceEdit[],
  before = outline(text),
  exact = false
) {
  if (before === undefined) return undefined;
  const pieces: string[] = [];
  let copied = 0;
  for (const edit of edits) {
    pieces.push(text.slice(copied, edit.start), edit.text);
    copied = edit.end;
  }
  pieces.push(text.slice(copied));
  const written = pieces.join("");
  const after = outline(written, exact);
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
  return { after, before, image, place, startsAt };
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
  const { after, before, image, startsAt } = plan;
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
    const found = image(block, expected);
    if (
      found === undefined ||
      found.reading !== block.reading ||
      found.holder !== expected ||
      taken.has(found)
    ) {
      return false;
    }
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
  const before = outline(text);
  if (before === undefined) return false;
  const split = before.find((block) => block.holds && block.at === splitItemAt);
  if (split === undefined) return false;
  if (!before.some((block) => block.at >= split.end)) return true;
  const plan = readPlan(text, edits, before);
  if (plan === undefined) return false;
  const images = new Map<ReadBlock, ReadBlock>();
  const imageOf = (block: ReadBlock): ReadBlock | undefined => {
    const kept = images.get(block);
    if (kept !== undefined) return kept;
    const holder = block.holder === undefined ? undefined : imageOf(block.holder);
    if (block.holder !== undefined && holder === undefined) return undefined;
    const found = plan.image(block, holder);
    if (found === undefined || found.holder !== holder || found.reading !== block.reading) {
      return undefined;
    }
    images.set(block, found);
    return found;
  };
  for (const block of before) {
    if (block.at >= split.end && imageOf(block) === undefined) return false;
  }
  return true;
}

/** Whether words typed at the caret a newline key leaves keep every block of `text`, the key's
 *  own result, but the paragraph they stand in. `typing` puts those words in as the box takes
 *  them, and they start at `wordsAt` in the typed text. A block keeps its identity by the source
 *  lines it stood on before the typing, so a block swallowed into the typed paragraph, or one that
 *  becomes a heading's underline, no longer stands. Only a paragraph of the item or quote that
 *  holds the typed paragraph can be the one the words join: a lazy paragraph of another item that
 *  they swallow changes the item it belongs to. */
export function keepsTypedBlocks(text: string, typing: SourceEdit, wordsAt: number): boolean {
  const blocks = outline(text, true);
  if (blocks === undefined) return false;
  const plan = readPlan(text, [typing], blocks, true);
  if (plan === undefined) return false;
  const { after, before, image, place } = plan;
  const typed = after.find(
    (block) => block.paragraph && block.at <= wordsAt && wordsAt < block.end
  );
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
      block.paragraph &&
      typed.holder === holder &&
      typed.at <= at &&
      at < typed.end
    ) {
      joined = true;
      continue;
    }
    const found = image(block, holder);
    if (
      found === undefined ||
      found === typed ||
      found.reading !== block.reading ||
      found.holder !== holder ||
      taken.has(found)
    ) {
      return false;
    }
    images.set(block, found);
    taken.add(found);
  }
  return taken.size + (typed === undefined ? 0 : 1) === after.length;
}
