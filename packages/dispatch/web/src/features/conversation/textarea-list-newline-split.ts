import { isEmptyItemChain, sourceLine } from "./textarea-list-box-reading";
import type { SourceEdit } from "./textarea-list-edits";
import {
  afterOpeners,
  type BreakRun,
  closingPlace,
  completedBreakRun,
  type Mark,
  relocatedClose,
  splitMarks,
  trailingBreakAt,
  unitEdge,
} from "./textarea-list-inline";
import {
  contentIndent,
  holdsWords,
  interruptsParagraph,
  type ListMarker,
  marker,
  markerLine,
  newMarkerColumns,
  nextMarker,
  quotedBlankLine,
} from "./textarea-list-marker";
import { itemDepth, moveItem, shiftLaterLines, shiftLines, writeLine } from "./textarea-list-move";
import type { NewlineItem } from "./textarea-list-newline";
import { type EmptiedLine, emptiedLine, NO_LINE_EDITS } from "./textarea-list-newline-empty";
import { type LineOpenings, rowsOutsideTables } from "./textarea-list-newline-escapes";
import type { NewlinePlan, SplitIntent } from "./textarea-list-newline-intent";
import { markerLineBox, needsSpaceAt, openingWords } from "./textarea-list-place";
import {
  type Block,
  type Item,
  type List,
  lineEndAt,
  lineStart,
  lineView,
} from "./textarea-list-reading";
import { blockEnd } from "./textarea-list-tree";

/**
 * The newline key's split of a list item: what it reads once for every branch (`splitContext`),
 * and the branches that write the split at the start of the item's words, among markers that
 * share the marker line, at the start of a later paragraph and at the end of the words. The split
 * inside the words is `textarea-list-newline-in-words.ts`'s, and the line shift, the bullet
 * respell and the escape pass that every branch shares are the dispatcher's
 * (`textarea-list-newline.ts`).
 */

/** What the newline key reads of a split once, for every branch: the item the caret stands in
 *  (`NewlineItem`), where its words start after the marker and its padding (`words`) and after a
 *  task's box (`boxEnd`), where the split stands (`place`, past a mark's closing delimiter where
 *  the caret stands in one that goes on past its line), the marks it closes and opens again
 *  (`marks`, outermost first, `closing`, `openers`) and the link among them (`linkAt`), the new
 *  marker (`token`, `padding`, `newMarker`) and how the parser reads it (`newHead`), and the
 *  intent the split names. */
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
  readonly closing: readonly string[];
  readonly closers: string;
  readonly openers: string;
  readonly linkAt: number;
  readonly linkOpeners: string;
  readonly innerClosers: string;
  readonly linkClosers: string;
  /** The end of the line the split stands on: the caret's line, or, for a caret in the closing
   *  delimiter of a mark that goes on past that line, as a link's title or destination on the next
   *  line, the line where the mark ends, so the mark stays whole in the item. */
  readonly lineEnd: number;
  readonly atEnd: boolean;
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
 *  content column as written (`writtenWidth`), where a sublist whose first marker the new marker
 *  line takes ends (`joinedEnd`) and where the line after the split's line starts where the branch
 *  writes its indent (`placedLine`), since the item's later lines are those after them, the
 *  escapes of the words it moves that no line opening holds (`escapes`), where the split marks
 *  open again on a later line (`reopens`), and the line openings whose escape rule it knows
 *  (`openings`). */
export interface SplitForm {
  readonly edits: SourceEdit[];
  readonly lineCaret: number;
  readonly wordsCaret?: number;
  readonly writtenWidth: number;
  readonly joinedEnd?: number;
  readonly placedLine?: number;
  readonly escapes: readonly SourceEdit[];
  readonly reopens: readonly SourceEdit[];
  readonly intent: SplitIntent;
  readonly openings: LineOpenings;
}

/** What a branch returns to the dispatcher: a form, with the form that puts the new marker on a
 *  line of its own where the first is a join (`ownLine`); a plan to make at `at` instead, where
 *  the editor's caret stands there (`replan`); the plan of the text that `join` makes, at `at`,
 *  composed with `join` (`join`); or a finished plan (`plan`). Undefined where the newline is the
 *  browser's own. */
