import { boxBlocks, micromarkBlocks, sourceLine } from "./textarea-list-box-reading";
import {
  editedText,
  joinEdits,
  type ListTabEdit,
  placeAfter,
  type SourceEdit,
} from "./textarea-list-edits";
import {
  contentIndent,
  followsParagraph,
  interruptingToken,
  type ListMarker,
  marker,
  markerAt,
  nextMarker,
  numberedMarker,
  selectionMarker,
  TASK_BOX_WIDTH,
  taskBoxAt,
} from "./textarea-list-marker";
import {
  boxOpensBelow,
  holdsBoxOrNothing,
  openingWords,
  opensItemContent,
} from "./textarea-list-place";
import { type MovedBlock, readsBack } from "./textarea-list-readback";
import {
  type Block,
  holderBlank,
  type Item,
  type List,
  lineEndAt,
  lineStart,
  lineView,
  type PrefixPiece,
  type SourceLine,
  sourceLead,
} from "./textarea-list-reading";
import {
  blockEnd,
  containingItems,
  endingParagraph,
  fits,
  holdsBlocks,
  inParagraph,
  type Located,
} from "./textarea-list-tree";

/**
 * The item moves both keys plan with: the re-indent of an item's lines, how an item put right
 * under a paragraph line is written there, the blank lines that go where a key puts more into an
 * empty item, and the lift of items out of their list. A key changes only the lines of the items
 * and blocks it moves; Tab's read-back (`readsBack`) and the newline key's contract hold back a
 * plan that would read another block otherwise.
 */

/** Whether `piece` is a quote's `>` or a list item's own: its marker, or its indent on a later
 *  line. A footnote definition's prefix, its label or its indent on a later line, is neither: a
 *  key keeps its columns (`lineTarget`, `writeLine`), and the marker line and each later line pass
 *  it over alike, so an ordinal names the same container on each. */
function quoteOrItem(piece: PrefixPiece): boolean {
  return piece.kind === "quote" || piece.kind === "list" || piece.role === "itemIndent";
}

/** The marker's container ordinal, counting quotes and list items (`quoteOrItem`), not its
 *  Markdown list depth. The same ordinal selects that item's indentation on a later line. */
export function itemDepth(text: string, head: ListMarker): number {
  let depth = 0;
  for (const piece of sourceLine(text, head.at).pieces) {
    if (piece.start === head.at && piece.kind === "list") return depth;
    if (quoteOrItem(piece)) depth++;
  }
  throw new Error("The item's marker is absent from its source line");
}

/** The whitespace piece at the container ordinal `depth`, or its insertion byte offset when
 *  that container has no whitespace piece. Quote-owned blanks and a footnote definition's indent
 *  are never the item's indent. */
function lineTarget(line: SourceLine, depth: number): PrefixPiece | number {
  const containers = line.pieces.filter(quoteOrItem);
  const indent = (piece: PrefixPiece | undefined) => piece?.kind === "space" && !holderBlank(piece);
  const own = containers[depth];
  if (own?.role === "itemIndent") return own;
  if (own !== undefined) {
    const before = line.pieces[line.pieces.indexOf(own) - 1];
    return before !== undefined && indent(before) ? before : own.start;
  }
  const last = line.pieces.at(-1);
  return last !== undefined && indent(last) ? last : line.contentStart;
}

/** Changes `target` by `shift` columns: a whitespace piece, or an insertion byte offset. A
 *  narrowing can consume preceding indentation too, but never a marker, a quote-owned blank or a
 *  footnote definition's prefix. `from` and `to` bound the original whitespace pieces to rewrite.
 *  An empty list marker gets one space; an empty quote's blanks keep their old columns, written as
 *  spaces, and a definition's label stays as written.
 *  Each piece gets its own edit so read-back still locates every marker. A tab cut by the content
 *  boundary leaves its remaining columns as spaces; bytes past that boundary stay untouched. */
export function writeLine(
  line: SourceLine,
  shift: number,
  target: PrefixPiece | number,
  edits: SourceEdit[],
  from = line.start,
  to = line.end
): void {
  const widths = new Map<PrefixPiece, number>();
  let remaining = shift;
  let targetIndex =
    typeof target === "number"
      ? line.pieces.findIndex((piece) => piece.start >= target)
      : line.pieces.indexOf(target);
  if (targetIndex < 0) targetIndex = line.pieces.length;
  if (typeof target !== "number") {
    const width = Math.max(0, target.columns + remaining);
    widths.set(target, width);
    remaining -= width - target.columns;
  }
  if (remaining < 0) {
    for (let index = targetIndex - 1; index >= 0 && remaining < 0; index--) {
      const piece = line.pieces[index];
      if (piece.kind !== "space" || holderBlank(piece)) break;
      if (piece.start < from) break;
      const width = Math.max(0, piece.columns + remaining);
      widths.set(piece, width);
      remaining -= width - piece.columns;
    }
  }
  if (typeof target === "number" && shift > 0) {
    const previous = line.pieces[targetIndex - 1];
    const quoteSpace = previous?.kind === "quote" ? 1 : 0;
    edits.push({ end: target, start: target, text: " ".repeat(shift + quoteSpace) });
  }
  let lastMarker = line.pieces.length - 1;
  while (lastMarker >= 0 && line.pieces[lastMarker].kind === "space") lastMarker--;
  const last = line.pieces[lastMarker];
  const emptyList = !line.verbatim && line.contentStart === line.end && last?.kind === "list";
  for (const [index, piece] of line.pieces.entries()) {
    if (piece.kind !== "space") continue;
    if (piece.start < from || piece.end > to) continue;
    let columns = widths.get(piece) ?? piece.columns;
    // CommonMark puts an empty item's content one column past its marker, whatever blanks follow.
    if (emptyList && index > lastMarker) columns = index === lastMarker + 1 ? 1 : 0;
    const spaces = " ".repeat(columns);
    if (piece.bytes !== spaces) edits.push({ end: piece.end, start: piece.start, text: spaces });
  }
  if (emptyList && last.end === line.end && last.end >= from && last.end <= to) {
    edits.push({ end: last.end, start: last.end, text: " " });
  }
  if (line.remainder > 0 && line.contentStart >= from && line.contentStart <= to) {
    edits.push({
      end: line.contentStart,
      start: line.contentStart,
      text: " ".repeat(line.remainder),
    });
  }
}

