import { fromMarkdown } from "mdast-util-from-markdown";

import {
  type Block,
  contentIndent,
  endingParagraph,
  fits,
  followsParagraph,
  holdsBoxOrNothing,
  holdsWords,
  type Item,
  indentation,
  interruptsParagraph,
  type LineItem,
  type List,
  type ListMarker,
  lineContinuesParagraph,
  lineEndAt,
  lineParagraph,
  lineStart,
  marker,
  markerLineBox,
  markerWidth,
  nextMarker,
  openingWords,
  type PlacedList,
  quotedBlankLine,
  type SourceEdit,
  sameList,
  selectionMarker,
  TABLES,
} from "./textarea-list-source";

/**
 * The item moves both keys plan with: the re-indent of an item's lines (`shiftLines`,
 * `moveItem`), how an item put right under a paragraph line is written there (`itemOpening`), the
 * later items and blocks kept out of the item a key puts right before them (`keepItemsOut`,
 * `shiftBlocksOut`, `keepLinesOut`), the blank lines that go where a key
 * puts more into an empty item (`blanksAfterEmptyItem`), Tab and Shift+Tab on one item
 * (`itemTabEdit`), the lift of items out of their list (`liftItems`), and the one edit that makes
 * many source changes (`joinEdits`). Tab and Shift+Tab
 * over a caret or a selection plan with them in `textarea-list-tab.ts`, and the newline key in
 * `textarea-list-newline.ts`. Reading the source they change is `textarea-list-source.ts`'s.
 */

/** A list key's edit of a box's text: `replacement` for `start`..`end`, and where an offset of the
 *  old text stands in the new one. */
export interface ListTabEdit {
  readonly start: number;
  readonly end: number;
  readonly replacement: string;
  readonly map: (position: number) => number;
}

/** Whether `edit` leaves the text as it was: it puts nothing in place of nothing. */
export function changesNothing(edit: ListTabEdit): boolean {
  return edit.start === edit.end && edit.replacement === "";
}

/** Moves each line with words of `text` from `start` to `end`, inside `quotes` quotes, by `shift`
 *  columns, and left by up to `excess` more, as far as `column` and no further, adding the changes
 *  to `edits`. Where `anew`, each such line that has an indent gets an edit even where it stays
 *  where it stood: the plan of a Tab or Shift+Tab over a selection drops an edit of `keepLinesOut`
 *  that a later edit overlaps (`keepOut` in `selectionTabEdit`), which writes that line anew where
 *  it then stands, and there `keepLinesOut` moves lines left only, so it edits no line without an
 *  indent. */
export function shiftLines(
  text: string,
  start: number,
  end: number,
  shift: number,
  quotes: number,
  edits: SourceEdit[],
  excess = 0,
  column = 0,
  anew = false
): void {
  if (shift === 0 && excess === 0 && !anew) return;
  let lineStart = start;
  for (const source of text.slice(start, end).split("\n")) {
    const at = lineStart;
    lineStart += source.length + 1;
    const indent = indentation(source, quotes);
    // A CR can end a source line; Unicode spaces on that line are content, not Markdown blanks.
    if (/^[ \t]*\r?$/.test(source.slice(indent.indentEnd))) continue;
    const left = Math.min(excess, Math.max(0, indent.indent - column));
    const width = Math.max(0, indent.indent + shift - left);
    const extra = indent.needsQuoteSpace && width > 0 ? 1 : 0;
    const spaces = " ".repeat(width + extra);
    const written = source.slice(indent.prefixEnd, indent.indentEnd);
    if (written !== spaces || (anew && written !== "")) {
      edits.push({ end: at + indent.indentEnd, start: at + indent.prefixEnd, text: spaces });
    }
  }
}

/** How an item that Tab or Shift+Tab puts right under a paragraph line is written there, where its
 *  marker line holds nothing but its marker and a task's box (`itemOpening`): `join` puts the
 *  item's first block's first line on the marker line with `edits`, the last of which ends right
 *  before that line's words or inner marker, and `blank` keeps the marker line and puts a blank
 *  line before it. */
export type Opening =
  | { readonly kind: "join"; readonly edits: readonly SourceEdit[] }
  | { readonly kind: "blank" };

/** What the marker line of `item`, whose marker `head` reads, holds once its first block goes on
 *  it (`itemOpening`): the edits that put that block's first line there, after the marker or the
 *  box and one space, or `words` where the line already holds the item's words, `empty` where the
 *  item holds nothing more, and `blank` where the block cannot go there. A list goes there where it
 *  can interrupt a paragraph, a bullet list or one numbered from 1, and its first item's line then
 *  holds words, its own or those its first block puts there in turn; its marker keeps its column
 *  past the item's content column. Over another block, a box alone is the words CommonMark reads. */
function markerLineOpening(
  text: string,
  item: Item,
  head: ListMarker,
  quotes: number,
  original: (offset: number) => number
): readonly SourceEdit[] | "words" | "empty" | "blank" {
  if (!holdsBoxOrNothing(text, head)) return "words";
  const words = head.at + head.token.length + head.padding.length;
  const opening = openingWords(text, item, head, original);
  // The marker's padding, or the blanks after a box, become one space, and the line break and
  // the next line's quotes and indent go.
  const put = (padding: number, end: number, blanks = " "): SourceEdit[] => [
    { end: head.end, start: padding, text: blanks },
    { end, start: head.end, text: "" },
  ];
  if (words < head.end) return opening === undefined ? "words" : put(words + "[ ]".length, opening);
  const markerEnd = head.at + head.token.length;
  if (opening !== undefined) return put(markerEnd, opening);
  const first = item.children[0];
  const start = first?.position?.start.offset;
  if (start === undefined || original(start) <= head.end) return "empty";
  if (first.type !== "list") return "blank";
  const inner = first.children[0];
  const innerHead = inner === undefined ? undefined : marker(text, inner, quotes, original);
  if (innerHead === undefined || !/^(?:[-+*]|1[.)])$/.test(innerHead.token)) return "blank";
  const rest = markerLineOpening(text, inner, innerHead, quotes, original);
  if (rest === "empty" || rest === "blank") return "blank";
  const past = Math.max(0, innerHead.indent - contentIndent(head));
  const own = put(markerEnd, innerHead.at, " ".repeat(1 + past));
  return rest === "words" ? own : [...own, ...rest];
}

