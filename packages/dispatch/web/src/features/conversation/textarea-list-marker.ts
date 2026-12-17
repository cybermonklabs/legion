import { sourceLine } from "./textarea-list-box-reading";
import { afterOpeners } from "./textarea-list-inline";
import {
  type Inline,
  type Item,
  lineStart,
  lineView,
  type PrefixPiece,
  type Probe,
  readEvents,
  type SourceLine,
  sourceLead,
} from "./textarea-list-reading";

/** A list item's marker on its line as the box reads it, its columns, what goes before a new
 *  marker of its list, and the task's box that can open its words. */

/** A task's box as each of two readers reads one (`taskBoxAt`). `gfm`: as GFM, and so a reader of
 *  the stored text and the Proof editor's own reading of Markdown, read one: `[`, then a space,
 *  `x`, `X`, or a tab that takes exactly one column there, then `]`, since micromark's task
 *  tokenizer takes a tab only where it reaches the next column. `editor`: as the Proof editor's own
 *  keys make a task of one typed in an item's words (`taskFromBox` in
 *  `packages/proof-editor/src/outliner-actions.ts`), `[ ]` and `[x]` alone. */
export type TaskBox = "gfm" | "editor";

/** The column `at` stands at in its line of `text`, each tab reaching the next multiple of four,
 *  as CommonMark counts a line's columns from its start whatever containers hold it. */
export function lineColumn(text: string, at: number): number {
  let column = 0;
  for (let index = lineStart(text, at); index < at; index++) {
    column = text[index] === "\t" ? column + 4 - (column % 4) : column + 1;
  }
  return column;
}

/** Whether `text` spells a task's box at `at` as some reader reads one (`TaskBox`): `[`, then a
 *  space, `x`, `X` or a tab, then `]`. Whether a reader reads it there is `taskBoxAt`'s. */
export function boxSpelledAt(text: string, at: number): boolean {
  return text[at] === "[" && text[at + 2] === "]" && /[ \txX]/.test(text[at + 1]);
}

/** Whether `text` holds a task's box at `at`, as `box` reads one (`TaskBox`), where `at` stands at
 *  `column` of its line: the column it stands at in `text`, or that of the place a key writes the
 *  box at. */
export function taskBoxAt(
  text: string,
  at: number,
  box: TaskBox,
  column = lineColumn(text, at)
): boolean {
  if (!boxSpelledAt(text, at)) return false;
  const state = text[at + 1];
  if (state === " " || state === "x") return true;
  return box === "gfm" && (state === "X" || (state === "\t" && column % 4 === 2));
}

/** The characters of a task's box (`taskBoxAt`): `[`, its state and `]`. */
export const TASK_BOX_WIDTH = 3;

/** Whether `line`, whose words start at `column` of their line, opens with a task's box GFM reads
 *  there (`taskBoxAt`), then a blank or the line's end. */
export function opensWithBox(line: string, column: number): boolean {
  return taskBoxAt(line, 0, "gfm", column) && /^(?:[ \t]|$)/.test(line.slice(TASK_BOX_WIDTH));
}

/** Whether `line`, a line's words from their start to the line's end, whose words start at
 *  `column` of their line, opens with a box that GFM or the box reads as a task's where it opens an
 *  item's words: one GFM reads there (`opensWithBox`) with words after it on its line, or before
 *  words of its paragraph that go on past the line (`goesOn`), or one the box reads alone as an
 *  empty task (`taskBoxAt`, `editor`). A backslash before it keeps it words. */
export function opensTask(line: string, column: number, goesOn: boolean): boolean {
  return (
    opensWithBox(line, column) &&
    (goesOn || /[^ \t]/.test(line.slice(TASK_BOX_WIDTH)) || taskBoxAt(line, 0, "editor"))
  );
}

/** Whether the box that opens the words of the item whose marker `head` reads, of which `nodes` are
 *  the inline nodes, asks for a task: a box the Proof editor's own keys make one of (`taskBoxAt`,
 *  `editor`) that opens a text node, with words right after it on its line, as in `[x]Zed`, which
 *  GFM reads as words, while a box that opens a link, as in `[x](a)`, is the link's words. Right
 *  after such a box the editor's Enter makes the item the task the box asks for. */
