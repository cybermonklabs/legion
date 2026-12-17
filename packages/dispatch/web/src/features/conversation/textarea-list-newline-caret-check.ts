import { sourceLine } from "./textarea-list-box-reading";
import {
  afterOpeners,
  codeBetween,
  type Mark,
  splitMarks,
  trailingBreakAt,
} from "./textarea-list-inline";
import {
  boxAsksTask,
  boxWordsStart,
  labelBeforeMarker,
  markerAt,
  markerToken,
  newMarkerPadding,
  TASK_BOX_WIDTH,
  uncheckedBox,
} from "./textarea-list-marker";
import type { Failure, FormReading, Named, SplitIntent } from "./textarea-list-newline-contract";
import {
  markerLineBox,
  type NewlineItem,
  newlineItem,
  wordsSplitPlace,
} from "./textarea-list-place";
import { firstIn, type ReadBlock, taskState } from "./textarea-list-readback";
import { lineEndAt, lineStart } from "./textarea-list-reading";

/** Where the newline key's contract (`checkedNewline`) puts the caret: the caret a form leaves,
 *  which check 1 compares with the place the intent names (`caretPlaced`), and the caret before the
 *  key, from which the intent takes its item and a split its cut and its new marker's lead
 *  (`intentFault`). */

/** What the caret's check reads of a form that check 1 matched to the intent (`boxReadsIntent`):
 *  the form (`FormReading`) and the images in it of the item a split names (`kept`) and of the item
 *  it adds (`added`). */
interface CaretForm extends FormReading {
  readonly kept: ReadBlock | undefined;
  readonly added: ReadBlock | undefined;
}

/** Where a word typed at the start of `item`, an item of the form, begins: at its first block
 *  where that block is an item on its marker line, as the inner marker a joined new marker line
 *  takes; past the box of a paragraph that opens there and the one blank after that box, and past
 *  the opening delimiters of the marks its words open with (`afterOpeners`); at the end of its
 *  marker line where that line holds nothing past the marker. The box is the one GFM reads there,
 *  or the split item's own `[\t]` box, whose bytes the key keeps where its move makes GFM read it
 *  as words, which no form keeps a task (`keptTabBox`). */
function itemOpening(check: CaretForm, item: ReadBlock): number {
  const { after, before, leafOf, names, text, written } = check;
  const first = firstIn(after, item);
  const end = lineEndAt(written, item.at);
  if (first === undefined || first.at > end) return end;
  if (first.kind !== "paragraph") return first.at;
  const head = markerAt(written, item.at);
  const keptTab =
    written.startsWith("[\t]", first.at) &&
    taskState(text, firstIn(before, names.item)) !== undefined;
  const box =
    head === undefined || head.wordsStart !== first.at
      ? undefined
      : (markerLineBox(written, head, false) ??
        (keptTab ? written.slice(first.at, first.at + TASK_BOX_WIDTH + 1) : undefined));
  const from = first.at + Math.min(box?.length ?? 0, TASK_BOX_WIDTH + 1);
  const node = leafOf(first);
  return node?.type === "paragraph" ? afterOpeners(written, node.children, from) : from;
}

/** Where a word typed at the start of the words of `item`, a task of the form whose words open on
 *  the line after its kept box, begins: past the quotes and indent of that line and the opening
 *  delimiters of the marks the words open with (`afterOpeners`), where the key leaves the caret.
 *  The end of the box's line where the words do not go on past it. */