/** How the item whose marker `head` reads is written where its line opens right after a paragraph
 *  that ends at `paragraphEnd` (`followsParagraph`), as the Proof editor writes it there, where its
 *  marker line holds nothing but its marker and a task's box: such a marker cannot open an item
 *  after a paragraph line, since CommonMark reads it as more of the paragraph's words, or `-` as a
 *  setext underline that makes them a heading. Where the item opens with a paragraph on the next
 *  line, or with a list that can go on the marker line, `join` puts that block's first line there
 *  (`- more`, `- [ ] more`, `- - kid`): the line break and the next line's indent go, and its
 *  first edit ends at the marker line's end, which then stands right before the words or the
 *  inner marker. Before any other block, as code, a quote or a heading, `blank` puts a blank line
 *  before the marker line, as the editor writes code and a quote there: on the marker line, a
 *  heading would leave no place for the words a person types into the item's empty first
 *  paragraph, which the editor holds before the heading, and the editor writes it there only while
 *  that paragraph is empty. Undefined where the line opens right after no paragraph, where the
 *  item holds nothing more, which Tab leaves with no blank line before it, as the box writes such
 *  an empty item, for a box alone over another block, which CommonMark reads as words, and for a
 *  marker after another on its line. `original` maps an offset of the source `item` was parsed
 *  from onto `text`. */
export function itemOpening(
  text: string,
  item: Item,
  head: ListMarker,
  paragraphEnd: number | undefined,
  quotes: number,
  original: (offset: number) => number
): Opening | undefined {
  if (head.split !== undefined || !followsParagraph(text, head, paragraphEnd)) return undefined;
  const line = markerLineOpening(text, item, head, quotes, original);
  if (line === "words" || line === "empty") return undefined;
  if (line === "blank") return { kind: "blank" };
  return { edits: line, kind: "join" };
}

/** Re-indents the source lines of `item`, whose marker `head` reads: its marker line by `by`, with
 *  `token` as its marker, and each later line with words by as far as the item's content moves.
 *  Where the item lands right under a paragraph line, `opening` writes its marker line as the
 *  Proof editor writes it there (`itemOpening`). Where `anew`, each line it moves gets an edit even
 *  where it stays where it stood (`shiftLines`). Adds the changes to `edits` and returns the column
 *  the item's content then starts at and where the item ends. `original` maps an offset of the
 *  source `item` was parsed from onto `text`. */
export function moveItem(
  text: string,
  item: Item,
  head: ListMarker,
  by: number,
  token: string,
  quotes: number,
  original: (offset: number) => number,
  edits: SourceEdit[],
  opening?: Opening,
  anew = false
): { readonly column: number; readonly end: number } | undefined {
  const itemEnd = item.position?.end.offset;
  if (itemEnd === undefined) return undefined;
  const end = original(itemEnd);
  const nextIndent = head.indent + by;
  const nextBase = head.baseColumn + (head.needsQuoteSpace && nextIndent > 0 ? 1 : 0);
  const nextWidth = markerWidth(token, head.padding, nextBase + nextIndent);
  if (head.split !== undefined) {
    edits.push({
      end: head.at,
      start: head.split.start,
      text: `\n${head.split.prefix}${" ".repeat(nextIndent)}`,
    });
  } else {
    const markerLineStart = head.at - head.indentEnd;
    if (opening?.kind === "blank") {
      const blank = quotedBlankLine(text, markerLineStart, head);
      edits.push({ end: markerLineStart, start: markerLineStart, text: blank });
    }
    shiftLines(text, markerLineStart, head.end, by, quotes, edits, 0, 0, anew);
  }
  if (token !== head.token) {
    edits.push({ end: head.at + head.token.length, start: head.at, text: token });
  }
  // The lines the opening puts on the marker line take no indent of their own: its last edit ends
  // right before the words or the inner marker it puts there.
  let rest = head.end;
  if (opening?.kind === "join") {
    edits.push(...opening.edits);
    rest = lineEndAt(text, opening.edits[opening.edits.length - 1].end);
  }
  const continuationShift = nextIndent + nextWidth - head.indent - head.width;
  shiftLines(text, rest, end, continuationShift, quotes, edits, 0, 0, anew);
  return { column: nextBase + nextIndent + nextWidth, end };
}

/** Lines of a block that a move takes left together (`blockRuns`): from `start` to `end`, left by
 *  up to `excess` columns. */
interface BlockRun {
  readonly start: number;
  readonly end: number;
  readonly excess: number;
}

/** The runs of the lines of `block`, from `start`, where its first line starts, to `end`, that a
 *  move left by up to `excess` columns, as far as `column` and no further, takes together: each
 *  item of a list with its lines, by as far as its own marker can go, so they keep their place in
 *  it, and any other block whole. Undefined where an item's marker cannot be read. */
function blockRuns(
  text: string,
  block: Block,
  start: number,
  end: number,
  excess: number,
  column: number,
  quotes: number,
  original: (offset: number) => number
): readonly BlockRun[] | undefined {
  if (block.type !== "list") return [{ end, excess, start }];
  const heads: ListMarker[] = [];
  for (const item of block.children) {
    const head = marker(text, item, quotes, original);
    if (head === undefined) return undefined;
    heads.push(head);
  }
  return heads.map((head, index) => {
    const next = heads[index + 1];
    return {
      end: next === undefined ? end : next.at - next.indentEnd,
      excess: Math.min(excess, Math.max(0, head.indent - column)),
      start: head.at - head.indentEnd,
    };
  });
}

