import { boxBlocks, sourceLine } from "./textarea-list-box-reading";
import { editedText, placeAfter, type SourceEdit } from "./textarea-list-edits";
import {
  contentIndent,
  endsBreakRun,
  holdsWords,
  type ListMarker,
  marker,
  markerAt,
  quotedBlankLine,
  uncheckedBox,
} from "./textarea-list-marker";
import { itemLiftPlan } from "./textarea-list-move";
import type { NewlineIntent, NewlinePlan } from "./textarea-list-newline-contract";
import {
  type Block,
  codeFence,
  type Item,
  lineStart,
  lineView,
  type PrefixPiece,
  sourceLead,
} from "./textarea-list-reading";
import { holdsBlocks, itemAt, type Located } from "./textarea-list-tree";

/** The newline key on an empty item, and the marker line a split at the start of an item's words
 *  empties, which must not read as a thematic break. */

/** An unclosed fence in the last block that stands right before this marker's line, the item
 *  before it in its list or the block before its list, down through the items, quotes and
 *  definitions that end there, ends at that line because the marker closes its container. Blank
 *  separators would instead become code content, so close the fence at its holder's content
 *  column before writing those separators: the item's, or that of the innermost footnote
 *  definition inside it that holds the fence, or of the definition that holds it where the walk
 *  meets no item. */
function removedFenceClosure(text: string, start: number, found: Located): string | undefined {
  let holder: Item | undefined = found.previous;
  let block: Block | undefined =
    found.previous === undefined ? found.before : found.previous.children.at(-1);
  let quotes = found.quotes;
  // The definitions inside the last item the walk reaches that hold the fence.
  let definitions = 0;
  while (block !== undefined) {
    if (block.type === "list") {
      const item = block.children.at(-1);
      if (item === undefined) return undefined;
      holder = item;
      definitions = 0;
      block = item.children.at(-1);
    } else if (holdsBlocks(block)) {
      if (block.type === "blockquote") quotes++;
      if (block.type === "footnoteDefinition") definitions++;
      block = block.children.at(-1);
    } else {
      break;
    }
  }
  if (holder === undefined && definitions === 0) return undefined;
  const at = block?.position?.start.offset;
  const end = block?.position?.end.offset;
  if (
    block?.type !== "code" ||
    at === undefined ||
    end === undefined ||
    lineStart(text, end) !== start ||
    quotes !== found.quotes
  ) {
    return undefined;
  }
  const fence = codeFence(text, at);
  const itemAt = holder?.position?.start.offset;
  const head = itemAt === undefined ? undefined : markerAt(text, itemAt, quotes);
  if (fence === undefined || (holder !== undefined && head === undefined)) return undefined;
  const line = sourceLine(text, at);
  const lead = sourceLead(line, at);
  const base = lineView(line, quotes, (head?.definitions ?? 0) + definitions).baseColumn;
  const indent =
    line.contentColumn - base - (definitions > 0 || head === undefined ? 0 : contentIndent(head));
  return `${lead.slice(0, lead.length - indent)}${fence}`;
}

/** The plain form of the newline key on an empty item that holds nothing beyond its marker line,
 *  which starts at `start` and whose marker `head` reads, nothing after the marker but maybe an
 *  empty task's box, `[ ]` or `[x]`, as the Proof editor's Enter there. The last item of a
 *  sublist moves out one level, as Shift+Tab moves it (`itemLiftPlan`), and the caret ends at the
 *  end of its marker line; where Shift+Tab changes nothing, as where it would move the item by no
 *  column, the key changes nothing too, and where no lift can be planned, its marker goes as
 *  below. A bare marker gets the space after it that typing into the item needs. An empty task
 *  stays a task, as the editor lifts one: its moved line keeps the blanks after its box, which
 *  becomes unchecked, or gets one space where none follow it, so the words typed there are the
 *  task's. Where the parent item holds blocks after the sublist, the key changes nothing: the
 *  editor's Enter there puts them in a new item after the moved one, whose marker would go on a
 *  line of those blocks. Any other empty item
 *  loses its marker, a task's box with it, and its line becomes a paragraph line: in a sublist, of
 *  the parent item, at that item's content column as a later line of its containers holds it, a
 *  footnote's label on the parent's line taking its definition's four columns (`sourceLead`); at
 *  the first level, outside the list. A blank
 *  line, inside the item's quotes, then goes between that line and each line with words right
 *  before and after it, so the words typed there are a paragraph of their own and the list items
 *  around it stay items; the intent names where each goes (`blankLines`). An open fence that the
 *  removed marker ended closes before the new blank lines (`removedFenceClosure`), so they cannot
 *  grow its code value. The caret ends on the empty line, after its indent. Where anything but
 *  quotes and blanks stands before the item's marker on its line, the marker of another item, its
 *  parent's, as in `- - `, or that of an item a quote or a footnote's definition on the line
 *  stands in, as in `- > - ` or `- [^1]: - `, that line is the other item's marker line, and the
 *  key removes the empty item's marker. Where the enclosing markers left would read as a thematic
 *  break, the innermost of them go on lines of their own until none does (`ownLineMarkers`). The
 *  caret ends where the removed marker was, and the words typed there are the other item's, or its
 *  quote's or definition's. Where only list markers stay before it and an item comes after it in
 *  its list, the line is the marker line of the empty outer item that holds that later item, and
 *  the blank line goes after it as after any removed marker: it ends the outer item before that
 *  item, so the contract changes nothing there. A blank line goes before it too where the box
 *  reads the outer item there only with one: right under words, those markers alone would go on
 *  with them as a lazy line, or underline them as a heading. The
 *  plan moves no later line: the one contract (`checkedNewline`) changes nothing where the text
 *  it writes would take a
 *  later block out of its place, as where a later item or block that the empty item kept apart
 *  would go on with the item before it. */
