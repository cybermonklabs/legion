import { boxBlocks, micromarkBlocks, sourceLine } from "./textarea-list-box-reading";
import { editedText, placeAfter, type SourceEdit } from "./textarea-list-edits";
import { afterOpeners } from "./textarea-list-inline";
import {
  markerAt,
  markerToken,
  numberedMarker,
  TASK_BOX_WIDTH,
  taskBoxAt,
  taskBoxState,
} from "./textarea-list-marker";
import {
  afterTaskBox,
  markerLineBox,
  opensItemContent,
  opensTaskWords,
} from "./textarea-list-place";
import { type Block, type Inline, lineEndAt, lineStart } from "./textarea-list-reading";
import { holdsBlocks } from "./textarea-list-tree";

/**
 * The readings each plan of a list key passes before the key writes it: Tab's and Shift+Tab's
 * read-back (`readsBack`), and the blocks the newline key's one contract compares (`outline`), the
 * task state those blocks hold (`taskState`, `boxAlone`) and the words typed at the caret it
 * leaves (`keepsTypedBlocks`). Both keys find a block's place in the text they write by the same
 * identity (`identities`, `blockImages`) and the same holder of each block they move
 * (`placements`).
 */

/** Where a block a key moves stands once the key is made: in the item whose marker stands at
 *  `item` in the text before the key (`into`), an item that stood beside it there; where that
 *  item stands, in the item or quote that holds it or at the top level (`beside`), where that item
 *  held it before the key; or nowhere (`gone`), as an empty item whose marker the newline key
 *  takes off (`emptyItemPlan`), where its line keeps only what stood before that marker: its
 *  quotes and indent, or the marker of the item that held it on that line, as `- - ` becomes
 *  `- `. */
export type Destination =
  | { readonly kind: "into"; readonly item: number }
  | { readonly kind: "beside"; readonly item: number }
  | { readonly kind: "gone" };

/** A block a key's plan moves: the one that starts at `at` in the text before the key, an item at
 *  its marker, and where it then stands (`to`). For an item, `marker` is the marker the plan
 *  writes for it where it puts it in another list than its own, which can be another kind than its
 *  own, as it takes the kind of the list it goes in; an item with none goes in the list of the item
 *  it goes beside, or stands in one list with the items of its list that go into the same item
 *  (`listsKept`). A list is no block of its own here: its items are, and it holds no words. */
export interface MovedBlock {
  readonly at: number;
  readonly to: Destination;
  readonly marker?: string;
}

/** A block as a reading reads it (`outline`). `at` is where it starts in its text: an item at its
 *  marker, a quote at its first `>`, any other block where CommonMark starts it, which can be in
 *  its line's indent; `end` is where it ends there. `holds` is whether it is an item, a quote or a
 *  footnote's definition, the blocks that hold others, and `kind` its node's type. `reading` is
 *  what it reads as wherever it stands: an item's kind, numbered or not, a quote's or a
 *  definition's, and any other block's kind and words. `holder` is the block that holds others it
 *  stands right in, undefined at the top level, and `list`, for an item, where the list it stands
 *  in starts, which tells two lists in one holder apart; undefined for any other block. `wordsAt`
 *  is a paragraph's first content position, past a task box and opening mark delimiters;
 *  undefined for any other block. `words` is a paragraph's or a heading's words with every blank
 *  taken out (`plainWords`); undefined for any other block. */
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

/** The block `step` places after `block` in its holder among `blocks`, a reading's, or before it
 *  where `step` is negative; undefined where none stands there. The newline key's check 2 compares
 *  the block right before each block the intent names. */
export function sibling(
  blocks: readonly ReadBlock[],
  block: ReadBlock,
  step: number
): ReadBlock | undefined {
  const siblings = blocks.filter((each) => each.holder === block.holder);
  return siblings[siblings.indexOf(block) + step];
}

/** The first block that `holder` holds among `blocks`, a reading's. */
export function firstIn(blocks: readonly ReadBlock[], holder: ReadBlock): ReadBlock | undefined {
  return blocks.find((each) => each.holder === holder);
}

/** The task state GFM reads for an item whose first block a reading reads as `first` in `text`:
 *  `x` for a checked box and a space for an unchecked one, where that block is a paragraph that
 *  opens with GFM's box (`taskBoxAt`) where GFM reads an item's task box (`opensTaskWords`); none
 *  for a heading, which holds no task, and for any other block. */