/** How CommonMark, with GFM's tables (`TABLES`), reads `lines`, lines of a block inside `quotes`
 *  quotes, as a text of their own, wherever each block stands in it: each line from `column`, the
 *  column the blocks around it start at, on, and a line left of that column, as a paragraph's lazy
 *  line, from its first character that is no space or tab. */
function blockReading(lines: string, quotes: number, column: number): string {
  const source = lines
    .split("\n")
    .map((line) => {
      const { indent, indentEnd } = indentation(line, quotes);
      const rest = line.slice(indentEnd);
      return /^\r?$/.test(rest) ? "" : `${" ".repeat(Math.max(0, indent - column))}${rest}`;
    })
    .join("\n");
  return JSON.stringify(fromMarkdown(source, TABLES).children, (key, value) =>
    key === "position" ? undefined : value
  );
}

/** Moves `runs`, the lines of a block inside `quotes` quotes, from the first run's start to the
 *  last run's end, by `shift` columns, each run left by up to its `excess` more, as far as
 *  `column` and no further (`shiftLines`), only where the block then reads as it did, its lines
 *  read from `column` on (`blockReading`). A line written left of where the block's first line
 *  stands so moves less than that line, or not at all, and keeps the place CommonMark gave it: the
 *  code and the closing fence of fenced code written left of its opening fence, a later line of a
 *  quote, and an item of a list written left of its first item, with its own lines (`blockRuns`).
 *  Where `anew`, each line it moves is written anew (`shiftLines`). Only the lines from `from` on
 *  move, where the caller writes those before it. Adds the changes to `edits` and returns whether
 *  the block reads as it did, false with no change added where it would not. */
function moveBlock(
  text: string,
  runs: readonly BlockRun[],
  shift: number,
  column: number,
  quotes: number,
  edits: SourceEdit[],
  anew = false,
  from = 0
): boolean {
  const start = runs[0].start;
  const end = runs[runs.length - 1].end;
  // The block's lines as the move leaves them against `column`, apart from `shift`.
  const moves: SourceEdit[] = [];
  for (const run of runs) {
    shiftLines(text, run.start, run.end, 0, quotes, moves, run.excess, column);
  }
  const before = blockReading(text.slice(start, end), quotes, column);
  const after = joinEdits(text, start, end, moves).replacement;
  if (blockReading(after, quotes, column) !== before) return false;
  for (const run of runs) {
    const at = Math.max(run.start, from);
    shiftLines(text, at, run.end, shift, quotes, edits, run.excess, column, anew);
  }
  return true;
}

/** Moves the blocks `after`, which follow a list in the blocks that hold it, left to `container`,
 *  the column the content of those blocks starts at: each block, from the first on, that starts at
 *  `column` or further right. Where a key makes the item whose content starts at `column` the
 *  list's last, as when it puts the last item in that item's sublist, CommonMark would read such a
 *  block as more of that item, though a blank line comes before it. Before the key it read the
 *  block as one of its own, since the list's last item held none of it: an empty item whose marker
 *  line a blank line follows holds nothing more, as an item may begin with one blank line only.
 *  The Proof editor keeps the block so. Each later line of the block moves as far as its first
 *  line, but no line moves left of `container`, and an item of a list moves only as far as its
 *  own marker can, with its lines (`moveBlock`), so each line keeps its place in the block. Where
 *  no change of the block's leading spaces keeps it reading as it did, the answer is false, where
 *  the key changes nothing: indented code cannot stay indented code there, as it would need an
 *  indent past the item's content column, which puts it in the item. A block that is no list, once
 *  at `container`, closes the item before it, so the blocks after it stay as they are, where
 *  CommonMark read them. A list moved to `container` closes that item too, but can take a later
 *  block into its own last item: after it, a later block moves where it starts at that item's new
 *  content column or further right, and only there, whether left or right of `column`. The first
 *  block that neither rule moves closes the item before it, so it and the blocks after it stay as
 *  they are, as does a block in `moved`, which a move before this one put at `container`, where it
 *  closes that item too. `shift` is the columns the lines of the blocks that hold `after` move by
 *  apart from this move (`selectionTabEdit`, `liftItems`): `column` and `container` are read
 *  against where those lines stand in `text`, and each move here adds to `shift` and, where it is
 *  not 0, writes each line it moves anew, so another edit of the line gives way (`shiftLines`).
 *  Where `moved` is given, it gets each block moved, with the columns its first line moves by from
 *  where it stands in `text`, and each item of a list moved, with the columns its own lines move
 *  by, which a move inside the block or the item adds to its own: the plan of a Tab or Shift+Tab
 *  over a selection gives it, and moves an item of such a list from where that item then stands
 *  (`selectionTabEdit`, `keepItemsOut`). Adds the changes to `edits` and returns where the last
 *  block it moves ends. */
function shiftBlocksOut(
  text: string,
  after: readonly Block[],
  column: number,
  container: number,
  quotes: number,
  original: (offset: number) => number,
  edits: SourceEdit[],
  shift: number,
  moved?: Map<Block, number>
): number | false | undefined {
  let end: number | undefined;
  // A block that starts at `limit` or further right would go on with the item before it.
  let limit = column;
  for (const block of after) {
    const start = block.position?.start.offset;
    const blockEnd = block.position?.end.offset;
    if (start === undefined || blockEnd === undefined || moved?.has(block)) break;
    const from = lineStart(text, original(start));
    const { indent } = indentation(text.slice(from, lineEndAt(text, from)), quotes);
    if (indent < limit) break;
    const to = original(blockEnd);
    const excess = indent - container;
    const runs = blockRuns(text, block, from, to, excess, container, quotes, original);
    if (runs === undefined) return false;
    if (!moveBlock(text, runs, shift, container, quotes, edits, shift !== 0)) return false;
    moved?.set(block, shift - excess);
    end = to;
    if (block.type !== "list") break;
    for (const [index, item] of block.children.entries()) {
      moved?.set(item, shift - runs[index].excess);
    }
    const last = block.children.at(-1);
    const lastHead = last === undefined ? undefined : selectionMarker(text, last, quotes, original);
    const lastExcess = runs.at(-1)?.excess ?? excess;
    if (lastHead !== undefined) limit = contentIndent(lastHead) - lastExcess;
  }
  return end;
}

