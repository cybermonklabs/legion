import { fromMarkdown } from "mdast-util-from-markdown";

import { afterOpeners, splitMarks, unitEdge, wordsAt } from "./textarea-list-inline";
import {
  itemOpening,
  itemTabEdit,
  joinEdits,
  joinsList,
  keepBlocksOut,
  type ListTabEdit,
  liftItems,
  moveItem,
} from "./textarea-list-move";
import {
  afterTaskBox,
  atBareMarker,
  type Block,
  caretLineItem,
  contentIndent,
  continuedLine,
  continuesParagraph,
  endingParagraph,
  fits,
  ITEM_WORDS,
  type Item,
  itemLines,
  itemWordsPlace,
  type List,
  type ListMarker,
  lineStart,
  markerBefore,
  markerLine,
  ownLineItem,
  type Probe,
  paragraphBeforeList,
  probeAfter,
  type SourceEdit,
  sameOffset,
  selectionMarker,
  withProbes,
  wordsPlace,
} from "./textarea-list-source";

/**
 * Tab and Shift+Tab planning: the edit either key makes for the caret's item (`listTabEdit`) or
 * for every item a selection touches (`listSelectionTabEdit`), one replacement of the box's text
 * with a map of its offsets. The item moves it plans with are in `textarea-list-move.ts`, the
 * reading of the source in `textarea-list-source.ts` and the places in an item's words in
 * `textarea-list-inline.ts`. Making the edit in the box is `textarea-list-keys.ts`'s.
 */

/** Moves the item whose words the caret stands in, an inner item where markers share its line
 *  (`caretLineItem`), with its source subtree, and on lift adopts its later siblings at their old
 *  depth and the blocks after its list in its parent item. A caret before the item's words on its
 *  marker line stands in that item, and `map` puts it where the Proof editor's caret stands, which
 *  has no place before the words: at their start (`itemPlace`), on the next line where the marker
 *  line holds none of them and the item's first paragraph opens there (`wordsPlace`), past the
 *  opening delimiters of the marks they open with (`afterOpeners`), whether the key moves the item
 *  or is taken with no change. Where that place is the one place of an empty item whose marker has
 *  nothing after it, the key writes the space after the marker, and the caret goes past it, where
 *  the newline key leaves it, so the words typed there are the item's (`spaceAfterMarker`). Any
 *  other caret `map` keeps where the person put it, moved only with the text the key changes. A
 *  caret on a line of an item's words after their first, lazy or indented, on the first line of
 *  its words where they open after a marker line that holds none of them, and one that only looks
 *  like a marker alike, stands in those words (`continuedLine`), as the editor's caret stands in
 *  the item whose words it holds: the key moves that item as a caret in its words on its marker
 *  line does (`ownLineItem`), an inner item where markers share that line, and keeps the caret
 *  where the person put it, its line's quotes and indent included, which the move only shifts.
 *  The bare marker Tab writes there for an empty item is that item's own line, and moves it.
 *  `tree` is `text`'s own, read with `ITEM_WORDS`, where the caller has already parsed it. */
export function listTabEdit(
  text: string,
  caret: number,
  outdent: boolean,
  tree?: readonly Block[]
): ListTabEdit | undefined {
  const start = lineStart(text, caret);
  const candidate = markerLine(text, start);
  if (candidate === undefined && !markerBefore(text, start)) return undefined;
  const blocks = tree ?? fromMarkdown(text, ITEM_WORDS).children;
  const continued = continuedLine(text, start, candidate, blocks, true);
  if (continued !== undefined) {
    const own = ownLineItem(text, continued.item, blocks);
    return own === undefined ? undefined : itemTabEdit(text, own.start, own, outdent);
  }
  if (candidate === undefined) return undefined;
  const item = caretLineItem(text, start, caret, candidate, blocks);
  if (item === undefined) return undefined;
  const itemEdit = itemTabEdit(text, start, item, outdent);
  if (itemEdit === undefined) return undefined;
  const words = wordsPlace(text, item.head, caret, item.found.item, item.original);
  const edit = atBareMarker(text, item.head, words)
    ? spaceAfterMarker(text, itemEdit, words)
    : itemEdit;
  if (words === caret) return edit;
  const placed = afterOpeners(text, item.nodes, words);
  return { ...edit, map: (position) => edit.map(position === caret ? placed : position) };
}

