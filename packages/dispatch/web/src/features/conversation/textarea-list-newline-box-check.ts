import { sourceLine } from "./textarea-list-box-reading";
import { editedText, placeAfter, type SourceEdit } from "./textarea-list-edits";
import {
  afterOpeners,
  codeBetween,
  codePlace,
  codeSpanAt,
  completedBreakRun,
  splitMarks,
  textLength,
  trailingBreakAt,
  unitEdge,
} from "./textarea-list-inline";
import {
  innerLead,
  type ListMarker,
  lineColumn,
  markerAt,
  markerToken,
  numberedMarker,
  TASK_BOX_WIDTH,
  taskBoxState,
  uncheckedBox,
} from "./textarea-list-marker";
import type { Failure, Named, Readings, SplitIntent } from "./textarea-list-newline-contract";
import { boxBelowMarker, itemPlace, markerLineBox, openingWords } from "./textarea-list-place";
import {
  type BlockImages,
  blockImages,
  boxAlone,
  movedReading,
  placements,
  previousSibling,
  type ReadBlock,
  taskState,
} from "./textarea-list-readback";
import {
  type Block,
  type Inline,
  type Item,
  lineEndAt,
  lineStart,
  linesBetween,
} from "./textarea-list-reading";
import { itemAt } from "./textarea-list-tree";

/** Check 1 of the newline key's contract (`checkedNewline`): the box reads the intent, and no line
 *  outside the items it names changes but as the intent names. */

/** The words of a task's empty box, `[ ]`, as a reading holds words (`ReadBlock`): with no blank. */
const EMPTY_BOX = "[]";

/** What check 1's bytes read (`keepsOtherLines`): the text before the key and the plain form its
 *  edits (`edits`) write (`result`), where each offset of the first stands in the second
 *  (`place`), the blocks the intent affects (`affected`), the blocks it names (`names`) and
 *  `before`, the box's reading of the text before the key. */
interface ByteRule {
  readonly text: string;
  readonly edits: readonly SourceEdit[];
  readonly result: string;
  readonly place: (offset: number) => number;
  readonly affected: readonly ReadBlock[];
  readonly names: Named;
  readonly before: readonly ReadBlock[];
}

/** The lines of the text before the key that the intent writes (`keepsOtherLines`): the first line
 *  of each affected block, of the paragraph a split at the start moves whole among them, and every
 *  line of the paragraph a split cuts or a box intent spaces and of an item a lift moves. */
function writtenLines({ affected, names, text }: ByteRule): ReadonlySet<number> {
  const { intent, paragraph } = names;
  const written = new Set(affected.map((block) => lineStart(text, block.at)));
  if (paragraph !== undefined) written.add(lineStart(text, paragraph.at));
  const whole = [
    ...(paragraph === undefined || (intent.kind === "split" && intent.start) ? [] : [paragraph]),
    ...(intent.kind === "lift" ? names.moved.keys() : []),
  ];
  for (const block of whole) {
    for (const line of linesBetween(text, block.at, block.end)) written.add(line);
  }
  return written;
}

/** The column a block that starts at `at` in `text` starts at: that of the piece of its line that
 *  starts there with bytes of its own (`sourceLine`), which, where a tab's columns go partly to the
 *  line's indent and partly to the block's own, as an HTML block's, is short of where the tab ends;
 *  or else where `at` stands. */
function startColumn(text: string, at: number): number {
  const piece = sourceLine(text, lineStart(text, at)).pieces.find(
    (each) => each.start === at && each.bytes !== ""
  );
  return piece?.column ?? lineColumn(text, at);
}

/** How many backslashes `edits` put in right at `at`, which escape what stands there and move no
 *  column. */
function escapesAt(edits: readonly SourceEdit[], at: number): number {
  return edits.filter((edit) => edit.start === at && edit.end === at && edit.text === "\\").length;
}

/** How many columns the lines of `block`, an affected block, move: those of the split item as far
 *  as its first block, which the key writes on a new marker line where it splits at the start, but
 *  for the columns the split item's marker moves there, `lead` characters into that line: a
 *  footnote definition's first line takes the definition's indent in place of its label, which
 *  its later lines keep. A backslash the key puts in right at the block's start escapes it and
 *  moves no column. */
function moveOf({ before, edits, names, place, result, text }: ByteRule, block: ReadBlock): number {
  const { intent, item } = names;
  const split = intent.kind === "split" && block === item;
  const lead = split ? (before.find((each) => each.holder === item) ?? item) : block;
  const at = place(lead.at) - escapesAt(edits, lead.at);
  const marker =
    split && intent.start && intent.lead >= 0 && lead !== item
      ? lineColumn(result, lineStart(result, at) + intent.lead) - lineColumn(text, item.at)
      : 0;
  const start = startColumn(result, at) - startColumn(text, lead.at) - marker;
  // A tab after an empty item's marker can take up the columns a move adds, so the column the
  // block starts at shows the move where its line's content column does not.
  return start !== 0
    ? start
    : sourceLine(result, lineStart(result, at)).contentColumn -
        sourceLine(text, lineStart(text, lead.at)).contentColumn -
        marker;
}

/** Whether `edit` changes `line`, a line of an affected block that the intent does not write, only
 *  in its columns before its content: by a backslash, or where it moves the line's content, or the
 *  first of what stands after it on a line that holds none, as an empty item's marker, as far as
 *  the innermost affected block that holds the line moves (`moveOf`). An edit with only blanks
 *  after it on such a line moves no column. A `[\t]` box that opens the line's content takes a
 *  space for its tab where the move would change the tab's width (`tabBoxSpellings`), which check
 *  1's readings then judge. */
