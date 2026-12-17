import { boxBlocks } from "./textarea-list-box-reading";
import {
  changesNothing,
  composeEdits,
  editedText,
  editMade,
  joinEdits,
  type ListTabEdit,
  type SourceEdit,
} from "./textarea-list-edits";
import { afterOpeners, splitMarks, unitEdge, wordsAt } from "./textarea-list-inline";
import {
  contentIndent,
  continuesParagraph,
  type ListMarker,
  markerAt,
  markerLine,
  numberedMarker,
  selectionMarker,
} from "./textarea-list-marker";
import {
  blanksAfterEmptyItem,
  checkedTabEdits,
  itemTabEdit,
  joinSublist,
  liftItems,
  moveItem,
  type Sublist,
  sublistOf,
} from "./textarea-list-move";
import { itemOpening } from "./textarea-list-opening";
import {
  afterTaskBox,
  blockLines,
  boxBelowMarker,
  boxOpensBelow,
  caretLineItem,
  continuedLine,
  laterParagraph,
  needsSpaceAt,
  openingWords,
  opensTaskWords,
  ownLineItem,
  placeMarker,
  wordsPlace,
} from "./textarea-list-place";
import type { MovedBlock } from "./textarea-list-readback";
import { type Block, type Item, type List, lineEndAt, lineStart } from "./textarea-list-reading";
import { endingParagraph, fits, holdsBlocks, itemAt, itemLines } from "./textarea-list-tree";

/**
 * Tab and Shift+Tab planning: the edit either key makes for the caret's item (`listTabEdit`) or
 * for every item a selection touches (`listSelectionTabEdit`), one replacement of the box's text
 * with a map of its offsets. Making the edit in the box is `textarea-list-keys.ts`'s.
 */

/** Moves the item whose words the caret stands in, an inner item where markers share its line
 *  (`caretLineItem`), with its source subtree, and on lift adopts its later siblings at their old
 *  depth and the blocks after its list in its parent item. A caret before the item's words on its
 *  marker line stands in that item, and where the key moves the item, `map` puts it where the
 *  Proof editor's caret stands, which has no place before the words: at their start (`itemPlace`),
 *  on the next line where the marker line holds none of them and the item's first paragraph opens
 *  there (`wordsPlace`), past the opening delimiters of the marks they open with (`afterOpeners`).
 *  If blanks follow an empty non-task item's marker, its one place is one character past the
 *  marker (`wordsPlace`). Where its marker, or a task's box `[ ]` or `[x]` after it, ends the line
 *  with nothing after it, the key writes a space there, and the caret goes past it, where the
 *  newline key leaves it, so the words typed there are the item's, a task's words after a box
 *  (`needsSpaceAt`, `spaceAfterMarker`). Any other caret `map` keeps where the person put it,
 *  moved only with the text the key changes. Where the key moves nothing, as on
 *  the first item of a list, the text and the caret stay as they were. A caret on a line of an
 *  item's words after their first, lazy or indented, on the first line of its words where they open
 *  after a marker line that holds none of them, and one that only looks like a marker alike,
 *  stands in those words (`continuedLine`), and so does one on the first line of a later paragraph
 *  the item holds right among its own blocks (`laterParagraph`), whose lines are list item lines
 *  as its first paragraph's are, as the editor's caret stands in the item whose words it holds:
 *  the key moves that item as a caret in its words on its marker line does (`ownLineItem`), an
 *  inner item where markers share that line, and keeps the caret where the person put it, its
 *  line's quotes and indent included, which the move only shifts. A line of markers alone that the
 *  box reads as empty items under an item's words is those items' own, and the key moves them. A
 *  list item line is a line of the item's own paragraph only: on a line of a heading, a quote, a
 *  table or code inside an item, also where that block starts on the item's marker line, as
 *  `- # Title` or `- > a b`, the key is the browser's own, as outside a list (`blockLines`), as the
 *  editor's list Tab moves only the items whose own paragraphs its caret touches, and its Tab in a
 *  table moves between cells. A reference definition that opens the item on its marker line is
 *  none of those: that line stays the item's, the key moves the item with the definition, and a
 *  caret before the definition ends at its start. The key plans in the whole text as the box reads
 *  it (`boxBlocks`), tables included, the reading its read-back reads (`readsBack`), so each item
 *  stands in the item the box puts it in and ends where the box ends it; `tree` is that reading,
 *  where the caller has made it. `ends` are the offsets that stand for the caret, as a selection's
 *  two ends that the moves read as one caret do (`selectionTabEdit`): where the key puts the caret
 *  elsewhere than the edit maps it, `map` takes each where it takes the caret, and else each stays
 *  where the person put it, moved only with the text the key changes. */