/** `edit`, a list key's edit of `text`, with a space put after the marker that ends at `at`, the
 *  bare marker of an empty item, which has nothing after it (`atBareMarker`), and `map` taking
 *  `at`, that item's one place, past the space: the newline key writes such a marker so, and words
 *  typed right after the bare marker would join it and make it no marker, as `*Zed` is. Any other
 *  offset `map` takes where `edit` does, past the space where it stands after it. Where `edit`
 *  already writes a space right there, as when it puts the item's first block on the marker line
 *  (`itemOpening`), it is returned as it is. */
function spaceAfterMarker(text: string, edit: ListTabEdit, at: number): ListTabEdit {
  const start = Math.min(edit.start, at);
  const end = Math.max(edit.end, at);
  // The text from `start` to `end` once `edit` is made: no offset before `edit.start` moves.
  const made = text.slice(start, edit.start) + edit.replacement + text.slice(edit.end, end);
  const place = edit.map(at);
  const before = place > start ? made[place - start - 1] : text[start - 1];
  if (before === " ") return edit;
  return {
    end,
    map: (position) => {
      if (position === at) return place + 1;
      const mapped = edit.map(position);
      return mapped > place ? mapped + 1 : mapped;
    },
    replacement: `${made.slice(0, place - start)} ${made.slice(place - start)}`,
    start,
  };
}

/** The marker of the line that holds `offset`, where `items` holds that line as one an item starts
 *  on (`itemLines`); undefined on any other line, as one that only looks like a marker, such as
 *  more of a paragraph. */
function itemLineHead(
  text: string,
  offset: number,
  items: ReadonlyMap<number, boolean>
): ListMarker | undefined {
  const start = lineStart(text, offset);
  const head = markerLine(text, start);
  return head !== undefined && items.has(text.slice(0, start).split("\n").length)
    ? head
    : undefined;
}

/** Maps a selection end before an item's words on its marker line to their start, on the next line
 *  where the marker line holds none of them (`itemWordsPlace`, of the item in `tree`, whose source
 *  `original` maps onto `text`). An end on a line no item starts on (`itemLineHead`) stays where it
 *  is. */
function toItemWords(
  text: string,
  offset: number,
  items: ReadonlyMap<number, boolean>,
  tree: readonly Block[],
  original: (offset: number) => number
): number {
  const head = itemLineHead(text, offset, items);
  return head === undefined ? offset : itemWordsPlace(text, head, offset, tree, original);
}

/** Whether the selection, after its ends map to item words, holds part of the words of one of
 *  the item's own paragraphs, not of its nested lists, as the Proof editor's `touchesParagraph`
 *  reads it. A task's words start after its box. An item that opens with no words has one place,
 *  after its marker and box: the selection touches it when it reaches that place, including
 *  when its original end stood at the item's line start. */
function touchesItem(
  text: string,
  item: Item,
  head: ListMarker | undefined,
  original: (offset: number) => number,
  from: number,
  to: number
): boolean {
  if (head === undefined) return false;
  const first = item.children[0];
  const firstEnd = first?.type === "paragraph" ? first.position?.end.offset : undefined;
  // A task's box alone, and the content a probe put after a bare marker, are no words.
  const opensWithWords = firstEnd !== undefined && !(head.empty && original(firstEnd) <= head.end);
  if (!opensWithWords) {
    const end = head.empty ? head.end : head.at + head.token.length + head.padding.length;
    if (from <= end && end <= to) return true;
  }
  return item.children.some((child, index) => {
    if (child.type !== "paragraph" || (index === 0 && !opensWithWords)) return false;
    const childStart = child.position?.start.offset;
    const childEnd = child.position?.end.offset;
    if (childStart === undefined || childEnd === undefined || from >= original(childEnd)) {
      return false;
    }
    const words = index === 0 ? afterTaskBox(text, original(childStart)) : original(childStart);
    return words < to;
  });
}

/** The tree the moves of the selection `from`..`to` are planned in, how an offset of the source it
 *  was parsed from maps onto `text`, and the lines of `bare` markers. A bare marker on a line of
 *  the selection that is no item is probed as `caretLineItem` probes it, and kept where the probe
 *  makes it an item in another item, but on a line of an item's words after their first it is
 *  those words, as for a caret (`listTabEdit`), unless it is the marker Tab writes there for an
 *  empty item (`continuedLine`). One parse with every probe reads them all; where it keeps only
 *  some, a last parse holds those alone. `tree` is `text`'s own, with no probe. */