function inPrefix(rule: ByteRule, edit: SourceEdit, line: number): boolean {
  const { affected, edits, place, result, text } = rule;
  const content = sourceLine(text, line).contentStart;
  const backslash = edit.start === edit.end && edit.text === "\\";
  const token = backslash ? markerToken(text, content) : undefined;
  // The editor's writer escapes an ordered marker's `.` or `)` after its number, as `1\)`.
  const delimiter =
    token !== undefined && numberedMarker(token) && edit.start === content + token.length - 1;
  const tab =
    text.startsWith("[\t]", content) &&
    edit.start === content + 1 &&
    edit.end === content + 2 &&
    edit.text === " ";
  if (edit.start < line || (edit.end > content && !delimiter && !tab)) return false;
  const innermost = affected
    .filter((block) => lineStart(text, block.at) <= line && line <= lineStart(text, block.end))
    .reduce<ReadBlock | undefined>(
      (inner, block) => (inner === undefined || block.at > inner.at ? block : inner),
      undefined
    );
  if (innermost === undefined) return false;
  if (backslash || tab) return true;
  const move = moveOf(rule, innermost);
  const lineEnd = lineEndAt(text, line);
  const rest = /[^ \t]/.test(text.slice(content, lineEnd))
    ? content - edit.end
    : text.slice(edit.end, lineEnd).search(/[^ \t]/);
  if (move === 0 || rest === -1) return move !== 0;
  const after = edit.end + rest;
  return (
    lineColumn(result, place(after) - escapesAt(edits, after)) - lineColumn(text, after) === move
  );
}

/** Whether `edit` is one the intent names beside the lines it writes: the blank line a removal
 *  puts in after the emptied line (`blankLines`), or the bullet a split whose emptied marker line
 *  would read as a thematic break gives an item of its list in place of the marker's one byte. */
function namedEdit({ before, names, text }: ByteRule, edit: SourceEdit): boolean {
  const { intent, item } = names;
  if (intent.kind === "remove") {
    const blankAfter = text.indexOf("\n", item.at) + 1;
    return (
      edit.start === edit.end && edit.start === blankAfter && intent.blankLines.includes(edit.start)
    );
  }
  return (
    intent.kind === "split" &&
    intent.bullet !== undefined &&
    edit.end === edit.start + 1 &&
    edit.text === intent.bullet &&
    before.some(
      (block) => block.kind === "listItem" && block.list === item.list && block.at === edit.start
    )
  );
}

/** Check 1, its bytes: whether each of `edits`, the plain form's edits of `text`, writes only the
 *  lines the intent `names` holds writes (`writtenLines`) and the blank lines among the affected
 *  blocks (the item it names, the blocks a split moves into the new item and those a lift moves).
 *  Another line of an affected block changes only in its columns before its content (`inPrefix`):
 *  where the block moves to another column, as far as it moves, as a split moves the split item's
 *  later lines as far as its first block moves, and each block it moves into the new item as far
 *  as that block's first line; and by a backslash put in before the block syntax its content or
 *  its markers open with, as the editor's writer escapes a line that would read otherwise once the
 *  key moves the lines around it, which check 1's readings then judge. The intent's own blank line
 *  after a removal and bullets (`namedEdit`), with `before`, the box's reading of `text`, are
 *  allowed too. The blank lines of the forms after the plain form are blank by construction.
 *  Literal code and HTML inside the affected items keep their values by check 1's readings, which
 *  leave out the columns a list key writes. */
export function keepsOtherLines(
  text: string,
  edits: readonly SourceEdit[],
  names: Named,
  before: readonly ReadBlock[]
): Failure | undefined {
  const affected = [names.item, ...names.into, ...names.moved.keys()];
  const rule: ByteRule = {
    affected,
    before,
    edits,
    names,
    place: placeAfter(edits),
    result: editedText(text, edits),
    text,
  };
  const from = Math.min(...affected.map((block) => lineStart(text, block.at)));
  const to = Math.max(...affected.map((block) => lineEndAt(text, block.end)));
  const blank = (line: number) =>
    line >= from && line <= to && /^[ \t>]*$/.test(text.slice(line, lineEndAt(text, line)));
  const written = writtenLines(rule);
  const outside = edits.find(
    (edit) =>
      !namedEdit(rule, edit) &&
      linesBetween(text, edit.start, edit.end).some(
        (line) => !written.has(line) && !blank(line) && !inPrefix(rule, edit, line)
      )
  );
  return outside === undefined
    ? undefined
    : {
        check: 1,
        later: false,
        reason: `an edit of ${outside.start}..${outside.end} writes a line the intent does not write`,
      };
}

/** One character of a paragraph's words as a reading reads them, or one node it holds whole (an
 *  HTML tag, a picture, a hard break) with what it reads as (`reads`), under the marks over it
 *  (`marks`), each by its node and what it names, a link's address among them, sorted and joined,
 *  which only tells two runs' marks apart; whether a character is a code span's is `code`. A line
 *  break inside the words reads as the space the Proof editor holds there, in a code span too, as
 *  a reading of the box reads it (`outline`). */
type Run =
  | {
      readonly kind: "character";
      readonly character: string;
      readonly marks: string;
      readonly code: boolean;
    }
  | {
      readonly kind: "atom";
      readonly node: Inline;
      readonly reads: string;
      readonly marks: string;
    };

/** What `node`, an inline node held whole or a mark, reads as: its kind and what it names, without
 *  its place or what it holds. */
function nodeReading(node: Inline): string {
  return JSON.stringify(node, (key: string, value: unknown) =>
    key === "position" || key === "children" ? undefined : value
  );
}

/** The runs (`Run`) of the words `nodes`, under `marks`. */
function inlineRuns(nodes: readonly Inline[], marks: readonly string[] = []): Run[] {
  const all: Run[] = [];
  const joined = [...marks].sort().join("+");
  for (const node of nodes) {
    if (node.type === "text") {
      for (const character of node.value.replace(/[ \t]*\r?\n[ \t]*/g, " ")) {
        all.push({ character, code: false, kind: "character", marks: joined });
      }
    } else if (node.type === "inlineCode") {
      const code = [...marks, "inlineCode"].sort().join("+");
      for (const character of node.value.replace(/\r?\n/g, " ")) {
        all.push({ character, code: true, kind: "character", marks: code });
      }
    } else if ("children" in node) {
      all.push(...inlineRuns(node.children, [...marks, nodeReading(node)]));
    } else {
      all.push({ kind: "atom", marks: joined, node, reads: nodeReading(node) });
    }
  }
  return all;
}

/** What `run` reads as, its marks aside: its character, or what its atom reads as. */
function runReading(run: Run): string {
  return run.kind === "character" ? run.character : run.reads;
}