/** Whether `line` holds no words inside the container `depth` deep: no quote or marker of its own
 *  there, and only blanks from its block content on. */
function lineIsBlank(text: string, line: SourceLine, depth: number): boolean {
  const inner = line.pieces.filter(quoteOrItem).slice(depth);
  return (
    inner.every((piece) => piece.kind === "space") &&
    /^[ \t]*$/.test(text.slice(line.contentStart, line.end))
  );
}

/** Moves whole lines in [start, end) by `shift` columns at container ordinal `depth`. A partial
 *  first line belongs to the caller; blank lines move only when code or HTML holds them. A bare
 *  marker that starts at one of `bare` takes no space after it (`bareAboveBoxes`). */
export function shiftLines(
  text: string,
  start: number,
  end: number,
  shift: number,
  depth: number,
  edits: SourceEdit[],
  bare: ReadonlySet<number> = new Set()
): void {
  if (shift === 0) return;
  let at = lineStart(text, start);
  if (at < start) {
    const next = text.indexOf("\n", start);
    if (next === -1) return;
    at = next + 1;
  }
  while (at < end) {
    const line = sourceLine(text, at);
    const blank = lineIsBlank(text, line, depth);
    let lastQuote = line.pieces.length - 1;
    while (lastQuote >= 0 && line.pieces[lastQuote].kind !== "quote") lastQuote--;
    if (
      (!blank || line.verbatim) &&
      (!blank || line.end > (line.pieces[lastQuote]?.end ?? line.start))
    ) {
      const last = line.pieces.at(-1);
      const to = last?.kind === "list" && bare.has(last.start) ? last.start : line.end;
      writeLine(line, shift, lineTarget(line, depth), edits, line.start, to);
    }
    const next = text.indexOf("\n", at);
    if (next === -1) break;
    at = next + 1;
  }
}

/** Where the markers of the items among `nodes`, at any depth, start, of each item that opens its
 *  words on the line after its marker line with the task's box GFM reads there only while nothing
 *  follows the marker (`boxOpensBelow`): a key that moves their lines keeps those markers bare,
 *  as it does the marker of the item it moves (`moveItem`). */
function bareAboveBoxes(text: string, nodes: readonly Block[]): Set<number> {
  const bare = new Set<number>();
  const visit = (blocks: readonly Block[]) => {
    for (const node of blocks) {
      if (node.type === "list") {
        for (const item of node.children) {
          const at = item.position?.start.offset;
          const head = at === undefined ? undefined : markerAt(text, at);
          if (head !== undefined && boxOpensBelow(text, item, head)) bare.add(head.at);
          visit(item.children);
        }
      } else if (holdsBlocks(node)) {
        visit(node.children);
      }
    }
  };
  visit(nodes);
  return bare;
}

/** A new marker with no words cannot keep lazy paragraph lines without their missing containers.
 *  A lazy line keeps its own quotes and definition prefixes, and the marker line's containers past
 *  them go in after those (`sourceLead`). A missing quote follows directly; before any other piece,
 *  a last quote with no blank needs its own space so the following indent keeps its columns past
 *  the quote's content.
 *  A fence or HTML block that `item` leaves open holds the text's last line of only blanks, which
 *  the item's content column takes in full, though micromark ends the block, and the item, at
 *  that line's start, past `end`: past a new content column its blanks would be the block's, so it
 *  moves too. */
export function shiftLaterLines(
  text: string,
  head: ListMarker,
  end: number,
  item: Item,
  shift: number,
  quotes: number,
  edits: SourceEdit[],
  blankMarker: boolean,
  after: number
): void {
  const depth = itemDepth(text, head);
  const content = contentIndent(head);
  let lazy = blankMarker;
  for (let at = text.indexOf("\n", after) + 1; at > 0 && at < end; ) {
    const line = sourceLine(text, at);
    const view = lineView(line, quotes, head.definitions);
    const blank = lineIsBlank(text, line, depth);
    const holders = view.quotes === quotes && view.definitions === head.definitions;
    if (!blank && lazy && (!holders || view.indent < content)) {
      if (holders) {
        writeLine(line, content + shift - view.indent, lineTarget(line, depth), edits);
      } else {
        const marker = sourceLine(text, head.at);
        const own = marker.start + lineView(marker, view.quotes, view.definitions).prefixEnd;
        const to = marker.start + head.prefixEnd;
        const nextPiece = marker.pieces.find(
          (piece) =>
            piece.start >= own && piece.start < to && (piece.kind === "quote" || piece.columns > 0)
        );
        const containers = sourceLead(marker, to, own);
        const indent = " ".repeat(content + shift + (head.needsQuoteSpace ? 1 : 0));
        const quoteSpace = view.needsQuoteSpace && nextPiece?.kind !== "quote" ? " " : "";
        writeLine(line, -view.indent, lineTarget(line, depth), edits);
        edits.push({
          end: line.contentStart,
          start: line.contentStart,
          text: `${quoteSpace}${containers}${indent}`,
        });
      }
    } else {
      lazy = false;
      if (shift !== 0 && view.indent >= content && (!blank || line.verbatim)) {
        writeLine(line, shift, lineTarget(line, depth), edits);
      }
    }
    const next = text.indexOf("\n", at);
    if (next === -1) break;
    at = next + 1;
  }
  const open = item.position?.end.offset;
  if (shift === 0 || open === undefined || open <= end || text.includes("\n", open)) return;
  const line = sourceLine(text, open);
  if (
    lineIsBlank(text, line, depth) &&
    lineView(line, quotes, head.definitions).indent >= content
  ) {
    writeLine(line, shift, lineTarget(line, depth), edits);
  }
}