/** The edit that takes out the blank lines between the marker line of an empty item, whose marker
 *  `head` reads, and the line that starts at `next`, where a key puts what stands from that line
 *  on into that item: CommonMark ends an item that holds nothing at a blank line after its marker
 *  line, as an item may begin with one blank line only, so with those blank lines it would leave
 *  what the key put there out of the item, where the Proof editor stores it in the item. Tab puts
 *  an item into such an item (`itemTabEdit`, `sinkItem` in `textarea-list-tab.ts`), and Shift+Tab
 *  puts the blocks after an empty item it lifts into it (`liftItems`). Undefined where no blank
 *  line comes between. */
export function blanksAfterEmptyItem(
  text: string,
  head: ListMarker,
  next: number
): SourceEdit | undefined {
  const lineBreak = text.indexOf("\n", head.end);
  return lineBreak !== -1 && lineBreak < next - 1
    ? { end: next - 1, start: lineBreak, text: "" }
    : undefined;
}

/** Moves the items of `list` from `index` on to `container`, each with its lines (`moveItem`),
 *  where it starts at `column` or further right. Where a key puts an item whose content starts at
 *  `column` right before them, as Tab puts the item before them in the sublist of the item before
 *  it, or Shift+Tab lifts an item out of that item, CommonMark would read such an item as more of
 *  that item, where before the key it read it as an item of `list`: one written further in than
 *  the item before it, after an empty item that a blank line closes or after an item whose content
 *  starts further right. The Proof editor keeps it where it stood. Only its leading spaces change,
 *  and those of its lines. Each item moved brings the limit to its own new content column, so a
 *  later item it would take in moves too; the first item left of the limit stays, and so do the
 *  items after it. The columns are read against the indents of `list`'s lines in `text`; where
 *  those lines have already moved by `shift` (`selectionTabEdit`), each move starts from there and
 *  writes each line it moves anew. Where `prior` holds an item of `list`, its lines have moved by
 *  that count instead, as the items of a list `shiftBlocksOut` moved each by its own, so it stands
 *  that much further right or left. Where `shifts` is given, it gets each item moved, with the
 *  columns its lines move by from where they stand in `text`, which a move inside the item adds to
 *  its own (`selectionTabEdit`). Adds the changes to `edits` and returns where the last item it
 *  moves ends, if any, and, where every item from `index` on moves, or none comes after it, the
 *  column the content of the list's last item then starts at, which the blocks after the list must
 *  stay left of (`shiftBlocksOut`). */
function keepItemsOut(
  text: string,
  list: List,
  index: number,
  column: number,
  container: number,
  quotes: number,
  original: (offset: number) => number,
  edits: SourceEdit[],
  shift = 0,
  shifts?: Map<Item, number>,
  prior?: ReadonlyMap<Block, number>
): { readonly end: number | undefined; readonly last: number | undefined } {
  let end: number | undefined;
  let limit = column;
  for (let at = index; at < list.children.length; at++) {
    const item = list.children[at];
    const head = selectionMarker(text, item, quotes, original);
    // The columns the item's lines have moved by.
    const own = prior?.get(item) ?? shift;
    if (head === undefined || head.indent + own - shift < limit) return { end, last: undefined };
    const by = container - head.indent;
    // The item's lines keep their place in it: each moves as far as its marker.
    const moved = moveItem(
      text,
      item,
      head,
      by + shift,
      head.token,
      quotes,
      original,
      edits,
      undefined,
      own !== 0
    );
    if (moved === undefined) return { end, last: undefined };
    shifts?.set(item, by + shift);
    end = moved.end;
    limit = contentIndent(head) + by;
  }
  return { end, last: limit };
}

/** How far the lines `keepLinesOut` moves have already moved, where a move planned before it
 *  moved them (`selectionTabEdit`), and what it records of its own moves. */
interface KeptMoves {
  /** The columns the lines of the list have moved by. */
  readonly listShift?: number;
  /** The columns the lines of the blocks that hold the list, those after it among them, have
   *  moved by. */
  readonly shift?: number;
  /** Gets each item it moves, with the columns its lines then move by from where they stand in
   *  `text` (`keepItemsOut`). */
  readonly items?: Map<Item, number>;
  /** Gets each block after the list it moves, and each item of a list among them, with the
   *  columns its lines then move by from where they stand in `text`, a block's those of its first
   *  line (`shiftBlocksOut`). Each item of the list it holds has moved by its own count, which
   *  `keepItemsOut` moves it from. */
  readonly blocks?: Map<Block, number>;
}

/** Keeps the lines after an item a key moves where CommonMark read them before the key, where the
 *  key puts an item whose content starts at `column` right before them: the items of
 *  `placed.list` from `index` on (`keepItemsOut`) and, where they all move or none comes after the
 *  item, the blocks after that list (`shiftBlocksOut`), each to `container`, the column the blocks
 *  that hold the list start at (`blocksColumn`), undefined where that column cannot be read. Only
 *  their leading spaces change, for Tab, Shift+Tab and the newline key alike, from where `moves`
 *  says they stand. Adds the changes to `edits` and returns where the last line it moves ends, if
 *  any, or false where a line could keep its place only by a change of more than its leading
 *  spaces, where the key changes nothing. */