export function taskState(text: string, first: ReadBlock | undefined): string | undefined {
  if (first?.kind !== "paragraph" || !taskBoxAt(text, first.at, "gfm")) return undefined;
  const item = first.holder;
  if (item?.kind !== "listItem" || !opensTaskWords(text, item.at, first.at, first.end)) {
    return undefined;
  }
  return taskBoxState(text, first.at);
}

/** Whether `first`, an item's first block in a reading of `text`, holds GFM's task box alone
 *  (`taskBoxAt`) at the item's first content (`opensItemContent`): an empty task, whose task state
 *  the newline key's checks do not compare, as both readings read its box as words until words
 *  follow. */
export function boxAlone(text: string, first: ReadBlock | undefined): boolean {
  return (
    first?.words !== undefined &&
    first.holder?.kind === "listItem" &&
    taskBoxAt(text, first.at, "gfm") &&
    first.words === text.slice(first.at, first.at + TASK_BOX_WIDTH).replace(/\s/gu, "") &&
    opensItemContent(text, first.holder.at, first.at)
  );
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
  return JSON.stringify(placeless(node));
}

/** `value`, a node of a reading or a part of one, without its places, with a text's line breaks
 *  read as the space the Proof editor holds there (`leafReading`): what `JSON.stringify` writes of
 *  it is what it would write of `value` with those keys left out and those values changed, with no
 *  call back for each key, which a deep nest of marks makes many. */
