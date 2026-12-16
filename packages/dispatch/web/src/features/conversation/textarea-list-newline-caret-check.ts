import { sourceLine } from "./textarea-list-box-reading";
import { afterOpeners, codeBetween, splitMarks, trailingBreakAt } from "./textarea-list-inline";
import {
  innerLead,
  type ListMarker,
  markerAt,
  markerToken,
  TASK_BOX_WIDTH,
  uncheckedBox,
} from "./textarea-list-marker";
import type { Failure, Named, Readings, SplitIntent } from "./textarea-list-newline-contract";
import { itemPlace, markerLineBox, openingWords, wordsSplitPlace } from "./textarea-list-place";
import type { ReadBlock } from "./textarea-list-readback";
import { type Block, type Inline, type Item, lineEndAt, lineStart } from "./textarea-list-reading";
import { itemAt } from "./textarea-list-tree";

/** Where the newline key's contract (`checkedNewline`) puts the caret: the caret a form leaves,
 *  which check 1 compares with the place the intent names (`caretPlaced`), and the caret before the
 *  key, from which a split's intent takes its cut and its new marker's lead (`splitFault`). */

/** What the caret's check reads of a form that check 1 matched to the intent (`boxReadsIntent`):
 *  the text before the key and the form (`written`), the box's reading of each (`before`,
 *  `after`), the node of the box's reading that each block of those that holds no other stands for
 *  (`leafOf`), where each offset of `text` stands in `written` (`place`), the caret the form leaves,
 *  the blocks the intent names (`names`), and the images in the form of the item a split names
 *  (`kept`) and of the item it adds (`added`). */
export interface CaretForm {
  readonly text: string;
  readonly written: string;
  readonly before: readonly ReadBlock[];
  readonly after: readonly ReadBlock[];
  readonly leafOf: (block: ReadBlock) => Block | undefined;
  readonly place: (offset: number) => number;
  readonly caret: number;
  readonly names: Named;
  readonly kept: ReadBlock | undefined;
  readonly added: ReadBlock | undefined;
}

/** Where a word typed at the start of `item`, an item of the form, begins: at its first block
 *  where that block is an item on its marker line, as the inner marker a joined new marker line
 *  takes; past the box of a paragraph that opens there and the one blank after that box, and past
 *  the opening delimiters of the marks its words open with (`afterOpeners`); at the end of its
 *  marker line where that line holds nothing past the marker. */
function itemOpening(check: CaretForm, item: ReadBlock): number {
  const { after, leafOf, written } = check;
  const first = after.find((each) => each.holder === item);
  const end = lineEndAt(written, item.at);
  if (first === undefined || first.at > end) return end;
  if (first.kind !== "paragraph") return first.at;
  const head = markerAt(written, item.at);
  const box =
    head === undefined || head.wordsStart !== first.at
      ? undefined
      : markerLineBox(written, head, false);
  const from = first.at + Math.min(box?.length ?? 0, TASK_BOX_WIDTH + 1);
  const node = leafOf(first);
  return node?.type === "paragraph" ? afterOpeners(written, node.children, from) : from;
}

/** Where a word typed at the start of the words of `fresh`, the item a split inside the words
 *  adds, begins, as the editor's caret stands there: before the blanks that followed the cut on its
 *  line, which the key keeps right after the new item's box, or after the padding of its marker
 *  that the split item's content column gives (`newMarkerOf`), and which a link keeps inside its
 *  brackets past its opening delimiters; past the new box and the opening delimiters of the marks
 *  the words open with (`afterOpeners`) where the key keeps no blank. The new box is the split
 *  item's box unchecked with the blanks between it and words on its line (`uncheckedBox`), but
 *  only the one blank that ends the box where the split stands in a later paragraph of the item,
 *  or with one space where it ends its line, as a box does that a hard break or the next line's
 *  words follow; only that box is skipped, so a link whose words look like a box, as
 *  `[ ](address)`, opens the words. Where spaces or tabs that the key drops followed the cut
 *  outside code, not the hard break of spaces it writes as a backslash that opens the new words
 *  (`trailingBreakAt`), and the padding is wider than one space, so that those blanks would have
 *  widened it past where a marker's padding ends, the key keeps none of them, and the caret stands
 *  after the padding's first space, the rest of the padding before the words. Undefined where the
 *  new item opens with no words. */