function keptBoxCaret(check: CaretForm, item: ReadBlock): number {
  const { after, leafOf, written } = check;
  const first = firstIn(after, item);
  const lineEnd = lineEndAt(written, first?.at ?? item.at);
  const node = first === undefined ? undefined : leafOf(first);
  if (first === undefined || node?.type !== "paragraph" || first.end <= lineEnd) return lineEnd;
  const line = lineEnd + 1;
  return afterOpeners(
    written,
    node.children,
    Math.max(line, sourceLine(written, line).contentStart)
  );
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
  const opening = firstIn(after, fresh);
  const node = names.paragraph === undefined ? undefined : leafOf(names.paragraph);
  const own = opening === undefined ? undefined : leafOf(opening);
  if (opening === undefined || node?.type !== "paragraph" || own?.type !== "paragraph") {
    return undefined;
  }
  const box = firstIn(before, names.item);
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
  if (marks.some((mark) => mark.kind === "link")) return words;
  const head = markerAt(text, names.item.at);
  // A blank the key keeps stands on the new item's marker line, never its line break.
  const blank = (at: number) => /^[^\S\r\n]$/u.test(written[at] ?? "");
  let kept: number | undefined = split.box ? start : undefined;
  if (!split.box && head !== undefined) {
    const token = markerToken(written, fresh.at) ?? "";
    const padding = newMarkerPadding(head, token, true);
    kept = fresh.at + token.length + padding;
    const blanksAfter =
      /[ \t]/.test(text[split.cut] ?? "") &&
      !marks.some((mark) => mark.kind === "code") &&
      trailingBreakAt(text, node.children, split.cut) === undefined;
    if (blanksAfter && padding > 1 && !blank(kept)) return fresh.at + token.length + 1;
  }
  return kept !== undefined && blank(kept) ? kept : words;
}

/** Where the intent puts the caret in the form: past the space a box intent puts after the box,
 *  and past the opening delimiters of the marks the words after it open with (`boxWordsStart`); at
 *  the end of the line a removal empties or a lifted item's marker line; where a word typed at the
 *  start of the split item begins, for a split at the start (`itemOpening`), but for a task whose
 *  words open on the line after its kept box (`lead` negative), in those words (`keptBoxCaret`);
 *  there in the new item for a split whose new marker line holds no words; and at the start of the
 *  new item's words for any other split (`newWordsCaret`). Undefined where the intent names no
 *  place. */
