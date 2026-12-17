import {
  composeEdits,
  editedText,
  type NewlineEdit,
  placeAfter,
  placeBefore,
} from "./textarea-list-edits";
import { boxAsksTask, boxWordsStart, marker, TASK_BOX_WIDTH } from "./textarea-list-marker";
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
  type SplitContext,
  type SplitForm,
  type SplitOutcome,
  splitContext,
} from "./textarea-list-newline-split-context";
import { type NewlineItem, newlineItem, wordsSplitPlace } from "./textarea-list-place";
import { blockEnd } from "./textarea-list-tree";

/**
 * The newline key on a list item's line: the plan of its edit, which names what the key means
 * (`NewlineIntent`) before the one contract judges it (`checkedNewline`).
 */

/** The tail every branch of the split shares, for the branch's `form`: the item's later lines move
 *  by the difference between the new and old content columns (`shiftLaterLines`), so a wider
 *  number moves them right and narrower marker padding moves them left, where the new marker line
 *  with no words leaves the lines the item reads lazily right after its marker line at the new
 *  item's content column, and a new marker that stands right of the item's own lead
 *  (`markerLead`) moves them right as far; a kept box's later lines, the first line of the item's
 *  words among them, move with its marker. Where the marker line the split empties takes the
 *  other bullet (`emptiedLine`), each later item of the list takes it too, so it stays in the
 *  list. Then the escape pass (`escapeLineOpenings`). Undefined where a later item's marker has
 *  no place. */
function finishSplit(
  text: string,
  context: SplitContext,
  form: SplitForm
): NewlinePlan | undefined {
  const { end, found, head, keptBox, lead, leftLine, lineEnd, markerLead, oldWidth } = context;
  const { edits } = form;
  const shift = form.writtenWidth + markerLead.length - lead.length - oldWidth;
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

/** The plan of the newline key right after a box that asks for a task (`boxAsksTask`), as in
 *  `[x]Zed`, for the item `located`: the editor's Enter there makes the item that task, with the
 *  words after the box as its own, rather than split it (`taskFromBox` in the Proof editor), so
 *  the key puts in the space after which GFM reads a task's words, and the caret goes after it,
 *  where the editor's caret stands, past the opening delimiters of the marks the words open with
 *  (`boxWordsStart`). The key acts there too where the place rule puts the caret there
 *  (`wordsSplitPlace`), as in a mark's opening delimiters right after the box or at the start of
 *  its words, which the editor holds as one place with the box's end. Undefined for any other
 *  place and any other box, where the key splits the words, as anywhere else. */
function taskBoxPlan(text: string, located: NewlineItem): NewlinePlan | undefined {
  const { found, head, nodes, offset } = located;
  const words = head.wordsStart;
  const boxEnd = words + TASK_BOX_WIDTH;
  if (!boxAsksTask(text, head, nodes)) return undefined;
  if (wordsSplitPlace(text, found.item, head, nodes, offset).place !== boxEnd) return undefined;
  return {
    caret: boxWordsStart(text, nodes, boxEnd) + 1,
    edits: [{ end: boxEnd, start: boxEnd, text: " " }],
    intent: { kind: "box", words },
  };
}

/** The plan of `outcome`, a join (`SplitOutcome`): the plan of the text its edit writes, made at
 *  its `at`, as a plan of `text`, composed with `join` (`composeEdits`); for a `scaffold`, whose
 *  escape only kept that plan reading words, each of the plan's edits, and its caret, back past
 *  the scaffold, which the plan then leaves out, where none of them writes inside the scaffold's
 *  text: one that does takes it in, as `composeEdits` joins them. A cut inside the edit's text
 *  stands where the edit starts. */
function joinedPlan(
  text: string,
  outcome: Extract<SplitOutcome, { kind: "join" | "scaffold" }>
): NewlinePlan | "unchanged" | undefined {
  const edit = outcome.kind === "join" ? outcome.join : outcome.scaffold;
  const plan = newlinePlan(editedText(text, [edit]), outcome.at);
  if (plan === undefined || plan === "unchanged") return plan;
  const written = edit.start + edit.text.length;
  const back = edit.end - written;
  const apart =
    outcome.kind === "scaffold" &&
    plan.edits.every((each) => each.end <= edit.start || each.start >= written);
  const edits = apart
    ? plan.edits.map((each) =>
        each.start >= written ? { ...each, end: each.end + back, start: each.start + back } : each
      )
    : composeEdits(text, edit, plan.edits);
  const caret = apart ? plan.caret + back : plan.caret;
  const { intent } = plan;
  if (intent.kind !== "split") return { ...plan, caret, edits };
  const cut = placeBefore([edit], intent.cut) ?? edit.start;
  return { ...plan, caret, edits, intent: { ...intent, cut } };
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
  if (outcome.kind === "join" || outcome.kind === "scaffold") return joinedPlan(text, outcome);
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