export type SplitOutcome =
  | { readonly kind: "form"; readonly form: SplitForm; readonly ownLine?: SplitForm }
  | { readonly kind: "replan"; readonly at: number }
  | { readonly kind: "join"; readonly join: SourceEdit; readonly at: number }
  | { readonly kind: "plan"; readonly plan: NewlinePlan }
  | undefined;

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

/** What the split of the item `located`, which ends at `end`, reads once for every branch
 *  (`SplitContext`). Inside marked words, each mark the caret stands in closes before the new
 *  line and opens again after the new marker (`splitMarks`). A caret at the end of the line that
 *  a hard break ends stands after it, the later edge where both are as near, so the split is
 *  there too (`completedBreakRun`), but a link that closes right after the run takes the split
 *  past it, and keeps the run. A numbered item counts on, but where the split is at the start of
 *  the item and a line the box reads as a chain of empty items follows its words, the kept item
 *  keeps its number: CommonMark counts it on from the new empty item, and a number that gained a
 *  digit would move that otherwise untouched line to another content column. A marker that holds
 *  words keeps the parser's content column; an empty marker takes one space. Undefined after item
 *  999999999, the largest number CommonMark reads (`nextMarker`), where the newline is the
 *  browser's own. */
export function splitContext(
  text: string,
  located: NewlineItem,
  end: number
): SplitContext | undefined {
  const { found, head, lead, nodes, offset, opensWords, paragraph, start, tree } = located;
  const words = head.wordsStart;
  const table = text.slice(start, end).includes("|") ? tree : undefined;
  const nextToken = nextMarker(head.token);
  if (nextToken === undefined) return undefined;
  let token = nextToken;
  const opening = openingWords(text, found.item, head);
  const box = markerLineBox(text, head, opening !== undefined);
  let { marks, place } = splitMarks(
    text,
    nodes,
    unitEdge(text, nodes, offset, lineEndAt(text, offset), box !== undefined)
  );
  let completed = completedBreakRun(text, nodes, place);
  if (completed !== undefined && completed.place !== place) {
    ({ marks, place } = splitMarks(text, nodes, completed.place));
    if (place !== completed.place) completed = undefined;
  }
  const blankMarkerLine = head.empty && place <= head.end;
  const boxEnd = words + (box?.length ?? 0);
  const startOfWords =
    box === undefined ? boxEnd : Math.min(boxEnd, words + box.trimEnd().length + 1);
  // A task's box alone on its line followed by a hard break of spaces, as `[X]   ` over a later
  // line, opens GFM's words with that break: a split at the marker line's end or on the next line
  // stands after it, so the split item keeps the break, and its box with it, and the new box takes
  // one space. A caret before that line's end stands at the start of the words, before the break.
  const breakOpens =
    !opensWords && completed !== undefined && box !== undefined && completed.start < boxEnd;
  const keptBox = box !== undefined && (blankMarkerLine || (place === opening && !breakOpens));
  const inner = marks.at(-1);
  const closing = marks
    .map((mark) => (mark.code ? mark.close : relocatedClose(text, mark.wordsEnd, mark.end)))
    .reverse();
  const closers = closing.join("");
  const openers = marks.map((mark) => mark.open).join("");
  // Every blank at a split inside a link stays inside its brackets: the link and the marks around
  // it close after the blanks before the split and open again before those after it, and the
  // marks inside the link close before them and open again after them, as strong, emphasis and
  // strikethrough close after no blank and open before none. Without a link, every mark is inside.
  const linkAt = marks.findIndex((mark) => !mark.flanking && !mark.code);
  const linkOpeners = marks
    .slice(0, linkAt + 1)
    .map((mark) => mark.open)
    .join("");
  const innerClosers = closing.slice(0, marks.length - 1 - linkAt).join("");
  const linkClosers = closers.slice(innerClosers.length);
  const lineEnd = lineEndAt(text, place);
  const atEnd = /^[ \t]*$/.test(text.slice(place, lineEnd));
  const emptyBox =
    box === undefined
      ? ""
      : atEnd || keptBox || breakOpens || place <= boxEnd
        ? "[ ] "
        : `[ ]${box.slice(3) || " "}`;
  // A backslash right before the line's end is a hard break only where the words go on past the
  // split's line, as in a heading underlined on a later line, and a word at the end of their last
  // line (`closingPlace`).
  const wordsEnd =
    paragraph?.type === "paragraph" || paragraph?.type === "heading"
      ? paragraph.position?.end.offset
      : undefined;
  const paragraphEnd = wordsEnd ?? lineEnd;
  const goesOn = paragraphEnd > lineEnd;
  const runEnd = wordsRunEnd(found.item, paragraph, paragraphEnd);
  // Where the split leaves the marker line nothing after its marker that it held before: at the
  // start of its words, where it holds no box. GFM must read the empty item left there as that
  // item, not as a thematic break (`emptiedLine`).
  const emptied = box === undefined && !atEnd && place <= boxEnd;
  const atStart = blankMarkerLine || (!breakOpens && place <= (opening ?? boxEnd));
  if (atStart && token.length > head.token.length) {
    const after = text.indexOf("\n", paragraphEnd) + 1;
    if (after > 0 && isEmptyItemChain(text, after)) token = head.token;
  }
  const leftLine = emptied ? emptiedLine(text, start, found, head, lead) : NO_LINE_EDITS;
  if (leftLine.bullet !== undefined) token = leftLine.bullet;
  const padding = " ".repeat(atEnd ? 1 : Math.max(1, head.width - token.length));
  const laterStart =
    paragraph?.type === "paragraph" &&
    paragraph !== found.item.children[0] &&
    place <= (paragraph.position?.start.offset ?? place);
  const intent: SplitIntent = {
    bare: atEnd && !atStart,
    box: box !== undefined,
    item: head.at,
    kind: "split",
    lead: lead.length,
    start: atStart,
    words: paragraph?.type === "paragraph" ? paragraph.position?.start.offset : undefined,
    bullet: leftLine.bullet,
  };
  const newMarker = `\n${lead}${token}${padding}`;
  const newHead = newMarkerColumns(lead, token, padding);
  const ownLine = head.split === undefined;
  return {
    ...located,
    aboveWords: !keptBox && !atEnd && place <= boxEnd && ownLine,
    atEnd,
    atStart,
    blankMarkerLine,
    box,
    boxEnd,
    closers,
    closing,
    completed,
    emptyBox,
    end,
    goesOn,
    innerClosers,
    inner,
    intent,
    keptBox,
    laterStart,
    leftLine,
    lineEnd,
    linkAt,
    linkClosers,
    linkOpeners,
    marks,
    newHead,
    newMarker,
    newWidth: newHead.width,
    oldWidth: head.width,
    opening,
    openers,
    ownLine,
    padding,
    paragraphEnd,
    place,
    runEnd,
    startOfWords,
    table,
    token,
    words,
  };
}

