import { sourceLine } from "./textarea-list-box-reading";
import {
  type Item,
  lineStart,
  lineView,
  type PrefixPiece,
  type Probe,
  type SourceLine,
  sourceLead,
} from "./textarea-list-reading";

/** A list item's marker on its line as the box reads it, its columns, and what goes before a new
 *  marker of its list. */

/** The marker `piece` of `line`, read inside its first `quotes` quotes. */
function readMarker(
  text: string,
  line: SourceLine,
  piece: PrefixPiece,
  quotes: number
): ListMarker {
  const index = line.pieces.indexOf(piece);
  const before = { ...line, pieces: line.pieces.slice(0, index) };
  const { baseColumn, needsQuoteSpace, prefixEnd } = lineView(before, quotes);
  let paddingEnd = piece.end;
  for (const after of line.pieces.slice(index + 1)) {
    if (after.kind !== "space") break;
    paddingEnd = after.end;
  }
  let blanks = index;
  while (blanks > 0 && line.pieces[blanks - 1].kind === "space") blanks--;
  const earlier = before.pieces.some((part) => part.kind === "list");
  return {
    at: piece.start,
    baseColumn,
    contentColumn: piece.column + piece.width,
    empty: /^(?:\[[ x]\][ \t]*)?$/.test(text.slice(paddingEnd, line.end)),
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
    width: piece.width,
  };
}

/** An item's marker on its line, as the box reads it (`sourceLine`): where it starts (`at`) and
 *  its line ends (`end`), the marker itself (`token`) and the blanks after it (`padding`), the
 *  item's first `quotes` quotes, where they end in the line (`prefixEnd`), the column there
 *  (`baseColumn`) and whether the last takes no blank (`needsQuoteSpace`), the columns from there
 *  to the marker (`indent`), where the marker starts in its line (`indentEnd`), the columns from
 *  the marker to the item's content (`width`) and that content's column (`contentColumn`), as the
 *  parser sets them, and, where another item's marker comes before it on the line, where the
 *  blanks before it start and the quotes, written with spaces for the rest, that go before it on
 *  a line of its own (`split`). */
export interface ListMarker {
  readonly at: number;
  readonly baseColumn: number;
  readonly contentColumn: number;
  /** Whether the line holds nothing after its marker but maybe a task's box alone, `[ ]` or `[x]`:
   *  the empty item, or the empty task, that the Proof editor's own keys make there. `[X]` alone
   *  asks for no task in the editor (`taskFromBox`), which holds it as the item's words; GFM reads
   *  it as a task's box only before words on the next line (`openingWords`). */
  readonly empty: boolean;
  readonly end: number;
  readonly indent: number;
  readonly indentEnd: number;
  readonly needsQuoteSpace: boolean;
  readonly padding: string;
  readonly prefixEnd: number;
  readonly split?: { readonly start: number; readonly prefix: string };
  readonly token: string;
  readonly width: number;
}

/** The first marker of the line that starts at `start`, where only its first `quotes` quotes and
 *  blanks come before it. */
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

/** The marker of the item after one marked `token` in its list: the same bullet, or the next
 *  number with the same delimiter; undefined after 999999999, the largest number CommonMark
 *  reads, where a ten-digit number would be no marker. */
export function nextMarker(token: string): string | undefined {
  if (!/^\d/.test(token)) return token;
  const next = Number(token.slice(0, -1)) + 1;
  return next > 999_999_999 ? undefined : `${next}${token.at(-1)}`;
}

/** Whether the marker `head` reads ends its line, with only spaces or tabs after it. */
export function blankStart(head: ListMarker): boolean {
  return head.at + head.token.length + head.padding.length === head.end;
}

/** All keys use the parser's content column, including for a marker with no words. */
export function contentIndent(head: ListMarker): number {
  return head.contentColumn - head.baseColumn;
}

/** Whether the line that starts at `at` holds anything after its first `quotes` quotes. */
export function holdsWords(text: string, at: number, quotes: number): boolean {
  const line = sourceLine(text, at);
  const view = lineView(line, quotes);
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

/** A blank line inside the quotes of the line that starts at `start` that end by `prefixEnd`, as a
 *  marker (`ListMarker`) or `lineView` reads them: those quotes, with no blank after the last, and
 *  a line break. A list marker before a quote is written as spaces of its columns (`sourceLead`),
 *  since on the blank line it would open another item. */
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
 *  in a numbered list only an item numbered 1, written with one digit. */
export function interruptsParagraph(head: ListMarker): boolean {
  return !blankStart(head) && (/^[-+*]$/.test(head.token) || /^1[.)]$/.test(head.token));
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
