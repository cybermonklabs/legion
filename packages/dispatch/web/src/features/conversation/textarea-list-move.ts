import { type MovedBlock, readsBack } from "./textarea-list-readback";
import {
  type Block,
  blockEnd,
  contentIndent,
  endingParagraph,
  fits,
  followsParagraph,
  holdsBoxOrNothing,
  type Item,
  interruptsParagraph,
  type List,
  type ListMarker,
  type Located,
  lineContinuesParagraph,
  lineEndAt,
  lineParagraph,
  lineStart,
  marker,
  openingWords,
  type PrefixPiece,
  quotedBlankLine,
  type SourceEdit,
  type SourceLine,
  selectionMarker,
  sourceLine,
} from "./textarea-list-source";

/**
 * The item moves both keys plan with: the re-indent of an item's lines (`writeLine`, `shiftLines`,
 * `moveItem`), how an item put right under a paragraph line is written there (`itemOpening`), the
 * blank lines that go where a key puts more into an empty item (`blanksAfterEmptyItem`), Tab and
 * Shift+Tab on one item (`itemTabEdit`), the lift of items out of their list (`liftItems`), and
 * the one edit that makes many source changes (`joinEdits`). A key changes only the lines of the
 * items and blocks it moves; the read-back of `textarea-list-readback.ts` holds back a plan that
 * would read another block otherwise. Tab and Shift+Tab over a caret or a selection plan with them
 * in `textarea-list-tab.ts`, and the newline key in `textarea-list-newline.ts`. Reading the source
 * they change is `textarea-list-source.ts`'s.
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

/** A container's ordinal on its marker line also identifies its continuation indentation. */
export function itemDepth(text: string, head: ListMarker): number {
  let depth = 0;
  for (const piece of sourceLine(text, head.at).pieces) {
    if (piece.start === head.at && piece.kind === "list") return depth;
    if (piece.kind !== "space" || piece.role === "itemIndent") depth++;
  }
  throw new Error("The item's marker is absent from its source line");
}

export function lineTarget(line: SourceLine, depth: number): PrefixPiece | number {
  const containers = line.pieces.filter(
    (piece) => piece.kind !== "space" || piece.role === "itemIndent"
  );
  const own = containers[depth];
  if (own?.role === "itemIndent") return own;
  if (own !== undefined) {
    const before = line.pieces[line.pieces.indexOf(own) - 1];
    return before?.kind === "space" && before.role !== "quoteSpace" ? before : own.start;
  }
  const last = line.pieces.at(-1);
  return last?.kind === "space" && last.role !== "quoteSpace" ? last : line.contentStart;
}

/** Marker bytes never enter a whitespace edit, so read-back can still locate their identities. */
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
      if (piece.kind !== "space" || piece.role === "quoteSpace" || piece.start < from) break;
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
  while (lastMarker >= 0 && line.pieces[lastMarker].kind !== "list") lastMarker--;
  for (const [index, piece] of line.pieces.entries()) {
    if (piece.kind !== "space" || piece.start < from || piece.end > to) continue;
    const trailingEmpty =
      !line.verbatim &&
      lastMarker >= 0 &&
      index > lastMarker &&
      line.contentStart === line.end &&
      line.pieces.slice(index).every((part) => part.kind === "space");
    if (trailingEmpty && !widths.has(piece)) continue;
    const spaces = " ".repeat(widths.get(piece) ?? piece.columns);
    if (piece.bytes !== spaces) edits.push({ end: piece.end, start: piece.start, text: spaces });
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
export function lineIsBlank(text: string, line: SourceLine, depth: number): boolean {
  const inner = line.pieces
    .filter((piece) => piece.kind !== "space" || piece.role === "itemIndent")
    .slice(depth);
  return (
    inner.every((piece) => piece.kind === "space") &&
    /^[ \t]*$/.test(text.slice(line.contentStart, line.end))
  );
}

export function shiftLines(
  text: string,
  start: number,
  end: number,
  shift: number,
  depth: number,
  edits: SourceEdit[]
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
      writeLine(line, shift, lineTarget(line, depth), edits);
    }
    const next = text.indexOf("\n", at);
    if (next === -1) break;
    at = next + 1;
  }
}