/** A new empty item goes above the split item, at the start of its words, or above a task's box
 *  that its item keeps (`keptBox`): its line is the item's indent as spaces (`lead`), its marker,
 *  one space and, for a task, an unchecked box and one space, as the editor's Enter writes one.
 *  The split item's own line keeps its bytes under it, a task's box and tabs among them, but for a
 *  number that counts on: only one that gains a digit takes the padding that keeps the content
 *  column, so the lines after it stay. Where other markers share that line, they stay with the
 *  new empty item, and the split item's marker goes on a line of its own after `lead`.
 *
 *  On a blank marker line of an item that holds more but no words on the next line, the new item
 *  goes above the kept content, as a task leaves an unchecked empty task above its kept box, with
 *  a space after each box where none followed it (`needsSpaceAt`). It does so too above a box
 *  alone on its marker line before the item's words on the next line, and the caret stays after
 *  the kept box, at the start of those words, past their marks' opening delimiters, once the
 *  later lines move (`wordsCaret`). Markdown cannot write the editor's task with an empty first
 *  paragraph before its later paragraph, so that box and its blank lines stay as written until
 *  words typed after it make it the task the editor holds. At the start of the words the marker
 *  line holds, the caret ends there, past their marks' opening delimiters. */
export function splitAboveWords(text: string, context: SplitContext): SplitForm {
  const {
    blankMarkerLine,
    emptyBox,
    head,
    keptBox,
    lead,
    leftLine,
    newWidth,
    nodes,
    oldWidth,
    ownLine,
    padding,
    place,
    start,
    startOfWords,
    token,
    words,
  } = context;
  let { intent } = context;
  let writtenWidth = newWidth;
  const edits: SourceEdit[] = [...leftLine.edits];
  let lineCaret: number;
  let wordsCaret: number | undefined;
  const tokenEnd = head.at + head.token.length;
  const prefix = ownLine ? text.slice(start, head.at) : lead;
  const kept = text.slice(tokenEnd, words);
  const keepsPadding = newMarkerColumns(lead, token, kept).width === oldWidth;
  if (keepsPadding) writtenWidth = oldWidth;
  const written = keepsPadding ? kept : padding;
  const above = ` ${emptyBox}\n${prefix}${token}${written}`;
  const indent = ownLine && prefix !== lead ? lead : undefined;
  if (indent !== undefined) {
    // One edit for each run between the quotes' `>`, as `writeLine` writes a line, so that
    // read-back maps each quote to its new place.
    const runs = indent.split(">");
    let from = start;
    for (const [index, was] of prefix.split(">").entries()) {
      if (was !== runs[index])
        edits.push({ end: from + was.length, start: from, text: runs[index] });
      from += was.length + 1;
    }
  }
  // A first space after the marker stays where it is.
  const same = kept.startsWith(" ") ? 1 : 0;
  edits.push({ end: words, start: tokenEnd + same, text: above.slice(same) });
  const moved = (indent ?? prefix).length - prefix.length + above.length - kept.length;
  intent = { ...intent, lead: prefix.length };
  if (blankMarkerLine) {
    const spaced = needsSpaceAt(text, head, head.end);
    if (spaced) edits.push({ end: head.end, start: head.end, text: " " });
    lineCaret = head.end + moved + (spaced ? 1 : 0);
  } else if (keptBox) {
    wordsCaret = afterOpeners(text, nodes, place);
    lineCaret = wordsCaret + moved;
    const marker = tokenEnd + above.length - `${token}${written}`.length;
    intent = { ...intent, lead: marker - (lineStart(text, place) + above.length - kept.length) };
  } else {
    lineCaret = afterOpeners(text, nodes, startOfWords) + moved;
  }
  return {
    edits,
    escapes: [],
    intent,
    lineCaret,
    openings: { rows: [] },
    reopens: [],
    wordsCaret,
    writtenWidth,
  };
}