export function emptyItemPlan(
  text: string,
  start: number,
  found: Located,
  head: ListMarker
): NewlinePlan | "unchanged" {
  if (found.parent !== undefined && found.list.children.at(-1) === found.item) {
    if (found.after.length > 0) return "unchanged";
    const lift = itemLiftPlan(text, found);
    if (lift === "unchanged") return "unchanged";
    if (lift !== undefined) {
      const { edits, moved } = lift;
      const words = head.wordsStart;
      const rest = text.slice(words, head.end);
      const unchecked = rest === "" ? "" : uncheckedBox(rest);
      if (rest !== unchecked) edits.push({ end: head.end, start: words, text: unchecked });
      edits.sort((a, b) => a.start - b.start);
      const intent: NewlineIntent = { item: head.at, kind: "lift", moved };
      return { caret: placeAfter(edits)(head.end), edits, intent };
    }
  }
  if (head.split !== undefined) {
    const line = sourceLine(text, start);
    const previous = line.pieces
      .filter((piece) => piece.kind === "list" && piece.start < head.at)
      .at(-1);
    const outer = previous === undefined ? undefined : markerAt(text, previous.start);
    const edits: SourceEdit[] = [];
    let shift = 0;
    if (outer !== undefined && endsBreakRun(text, outer.at)) {
      // Removing the inner marker must not turn the enclosing empty items into a thematic break.
      for (const piece of ownLineMarkers(text, start, outer)) {
        const own = `\n${sourceLead(line, piece.start)}`;
        edits.push({ end: piece.start, start: piece.start, text: own });
        shift += own.length;
      }
    }
    edits.push({ end: head.end, start: head.at, text: "" });
    const markersAlone =
      previous !== undefined &&
      !line.pieces.some(
        (piece) =>
          (piece.kind === "quote" || piece.kind === "label") &&
          piece.start > previous.start &&
          piece.start < head.at
      );
    const later = found.list.children.indexOf(found.item) < found.list.children.length - 1;
    const next = text.indexOf("\n", head.end) + 1;
    const ends = markersAlone && later && next > 0;
    const blank = quotedBlankLine(text, start, head);
    if (ends) edits.push({ end: next, start: next, text: blank });
    const opensOuter = (each: readonly SourceEdit[]) =>
      previous !== undefined &&
      itemAt(boxBlocks(editedText(text, each)), placeAfter(each)(previous.start)) !== undefined;
    const blanked = [{ end: start, start, text: blank }, ...edits];
    const above = ends && start > 0 && !opensOuter(edits) && opensOuter(blanked);
    const blankLines = [...(above ? [start] : []), ...(ends ? [next] : [])];
    const intent: NewlineIntent = { blankLines, item: head.at, kind: "remove" };
    return {
      caret: head.at + shift + (above ? blank.length : 0),
      edits: above ? blanked : edits,
      intent,
    };
  }
  const from = start + head.prefixEnd;
  let indent = "";
  if (found.parent !== undefined) {
    const parent = marker(text, found.parent, found.quotes);
    if (parent === undefined) {
      indent = text.slice(from, head.at);
    } else {
      // The parent's containers as a later line holds them: a footnote's label on the parent's
      // own line takes more columns than the four its definition takes on each later line.
      const parentLine = lineStart(text, parent.at);
      const base = sourceLead(sourceLine(text, parentLine), parentLine + parent.prefixEnd).length;
      indent = " ".repeat(Math.max(0, base + contentIndent(parent) - head.baseColumn));
    }
  }
  const blank = quotedBlankLine(text, start, head);
  const above =
    start > 0 && holdsWords(text, lineStart(text, start - 1), found.quotes, head.definitions);
  const next = text.indexOf("\n", head.end) + 1;
  const closing = removedFenceClosure(text, start, found);
  const before = closing === undefined ? (above ? blank : "") : `${closing}\n${blank}`;
  const edits: SourceEdit[] = before === "" ? [] : [{ end: start, start, text: before }];
  edits.push({ end: head.end, start: from, text: indent });
  const below = next > 0 && holdsWords(text, next, found.quotes, head.definitions);
  if (below) edits.push({ end: next, start: next, text: blank });
  const blankLines = [...(before === "" ? [] : [start]), ...(below ? [next] : [])];
  const intent: NewlineIntent = { blankLines, item: head.at, kind: "remove" };
  return { caret: from + before.length + indent.length, edits, intent };
}