export function keepLinesOut(
  text: string,
  placed: Pick<PlacedList, "after" | "list">,
  index: number,
  column: number,
  container: number | undefined,
  quotes: number,
  original: (offset: number) => number,
  edits: SourceEdit[],
  moves: KeptMoves = {}
): number | false | undefined {
  if (container === undefined) return undefined;
  const { blocks, items, listShift = 0, shift = 0 } = moves;
  const kept = keepItemsOut(
    text,
    placed.list,
    index,
    column,
    container + shift - listShift,
    quotes,
    original,
    edits,
    listShift,
    items,
    blocks
  );
  if (kept.last === undefined) return kept.end;
  const limit = kept.last + listShift - shift;
  const { after } = placed;
  const end = shiftBlocksOut(text, after, limit, container, quotes, original, edits, shift, blocks);
  if (end === false) return false;
  return end ?? kept.end;
}

/** The column, after `quotes` quotes, where the blocks of `parent`, the item a list stands in,
 *  start (`contentIndent`), 0 for a list in no item, and undefined where `parent`'s marker cannot
 *  be read. */
export function blocksColumn(
  text: string,
  parent: Item | undefined,
  quotes: number,
  original: (offset: number) => number
): number | undefined {
  if (parent === undefined) return 0;
  const head = selectionMarker(text, parent, quotes, original);
  return head === undefined ? undefined : contentIndent(head);
}

/** Whether a numbered item marked `token` that Tab puts in `other`'s sublist joins the numbered
 *  list `other` ends with. Where it does not, it opens a list, which can interrupt `other`'s
 *  paragraph only when it starts at 1. */
export function joinsList(
  text: string,
  other: Item,
  token: string,
  quotes: number,
  original: (offset: number) => number
): boolean {
  const nested = other.children.at(-1);
  const first = nested?.type === "list" ? nested.children[0] : undefined;
  return (
    nested?.type === "list" &&
    nested.ordered === true &&
    first !== undefined &&
    selectionMarker(text, first, quotes, original)?.token.at(-1) === token.at(-1)
  );
}

/** Shift+Tab on the items of `list` at the indexes `lifted`, in order: each moves out to the
 *  marker column of `parent`, the item the list stands in, and the items after it, up to the
 *  next one lifted, move with their subtrees to its content column, so they stay at their level
 *  as its children. Where the first of those items follows the paragraph the lifted item ends
 *  with and its marker line holds nothing but its marker and a task's box, it is written as the
 *  Proof editor writes it there (`itemOpening`): with its first block on its marker line, or with
 *  a blank line before it. Any other such first item whose line holds a marker that cannot
 *  interrupt a paragraph, its own with nothing after it, as an empty item's, or one after it on its
 *  line (`lineContinuesParagraph`), gets a blank line before it, so CommonMark keeps it as an item
 *  and its sublist as a list. Where
 *  the first lifted item's marker follows `parent`'s on their line, as Bravo's in `- - Bravo`, the
 *  lift leaves that line with `parent`'s marker last, after the markers before it, if any, and
 *  with nothing after it; where that line opens right after a paragraph, which ends at
 *  `parentParagraph` (`lineParagraph`), a blank line goes before it too. The blocks `after`,
 *  which follow the list in `parent`'s item, move by as far as the last lifted item's content
 *  column stands from `parent`'s (`contentIndent`), so they stay in the lifted item, where the
 *  Proof editor puts them; where they open with a list on the line right after the paragraph
 *  that item ends with, at the end of the list, and its first item cannot interrupt that
 *  paragraph, a blank line goes before it too, so CommonMark keeps it a list. Where that item
 *  ends the list and holds nothing beyond its marker line, its marker on a line of its own or
 *  after `parent`'s, a blank line after it would end it, empty, and leave the blocks out of the
 *  list: the blank lines between its marker line and the blocks go, so they stay in it
 *  (`blanksAfterEmptyItem`). A task's box alone on that line is words to CommonMark, so no blank
 *  line ends that item: where the blocks stay in it, the blank lines stay too, and keep its empty
 *  first paragraph apart from the blocks, as the Proof editor holds it. Where `apart`, `parent`'s
 *  item, is given, as for the newline key on that item (`emptyItemEdit` in
 *  `textarea-list-newline.ts`), the blocks go in an item of their own
 *  right after it, as the Proof editor's Enter lifts the item and puts its parent's later blocks in
 *  a new item that copies `parent`: its marker is the next of the lifted item's list where that
 *  item goes on `parent`'s list (`sameList`), else the next of `parent`'s (`nextMarker`), and a
 *  paragraph there takes `parent`'s task box as the editor holds one (`markerLineBox`): an empty
 *  task's (`empty`), one that words follow on its line, or `[X]` alone before words that open on
 *  the next line (`openingWords`), the two GFM reads as a task's box. That marker takes the first
 *  block's indent up to `parent`'s content column. Indented code keeps its
 *  blanks past that column after the marker; any other block but a paragraph moves left by them
 *  instead, its later lines as far as that column, so the marker keeps its own padding and the
 *  blocks after it stay in the new item, and a fence's code keeps its own. A later line of that
 *  block written left of its first line moves less, and an item of a list as far as its own marker
 *  can (`moveBlock`); where no such move keeps the block reading as it did, the answer is false,
 *  where the key changes nothing. Where the lifted item
 *  comes after other items of its list, the editor's new item holds an empty item of that list
 *  before the blocks: the new marker line holds the list's first marker after the new marker, and
 *  the blocks, on the lines after it, move by as far as the new item's content column stands from
 *  `parent`'s, so each reads there as it read in `parent`. The blocks the empty item would take
 *  in, from the first on, which start at its content column or further right, move to the new
 *  item's content column instead, where they read the same, as a key keeps the blocks after a list
 *  out of an item it puts right before them (`shiftBlocksOut`), a later block in the last item of a
 *  list moved so included; where no change of a block's leading spaces keeps it reading as it did
 *  there, as indented code, the answer is false, where the key changes nothing. Past item
 *  999999999, which no marker follows,
 *  no new item goes there, and the blocks stay in the lifted item, as Shift+Tab keeps them: the
 *  key still moves the item out.
 *  Where the lifted item goes on `parent`'s list, on a line of its own, the blank lines before it
 *  go too, so no blank line separates it from the item before it. `parentShift` is the columns
 *  `parent`'s lines have already moved by (`selectionTabEdit`): the lifted items go to `parent`'s
 *  marker column where it then stands. Where `anew`, as where the lines of `list` have already
 *  moved, each line the lift moves is written anew from where it stands in `text`, so the edit that
 *  moved it gives way (`shiftLines`). Adds the changes to `edits` and returns where the last line
 *  it moves ends, and the column, its line's quotes counted, where the content of the item that
 *  then comes right before `parent`'s later items starts: the last lifted item, or the item of its
 *  own the blocks after the list go in. */