/** Whether runs `a` and `b` are the same character or atom under the same marks. */
function sameRun(a: Run, b: Run): boolean {
  return a.kind === b.kind && runReading(a) === runReading(b) && a.marks === b.marks;
}

/** Whether `a` and `b` hold the same runs. */
function sameRuns(a: readonly Run[], b: readonly Run[]): boolean {
  return a.length === b.length && a.every((run, index) => sameRun(run, b[index]));
}

/** Whether `run` is a blank at a split: a whitespace character or a hard break, which a split next
 *  to it inside marked words writes outside the mark, since GFM closes no mark after a blank and
 *  opens none before one. */
function blankRun(run: Run): boolean {
  return run.kind === "character" ? /^\s$/u.test(run.character) : run.node.type === "break";
}

/** Whether `run` is a space or a tab: under any mark but code where `marked`, and under none
 *  where not. */
function spaceOrTab(run: Run | undefined, marked: boolean): boolean {
  return (
    run?.kind === "character" &&
    /^[ \t]$/.test(run.character) &&
    (marked ? !run.code : run.marks === "")
  );
}

/** Whether a split may drop `run` at its cut: a space or a tab outside code, which CommonMark drops
 *  at the end of an item's words or at the start of the next item's. Any other whitespace stays,
 *  and a hard break and a code span's blanks are words of their own. */
function droppable(run: Run): boolean {
  return spaceOrTab(run, true);
}

/** Whether `kept`, the blanks a split writes, are `lost`, the blanks that stood at its cut, in
 *  their order, but for spaces and tabs it drops (`droppable`): each kept blank is a lost one of
 *  the same reading on its side of the cut (`side`, true before it), or a space or a tab that may
 *  cross it, as a line break the paragraph read as one space with the blanks before it can. */
function blanksKept(
  lost: readonly Run[],
  kept: readonly Run[],
  side: (index: number, of: "lost" | "kept") => boolean
): boolean {
  let at = 0;
  for (const [index, run] of kept.entries()) {
    while (at < lost.length && runReading(lost[at]) !== runReading(run)) {
      if (!droppable(lost[at])) return false;
      at++;
    }
    if (at === lost.length) return false;
    if (side(at, "lost") !== side(index, "kept") && !droppable(lost[at])) return false;
    at++;
  }
  return lost.slice(at).every(droppable);
}

/** Whether `left` and `rest`, the runs of the words a split leaves in the split item and writes in
 *  the new item, are `whole`, the runs of the paragraph it cut, the first `cut` of them in the
 *  split item and the others in the new item, but for the blanks at the cut (`blankRun`): there
 *  the split may drop spaces and tabs (`droppable`) and write the blanks it keeps outside their
 *  marks, in their order, a blank that is words on the side of the cut it stood on
 *  (`blanksKept`). Every other run keeps its character or atom and its marks. */
function keptAcross(
  whole: readonly Run[],
  left: readonly Run[],
  rest: readonly Run[],
  cut: number
): boolean {
  const split = [...left, ...rest];
  let head = 0;
  while (
    head < Math.min(left.length, cut) &&
    head < whole.length &&
    sameRun(whole[head], split[head])
  ) {
    head++;
  }
  let tail = 0;
  while (
    tail < Math.min(rest.length, whole.length - cut) &&
    tail < whole.length - head &&
    sameRun(whole[whole.length - 1 - tail], split[split.length - 1 - tail])
  ) {
    tail++;
  }
  const lost = whole.slice(head, whole.length - tail);
  const kept = split.slice(head, split.length - tail);
  const side = (index: number, of: "lost" | "kept") =>
    head + index < (of === "lost" ? cut : left.length);
  return lost.every(blankRun) && kept.every(blankRun) && blanksKept(lost, kept, side);
}

/** Whether a split that leaves `html`, an HTML block, on a line of the split item and writes
 *  `rest` in the new item keeps `whole`, the runs of the paragraph it cut from where that line
 *  starts, which stand before `cut` and after it: the block holds the inline HTML tag or tags, and
 *  the blanks between them, that the paragraph held before the cut, and nothing else, as the
 *  editor's own Markdown stores such a line, and the rest are kept as across a split
 *  (`keptAcross`). */
function keptAfterTag(
  whole: readonly Run[],
  html: Block | undefined,
  rest: readonly Run[],
  cut: number
): boolean {
  if (html?.type !== "html") return false;
  let held = "";
  for (const [index, run] of whole.entries()) {
    const tag = run.kind === "atom" && run.node.type === "html" ? run.node : undefined;
    if (run.marks !== "" || (tag === undefined && !spaceOrTab(run, false))) return false;
    held += tag?.value ?? runReading(run);
    if (tag !== undefined && held.trim() === html.value.trim()) {
      return index < cut && keptAcross(whole.slice(index + 1), [], rest, cut - index - 1);
    }
  }
  return false;
}

/** How many runs of the words `nodes` of `text` (`inlineRuns`) stand before `cut`, a place among
 *  them: those of each node before it, and of the node across it, a mark's own that stand before
 *  it, a text's characters before it (`textLength`), or a code span's code before it
 *  (`codePlace`); a node held whole counts once `cut` is past it. */
function runsBefore(text: string, nodes: readonly Inline[], cut: number): number {
  let count = 0;
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined || start >= cut) break;
    if (end <= cut) {
      count += inlineRuns([node]).length;
      continue;
    }
    if (node.type === "text") return count + textLength(text, start, cut);
    if ("children" in node) return count + runsBefore(text, node.children, cut);
    const span = node.type === "inlineCode" ? codeSpanAt(text, [node], start) : undefined;
    if (span === undefined) return count;
    const { at, line, lines } = codePlace(text, span, cut);
    const above = lines.slice(0, line).reduce((sum, each) => sum + [...each].length + 1, 0);
    return count + above + [...(lines[line] ?? "").slice(0, at)].length;
  }
  return count;
}

/** The marker a list's first item reads as, by what CommonMark reads of it: a bullet, or a number
 *  read as one and its delimiter. */
function listMarks(token: string | undefined): string | undefined {
  return token !== undefined && numberedMarker(token)
    ? `${Number(token.slice(0, -1))}${token.at(-1)}`
    : token;
}

