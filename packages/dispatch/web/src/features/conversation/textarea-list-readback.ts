import { afterOpeners } from "./textarea-list-inline";
import {
  afterTaskBox,
  type Block,
  boxBlocks,
  type Inline,
  lineStart,
  markerAt,
  markerLineBox,
  type SourceEdit,
  sourceLine,
} from "./textarea-list-source";

/**
 * The readings each plan of a list key passes before the key writes it. Tab and Shift+Tab over a
 * caret (`itemTabEdit` in `textarea-list-move.ts`) or a selection (`selectionTabEdit` in
 * `textarea-list-tab.ts`) pass `readsBack`. The newline key passes the one contract of
 * `textarea-list-newline-intent.ts`, which reads the box's and Dispatch's views of each text it
 * compares as blocks (`outline`) and reads words typed at the caret it leaves (`keepsTypedBlocks`).
 * Both keys find a block's place in the text they write by the same identity (`identities`,
 * `blockImages`) and the same holder of each block they move (`placements`).
 */

/** Where a block a key moves stands once the key is made: in the item whose marker stands at
 *  `item` in the text before the key (`into`), an item that stood beside it there; where that
 *  item stands, in the item or quote that holds it or at the top level (`beside`), where that item
 *  held it before the key; or nowhere (`gone`), as an empty item whose marker the newline key
 *  takes off (`emptyItemPlan` in `textarea-list-newline.ts`), where its line keeps only what
 *  stood before that marker: its quotes and indent, or the marker of the item that held it on that
 *  line, as `- - ` becomes `- `. */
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

/** A block as a reading reads it (`outline`). `at` is where it starts in its text: an item at its
 *  marker, a quote at its first `>`, any other block where CommonMark starts it, which can be in
 *  its line's indent; `end` is where it ends there. `holds` is whether it is an item or a quote,
 *  the blocks that hold others, and `kind` its node's type. `reading` is what it reads as wherever
 *  it stands: an item's kind, numbered or not, a quote's, and any other block's kind and words.
 *  `holder` is the item or quote it stands right in, undefined at the top level, and `list`, for
 *  an item, where the list it stands in starts, which tells two lists in one holder apart;
 *  undefined for any other block. `wordsAt` is a paragraph's first content position, past a task
 *  box and opening mark delimiters; undefined for any other block. `words` is a paragraph's or a
 *  heading's words with every blank taken out (`plainWords`); undefined for any other block. */
export interface ReadBlock {
  readonly at: number;
  readonly end: number;
  readonly holds: boolean;
  readonly kind: string;
  readonly reading: string;
  readonly holder: ReadBlock | undefined;
  readonly list: number | undefined;
  readonly wordsAt: number | undefined;
  readonly words: string | undefined;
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

/** The words of `nodes`, a paragraph's or a heading's, with none of their marks, links or line
 *  breaks: each text's and code's value, a tag's source and a picture's alternative text, in
 *  order. */
function plainWords(nodes: readonly Inline[]): string {
  let words = "";
  for (const node of nodes) {
    if (node.type === "image" || node.type === "imageReference") words += node.alt ?? "";
    else if ("value" in node) words += node.value;
    else if ("children" in node) words += plainWords(node.children);
  }
  return words;
}

/** Each block of `text` as `blocks`, a reading of the whole of `text`, reads it, the box's
 *  (`boxBlocks`) where none is given, in document order, so an item or a quote comes before the
 *  blocks it holds: every block but a list, whose items stand right in the item or quote that
 *  holds the list. A split moves and drops blanks between words (R7's differences (5) and (6)),
 *  so `words` has none. Undefined where a block has no place in the source. */
export function outline(
  text: string,
  blocks: readonly Block[] = boxBlocks(text)
): readonly ReadBlock[] | undefined {
  const read: ReadBlock[] = [];
  const visit = (
    nodes: readonly Block[],
    holder: ReadBlock | undefined,
    numbered: boolean,
    list?: number
  ): boolean => {
    for (const node of nodes) {
      if (node.type === "list") {
        const at = node.position?.start.offset;
        if (at === undefined || !visit(node.children, holder, node.ordered === true, at)) {
          return false;
        }
        continue;
      }
      const start = node.position?.start.offset;
      const end = node.position?.end.offset;
      if (start === undefined || end === undefined) return false;
      if (node.type === "listItem" || node.type === "blockquote") {
        const reading = node.type === "listItem" ? `listItem ${numbered}` : node.type;
        const block = {
          at: start,
          end,
          holder,
          holds: true,
          kind: node.type,
          list: node.type === "listItem" ? list : undefined,
          reading,
          words: undefined,
          wordsAt: undefined,
        };
        read.push(block);
        if (!visit(node.children, block, false)) return false;
      } else {
        let wordsAt: number | undefined;
        if (node.type === "paragraph") {
          let words = start;
          const head =
            node === nodes[0] && holder !== undefined && holder.kind !== "blockquote"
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
          kind: node.type,
          list: undefined,
          reading: leafReading(text, node, start),
          words:
            node.type === "paragraph" || node.type === "heading"
              ? plainWords(node.children).replace(/\s+/gu, "")
              : undefined,
          wordsAt,
        });
      }
    }
    return true;
  };
  return visit(blocks, undefined, false) ? read : undefined;
}

