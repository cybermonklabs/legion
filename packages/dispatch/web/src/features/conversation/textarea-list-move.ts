import {
  afterTaskBox,
  type Block,
  contentIndent,
  endingParagraph,
  fits,
  followsParagraph,
  holdsWords,
  type Item,
  indentation,
  interruptsParagraph,
  type LineItem,
  type List,
  type ListMarker,
  lineContinuesParagraph,
  lineParagraph,
  lineStart,
  markerWidth,
  nextMarker,
  quotedBlankLine,
  type SourceEdit,
  sameList,
  selectionMarker,
} from "./textarea-list-source";

/**
 * The item moves both keys plan with: the re-indent of an item's lines (`shiftLines`,
 * `moveItem`), Tab and Shift+Tab on one item (`itemTabEdit`), the lift of items out of their list
 * (`liftItems`), and the one edit that makes many source changes (`joinEdits`). Tab and Shift+Tab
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
 *  to `edits`. */
export function shiftLines(
  text: string,
  start: number,
  end: number,
  shift: number,
  quotes: number,
  edits: SourceEdit[],
  excess = 0,
  column = 0
): void {
  if (shift === 0 && excess === 0) return;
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
    if (source.slice(indent.prefixEnd, indent.indentEnd) !== spaces) {
      edits.push({ end: at + indent.indentEnd, start: at + indent.prefixEnd, text: spaces });
    }
  }
}

/** Re-indents the source lines of `item`, whose marker `head` reads: its marker line by `by`, with
 *  `token` as its marker, and each later line with words by as far as the item's content moves.
 *  Adds the changes to `edits` and returns the column the item's content then starts at and
 *  where the item ends. `original` maps an offset of the source `item` was parsed from onto
 *  `text`. */