/** Where other markers share the marker line, at the start of the split item's words, the new
 *  empty item keeps the split item's marker after them, with one space, and for a task an
 *  unchecked box and one space, as the editor's Enter writes one, and the words, a task's box with
 *  them, go on after the new marker on a line of their own, after those markers' columns as
 *  spaces. A first space after the marker stays where it is. */
export function splitAtMarkers(text: string, context: SplitContext): SplitForm {
  const { emptyBox, head, intent, leftLine, newMarker, newWidth, nodes, startOfWords, words } =
    context;
  const edits: SourceEdit[] = [...leftLine.edits];
  const tokenEnd = head.at + head.token.length;
  const spaced = text[tokenEnd] === " ";
  const from = spaced ? tokenEnd + 1 : tokenEnd;
  const line = `${spaced ? "" : " "}${emptyBox}${newMarker}`;
  edits.push({ end: words, start: from, text: line });
  return {
    edits,
    escapes: [],
    intent,
    lineCaret: line.length + afterOpeners(text, nodes, startOfWords) - (words - from),
    openings: { rows: [] },
    reopens: [],
    writtenWidth: newWidth,
  };
}

/** At the start of a later paragraph that the item holds right among its own blocks
 *  (`laterParagraph`), the new item takes that paragraph and every block after it: its marker goes
 *  in place of the quotes and indent before the paragraph's first line, and the item keeps
 *  everything before the caret, its earlier paragraphs included. A task's new box goes after the
 *  marker, as for any split inside the words. */