function namedCaret(check: CaretForm): number | undefined {
  const { leafOf, names, place, text, written } = check;
  const { intent } = names;
  if (intent.kind === "box") {
    const boxEnd = intent.words + TASK_BOX_WIDTH;
    const node = names.paragraph === undefined ? undefined : leafOf(names.paragraph);
    return place(node?.type === "paragraph" ? boxWordsStart(text, node.children, boxEnd) : boxEnd);
  }
  if (intent.kind !== "split") return lineEndAt(written, place(intent.item));
  const item = intent.start ? check.kept : check.added;
  if (item === undefined) return undefined;
  if (intent.lead < 0) return keptBoxCaret(check, item);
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

/** The item the newline key acts on from the start of `inner`, the mark that `place`, the place of
 *  a caret before the key, stands in, where the mark's words hold nothing but blanks before that
 *  place, and no hard break of spaces, after which the editor's caret stands, also at the end of
 *  the break's line: the editor's caret stands before the mark there (`newlineItem`). Undefined
 *  elsewhere. */
function markStart(text: string, place: number, inner: Mark): NewlineItem | undefined {
  const before = text.slice(inner.wordsStart, place);
  const lineEnded = place === lineEndAt(text, place) ? `${before}\n` : before;
  if (/ {2,}\r?\n/.test(lineEnded)) return undefined;
  return /^\s*$/u.test(codeBetween(text, inner.wordsStart, place))
    ? newlineItem(text, inner.start)
    : undefined;
}

/** The places where the newline key may cut the words of the item `located` reads for a caret
 *  before the key (`newlineItem`): where it splits them (`wordsSplitPlace`), and where it splits at
 *  an edge of what that place stands in: the start of a hard break of spaces it stands before or
 *  among (`trailingBreakAt`), with which the new item's words open; the end of the link it stands
 *  in where nothing but blanks of the link's words follows it, after which the new item starts,
 *  but before or among such a break only where nothing but blanks follows the link in its
 *  paragraph, as words after it open with the break; and the places for a caret at the start of
 *  the mark it stands in (`markStart`). */
function caretCuts(text: string, located: NewlineItem): Set<number> {
  const { found, head, nodes, offset } = located;
  const { place } = wordsSplitPlace(text, found.item, head, nodes, offset);
  const cuts = new Set([place]);
  const spaces = trailingBreakAt(text, nodes, place);
  if (spaces !== undefined) cuts.add(spaces.start);
  const inner = splitMarks(text, nodes, place).marks.at(-1);
  if (inner === undefined) return cuts;
  const wordsEnd = nodes.at(-1)?.position?.end.offset ?? inner.end;
  const linkEnds =
    inner.kind === "link" &&
    /^\s*$/u.test(codeBetween(text, place, inner.wordsEnd)) &&
    (spaces === undefined || /^\s*$/u.test(text.slice(inner.end, wordsEnd)));
  if (linkEnds) cuts.add(inner.end);
  const outer = markStart(text, place, inner);
  if (outer !== undefined) for (const cut of caretCuts(text, outer)) cuts.add(cut);
  return cuts;
}

/** Whether the newline key acts right after a task's box that ends at `boxEnd` for the caret
 *  `located` reads (`newlineItem`): where it stands there, or where the place rule puts it there
 *  (`wordsSplitPlace`), as in a mark's opening delimiters right after the box or at the start of
 *  its words, which the editor holds as one place with the box's end; or, from the mark's start
 *  where the editor's caret stands before it (`markStart`), where it stands in a mark at the end of
 *  its line's words with nothing but blanks of the mark's words before it. At the start of a later
 *  line's words, or in that line's indent, the editor's caret stands after the line break, which
 *  it holds as a space of the words, and so not right after the box. */
function afterBox(text: string, located: NewlineItem, boxEnd: number): boolean {
  const { found, head, nodes, offset } = located;
  if (offset === boxEnd) return true;
  const { place } = wordsSplitPlace(text, found.item, head, nodes, offset);
  if (place === boxEnd) return true;
  const inner = splitMarks(text, nodes, place).marks.at(-1);
  if (inner === undefined || !/^[ \t]*$/.test(text.slice(place, lineEndAt(text, place)))) {
    return false;
  }
  const outer = markStart(text, place, inner);
  return outer !== undefined && afterBox(text, outer, boxEnd);
}

/** Why the intent errs, the plan's own error that no refusal takes, or undefined: the item it
 *  names, of the blocks `names` holds of the box's reading of `text`, the text before the key, is
 *  the one the newline key acts on for the caret before the key, `caret` (`newlineItem`). A box
 *  intent stands only where the key acts right after the box for that caret (`afterBox`), and a
 *  split nowhere the key acts right after a box that asks for a task (`boxAsksTask`), where it
 *  makes that task. For a split, the marker the key writes stands `lead` characters into its
 *  line, which for a split inside the words is what goes before a new marker of the item's list
 *  (`lead`), for a split at the end of the words, whose new marker line holds none, what goes
 *  before such a marker (`newLead`), and for a split at the start `lead`, or what stands before the
 *  item's own marker on its line, where no footnote's label stands there; and the words are cut
 *  where that caret splits them (`caretCuts`). */
export function intentFault(text: string, names: Named, caret: number): string | undefined {
  const { intent, item } = names;
  const located = newlineItem(text, caret);
  const at = located?.found.item.position?.start.offset;
  if (located === undefined || at !== item.at) {
    return `the caret stands in the item at ${at ?? "none"}, not the intent's at ${item.at}`;
  }
  if (intent.kind === "box") {
    const boxEnd = intent.words + TASK_BOX_WIDTH;
    return afterBox(text, located, boxEnd)
      ? undefined
      : `the caret stands at ${caret}, not right after the intent's box at ${boxEnd}`;
  }
  if (intent.kind !== "split") return undefined;
  const { head, lead, newLead, nodes } = located;
  if (boxAsksTask(text, head, nodes) && afterBox(text, located, head.wordsStart + TASK_BOX_WIDTH)) {
    return `the key makes the task the box asks for at the caret ${caret}, not a split`;
  }
  const start = lineStart(text, head.at);
  const labeled = labelBeforeMarker(text, start, head);
  const own = intent.start && !labeled ? [head.at - start] : [];
  const leads = intent.bare ? [newLead.length] : [lead.length, ...own];
  if (intent.lead >= 0 && !leads.includes(intent.lead)) {
    return `the new marker's lead ${intent.lead} is none of ${leads.join(", ")}`;
  }
  const cuts = caretCuts(text, located);
  if (cuts.has(intent.cut)) return undefined;
  return `the intent's cut ${intent.cut} is none of the caret's cuts ${[...cuts].join(", ")}`;
}