export function listTabEdit(
  text: string,
  caret: number,
  outdent: boolean,
  tree?: readonly Block[],
  ends: readonly number[] = [caret]
): ListTabEdit | undefined {
  const start = lineStart(text, caret);
  const candidate = markerLine(text, start);
  const blocks = tree ?? boxBlocks(text);
  if (blockLines(text, blocks, true).has(start)) return undefined;
  const continued = continuedLine(text, start, blocks, true) ?? laterParagraph(text, start, blocks);
  if (continued !== undefined) {
    const own = ownLineItem(text, continued.item, blocks);
    if (own === undefined) return undefined;
    const edit = itemTabEdit(text, own.start, own.found, outdent, blocks);
    if (edit === undefined || changesNothing(edit)) return edit;
    const spaced = spaceRewrittenLines(text, edit, blocks);
    const words = pastBoxBelow(text, own.found.item, own.head);
    if (words === undefined || caret >= words) return spaced;
    return { ...spaced, map: (position) => spaced.map(ends.includes(position) ? words : position) };
  }
  if (candidate === undefined) return undefined;
  const item = caretLineItem(text, start, caret, blocks);
  if (item === undefined) return undefined;
  const itemEdit = itemTabEdit(text, start, item.found, outdent, blocks);
  if (itemEdit === undefined || changesNothing(itemEdit)) return itemEdit;
  const moved = spaceRewrittenLines(text, itemEdit, blocks);
  const words = wordsPlace(text, item.head, caret, item.found.item);
  const edit = needsSpaceAt(text, item.head, words) ? spaceAfterMarker(text, moved, words) : moved;
  if (words === caret) return edit;
  const placed = afterOpeners(text, item.nodes, words);
  return { ...edit, map: (position) => edit.map(ends.includes(position) ? placed : position) };
}

/** Where the Proof editor's caret stands at the start of the words of `item`, whose marker `head`
 *  reads: past the task's box that opens them on the line after a marker that nothing follows
 *  (`boxBelowMarker`) and the opening delimiters of the marks they open with (`afterOpeners`). A
 *  caret, or an end of a selection, on that line before them, in its indent or in the box, goes
 *  there, as one on the marker line does. Undefined for any other item. */
function pastBoxBelow(text: string, item: Item, head: ListMarker): number | undefined {
  const first = item.children[0];
  if (first?.type !== "paragraph") return undefined;
  const words = boxBelowMarker(text, item, head)?.words;
  return words === undefined ? undefined : afterOpeners(text, first.children, words);
}

/** Where the words of `item` start where its marker line holds none of them, as the Proof editor
 *  reads them: past the task's box GFM reads on the next line (`boxBelowMarker`), or at the start
 *  of the first paragraph there, with a box GFM reads as words (`openingWords`), before the opening
 *  delimiters of the marks they open with. Undefined for any other item. */
function wordsBelowMarker(text: string, item: Item): number | undefined {
  const at = item.position?.start.offset;
  const head = at === undefined ? undefined : markerAt(text, at);
  if (head === undefined) return undefined;
  return boxBelowMarker(text, item, head)?.words ?? openingWords(text, item, head);
}