export function moveItem(
  text: string,
  item: Item,
  head: ListMarker,
  by: number,
  token: string,
  quotes: number,
  original: (offset: number) => number,
  edits: SourceEdit[]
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
    shiftLines(text, head.at - head.indentEnd, head.end, by, quotes, edits);
  }
  if (token !== head.token) {
    edits.push({ end: head.at + head.token.length, start: head.at, text: token });
  }
  const continuationShift = nextIndent + nextWidth - head.indent - head.width;
  shiftLines(text, head.end, end, continuationShift, quotes, edits);
  return { column: nextBase + nextIndent + nextWidth, end };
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
 *  as its children. Where the first of those items holds a marker that cannot interrupt a
 *  paragraph, its own with nothing after it or one after it on its line
 *  (`lineContinuesParagraph`), and its line follows the paragraph the lifted item ends with, a
 *  blank line goes before it, so CommonMark keeps it as an item and its sublist as a list. Where
 *  the first lifted item's marker follows `parent`'s on their line, as Bravo's in `- - Bravo`, the
 *  lift leaves that line with `parent`'s marker last, after the markers before it, if any, and
 *  with nothing after it; where that line opens right after a paragraph, which ends at
 *  `parentParagraph` (`lineParagraph`), a blank line goes before it too. The blocks `after`,
 *  which follow the list in `parent`'s item, move by as far as the last lifted item's content
 *  column stands from `parent`'s (`contentIndent`), so they stay in the lifted item, where the
 *  Proof editor puts them; where they open with a list on the line right after the paragraph
 *  that item ends with, at the end of the list, and its first item cannot interrupt that
 *  paragraph, a blank line goes before it too, so CommonMark keeps it a list. Where that item
 *  ends the list and holds nothing beyond its marker
 *  line, its marker on a line of its own or after `parent`'s, a blank line after it would end
 *  it, empty, and leave the blocks out of the list: the blank lines between its marker line and
 *  the blocks go, so they stay in it. Where `apart`, as for the newline key on that item
 *  (`emptyItemEdit` in `textarea-list-newline.ts`), the blocks go in an item of their own right
 *  after it, as the Proof editor's Enter lifts the item and puts its parent's later blocks in a
 *  new item that copies `parent`: its marker is the next of the lifted item's list where that
 *  item goes on `parent`'s list (`sameList`), else the next of `parent`'s (`nextMarker`), and a
 *  paragraph there takes `parent`'s task box, as GFM reads one (`afterTaskBox`). That marker
 *  takes the first block's indent up to `parent`'s content column. Indented code keeps its
 *  blanks past that column after the marker; any other block but a paragraph moves left by them
 *  instead, its later lines as far as that column, so the marker keeps its own padding and the
 *  blocks after it stay in the new item, and a fence's code keeps its own. Past item 999999999,
 *  which no marker follows, no new item goes there, and the blocks stay in the lifted item, as
 *  Shift+Tab keeps them: the key still moves the item out. Where the lifted item goes on
 *  `parent`'s list, on a line of its own, the blank lines before it go too, so no blank line
 *  separates it from the item before it. Adds the changes to `edits` and returns where the last
 *  line it moves ends. */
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
  apart = false
): number | undefined {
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
      ? parent.indent
      : column - head.baseColumn - (head.needsQuoteSpace ? 1 : 0);
    if (lifts && index === list.children.length - 1 && after.length > 0 && head.empty) {
      const itemEnd = item.position?.end.offset;
      if (itemEnd !== undefined && original(itemEnd) <= head.end) empty = { head, token };
    }
    if (empty !== undefined && apart && head.split === undefined && sameList(parent.token, token)) {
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
    // An item the lift leaves with a marker on its line that cannot interrupt the paragraph that
    // line comes right after gets a blank line before that line, as the document editor writes
    // it: the first adopted item, after the lifted item's last paragraph, and `parent`, whose line
    // the split from the lifted item's marker (`selectionMarker`) cuts back to its own marker,
    // which then has nothing after it, after the paragraph that line opens right after. An
    // existing blank line or another last block already keeps them apart.
    const emptied = lifts
      ? head.split !== undefined && followsParagraph(text, parent, parentParagraph)
      : index === last + 1 &&
        lineContinuesParagraph(text, head, endingParagraph(list.children[last], original));
    if (emptied) {
      // A lifted item that shares `parent`'s line starts on that line too.
      const markerLineStart = head.at - head.indentEnd;
      edits.push({
        end: markerLineStart,
        start: markerLineStart,
        text: quotedBlankLine(text, markerLineStart, head),
      });
    }
    const moved = moveItem(text, item, head, indent - head.indent, token, quotes, original, edits);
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
  if (end === undefined || first === undefined || lastBlock === undefined) return end;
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
    // The blank lines after the empty item's marker line go.
    edits.push({ end: blocksStart - 1, start: text.indexOf("\n", empty.head.end), text: "" });
    const before = sameList(parent.token, empty.token) ? empty.token : parent.token;
    const token = apart ? nextMarker(before) : undefined;
    if (token !== undefined) {
      const parentWords = parent.at + parent.token.length + parent.padding.length;
      const paragraph = after[0].type === "paragraph";
      // A paragraph in the new item, which copies `parent`, takes `parent`'s task box.
      const box =
        paragraph && afterTaskBox(text, parentWords) !== parentWords
          ? `${text.slice(parentWords, parentWords + 3)} `
          : "";
      const lineEnd = text.indexOf("\n", blocksStart);
      const line = text.slice(blocksStart, lineEnd === -1 ? text.length : lineEnd);
      const blocksIndent = indentation(line, quotes);
      // Indented code keeps its blanks past `parent`'s content column after the marker. Any other
      // block but a paragraph moves left by them, its later lines as far as that column, so the
      // marker keeps its own padding, the blocks after it stay in the new item, and a fence's code
      // keeps its own (`shiftLines`).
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
        shiftLines(text, shiftFrom, blockEnd, shift, quotes, edits, excess, contentIndent(parent));
        shiftFrom = blockEnd;
      }
    }
  }
  if (shift !== 0 && shiftFrom > 0) shiftLines(text, shiftFrom, blocksEnd, shift, quotes, edits);
  return empty === undefined && shift === 0 && !spaced ? end : blocksEnd;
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
 *  blocks after the item's list in an item of their own after it (`liftItems`). */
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
  if (by === 0) return unchanged;

  const edits: SourceEdit[] = [];
  if (outdent) {
    const index = found.list.children.indexOf(found.item);
    const blocks = otherItem.children;
    const after = blocks.slice(blocks.indexOf(found.list) + 1);
    const end = liftItems(
      text,
      found.list,
      [index],
      other,
      lineParagraph(found, original),
      after,
      quotes,
      original,
      edits,
      apart
    );
    // Blank lines the lift takes out before the item's line start the edit there.
    if (end === undefined) return undefined;
    return joinEdits(text, Math.min(start, edits[0].start), end, edits);
  }
  if (!fits(found.item, found.depth + 2)) return unchanged;
  const token =
    found.list.ordered && !joinsList(text, otherItem, current.token, quotes, original)
      ? `1${current.token.at(-1)}`
      : current.token;
  const moved = moveItem(text, found.item, current, by, token, quotes, original, edits);
  return moved === undefined ? undefined : joinEdits(text, start, moved.end, edits);
}