function selectionTree(text: string, from: number, to: number, tree: readonly Block[]) {
  const candidates: { readonly line: number; readonly probe: Probe }[] = [];
  let items: Map<number, boolean> | undefined;
  let start = lineStart(text, from);
  for (let line = text.slice(0, start).split("\n").length; start <= to; line++) {
    const candidate = markerLine(text, start);
    if (candidate?.empty) {
      items ??= itemLines(tree);
      const words = continuedLine(text, start, candidate, tree) !== undefined;
      if (!items.has(line) && !words) candidates.push({ line, probe: probeAfter(candidate) });
    }
    const newline = text.indexOf("\n", start);
    if (newline === -1) break;
    start = newline + 1;
  }
  const unprobed = { bare: new Set<number>(), original: sameOffset, tree };
  if (candidates.length === 0) return unprobed;
  let probed = withProbes(
    text,
    candidates.map(({ probe }) => probe)
  );
  let probedTree = fromMarkdown(probed.source).children;
  const nested = itemLines(probedTree);
  const kept = candidates.filter(({ line }) => nested.get(line) === true);
  if (kept.length === 0) return unprobed;
  if (kept.length < candidates.length) {
    probed = withProbes(
      text,
      kept.map(({ probe }) => probe)
    );
    probedTree = fromMarkdown(probed.source).children;
  }
  const bare = new Set(kept.map(({ line }) => line));
  return { bare, original: probed.original, tree: probedTree };
}

/** The item a selected item of one list joins on Tab, and how the sublist it is put in goes on. */
interface SinkTarget {
  /** The last item that stays, and its marker. */
  other: Item | undefined;
  otherHead: ListMarker | undefined;
  /** Whether an item has been put in `other` since it became the target. */
  filled: boolean;
  /** In a numbered list, whether the next item put in `other` joins the numbered list `other`
   *  ends with; undefined before the first is put. */
  joins: boolean | undefined;
  /** Where the paragraph ends that the next item put in `other` comes right after, if any: the
   *  one `other` ends with, for the first, and in a numbered list one the items before it became
   *  more of. */
  paragraphEnd: number | undefined;
}

/** Tab on `item`, a selected item of `list` that stands `depth` blocks deep and whose marker
 *  `head` reads: it moves into the sublist of `target.other` at that item's content column. In a
 *  numbered list it opens that sublist at 1 where it does not join the numbered list `other` ends
 *  with. An item that comes right after a paragraph is written as the Proof editor writes it there
 *  (`itemOpening`). `shift` is the columns `keepBlocksOut` has moved the list's lines by, where it
 *  moved the list out of the item before it: the item moves from there, and writes each line it
 *  moves anew, so the edit `keepBlocksOut` planned for that line gives way (`selectionTabEdit`).
 *  Adds the changes to `edits`, keeps `target`'s `joins` and `paragraphEnd` for the next item put
 *  in `other`, and returns whether `item` moved. */
function sinkItem(
  text: string,
  list: List,
  target: SinkTarget,
  item: Item,
  head: ListMarker,
  depth: number,
  quotes: number,
  original: (offset: number) => number,
  edits: SourceEdit[],
  shift: number
): boolean {
  const { other, otherHead } = target;
  // One Tab puts the item in `other`'s sublist, two blocks deeper than it stands.
  if (other === undefined || !fits(item, depth + 2)) return false;
  const by = otherHead === undefined ? 0 : otherHead.indent + otherHead.width - head.indent;
  if (!target.filled) {
    target.filled = true;
    target.paragraphEnd = endingParagraph(other, original);
    if (list.ordered) target.joins = joinsList(text, other, head.token, quotes, original);
  }
  const token = target.joins === false ? `1${head.token.at(-1)}` : head.token;
  const opening = itemOpening(text, item, head, target.paragraphEnd, quotes, original);
  const anew = shift !== 0;
  const moved =
    by === 0
      ? undefined
      : moveItem(text, item, head, by + shift, token, quotes, original, edits, opening, anew);
  if (moved === undefined) return false;
  // In a numbered list, an item that cannot interrupt the paragraph becomes more of it, which then
  // runs to the item's end. Any other opens the list the next item joins, after no paragraph.
  const continues =
    target.joins === false &&
    opening === undefined &&
    continuesParagraph(text, head, target.paragraphEnd);
  if (target.joins === false && !continues) target.joins = true;
  target.paragraphEnd = continues ? moved.end : undefined;
  return true;
}

/** Tab and Shift+Tab over the selection `from`..`to` (`selectionTabEdit`). The moves read an end
 *  inside a construct the list keys keep whole at its nearer edge (`unitEdge`), and an end in a
 *  mark's delimiters, or at an edge of its marked words, at the edge of the mark it stands next
 *  to, outside it (`splitMarks`), as the Proof editor, which has no place in delimiters, reads it:
 *  an end in the closing delimiters of a mark that ends a paragraph stands at the paragraph's end
 *  and selects none of its words. `map` keeps such an end where the person put it, moved only with
 *  the text the key changes; an end before its item's words on its marker line it puts where the
 *  editor's caret stands (`selectionTabEdit`). A caret is `listTabEdit`'s. */