/** `edit`, a list key's edit of `text`, with a space put at `at`, right after the bare marker, or
 *  the task's box, of an empty item that ends its line there (`needsSpaceAt`), and `map` taking
 *  `at`, that item's one place, past the space: the newline key writes such a marker and box so,
 *  and words typed right after them would join them and make no marker, as `*Zed`, or no box, as
 *  `[x]Zed`. Any other offset `map` takes where `edit` does, past the space where it stands after
 *  it. Where `edit` already writes a space right there, as when it puts the item's first block on
 *  the marker line (`itemOpening`), it is returned as it is. */
function spaceAfterMarker(text: string, edit: ListTabEdit, at: number): ListTabEdit {
  const start = Math.min(edit.start, at);
  const end = Math.max(edit.end, at);
  const place = edit.map(at);
  const made = { end: edit.end, start: edit.start, text: edit.replacement };
  const space = { end: place, start: place, text: " " };
  const replacement = editedText(text, composeEdits(text, made, [space]), start, end);
  const before = place > start ? replacement[place - start - 1] : text[start - 1];
  if (before === " ") return edit;
  return {
    end,
    map: (position) => {
      if (position === at) return place + 1;
      const mapped = edit.map(position);
      return mapped > place ? mapped + 1 : mapped;
    },
    replacement,
    start,
  };
}

/** `edit`, a key's edit of `text`, with one space after the bare marker or task's box alone that
 *  ends a line of `text` the edit reaches, where that line already ends so before the key
 *  (`needsSpaceAt`) and the key writes it otherwise (`spaceAfterMarker`): the empty item of a line
 *  the key moves takes the space a caret at its one place gives it, as a box reads as part of an
 *  empty task's marker. A line the key leaves as it was keeps its bytes, and so does a marker the
 *  key leaves bare, as the outer marker of `- - Bravo` that a lift of Bravo leaves alone on its
 *  line, and a bare marker whose item, as `tree`, the box's reading of `text`, holds it, opens its
 *  words on the next line with the task's box GFM reads there only while nothing follows the
 *  marker (`boxOpensBelow`). */
function spaceRewrittenLines(text: string, edit: ListTabEdit, tree: readonly Block[]): ListTabEdit {
  const written = editMade(text, edit);
  let spaced = edit;
  for (let at = lineStart(text, edit.start); at <= edit.end; ) {
    const end = lineEndAt(text, at);
    const head = markerLine(text, at);
    const empty =
      head !== undefined && needsSpaceAt(text, head, end)
        ? placeMarker(text, head, end)
        : undefined;
    const item = empty === undefined ? undefined : itemAt(tree, empty.at);
    if (empty !== undefined && (item === undefined || !boxOpensBelow(text, item, empty))) {
      const moved = edit.map(end);
      if (written.slice(lineStart(written, moved), moved) !== text.slice(at, end)) {
        spaced = spaceAfterMarker(text, spaced, end);
      }
    }
    const next = text.indexOf("\n", at);
    if (next === -1) break;
    at = next + 1;
  }
  return spaced;
}

/** Whether `items` holds the line that holds `offset` as one an item starts on (`itemLines`), with
 *  a marker on it; not a line that only looks like a marker, such as more of a paragraph. */
function isItemLine(text: string, offset: number, items: ReadonlyMap<number, boolean>): boolean {
  const start = lineStart(text, offset);
  return (
    markerLine(text, start) !== undefined && items.has(text.slice(0, start).split("\n").length)
  );
}

/** Maps a selection end before an item's words on its marker line to their start, on the next line
 *  where the marker line holds none of them (`wordsPlace`), in the item a caret there stands in
 *  (`caretLineItem`), also where other prefixes open the line before the item's marker, an item's
 *  marker, a quote's `>` or a definition's label, as in `- [^1]: 1. [ ]`; an end in the quotes and
 *  indent before the first line of an item's later paragraph (`laterParagraph`) to that
 *  paragraph's start; and an end on the first line of an item's words below a marker line that
 *  holds none of them, before those words, to their start (`wordsBelowMarker`), past a task's box
 *  GFM reads there, as the Proof editor, which has no place in them, reads it. An end on any other
 *  line stays where it is. */