function placeless(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(placeless);
  if (value === null || typeof value !== "object") return value;
  const text = "type" in value && value.type === "text";
  const copy: Record<string, unknown> = {};
  for (const [key, each] of Object.entries(value)) {
    if (key === "position") continue;
    copy[key] =
      key === "value" && text && typeof each === "string"
        ? each.replace(/[ \t]*\r?\n[ \t]*/g, " ")
        : placeless(each);
  }
  return copy;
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

/** What an item reads as (`ReadBlock.reading`): an item of its list's kind, numbered or not. */
function itemReading(numbered: boolean): string {
  return `listItem ${numbered}`;
}

/** What a block that read as `reading` reads as once a key writes `marker` for it, an item's
 *  marker, which can be of another kind than its own (`MovedBlock`); `reading` where the key
 *  writes none. */
export function movedReading(reading: string, marker: string | undefined): string {
  return marker === undefined ? reading : itemReading(numberedMarker(marker));
}

/** Each block of `text` as `blocks`, a reading of the whole of `text`, reads it, the box's
 *  (`boxBlocks`) where none is given, in document order, so an item, a quote or a footnote's
 *  definition comes before the blocks it holds: every block but a list, whose items stand right in
 *  the block that holds the list. A split moves and drops blanks between words, so `words` has
 *  none. Undefined where a block has no place in the source. */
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
      if (holdsBlocks(node)) {
        const reading = node.type === "listItem" ? itemReading(numbered) : node.type;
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
            node === nodes[0] && holder?.kind === "listItem"
              ? markerAt(text, holder.at)
              : undefined;
          if (head !== undefined && start === head.wordsStart) {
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

/** The blocks of `blocks`, a reading of `text`, by their identity there: a block that holds others
 *  by where it starts (`holders`), any other block by the line it starts on (`leaves`), as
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

/** Where the blocks of a text before a key stand in the text the key writes (`blockImages`): the
 *  identities of the blocks of that text (`identities`), the block of it that starts where a
 *  block's identity goes (`startsAt`), and a block's image in a holder (`image`). */
export interface BlockImages {
  readonly holders: Map<number, ReadBlock>;
  readonly leaves: Map<number, ReadBlock>;
  readonly quotes: ReadBlock[];
  readonly startsAt: (block: ReadBlock) => ReadBlock | undefined;
  readonly image: (block: ReadBlock, holder: ReadBlock | undefined) => ReadBlock | undefined;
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
): BlockImages {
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
type Placement =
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
 *  where it reads as `reading`, as the block did where none is given, and stands right in
 *  `holder`. */
function readPlan(text: string, edits: readonly SourceEdit[]) {
  const before = outline(text);
  if (before === undefined) return undefined;
  const written = editedText(text, edits);
  const after = outline(written);
  if (after === undefined) return undefined;
  const place = placeAfter(edits);
  const { image, startsAt } = blockImages(written, after, place);
  const match = (block: ReadBlock, holder: ReadBlock | undefined, reading = block.reading) => {
    const found = image(block, holder);
    if (found === undefined || found.reading !== reading || found.holder !== holder) {
      return undefined;
    }
    return found;
  };
  return { after, before, match, place, startsAt, written };
}

/** Whether Dispatch's reading (`micromarkBlocks`) of `written`, which a key's plan writes from
 *  `text`, reads each block of `before`, the box's reading of `text`, that `moves`, and each block
 *  such a block holds, at its image in the box's reading of `written` (`images`) as it read it in
 *  `text`: the same reading, but an item's kind, which the marker the plan writes for it gives
 *  (`markers`), and right in the image's holder where Dispatch and the box agreed on its holder
 *  before the key. A block Dispatch read nowhere before is not compared. Dispatch may lose, as
 *  words of the item above or of an item it finds on the same line, an item on a line of only
 *  markers that the box reads as a chain of items ending in an empty item that holds nothing on
 *  that line (`chainLine`), and a numbered item past 1 that the plan puts into a list right after
 *  such an empty item (`into`) or that the empty item holds in its sublist, as Markdown reads them
 *  until words are typed there; a single `-` there it reads as the underline of a heading of the
 *  words above. The paragraph those words end may then read longer by that line and the lines that
 *  go on lazily after it, or as a heading of the same words. Any other block such an item holds on
 *  its own lines goes right into the item that holds those words, as the same kind of block. Any
 *  other change the plan makes to Dispatch's reading of a block it moves is refused. A block
 *  outside the move that Dispatch read as the box did before the key, in the same holder, must
 *  read the same after it, in that holder, but for those losses; one Dispatch read otherwise
 *  before is not compared. */
function keepsDispatchReading(
  text: string,
  written: string,
  before: readonly ReadBlock[],
  after: readonly ReadBlock[],
  images: ReadonlyMap<ReadBlock, ReadBlock>,
  into: ReadonlySet<ReadBlock>,
  moves: (block: ReadBlock) => boolean,
  markers: ReadonlyMap<number, string | undefined>
): boolean {
  const then = outline(text, micromarkBlocks(text));
  const now = outline(written, micromarkBlocks(written));
  if (then === undefined || now === undefined) return false;
  const was = identities(text, then);
  const is = identities(written, now);
  // A line of only markers that the box reads as a chain of items ending in an empty item, one
  // that holds no other block on that line, as CommonMark reads such a line at the start of a
  // block.
  const chainLine = (line: number) => {
    const on = after.filter((block) => lineStart(written, block.at) === line);
    const last = on.at(-1);
    return (
      last !== undefined &&
      on.every((block) => block.kind === "listItem") &&
      !after.some((block) => block.holder === last && lineStart(written, block.at) === line)
    );
  };
  const onChain = (item: ReadBlock) =>
    item.kind === "listItem" && chainLine(lineStart(written, item.at));
  const readsItem = (item: ReadBlock) => is.holders.get(item.at)?.kind === "listItem";
  const pastOne = (item: ReadBlock) => {
    const number = /^\d+/.exec(markerAt(written, item.at)?.token ?? "")?.[0];
    return number !== undefined && Number(number) !== 1;
  };
  // Whether the item before `item` in its list is an empty item on a chain line that Dispatch
  // reads as words, so that Dispatch reads `item`, numbered past 1, as more of them.
  const afterChain = (item: ReadBlock) => {
    const previous = after
      .filter(
        (block) =>
          block.kind === "listItem" &&
          block.holder === item.holder &&
          block.list === item.list &&
          block.at < item.at
      )
      .at(-1);
    return (
      previous !== undefined &&
      onChain(previous) &&
      !readsItem(previous) &&
      !after.some((block) => block.holder === previous)
    );
  };
  const asWords = (image: ReadBlock): boolean => {
    if (image.kind !== "listItem" || readsItem(image)) return false;
    if (onChain(image)) return true;
    if (!pastOne(image)) return false;
    if (image.holder !== undefined && lost(image.holder)) {
      const owner = joins(image.holder);
      return owner !== undefined && joins(image) === owner;
    }
    return into.has(image) && afterChain(image);
  };
  const lost = (image: ReadBlock): boolean =>
    asWords(image) ||
    (image.holder !== undefined &&
      lineStart(written, image.holder.at) === lineStart(written, image.at) &&
      lost(image.holder));
  // The holder of the words Dispatch reads a lost item's marker as, which then takes what the
  // item holds on its own lines.
  const joins = (item: ReadBlock) =>
    now.find((words) => !words.holds && words.at <= item.at && item.at <= words.end)?.holder;
  // The lines of a paragraph that goes on lazily after a line of only markers join the words
  // Dispatch reads those markers as, which then hold every word of it. Any other block that joins
  // them, as a table, is no such paragraph and is refused.
  const absorbed = (image: ReadBlock) =>
    image.kind === "paragraph" &&
    now.some((words) => {
      if (words.kind !== "paragraph" || words.at >= image.at || image.at >= words.end) return false;
      if (!(words.words ?? "").endsWith(image.words ?? "")) return false;
      for (let at = lineStart(written, words.at); at < image.at; ) {
        if (chainLine(at)) return true;
        at = written.indexOf("\n", at) + 1;
        if (at === 0) break;
      }
      return false;
    });
  for (const block of before) {
    const image = images.get(block);
    if (image === undefined || lost(image)) continue;
    const read = block.holds
      ? was.holders.get(block.at)
      : was.leaves.get(lineStart(text, block.at));
    if (read === undefined) continue;
    const outside = !moves(block);
    if (outside && (read.reading !== block.reading || read.holder?.at !== block.holder?.at)) {
      continue;
    }
    const kept = image.holds
      ? is.holders.get(image.at)
      : is.leaves.get(lineStart(written, image.at));
    if (kept === undefined) {
      if (absorbed(image)) continue;
      return false;
    }
    // A block a lost item holds on its own lines may keep, as its own, blanks that stood before
    // that item's content column.
    if (image.holder !== undefined && lost(image.holder)) {
      const owner = joins(image.holder);
      if (owner === undefined || kept.holder?.at !== owner.at || kept.kind !== image.kind) {
        return false;
      }
      continue;
    }
    const marker = block.kind === "listItem" ? markers.get(block.at) : undefined;
    const reading = movedReading(read.reading, marker);
    const below = written.indexOf("\n", image.end) + 1;
    const under = written.slice(below, lineEndAt(written, below));
    const joined =
      read.kind === "paragraph" &&
      below > 0 &&
      chainLine(below) &&
      ((kept.kind === "paragraph" && (kept.words ?? "").startsWith(read.words ?? "")) ||
        (kept.kind === "heading" && kept.words === read.words && /^[ \t>]*-[ \t]*$/.test(under)));
    // A block Dispatch now reads as the box does has lost nothing, whatever it read before.
    if (kept.reading !== reading && kept.reading !== image.reading && !joined) return false;
    const holderImage = (block.holder && images.get(block.holder))?.at;
    if (outside) {
      if (kept.holder?.at !== holderImage) return false;
      continue;
    }
    // An item numbered past 1 right after such an empty item is words to Dispatch before the key
    // as after it: a block the plan puts in it reads, to Dispatch, in the holder it stood in, and
    // that reading has not changed.
    const holder = image.holder;
    const stays =
      holder !== undefined &&
      holder.kind === "listItem" &&
      !readsItem(holder) &&
      pastOne(holder) &&
      afterChain(holder) &&
      kept.holder?.at === holderImage;
    if (read.holder?.at === block.holder?.at && kept.holder?.at !== image.holder?.at && !stays) {
      return false;
    }
  }
  return true;
}

/** Whether each group of items of `before`, a reading of `text` before a key, stands as one list
 *  once the key is made, at their images (`images`), and no two groups stand as one: a group is the
 *  items of one list that stay, with the items the plan moves beside one of them, or the items of
 *  one list that the plan moves into one item (`destinations`). An item the plan writes a marker
 *  for (`markers`) goes in the list that marker puts it in: beside an item, that item's list; into
 *  an item, the list that item ends with where the marker has its bullet or delimiter, as the item
 *  joins it, and otherwise a list of its own with the items the plan moves there with that mark. A
 *  plan that would join a list to the list next to it in the same holder, or split one, reads
 *  otherwise, though every item keeps its holder and its reading. */
function listsKept(
  text: string,
  before: readonly ReadBlock[],
  images: ReadonlyMap<ReadBlock, ReadBlock>,
  destinations: ReadonlyMap<ReadBlock, Destination>,
  markers: ReadonlyMap<number, string | undefined>
): boolean {
  // The block each holder holds last, so the list an item ends with where that block is an item.
  const lastHeld = new Map<ReadBlock, ReadBlock>();
  for (const block of before) if (block.holder !== undefined) lastHeld.set(block.holder, block);
  const groupOf = (block: ReadBlock): string => {
    const to = destinations.get(block);
    if (to === undefined || to.kind === "gone") return `${block.list}`;
    const item = before.find((each) => each.holds && each.at === to.item);
    if (to.kind === "beside") return `${item?.list ?? block.list}`;
    const mark = markers.get(block.at)?.at(-1);
    if (mark === undefined) return `${block.list} into ${to.item}`;
    const last = item === undefined ? undefined : lastHeld.get(item);
    const joins = last?.kind === "listItem" && markerToken(text, last.at)?.at(-1) === mark;
    return joins ? `${last.list}` : `${mark} into ${to.item}`;
  };
  const lists = new Map<string, number>();
  const owners = new Map<number, string>();
  for (const block of before) {
    const image = images.get(block);
    if (block.list === undefined || image === undefined) continue;
    if (image.list === undefined) return false;
    const group = groupOf(block);
    if ((lists.get(group) ?? image.list) !== image.list) return false;
    if ((owners.get(image.list) ?? group) !== group) return false;
    lists.set(group, image.list);
    owners.set(image.list, group);
  }
  return true;
}

/** Whether each item of `before`, a reading of `text`, holds the task state GFM reads at its first
 *  block (`taskState`) at its image (`images`) in `after`, the reading of `written` too, so a move
 *  makes no task's box of words and no words of a task's box. */
function tasksKept(
  text: string,
  written: string,
  before: readonly ReadBlock[],
  after: readonly ReadBlock[],
  images: ReadonlyMap<ReadBlock, ReadBlock>
): boolean {
  const firsts = (blocks: readonly ReadBlock[]) => {
    const first = new Map<ReadBlock, ReadBlock>();
    for (const block of blocks) {
      if (block.holder !== undefined && !first.has(block.holder)) first.set(block.holder, block);
    }
    return first;
  };
  const was = firsts(before);
  const is = firsts(after);
  for (const [block, image] of images) {
    if (block.kind !== "listItem") continue;
    if (taskState(text, was.get(block)) !== taskState(written, is.get(image))) return false;
  }
  return true;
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
 *  item or a quote, that moved blocks enter or leave does not count as changed for that. An item of
 *  `moved` that the plan writes a marker for reads instead as an item of that marker's kind,
 *  numbered or not, as it takes the kind of the list it goes in; every item stands in one list
 *  with the items it goes with, and with no other item (`listsKept`): the items of its list that
 *  stay, where it stays, those of the list of the item it goes beside, those of its list that go
 *  into the same item, or, for an item the plan writes a marker for that goes into one, those of
 *  the list its marker joins there. Each item holds the task state GFM reads (`tasksKept`). Each
 *  block of `moved`, which the plan names by where it starts before the key, as an item does and
 *  each of its blocks, stands where the plan puts it instead (`Destination`), one level from where
 *  it stood: out of the item that held it, or into an item that stood beside it; where it goes, it
 *  is no block, nor is any block it holds, as a task's box that goes with its marker. No two
 *  blocks may stand as one, and no block may stand where none stood: each block of the new text is
 *  one block of the text before. False where any block reads otherwise, where the key changes
 *  nothing: this is the key's whole guard of what it writes, so a plan moves no line of a block
 *  outside the items and blocks it moves to keep it in place. The writing of a moved item's own
 *  marker line that a key makes after its plan, as the space after a bare marker or a task's box
 *  (`spaceAfterMarker` in `textarea-list-tab.ts`), is no move and is not read here. Dispatch's
 *  reading of each block the plan moves must not change but as an empty item on a line of only
 *  markers under an item's words is lost to those words (`keepsDispatchReading`). */
export function readsBack(
  text: string,
  edits: readonly SourceEdit[],
  moved: readonly MovedBlock[]
): boolean {
  const plan = readPlan(text, edits);
  if (plan === undefined) return false;
  const { after, before, match, startsAt, written } = plan;
  const destinations = destinationsOf(before, moved);
  if (destinations === undefined) return false;
  const markers = new Map(moved.map((block) => [block.at, block.marker]));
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
    const marker = block.kind === "listItem" ? markers.get(block.at) : undefined;
    const found = match(block, expected, movedReading(block.reading, marker));
    if (found === undefined || taken.has(found)) return false;
    images.set(block, found);
    taken.add(found);
  }
  if (taken.size !== after.length) return false;
  if (!listsKept(text, before, images, destinations, markers)) return false;
  if (!tasksKept(text, written, before, after, images)) return false;
  const moves = (block: ReadBlock): boolean =>
    destinations.has(block) || (block.holder !== undefined && moves(block.holder));
  const into = new Set<ReadBlock>();
  for (const [block, to] of destinations) {
    const image = images.get(block);
    if (to.kind === "into" && image !== undefined) into.add(image);
  }
  return keepsDispatchReading(text, written, before, after, images, into, moves, markers);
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