export function listSelectionTabEdit(
  text: string,
  from: number,
  to: number,
  outdent: boolean
): ListTabEdit | undefined {
  if (from === to) return listTabEdit(text, from, outdent);
  const tree = fromMarkdown(text, ITEM_WORDS).children;
  const fromWords = wordsAt(tree, from);
  const toWords = wordsAt(tree, to);
  return selectionTabEdit(
    text,
    splitMarks(text, fromWords, unitEdge(text, fromWords, from)).place,
    splitMarks(text, toWords, unitEdge(text, toWords, to)).place,
    outdent,
    tree
  );
}

/** Maps selection ends in marker lines to item words, then plans selected sibling runs from one
 *  tree and re-indents each moved subtree once. A marker-only selection becomes a caret at the
 *  words and moves that item. Descendants of moved items are never revisited. Lifts adopt
 *  following siblings, and the blocks after their list in its parent item, under the last lifted
 *  item. The disjoint source edits share one replacement and position map, so the browser owns
 *  a single insertText and Undo. `map` puts an end that stood before its item's words on their
 *  line where the Proof editor's caret stands, which has no place there: at their start, past the
 *  opening delimiters of the marks they open with (`afterOpeners`), so typing over the selection
 *  keeps the marker; any other end it keeps. An end at the one place of an empty item whose
 *  marker has nothing after it gets the space after that marker and goes past it, as a caret
 *  there does (`spaceAfterMarker`). `plain` is the tree of `text`. */