function toItemWords(
  text: string,
  offset: number,
  items: ReadonlyMap<number, boolean>,
  tree: readonly Block[]
): number {
  const start = lineStart(text, offset);
  const onItemLine = isItemLine(text, offset, items);
  const own = onItemLine ? caretLineItem(text, start, offset, tree) : undefined;
  if (own !== undefined) return wordsPlace(text, own.head, offset, own.found.item);
  const later = laterParagraph(text, start, tree)?.words.position?.start.offset;
  const continued = later === undefined ? continuedLine(text, start, tree, true) : undefined;
  const words = continued === undefined ? later : wordsBelowMarker(text, continued.item);
  return words !== undefined && offset < words ? words : offset;
}

/** Whether the selection, after its ends map to item words, holds part of the words of one of
 *  the item's own paragraphs, not of its nested lists, as the Proof editor's `touchesParagraph`
 *  reads it. A task's words start after the box GFM reads as its task's (`opensTaskWords`); a box
 *  it reads as words, after a blank after the marker or past the content column, is words. An item
 *  that opens with no words has one place, after its marker and box, or, for an empty non-task
 *  item whose marker blanks follow, one character past its marker, while a bare marker keeps its
 *  end (`wordsPlace`): the selection
 *  touches it when it reaches that place, including when its original end stood at the item's
 *  line start. A line that is no list item line holds no words of the item (`lines`,
 *  `blockLines`): a selection that holds only such lines does not touch it.
 *  Where the item's marker line is such a line, as where a heading, a quote, code or a table opens
 *  the item there, the editor holds an empty first paragraph before that block: a selection
 *  touches the item's one place only where it reaches it from an earlier line, as the editor's
 *  crosses that paragraph, and one that starts on that line, at the block's start or inside it,
 *  does not. A reference definition that opens the item on its marker line, a list item line
 *  there (`blockLines`), stands where the item's words would: a selection that holds part of it,
 *  or that starts on that line after it, touches the item, as a caret on that line stands in it. */
function touchesItem(
  text: string,
  item: Item,
  head: ListMarker | undefined,
  from: number,
  to: number,
  lines: ReadonlySet<number>
): boolean {
  if (head === undefined) return false;
  const first = item.children[0];
  const opening = first?.type === "paragraph" || first?.type === "definition" ? first : undefined;
  const firstStart = opening?.position?.start.offset;
  const firstEnd =
    firstStart !== undefined && !lines.has(lineStart(text, firstStart))
      ? opening?.position?.end.offset
      : undefined;
  // An empty task's box alone, `[ ]` or `[x]` (`empty`), is no words; `[X]` alone is the item's.
  const opensWithWords = firstEnd !== undefined && !(head.empty && firstEnd <= head.end);
  if (
    opening?.type === "definition" &&
    firstEnd !== undefined &&
    from >= lineStart(text, head.at) &&
    from <= lineEndAt(text, head.at)
  ) {
    return true;
  }
  if (!opensWithWords) {
    const end = head.empty ? wordsPlace(text, head, head.end, item) : head.wordsStart;
    const reached = lines.has(lineStart(text, end)) ? from < end : from <= end;
    if (reached && end <= to) return true;
  }
  return item.children.some((child, index) => {
    if ((child.type !== "paragraph" && child !== opening) || (index === 0 && !opensWithWords)) {
      return false;
    }
    const childStart = child.position?.start.offset;
    const childEnd = child.position?.end.offset;
    if (childStart === undefined || childEnd === undefined || from >= childEnd) return false;
    const box = index === 0 && opensTaskWords(text, head.at, childStart, childEnd);
    const words = box ? afterTaskBox(text, childStart, childEnd) : childStart;
    if (words >= to) return false;
    if (lines.size === 0) return true;
    // The selected part of the paragraph holds a list item line.
    const stop = Math.min(to, childEnd);
    for (let at = lineStart(text, Math.max(from, words)); at < stop; ) {
      if (!lines.has(at)) return true;
      const newline = text.indexOf("\n", at);
      if (newline === -1) break;
      at = newline + 1;
    }
    return false;
  });
}