export function liftItems(
  text: string,
  list: List,
  lifted: readonly number[],
  parent: ListMarker,
  parentParagraph: number | undefined,
  after: readonly Block[],
  quotes: number,
  original: (offset: number) => number,
  edits: SourceEdit[],
  apart?: Item,
  parentShift = 0,
  anew = false
): { readonly column: number; readonly end: number } | false | undefined {
  let column = 0;
  let last = -1;
  let next = 0;
  let end: number | undefined;
  // The last lifted item and its token, where it ends the list, holds nothing beyond its marker
  // line and has blocks after it.
  let empty: { readonly head: ListMarker; readonly token: string } | undefined;
  for (let index = lifted[0]; index < list.children.length; index++) {
    const item = list.children[index];
    const head = selectionMarker(text, item, quotes, original);
    if (head === undefined) return undefined;
    const lifts = index === lifted[next];
    // Proof's lift wraps the remaining siblings in a new sublist under the lifted item.
    // Count that list from 1 so CommonMark does not read it as a lazy continuation.
    const token = last === -1 || !list.ordered ? head.token : `${index - last}${head.token.at(-1)}`;
    const indent = lifts
      ? parent.indent + parentShift
      : column - head.baseColumn - (head.needsQuoteSpace ? 1 : 0);
    if (lifts && index === list.children.length - 1 && after.length > 0 && head.empty) {
      const itemEnd = item.position?.end.offset;
      if (itemEnd !== undefined && original(itemEnd) <= head.end) empty = { head, token };
    }
    if (
      empty !== undefined &&
      apart !== undefined &&
      head.split === undefined &&
      sameList(parent.token, token)
    ) {
      // The blank lines between the line before and the lifted item's line go.
      const markerLineStart = head.at - head.indentEnd;
      let blankStart = markerLineStart;
      while (blankStart > 0 && !holdsWords(text, lineStart(text, blankStart - 1), quotes)) {
        blankStart = lineStart(text, blankStart - 1);
      }
      if (blankStart > 0 && blankStart < markerLineStart) {
        edits.push({ end: markerLineStart - 1, start: blankStart - 1, text: "" });
      }
    }
    // The first adopted item comes right after the lifted item's last paragraph, where one ends
    // it. Where its marker line holds nothing but its marker and box, it goes on as the document
    // editor writes it there (`itemOpening`).
    const paragraphEnd =
      !lifts && index === last + 1 ? endingParagraph(list.children[last], original) : undefined;
    const opening = itemOpening(text, item, head, paragraphEnd, quotes, original);
    // An item the lift leaves with a marker on its line that cannot interrupt the paragraph that
    // line comes right after gets a blank line before that line, as the document editor writes
    // it: the first adopted item, after the lifted item's last paragraph, and `parent`, whose line
    // the split from the lifted item's marker (`selectionMarker`) cuts back to its own marker,
    // which then has nothing after it, after the paragraph that line opens right after. An
    // existing blank line or another last block already keeps them apart.
    const emptied = lifts
      ? head.split !== undefined && followsParagraph(text, parent, parentParagraph)
      : opening === undefined && lineContinuesParagraph(text, head, paragraphEnd);
    if (emptied) {
      // A lifted item that shares `parent`'s line starts on that line too.
      const markerLineStart = head.at - head.indentEnd;
      edits.push({
        end: markerLineStart,
        start: markerLineStart,
        text: quotedBlankLine(text, markerLineStart, head),
      });
    }
    const by = indent - head.indent;
    const moved = moveItem(text, item, head, by, token, quotes, original, edits, opening, anew);
    if (moved === undefined) return undefined;
    if (lifts) {
      column = moved.column;
      last = index;
      next++;
    }
    end = moved.end;
  }
  const first = after[0]?.position?.start.offset;
  const lastBlock = after.at(-1)?.position?.end.offset;
  if (end === undefined) return undefined;
  if (first === undefined || lastBlock === undefined) return { column, end };
  const blocksStart = lineStart(text, original(first));
  const blocksEnd = original(lastBlock);
  let shift = column - (parent.baseColumn + contentIndent(parent));
  let shiftFrom = blocksStart;
  // A list right after the paragraph the last lifted item ends with, where that item ends the
  // list, comes to its content column, where a first item that cannot interrupt the paragraph,
  // an empty one or one numbered other than 1, would be more of the paragraph's words: a blank
  // line goes before it, as the document editor writes it.
  const paragraphEnd =
    last === list.children.length - 1 ? endingParagraph(list.children[last], original) : undefined;
  const firstItem = after[0].type === "list" ? after[0].children[0] : undefined;
  const firstHead =
    firstItem === undefined ? undefined : selectionMarker(text, firstItem, quotes, original);
  const spaced =
    firstHead !== undefined &&
    followsParagraph(text, firstHead, paragraphEnd) &&
    (!interruptsParagraph(firstHead) || lineContinuesParagraph(text, firstHead, paragraphEnd));
  if (spaced) {
    const blank = quotedBlankLine(text, blocksStart, firstHead);
    edits.push({ end: blocksStart, start: blocksStart, text: blank });
  }
  if (empty !== undefined) {
    // The line after the empty item's marker line, where the blank lines after it start.
    const afterEmpty = text.indexOf("\n", empty.head.end) + 1;
    const before = sameList(parent.token, empty.token) ? empty.token : parent.token;
    const token = apart === undefined ? undefined : nextMarker(before);
    // The parent's later items then come right after the new item the blocks go in, whose content
    // starts one column past its marker.
    if (token !== undefined) column = parent.baseColumn + parent.indent + token.length + 1;
    if (token !== undefined && list.children.length > 1) {
      // After other items of its list, the editor's split of the emptied item makes the new item
      // hold an empty item of that list first, then the blocks: it copies the parent and the
      // list, and the list keeps an empty item (ProseMirror's `splitListItem`). The new item's
      // first paragraph is empty, which Markdown cannot write before a later block, so the box
      // writes it as the server does: the new marker and the list's first marker on a line of
      // their own, in place of the blank lines, and the blocks on the lines after it.
      const first = selectionMarker(text, list.children[0], quotes, original);
      if (first === undefined) return undefined;
      const blocksLine = text.slice(blocksStart, lineEndAt(text, blocksStart));
      const blocksIndent = indentation(blocksLine, quotes);
      const prefix = blocksLine.slice(0, blocksIndent.prefixEnd);
      const quoteSpace = blocksIndent.needsQuoteSpace ? " " : "";
      const line = `${prefix}${quoteSpace}${" ".repeat(parent.indent)}${token} ${first.token} \n`;
      edits.push({ end: blocksStart, start: afterEmpty, text: line });
      const content = parent.indent + token.length + 1;
      const by = content - contentIndent(parent);
      // The columns, read against where the blocks stand in `text`, of the empty item's content,
      // which would take in a block there or further right, and of the new item's content.
      const inner = content + first.token.length + 1 - by;
      const container = contentIndent(parent);
      const kept = shiftBlocksOut(text, after, inner, container, quotes, original, edits, by);
      if (kept === false) return false;
      shiftLines(text, kept ?? blocksStart, blocksEnd, by, quotes, edits);
      return { column, end: blocksEnd };
    }
    // The blank lines after the empty item's marker line go, but where the blocks stay in an
    // empty task: its box is words to CommonMark, so no blank line ends it, and the blank lines
    // keep its empty first paragraph apart from the blocks.
    const emptyWords = empty.head.at + empty.head.token.length + empty.head.padding.length;
    const blanks =
      token === undefined && emptyWords < empty.head.end
        ? undefined
        : blanksAfterEmptyItem(text, empty.head, blocksStart);
    if (blanks !== undefined) edits.push(blanks);
    if (token !== undefined) {
      const paragraph = after[0].type === "paragraph";
      // A paragraph in the new item, which copies `parent`, takes `parent`'s task box as the
      // editor holds one (`markerLineBox`): an empty task's, one that words follow on its line, or
      // `[X]` alone before words that open on the next line, which GFM reads as a checked task's
      // box (`openingWords`).
      const wordsBelow =
        apart !== undefined && openingWords(text, apart, parent, original) !== undefined;
      const parentBox = markerLineBox(text, parent, wordsBelow);
      const box = paragraph && parentBox !== undefined ? `${parentBox.slice(0, 3)} ` : "";
      const lineEnd = text.indexOf("\n", blocksStart);
      const line = text.slice(blocksStart, lineEnd === -1 ? text.length : lineEnd);
      const blocksIndent = indentation(line, quotes);
      // Indented code keeps its blanks past `parent`'s content column after the marker. Any other
      // block but a paragraph moves left by them, its later lines as far as that column, so the
      // marker keeps its own padding, the blocks after it stay in the new item, and a fence's code
      // keeps its own; a later line written left of the first moves less (`moveBlock`).
      const past = paragraph ? 0 : Math.max(0, blocksIndent.indent - contentIndent(parent));
      const excess = past < 4 ? past : 0;
      // The first block's line takes the new item's marker in place of its indent, and the
      // blocks move to that item's content column.
      const quoteSpace = blocksIndent.needsQuoteSpace ? " " : "";
      edits.push({
        end: blocksStart + blocksIndent.indentEnd,
        start: blocksStart + blocksIndent.prefixEnd,
        text: `${quoteSpace}${" ".repeat(parent.indent)}${token} ${box}${" ".repeat(past - excess)}`,
      });
      // A thematic break written with the new marker's own character would join the marker as
      // one longer break, ending the list: it is written with underscores instead, which no
      // marker uses, so it stays a break in the new item.
      const breakStart = blocksStart + blocksIndent.indentEnd;
      if (after[0].type === "thematicBreak" && text[breakStart] === token) {
        edits.push({ end: lineEnd === -1 ? text.length : lineEnd, start: breakStart, text: "___" });
      }
      shift = parent.indent + token.length + 1 - contentIndent(parent);
      shiftFrom = lineEnd + 1;
      if (excess > 0 && shiftFrom > 0) {
        const blockEnd = original(after[0].position?.end.offset ?? lastBlock);
        const content = contentIndent(parent);
        const runs = blockRuns(
          text,
          after[0],
          blocksStart,
          blockEnd,
          excess,
          content,
          quotes,
          original
        );
        if (runs === undefined) return undefined;
        if (!moveBlock(text, runs, shift, content, quotes, edits, anew, shiftFrom)) return false;
        shiftFrom = blockEnd;
      }
    }
  }
  if ((shift !== 0 || anew) && shiftFrom > 0) {
    shiftLines(text, shiftFrom, blocksEnd, shift, quotes, edits, 0, 0, anew);
  }
  return { column, end: empty === undefined && shift === 0 && !anew && !spaced ? end : blocksEnd };
}