/** How a key writes the marker line of an item whose first block goes on it (`itemOpening`): the
 *  edits, where they start rewriting the line (`start`), and where the words they join onto it
 *  start (`words`), those of the innermost item where a list goes there too. */
export interface Opening {
  readonly edits: readonly SourceEdit[];
  readonly start: number;
  readonly words: number;
}

/** What the marker line of `item`, whose marker `head` reads, holds once its first block goes on
 *  it (`itemOpening`), where that line's content then starts at `column`: the edits that put that
 *  block's first line there, after the marker or the box and one space, or `words` where the line
 *  already holds the item's words, and `none` where the item holds nothing more or its first block
 *  cannot go there. A list goes there where it can interrupt a paragraph, a bullet list or one
 *  numbered from 1, and its first item's line then holds words, its own or those its first block
 *  puts there in turn; its marker keeps its column past the item's content column. Over another
 *  block, a box alone is the words CommonMark reads. */
function markerLineOpening(
  text: string,
  item: Item,
  head: ListMarker,
  quotes: number,
  column: number
): Opening | "words" | "none" {
  if (!holdsBoxOrNothing(text, head)) return "words";
  const opening = openingWords(text, item, head);
  // The marker's padding, or the blanks after a box, become one space, and the line break and
  // the next line's quotes and indent go.
  const put = (padding: number, end: number, blanks = " "): Opening => ({
    edits: [
      { end: head.end, start: padding, text: blanks },
      { end, start: head.end, text: "" },
    ],
    start: padding,
    words: end,
  });
  if (head.wordsStart < head.end) {
    return opening === undefined ? "words" : put(head.wordsStart + TASK_BOX_WIDTH, opening);
  }
  if (opening !== undefined) {
    const joined = put(head.tokenEnd, opening);
    return { ...joined, edits: [...joined.edits, ...boxAsWords(text, head, opening, column)] };
  }
  const first = item.children[0];
  const start = first?.position?.start.offset;
  if (start === undefined || start <= head.end || first.type !== "list") return "none";
  const inner = first.children[0];
  const innerHead = inner === undefined ? undefined : marker(text, inner, quotes);
  if (innerHead === undefined || !interruptingToken(innerHead.token)) return "none";
  const past = Math.max(0, innerHead.indent - contentIndent(head));
  const innerColumn = column + past + innerHead.token.length + 1;
  const rest = markerLineOpening(text, inner, innerHead, quotes, innerColumn);
  if (rest === "none") return "none";
  const own = put(head.tokenEnd, innerHead.at, " ".repeat(1 + past));
  if (rest === "words") return own;
  return { ...own, edits: [...own.edits, ...rest.edits], words: rest.words };
}

/** The edit that keeps the task's box at `at`, which opens the words of the item whose marker
 *  `head` reads on the line after its marker line, the words it is, once a key joins that line
 *  onto the marker line at `column` (`markerLineOpening`): GFM reads it as words where it is not
 *  the item's first content (`opensItemContent`), as where a blank follows the marker, and on the
 *  marker line as the item's task box where it is one at that column, as a `[\t]` box is only
 *  where its tab is one column wide (`taskBoxAt`), so its `[` takes a backslash, as the Proof
 *  editor writes it there; the box's bytes stay. None where GFM reads it as the item's box
 *  already, where no box opens the words there, and where the line holds columns of a tab its
 *  indent cuts, which the join writes before the words: the key then writes the task, and the
 *  read-back refuses it (`readsBack`). */
function boxAsWords(text: string, head: ListMarker, at: number, column: number): SourceEdit[] {
  if (!taskBoxAt(text, at, "gfm", column) || opensItemContent(text, head.at, at)) return [];
  if (sourceLine(text, at).remainder > 0) return [];
  return [{ end: at + 1, start: at, text: "\\[" }];
}

/** How the item whose marker `head` reads is written where its line opens right after a paragraph
 *  that ends at `paragraphEnd` (`followsParagraph`), as the Proof editor writes it there, where its
 *  marker line holds nothing but its marker and a task's box: such a marker cannot open an item
 *  after a paragraph line, since CommonMark reads it as more of the paragraph's words, or `-` as a
 *  setext underline that makes them a heading. Where the item opens with a paragraph on the next
 *  line, or with a list that can go on the marker line, its first block's first line goes there
 *  (`- more`, `- [ ] more`, `- - kid`): the line break and the next line's indent go, and the
 *  first edit ends at the marker line's end, which then stands right before the words or the
 *  inner marker. `column` is where that line's content then starts (`movedColumn`). Undefined
 *  where the line opens right after no paragraph, and where the item holds nothing more or opens
 *  with another block, such as code, a quote or a heading: the key then moves the marker line as
 *  it stands, and the read-back refuses a move that the paragraph would take in. Undefined too for
 *  a box alone over another block, which CommonMark reads as words, and for a marker after
 *  another on its line. */
export function itemOpening(
  text: string,
  item: Item,
  head: ListMarker,
  paragraphEnd: number | undefined,
  quotes: number,
  column: number
): Opening | undefined {
  if (head.split !== undefined || !followsParagraph(text, head, paragraphEnd)) return undefined;
  const line = markerLineOpening(text, item, head, quotes, column);
  return line === "words" || line === "none" ? undefined : line;
}