/** The item a selected item of one list joins on Tab, and how the sublist it is put in goes on. */
interface SinkTarget {
  /** The last item that stays, and its marker. */
  other: Item | undefined;
  otherHead: ListMarker | undefined;
  /** Whether an item has been put in `other` since it became the target. */
  filled: boolean;
  /** The list the next item put in `other` comes right after the last item of (`joinSublist`):
   *  the list `other` ends with, for the first, then the one the items put there stand in;
   *  undefined where none stands there. */
  sublist: Sublist | undefined;
  /** Where the paragraph ends that the next item put in `other` comes right after, if any: the
   *  one `other` ends with, for the first, and in a numbered list one the items before it became
   *  more of. */
  paragraphEnd: number | undefined;
}

/** Tab on `item`, a selected item of `list` that stands `depth` blocks deep and whose marker
 *  `head` reads: it moves into the sublist of `target.other` at that item's content column
 *  (`contentIndent`), one past the marker of an empty item that only blanks follow, and joins the
 *  list of its kind `other` ends with, or the one an item put before it opened, as the Proof editor
 *  joins it there (`joinSublist`). Where no list of its kind stands there, a numbered item opens one
 *  at 1. An item that comes right after a paragraph is written as the Proof editor writes it there
 *  (`itemOpening`). An item that already stands at that column goes in with no change of its
 *  indent: only the items before it that the key put in `other`, or the blank lines it takes out,
 *  kept it out of `other`. The first item put in an empty `other` that holds nothing, after blank
 *  lines that end `other` in CommonMark, takes those blank lines out, as the editor stores the
 *  item there (`blanksAfterEmptyItem`). Adds the changes to `edits` and the item to `moved`, in
 *  `other` (`readsBack`), keeps `target`'s `sublist` and `paragraphEnd` for the next item put in
 *  `other`, and returns whether `item` went in `other`. */
function sinkItem(
  text: string,
  list: List,
  target: SinkTarget,
  item: Item,
  head: ListMarker,
  depth: number,
  quotes: number,
  edits: SourceEdit[],
  moved: MovedBlock[]
): boolean {
  const { other, otherHead } = target;
  // One Tab puts the item in `other`'s sublist, two blocks deeper than it stands.
  if (other === undefined || otherHead === undefined || !fits(item, depth + 2)) return false;
  const by = contentIndent(otherHead) - head.indent;
  const blanks =
    target.filled || other.children.length > 0 || head.split !== undefined
      ? undefined
      : blanksAfterEmptyItem(text, otherHead, head.at - head.indentEnd);
  if (!target.filled) {
    target.filled = true;
    target.paragraphEnd = endingParagraph(other);
    target.sublist = sublistOf(text, other, quotes);
  }
  const { sublist, token } = joinSublist(text, edits, target.sublist, head);
  const opening = itemOpening(text, item, head, target.paragraphEnd, quotes);
  const placed = moveItem(text, item, head, by, token, edits, opening);
  if (placed === undefined) return false;
  if (blanks !== undefined) edits.push(blanks);
  moved.push({ at: head.at, marker: token, to: { item: otherHead.at, kind: "into" } });
  // In a numbered list, an item put in `other` after no numbered item there would open a list
  // there: one that cannot interrupt the paragraph it comes right after becomes more of it, which
  // then runs to the item's end. Any other opens the list the next item joins, after no paragraph.
  const opens =
    list.ordered === true && (target.sublist === undefined || !numberedMarker(target.sublist.last));
  const continues =
    opens && opening === undefined && continuesParagraph(text, head, target.paragraphEnd);
  if (!continues) target.sublist = sublist;
  target.paragraphEnd = continues ? placed.end : undefined;
  return true;
}