/** What every step of check 1 reads (`boxReadsIntent`): the text before the key and the form of
 *  its result (`written`), the box's reading of each (`before`, `after`), the node of the box's
 *  reading that each block of those that holds no other stands for (`leafOf`), where each offset
 *  of `text` stands in `written` (`place`), the caret the form leaves, the blocks the intent names
 *  (`names`), the marker a lift writes for each item it moves, by where its marker starts
 *  (`markers`), and the blocks of `after` by identity (`form`, `blockImages`). */
interface CheckOne {
  readonly text: string;
  readonly written: string;
  readonly before: readonly ReadBlock[];
  readonly after: readonly ReadBlock[];
  readonly leafOf: (block: ReadBlock) => Block | undefined;
  readonly place: (offset: number) => number;
  readonly caret: number;
  readonly names: Named;
  readonly markers: ReadonlyMap<number, string | undefined>;
  readonly form: BlockImages;
}

/** What check 1 has matched so far, block by block of `before` (`boxReadsIntent`): the image in
 *  the form of each block (`images`), the blocks of the form already matched (`taken`), the blocks
 *  the intent takes away (`gone`), the images of the affected items (`affected`), each item's
 *  image with the task state the intent gives it (`tasks`), and the item a split adds: the
 *  new item, or the new empty item before the split item (`added`). */
interface Matched {
  readonly images: Map<ReadBlock, ReadBlock>;
  readonly taken: Set<ReadBlock>;
  readonly gone: Set<ReadBlock>;
  readonly affected: ReadBlock[];
  readonly tasks: (readonly [ReadBlock, string | undefined])[];
  added: ReadBlock | undefined;
}

/** What check 1 gives check 2 where the box reads the intent (`boxReadsIntent`). */
interface BoxRead {
  readonly kind: "read";
  readonly compared: readonly ReadBlock[];
  readonly gone: ReadonlySet<ReadBlock>;
  readonly home: ReadBlock | undefined;
  readonly priors: ReadonlySet<ReadBlock>;
}

/** Check 1's failure for `reason`, at `block` where one is named: a change of a block that stood
 *  after `item`, the item the intent names, outside it, where that block did (`later`). */
function failure(item: ReadBlock, reason: string, block?: ReadBlock): Failure {
  return {
    check: 1,
    later: block !== undefined && block.at >= item.end,
    reason: block === undefined ? reason : `${reason}: the ${block.kind} at ${block.at}`,
  };
}

/** Whether `block`, a block of the form, was matched to no block of `before` yet; from then on it
 *  is. */
function take(matched: Matched, block: ReadBlock): boolean {
  if (matched.taken.has(block)) return false;
  matched.taken.add(block);
  return true;
}

/** The first block that `holder` holds among `blocks`, a reading's. */
function firstIn(blocks: readonly ReadBlock[], holder: ReadBlock): ReadBlock | undefined {
  return blocks.find((each) => each.holder === holder);
}

/** The block right after `block` in its holder among `blocks`, a reading's; undefined where it
 *  stands last there. */
function nextSibling(blocks: readonly ReadBlock[], block: ReadBlock): ReadBlock | undefined {
  const siblings = blocks.filter((each) => each.holder === block.holder);
  return siblings[siblings.indexOf(block) + 1];
}

/** Check 1 on `block`, the item a split names, whose holder's image `expected` holds: the split
 *  item and the item the split adds are two items that read as it did, right in `expected`, found
 *  by the intent, not by the caret. In a split at the start, the old marker is the new empty item
 *  and the split item is the block right after it, led by the marker the key writes; in any other
 *  split the new item, whose marker is the one the key writes, is the block right after the split
 *  item. That marker stands `lead` characters past the start of its line, where `lead` is not
 *  negative, or the plan errs (`misplaced`). The split item keeps its task state, and the item the
 *  split adds takes an unchecked box where the intent asks for one and none otherwise. */
function matchSplitItem(
  check: CheckOne,
  matched: Matched,
  split: SplitIntent,
  block: ReadBlock,
  expected: ReadBlock | undefined
): Failure | undefined {
  const { after, before, form, names, text, written } = check;
  const placed = form.image(block, expected);
  const next = placed === undefined ? undefined : nextSibling(after, placed);
  const [kept, fresh] = split.start ? [next, placed] : [placed, next];
  if (kept === undefined || fresh === undefined) {
    return failure(
      names.item,
      "the split item and the item the split adds are not two items",
      block
    );
  }
  for (const each of [kept, fresh]) {
    if (each.reading !== block.reading || each.holder !== expected || !take(matched, each)) {
      return failure(
        names.item,
        "the split item or the item the split adds stands elsewhere",
        block
      );
    }
  }
  const marker = split.start ? kept : fresh;
  if (split.lead >= 0 && marker.at - lineStart(written, marker.at) !== split.lead) {
    const reason = "the marker the key writes stands elsewhere than its lead";
    return { ...failure(names.item, reason, block), misplaced: true };
  }
  matched.images.set(block, kept);
  matched.added = fresh;
  matched.affected.push(kept, fresh);
  matched.tasks.push(
    [kept, taskState(text, firstIn(before, block))],
    [fresh, split.box ? " " : undefined]
  );
  return undefined;
}

/** The first `TASK_BOX_WIDTH` of `runs` as a task's box reads them: their characters, and whether
 *  a mark stands over any of them. */
function boxRuns(runs: readonly Run[]): { readonly box: string; readonly marked: boolean } {
  const head = runs.slice(0, TASK_BOX_WIDTH);
  return { box: head.map(runReading).join(""), marked: head.some((run) => run.marks !== "") };
}

/** The runs of the words the item a task's split adds holds after its box, out of `rest`, the runs
 *  of that item's first paragraph, where `whole` are the runs of the paragraph the split cuts;
 *  undefined where `rest` opens with no unchecked box. The new box takes the blanks that follow
 *  the split task's own box, which are no words, or one space or tab of its own. */