/** The column, from the start of its line, at which the content of the item whose marker `head`
 *  reads starts once a key moves the marker `by` columns and writes `token` for it, as the parser
 *  sets its content column: past the line's quotes and the prefixes that hold the item, or, for a
 *  marker split onto a line of its own, past that line's prefix, which writes a footnote
 *  definition's label as the four columns of a later line, not as the label's own columns. */
export function movedColumn(head: ListMarker, by: number, token: string): number {
  const nextIndent = head.indent + by;
  const quoteSpace = head.needsQuoteSpace && nextIndent > 0 ? 1 : 0;
  const base = head.split === undefined ? head.baseColumn : head.split.prefix.length;
  return base + quoteSpace + contentIndent(head) + by + token.length - head.token.length;
}

/** Re-indents the source lines of `item`, whose marker `head` reads: its marker line by `by`, with
 *  `token` as its marker, and each later line with words, or of code or of an HTML block kept as
 *  written, by as far as the item's content moves (`shiftLines`). Each line is written as the box
 *  reads it (`writeLine`): every blank before its block's content becomes spaces of its columns,
 *  the item's own takes the move, and every byte from the content on stays. The item's content
 *  column is the parser's, so it moves with the marker and its token's width. Where the item lands
 *  right under a paragraph line, `opening` writes its marker line as the Proof editor writes it
 *  there (`itemOpening`). Adds the changes to `edits` and returns where the item ends, at the end
 *  of the last line it holds (`blockEnd`), the column the item's content then starts at
 *  (`column`) and that column counted from where the line's quotes end (`content`). */
export function moveItem(
  text: string,
  item: Item,
  head: ListMarker,
  by: number,
  token: string,
  edits: SourceEdit[],
  opening?: Opening
): { readonly column: number; readonly content: number; readonly end: number } | undefined {
  const end = blockEnd(text, item);
  if (end === undefined) return undefined;
  const nextIndent = head.indent + by;
  const quoteSpace = head.needsQuoteSpace && nextIndent > 0 ? 1 : 0;
  const line = sourceLine(text, head.at);
  const depth = itemDepth(text, head);
  // The opening rewrites the marker line from where it starts on, so the line's own writing stops
  // before it and puts no space after a bare marker there. Nor does a bare marker take one where
  // its item's words open on the next line with the task's box GFM reads only while nothing
  // follows the marker (`boxOpensBelow`).
  const limit =
    opening !== undefined
      ? opening.start - 1
      : boxOpensBelow(text, item, head)
        ? head.at
        : head.end;
  if (head.split !== undefined) {
    edits.push({
      end: head.at,
      start: head.split.start,
      text: `\n${head.split.prefix}${" ".repeat(nextIndent + quoteSpace)}`,
    });
    writeLine(line, 0, head.at, edits, head.at, limit);
  } else if (by !== 0 || token !== head.token || opening !== undefined) {
    // Adopted siblings can already be at their destination; rewriting their prefixes would change unmoved tabs.
    writeLine(line, by, lineTarget(line, depth), edits, line.start, limit);
  }
  if (token !== head.token) {
    edits.push({ end: head.tokenEnd, start: head.at, text: token });
  }
  const delta = by + token.length - head.token.length;
  const content = contentIndent(head) + delta;
  let rest = head.end;
  if (opening !== undefined) {
    edits.push(...opening.edits);
    const inner = opening.words;
    rest = lineEndAt(text, inner);
    writeLine(sourceLine(text, inner), 0, inner, edits, inner);
  }
  shiftLines(text, rest, end, delta, depth, edits, bareAboveBoxes(text, item.children));
  return { column: movedColumn(head, by, token), content, end };
}

/** The edit that takes out the blank lines between the marker line of an empty item, whose marker
 *  `head` reads, and the line that starts at `next`, where a key puts what stands from that line
 *  on into that item: CommonMark ends an item that holds nothing at a blank line after its marker
 *  line, as an item may begin with one blank line only, so with those blank lines it would leave
 *  what the key put there out of the item, where the Proof editor stores it in the item. Tab puts
 *  an item into such an item (`itemTabEdit`, and `sinkItem` in `textarea-list-tab.ts`), and
 *  Shift+Tab puts into an empty item it lifts the first later item of its list, or, where none
 *  follows it, the blocks after that list (`liftItems`). Undefined where no blank line comes
 *  between. */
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

/** A list a key puts an item right after the last item of: that item's marker (`last`) and where
 *  the markers of the list's items start (`items`). */
export interface Sublist {
  readonly last: string;
  readonly items: readonly number[];
}

/** The list `other` ends with, inside `quotes` quotes; undefined where `other` ends with no list,
 *  or where its last item's marker cannot be read. */
export function sublistOf(text: string, other: Item, quotes: number): Sublist | undefined {
  const nested = other.children.at(-1);
  if (nested?.type !== "list") return undefined;
  const last = nested.children.at(-1);
  const token = last === undefined ? undefined : selectionMarker(text, last, quotes)?.token;
  if (token === undefined) return undefined;
  const items = nested.children.flatMap((item) => item.position?.start.offset ?? []);
  return { items, last: token };
}

/** The marker an item marked `token` takes where Tab puts it in a sublist, as the Proof editor
 *  writes it there. Right after an item marked `last` of its own kind, numbered or bullets, it
 *  joins that item's list, as the editor joins a list of its kind whatever its bullet or
 *  delimiter: it keeps `token` where that is a bullet of the same character or a number with the
 *  same delimiter, and takes the marker after `last`'s otherwise (`nextMarker`). A numbered item
 *  takes 1 with that list's delimiter where Dispatch's reading holds none of that list's earlier
 *  items there (`held`, `dispatchHoldsAny`), as after a line of only markers it reads as the words
 *  above: only 1 can interrupt those words. After an item of the other kind, or none, it opens a
 *  list of its own, a numbered one at 1, the one number whose list can interrupt a paragraph. */