/** Tab and Shift+Tab over the selection `from`..`to` (`selectionTabEdit`). The moves read an end
 *  inside a construct the list keys keep whole at its nearer edge (`unitEdge`), and an end in a
 *  mark's delimiters, or at an edge of its marked words, at the edge of the mark it stands next
 *  to, outside it (`splitMarks`), as the Proof editor, which has no place in delimiters, reads it:
 *  an end in the closing delimiters of a mark that ends a paragraph stands at the paragraph's end
 *  and selects none of its words. `map` keeps such an end where the person put it, moved only with
 *  the text the key changes; where the key moves an item, an end before its item's words on its
 *  marker line it puts where the editor's caret stands, and so an end the moves read there too,
 *  as one in the opening delimiters of the marks the words open with (`selectionTabEdit`). A
 *  caret is `listTabEdit`'s. */
export function listSelectionTabEdit(
  text: string,
  from: number,
  to: number,
  outdent: boolean
): ListTabEdit | undefined {
  if (from === to) return listTabEdit(text, from, outdent);
  const tree = boxBlocks(text);
  const fromWords = wordsAt(tree, from);
  const toWords = wordsAt(tree, to);
  return selectionTabEdit(
    text,
    [from, splitMarks(text, fromWords, unitEdge(text, fromWords, from)).place],
    [to, splitMarks(text, toWords, unitEdge(text, toWords, to)).place],
    outdent,
    tree
  );
}

/** Maps selection ends in marker lines, in the quotes and indent before an item's later
 *  paragraph, and before a task's box below a bare marker, to item words (`toItemWords`), then
 *  plans selected sibling runs from one tree and re-indents each moved subtree once. A selection
 *  of a marker alone, or of such quotes and indent alone, becomes a caret at the words and moves
 *  that item. Descendants of moved items are never revisited. Lifts adopt following siblings, and
 *  the blocks after their list in its parent item, under the last lifted item. Words the moves put
 *  where GFM reads a task's box take a backslash (`checkedTabEdits`). No other line changes: where
 *  the text the key writes would read a block outside the items and blocks it moves otherwise, or
 *  would not read those at their new place with their words (`readsBack`), the key changes
 *  nothing, and the text and the selection stay as they were. The disjoint source edits share one
 *  replacement and position map, so the key makes one native edit, one undo step of the box. Where
 *  the key moves an item, `map` puts an end that stood before its item's words on their line where
 *  the Proof editor's selection stands, which has no place there: the selection's start past the
 *  opening delimiters of the marks the words open with that closing delimiters typing over the
 *  selection leaves pair with (`afterOpeners`), where a typed word takes their marks, and its end
 *  at their start, before those delimiters, so typing over the selection keeps the marker and the
 *  marks, and leaves no delimiters as words where it takes a mark's closing ones; any other end
 *  it keeps. An end at the one place of an empty item whose marker or task's box ends its line
 *  with nothing after it gets a space there and goes past it, as a caret there does, where the key
 *  moves that item (`needsSpaceAt`, `spaceAfterMarker`). A line that is no list item line, of a
 *  heading, a quote, a table or code inside an item, makes no item touched (`touchesItem`,
 *  `blockLines`), so a selection that holds only such lines is the browser's own. `tree` is the
 *  whole of `text` as the box reads it (`boxBlocks`), as for a caret (`listTabEdit`). Each end
 *  comes as the person put it (`ownFrom`, `ownTo`), which `map` takes, and as the moves read it
 *  (`givenFrom`, `givenTo`): an end the moves read elsewhere goes where the end they read goes,
 *  where the key puts that one elsewhere than it maps it, and else stays where the person put
 *  it. */