function wordsAfterNewBox(whole: readonly Run[], rest: readonly Run[]): readonly Run[] | undefined {
  const fresh = boxRuns(rest);
  if (fresh.box !== "[ ]" || fresh.marked) return undefined;
  const own = /^\[[ \txX]\]$/.test(boxRuns(whole).box);
  let blanks = 0;
  while (own && spaceOrTab(whole[TASK_BOX_WIDTH + blanks], false)) blanks++;
  const separator = whole.slice(TASK_BOX_WIDTH, TASK_BOX_WIDTH + blanks);
  const copied =
    blanks > 0 && sameRuns(rest.slice(TASK_BOX_WIDTH, TASK_BOX_WIDTH + blanks), separator);
  const one = spaceOrTab(rest[TASK_BOX_WIDTH], false);
  return rest.slice(TASK_BOX_WIDTH + (copied ? blanks : one ? 1 : 0));
}

/** The runs of the words of `block`, a paragraph or a heading of either reading check 1 reads, from
 *  its node in the box's reading (`inlineRuns`); none for any other block. */
function wordsOf(check: CheckOne, block: ReadBlock): Run[] {
  const node = check.leafOf(block);
  return node?.type === "paragraph" || node?.type === "heading" ? inlineRuns(node.children) : [];
}

/** Whether `found`, a block of the form, holds the words of `block`, an item's first block before
 *  the key, but for the task's box each opens with at its item's first content, which GFM reads
 *  as the same state in both (`taskState`), as a `[\t]` box the key writes as `[ ]` where the line
 *  it moves would change its tab's width (`tabBoxSpellings`). */
function sameTask(check: CheckOne, block: ReadBlock, found: ReadBlock): boolean {
  const state = taskState(check.text, block);
  const words = (each: ReadBlock) => wordsOf(check, each).slice(TASK_BOX_WIDTH);
  return (
    state !== undefined &&
    taskState(check.written, found) === state &&
    sameRuns(words(found), words(block))
  );
}

/** Whether a split keeps `whole`, the runs of `block`, the paragraph it cuts, the first `cut` of
 *  them in `left`, the split item's block on that paragraph's first line, where one stands there,
 *  and the others in `rest`, the new item's words: across the split (`keptAcross`), or with the
 *  inline HTML tags the split leaves alone on the split item's line, or on a later line of the
 *  words right under those it keeps, as an HTML block (`keptAfterTag`). The block on that later
 *  line is returned too (`tagged`). */
function splitWordsKept(
  check: CheckOne,
  matched: Matched,
  block: ReadBlock,
  left: ReadBlock | undefined,
  rest: readonly Run[],
  cut: number
): { readonly keeps: boolean; readonly tagged?: ReadBlock } {
  const { after, written } = check;
  const whole = wordsOf(check, block);
  if (left === undefined) return { keeps: keptAcross(whole, [], rest, cut) };
  if (left.kind === "html" && block.kind === "paragraph") {
    return { keeps: keptAfterTag(whole, check.leafOf(left), rest, cut) };
  }
  if (left.kind !== block.kind) return { keeps: false };
  const leftRuns = wordsOf(check, left);
  const tagLine = written.indexOf("\n", left.end) + 1;
  const tagged =
    left.kind === "paragraph"
      ? after.find(
          (each) =>
            each.kind === "html" &&
            each.holder === left.holder &&
            !matched.taken.has(each) &&
            lineStart(written, each.at) === tagLine
        )
      : undefined;
  const afterWords =
    tagged !== undefined &&
    sameRuns(whole.slice(0, leftRuns.length), leftRuns) &&
    keptAfterTag(whole.slice(leftRuns.length), check.leafOf(tagged), rest, cut - leftRuns.length);
  const keeps = keptAcross(whole, leftRuns, rest, cut) || afterWords;
  return { keeps, tagged: afterWords ? tagged : undefined };
}

/** Check 1 on `block`, the paragraph a split cuts (`SplitIntent`). In a split at the start the
 *  split item keeps it whole, as its first block, its task's box read by its state (`sameTask`).
 *  In any other, its words with their marks, links and atoms stand across the split item and the
 *  item the split adds, those before the intent's `cut` in the split item and the others in the
 *  new item, a new item's unchecked box aside (`wordsAfterNewBox`, `splitWordsKept`). The new
 *  item's own words stand on lines before the first block that stood after the paragraph: a block
 *  the split moves into the new item, or a later one it would take in. They need not stand before
 *  where the paragraph's end goes, as a task's new box after blank lines does not. */
function matchSplitWords(
  check: CheckOne,
  matched: Matched,
  split: SplitIntent,
  block: ReadBlock
): Failure | undefined {
  const { after, before, form, names, place, written } = check;
  const kept = matched.images.get(names.item);
  const fresh = matched.added;
  if (kept === undefined || fresh === undefined) {
    return failure(names.item, "the split paragraph's item stands nowhere", block);
  }
  if (split.start) {
    const first = firstIn(after, kept);
    if (
      first === undefined ||
      first.kind !== block.kind ||
      (!sameRuns(wordsOf(check, first), wordsOf(check, block)) && !sameTask(check, block, first)) ||
      !take(matched, first)
    ) {
      return failure(names.item, "the split item does not keep its words", block);
    }
    matched.images.set(block, first);
    return undefined;
  }
  const own = form.leaves.get(lineStart(written, place(block.at)));
  const left =
    own !== undefined && own.holder === kept && !matched.taken.has(own) ? own : undefined;
  const next = before.find((each) => each.at >= block.end);
  const bound = next === undefined ? Infinity : lineStart(written, place(next.at));
  const rest = after.find((each) => each.holder === fresh && lineStart(written, each.at) < bound);
  if (rest !== undefined && rest.kind !== "paragraph") {
    return failure(names.item, "the new item opens with another block than words", block);
  }
  const restWords = rest === undefined ? [] : wordsOf(check, rest);
  const restRuns = split.box ? wordsAfterNewBox(wordsOf(check, block), restWords) : restWords;
  if (restRuns === undefined) {
    return failure(names.item, "the new item has no unchecked box", block);
  }
  const node = check.leafOf(block);
  const cut = node?.type === "paragraph" ? runsBefore(check.text, node.children, split.cut) : 0;
  const { keeps, tagged } = splitWordsKept(check, matched, block, left, restRuns, cut);
  if (
    !keeps ||
    (left !== undefined && !take(matched, left)) ||
    (rest !== undefined && !take(matched, rest))
  ) {
    return failure(names.item, "the split paragraph's words are not kept", block);
  }
  if (tagged !== undefined) take(matched, tagged);
  if (left !== undefined) matched.images.set(block, left);
  return undefined;
}