export function boxAsksTask(text: string, head: ListMarker, nodes: readonly Inline[]): boolean {
  const words = head.wordsStart;
  const boxEnd = words + TASK_BOX_WIDTH;
  const first = nodes[0];
  return (
    first?.type === "text" &&
    first.position?.start.offset === words &&
    taskBoxAt(text, words, "editor") &&
    boxEnd < head.end &&
    /[^ \t]/.test(text[boxEnd])
  );
}

/** Where a word typed right after the space the newline key puts after a box that asks for a task
 *  (`boxAsksTask`) begins, as an offset of the text before the key, the words after the box among
 *  `nodes` starting at `boxEnd`: past the opening delimiters of the marks those words open with
 *  (`afterOpeners`), as the editor's typing at the start of a task's words takes those marks, also
 *  before a code span; at `boxEnd` where the marks open with a hard break, a picture or an HTML
 *  tag, which the Proof editor holds with no mark, so a word typed before it takes none. */
export function boxWordsStart(text: string, nodes: readonly Inline[], boxEnd: number): number {
  const past = afterOpeners(text, nodes, boxEnd);
  let level = nodes;
  for (;;) {
    const node = level.find(
      ({ position }) =>
        (position?.start.offset ?? past + 1) <= past && past < (position?.end.offset ?? past)
    );
    if (node === undefined || node.type === "text" || node.type === "inlineCode") return past;
    if (!("children" in node)) return boxEnd;
    level = node.children;
  }
}

/** Whether `words`, the start of a line's words, opens with a character that can open block syntax
 *  there, as CommonMark and Dispatch read it: a list's bullet or, where `digits` asks for it, a
 *  number, a heading, a heading's underline, a thematic break, a quote, a code fence, an HTML
 *  block, a table's row, a directive or a reference definition. */