function newWordsCaret(check: CaretForm, fresh: ReadBlock, split: SplitIntent): number | undefined {
  const { after, before, leafOf, names, text, written } = check;
  const opening = after.find((each) => each.holder === fresh);
  const node = names.paragraph === undefined ? undefined : leafOf(names.paragraph);
  const own = opening === undefined ? undefined : leafOf(opening);
  if (opening === undefined || node?.type !== "paragraph" || own?.type !== "paragraph") {
    return undefined;
  }
  const box = before.find((each) => each.holder === names.item);
  let start = opening.at;
  if (split.box && box !== undefined) {
    const line = text.slice(box.at + TASK_BOX_WIDTH, lineEndAt(text, box.at));
    const blanks = /^[ \t]*/.exec(line)?.[0].length ?? 0;
    const boxBlanks = names.paragraph === box ? blanks : Math.min(blanks, 1);
    const width = TASK_BOX_WIDTH + (blanks < line.length ? boxBlanks : 0);
    start += uncheckedBox(text.slice(box.at, box.at + width)).length;
  }
  const words = afterOpeners(written, own.children, start);
  const { marks } = splitMarks(text, node.children, split.cut);
  if (marks.some((mark) => !mark.flanking && !mark.code)) return words;
  const head = markerAt(text, names.item.at);
  // A blank the key keeps stands on the new item's marker line, never its line break.
  const blank = (at: number) => /^[^\S\r\n]$/u.test(written[at] ?? "");
  let kept: number | undefined = split.box ? start : undefined;
  if (!split.box && head !== undefined) {
    const token = markerToken(written, fresh.at) ?? "";
    const padding = Math.max(1, head.width - token.length);
    kept = fresh.at + token.length + padding;
    const blanksAfter =
      /[ \t]/.test(text[split.cut] ?? "") &&
      !marks.some((mark) => mark.code) &&
      trailingBreakAt(text, node.children, split.cut) === undefined;
    if (blanksAfter && padding > 1 && !blank(kept)) return fresh.at + token.length + 1;
  }
  return kept !== undefined && blank(kept) ? kept : words;
}

/** Where the intent puts the caret in the form: past the space a box intent puts after the box; at
 *  the end of the line a removal empties or a lifted item's marker line; where a word typed at the
 *  start of the split item begins, for a split at the start (`itemOpening`), but for a task whose
 *  words open on the line after its kept box (`lead` negative), where the key leaves the caret in
 *  those words; there in the new item for a split whose new marker line holds no words; and at the
 *  start of the new item's words for any other split (`newWordsCaret`). Undefined where the intent
 *  names no place. */
function namedCaret(check: CaretForm): number | undefined {
  const { names, place, written } = check;
  const { intent } = names;
  if (intent.kind === "box") return place(intent.words + TASK_BOX_WIDTH);
  if (intent.kind !== "split") return lineEndAt(written, place(intent.item));
  const item = intent.start ? check.kept : check.added;
  if (item === undefined || intent.lead < 0) return undefined;
  if (intent.start || intent.bare) return itemOpening(check, item);
  return newWordsCaret(check, item, intent);
}

/** The caret the form leaves stands where the intent puts it (`namedCaret`): anywhere else the
 *  plan errs, and no refusal takes that (`misplaced`). */
export function caretPlaced(check: CaretForm): Failure | undefined {
  const named = namedCaret(check);
  if (named === undefined || named === check.caret) return undefined;
  return {
    check: 1,
    later: false,
    misplaced: true,
    reason: `a word typed at the caret does not begin where the intent puts it: the caret stands at ${check.caret}, the intent's place is ${named}`,
  };
}