/** `text` once `edits`, in order of `start` and apart, are made to it. */
export function editedText(text: string, edits: readonly SourceEdit[]): string {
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
export function placeAfter(edits: readonly SourceEdit[]): (offset: number) => number {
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

/** The blocks of `blocks`, a reading of `text`, by their identity there: an item or a quote by
 *  where it starts (`holders`), any other block by the line it starts on (`leaves`), as
 *  CommonMark starts no two such blocks on one line, and the quotes among them (`quotes`). */
export function identities(text: string, blocks: readonly ReadBlock[]) {
  const holders = new Map<number, ReadBlock>();
  const leaves = new Map<number, ReadBlock>();
  const quotes: ReadBlock[] = [];
  for (const block of blocks) {
    if (block.holds) holders.set(block.at, block);
    else leaves.set(lineStart(text, block.at), block);
    if (block.kind === "blockquote") quotes.push(block);
  }
  return { holders, leaves, quotes };
}

/** Where the blocks of a text before a key stand in `written`, the text the key writes, read as
 *  `after`, where `place` takes each offset of the text before the key (`placeAfter`): the block
 *  of `after` that starts where a block's identity goes (`startsAt`, `identities`), and its image
 *  in `holder`, a block of `after` or undefined for the top level (`image`). A quote's image is
 *  the quote right in `holder` whose span holds the place of its first `>`, as a quoted blank line
 *  a key puts before that line starts the same quote a line earlier, also where the key takes an
 *  empty item's marker off that line. Also returns `after`'s identities. */
export function blockImages(
  written: string,
  after: readonly ReadBlock[],
  place: (offset: number) => number
) {
  const index = identities(written, after);
  const startsAt = (block: ReadBlock) =>
    block.holds
      ? index.holders.get(place(block.at))
      : index.leaves.get(lineStart(written, place(block.at)));
  const image = (block: ReadBlock, holder: ReadBlock | undefined) => {
    if (block.kind !== "blockquote") return startsAt(block);
    const at = place(block.at);
    return index.quotes.find(
      (quote) => quote.holder === holder && quote.at <= at && at < quote.end
    );
  };
  return { ...index, image, startsAt };
}

/** The blocks of `before`, a reading of the text before a key, that `moved` names by where they
 *  start, each with where the key puts it; undefined where one names no block of `before`. */
export function destinationsOf(
  before: readonly ReadBlock[],
  moved: readonly MovedBlock[]
): Map<ReadBlock, Destination> | undefined {
  const destinations = new Map<ReadBlock, Destination>();
  for (const { at, to } of moved) {
    const block = before.find((other) => other.at === at);
    if (block === undefined) return undefined;
    destinations.set(block, to);
  }
  return destinations;
}

/** Where a block of the text before a key stands once the key is made (`placements`). */
export type Placement =
  | { readonly kind: "gone"; readonly block: ReadBlock }
  | { readonly kind: "held"; readonly block: ReadBlock; readonly holder: ReadBlock | undefined }
  | { readonly kind: "fault"; readonly block: ReadBlock; readonly fault: string };

/** Where each block of `before`, a reading of the text before a key, stands once the key moves
 *  the blocks `destinations` names (`destinationsOf`), in order: `gone` where the key takes it
 *  away, as a block it sends nowhere or one that a block it takes away holds; otherwise `held` in
 *  `holder`, the block of `before` whose image must hold it, undefined for the top level: its own
 *  holder, or, for a block the key moves, the item it goes into or the item or quote that holds
 *  the item it goes beside. A moved block goes one level only, out of the item that held it or
 *  into an item that stood beside it: the steps end with a `fault` that says why not where its
 *  destination names no item of `before`, or one that stands elsewhere. */
export function* placements(
  before: readonly ReadBlock[],
  destinations: ReadonlyMap<ReadBlock, Destination>
): Generator<Placement> {
  const gone = new Set<ReadBlock>();
  for (const block of before) {
    const to = destinations.get(block);
    if (to?.kind === "gone" || (block.holder !== undefined && gone.has(block.holder))) {
      gone.add(block);
      yield { block, kind: "gone" };
      continue;
    }
    if (to === undefined) {
      yield { block, holder: block.holder, kind: "held" };
      continue;
    }
    const item = before.find((other) => other.holds && other.at === to.item);
    if (item === undefined) {
      yield { block, fault: "a moved block names no item", kind: "fault" };
      return;
    }
    if (to.kind === "beside" ? block.holder !== item : item.holder !== block.holder) {
      yield { block, fault: "a moved block goes more than one level", kind: "fault" };
      return;
    }
    yield { block, holder: to.kind === "into" ? item : item.holder, kind: "held" };
  }
}

/** The readings of `text` and of `text` once `edits` are made to it, and where each block of the
 *  first stands in the second (`blockImages`): `match` finds a block's image in `holder` only
 *  where it reads as the block did and stands right in `holder`. */
function readPlan(text: string, edits: readonly SourceEdit[]) {
  const before = outline(text);
  if (before === undefined) return undefined;
  const written = editedText(text, edits);
  const after = outline(written);
  if (after === undefined) return undefined;
  const place = placeAfter(edits);
  const { image, startsAt } = blockImages(written, after, place);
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
 *  (`spaceAfterMarker` in `textarea-list-tab.ts`), is no move and is not read here. */
export function readsBack(
  text: string,
  edits: readonly SourceEdit[],
  moved: readonly MovedBlock[]
): boolean {
  const plan = readPlan(text, edits);
  if (plan === undefined) return false;
  const { after, before, match, startsAt } = plan;
  const destinations = destinationsOf(before, moved);
  if (destinations === undefined) return false;
  // The block of `after` that each block of `before` stands as, and those blocks.
  const images = new Map<ReadBlock, ReadBlock>();
  const taken = new Set<ReadBlock>();
  for (const placed of placements(before, destinations)) {
    const { block } = placed;
    if (placed.kind === "gone") {
      if (startsAt(block) !== undefined) return false;
      continue;
    }
    if (placed.kind === "fault") return false;
    const { holder } = placed;
    const expected = holder === undefined ? undefined : images.get(holder);
    if (holder !== undefined && expected === undefined) return false;
    const found = match(block, expected);
    if (found === undefined || taken.has(found)) return false;
    images.set(block, found);
    taken.add(found);
  }
  return taken.size === after.length;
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
