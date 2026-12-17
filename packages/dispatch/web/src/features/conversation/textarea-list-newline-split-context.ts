import { isEmptyItemChain, sourceLine } from "./textarea-list-box-reading";
import type { SourceEdit } from "./textarea-list-edits";
import { type BreakRun, type Mark, otherDelimiter, relocatedClose } from "./textarea-list-inline";
import {
  type ListMarker,
  newMarkerColumns,
  newMarkerPadding,
  nextMarker,
  TASK_BOX_WIDTH,
  uncheckedBox,
} from "./textarea-list-marker";
import type { SplitIntent } from "./textarea-list-newline-contract";
import { type EmptiedLine, emptiedLine, NO_LINE_EDITS } from "./textarea-list-newline-empty";
import type { MarkCut } from "./textarea-list-newline-mark-runs";
import { type MarkSplit, markSplit } from "./textarea-list-newline-mark-split";
import { type ParagraphRuns, paragraphRuns } from "./textarea-list-pairing";
import { type NewlineItem, wordsSplitPlace } from "./textarea-list-place";
import { type Block, type Item, lineEndAt } from "./textarea-list-reading";

/**
 * What the newline key's split reads once for every branch (`splitContext`), from the item the key
 * acts on (`NewlineItem`), what a branch writes (`SplitForm`), with the line openings whose escape
 * it knows (`LineOpenings`), and what it returns to the dispatcher (`SplitOutcome`).
 */

/** What the newline key reads of a split once, for every branch: the item the caret stands in
 *  (`NewlineItem`), where its words start after the marker and its padding (`words`) and after a
 *  task's box (`boxEnd`), where the split stands (`place`, past a mark's closing delimiter where
 *  the caret stands in one that goes on past its line), the marks it closes and opens again
 *  (`marks`, outermost first, the innermost `inner`), the link among them (`linkAt`), the run
 *  table of its words (`runs`), the new marker (`token`, `padding`, `newMarker`), what goes
 *  before it (`markerLead`) and how the parser reads it (`newHead`), and the intent the split
 *  names. */
export interface SplitContext extends NewlineItem {
  readonly end: number;
  readonly words: number;
  /** The box's reading, where the item's lines hold a `|`: only then can the lines of the new
   *  item's words read as a table's rows after the key where they read as none before it. */
  readonly table: readonly Block[] | undefined;
  readonly token: string;
  readonly marks: readonly Mark[];
  readonly place: number;
  readonly completed: BreakRun | undefined;
  /** Where the item's words open on the line after its marker line, past a task's box alone on
   *  that line, `[X]` included, which GFM reads as a checked task's box there, as the editor
   *  does (`openingWords`). */
  readonly opening: number | undefined;
  /** The caret stands on a marker line that holds nothing after the marker but maybe a task's
   *  box, `[ ]` or `[x]` (`empty`), of an item that holds more, but no words that open on a later
   *  line: where it holds such words, the caret stands at their start (`newlineItem`), and the
   *  split is in them, as anywhere else in an item's words. */
  readonly blankMarkerLine: boolean;
  /** A task's box, with the blanks after it (`markerLineBox`). The item above a kept box is an
   *  unchecked task too, so typing there must retain its task state. `[X]` alone before no words
   *  on the next line is the item's words, as the editor holds them (`empty`). */
  readonly box: string | undefined;
  readonly boxEnd: number;
  /** Where GFM and the editor start the item's words, at which the caret of a split at their
   *  start ends: right after the one blank that ends a task's box, so blanks after that one stay
   *  in the words, after what is typed there. */
  readonly startOfWords: number;
  /** A task's box alone on its marker line stays with its item where the split is at the item's
   *  start: before later content of the item, and before the item's words that open on the next
   *  line, at their start. */
  readonly keptBox: boolean;
  readonly inner: Mark | undefined;
  readonly linkAt: number;
  /** The run table of the paragraph's words (`paragraphRuns`), from which each branch that closes
   *  marks decides how it writes their delimiters (`markSplit`). */
  readonly runs: ParagraphRuns;
  /** The end of the line the split stands on: the caret's line, or, for a caret in the closing
   *  delimiter of a mark that goes on past that line, as a link's title or destination on the next
   *  line, the line where the mark ends, so the mark stays whole in the item. */
  readonly lineEnd: number;
  readonly atEnd: boolean;
  /** The task's box the new item takes, with the blanks after it: those of the split item's box
   *  where the split stands inside the words that box opens, which the new item's words then open
   *  with in GFM's reading too; only the one blank that ends the box where the split stands in a
   *  later paragraph of the item, whose words the box's other blanks never opened, as the editor
   *  writes a new task; and one space anywhere else. */
  readonly emptyBox: string;
  readonly paragraphEnd: number;
  /** Whether the words the key splits, a paragraph's or a heading's, go on past the split's line. */
  readonly goesOn: boolean;
  readonly runEnd: number;
  readonly atStart: boolean;
  readonly leftLine: EmptiedLine;
  readonly padding: string;
  /** Whether the split stands at the start of a later paragraph the item holds right among its own
   *  blocks, not its first. */
  readonly laterStart: boolean;
  readonly intent: SplitIntent;
  readonly newMarker: string;
  readonly markerLead: string;
  readonly oldWidth: number;
  readonly newHead: Pick<ListMarker, "contentColumn" | "width">;
  readonly newWidth: number;
  /** Whether the split item's marker is the first on its line, which it then keeps as its own. */
  readonly ownLine: boolean;
  /** Whether the new empty item goes above the split item's marker line, at the start of the words
   *  that line holds: the item keeps that line and every line after it under the lines above them. */
  readonly aboveWords: boolean;
}