/** Where the newline key splits the words `nodes` of the item `item`, whose marker `head` reads,
 *  for `caret`, the caret before the key, as it moves that caret: on the marker line, to where the
 *  words open on the next line (`openingWords`), or else past what stands before them
 *  (`itemPlace`); on a later line, past its quotes and indent (`contentStart`); then as the plan
 *  splits there (`wordsSplitPlace`). */
function caretPlace(
  text: string,
  item: Item,
  head: ListMarker,
  nodes: readonly Inline[],
  caret: number
): number {
  const line = lineStart(text, caret);
  const offset =
    line !== lineStart(text, head.at)
      ? Math.max(caret, sourceLine(text, line).contentStart)
      : (openingWords(text, item, head) ?? itemPlace(text, head, caret));
  return wordsSplitPlace(text, item, head, nodes, offset).place;
}

/** The places where the newline key may cut the words `nodes` of the item `item`, whose marker
 *  `head` reads, for `caret`, the caret before the key: where it moves that caret (`caretPlace`),
 *  and where it splits at an edge of what that place stands in: the start of a hard break of
 *  spaces it stands before or among (`trailingBreakAt`), with which the new item's words open; the
 *  end of the link it stands in where nothing but blanks of the link's words follows it, after
 *  which the new item starts; and the places for a caret at the start of the mark it stands in
 *  where nothing but blanks of the mark's words stands before it, where the editor's caret stands. */
function caretCuts(
  text: string,
  item: Item,
  head: ListMarker,
  nodes: readonly Inline[],
  caret: number
): Set<number> {
  const place = caretPlace(text, item, head, nodes, caret);
  const cuts = new Set([place]);
  const spaces = trailingBreakAt(text, nodes, place);
  if (spaces !== undefined) cuts.add(spaces.start);
  const inner = splitMarks(text, nodes, place).marks.at(-1);
  if (inner === undefined) return cuts;
  const blank = (from: number, to: number) => /^\s*$/u.test(codeBetween(text, from, to));
  if (!inner.flanking && !inner.code && blank(place, inner.wordsEnd)) cuts.add(inner.end);
  if (blank(inner.wordsStart, place)) {
    for (const cut of caretCuts(text, item, head, nodes, inner.start)) cuts.add(cut);
  }
  return cuts;
}

/** Why the intent of a split errs, the plan's own error that no refusal takes, or undefined: the
 *  marker the key writes stands `lead` characters into its line, which for a split inside or at
 *  the end of the words is what goes before a new marker of the item's list (`innerLead`) and for
 *  a split at the start that, or what stands before the item's own marker on its line; and the
 *  words are cut where the caret before the key, `caret`, splits them (`caretCuts`). `before`
 *  reads `text`, the text before the key. */
export function splitFault(
  text: string,
  before: Readings,
  names: Named,
  caret: number
): string | undefined {
  const { intent, item, paragraph } = names;
  if (intent.kind !== "split") return undefined;
  const node = itemAt(before.tree, item.at);
  const head = markerAt(text, item.at);
  if (node === undefined || head === undefined) return "the split item has no marker";
  const start = lineStart(text, head.at);
  const leads = [innerLead(text, start, head).length, ...(intent.start ? [head.at - start] : [])];
  if (intent.lead >= 0 && !leads.includes(intent.lead)) {
    return `the new marker's lead ${intent.lead} is none of ${leads.join(", ")}`;
  }
  const words = paragraph === undefined ? undefined : before.leaves.get(paragraph);
  const nodes = words?.type === "paragraph" ? words.children : [];
  const cuts = caretCuts(text, node, head, nodes, caret);
  if (cuts.has(intent.cut)) return undefined;
  return `the intent's cut ${intent.cut} is none of the caret's cuts ${[...cuts].join(", ")}`;
}