/** Check 1 on `block`, any block but the item a split names and the paragraph it cuts, whose
 *  holder's image `expected` holds: its image stands right in `expected` and matches no other
 *  block, and reads as it did, but for an item a lift moves, which reads as an item of the kind
 *  of the marker the intent names for it and has that marker, the paragraph of a box intent,
 *  which takes one space after the task's box and changes no other run, the box of a lifted
 *  empty task, which may become unchecked, and a task's box read by its state (`sameTask`). An
 *  affected item, one that `moves` into the new item or the item the intent names, is one of the
 *  items whose images check 2 compares. Every item holds the task state it held, or, for the item
 *  of a box intent, the state of the box it spaces. */
function matchBlock(
  check: CheckOne,
  matched: Matched,
  block: ReadBlock,
  expected: ReadBlock | undefined,
  moves: boolean
): Failure | undefined {
  const { before, form, markers, names, text, written } = check;
  const { intent, item, paragraph, respelled } = names;
  const found = form.image(block, expected);
  if (found === undefined) return failure(item, "a block stands nowhere", block);
  if (found.holder !== expected) return failure(item, "a block stands in another holder", block);
  if (!take(matched, found)) return failure(item, "two blocks stand as one", block);
  const marker = block.kind === "listItem" ? markers.get(block.at) : undefined;
  const reading = movedReading(block.reading, marker);
  const spaced = (whole: readonly Run[]): readonly Run[] => [
    ...whole.slice(0, TASK_BOX_WIDTH),
    { character: " ", code: false, kind: "character", marks: "" },
    ...whole.slice(TASK_BOX_WIDTH),
  ];
  const relaxed =
    (block === paragraph
      ? found.kind === block.kind && sameRuns(wordsOf(check, found), spaced(wordsOf(check, block)))
      : block === respelled && found.kind === "paragraph" && found.words === EMPTY_BOX) ||
    sameTask(check, block, found);
  if (found.reading !== reading && !relaxed) return failure(item, "a block reads otherwise", block);
  if (marker !== undefined && markerToken(written, found.at) !== marker) {
    return failure(item, "a moved item's marker is not the one the intent names", block);
  }
  matched.images.set(block, found);
  if (moves || (block === item && intent.kind !== "remove")) matched.affected.push(found);
  if (block.kind === "listItem") {
    const state =
      intent.kind === "box" && block === item
        ? taskBoxState(text, intent.words)
        : taskState(text, firstIn(before, block));
    matched.tasks.push([found, state]);
  }
  return undefined;
}

/** Each list of `before` stands as one list of the form, and no two lists as one, so a form that
 *  splits a list or joins it to the list next to it, as a change of its bullet can, reads another
 *  intent though every item keeps its holder. An item a lift moves leaves its list by intent. */
function listsKept(check: CheckOne, matched: Matched): Failure | undefined {
  const { before, names } = check;
  const lists = new Map<number, number>();
  const owners = new Map<number, number>();
  for (const block of before) {
    const image = matched.images.get(block);
    if (block.list === undefined || image === undefined || names.moved.has(block)) continue;
    if (image.list === undefined) return failure(names.item, "an item stands in no list", block);
    const list = lists.get(block.list);
    if (list !== undefined && list !== image.list) {
      return failure(names.item, "the items of one list stand in two lists", block);
    }
    const owner = owners.get(image.list);
    if (owner !== undefined && owner !== block.list) {
      return failure(names.item, "two lists stand as one", block);
    }
    lists.set(block.list, image.list);
    owners.set(image.list, block.list);
  }
  return undefined;
}

/** An item a lift moves goes right after the item it goes beside, in that item's list, as
 *  Shift+Tab puts it. */
function movedBesideKept(check: CheckOne, matched: Matched): Failure | undefined {
  const { before, names } = check;
  for (const [block, to] of names.moved) {
    if (to.kind !== "beside") continue;
    const other = before.find((each) => each.holds && each.at === to.item);
    const besides = other === undefined ? undefined : matched.images.get(other);
    if (besides?.list !== undefined && matched.images.get(block)?.list !== besides.list) {
      return failure(
        names.item,
        "a moved item stands outside the list of the item it goes beside",
        block
      );
    }
  }
  return undefined;
}

/** The split item and the item a split adds, which stand next to each other (`matchSplitItem`),
 *  stand in one list, and the new empty item of a task's split at the start holds an unchecked box
 *  alone. Nothing to check where the intent is no split. */
function splitItemsKept(
  check: CheckOne,
  matched: Matched,
  split: SplitIntent | undefined
): Failure | undefined {
  if (split === undefined) return undefined;
  const { after, names } = check;
  const kept = matched.images.get(names.item);
  const fresh = matched.added;
  if (kept === undefined || fresh === undefined) {
    return failure(names.item, "the split item stands nowhere");
  }
  if (split.start && split.box) {
    const box = firstIn(after, fresh);
    if (box?.kind !== "paragraph" || box.words !== EMPTY_BOX || !take(matched, box)) {
      return failure(names.item, "the new empty item has no unchecked box");
    }
  }
  if (fresh.list !== kept.list) {
    return failure(names.item, "the item the split adds stands in another list");
  }
  return undefined;
}

/** No block of the form stands where no block of `before` stood: each is matched. */
function noExtraBlock(check: CheckOne, matched: Matched): Failure | undefined {
  const extra = check.after.find((block) => !matched.taken.has(block));
  if (extra === undefined) return undefined;
  const at = `the ${extra.kind} at ${extra.at} of the form`;
  return failure(check.names.item, `a block stands where none stood: ${at}`);
}

/** Each item holds the task state GFM reads that the intent gives it (`tasks`), so no move of its
 *  line makes a task's box words or words a task's box, but no state is compared for a box alone
 *  where the intent gives one, which GFM reads as words (`boxAlone`). */
function taskStatesKept(check: CheckOne, matched: Matched): Failure | undefined {
  const { after, names, written } = check;
  for (const [image, state] of matched.tasks) {
    const first = firstIn(after, image);
    if (state !== undefined && boxAlone(written, first)) continue;
    if (taskState(written, first) !== state) {
      return failure(
        names.item,
        `an item's task state is not the intent's: the listItem at ${image.at}`
      );
    }
  }
  return undefined;
}