/** The edit that makes `edits`, in order of `start` and apart, to `text` from `start` to `end`. */
export function joinEdits(
  text: string,
  start: number,
  end: number,
  edits: readonly SourceEdit[]
): ListTabEdit {
  const pieces: string[] = [];
  let copied = start;
  for (const edit of edits) {
    pieces.push(text.slice(copied, edit.start), edit.text);
    copied = edit.end;
  }
  pieces.push(text.slice(copied, end));
  const replacement = pieces.join("");
  const map = (position: number) => {
    let shift = 0;
    for (const edit of edits) {
      if (position < edit.start) break;
      if (position <= edit.end) {
        const offset =
          position === edit.end
            ? edit.text.length
            : Math.min(position - edit.start, edit.text.length);
        return edit.start + shift + offset;
      }
      shift += edit.text.length - (edit.end - edit.start);
    }
    return position + shift;
  };
  return { end, map, replacement, start };
}

/** The edit Tab, or Shift+Tab where `outdent`, makes for the item `found` whose own line starts at
 *  `start`. The item, and the item it moves by, can be one whose marker follows another's on its
 *  line (`selectionMarker`); Shift+Tab on such an item reads the paragraph, if any, that its line
 *  opens right after (`lineParagraph`, `liftItems`). Where `apart`, as for the newline key on an
 *  empty last item (`emptyItemEdit` in `textarea-list-newline.ts`), Shift+Tab puts the parent's
 *  blocks after the item's list in an item of their own after it (`liftItems`). Tab puts an item
 *  that lands right under the paragraph the item before it ends with as the Proof editor writes it
 *  there (`itemOpening`). Where Tab puts the item into an empty item that holds nothing, after
 *  blank lines that end that item in CommonMark, those blank lines go, as the editor stores the
 *  item there (`blanksAfterEmptyItem`), also where the item already stands at that item's content
 *  column. Either key keeps the lines after the item it moves out of the item it
 *  then comes right after, where CommonMark read them before the key (`keepLinesOut`): Tab the
 *  later items of the item's list and, where those all move or none comes after it, the blocks
 *  after the list; Shift+Tab the later items of the parent's list and the blocks after that list,
 *  out of the item that then comes right before them: the lifted item or, where `apart` puts the
 *  parent's blocks in an item of their own, that item. Where no change of a line's leading spaces
 *  keeps it there, the key changes nothing, as on the first item of a list, and so where `apart`
 *  can keep the blocks it puts in an item of their own only so (`liftItems`). The changes are made
 *  in order of where they start, as a lift can take out the lines before a line it puts a blank
 *  line before. */
