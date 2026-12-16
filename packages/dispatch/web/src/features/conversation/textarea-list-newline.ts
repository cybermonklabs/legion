import { boxBlocks, sourceLine } from "./textarea-list-box-reading";
import { composeEdits, editedText, type NewlineEdit, placeAfter } from "./textarea-list-edits";
import { type ListMarker, marker, markerLine, taskBoxAt } from "./textarea-list-marker";
import { shiftLaterLines } from "./textarea-list-move";
import { emptyItemPlan } from "./textarea-list-newline-empty";
import { escapeLineOpenings } from "./textarea-list-newline-escapes";
import { splitInWords } from "./textarea-list-newline-in-words";
import { checkedNewline, type NewlinePlan } from "./textarea-list-newline-intent";
import {
  type SplitContext,
  type SplitForm,
  type SplitOutcome,
  splitAboveWords,
  splitAtEnd,
  splitAtMarkers,
  splitContext,
  splitLaterParagraph,
} from "./textarea-list-newline-split";
import {
  blockLines,
  caretLineItem,
  continuedLine,
  itemPlace,
  laterParagraph,
  openingWords,
  ownLineItem,
} from "./textarea-list-place";
import { type Block, type Inline, lineStart } from "./textarea-list-reading";
import { blockEnd, type Located } from "./textarea-list-tree";

/**
 * The newline key on a list item's line: the plan of its edit, which names what the key means
 * (`NewlineIntent`) before the one contract judges it (`checkedNewline`). The empty item is
 * `textarea-list-newline-empty.ts`'s, the split's branches are `textarea-list-newline-split.ts`'s
 * and `textarea-list-newline-in-words.ts`'s, and every escape at a line's start is
 * `textarea-list-newline-escapes.ts`'s. Making the edit in the box is `textarea-list-keys.ts`'s.
 */

/** The item the newline key acts on with the caret at `caret` (`newlineItem`): that item, as
 *  `Located`, with its marker `head`, what goes before a new marker of its list (`lead`), where
 *  its marker line starts (`start`), the block of its words that holds the caret's line
 *  (`paragraph`) and that block's words (`nodes`), where the caret stands in them (`offset`),
 *  whether it stood on a marker line that holds none of those words, before that line's end,
 *  where it stands at their very start, before a hard break they open with (`opensWords`), and
 *  the box's reading of the text (`tree`). */
export interface NewlineItem {
  readonly found: Located;
  readonly head: ListMarker;
  readonly lead: string;
  readonly start: number;
  readonly paragraph: Block | undefined;
  readonly nodes: readonly Inline[];
  readonly offset: number;
  readonly opensWords?: boolean;
  readonly tree: readonly Block[];
}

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
  const blankLine = context.atEnd && form.joinedEnd === undefined && form.placedLine === undefined;
  const after = form.placedLine ?? form.joinedEnd ?? (keptBox ? head.end : lineEnd);
  shiftLaterLines(text, head, end, found.item, shift, found.quotes, edits, blankLine, after);
  const caret = form.wordsCaret === undefined ? form.lineCaret : placeAfter(edits)(form.wordsCaret);
  const { bullet } = leftLine;
  if (bullet !== undefined) {
    const items = found.list.children;
    for (let index = items.indexOf(found.item) + 1; index < items.length; index++) {
      const later = marker(text, items[index], found.quotes);
      if (later === undefined) return undefined;
      edits.push({ end: later.at + later.token.length, start: later.at, text: bullet });
    }
  }
  const lineCaret = escapeLineOpenings(text, context, form, edits, caret);
  return { caret: lineCaret + leftLine.shift, edits, intent: form.intent };
}

/** The split's branch for `context` (`SplitOutcome`). */
function splitBranch(text: string, context: SplitContext): SplitOutcome {
  if (context.keptBox || context.aboveWords) {
    return { form: splitAboveWords(text, context), kind: "form" };
  }
  if (context.atEnd) return splitAtEnd(text, context);
  if (context.place <= context.boxEnd) {
    return { form: splitAtMarkers(text, context), kind: "form" };
  }
  if (context.laterStart) return { form: splitLaterParagraph(text, context), kind: "form" };
  const inWords = splitInWords(text, context);
  return inWords === undefined || "kind" in inWords ? inWords : { form: inWords, kind: "form" };
}

/** What the newline key does with the caret on a list item's line, its own or a later line of one
 *  of its paragraphs, lazy or indented (`newlineItem`), as the Proof editor's Enter does at the
 *  same place, where the editor has no place before the item's words (`itemPlace`), nor in a later
 *  line's quotes and indent, and none in the blanks after them, and where a caret inside a
 *  construct the list keys keep whole stands at its nearer edge, or, but in a code span, before it
 *  where it goes on past the caret's line (`unitEdge`). The item is the one whose words the caret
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
 *  Undefined too after item 999999999, the largest number CommonMark reads, and where the split of
 *  a mark, with more than spaces and tabs after the caret on its line, would leave the mark
 *  nothing but blanks on one side. */
function newlinePlan(text: string, caret: number): NewlinePlan | "unchanged" | undefined {
  const located = newlineItem(text, caret);
  if (located === undefined) return undefined;
  const { found, head, nodes, offset, start } = located;
  const end = blockEnd(text, found.item);
  if (end === undefined) return undefined;
  if (head.empty && end <= head.end) return emptyItemPlan(text, start, found, head);
  const words = head.wordsStart;
  // A task's box as the Proof editor's own keys make one (`taskBoxAt`), with words right after it,
  // as in `[x]Zed`, as plain text: the paragraph opens with a text node that starts with it, while
  // a box that opens a link, as in `[x](a)`, is the link's words. GFM reads it as words, and right
  // after it the editor's Enter makes the item the task the box asks for, with the words after the
  // box as its own, rather than split it (`taskFromBox` in the Proof editor), so the key puts in
  // the space after which GFM reads a task's words, and the caret goes after it, where the
  // editor's caret stands. Any other box asks for none there, so the key splits the words, as
  // anywhere else.
  const firstNode = nodes[0];
  const firstStart = firstNode?.position?.start.offset;
  const asksTask =
    firstNode?.type === "text" &&
    firstStart !== undefined &&
    firstStart === words &&
    taskBoxAt(text, words, "editor") &&
    words + 3 < head.end &&
    /[^ \t]/.test(text[words + 3]);
  if (asksTask && offset === words + 3) {
    return {
      caret: words + 4,
      edits: [{ end: words + 3, start: words + 3, text: " " }],
      intent: { kind: "box", words },
    };
  }
  const context = splitContext(text, located, end);
  if (context === undefined) return undefined;
  const outcome = splitBranch(text, context);
  if (outcome === undefined) return undefined;
  if (outcome.kind === "replan") return newlinePlan(text, outcome.at);
  if (outcome.kind === "join") {
    const plan = newlinePlan(editedText(text, [outcome.join]), outcome.at);
    if (plan === undefined || plan === "unchanged") return plan;
    return { ...plan, edits: composeEdits(text, outcome.join, plan.edits) };
  }
  if (outcome.kind === "plan") return outcome.plan;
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