export function splitLaterParagraph(text: string, context: SplitContext): SplitForm {
  const { box, emptyBox, intent, lead, leftLine, newWidth, nodes, padding, place, token } = context;
  const edits: SourceEdit[] = [...leftLine.edits];
  const lineFrom = lineStart(text, place);
  const opened = `${lead}${token}${padding}${emptyBox}`;
  edits.push({ end: place, start: lineFrom, text: opened });
  return {
    edits,
    escapes: [],
    intent,
    lineCaret: lineFrom + opened.length + afterOpeners(text, nodes, place) - place,
    openings: {
      newWords: box === undefined ? { at: place, marker: `${token}${padding}` } : undefined,
      rows: [],
    },
    reopens: [],
    writtenWidth: newWidth,
  };
}

/** Where the newline key's new marker line goes in the item whose marker `head` reads, which ends
 *  at `end` inside `quotes` quotes, for a split on the line that ends at `lineEnd`, the marker
 *  line or the later line a mark that the split follows ends on (`place`): right there, or,
 *  where blank lines follow that line and the item goes on after them, at the end of the last
 *  blank line, so those lines, which the key does not write, keep their bytes. A marker that ends
 *  its line before a blank line starts an empty item, which would hold none of what follows.
 *  Where what follows them is a sublist whose first item cannot interrupt a paragraph
 *  (`interruptsParagraph`), such as an empty item, the words typed on a marker line of its own
 *  right before that sublist would read its first item as more of their paragraph: there
 *  `sublist` reads that first item's marker, which the new marker line takes on its line, but
 *  for a task's new item, whose box would make that marker words (`splitAtEnd`). */