/** Each list of the form starts with the kind, delimiter and number the intent gives its first
 *  item: that item's own marker, the marker a lift names for a moved item, and for the item a split
 *  adds the split item's own marker, with the bullet the intent names in place of a list's own
 *  (`bullet`). */
function listStartsKept(
  check: CheckOne,
  matched: Matched,
  split: SplitIntent | undefined
): Failure | undefined {
  const { after, markers, names, text, written } = check;
  const { item } = names;
  const origins = new Map<ReadBlock, ReadBlock>();
  for (const [block, image] of matched.images) origins.set(image, block);
  const respell = (token: string | undefined, list: number | undefined) =>
    split?.bullet !== undefined && list === item.list ? split.bullet : token;
  const firsts = new Map<number, ReadBlock>();
  for (const block of after) {
    if (block.list !== undefined && !firsts.has(block.list)) firsts.set(block.list, block);
  }
  for (const first of firsts.values()) {
    const origin = first === matched.added ? item : origins.get(first);
    if (origin === undefined) continue;
    const token = markers.get(origin.at) ?? respell(markerToken(text, origin.at), origin.list);
    if (listMarks(markerToken(written, first.at)) !== listMarks(token)) {
      return failure(item, `a list starts otherwise: the listItem at ${first.at} of the form`);
    }
  }
  return undefined;
}

/** Where a word typed at the start of `item`, an item of the form, begins: at its first block
 *  where that block is an item on its marker line, as the inner marker a joined new marker line
 *  takes; past the box of a paragraph that opens there and the one blank after that box, and past
 *  the opening delimiters of the marks its words open with (`afterOpeners`); at the end of its
 *  marker line where that line holds nothing past the marker. */