export function opensWithBlockOpener(
  words: string,
  { digits }: { readonly digits: boolean }
): boolean {
  return /^[-+*#=_>`~<|:[]/.test(words) || (digits && /^\d/.test(words));
}

/** Whether `line`, a line's words, opens with a directive, which Dispatch reads as a block or
 *  refuses where GFM reads words (`unsupportedDirectiveReason`): `:::` with more after it,
 *  `::name`, or `:name` on a line that holds a `{`. */
export function opensDirective(line: string): boolean {
  return /^:::.|^::[\w-]/.test(line) || (/^:[\w-]/.test(line) && line.includes("{"));
}

/** The state of the task's box that starts at `at` in `text` (`taskBoxAt`): `x` for a checked box,
 *  `x` or `X`, and a space for an unchecked one. */
export function taskBoxState(text: string, at: number): "x" | " " {
  return /[xX]/.test(text[at + 1]) ? "x" : " ";
}

/** An unchecked box in place of `box`, a task's box with the blanks after it: those blanks kept,
 *  one space where none follow it. */
export function uncheckedBox(box: string): string {
  return `[ ]${box.slice(TASK_BOX_WIDTH) || " "}`;
}

/** The marker `piece` of `line`, read inside its first `quotes` quotes. Each footnote definition
 *  whose prefix comes before the marker on its line holds the marker's item. */
function readMarker(
  text: string,
  line: SourceLine,
  piece: PrefixPiece,
  quotes: number
): ListMarker {
  const index = line.pieces.indexOf(piece);
  const before = { ...line, pieces: line.pieces.slice(0, index) };
  const { baseColumn, definitions, needsQuoteSpace, prefixEnd } = lineView(
    before,
    quotes,
    Number.POSITIVE_INFINITY
  );
  let paddingEnd = piece.end;
  for (const after of line.pieces.slice(index + 1)) {
    if (after.kind !== "space") break;
    paddingEnd = after.end;
  }
  let blanks = index;
  while (blanks > 0 && line.pieces[blanks - 1].kind === "space") blanks--;
  const earlier = before.pieces.some((part) => part.kind === "list");
  const rest = text.slice(paddingEnd, line.end);
  return {
    at: piece.start,
    baseColumn,
    contentColumn: piece.column + piece.width,
    definitions,
    empty: rest === "" || (taskBoxAt(text, paddingEnd, "editor") && /^\[.\][ \t]*$/.test(rest)),
    end: line.end,
    indent: piece.column - baseColumn,
    indentEnd: piece.start - line.start,
    needsQuoteSpace,
    padding: text.slice(piece.end, paddingEnd),
    prefixEnd,
    split: earlier
      ? { prefix: sourceLead(line, line.start + prefixEnd), start: line.pieces[blanks].start }
      : undefined,
    token: piece.bytes,
    tokenEnd: piece.start + piece.bytes.length,
    width: piece.width,
    wordsStart: paddingEnd,
  };
}

/** An item's marker on its line, as the box reads it (`sourceLine`): where it starts (`at`) and
 *  its line ends (`end`), the marker itself (`token`) and where it ends (`tokenEnd`), the blanks
 *  after it (`padding`) and where they end, where the item's words or its task's box start
 *  (`wordsStart`), the item's first `quotes` quotes and the footnote definitions that hold it
 *  (`definitions`, `lineView`), where they end in the line (`prefixEnd`), the column there
 *  (`baseColumn`) and whether the last quote takes no blank (`needsQuoteSpace`), the columns
 *  from there to the marker (`indent`), where the marker starts in its line (`indentEnd`), the
 *  columns from the marker to the item's content (`width`) and that content's column
 *  (`contentColumn`), as the parser sets them, and, where another item's marker comes before it
 *  on the line, where the blanks before it start and the quotes, written with spaces for the rest,
 *  that go before it on a line of its own (`split`). */
export interface ListMarker {
  readonly at: number;
  readonly baseColumn: number;
  readonly contentColumn: number;
  readonly definitions: number;
  /** Whether the line holds nothing after its marker but maybe a task's box alone, as the Proof
   *  editor's own keys make one (`taskBoxAt`, `editor`): the empty item, or the empty task, that
   *  those keys make there. `[X]` alone asks for no task in the editor, which holds it as the
   *  item's words; GFM reads it as a task's box only before words on the next line
   *  (`openingWords`). */
  readonly empty: boolean;
  readonly end: number;
  readonly indent: number;
  readonly indentEnd: number;
  readonly needsQuoteSpace: boolean;
  readonly padding: string;
  readonly prefixEnd: number;
  readonly split?: { readonly start: number; readonly prefix: string };
  readonly token: string;
  readonly tokenEnd: number;
  readonly width: number;
  readonly wordsStart: number;
}

/** The first marker of the line that starts at `start`, where no more than its first `quotes`
 *  quotes come before it, with any blanks. A footnote definition's prefix before it passes
 *  whatever `quotes` is: each such definition holds the marker's item, and the marker counts it
 *  (`definitions`, `readMarker`). */
export function markerLine(
  text: string,
  start: number,
  quotes = Number.POSITIVE_INFINITY
): ListMarker | undefined {
  const line = sourceLine(text, start);
  let seen = 0;
  for (const piece of line.pieces) {
    if (piece.kind === "list") return readMarker(text, line, piece, quotes);
    if (piece.kind === "quote" && ++seen > quotes) return undefined;
  }
  return undefined;
}

/** The marker that starts at `at`, also one after another marker on its line, read inside its
 *  first `quotes` quotes. */
export function markerAt(
  text: string,
  at: number,
  quotes = Number.POSITIVE_INFINITY
): ListMarker | undefined {
  const line = sourceLine(text, at);
  const piece = line.pieces.find((part) => part.kind === "list" && part.start === at);
  return piece === undefined ? undefined : readMarker(text, line, piece, quotes);
}

/** The list marker that starts at `at` in `text`, read from its bytes alone: a bullet, or a number
 *  of one to nine digits and its delimiter. It reads bytes, not the line's pieces (`markerAt`), as
 *  a reading may no longer be kept for a text read early in the key (`sourceLine`). */
export function markerToken(text: string, at: number): string | undefined {
  const token = /[-+*]|\d{1,9}[.)]/y;
  token.lastIndex = at;
  return token.exec(text)?.[0];
}

/** The columns of blanks a key writes after `token`, a new marker of the list of the item whose
 *  marker `head` reads: one where the new marker's line holds no words, and else those that keep
 *  that item's content column after a marker as wide, at least one (`holdsWords`). */
export function newMarkerPadding(
  head: Pick<ListMarker, "width">,
  token: string,
  holdsWords: boolean
): number {
  return holdsWords ? Math.max(1, head.width - token.length) : 1;
}