function sinkToken(token: string, last: string | undefined, held: boolean): string {
  const numbered = numberedMarker(token);
  if (last === undefined || numberedMarker(last) !== numbered) {
    return numbered ? `1${token.at(-1)}` : token;
  }
  if (numbered && !held) return `1${last.at(-1)}`;
  return last.at(-1) === token.at(-1) ? token : (nextMarker(last) ?? last);
}

/** The marker the item whose marker `head` reads takes where a key, once `edits` are made, puts it
 *  right after `sublist`, the list the item it goes in ends with, or after none (`sinkToken`): the
 *  item joins that list where it is of the item's kind, and opens a list of its own otherwise.
 *  Also returns `sublist` as the next item put right after this one reads it: this item's marker
 *  last, and this item among its items. */
export function joinSublist(
  text: string,
  edits: readonly SourceEdit[],
  sublist: Sublist | undefined,
  head: ListMarker
): { readonly token: string; readonly sublist: Sublist } {
  const held =
    sublist === undefined ||
    !numberedMarker(head.token) ||
    dispatchHoldsAny(text, edits, head.at, sublist.items);
  const token = sinkToken(head.token, sublist?.last, held);
  return { sublist: { items: [...(sublist?.items ?? []), head.at], last: token }, token };
}

/** The items of the list that holds the item whose marker starts at `at` among `nodes`, up to and
 *  with that item; undefined where no item's marker starts there. */
function itemsUpTo(nodes: readonly Block[], at: number): readonly Item[] | undefined {
  for (const node of nodes) {
    if (node.type === "list") {
      const index = node.children.findIndex((item) => item.position?.start.offset === at);
      if (index !== -1) return node.children.slice(0, index + 1);
    }
    if (holdsBlocks(node)) {
      const found = itemsUpTo(node.children, at);
      if (found !== undefined) return found;
    }
  }
  return undefined;
}

/** Whether Dispatch's reading (`micromarkBlocks`) of `text`, as a lift leaves it up to the line of
 *  the lifted item whose marker `head` reads, holds an item of the list of the item whose marker
 *  `parent` reads at that item or before it. It holds none where that list's items stand on lines
 *  of only markers right under an item's words, which it reads as those words. The lift leaves the
 *  lines before the lifted item's as they were, and no later line makes an earlier line an item or
 *  takes one away, so the reading of the whole text answers for them. Where the lifted item's
 *  marker follows `parent`'s on their line, the lift leaves `parent`'s marker last there, an
 *  empty item, which CommonMark lets start no list where a paragraph is open on the line above. */
function dispatchHoldsList(text: string, parent: ListMarker, head: ListMarker): boolean {
  const earlier = itemsUpTo(boxBlocks(text), parent.at);
  if (earlier === undefined) return true;
  const blocks = micromarkBlocks(text);
  const read = containingItems(blocks);
  const above = lineStart(text, parent.at) - 1;
  const emptied = head.split !== undefined && above > 0 && inParagraph(blocks, above - 1);
  return earlier.some((item) => {
    const at = item.position?.start.offset;
    return at !== undefined && read.has(at) && !(emptied && at === parent.at);
  });
}

/** Whether Dispatch's reading (`micromarkBlocks`) of `text` once `edits` are made, up to the line
 *  where the marker at `at` then stands, holds an item at any of `earlier`, offsets of `text`. It
 *  holds none where those items stand on lines of only markers right under an item's words. */
function dispatchHoldsAny(
  text: string,
  edits: readonly SourceEdit[],
  at: number,
  earlier: readonly number[]
): boolean {
  const sorted = [...edits].sort((a, b) => a.start - b.start);
  const place = placeAfter(sorted);
  const written = editedText(text, sorted);
  const read = containingItems(micromarkBlocks(written.slice(0, lineStart(written, place(at)))));
  return earlier.some((offset) => read.has(place(offset)));
}

/** Shift+Tab on the items of `list` at the indexes `lifted`, in order: each moves out to the
 *  marker column of `parent`, the item the list stands in, and the items after it, up to the
 *  next one lifted, move with their subtrees to its content column, so they stay at their level
 *  as its children. Where the first of those items follows the paragraph the lifted item ends
 *  with and its marker line holds nothing but its marker and a task's box, it is written as the
 *  Proof editor writes it there (`itemOpening`), with its first block on its marker line when it
 *  can go there. Where the first lifted item's marker follows `parent`'s on their line, as
 *  Bravo's in `- - Bravo`, the lift leaves that line with `parent`'s marker last, after the
 *  markers before it, if any, and with nothing after it. The blocks `after`, which follow the list
 *  in `parent`'s item, go in the last lifted item, where the Proof editor puts them: each of their
 *  lines moves as far as that item's content column then stands from `parent`'s, so they stand as
 *  far into it as they stood in `parent`'s item, but where they would then start in the last item
 *  it takes in, they go to its content column. The lift adds no blank line: it writes the plain
 *  move, and the read-back decides with the box's reading, in which a line of bare markers under
 *  an item's words holds empty items (`emptyItemChain`). A lifted item that holds nothing, its
 *  marker on a line of its own or after `parent`'s, would end at a blank line after its marker
 *  line, empty, and leave what it takes in out of it: the first later item of its list, or, where
 *  it ends the list, the blocks. The blank lines between its marker line and those go
 *  (`blanksAfterEmptyItem`). A task's box alone on that line is words to CommonMark, so no blank
 *  line ends that item: the blank lines stay, and keep its empty first paragraph apart from what
 *  follows, as the Proof editor holds it. Each lifted item joins `parent`'s list, as the editor
 *  lifts it: it takes that list's bullet, or its delimiter and the number after the item it comes
 *  right after (`nextMarker`), while the items after `parent` keep theirs. Where Dispatch's reading
 *  holds no item of that list before the first lifted item (`dispatchHoldsList`), that item opens
 *  the list there, numbered 1, the one number that can interrupt the words above it. The items a
 *  lifted item takes in join the list of their kind it ends with, whatever that list's bullet or
 *  delimiter, as the editor joins them (`joinSublist`). Adds the changes to `edits` and each block
 *  it moves to `moved`, with where it then stands (`readsBack`): each lifted item beside `parent`,
 *  each item after it in the last lifted item before that item, and each block of `after`, each
 *  item of a list among them, in the last lifted item. Returns where the last line it changes
 *  ends. */