export function itemTabEdit(
  text: string,
  start: number,
  { found, original }: LineItem,
  outdent: boolean,
  apart = false
): ListTabEdit | undefined {
  const quotes = found.quotes;
  const current = selectionMarker(text, found.item, quotes);
  if (current === undefined) return undefined;
  const unchanged = { end: start, map: (position: number) => position, replacement: "", start };
  const otherItem = outdent ? found.parent : found.previous;
  if (otherItem === undefined) return unchanged;
  const other = selectionMarker(text, otherItem, quotes);
  if (other === undefined) return unchanged;
  const by = outdent ? other.indent - current.indent : other.indent + other.width - current.indent;
  // Tab into an empty item takes out the blank lines that end that item before `found.item`.
  const blanks =
    outdent || otherItem.children.length > 0 ? undefined : blanksAfterEmptyItem(text, other, start);
  if (by === 0 && blanks === undefined) return unchanged;

  const edits: SourceEdit[] = blanks === undefined ? [] : [blanks];
  if (outdent) {
    const index = found.list.children.indexOf(found.item);
    const blocks = otherItem.children;
    const after = blocks.slice(blocks.indexOf(found.list) + 1);
    const lift = liftItems(
      text,
      found.list,
      [index],
      other,
      lineParagraph(found, original),
      after,
      quotes,
      original,
      edits,
      apart ? otherItem : undefined
    );
    if (lift === undefined) return undefined;
    if (lift === false) return unchanged;
    // The lifted item, or the item the parent's blocks go in, now comes right before the parent's
    // later items in the parent's list.
    const outer = found.outer;
    const kept =
      outer === undefined
        ? undefined
        : keepLinesOut(
            text,
            outer,
            outer.list.children.indexOf(otherItem) + 1,
            lift.column - current.baseColumn,
            blocksColumn(text, outer.parent, quotes, original),
            quotes,
            original,
            edits
          );
    if (kept === false) return unchanged;
    // A sort keeps the order of edits at one offset: an indent put in before the marker it moves.
    edits.sort((a, b) => a.start - b.start);
    // Blank lines the lift takes out before the item's line start the edit there.
    return joinEdits(text, Math.min(start, edits[0].start), kept ?? lift.end, edits);
  }
  if (!fits(found.item, found.depth + 2)) return unchanged;
  const token =
    found.list.ordered && !joinsList(text, otherItem, current.token, quotes, original)
      ? `1${current.token.at(-1)}`
      : current.token;
  const opening = itemOpening(
    text,
    found.item,
    current,
    endingParagraph(otherItem, original),
    quotes,
    original
  );
  const moved = moveItem(text, found.item, current, by, token, quotes, original, edits, opening);
  if (moved === undefined) return undefined;
  const index = found.list.children.indexOf(found.item);
  const container = blocksColumn(text, found.parent, quotes, original);
  const column = contentIndent(other);
  const kept = keepLinesOut(text, found, index + 1, column, container, quotes, original, edits);
  if (kept === false) return unchanged;
  return joinEdits(text, blanks?.start ?? start, kept ?? moved.end, edits);
}