/** What a branch of the split writes, before the line shift, the bullet respell and the escape
 *  pass that every branch shares: its edits, in order, with those of the marker line it empties
 *  first (`EmptiedLine`), where the caret ends in the text it writes (`lineCaret`), or in the text
 *  before the key where a later line it stands on can move (`wordsCaret`), the new item's
 *  content column as written (`writtenWidth`), whether the new marker line takes a sublist's first
 *  marker (`joins`), the place after whose line the item's later lines move where the
 *  branch itself writes lines past the split's line (`shiftAfter`): that sublist's end, the start
 *  of the line after the split's line where the branch writes its indent, or the closing delimiter
 *  of a link whose words go on past the split's line, which the new marker line takes in, whether
 *  that new marker line holds words at the end of the split item's words, as that link opened
 *  again (`wordsOnMarker`), the escapes of the words it moves that no line opening holds
 *  (`escapes`), where the split marks open again on a later line (`reopens`), and the line
 *  openings whose escape rule it knows (`openings`). */
export interface SplitForm {
  readonly edits: SourceEdit[];
  readonly lineCaret: number;
  readonly wordsCaret?: number;
  readonly writtenWidth: number;
  readonly joins?: boolean;
  readonly shiftAfter?: number;
  readonly wordsOnMarker?: boolean;
  readonly escapes: readonly SourceEdit[];
  readonly reopens: readonly SourceEdit[];
  readonly intent: SplitIntent;
  readonly openings: LineOpenings;
}

/** What a branch of the split returns to the dispatcher: a form, with the form that puts the new
 *  marker on a line of its own where the first is a join (`ownLine`); a plan to make at `at`
 *  instead, where the editor's caret stands there (`replan`); the plan of the text that `join`
 *  makes, at `at`, composed with `join` (`join`); or the plan of the text that `scaffold` makes,
 *  at `at`, with the person's bytes in place of `scaffold`'s (`scaffold`): `scaffold` only escapes
 *  words so that plan reads them as words, which the plan's text reads as words without it.
 *  Undefined where the newline is the browser's own. */
export type SplitOutcome =
  | { readonly kind: "form"; readonly form: SplitForm; readonly ownLine?: SplitForm }
  | { readonly kind: "replan"; readonly at: number }
  | { readonly kind: "join"; readonly join: SourceEdit; readonly at: number }
  | { readonly kind: "scaffold"; readonly scaffold: SourceEdit; readonly at: number }
  | undefined;

