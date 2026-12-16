import { boxBlocks, sourceLine } from "./textarea-list-box-reading";
import {
  composeEdits,
  editedText,
  type NewlineEdit,
  placeAfter,
  placeBefore,
} from "./textarea-list-edits";
import { marker, markerLine, TASK_BOX_WIDTH, taskBoxAt } from "./textarea-list-marker";
import { shiftLaterLines } from "./textarea-list-move";
import type { NewlinePlan } from "./textarea-list-newline-contract";
import { emptyItemPlan } from "./textarea-list-newline-empty";
import { escapeLineOpenings } from "./textarea-list-newline-escapes";
import { splitInWords } from "./textarea-list-newline-in-words";
import { checkedNewline } from "./textarea-list-newline-intent";
import {
  splitAboveWords,
  splitAtEnd,
  splitAtMarkers,
  splitLaterParagraph,
} from "./textarea-list-newline-split";
import {
  type NewlineItem,
  type SplitContext,
  type SplitForm,
  type SplitOutcome,
  splitContext,
} from "./textarea-list-newline-split-context";
import {
  blockLines,
  caretLineItem,
  continuedLine,
  itemPlace,
  laterParagraph,
  openingWords,
  ownLineItem,
} from "./textarea-list-place";
import { lineStart } from "./textarea-list-reading";
import { blockEnd } from "./textarea-list-tree";

/**
 * The newline key on a list item's line: the plan of its edit, which names what the key means
 * (`NewlineIntent`) before the one contract judges it (`checkedNewline`).
 */

/** The item the newline key acts on with the caret at `caret`, as `caretLineItem` reads it
 *  (`NewlineItem`). On the item's own line, a caret before its words stands at their start
 *  (`itemPlace`). Where that line holds none of the item's words, a task's box aside, and the
 *  item's first paragraph opens on a later line (`openingWords`), every caret on it stands at the
 *  start of that paragraph, where the editor's caret enters the item, and the key acts as it does
 *  there, but for a caret at that line's end, which stands after a hard break the words open with,
 *  as at the end of any line a hard break ends. On a later line of one of its paragraphs, lazy or
 *  indented, a line that only looks like a marker included, on the first line of its first
 *  paragraph where its marker line holds nothing after the marker (`continuedLine`), and on the
 *  first line of a later paragraph that it holds right among its own blocks (`laterParagraph`),
 *  the caret stands in that paragraph's words, as the Proof editor's does: the editor holds the
 *  line break, with the quotes and indent after it, as one space of the words, so a caret in those
 *  quotes and indent stands at the start of the line's words. Undefined on any other line: on a
 *  line that is no list item line (`blockLines`), a line of a heading, a quote, a table or code
 *  inside the item, its marker line included where that block starts there. The key reads the
 *  whole text as the box reads it (`boxBlocks`), tables included, so a line of markers alone
 *  under an item's words holds the empty items the box reads there, and each item stands in the
 *  item the box puts it in and ends where the box ends it. */
function newlineItem(text: string, caret: number): NewlineItem | undefined {
  const caretLine = lineStart(text, caret);
  const candidate = markerLine(text, caretLine);
  const tree = boxBlocks(text);
  if (blockLines(text, tree).has(caretLine)) return undefined;
  const held = continuedLine(text, caretLine, tree, true) ?? laterParagraph(text, caretLine, tree);
  if (held !== undefined) {
    const own = ownLineItem(text, held.item, tree);
    const { words } = held;
    if (own === undefined || words.type !== "paragraph") return undefined;
    const offset = Math.max(caret, sourceLine(text, caretLine).contentStart);
    return {
      ...own,
      nodes: words.children,
      offset,
      paragraph: words,
      tree,
    };
  }
  if (candidate === undefined || caret > candidate.end) return undefined;
  const located = caretLineItem(text, caretLine, caret, tree);
  if (located === undefined) return undefined;
  const opening = openingWords(text, located.found.item, located.head);
  if (opening !== undefined) {
    const opened = newlineItem(text, opening);
    return opened === undefined || caret >= candidate.end
      ? opened
      : { ...opened, opensWords: true };
  }
  const offset = itemPlace(text, located.head, caret);
  const paragraph = located.found.item.children[0];
  return { ...located, offset, paragraph, start: caretLine, tree };
}