export function liftItems(
  text: string,
  list: List,
  lifted: readonly number[],
  parent: ListMarker,
  after: readonly Block[],
  quotes: number,
  edits: SourceEdit[],
  moved: MovedBlock[]
): number | undefined {
  const lift: Lift = {
    adopted: [],
    adoptedNumber: 0,
    beside: parent.token,
    count: 0,
    end: undefined,
    joins: undefined,
    last: undefined,
    takenIn: undefined,
  };
  for (let index = lifted[0]; index < list.children.length; index++) {
    const lifts = index === lifted[lift.count];
    if (!liftStep(text, list, index, lifts, parent, quotes, lift, edits, moved)) return undefined;
  }
  return liftBlocksAfter(text, list, parent, after, quotes, lift, edits, moved);
}

/** Where a lift (`liftItems`) stands as it moves the items of a list, in order. */
interface Lift {
  /** The last lifted item: its index in the list, its marker, and where its content then starts,
   *  its column (`column`) and that column after its quotes (`content`). */
  last:
    | {
        readonly index: number;
        readonly head: ListMarker;
        readonly column: number;
        readonly content: number;
      }
    | undefined;
  /** How many items it has lifted. */
  count: number;
  /** The marker of the item in `parent`'s list that the next lifted item comes right after. */
  beside: string;
  /** The markers of the items the last lifted item has taken in so far, and the number of the
   *  last. */
  adopted: number[];
  adoptedNumber: number;
  /** The list of the adopted items' kind that the last lifted item ends with, which they join. */
  joins: Sublist | undefined;
  /** The last item taken in: the marker written for it, where its content then starts, after its
   *  quotes, whether it holds nothing, and where its marker line ends. */
  takenIn:
    | {
        readonly token: string;
        readonly content: number;
        readonly empty: boolean;
        readonly end: number;
      }
    | undefined;
  /** Where the last line it changed ends. */
  end: number | undefined;
}

/** Moves the item at `index` of `list` for `liftItems`, with `lift` where it stands: out beside
 *  `parent` where it `lifts`, into the last lifted item otherwise, with the marker `liftToken`
 *  gives it. False where its marker cannot be read or a line it moves has no place in the source. */
function liftStep(
  text: string,
  list: List,
  index: number,
  lifts: boolean,
  parent: ListMarker,
  quotes: number,
  lift: Lift,
  edits: SourceEdit[],
  moved: MovedBlock[]
): boolean {
  const item = list.children[index];
  const head = selectionMarker(text, item, quotes);
  if (head === undefined) return false;
  const token = liftToken(text, list, parent, head, lifts, lift, edits);
  const { last } = lift;
  const by =
    (lifts || last === undefined
      ? parent.indent
      : last.column - head.baseColumn - (head.needsQuoteSpace ? 1 : 0)) - head.indent;
  // The first adopted item comes right after the lifted item's last paragraph, where one ends
  // it. Where its marker line holds nothing but its marker and box, it goes on as the document
  // editor writes it there (`itemOpening`).
  const firstAdopted = !lifts && last !== undefined && index === last.index + 1;
  const paragraphEnd = firstAdopted ? endingParagraph(list.children[last.index]) : undefined;
  const opening = itemOpening(text, item, head, paragraphEnd, quotes, movedColumn(head, by, token));
  // A lifted item that holds nothing keeps the first item it takes in only with no blank line
  // between them.
  if (firstAdopted && list.children[last.index].children.length === 0) {
    const blanks = blanksAfterEmptyItem(text, last.head, head.at - head.indentEnd);
    if (blanks !== undefined) edits.push(blanks);
  }
  const placed = moveItem(text, item, head, by, token, edits, opening);
  if (placed === undefined) return false;
  if (lifts) {
    moved.push({ at: head.at, marker: token, to: { item: parent.at, kind: "beside" } });
    const sublist = sublistOf(text, item, quotes);
    lift.last = { column: placed.column, content: placed.content, head, index };
    lift.count++;
    lift.beside = token;
    lift.adopted = [];
    lift.takenIn = undefined;
    lift.joins =
      sublist !== undefined && numberedMarker(sublist.last) === Boolean(list.ordered)
        ? sublist
        : undefined;
  } else if (last !== undefined) {
    moved.push({ at: head.at, marker: token, to: { item: last.head.at, kind: "into" } });
    const empty = item.children.length === 0;
    lift.takenIn = { content: placed.content, empty, end: head.end, token };
  }
  lift.end = placed.end;
  return true;
}

/** The marker `liftItems` writes for the item of `list` whose marker `head` reads, where `edits`
 *  are made so far: where it `lifts`, the marker after the one it comes right after in `parent`'s
 *  list (`nextMarker`), or 1 for the first, where Dispatch's reading holds no item of that list
 *  there (`dispatchHoldsList`); otherwise the marker of an item the last lifted item takes in
 *  (`takenInToken`). */
function liftToken(
  text: string,
  list: List,
  parent: ListMarker,
  head: ListMarker,
  lifts: boolean,
  lift: Lift,
  edits: readonly SourceEdit[]
): string {
  if (!lifts) return takenInToken(text, list, head, lift, edits);
  // Start the list at 1 again where Dispatch's reading holds none of its earlier items there.
  const opens =
    lift.last === undefined &&
    numberedMarker(parent.token) &&
    !dispatchHoldsList(text, parent, head);
  if (opens) return `1${parent.token.at(-1)}`;
  return nextMarker(lift.beside) ?? lift.beside;
}