/** The line openings of the written item whose escape a split's branch knows the rule of, for the
 *  escape pass (`escapeLineOpenings`): the new item's first words, which open at `at` after
 *  `marker` on their line, the new marker and its padding on the marker line the key writes, or
 *  nothing on a later line (`newWords`, `openingSyntaxEdits`); the line the split leaves before
 *  the new marker line, whose words start at `words` and which ends at `cut`, then `closing`, the
 *  delimiters the key writes there, on a lazy line or not (`left`, `leftLineEscape`); and where
 *  words start on each line under the new item's first line that can read as a table's delimiter
 *  row only after the key (`rows`, `rowsOutsideTables`). */
export interface LineOpenings {
  readonly newWords?: { readonly at: number; readonly marker: string };
  readonly left?: {
    readonly words: number;
    readonly cut: number;
    readonly closing: string;
    readonly lazy: boolean;
  };
  readonly rows: readonly number[];
}

/** Where the run of lines that `paragraph`, a block of `item` that ends at `end`, opens with no
 *  blank line between ends: past a table GFM reads right under its last line, whose header row
 *  stood right under the paragraph's words and can then stand under the new item's first line
 *  (`rowsOutsideTables`), or at `end`. */
function wordsRunEnd(item: Item, paragraph: Block | undefined, end: number): number {
  if (paragraph?.type !== "paragraph" || paragraph.position === undefined) return end;
  const blocks: readonly Block[] = item.children;
  const below = blocks[blocks.indexOf(paragraph) + 1];
  return below?.type === "table" && below.position?.start.line === paragraph.position.end.line + 1
    ? (below.position.end.offset ?? end)
    : end;
}

/** Where words go on after the line that ends at `lineEnd`, past each line's reader-owned content
 *  start and the blanks `blanks` reads after it; the end of `text` where no later line holds any. */
export function wordsAfterLine(text: string, lineEnd: number, blanks: RegExp): number {
  let next = text.indexOf("\n", lineEnd) + 1;
  while (next > 0) {
    const nextEnd = text.indexOf("\n", next);
    const line = text.slice(next, nextEnd === -1 ? text.length : nextEnd);
    const indent = sourceLine(text, next).contentStart - next;
    const words = indent + (blanks.exec(line.slice(indent))?.[0].length ?? 0);
    if (words < line.length) return next + words;
    next = nextEnd + 1;
  }
  return text.length;
}

/** Where the split of the item `located` stands and the task's box it meets (`SplitContext`), as
 *  the shared place rule gives it (`wordsSplitPlace`): inside marked words, each mark the caret
 *  stands in closes before the new line and opens again after the new marker, and a caret at the
 *  end of the line that a hard break ends stands after it, where a link that closes right after
 *  the run does not take the split past it. `breakOpens` is whether a task's box alone on its line
 *  followed by a hard break of spaces, as `[X]   ` over a later line, opens GFM's words with that
 *  break: a split at the marker line's end or on the next line stands after it, so the split item
 *  keeps the break, and its box with it, and the new box takes one space. A caret before that
 *  line's end stands at the start of the words, before the break. */
function splitPlace(text: string, located: NewlineItem) {
  const { found, head, nodes, offset, opensWords } = located;
  const { box, boxEnd, completed, marks, opening, place, words } = wordsSplitPlace(
    text,
    found.item,
    head,
    nodes,
    offset
  );
  const blankMarkerLine = head.empty && place <= head.end;
  const startOfWords =
    box === undefined ? boxEnd : Math.min(boxEnd, words + box.trimEnd().length + 1);
  const breakOpens =
    !opensWords && completed !== undefined && box !== undefined && completed.start < boxEnd;
  const keptBox = box !== undefined && (blankMarkerLine || (place === opening && !breakOpens));
  return {
    blankMarkerLine,
    box,
    boxEnd,
    breakOpens,
    completed,
    keptBox,
    marks,
    opening,
    place,
    startOfWords,
    words,
  };
}

/** How much `edits` lengthen the text they write: what they put in less what they take out. */
export function lengthened(edits: readonly SourceEdit[]): number {
  return edits.reduce((sum, edit) => sum + edit.text.length - (edit.end - edit.start), 0);
}