/** How an item that Tab or Shift+Tab puts right under a paragraph line is written there, where its
 *  marker line holds nothing but its marker and a task's box (`itemOpening`): its first block's
 *  first line goes on the marker line with `edits`, the last of which ends right before that
 *  line's words or inner marker. */
export interface Opening {
  readonly edits: readonly SourceEdit[];
}

/** What the marker line of `item`, whose marker `head` reads, holds once its first block goes on
 *  it (`itemOpening`): the edits that put that block's first line there, after the marker or the
 *  box and one space, or `words` where the line already holds the item's words, and `none` where
 *  the item holds nothing more or its first block cannot go there. A list goes there where it can
 *  interrupt a paragraph, a bullet list or one numbered from 1, and its first item's line then
 *  holds words, its own or those its first block puts there in turn; its marker keeps its column
 *  past the item's content column. Over another block, a box alone is the words CommonMark reads. */
function markerLineOpening(
  text: string,
  item: Item,
  head: ListMarker,
  quotes: number
): readonly SourceEdit[] | "words" | "none" {
  if (!holdsBoxOrNothing(text, head)) return "words";
  const words = head.at + head.token.length + head.padding.length;
  const opening = openingWords(text, item, head);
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
  if (start === undefined || start <= head.end || first.type !== "list") return "none";
  const inner = first.children[0];
  const innerHead = inner === undefined ? undefined : marker(text, inner, quotes);
  if (innerHead === undefined || !/^(?:[-+*]|1[.)])$/.test(innerHead.token)) return "none";
  const rest = markerLineOpening(text, inner, innerHead, quotes);
  if (rest === "none") return "none";
  const past = Math.max(0, innerHead.indent - contentIndent(head));
  const own = put(markerEnd, innerHead.at, " ".repeat(1 + past));
  return rest === "words" ? own : [...own, ...rest];
}

/** How the item whose marker `head` reads is written where its line opens right after a paragraph
 *  that ends at `paragraphEnd` (`followsParagraph`), as the Proof editor writes it there, where its
 *  marker line holds nothing but its marker and a task's box: such a marker cannot open an item
 *  after a paragraph line, since CommonMark reads it as more of the paragraph's words, or `-` as a
 *  setext underline that makes them a heading. Where the item opens with a paragraph on the next
 *  line, or with a list that can go on the marker line, its first block's first line goes there
 *  (`- more`, `- [ ] more`, `- - kid`): the line break and the next line's indent go, and the
 *  first edit ends at the marker line's end, which then stands right before the words or the
 *  inner marker. Undefined where the line opens right after no paragraph, and where the item
 *  holds nothing more or opens with another block, such as code, a quote or a heading: the key
 *  then moves the marker line as it stands, and the read-back refuses a move that the paragraph
 *  would take in. Undefined too for a box alone over another block, which CommonMark reads as
 *  words, and for a marker after another on its line. */
export function itemOpening(
  text: string,
  item: Item,
  head: ListMarker,
  paragraphEnd: number | undefined,
  quotes: number
): Opening | undefined {
  if (head.split !== undefined || !followsParagraph(text, head, paragraphEnd)) return undefined;
  const line = markerLineOpening(text, item, head, quotes);
  return line === "words" || line === "none" ? undefined : { edits: line };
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
  const nextBase = head.baseColumn + quoteSpace;
  const markerEnd = head.at + head.token.length;
  const line = sourceLine(text, head.at);
  const depth = itemDepth(text, head);
  const limit = opening === undefined ? head.end : opening.edits[0].start;
  if (head.split !== undefined) {
    edits.push({
      end: head.at,
      start: head.split.start,
      text: `\n${head.split.prefix}${" ".repeat(nextIndent + quoteSpace)}`,
    });
    writeLine(line, 0, head.at, edits, head.at, limit);
  } else {
    const piece = line.pieces.find((part) => part.kind === "list" && part.start === head.at);
    if (piece === undefined) return undefined;
    const before = line.pieces[line.pieces.indexOf(piece) - 1];
    const target = before?.kind === "space" && before.role !== "quoteSpace" ? before : head.at;
    writeLine(line, by, target, edits, line.start, limit);
  }
  if (token !== head.token) {
    edits.push({ end: markerEnd, start: head.at, text: token });
  }
  const delta = by + token.length - head.token.length;
  const content = contentIndent(head) + delta;
  let rest = head.end;
  if (opening !== undefined) {
    edits.push(...opening.edits);
    const inner = opening.edits[opening.edits.length - 1].end;
    rest = lineEndAt(text, inner);
    writeLine(sourceLine(text, inner), 0, inner, edits, inner);
  }
  shiftLines(text, rest, end, delta, depth, edits);
  return { column: nextBase + content, content, end };
}