/** The tail every branch of the split shares, for the branch's `form`: the item's later lines move
 *  by the difference between the new and old content columns (`shiftLaterLines`), so a wider
 *  number moves them right and narrower marker padding moves them left, where the new marker line
 *  with no words leaves the lines the item reads lazily right after its marker line at the new
 *  item's content column; a kept box's later lines, the first line of the item's words among them,
 *  move with its marker. Where the marker line the split empties takes the other bullet
 *  (`emptiedLine`), each later item of the list takes it too, so it stays in the list. Then the
 *  escape pass (`escapeLineOpenings`). Undefined where a later item's marker has no place. */
function finishSplit(
  text: string,
  context: SplitContext,
  form: SplitForm
): NewlinePlan | undefined {
  const { end, found, head, keptBox, leftLine, lineEnd, oldWidth } = context;
  const { edits } = form;
  const shift = form.writtenWidth - oldWidth;
  const blankLine = context.atEnd && form.shiftAfter === undefined;
  const after = form.shiftAfter ?? (keptBox ? head.end : lineEnd);
  shiftLaterLines(text, head, end, found.item, shift, found.quotes, edits, blankLine, after);
  const caret = form.wordsCaret === undefined ? form.lineCaret : placeAfter(edits)(form.wordsCaret);
  const { bullet } = leftLine;
  if (bullet !== undefined) {
    const items = found.list.children;
    for (let index = items.indexOf(found.item) + 1; index < items.length; index++) {
      const later = marker(text, items[index], found.quotes);
      if (later === undefined) return undefined;
      edits.push({ end: later.tokenEnd, start: later.at, text: bullet });
    }
  }
  const lineCaret = escapeLineOpenings(text, context, form, edits, caret);
  return { caret: lineCaret + leftLine.shift, edits, intent: form.intent };
}

/** The split's branch for `context` (`SplitOutcome`). */
function splitBranch(text: string, context: SplitContext): SplitOutcome {
  if (context.keptBox || context.aboveWords) return splitAboveWords(text, context);
  if (context.atEnd) return splitAtEnd(text, context);
  if (context.place <= context.boxEnd) return splitAtMarkers(text, context);
  if (context.laterStart) return splitLaterParagraph(text, context);
  return splitInWords(text, context);
}

/** The plan of the newline key right after a task's box as the Proof editor's own keys make one
 *  (`taskBoxAt`) with words right after it, as in `[x]Zed`, as plain text, for the item `located`
 *  whose marker `head` reads: the paragraph opens with a text node that starts with it, while a box
 *  that opens a link, as in `[x](a)`, is the link's words. GFM reads it as words, and right after it
 *  the editor's Enter makes the item the task the box asks for, with the words after the box as its
 *  own, rather than split it (`taskFromBox` in the Proof editor), so the key puts in the space
 *  after which GFM reads a task's words, and the caret goes after it, where the editor's caret
 *  stands. Undefined for any other place and any other box, which asks for none there, so the key
 *  splits the words, as anywhere else. */
function taskBoxPlan(text: string, located: NewlineItem): NewlinePlan | undefined {
  const { head, nodes, offset } = located;
  const words = head.wordsStart;
  const boxEnd = words + TASK_BOX_WIDTH;
  const firstNode = nodes[0];
  const firstStart = firstNode?.position?.start.offset;
  const asksTask =
    firstNode?.type === "text" &&
    firstStart !== undefined &&
    firstStart === words &&
    taskBoxAt(text, words, "editor") &&
    boxEnd < head.end &&
    /[^ \t]/.test(text[boxEnd]);
  if (!asksTask || offset !== boxEnd) return undefined;
  return {
    caret: boxEnd + 1,
    edits: [{ end: boxEnd, start: boxEnd, text: " " }],
    intent: { kind: "box", words },
  };
}