/** How the split closes the marks `marks` it stands in and opens them again, each as the person
 *  wrote it but where `spelling` (`markSplit`) names, by the mark's start, another character for
 *  it or none on a side: its closing delimiters in the split item (`left`), its opening ones in the
 *  new item (`right`). Every blank at a split inside a link stays inside its brackets: the link and
 *  the marks around it close after the blanks before the split and open again before those after
 *  it, and the marks inside the link close before them and open again after them, as strong,
 *  emphasis and strikethrough close after no blank and open before none. Without a link, every
 *  mark is inside. */
export function splitDelimiters(
  text: string,
  marks: readonly Mark[],
  spelling: Pick<MarkSplit, "left" | "right">
) {
  const written = (mark: Mark, closing: boolean) => {
    const delimiters = !closing
      ? mark.open
      : mark.kind === "code"
        ? mark.close
        : relocatedClose(text, mark.wordsEnd, mark.end);
    const spell = (closing ? spelling.left : spelling.right).get(mark.start);
    if (spell === "none") return "";
    return spell === undefined || spell === mark.delimiter
      ? delimiters
      : otherDelimiter(delimiters);
  };
  const closing = marks.map((mark) => written(mark, true)).reverse();
  const opening = marks.map((mark) => written(mark, false));
  const closers = closing.join("");
  const linkAt = marks.findIndex((mark) => mark.kind === "link");
  const innerClosers = closing.slice(0, marks.length - 1 - linkAt).join("");
  return {
    closers,
    closing,
    innerClosers,
    linkClosers: closers.slice(innerClosers.length),
    linkOpeners: opening.slice(0, linkAt + 1).join(""),
    openers: opening.join(""),
  };
}

/** Where a writer of the split cuts the marks it writes (`MarkCut`): what stands right inside a
 *  link's delimiters there, and whether the escape pass escapes the new item's words, may go
 *  unnamed, a link's `]` and `[` and no escape. */
type CutPlace = Omit<MarkCut, "innerAfter" | "innerBefore" | "openingEscaped"> &
  Partial<Pick<MarkCut, "innerAfter" | "innerBefore" | "openingEscaped">>;

/** How a writer of the split writes the marks of `cut` there, as the mark split decides them from
 *  the run table of the words (`markSplit`): how each side spells each mark (`spelling`), their
 *  delimiters (`splitDelimiters`), the changes to the person's bytes before the cut, which go in
 *  among the writer's edits, and how far they lengthen the text there (`before`, `lengthened`),
 *  and those from where the new item's words start on, which go in among its escapes
 *  (`escapes`). */
export function cutDelimiters(
  text: string,
  { nodes, runs }: Pick<SplitContext, "nodes" | "runs">,
  cut: CutPlace
) {
  const spelling = markSplit(text, nodes, runs, {
    innerAfter: "]",
    innerBefore: "[",
    openingEscaped: false,
    ...cut,
  });
  return {
    ...splitDelimiters(text, cut.marks, spelling),
    before: spelling.leftEdits,
    escapes: spelling.rightEdits,
    lengthened: lengthened(spelling.leftEdits),
    spelling,
  };
}

/** Where the words the key splits, `paragraph`'s, a block of `item`, end (`paragraphEnd`), the end
 *  of the split's line, `lineEnd`, where they hold no paragraph or heading, whether they go on past
 *  that line (`goesOn`), and where the run of lines they open ends (`wordsRunEnd`). */
function wordsExtent(item: Item, paragraph: Block | undefined, lineEnd: number) {
  const wordsEnd =
    paragraph?.type === "paragraph" || paragraph?.type === "heading"
      ? paragraph.position?.end.offset
      : undefined;
  const paragraphEnd = wordsEnd ?? lineEnd;
  return {
    goesOn: paragraphEnd > lineEnd,
    paragraphEnd,
    runEnd: wordsRunEnd(item, paragraph, paragraphEnd),
  };
}

/** The new marker of the split of the item `located` (`SplitContext`), at its start (`atStart`) or
 *  at the end of a line's words (`atEnd`), where it empties the marker line (`emptied`, whose edits
 *  are `leftLine`) and the words end at `paragraphEnd`. A numbered item counts on, but where the
 *  split is at the start of the item and a line the box reads as a chain of empty items follows
 *  its words, the kept item keeps its number: CommonMark counts it on from the new empty item, and
 *  a number that gained a digit would move that otherwise untouched line to another content
 *  column. A marker that holds words keeps the parser's content column and stands after `lead`; an
 *  empty marker takes one space, and at the end of the words it stands after `newLead`, which keeps
 *  a later item of the list out of the new item (`newItemLead`): the lead it stands after is
 *  `markerLead`. Undefined after item 999999999, the largest number CommonMark reads
 *  (`nextMarker`). */