/** The marker of an item of `list`, whose marker `head` reads, that the last lifted item takes in,
 *  where `edits` are made so far, kept in `lift` for the next: it joins the list of its kind that
 *  item ends with, whatever that list's bullet or delimiter, as the editor puts it there
 *  (`joinSublist`). Otherwise Proof's lift wraps the items it takes in in a new sublist under the
 *  lifted item: bullets keep their own, and a numbered list counts from 1, so CommonMark does not
 *  read it as a lazy continuation, and from 1 again where Dispatch's reading holds none of its
 *  earlier items there. */
function takenInToken(
  text: string,
  list: List,
  head: ListMarker,
  lift: Lift,
  edits: readonly SourceEdit[]
): string {
  if (lift.joins !== undefined) {
    const joined = joinSublist(text, edits, lift.joins, head);
    lift.joins = joined.sublist;
    return joined.token;
  }
  if (!list.ordered) return head.token;
  const holds = lift.adopted.length > 0 && dispatchHoldsAny(text, edits, head.at, lift.adopted);
  lift.adoptedNumber = holds ? lift.adoptedNumber + 1 : 1;
  lift.adopted.push(head.at);
  return `${lift.adoptedNumber}${head.token.at(-1)}`;
}

/** Moves `after`, the blocks after `list` in `parent`'s item, into the last lifted item for
 *  `liftItems`, once `lift` has moved the list's items: each line as far as that item's content
 *  column then stands from `parent`'s, or, where they would then start in the last item it takes
 *  in, to its content column. The lists that open them and would join the list that item then
 *  ends with, or one another, keep apart with other bullets or delimiters (`apartEdits`). Returns
 *  where the last line the lift changes ends; undefined where it lifted nothing or a block has no
 *  place in the source. */
function liftBlocksAfter(
  text: string,
  list: List,
  parent: ListMarker,
  after: readonly Block[],
  quotes: number,
  lift: Lift,
  edits: SourceEdit[],
  moved: MovedBlock[]
): number | undefined {
  const { end, last, takenIn } = lift;
  if (end === undefined || last === undefined) return undefined;
  const first = after[0]?.position?.start.offset;
  if (first === undefined) return end;
  for (const block of after) {
    for (const node of block.type === "list" ? block.children : [block]) {
      const at = node.position?.start.offset;
      if (at === undefined) return undefined;
      moved.push({ at, to: { item: last.head.at, kind: "into" } });
    }
  }
  const blocksEnd = blockEnd(text, after[after.length - 1]);
  if (blocksEnd === undefined) return undefined;
  const blocksStart = lineStart(text, first);
  const endsList = last.index === list.children.length - 1;
  // The blank lines after the last lifted item's marker line go where that item ends the list and
  // holds nothing.
  const blanks =
    endsList && list.children[last.index].children.length === 0
      ? blanksAfterEmptyItem(text, last.head, blocksStart)
      : undefined;
  if (blanks !== undefined) edits.push(blanks);
  let shift = last.content - contentIndent(parent);
  // Blocks that would start at or past the content column of the last item taken in would read
  // in that item, unless it holds nothing and a blank line ends it before them; they go to the
  // lifted item's content column, where the editor puts them.
  const firstIndent = lineView(sourceLine(text, blocksStart), quotes, parent.definitions).indent;
  const ended = takenIn?.empty === true && /\n[ \t>]*\n/.test(text.slice(takenIn.end, blocksStart));
  if (takenIn !== undefined && !ended && firstIndent + shift >= takenIn.content) {
    shift = last.content - firstIndent;
  }
  shiftLines(
    text,
    blocksStart,
    blocksEnd,
    shift,
    itemDepth(text, parent),
    edits,
    bareAboveBoxes(text, after)
  );
  // The lifted item ends with the list its taken-in items stand in, or else with its own.
  const ending = takenIn?.token ?? sublistOf(text, list.children[last.index], quotes)?.last;
  const apart = apartEdits(text, after, ending, quotes);
  edits.push(...apart);
  if (shift !== 0 || apart.length > 0) return blocksEnd;
  return blanks !== undefined ? blocksStart : end;
}

/** The edits that keep the lists that open `after` apart from the list right before them once a
 *  lift puts them in one item, where the list before them ends with an item marked `last`:
 *  CommonMark reads two lists side by side as one where they share a bullet, or a delimiter, so
 *  where the first does, each of its items takes another, its number kept, as the editor writes
 *  two lists side by side: one the list right after it lacks, where a bullet is left for that.
 *  Where the one left is that list's own, as two delimiters leave none, that list takes another
 *  in turn, and so on until a list's new mark differs from the next one's or no list follows.
 *  None where `after` opens with no list, or with one of the other kind or mark. */
function apartEdits(
  text: string,
  after: readonly Block[],
  last: string | undefined,
  quotes: number
): SourceEdit[] {
  if (last === undefined) return [];
  const marked = (block: Block | undefined) => {
    if (block?.type !== "list" || block.children[0] === undefined) return undefined;
    const mark = selectionMarker(text, block.children[0], quotes)?.token.at(-1);
    return mark === undefined ? undefined : { list: block, mark };
  };
  const marks = numberedMarker(last) ? [".", ")"] : ["-", "*", "+"];
  const apart: SourceEdit[] = [];
  let before = last.at(-1);
  for (let index = 0; index < after.length; index++) {
    const own = marked(after[index]);
    if (own === undefined || own.mark !== before) break;
    const next = marked(after[index + 1])?.mark;
    const others = marks.filter((each) => each !== own.mark);
    const other = others.find((each) => each !== next) ?? others[0];
    for (const item of own.list.children) {
      const head = selectionMarker(text, item, quotes);
      if (head === undefined) return [];
      apart.push({ end: head.tokenEnd, start: head.tokenEnd - 1, text: other });
    }
    before = other;
  }
  return apart;
}