/** The columns from a new marker `token`, with `padding` after it, to its item's content
 *  (`width`), and that content's column (`contentColumn`), as the parser sets them, on a new line
 *  after `lead`, the quotes and indent a key writes before it, which hold no tab: the line with a
 *  word after the padding, read alone, which reads no other text. Each run of spaces in `lead` is
 *  shortened by whole tab stops, so no indent reads as code alone, while each tab of the padding
 *  reaches the column it reaches after the whole `lead`, and so do the columns that make the
 *  padding the item's or code's. */
export function newMarkerColumns(
  lead: string,
  token: string,
  padding: string
): Pick<ListMarker, "contentColumn" | "width"> {
  const short = lead.replace(/ +/g, (run) => " ".repeat(run.length % 4));
  const line = `${short}${token}${padding}x`;
  const { events, widths } = readEvents(line);
  for (const [kind, prefix] of events) {
    if (kind !== "enter" || prefix.type !== "listItemPrefix") continue;
    const width = prefix.start.offset === short.length ? widths.get(prefix) : undefined;
    if (width !== undefined) return { contentColumn: lead.length + width, width };
  }
  throw new Error("The new marker has no parser content column");
}

/** The marker of `item`, read on its own line inside `quotes` quotes: undefined where another
 *  item's marker comes before it on that line (`selectionMarker`). */
export function marker(text: string, item: Item, quotes: number) {
  const offset = item.position?.start.offset;
  if (offset === undefined) return undefined;
  const start = lineStart(text, offset);
  const result = markerLine(text, start, quotes);
  return result?.at === offset ? result : undefined;
}

/** Reads this node's marker even when outer list markers precede it on the same line.
 *  Those markers become continuation spaces, leaving the quotes and their content indentation.
 *  A lift separates the line at `split`; its other lines still move by their content columns. */
export function selectionMarker(text: string, item: Item, quotes: number): ListMarker | undefined {
  const at = item.position?.start.offset;
  return at === undefined ? undefined : markerAt(text, at, quotes);
}

/** The content a probe puts after the bare marker `candidate` reads: a space first where the marker
 *  has none after it, since CommonMark reads no marker in `-x`. */
export function probeAfter(candidate: ListMarker): Probe {
  return { at: candidate.end, text: candidate.padding === "" ? " x" : "x" };
}

/** Whether the line of the marker `head` opens right after a paragraph that ends at
 *  `paragraphEnd`. */
export function followsParagraph(text: string, head: ListMarker, paragraphEnd: number | undefined) {
  return (
    paragraphEnd !== undefined && text.indexOf("\n", paragraphEnd) + 1 === head.at - head.indentEnd
  );
}

/** Whether the item whose marker is `head` has nothing after its marker and stands on the line
 *  right after a paragraph that ends at `paragraphEnd` (`followsParagraph`). Such an item cannot
 *  interrupt the paragraph: CommonMark reads it as more of the paragraph's words, or under `-` as
 *  a setext underline. A task's box alone is words to CommonMark, so its item can interrupt it. */
export function continuesParagraph(
  text: string,
  head: ListMarker,
  paragraphEnd: number | undefined
): boolean {
  return followsParagraph(text, head, paragraphEnd) && blankStart(head);
}

/** Whether the list marker `token` is a number and its delimiter, not a bullet. */
export function numberedMarker(token: string): boolean {
  return /^\d/.test(token);
}

/** The marker of the item after one marked `token` in its list: the same bullet, or the next
 *  number with the same delimiter; undefined after 999999999, the largest number CommonMark
 *  reads, where a ten-digit number would be no marker. */
export function nextMarker(token: string): string | undefined {
  if (!numberedMarker(token)) return token;
  const next = Number(token.slice(0, -1)) + 1;
  return next > 999_999_999 ? undefined : `${next}${token.at(-1)}`;
}

/** Whether the marker `head` reads ends its line, with only spaces or tabs after it. */
export function blankStart(head: ListMarker): boolean {
  return head.wordsStart === head.end;
}

/** All keys use the parser's content column, including for a marker with no words. */
export function contentIndent(head: ListMarker): number {
  return head.contentColumn - head.baseColumn;
}

/** Whether the line that starts at `at` holds anything after its first `quotes` quotes and the
 *  prefixes of its first `definitions` footnote definitions (`lineView`). */