function selectionTabEdit(
  text: string,
  givenFrom: number,
  givenTo: number,
  outdent: boolean,
  plain: readonly Block[]
): ListTabEdit | undefined {
  if (givenFrom === givenTo) return listTabEdit(text, givenFrom, outdent, plain);
  // A mapped end stays on its line, so the tree of the ends as given is the tree of the mapped
  // ones.
  const { bare, original, tree } = selectionTree(text, givenFrom, givenTo, plain);
  const items = itemLines(tree);
  const from = toItemWords(text, givenFrom, items, tree, original);
  const to = toItemWords(text, givenTo, items, tree, original);
  // Where the ends meet, `listTabEdit` writes the space for the caret they become.
  const spacedEnds =
    from === to
      ? []
      : [from, to].filter((end) => {
          const head = itemLineHead(text, end, items);
          return head !== undefined && atBareMarker(text, head, end);
        });
  const placed = (edit: ListTabEdit | undefined): ListTabEdit | undefined => {
    if (edit === undefined) return undefined;
    const spaced = spacedEnds.reduce((moved, at) => spaceAfterMarker(text, moved, at), edit);
    if (from === givenFrom && to === givenTo) return spaced;
    const fromPlace = from === givenFrom ? from : afterOpeners(text, wordsAt(plain, from), from);
    const toPlace = to === givenTo ? to : afterOpeners(text, wordsAt(plain, to), to);
    return {
      ...spaced,
      map: (position) =>
        spaced.map(position === givenFrom ? fromPlace : position === givenTo ? toPlace : position),
    };
  };
  if (from === to) return placed(listTabEdit(text, from, outdent, plain));
  const edits: SourceEdit[] = [];
  // The edits of `keepBlocksOut`. A move planned after one, inside a block it moved, starts from
  // where the block then stands and writes each line it moves anew there (`shift`), so an edit of
  // `keepBlocksOut` that a later edit overlaps gives way to it.
  const kept = new Set<SourceEdit>();
  let touched = false;
  /** Visits only unmoved original branches; their source spans remain disjoint. `parentParagraph`
   *  is where the paragraph ends that `parent`'s line opens right after, if any (`liftItems`).
   *  `shift` is the columns `keepBlocksOut` has moved the lines of `nodes` by, which each move
   *  inside them adds to its own: after their quotes, the lines in a quote among them stay where
   *  they stood. */
  const visit = (
    nodes: readonly Block[],
    parent: ListMarker | undefined,
    parentParagraph: number | undefined,
    quotes: number,
    depth: number,
    shift: number
  ): void => {
    // The columns `keepBlocksOut` moves the lines of each block of `nodes` it moves by.
    const moved = new Map<Block, number>();
    // The last list of `nodes` with items to lift, at `nodes[pending.at]`. Its lift waits for the
    // blocks that follow it in `parent`'s item, which go into its last lifted item.
    let pending:
      | { readonly at: number; readonly lifted: readonly number[]; readonly list: List }
      | undefined;
    /** Lifts the pending list's items, with the blocks of `nodes` after it and before `end`. */
    const liftPending = (end: number) => {
      if (parent === undefined || pending === undefined) return;
      const before = edits.length;
      const after = nodes.slice(pending.at + 1, end);
      const { lifted, list } = pending;
      const lift = liftItems(
        text,
        list,
        lifted,
        parent,
        parentParagraph,
        after,
        quotes,
        original,
        edits
      );
      if (lift === undefined) edits.length = before;
    };
    for (let at = 0; at < nodes.length; at++) {
      const node = nodes[at];
      const start = node.position?.start;
      if (start?.offset !== undefined && original(start.offset - start.column + 1) > to) break;
      const nodeShift = moved.get(node) ?? shift;
      if (node.type === "blockquote") {
        visit(node.children, undefined, undefined, quotes + 1, depth + 1, 0);
      }
      if (node.type !== "list") continue;
      const lifted: number[] = [];
      // What a touched item joins on Tab (`sinkItem`): no item before the list's first stays.
      const target: SinkTarget = {
        filled: false,
        joins: undefined,
        other: undefined,
        otherHead: undefined,
        paragraphEnd: undefined,
      };
      // Whether Tab put the list's last item in another, which is then the list's last.
      let sankLast = false;
      for (let index = 0; index < node.children.length; index++) {
        const item = node.children[index];
        // The selection touches no item whose line starts after the selection's end, nor any
        // item after that one.
        const start = item.position?.start;
        if (start?.offset !== undefined && original(start.offset - start.column + 1) > to) break;
        const head = selectionMarker(text, item, quotes, original);
        const selected = touchesItem(text, item, head, original, from, to);
        if (selected) touched = true;
        // Selected parents carry their descendants; revisit only items that stay.
        if (selected && head !== undefined) {
          if (outdent) {
            if (parent !== undefined && parent.indent !== head.indent) {
              lifted.push(index);
              continue;
            }
          } else if (
            sinkItem(text, node, target, item, head, depth + 2, quotes, original, edits, nodeShift)
          ) {
            sankLast = index === node.children.length - 1;
            continue;
          }
        }
        // An item after a lifted one moves under it, and nothing in it is touched: the selection
        // reaches it only across its own first paragraph.
        if (lifted.length > 0) continue;
        // A bare marker is an item only as itself: CommonMark reads it as more of the item before
        // it, so the items next to it and in it move by that item.
        const isBare = item.position !== undefined && bare.has(item.position.start.line);
        if (!isBare) {
          target.other = item;
          target.otherHead = head;
          target.filled = false;
        }
        if (isBare) {
          visit(item.children, parent, parentParagraph, quotes, depth, nodeShift);
        } else {
          // An item whose marker follows `parent`'s on their line shares the line's paragraph
          // (`lineParagraph`).
          const opening =
            head?.split === undefined
              ? paragraphBeforeList(node.children[index - 1], nodes[at - 1], original)
              : parentParagraph;
          visit(item.children, head, opening, quotes, depth + 2, nodeShift);
        }
      }
      if (sankLast && target.otherHead !== undefined) {
        const container = parent === undefined ? 0 : contentIndent(parent);
        // The content column of the item now the list's last, read against the indents the later
        // blocks have in `text`: the list's lines have moved by `nodeShift`, theirs by `shift`.
        const column = contentIndent(target.otherHead) + nodeShift - shift;
        const before = edits.length;
        const after = nodes.slice(at + 1);
        keepBlocksOut(text, after, column, container, quotes, original, edits, shift, moved);
        for (const edit of edits.slice(before)) kept.add(edit);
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
  visit(tree, undefined, undefined, 0, 0, 0);
  if (!touched) return undefined;
  const planned =
    kept.size === 0
      ? edits
      : edits.filter((edit, index) => !kept.has(edit) || !overlapsLater(edits, index));
  if (planned.length === 0) {
    return placed({ end: from, map: (position) => position, replacement: "", start: from });
  }
  // A sort keeps the order of edits at one offset: an indent put in before the marker it moves.
  planned.sort((a, b) => a.start - b.start);
  return placed(joinEdits(text, planned[0].start, planned[planned.length - 1].end, planned));
}

/** Whether an edit of `edits` after the one at `index` replaces part of what that one replaces. */
function overlapsLater(edits: readonly SourceEdit[], index: number): boolean {
  const { end, start } = edits[index];
  for (let later = index + 1; later < edits.length; later++) {
    if (edits[later].start < end && start < edits[later].end) return true;
  }
  return false;
}