function selectionTabEdit(
  text: string,
  [ownFrom, givenFrom]: readonly [number, number],
  [ownTo, givenTo]: readonly [number, number],
  outdent: boolean,
  tree: readonly Block[]
): ListTabEdit | undefined {
  if (givenFrom === givenTo) {
    return listTabEdit(text, givenFrom, outdent, tree, [givenFrom, ownFrom, ownTo]);
  }
  const items = itemLines(tree);
  const from = toItemWords(text, givenFrom, items, tree);
  const to = toItemWords(text, givenTo, items, tree);
  const fromEnd: SelectionEnd = [ownFrom, givenFrom, from];
  const toEnd: SelectionEnd = [ownTo, givenTo, to];
  if (from === to) {
    const edit = listTabEdit(text, from, outdent, tree);
    // `listTabEdit` writes the space for the caret the ends become.
    return edit === undefined || changesNothing(edit)
      ? edit
      : mapSelectionEnds(text, tree, edit, fromEnd, toEnd);
  }
  const edits: SourceEdit[] = [];
  // Each block the moves put in another place, with where it then stands (`readsBack`).
  const moved: MovedBlock[] = [];
  let touched = false;
  const lines = blockLines(text, tree, true);
  /** Visits only unmoved original branches so their source spans remain disjoint. */
  const visit = (
    nodes: readonly Block[],
    parent: ListMarker | undefined,
    quotes: number,
    depth: number
  ): void => {
    // The last list of `nodes` with items to lift, at `nodes[pending.at]`. Its lift waits for the
    // blocks that follow it in `parent`'s item, which go into its last lifted item.
    let pending:
      | { readonly at: number; readonly lifted: readonly number[]; readonly list: List }
      | undefined;
    /** Lifts the pending list's items, with the blocks of `nodes` after it and before `end`. */
    const liftPending = (end: number) => {
      if (parent === undefined || pending === undefined) return;
      const before = { edits: edits.length, moved: moved.length };
      const after = nodes.slice(pending.at + 1, end);
      const { lifted, list } = pending;
      const lift = liftItems(text, list, lifted, parent, after, quotes, edits, moved);
      if (lift === undefined) {
        edits.length = before.edits;
        moved.length = before.moved;
      }
    };
    for (let at = 0; at < nodes.length; at++) {
      const node = nodes[at];
      const start = node.position?.start;
      if (start?.offset !== undefined && start.offset - start.column + 1 > to) break;
      if (node.type !== "list") {
        // A footnote's definition holds its blocks as a quote does, with no `>` of its own.
        const quote = node.type === "blockquote" ? 1 : 0;
        if (holdsBlocks(node)) visit(node.children, undefined, quotes + quote, depth + 1);
        continue;
      }
      const lifted: number[] = [];
      // What a touched item joins on Tab (`sinkItem`): no item before the list's first stays.
      const target: SinkTarget = {
        filled: false,
        other: undefined,
        otherHead: undefined,
        paragraphEnd: undefined,
        sublist: undefined,
      };
      for (let index = 0; index < node.children.length; index++) {
        const item = node.children[index];
        // The selection touches no item whose line starts after the selection's end, nor any
        // item after that one.
        const start = item.position?.start;
        if (start?.offset !== undefined && start.offset - start.column + 1 > to) break;
        const head = selectionMarker(text, item, quotes);
        const selected = touchesItem(text, item, head, from, to, lines);
        if (selected) touched = true;
        // Selected parents carry their descendants; revisit only items that stay.
        if (selected && head !== undefined) {
          if (outdent) {
            if (parent !== undefined && parent.indent !== head.indent) {
              lifted.push(index);
              continue;
            }
          } else if (sinkItem(text, node, target, item, head, depth + 2, quotes, edits, moved)) {
            continue;
          }
        }
        // An item after a lifted one moves under it, and nothing in it is touched: the selection
        // reaches it only across its own first paragraph.
        if (lifted.length > 0) continue;
        target.other = item;
        target.otherHead = head;
        target.filled = false;
        visit(item.children, head, quotes, depth + 2);
      }
      if (parent !== undefined && lifted.length > 0) {
        // By then this list stands in the pending list's last lifted item, and the Proof editor
        // lifts its items out of that item with the blocks after it: the pending list takes
        // only the blocks up to this one.
        liftPending(at);
        pending = { at, lifted, list: node };
      }
    }
    liftPending(nodes.length);
  };
  visit(tree, undefined, 0, 0);
  if (!touched) return undefined;
  // A key that moves nothing leaves the text and the selection as they were.
  const still = {
    end: givenFrom,
    map: (position: number) => position,
    replacement: "",
    start: givenFrom,
  };
  const checked = checkedTabEdits(text, tree, edits, moved);
  if (checked === undefined) return still;
  const joined = joinEdits(text, checked[0].start, checked[checked.length - 1].end, checked);
  return mapSelectionEnds(text, tree, spaceRewrittenLines(text, joined, tree), fromEnd, toEnd);
}