/** The edit that takes out the blank lines between the marker line of an empty item, whose marker
 *  `head` reads, and the line that starts at `next`, where a key puts what stands from that line
 *  on into that item: CommonMark ends an item that holds nothing at a blank line after its marker
 *  line, as an item may begin with one blank line only, so with those blank lines it would leave
 *  what the key put there out of the item, where the Proof editor stores it in the item. Tab puts
 *  an item into such an item (`itemTabEdit`, `sinkItem` in `textarea-list-tab.ts`), and Shift+Tab
 *  puts into an empty item it lifts the first later item of its list, or, where none follows it,
 *  the blocks after that list (`liftItems`). Undefined where no blank line comes between. */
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

/** Whether a numbered item marked `token` that Tab puts in `other`'s sublist joins the numbered
 *  list `other` ends with. Where it does not, it opens a list, which can interrupt `other`'s
 *  paragraph only when it starts at 1. */
export function joinsList(text: string, other: Item, token: string, quotes: number): boolean {
  const nested = other.children.at(-1);
  const first = nested?.type === "list" ? nested.children[0] : undefined;
  return (
    nested?.type === "list" &&
    nested.ordered === true &&
    first !== undefined &&
    selectionMarker(text, first, quotes)?.token.at(-1) === token.at(-1)
  );
}

/** Shift+Tab on the items of `list` at the indexes `lifted`, in order: each moves out to the
 *  marker column of `parent`, the item the list stands in, and the items after it, up to the
 *  next one lifted, move with their subtrees to its content column, so they stay at their level
 *  as its children. Where the first of those items follows the paragraph the lifted item ends
 *  with and its marker line holds nothing but its marker and a task's box, it is written as the
 *  Proof editor writes it there (`itemOpening`), with its first block on its marker line when it
 *  can go there. Any other such first item whose line holds a marker that cannot
 *  interrupt a paragraph, its own with nothing after it, as an empty item's, or one after it on its
 *  line (`lineContinuesParagraph`), gets a blank line before it, so CommonMark keeps it as an item
 *  and its sublist as a list. Where the first lifted item's marker follows `parent`'s on their
 *  line, as Bravo's in `- - Bravo`, the lift leaves that line with `parent`'s marker last, after
 *  the markers before it, if any, and with nothing after it; where that line opens right after a
 *  paragraph, which ends at `parentParagraph` (`lineParagraph`), a blank line goes before it too.
 *  The blocks `after`, which follow the list in `parent`'s item, go in the last lifted item, where
 *  the Proof editor puts them: each of their lines moves as far as that item's content column
 *  then stands from `parent`'s, so they stand as far into it as they stood in `parent`'s item.
 *  Where they open with a list on the line right after the paragraph that item ends with, at the
 *  end of the list, and its first item cannot interrupt that paragraph, a blank line goes before
 *  it, so CommonMark keeps it a list. A lifted item that holds nothing, its marker on a line of its
 *  own or after `parent`'s, would end at a blank line after its marker line, empty, and leave what
 *  it takes in out of it: the first later item of its list, or, where it ends the list, the
 *  blocks. The blank lines between its marker line and those go (`blanksAfterEmptyItem`). A
 *  task's box alone on that line is words to CommonMark, so no blank line ends that item: the
 *  blank lines stay, and keep its empty first paragraph apart from what follows, as the Proof
 *  editor holds it. Adds the changes to `edits` and each block it moves to `moved`, with where it
 *  then stands (`readsBack`): each lifted item beside `parent`, each item after it in the last
 *  lifted item before that item, and each block of `after`, each item of a list among them, in the
 *  last lifted item. Returns where the last line it changes ends. */