function itemOpening(check: CheckOne, item: ReadBlock): number {
  const { after, leafOf, written } = check;
  const first = firstIn(after, item);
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
 *  adds, begins, as the editor's caret stands there: before the blanks that followed the cut,
 *  which the key keeps right after the new item's box, or after the padding of its marker that the
 *  split item's content column gives (`newMarkerOf`), and which a link keeps inside its brackets
 *  past its opening delimiters, where the new item's words start (`wordsAt`); there too where the
 *  key keeps no blank. Where spaces or tabs followed the cut outside code and the padding is four
 *  columns, past which one more space would open code, the key keeps none of them, and the caret
 *  stands after the padding's first space, the rest of the padding before the words. Undefined
 *  where the new item opens with no words. */
function newWordsCaret(check: CheckOne, fresh: ReadBlock, split: SplitIntent): number | undefined {
  const { after, before, leafOf, names, text, written } = check;
  const opening = firstIn(after, fresh);
  const words = opening?.wordsAt;
  const node = names.paragraph === undefined ? undefined : leafOf(names.paragraph);
  if (opening === undefined || words === undefined || node?.type !== "paragraph") return undefined;
  const { marks } = splitMarks(text, node.children, split.cut);
  if (marks.some((mark) => !mark.flanking && !mark.code)) return words;
  const box = firstIn(before, names.item);
  const head = markerAt(text, names.item.at);
  let kept: number | undefined;
  if (split.box && box !== undefined) {
    const blanks = /^[ \t]*/.exec(text.slice(box.at + TASK_BOX_WIDTH, lineEndAt(text, box.at)));
    const own = text.slice(box.at, box.at + TASK_BOX_WIDTH + (blanks?.[0].length ?? 0));
    kept = opening.at + uncheckedBox(own).length;
  } else if (head !== undefined) {
    const token = markerToken(written, fresh.at) ?? "";
    const padding = Math.max(1, head.width - token.length);
    kept = fresh.at + token.length + padding;
    const blanksAfter = /[ \t]/.test(text[split.cut] ?? "") && !marks.some((mark) => mark.code);
    if (blanksAfter && padding > 1 && !/\s/u.test(written[kept] ?? "")) {
      return fresh.at + token.length + 1;
    }
  }
  return kept !== undefined && /\s/u.test(written[kept] ?? "") ? kept : words;
}

/** Where the intent puts the caret in the form: past the space a box intent puts after the box; at
 *  the end of the line a removal empties or a lifted item's marker line; where a word typed at the
 *  start of the split item begins, for a split at the start (`itemOpening`), but for a task whose
 *  words open on the line after its kept box (`lead` negative), where the key leaves the caret in
 *  those words; there in the new item for a split whose new marker line holds no words; and at the
 *  start of the new item's words for any other split (`newWordsCaret`). Undefined where the intent
 *  names no place. */
function namedCaret(check: CheckOne, matched: Matched): number | undefined {
  const { names, place, written } = check;
  const { intent } = names;
  if (intent.kind === "box") return place(intent.words + TASK_BOX_WIDTH);
  if (intent.kind !== "split") return lineEndAt(written, place(intent.item));
  const item = intent.start ? matched.images.get(names.item) : matched.added;
  if (item === undefined || intent.lead < 0) return undefined;
  if (intent.start || intent.bare) return itemOpening(check, item);
  return newWordsCaret(check, item, intent);
}

/** The caret the form leaves stands where the intent puts it (`namedCaret`): anywhere else the
 *  plan errs, and no refusal takes that (`misplaced`). */
function caretPlaced(check: CheckOne, matched: Matched): Failure | undefined {
  const named = namedCaret(check, matched);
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
 *  (`itemPlace`); on a later line, past its quotes and indent (`contentStart`); then out of a unit
 *  to its nearer edge (`unitEdge`), out of a mark's delimiters (`splitMarks`), and past a run of
 *  hard breaks it stands right after (`completedBreakRun`). */
function caretPlace(
  text: string,
  item: Item,
  head: ListMarker,
  nodes: readonly Inline[],
  caret: number
): number {
  const line = lineStart(text, caret);
  const opening = openingWords(text, item, head);
  const offset =
    line !== lineStart(text, head.at)
      ? Math.max(caret, sourceLine(text, line).contentStart)
      : (opening ?? itemPlace(text, head, caret));
  const below = boxBelowMarker(text, item, head);
  const box = below?.box ?? markerLineBox(text, head, below === undefined && opening !== undefined);
  const boxEnd = (below?.at ?? head.wordsStart) + (box?.length ?? 0);
  const { place } = splitMarks(
    text,
    nodes,
    unitEdge(text, nodes, offset, box !== undefined, boxEnd)
  );
  const completed = completedBreakRun(text, nodes, place);
  return completed === undefined ? place : splitMarks(text, nodes, completed.place).place;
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

/** What check 1 gives check 2 (`BoxRead`): the blocks of the form check 2 compares, the affected
 *  items' images and the block right before each in its holder, which alone are `priors`, with,
 *  for a removal, the image of the block right before the removed item; the blocks of `before`
 *  the intent takes away (`gone`); and the image of the block that holds the item a removal takes
 *  away (`home`), undefined where none holds it. */
function comparedBlocks(check: CheckOne, matched: Matched): BoxRead {
  const { after, before, names } = check;
  const { intent, item } = names;
  const compared = new Set<ReadBlock>();
  for (const block of matched.affected) {
    compared.add(block);
    const prior = previousSibling(after, block);
    if (prior !== undefined) compared.add(prior);
  }
  if (intent.kind === "remove") {
    const kept = previousSibling(before, item);
    const image = kept === undefined ? undefined : matched.images.get(kept);
    if (image !== undefined) compared.add(image);
  }
  const priors = new Set([...compared].filter((block) => !matched.affected.includes(block)));
  const home = item.holder === undefined ? undefined : matched.images.get(item.holder);
  return { compared: [...compared], gone: matched.gone, home, kind: "read", priors };
}

/** Check 1 on each block of `before` in order, as the intent places it (`placements`): a block the
 *  intent takes away stands nowhere in the form, and any other block's holder has an image, which
 *  holds that block's image, as the item a split names (`matchSplitItem`), the paragraph it cuts
 *  (`matchSplitWords`) or any other block (`matchBlock`) has it. The first failure, or none. */
function matchPlacements(
  check: CheckOne,
  matched: Matched,
  split: SplitIntent | undefined
): Failure | undefined {
  const { into, item, moved, paragraph } = check.names;
  for (const placed of placements(check.before, moved)) {
    const { block } = placed;
    if (placed.kind === "gone") {
      if (check.form.startsAt(block) !== undefined) {
        return failure(item, "a block the intent takes away stands", block);
      }
      matched.gone.add(block);
      continue;
    }
    if (placed.kind === "fault") return failure(item, placed.fault, block);
    const { holder } = placed;
    const moves = into.has(block);
    const expected = moves
      ? matched.added
      : holder === undefined
        ? undefined
        : matched.images.get(holder);
    if ((moves || holder !== undefined) && expected === undefined) {
      return failure(item, "a block's holder stands nowhere", block);
    }
    const failed =
      split !== undefined && block === item
        ? matchSplitItem(check, matched, split, block, expected)
        : split !== undefined && block === paragraph
          ? matchSplitWords(check, matched, split, block)
          : matchBlock(check, matched, block, expected, moves);
    if (failed !== undefined) return failed;
  }
  return undefined;
}

/** Check 1: whether `after`, the box's reading of `written`, a form of the result that the key
 *  writes from `text`, is the intent `names` holds, matched to `before`, the box's reading of
 *  `text`, by identity (`blockImages`). Identity follows the operation's lineage (`place`, where
 *  each offset of `text` stands in `written`), never a marker that stays at an offset, nor the
 *  caret: in a split at the start, the old marker is the new empty item and the block right after
 *  it is the split item; in any other split the new item is the block right after the split item
 *  (`matchSplitItem`). A block the intent moves goes where it says, one level only
 *  (`placements`), an item a lift moves with the marker the intent names for it (`MovedBlock`),
 *  so in the list of the item it goes beside (`movedBesideKept`). No block is dropped, duplicated
 *  or put where none stood (`noExtraBlock`). Each block the intent does not name keeps its kind,
 *  its words and its holder, which is compared as the image of the holder it had, never as a depth
 *  (`matchBlock`). Groups left in original lists stay intact and separate (`listsKept`). The
 *  paragraph a split cuts keeps its words (`matchSplitWords`). The new item stands in the split
 *  item's list (`splitItemsKept`), and the box of a lifted empty task may become unchecked. Each
 *  item holds the task state GFM reads that the intent gives it (`taskStatesKept`): its own, the
 *  box's for the item of a box intent, an unchecked box for a new item where the intent asks for
 *  one and none otherwise, and no state compared for a box alone, which GFM reads as words
 *  (`boxAlone`). Each list starts with the kind, delimiter and number the intent gives its first
 *  item (`listStartsKept`). The caret, `caret`, stands where the intent puts it (`caretPlaced`).
 *  Returns what check 2 compares (`read`, `comparedBlocks`); the first failure where the box reads
 *  anything else (`failed`). */
export function boxReadsIntent(
  text: string,
  written: string,
  before: Readings,
  after: Readings,
  place: (offset: number) => number,
  names: Named,
  caret: number
): BoxRead | { readonly kind: "failed"; readonly failure: Failure } {
  const { intent } = names;
  const split = intent.kind === "split" ? intent : undefined;
  const check: CheckOne = {
    after: after.box,
    before: before.box,
    caret,
    form: blockImages(written, after.box, place),
    leafOf: (block) => before.leaves.get(block) ?? after.leaves.get(block),
    markers: new Map<number, string | undefined>(
      intent.kind === "lift" ? intent.moved.map(({ at, marker }) => [at, marker]) : []
    ),
    names,
    place,
    text,
    written,
  };
  const matched: Matched = {
    added: undefined,
    affected: [],
    gone: new Set(),
    images: new Map(),
    taken: new Set(),
    tasks: [],
  };
  const failed =
    matchPlacements(check, matched, split) ??
    listsKept(check, matched) ??
    movedBesideKept(check, matched) ??
    splitItemsKept(check, matched, split) ??
    noExtraBlock(check, matched) ??
    taskStatesKept(check, matched) ??
    listStartsKept(check, matched, split) ??
    caretPlaced(check, matched);
  return failed === undefined
    ? comparedBlocks(check, matched)
    : { failure: failed, kind: "failed" };
}