function newItemPlace(
  text: string,
  head: ListMarker,
  end: number,
  quotes: number,
  lineEnd: number
): { readonly place: number; readonly sublist?: ListMarker } {
  let place = lineEnd;
  let at = text.indexOf("\n", lineEnd) + 1;
  while (at > 0 && at < end) {
    if (holdsWords(text, at, quotes)) {
      // After a blank line, a marker indented less than code past the item's content column
      // opens a sublist.
      const next = place === lineEnd ? undefined : markerLine(text, at, quotes);
      return next !== undefined &&
        next.indent < contentIndent(head) + 4 &&
        !interruptsParagraph(next)
        ? { place, sublist: next }
        : { place };
    }
    place = text.indexOf("\n", at);
    at = place + 1;
  }
  return { place: lineEnd };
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

/** The newline key at the end of a link's words on a line of an item's words, the marker line or
 *  a later one, where two or more spaces end the line, a hard break, with the caret before them
 *  or among them, and the link goes on past it with nothing but blanks: from `from`, where its
 *  words end, to `closer`, where its closing delimiter starts. Only a link or a full reference
 *  link holds such words, which a flanking mark cannot end with. The editor's caret stands before
 *  the break there, and its Enter leaves the new item the hard break alone, which GFM reads as no
 *  words, so the link's words end at `from`, with `backslash` and its closing delimiter right
 *  after them, and the key splits after the link, on the line it now closes on: the new item
 *  starts after the link and takes what follows it there. A browser's newline at the caret would
 *  leave a blank line inside the link, and with it the link's delimiters as words. */
function endWordsAt(from: number, backslash: string, closer: number): SplitOutcome {
  return {
    at: from + backslash.length,
    join: { end: closer, start: from, text: backslash },
    kind: "join",
  };
}

/** The list `item` holds whose first item's marker stands at `at` in `text`, as the sublist after
 *  any of the item's own paragraphs that `newItemPlace` finds; undefined anywhere else, as where
 *  that marker stands in code. */
function sublistAt(item: Item, at: number): List | undefined {
  return item.children.find(
    (block): block is List => block.type === "list" && block.position?.start.offset === at
  );
}

/** The line that starts at `at`, after the line the newline key ends with a new marker line with no
 *  words, goes on with the paragraph the key splits, so it is the first line of the new item's
 *  paragraph, whose content column is one past the new marker, `width` columns past the indent of
 *  the item whose marker `head` reads inside `quotes` quotes. Where it lacks a quote or stands
 *  left of the item's content column, it moves to that column, and anywhere else it stays, `shift`
 *  columns further (`shiftLaterLines`). Four or more columns past the new item's content column,
 *  it would be indented code, so it goes at that column instead, after its quotes, its indent,
 *  which is no word, dropped: CommonMark drops a paragraph line's leading spaces and tabs, in the
 *  box's text and in the editor's, and the line keeps every word it had. Returns `at` where it
 *  writes the line there, which `shiftLaterLines` then leaves. */
function placeContinuation(
  text: string,
  head: ListMarker,
  width: number,
  shift: number,
  quotes: number,
  at: number,
  edits: SourceEdit[]
): number | undefined {
  const source = sourceLine(text, at);
  const indent = lineView(source, quotes);
  // The new item's content column, one past its marker on a line that holds no words.
  const itemColumn = head.indent + width;
  if (
    indent.quotes < quotes ||
    indent.indent < contentIndent(head) ||
    indent.indent + shift < itemColumn + 4
  ) {
    return undefined;
  }
  // A paragraph's leading blanks may span both item indentation and a text-level prefix.
  writeLine(source, itemColumn - indent.indent, source.contentStart, edits);
  return at;
}

/** At the end of the words the new item's marker line holds none, and the caret ends at its end;
 *  where a task's words end there, the new item gets an empty box. A mark that goes on past the
 *  line closes at the end of its words there and opens again where the new item's words start, on
 *  the next line. A link closes and opens beside any whitespace, so there it keeps the Unicode
 *  whitespace that ends its words on the line, as the editor's link does, and opens again at its
 *  next character that is no space or tab. Where only spaces and tabs, which CommonMark drops at a
 *  line's end, stand before the caret in the link's words, the editor's caret stands before the
 *  link, and the key splits there (`replan`); where only spaces, tabs and the line break stand
 *  after it, which the editor holds as one space of the link's words, the new item holds the link
 *  over one space, and the caret ends before it. Where two or more spaces there that the caret
 *  stands before or among are a hard break, the editor's new item holds the break alone, which
 *  GFM reads as no words: the link's words end at the caret and the new item starts after the
 *  link (`endWordsAt`). Where marks close before the caret, an unescaped backslash that ends their
 *  words gets a second one, so it escapes no closing delimiter, also at the end of the paragraph's
 *  last line, where a backslash is no hard break but a word (`closingPlace`). Outside every mark,
 *  where the caret stands before or among two or more spaces that are a hard break, the editor's
 *  caret stands before the break, and its new item's words open with it, which spaces cannot
 *  write on a marker line: the key writes the break as a backslash and splits right before it, as
 *  before a break written so (`join`, `trailingBreakAt`).
 *
 *  The lines the item reads lazily right after its marker line, which can fall out of the list
 *  after a new marker line with no words, move to the new item's content column inside its quotes
 *  (`shiftLaterLines`). Where blank lines follow the item's marker line and the item goes on after
 *  them, a new marker line with no words goes after them, right before that content, and they keep
 *  their bytes, as no line the key writes. A task's new box keeps an empty first paragraph, with a
 *  blank line between the box and that content. Where that content is a sublist whose first item
 *  cannot interrupt a paragraph (`newItemPlace`), an empty item or one numbered other than 1, the
 *  new marker line instead takes that item's marker on its line, right after the new marker and its
 *  one space, at the new item's content column, as in `- - `, which is how the editor writes an
 *  item that opens with a sublist, and the caret ends before that marker, where words typed go on
 *  the new item's line and that marker moves under them (`listTypingEdit`). Each item of the
 *  sublist moves to that column with its lines, as Shift+Tab moves the items it adopts
 *  (`moveItem`), so the sublist keeps its items and theirs, wherever each was written, and the
 *  blocks after it move by the new content column minus the old one (`shiftLaterLines`), so they
 *  stay in the new item. A join can still put a later block in another holder, so the branch also
 *  returns the form with the new marker on a line of its own right above the sublist, which moves
 *  as the other blocks do (`ownLine`). After a task, whose new item gets an empty box, that box
 *  would make the marker after it words, so there the new marker line, with its box and a blank
 *  line after it, goes before the sublist as before any other content: the box gives the new item
 *  content, so the item goes on past that blank line and holds the sublist, and the words typed
 *  after the box are the task's, as in the editor. So does the new marker line, without the box
 *  and its blank line, of any item where CommonMark reads no list there.
 *
 *  Where the paragraph the key splits goes on past the split's line (`goesOn`), the line after it
 *  opens the new item's content (`placeContinuation`, `newWords`): not after a task's new box,
 *  which the paragraph goes on after, nor where a split mark opens again before its words. Its
 *  later lines go on under it, its lazy lines moved to the new item's content column, where GFM
 *  can read a line under the new item's first line as a table's delimiter row though it read the
 *  lazy lines as words (`rows`): `x | y` and `-|-` under `- a | b | c`, which GFM reads as a table
 *  in no lazy lines. */
export function splitAtEnd(text: string, context: SplitContext): SplitOutcome {
  const {
    blankMarkerLine,
    box,
    closers,
    closing,
    emptyBox,
    end,
    found,
    goesOn,
    head,
    inner,
    innerClosers,
    intent,
    leftLine,
    lineEnd,
    linkClosers,
    linkOpeners,
    newHead,
    newMarker,
    newWidth,
    oldWidth,
    openers,
    paragraph,
    place,
    runEnd,
    start,
    table,
    words,
  } = context;
  if (inner === undefined) {
    const spaces = trailingBreakAt(text, context.nodes, place);
    if (spaces !== undefined) {
      return { at: spaces.start, join: { ...spaces, text: "\\" }, kind: "join" };
    }
  }
  const edits: SourceEdit[] = [...leftLine.edits];
  let reopens: readonly SourceEdit[] = [];
  let closed = 0;
  if (inner !== undefined) {
    const { backslash, cut } = closingPlace(
      text,
      context.nodes,
      inner.wordsStart,
      place,
      inner.flanking
    );
    // With no words of the mark before the caret but blanks, the editor's caret stands before
    // the mark.
    if (cut === inner.wordsStart) return { at: inner.start, kind: "replan" };
    // The mark opens again at its next words, after each line's quotes and indent, and after
    // the Unicode whitespace a flanking mark cannot open before.
    const next = wordsAfterLine(text, lineEnd, inner.flanking ? /^\s*/ : /^\r?/);
    if (next >= inner.wordsEnd) {
      // Only a link's words go on past the line with nothing but its line break. So the marks
      // close at the end of the words, and the new marker line takes the place of the line break,
      // the blanks around it and the next line's quotes and indent, with the marks open again over
      // one space, right before the link's closing delimiter, which starts at `next`: the link's
      // words take in its line break, so its `close` takes in that line's quotes and indent.
      if (/^ {2,}$/.test(text.slice(cut, lineEnd))) return endWordsAt(cut, backslash, next);
      const close = `${text.slice(next, inner.end)}${closers.slice(closing[0].length)}`;
      const line = `${backslash}${close}${newMarker}${emptyBox}${openers} `;
      edits.push({ end: next, start: cut, text: line });
      const shift = newWidth - oldWidth;
      shiftLaterLines(text, head, end, found.item, shift, found.quotes, edits, false, next);
      return {
        kind: "plan",
        plan: { caret: cut + line.length - 1 + leftLine.shift, edits, intent },
      };
    }
    // A link keeps the blanks before the caret that GFM reads as words inside its brackets, past
    // the closing delimiters of the marks inside it, and opens again before the next line's
    // blanks, where those marks open after them.
    const linkEnd =
      linkClosers === "" ? cut : cut + text.slice(cut, place).replace(/[ \t]+$/, "").length;
    const linkNext = linkOpeners === "" ? next : wordsAfterLine(text, lineEnd, /^\r?/);
    reopens =
      linkNext === next
        ? [{ end: next, start: next, text: openers }]
        : [
            { end: linkNext, start: linkNext, text: linkOpeners },
            { end: next, start: next, text: openers.slice(linkOpeners.length) },
          ];
    if (linkEnd === cut) {
      edits.push({ end: cut, start: cut, text: `${backslash}${closers}` });
    } else {
      edits.push(
        { end: cut, start: cut, text: `${backslash}${innerClosers}` },
        { end: linkEnd, start: linkEnd, text: linkClosers }
      );
    }
    closed = backslash.length + closers.length;
  }
  // An empty marker line splits where its words would start, before the later blocks.
  const { place: split, sublist } = blankMarkerLine
    ? { place: words, sublist: undefined }
    : newItemPlace(text, head, end, found.quotes, lineEnd);
  const ownLine = (): SplitForm => {
    const own: SourceEdit[] = [...edits];
    const markerLineAt = (blankMarkerLine ? head.end : split) + closed;
    const line = `${newMarker}${emptyBox}`;
    own.push({ end: split, start: split, text: line });
    // A task's new box keeps an empty first paragraph. Where its marker goes after the blank
    // lines, keep a blank line after the box too, so words typed there cannot join the later
    // paragraph. The caret stays on the box's line, before this added blank line.
    if (box !== undefined && split > lineEnd) {
      const at = split + 1;
      own.push({ end: at, start: at, text: quotedBlankLine(text, start, head) });
    }
    let newWords: LineOpenings["newWords"];
    let placedLine: number | undefined;
    if (
      reopens.length === 0 &&
      box === undefined &&
      !blankMarkerLine &&
      paragraph?.type === "paragraph" &&
      goesOn
    ) {
      const next = text.indexOf("\n", lineEnd) + 1;
      newWords = { at: sourceLine(text, next).contentStart, marker: "" };
      const shift = newWidth - oldWidth;
      placedLine = placeContinuation(text, head, newWidth, shift, found.quotes, next, own);
    }
    let rows: readonly number[] = [];
    if (table !== undefined && goesOn) {
      const under = text.indexOf("\n", text.indexOf("\n", lineEnd) + 1) + 1;
      rows = rowsOutsideTables(text, table, under, runEnd);
    }
    return {
      edits: own,
      escapes: [],
      intent,
      lineCaret: markerLineAt + line.length,
      openings: { newWords, rows },
      placedLine,
      reopens,
      writtenWidth: newWidth,
    };
  };
  const list =
    sublist === undefined || box !== undefined ? undefined : sublistAt(found.item, sublist.at);
  const listEnd = list === undefined ? undefined : blockEnd(text, list);
  if (sublist === undefined || list === undefined || listEnd === undefined) {
    return { form: ownLine(), kind: "form" };
  }
  const joined: SourceEdit[] = [...edits];
  joined.push({ end: sublist.at, start: split, text: newMarker });
  // The new item's content column, where each item of the sublist goes.
  const content = newHead.contentColumn;
  for (const [index, item] of list.children.entries()) {
    const itemHead = marker(text, item, found.quotes);
    const itemEnd = blockEnd(text, item);
    if (itemHead === undefined || itemEnd === undefined) return undefined;
    if (index === 0) {
      // The first item's marker follows the new marker on its line; its later lines move as far
      // as its content does. The new marker took the place of the whole indent before that
      // marker, the columns a tab holds past the split item's content column included, a piece
      // with no byte at the marker's start, so only the pieces after the marker are written.
      const tokenEnd = itemHead.at + itemHead.token.length;
      writeLine(sourceLine(text, itemHead.at), 0, itemHead.at, joined, tokenEnd);
      const moved = content + itemHead.width;
      const shift = moved - itemHead.contentColumn;
      shiftLines(text, itemHead.end, itemEnd, shift, itemDepth(text, itemHead), joined);
    } else {
      const indent = content - itemHead.baseColumn - (itemHead.needsQuoteSpace ? 1 : 0);
      const by = indent - itemHead.indent;
      moveItem(text, item, itemHead, by, itemHead.token, joined);
    }
  }
  return {
    form: {
      edits: joined,
      escapes: [],
      intent,
      joinedEnd: listEnd,
      // The caret ends right before the inner marker, at the start of the new item's words.
      lineCaret: split + closed + newMarker.length,
      openings: { rows: [] },
      reopens,
      writtenWidth: newWidth,
    },
    kind: "form",
    ownLine: ownLine(),
  };
}