export function liftItems(
  text: string,
  list: List,
  lifted: readonly number[],
  parent: ListMarker,
  parentParagraph: number | undefined,
  after: readonly Block[],
  quotes: number,
  edits: SourceEdit[],
  moved: MovedBlock[]
): number | undefined {
  let column = 0;
  // The column, after its quotes, where the content of the last lifted item then starts.
  let content = 0;
  let last = -1;
  let next = 0;
  let end: number | undefined;
  // The marker of the last lifted item.
  let liftedHead: ListMarker | undefined;
  for (let index = lifted[0]; index < list.children.length; index++) {
    const item = list.children[index];
    const head = selectionMarker(text, item, quotes);
    if (head === undefined) return undefined;
    const lifts = index === lifted[next];
    // Proof's lift wraps the remaining siblings in a new sublist under the lifted item.
    // Count that list from 1 so CommonMark does not read it as a lazy continuation.
    const token = last === -1 || !list.ordered ? head.token : `${index - last}${head.token.at(-1)}`;
    const indent = lifts
      ? parent.indent
      : column - head.baseColumn - (head.needsQuoteSpace ? 1 : 0);
    // The first adopted item comes right after the lifted item's last paragraph, where one ends
    // it. Where its marker line holds nothing but its marker and box, it goes on as the document
    // editor writes it there (`itemOpening`).
    const firstAdopted = !lifts && index === last + 1;
    const paragraphEnd = firstAdopted ? endingParagraph(list.children[last]) : undefined;
    const opening = itemOpening(text, item, head, paragraphEnd, quotes);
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
    // A lifted item that holds nothing keeps the first item it takes in only with no blank line
    // between them.
    if (firstAdopted && liftedHead !== undefined && list.children[last].children.length === 0) {
      const blanks = blanksAfterEmptyItem(text, liftedHead, head.at - head.indentEnd);
      if (blanks !== undefined) edits.push(blanks);
    }
    const by = indent - head.indent;
    const placed = moveItem(text, item, head, by, token, edits, opening);
    if (placed === undefined) return undefined;
    if (lifts) {
      moved.push({ at: head.at, to: { item: parent.at, kind: "beside" } });
      column = placed.column;
      content = placed.content;
      last = index;
      next++;
      liftedHead = head;
    } else if (liftedHead !== undefined) {
      moved.push({ at: head.at, to: { item: liftedHead.at, kind: "into" } });
    }
    end = placed.end;
  }
  if (end === undefined || liftedHead === undefined) return undefined;
  const first = after[0]?.position?.start.offset;
  if (first === undefined) return end;
  for (const block of after) {
    for (const node of block.type === "list" ? block.children : [block]) {
      const at = node.position?.start.offset;
      if (at === undefined) return undefined;
      moved.push({ at, to: { item: liftedHead.at, kind: "into" } });
    }
  }
  const blocksEnd = blockEnd(text, after[after.length - 1]);
  if (blocksEnd === undefined) return undefined;
  const blocksStart = lineStart(text, first);
  const endsList = last === list.children.length - 1;
  // A list right after the paragraph the last lifted item ends with, where that item ends the
  // list, comes into that item, where a first item that cannot interrupt the paragraph, an empty
  // one or one numbered other than 1, would be more of the paragraph's words: a blank line goes
  // before it, as the document editor writes it.
  const paragraphEnd = endsList ? endingParagraph(list.children[last]) : undefined;
  const firstItem = after[0].type === "list" ? after[0].children[0] : undefined;
  const firstHead = firstItem === undefined ? undefined : selectionMarker(text, firstItem, quotes);
  const spaced =
    firstHead !== undefined &&
    followsParagraph(text, firstHead, paragraphEnd) &&
    (!interruptsParagraph(firstHead) || lineContinuesParagraph(text, firstHead, paragraphEnd));
  if (spaced) {
    const blank = quotedBlankLine(text, blocksStart, firstHead);
    edits.push({ end: blocksStart, start: blocksStart, text: blank });
  }
  // The blank lines after the last lifted item's marker line go where that item ends the list and
  // holds nothing.
  const blanks =
    endsList && list.children[last].children.length === 0
      ? blanksAfterEmptyItem(text, liftedHead, blocksStart)
      : undefined;
  if (blanks !== undefined) edits.push(blanks);
  const oldContent = contentIndent(parent);
  const shift = content - oldContent;
  shiftLines(text, blocksStart, blocksEnd, shift, itemDepth(text, parent), edits);
  if (shift !== 0) return blocksEnd;
  return spaced || blanks !== undefined ? blocksStart : end;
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
 *  opens right after (`lineParagraph`), and takes the later items of its list, and the blocks
 *  after that list in its parent's item, into it (`liftItems`). Tab puts the item at the content
 *  column of the item before it (`contentIndent`), which, for an empty item with no task box, is
 *  one column past the marker: two columns under `-`, three under `1.`, however many spaces or
 *  tabs follow the marker. Tab puts an item that lands right under the paragraph the item before
 *  it ends with as the Proof editor writes it there (`itemOpening`). Where Tab puts the item into
 *  an empty item that holds nothing, after blank lines that end that item in CommonMark, those
 *  blank lines go, as the editor stores the item there (`blanksAfterEmptyItem`), also where the
 *  item already stands at that item's content column. No other line changes: where the text the
 *  key writes would read a block outside the items and blocks it moves otherwise, or would not
 *  read those at their new place with their words (`readsBack`), the key changes nothing, as on
 *  the first item of a list. The changes are made in order of where they start, as a lift can put
 *  a blank line before a line. */
export function itemTabEdit(
  text: string,
  start: number,
  found: Located,
  outdent: boolean
): ListTabEdit | undefined {
  const quotes = found.quotes;
  const current = selectionMarker(text, found.item, quotes);
  if (current === undefined) return undefined;
  const unchanged = { end: start, map: (position: number) => position, replacement: "", start };
  const otherItem = outdent ? found.parent : found.previous;
  if (otherItem === undefined) return unchanged;
  const other = selectionMarker(text, otherItem, quotes);
  if (other === undefined) return unchanged;
  const by = outdent ? other.indent - current.indent : contentIndent(other) - current.indent;
  // Tab into an empty item takes out the blank lines that end that item before `found.item`.
  const blanks =
    outdent || otherItem.children.length > 0 ? undefined : blanksAfterEmptyItem(text, other, start);
  if (by === 0 && blanks === undefined) return unchanged;

  const edits: SourceEdit[] = blanks === undefined ? [] : [blanks];
  const moved: MovedBlock[] = [];
  let end: number;
  if (outdent) {
    const index = found.list.children.indexOf(found.item);
    const blocks = otherItem.children;
    const after = blocks.slice(blocks.indexOf(found.list) + 1);
    const paragraph = lineParagraph(found);
    const lifted = liftItems(
      text,
      found.list,
      [index],
      other,
      paragraph,
      after,
      quotes,
      edits,
      moved
    );
    if (lifted === undefined) return undefined;
    end = lifted;
  } else {
    if (!fits(found.item, found.depth + 2)) return unchanged;
    const token =
      found.list.ordered && !joinsList(text, otherItem, current.token, quotes)
        ? `1${current.token.at(-1)}`
        : current.token;
    const opening = itemOpening(text, found.item, current, endingParagraph(otherItem), quotes);
    const placed = moveItem(text, found.item, current, by, token, edits, opening);
    if (placed === undefined) return undefined;
    moved.push({ at: current.at, to: { item: other.at, kind: "into" } });
    end = placed.end;
  }
  // A sort keeps the order of edits at one offset: an indent put in before the marker it moves.
  edits.sort((a, b) => a.start - b.start);
  if (edits.length === 0 || !readsBack(text, edits, moved)) return unchanged;
  // Blank lines taken out before the item's line start the edit there.
  return joinEdits(text, Math.min(start, edits[0].start), end, edits);
}