function newMarkerOf(
  text: string,
  { head, lead, newLead }: NewlineItem,
  atStart: boolean,
  atEnd: boolean,
  leftLine: EmptiedLine,
  paragraphEnd: number
) {
  let token = nextMarker(head.token);
  if (token === undefined) return undefined;
  if (atStart && token.length > head.token.length) {
    const after = text.indexOf("\n", paragraphEnd) + 1;
    if (after > 0 && isEmptyItemChain(text, after)) token = head.token;
  }
  if (leftLine.bullet !== undefined) token = leftLine.bullet;
  const padding = " ".repeat(newMarkerPadding(head, token, !atEnd));
  const markerLead = atEnd && !atStart ? newLead : lead;
  const newHead = newMarkerColumns(markerLead, token, padding);
  return {
    markerLead,
    newHead,
    newMarker: `\n${markerLead}${token}${padding}`,
    newWidth: newHead.width,
    padding,
    token,
  };
}

/** What the split of the item `located`, which ends at `end`, reads once for every branch
 *  (`SplitContext`): where it stands (`splitPlace`), the marks it closes and opens again
 *  (`splitDelimiters`), how far the words it splits go (`wordsExtent`) and its new marker
 *  (`newMarkerOf`). Undefined after item 999999999, the largest number CommonMark reads, where
 *  the newline is the browser's own. */
export function splitContext(
  text: string,
  located: NewlineItem,
  end: number
): SplitContext | undefined {
  const { found, head, lead, paragraph, start, tree } = located;
  const { breakOpens, ...placed } = splitPlace(text, located);
  const { blankMarkerLine, box, boxEnd, keptBox, opening, place } = placed;
  const lineEnd = lineEndAt(text, place);
  const atEnd = /^[ \t]*$/.test(text.slice(place, lineEnd));
  const extent = wordsExtent(found.item, paragraph, lineEnd);
  const atStart = blankMarkerLine || (!breakOpens && place <= (opening ?? boxEnd));
  // Where the split leaves the marker line nothing after its marker that it held before: at the
  // start of its words, where it holds no box. GFM must read the empty item left there as that
  // item, not as a thematic break (`emptiedLine`).
  const emptied = box === undefined && !atEnd && place <= boxEnd;
  const leftLine = emptied ? emptiedLine(text, start, found, head, lead) : NO_LINE_EDITS;
  const marker = newMarkerOf(text, located, atStart, atEnd, leftLine, extent.paragraphEnd);
  if (marker === undefined) return undefined;
  const intent: SplitIntent = {
    bare: atEnd && !atStart,
    box: box !== undefined,
    cut: place,
    item: head.at,
    kind: "split",
    lead: marker.markerLead.length,
    start: atStart,
    words: paragraph?.type === "paragraph" ? paragraph.position?.start.offset : undefined,
    bullet: leftLine.bullet,
  };
  const ownLine = head.split === undefined;
  return {
    ...located,
    ...placed,
    ...extent,
    ...marker,
    aboveWords: !keptBox && !atEnd && place <= boxEnd && ownLine,
    atEnd,
    atStart,
    emptyBox:
      box === undefined
        ? ""
        : atEnd || keptBox || breakOpens || place <= boxEnd
          ? "[ ] "
          : uncheckedBox(
              paragraph === found.item.children[0] ? box : box.slice(0, TASK_BOX_WIDTH + 1)
            ),
    end,
    inner: placed.marks.at(-1),
    intent,
    laterStart:
      paragraph?.type === "paragraph" &&
      paragraph !== found.item.children[0] &&
      place <= (paragraph.position?.start.offset ?? place),
    leftLine,
    lineEnd,
    linkAt: placed.marks.findIndex((mark) => mark.kind === "link"),
    oldWidth: head.width,
    ownLine,
    runs: paragraphRuns(text, located.nodes),
    table: text.slice(start, end).includes("|") ? tree : undefined,
  };
}