/** An end of a selection a key plans for: as the person put it (`own`), as the moves read it
 *  (`given`, `listSelectionTabEdit`), and as that maps to item words (`words`, `toItemWords`). */
type SelectionEnd = readonly [own: number, given: number, words: number];

/** `spaced`, a key's edit of `text` for the selection `from`..`to`, with `map` taking each end where
 *  `selectionTabEdit` says it goes, and any other offset where `spaced` maps it. Two ends at one
 *  item's words are one caret there, past the opening delimiters of the marks the words open with;
 *  else the selection's start, where the moves read it before an item's words, goes past the
 *  opening delimiters that closing delimiters typing over the selection leaves pair with, and its
 *  end to the words' start, and each then lands where `landEnd` puts it. An end the person
 *  put elsewhere than the moves read it stays where the person put it, moved only with the text
 *  the key changes, unless the ends are one caret or the end the moves read goes to an item's
 *  words. */
function mapSelectionEnds(
  text: string,
  tree: readonly Block[],
  spaced: ListTabEdit,
  [ownFrom, givenFrom, from]: SelectionEnd,
  [ownTo, givenTo, to]: SelectionEnd
): ListTabEdit {
  // Ends that both stand at one item's words are one caret there, past the opening delimiters
  // of the marks the words open with, though one of them already stood at their start.
  const caret = from === to ? afterOpeners(text, wordsAt(tree, from), from) : undefined;
  const kept = (own: number, given: number, place: number) =>
    own !== given && caret === undefined && place === given;
  const toPlace = caret ?? to;
  // Where the selection's end stands in `text`. A moved start goes past only the opening
  // delimiters that the closing ones typing over the selection leaves pair with: anywhere else a
  // word typed there takes no mark, and the opening delimiters would read as words.
  const end = kept(ownTo, givenTo, toPlace) ? ownTo : toPlace;
  const fromPlace =
    caret ?? (from === givenFrom ? from : afterOpeners(text, wordsAt(tree, from), from, end));
  const land = (own: number, given: number, place: number, until: number | undefined) =>
    kept(own, given, place) ? spaced.map(own) : landEnd(text, tree, spaced, place, until);
  return {
    ...spaced,
    map: (position) =>
      position === ownFrom
        ? land(ownFrom, givenFrom, fromPlace, end)
        : position === ownTo
          ? land(ownTo, givenTo, toPlace, caret)
          : spaced.map(position),
  };
}

/** Where `end`, an end of a selection, stands after `spaced`, a key's edit of `text`: where it
 *  maps it, but an end at the inner marker of a line of two markers, the outer item's place, goes
 *  to the inner item's words where the key puts that marker at the start of a line of its own, as
 *  the Proof editor's selection has no place before a marker, and a word typed over the selection
 *  would make the marker words: where `until` is given, as for the selection's start, past the
 *  opening delimiters of the marks the words open with that closing delimiters typing up to
 *  `until` leaves pair with, where a typed word takes their marks (`afterOpeners`), and else before
 *  them, as for its end. */
function landEnd(
  text: string,
  tree: readonly Block[],
  spaced: ListTabEdit,
  end: number,
  until: number | undefined
): number {
  const mapped = spaced.map(end);
  const head = markerAt(text, end);
  if (head === undefined || /^[ \t>]*$/.test(text.slice(lineStart(text, end), end))) return mapped;
  const written = editMade(text, spaced);
  if (!/^[ \t>]*$/.test(written.slice(lineStart(written, mapped), mapped))) return mapped;
  const words = wordsPlace(text, head, end, itemAt(tree, end));
  return spaced.map(
    until === undefined ? words : afterOpeners(text, wordsAt(tree, words), words, until)
  );
}