/** The edits of the marker line of a split item, a line that starts at `start` and that a split at
 *  the start of the item's words leaves with nothing after its markers, and how far they move each
 *  later place on that line (`shift`), where `bullet` is the bullet the item's list takes in place
 *  of its own, if any. */
export interface EmptiedLine {
  readonly bullet: string | undefined;
  readonly edits: readonly SourceEdit[];
  readonly shift: number;
}

/** The marker line of a split that leaves words on it, or whose markers read as items. */
export const NO_LINE_EDITS: EmptiedLine = { bullet: undefined, edits: [], shift: 0 };

/** The edits that keep the emptied marker line of the item whose marker `head` reads, which starts
 *  at `start`, from reading as a thematic break (`EmptiedLine`). Where its markers end with three
 *  or more of one bullet (`endsBreakRun`), the list takes the other bullet, `*` for `-` and `-`
 *  for `*`: on that line one byte takes the place of one, so no later place on it moves, and the
 *  new marker and each later item of the list take that bullet too (`newlinePlan`). Where the
 *  other bullet would join the list to the list next to it (`joinsAdjacentList`), every bullet
 *  stays, and the emptied marker goes on a line of its own at the list's column, after `lead`, as
 *  each marker before it does while the markers left would still read as a thematic break
 *  (`ownLineMarkers`): each later place on the line moves past the line breaks and the leads put
 *  in before those markers. No edit where the line reads as items. */
export function emptiedLine(
  text: string,
  start: number,
  found: Located,
  head: ListMarker,
  lead: string
): EmptiedLine {
  if (!endsBreakRun(text, head.at)) return NO_LINE_EDITS;
  const bullet = head.token === "-" ? "*" : "-";
  if (!joinsAdjacentList(text, found, bullet)) {
    const edits = [{ end: head.tokenEnd, start: head.at, text: bullet }];
    return { bullet, edits, shift: 0 };
  }
  const line = sourceLine(text, start);
  const edits: SourceEdit[] = [];
  let shift = 0;
  for (const piece of ownLineMarkers(text, start, head)) {
    const own = `\n${piece.start === head.at ? lead : sourceLead(line, piece.start)}`;
    edits.push({ end: piece.start, start: piece.start, text: own });
    shift += own.length;
  }
  return { bullet: undefined, edits, shift };
}

/** The markers of the line that starts at `start` that go on lines of their own, each at its
 *  column, where the list of the item whose marker `head` reads cannot take the other bullet
 *  (`emptiedLine`): that marker, and each marker before it while the markers left on the line,
 *  with nothing after them, would still read as a thematic break (`endsBreakRun`). */
function ownLineMarkers(text: string, start: number, head: ListMarker): readonly PrefixPiece[] {
  const { pieces } = sourceLine(text, start);
  const markers = pieces.filter((piece) => piece.kind === "list" && piece.start <= head.at);
  let kept = markers.length - 1;
  while (kept > 0 && endsBreakRun(text, markers[kept - 1].start)) kept--;
  return markers.slice(kept);
}

/** Whether the list `found` stands in would join the list right before or right after it, among
 *  the blocks of the item or quote that holds them, were its items to take `bullet`: a bullet list
 *  of that bullet there goes on as one list with it. */
function joinsAdjacentList(text: string, found: Located, bullet: string): boolean {
  return [found.before, found.after[0]].some((node) => {
    if (node?.type !== "list" || node.ordered === true) return false;
    const first = node.children[0];
    return first !== undefined && marker(text, first, found.quotes)?.token === bullet;
  });
}