/** What the newline key does with the caret on a list item's line, its own or a later line of one
 *  of its paragraphs, lazy or indented (`newlineItem`), as the Proof editor's Enter does at the
 *  same place, where the editor has no place before the item's words (`itemPlace`), nor in a later
 *  line's quotes and indent, and none in the blanks after them, and where a caret inside a
 *  construct the list keys keep whole stands at its nearer edge, before it where both are as near
 *  (`unitEdge`). The item is the one whose words the caret
 *  stands in, an inner item where markers share its marker line (`caretLineItem`). It splits the
 *  item: the next item of its list, with the item's indent and kind of marker, takes what follows
 *  the caret and every later line the item held (`splitContext` and its branches). An empty item,
 *  one that holds nothing beyond its marker line, is `emptyItemPlan`'s. Any other empty item that
 *  holds blocks splits, with a new empty item before it, as the editor's Enter splits it: also
 *  where it is the last of its sublist, and where a line of markers alone right under an item's
 *  words, which the box reads as a chain of empty items where micromark reads words, supplies it,
 *  since the editor holds such an item where its own Tab wrote that line, and the text cannot show
 *  which line Tab wrote. The plan names its intent (`NewlineIntent`), and the one contract judges
 *  it and its other forms (`checkedNewline`). A list item line is a line of the item's own
 *  paragraph only: undefined on a line of a heading, a quote, a table or code inside the item, its
 *  marker line included where that block starts there, as `- # Title`, `- > a b`, `- ```js` or
 *  `- | a | b |` (`blockLines`): there the newline is the browser's own, as outside a list.
 *  Undefined too after item 999999999, the largest number CommonMark reads. */
function newlinePlan(text: string, caret: number): NewlinePlan | "unchanged" | undefined {
  const located = newlineItem(text, caret);
  if (located === undefined) return undefined;
  const { found, head, start } = located;
  const end = blockEnd(text, found.item);
  if (end === undefined) return undefined;
  if (head.empty && end <= head.end) return emptyItemPlan(text, start, found, head);
  const box = taskBoxPlan(text, located);
  if (box !== undefined) return box;
  const context = splitContext(text, located, end);
  if (context === undefined) return undefined;
  const outcome = splitBranch(text, context);
  if (outcome === undefined) return undefined;
  if (outcome.kind === "replan") return newlinePlan(text, outcome.at);
  if (outcome.kind === "join") {
    const plan = newlinePlan(editedText(text, [outcome.join]), outcome.at);
    if (plan === undefined || plan === "unchanged") return plan;
    const { intent } = plan;
    const edits = composeEdits(text, outcome.join, plan.edits);
    if (intent.kind !== "split") return { ...plan, edits };
    // A cut inside the backslash the join writes stands where the join starts.
    const cut = placeBefore([outcome.join], intent.cut) ?? outcome.join.start;
    return { ...plan, edits, intent: { ...intent, cut } };
  }
  const plan = finishSplit(text, context, outcome.form);
  if (plan === undefined || outcome.ownLine === undefined) return plan;
  const own = finishSplit(text, context, outcome.ownLine);
  if (own === undefined) throw new Error("The own-line form of a join has no plan");
  return { ...plan, ownLine: { caret: own.caret, edits: own.edits } };
}

/** The newline key's edit: the plain form the plan writes, or another of its forms, where the one
 *  contract passes one (`checkedNewline`); an edit that changes nothing where the key means to
 *  change nothing (`newlinePlan`) or where no form passes and the contract names why the key
 *  changes nothing; undefined where the newline is the browser's own. Throws, naming the case,
 *  where no form passes otherwise. */
export function listNewlineEdit(text: string, caret: number): NewlineEdit | undefined {
  const plan = newlinePlan(text, caret);
  if (plan === undefined) return undefined;
  if (plan === "unchanged") return { caret, end: caret, start: caret, text: "" };
  return checkedNewline(text, plan, caret);
}