/** The moves of a key's plan for one item: its edits, in the order the moves make them, each
 *  block it moves, with where it then stands (`readsBack`), and where the last line it changes
 *  ends. */
interface ItemMovePlan {
  readonly edits: SourceEdit[];
  readonly moved: MovedBlock[];
  readonly end: number;
}

/** Shift+Tab's plan for the item `found`: it moves out to the marker column of its parent item,
 *  and takes the later items of its list, and the blocks after that list in its parent's item,
 *  into it (`liftItems`). The item can be one whose marker follows another's on its line
 *  (`selectionMarker`). `unchanged` where it stands in no item, where its parent's marker cannot
 *  be read, or where it already stands at that marker's column; undefined where its own marker
 *  or a block the lift moves has no place in the source. Shift+Tab (`itemTabEdit`) and the newline
 *  key on the last empty item of a sublist (`emptyItemPlan`) both move the item with this plan. */
export function itemLiftPlan(text: string, found: Located): ItemMovePlan | "unchanged" | undefined {
  const quotes = found.quotes;
  const current = selectionMarker(text, found.item, quotes);
  if (current === undefined) return undefined;
  if (found.parent === undefined) return "unchanged";
  const parent = selectionMarker(text, found.parent, quotes);
  if (parent === undefined || parent.indent === current.indent) return "unchanged";
  const edits: SourceEdit[] = [];
  const moved: MovedBlock[] = [];
  const index = found.list.children.indexOf(found.item);
  const blocks = found.parent.children;
  const after = blocks.slice(blocks.indexOf(found.list) + 1);
  const end = liftItems(text, found.list, [index], parent, after, quotes, edits, moved);
  return end === undefined ? undefined : { edits, end, moved };
}

/** Tab's plan for the item `found`, whose own line starts at `start`: it moves into the item
 *  before it in its list, at that item's content column (`itemTabEdit`), and joins the list that
 *  item ends with, or opens one there (`joinSublist`). `unchanged` where no item comes before it,
 *  where that item's marker cannot be read, where the item already stands there with no blank line
 *  to take out, or where the move would nest blocks deeper than the Proof editor holds them
 *  (`fits`); undefined where its own marker or a line it moves has no place in the source. */
function itemSinkPlan(
  text: string,
  start: number,
  found: Located
): ItemMovePlan | "unchanged" | undefined {
  const quotes = found.quotes;
  const current = selectionMarker(text, found.item, quotes);
  if (current === undefined) return undefined;
  const previous = found.previous;
  if (previous === undefined) return "unchanged";
  const other = selectionMarker(text, previous, quotes);
  if (other === undefined) return "unchanged";
  const by = contentIndent(other) - current.indent;
  // Tab into an empty item takes out the blank lines that end that item before `found.item`.
  const blanks =
    previous.children.length > 0 ? undefined : blanksAfterEmptyItem(text, other, start);
  if (by === 0 && blanks === undefined) return "unchanged";
  if (!fits(found.item, found.depth + 2)) return "unchanged";
  const edits: SourceEdit[] = blanks === undefined ? [] : [blanks];
  const { token } = joinSublist(text, edits, sublistOf(text, previous, quotes), current);
  const column = movedColumn(current, by, token);
  const opening = itemOpening(text, found.item, current, endingParagraph(previous), quotes, column);
  const placed = moveItem(text, found.item, current, by, token, edits, opening);
  if (placed === undefined) return undefined;
  const moved: MovedBlock[] = [
    { at: current.at, marker: token, to: { item: other.at, kind: "into" } },
  ];
  return { edits, end: placed.end, moved };
}

/** The edit Tab, or Shift+Tab where `outdent`, makes for the item `found` whose own line starts at
 *  `start`. The item, and the item it moves by, can be one whose marker follows another's on its
 *  line (`selectionMarker`); Shift+Tab on such an item takes the later items of its list, and the
 *  blocks after that list in its parent's item, into it (`itemLiftPlan`). Tab puts the item at the
 *  content column of the item before it (`contentIndent`), which, for an empty item with no task box, is
 *  one column past the marker: two columns under `-`, three under `1.`, however many spaces or
 *  tabs follow the marker. Tab puts an item that lands right under the paragraph the item before
 *  it ends with as the Proof editor writes it there (`itemOpening`). Where Tab puts the item into
 *  an empty item that holds nothing, after blank lines that end that item in CommonMark, those
 *  blank lines go, as the editor stores the item there (`blanksAfterEmptyItem`), also where the
 *  item already stands at that item's content column. No other line changes: where the text the
 *  key writes would read a block outside the items and blocks it moves otherwise, or would not
 *  read those at their new place with their words (`readsBack`), the key changes nothing, as on
 *  the first item of a list. The changes are made in order of where they start, as a key can
 *  take out blank lines before the line it moves. */
export function itemTabEdit(
  text: string,
  start: number,
  found: Located,
  outdent: boolean
): ListTabEdit | undefined {
  const unchanged = { end: start, map: (position: number) => position, replacement: "", start };
  const plan = outdent ? itemLiftPlan(text, found) : itemSinkPlan(text, start, found);
  if (plan === "unchanged") return unchanged;
  if (plan === undefined) return undefined;
  const { edits, end, moved } = plan;
  // A sort keeps the order of edits at one offset: an indent put in before the marker it moves.
  edits.sort((a, b) => a.start - b.start);
  if (edits.length === 0 || !readsBack(text, edits, moved)) return unchanged;
  // Blank lines taken out before the item's line start the edit there.
  return joinEdits(text, Math.min(start, edits[0].start), end, edits);
}