export function holdsWords(text: string, at: number, quotes: number, definitions: number): boolean {
  const line = sourceLine(text, at);
  const view = lineView(line, quotes, definitions);
  return /[^ \t]/.test(text.slice(line.start + view.prefixEnd, line.end));
}

/** What goes before a new marker of the list of the item whose marker `head` reads on the line
 *  that starts at `start`: the line's quotes, every other piece before them as spaces of its
 *  columns, and the item's indent as spaces, where each quote that takes no blank on the line, the
 *  last included, first takes one (`sourceLead`), so a marker after them stands at the item's
 *  column past its quotes, in each item the line stands in. No tab of the line goes there: a list
 *  key writes the columns of each line it writes as spaces, and the line keeps its own. */
export function innerLead(text: string, start: number, head: ListMarker): string {
  const quotes = sourceLead(sourceLine(text, start), start + head.prefixEnd);
  const quoteSpace = head.needsQuoteSpace && head.indent > 0 ? 1 : 0;
  return `${quotes}${" ".repeat(head.indent + quoteSpace)}`;
}

/** Whether a footnote's label stands before the marker `head` reads on the line that starts at
 *  `start`: a split at the start of that item keeps the label on its own line, with the new empty
 *  item, and the split item's line takes the definition's indent in place of its own prefix. */
export function labelBeforeMarker(text: string, start: number, head: ListMarker): boolean {
  return sourceLine(text, start).pieces.some(
    (piece) => piece.kind === "label" && piece.end <= head.at
  );
}

/** A blank line inside the quotes of the line that starts at `start` that end by `prefixEnd`, as a
 *  marker (`ListMarker`) or `lineView` reads them: those quotes, with no blank after the last, and
 *  a line break. A list marker before a quote is written as spaces of its columns (`sourceLead`),
 *  since on the blank line it would open another item, and a footnote definition's prefix before
 *  a quote as the four columns of the definition's later lines, as the quote stands in it. A
 *  definition's prefix past those quotes is left out: a blank line goes on with a definition with
 *  no indent, as with an item. */
export function quotedBlankLine(
  text: string,
  start: number,
  { prefixEnd }: Pick<ListMarker, "prefixEnd">
): string {
  const line = sourceLine(text, start);
  const limit = start + prefixEnd;
  for (let index = line.pieces.length - 1; index >= 0; index--) {
    const piece = line.pieces[index];
    if (piece.kind === "quote" && piece.end <= limit) {
      return `${sourceLead(line, piece.end)}\n`;
    }
  }
  return "\n";
}

/** Whether CommonMark lets the item whose marker `head` reads start on the line right after a
 *  paragraph's, rather than read it as more of the paragraph's words or, for a bare `-`, as a
 *  setext underline: an item with something after its marker, a task's box alone included, and
 *  of an interrupting kind (`interruptingToken`). */
export function interruptsParagraph(head: ListMarker): boolean {
  return !blankStart(head) && interruptingToken(head.token);
}

/** Whether a list item marked `token` can start right after a paragraph's line where it has
 *  something after its marker (`interruptsParagraph`): a bullet, and in a numbered list only an
 *  item numbered 1, written with one digit. */
export function interruptingToken(token: string): boolean {
  return /^[-+*]$/.test(token) || /^1[.)]$/.test(token);
}

/** Whether the marker that starts at `at` in `text` ends a run of three or more markers of one
 *  bullet, `-` or `*`, on its line, with only blanks between them. With nothing after them,
 *  CommonMark reads that run as a thematic break, not as list items, wherever it starts: at the
 *  line's start, or after a quote's `>` or a marker of another kind on the line, as `- - -` after
 *  `* ` or `> ` does. The newline key reads a marker line it empties with this rule
 *  (`emptiedLine`). */
export function endsBreakRun(text: string, at: number): boolean {
  const { pieces } = sourceLine(text, at);
  const own = pieces.findIndex((piece) => piece.kind === "list" && piece.start === at);
  const bullet = pieces[own]?.bytes;
  if (bullet !== "-" && bullet !== "*") return false;
  let run = 0;
  for (let index = own; index >= 0; index--) {
    const piece = pieces[index];
    if (piece.kind === "space") continue;
    if (piece.kind !== "list" || piece.bytes !== bullet) break;
    run++;
  }
  return run >= 3;
}
