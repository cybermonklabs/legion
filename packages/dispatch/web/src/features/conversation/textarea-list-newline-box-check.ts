import { sourceLine } from "./textarea-list-box-reading";
import { editedText, placeAfter, type SourceEdit } from "./textarea-list-edits";
import { lineColumn, markerToken, TASK_BOX_WIDTH, taskBoxState } from "./textarea-list-marker";
import type { Failure, Named, SplitIntent } from "./textarea-list-newline-contract";
import {
  type BlockImages,
  blockImages,
  boxAlone,
  placements,
  previousSibling,
  type ReadBlock,
  taskState,
} from "./textarea-list-readback";
import { lineEndAt, lineStart, linesBetween } from "./textarea-list-reading";

/** Check 1 of the newline key's contract (`checkedNewline`): the box reads the intent, and no line
 *  outside the items it names changes but as the intent names. */

/** The words of a task's empty box, `[ ]`, as a reading holds words (`ReadBlock`): with no blank. */
const EMPTY_BOX = "[]";

/** Check 1, its bytes: whether each of `edits`, the plain form's edits of `text`, writes only the
 *  lines the intent `names` holds writes. Those are the first line of each affected block (the
 *  item it names, the blocks a split moves into the new item and those a lift moves), every line
 *  of the paragraph a split cuts or a box intent spaces and of an item a lift moves, and the blank
 *  lines among the affected blocks. Another line of an affected block changes only in its
 *  columns before its content: where the block moves to another column, as a split moves the
 *  split item's later lines as far as its first block moves, and each block it moves into the new
 *  item as far as that block's first line; and by a backslash put in before the block syntax its
 *  content or its markers open with, as the editor's writer escapes a line that would read
 *  otherwise once the key moves the lines around it, which check 1's readings then judge. A
 *  removal also puts in the blank line after the emptied line that its intent names
 *  (`blankLines`), and a split whose emptied marker line would read as a thematic break gives each
 *  item of its list, as `before`, the box's reading of `text`, reads it, the bullet its intent
 *  names (`bullet`), in place of the marker's one byte. The blank lines of the forms after the
 *  plain form are blank by construction. Literal code and HTML inside the affected items keep
 *  their values by check 1's readings, which leave out the columns a list key writes. */
export function keepsOtherLines(
  text: string,
  edits: readonly SourceEdit[],
  names: Named,
  before: readonly ReadBlock[]
): Failure | undefined {
  const { intent, item, paragraph } = names;
  const affected = [item, ...names.into, ...names.moved.keys()];
  const from = Math.min(...affected.map((block) => lineStart(text, block.at)));
  const to = Math.max(...affected.map((block) => lineEndAt(text, block.end)));
  const written = new Set(affected.map((block) => lineStart(text, block.at)));
  const whole = [
    ...(paragraph === undefined ? [] : [paragraph]),
    ...(intent.kind === "lift" ? names.moved.keys() : []),
  ];
  for (const block of whole) {
    for (const line of linesBetween(text, block.at, block.end)) written.add(line);
  }
  const blank = (line: number) =>
    line >= from && line <= to && /^[ \t>]*$/.test(text.slice(line, lineEndAt(text, line)));
  const place = placeAfter(edits);
  let result: string | undefined;
  // Whether `block`'s lines move to another column: those of the split item as far as its first
  // block, which the key writes on a new marker line where it splits at the start.
  const shifts = (block: ReadBlock) => {
    const lead =
      intent.kind === "split" && block === item
        ? (before.find((each) => each.holder === item) ?? item)
        : block;
    result ??= editedText(text, edits);
    const at = place(lead.at);
    // A tab after an empty item's marker can take up the columns a move adds, so the column the
    // block starts at shows the move where its line's content column does not.
    return (
      lineColumn(result, at) !== lineColumn(text, lead.at) ||
      sourceLine(result, lineStart(result, at)).contentColumn !==
        sourceLine(text, lineStart(text, lead.at)).contentColumn
    );
  };
  const inPrefix = (edit: SourceEdit, line: number) => {
    const content = sourceLine(text, line).contentStart;
    const backslash = edit.start === edit.end && edit.text === "\\";
    // The editor's writer escapes an ordered marker's `.` or `)` after its number, as `1\)`.
    const delimiter =
      backslash &&
      /^\d{1,9}$/.test(text.slice(content, edit.start)) &&
      /[.)]/.test(text[edit.start]);
    if (edit.start < line || (edit.end > content && !delimiter)) return false;
    const holders = affected.filter(
      (block) => lineStart(text, block.at) <= line && line <= lineStart(text, block.end)
    );
    const innermost = holders.reduce<ReadBlock | undefined>(
      (inner, block) => (inner === undefined || block.at > inner.at ? block : inner),
      undefined
    );
    if (innermost === undefined) return false;
    return backslash || shifts(innermost);
  };
  const blankAfter = text.indexOf("\n", item.at) + 1;
  const blankLine = (edit: SourceEdit) =>
    intent.kind === "remove" &&
    edit.start === edit.end &&
    edit.start === blankAfter &&
    intent.blankLines.includes(edit.start);
  const respelled =
    intent.kind === "split" && intent.bullet !== undefined
      ? before.filter((block) => block.kind === "listItem" && block.list === item.list)
      : [];
  const bullet = (edit: SourceEdit) =>
    intent.kind === "split" &&
    edit.end === edit.start + 1 &&
    edit.text === intent.bullet &&
    respelled.some((block) => block.at === edit.start);
  const outside = edits.find(
    (edit) =>
      !blankLine(edit) &&
      !bullet(edit) &&
      linesBetween(text, edit.start, edit.end).some(
        (line) => !written.has(line) && !blank(line) && !inPrefix(edit, line)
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
 *  HTML tag, a picture, a hard break), with the marks over it, each by its node and what it names,
 *  a link's address among them, sorted and joined. A line break inside the words reads as the
 *  space the Proof editor holds there (`leafReading` in `textarea-list-readback.ts`), in a code
 *  span too. */
type Run = readonly [text: string, marks: string];

/** An inline node as a reading records it (`ReadBlock`'s `reading`). */
interface InlineNode {
  readonly type: string;
  readonly value?: string;
  readonly children?: readonly InlineNode[];
}

/** The runs of `block`'s words (`Run`), from the nodes its reading records. */
function runs(block: ReadBlock): Run[] {
  const all: Run[] = [];
  const walk = (nodes: readonly InlineNode[], marks: readonly string[]) => {
    const joined = [...marks].sort().join("+");
    for (const node of nodes) {
      if (node.type === "text" && node.value !== undefined) {
        for (const character of node.value) all.push([character, joined]);
      } else if (node.type === "inlineCode" && node.value !== undefined) {
        const code = [...marks, "inlineCode"].sort().join("+");
        for (const character of node.value.replace(/\r?\n/g, " ")) all.push([character, code]);
      } else if (node.children !== undefined) {
        const { children, ...mark } = node;
        walk(children, [...marks, JSON.stringify(mark)]);
      } else {
        all.push([JSON.stringify(node), joined]);
      }
    }
  };
  walk((JSON.parse(block.reading) as InlineNode).children ?? [], []);
  return all;
}

/** Whether runs `a` and `b` are the same character or atom under the same marks. */
function sameRun(a: Run, b: Run): boolean {
  return a[0] === b[0] && a[1] === b[1];
}

/** Whether `a` and `b` hold the same runs. */
function sameRuns(a: readonly Run[], b: readonly Run[]): boolean {
  return a.length === b.length && a.every((run, index) => sameRun(run, b[index]));
}

/** A hard break as a run records it (`runs`). */
const HARD_BREAK = JSON.stringify({ type: "break" });

/** Whether `run` is a blank at a split: a whitespace character or a hard break, which a split next
 *  to it inside marked words writes outside the mark, since GFM closes no mark after a blank and
 *  opens none before one. */
function blankRun([text]: Run): boolean {
  return /^\s$/u.test(text) || text === HARD_BREAK;
}

/** Whether a split may drop `run` at its cut: a space or a tab outside code, which CommonMark drops
 *  at the end of an item's words or at the start of the next item's. Any other whitespace stays,
 *  and a hard break and a code span's blanks are words of their own. */
function droppable([text, marks]: Run): boolean {
  return /^[ \t]$/.test(text) && !marks.split("+").includes("inlineCode");
}

/** Whether `left` and `rest`, the runs of the words a split leaves in the split item and writes in
 *  the new item, are `whole`, the runs of the paragraph it cut, but for the blanks at the cut
 *  (`blankRun`): there the split may drop spaces and tabs (`droppable`) and write the blanks it
 *  keeps outside their marks, in their order. Every other run keeps its character or atom and its
 *  marks. */
function keptAcross(whole: readonly Run[], left: readonly Run[], rest: readonly Run[]): boolean {
  const split = [...left, ...rest];
  if (sameRuns(whole, split)) return true;
  const cut = left.length;
  let head = 0;
  while (head < cut && head < whole.length && sameRun(whole[head], split[head])) head++;
  let tail = 0;
  while (
    tail < split.length - cut &&
    tail < whole.length - head &&
    sameRun(whole[whole.length - 1 - tail], split[split.length - 1 - tail])
  ) {
    tail++;
  }
  const lost = whole.slice(head, whole.length - tail);
  const kept = split.slice(head, split.length - tail);
  if (!lost.every(blankRun) || !kept.every(blankRun)) return false;
  let at = 0;
  for (const [text] of kept) {
    while (at < lost.length && lost[at][0] !== text) {
      if (!droppable(lost[at])) return false;
      at++;
    }
    if (at === lost.length) return false;
    at++;
  }
  return lost.slice(at).every(droppable);
}

/** Whether a split that leaves `html`, an HTML block, on a line of the split item and writes
 *  `rest` in the new item keeps `whole`, the runs of the paragraph it cut from where that line
 *  starts: the block holds the inline HTML tag or tags, and the blanks between them, that the
 *  paragraph held before the cut, and nothing else, as the editor's own Markdown stores such a
 *  line, and the rest are kept as across a split (`keptAcross`). */
function keptAfterTag(whole: readonly Run[], html: ReadBlock, rest: readonly Run[]): boolean {
  const { value } = JSON.parse(html.reading) as { readonly value: string };
  let held = "";
  for (const [index, [text, marks]] of whole.entries()) {
    const tag = text.startsWith('{"type":') ? (JSON.parse(text) as InlineNode) : undefined;
    if (marks !== "" || (tag?.type !== "html" && !/^[ \t]$/.test(text))) return false;
    held += tag?.value ?? text;
    if (tag !== undefined && held.trimStart() === value.trimEnd()) {
      return keptAcross(whole.slice(index + 1), [], rest);
    }
  }
  return false;
}

/** The marker a list's first item reads as, by what CommonMark reads of it: a bullet, or a number
 *  read as one and its delimiter. */
function listMarks(token: string | undefined): string | undefined {
  return token !== undefined && /^\d/.test(token)
    ? `${Number(token.slice(0, -1))}${token.at(-1)}`
    : token;
}

/** What every step of check 1 reads (`boxReadsIntent`): the text before the key and the form of
 *  its result (`written`), the box's reading of each (`before`, `after`), where each offset of
 *  `text` stands in `written` (`place`), the caret the form leaves, the blocks the intent names
 *  (`names`), the marker a lift writes for each item it moves, by where its marker starts
 *  (`markers`), and the blocks of `after` by identity (`form`, `blockImages`). */
interface CheckOne {
  readonly text: string;
  readonly written: string;
  readonly before: readonly ReadBlock[];
  readonly after: readonly ReadBlock[];
  readonly place: (offset: number) => number;
  readonly caret: number;
  readonly names: Named;
  readonly markers: ReadonlyMap<number, string | undefined>;
  readonly form: BlockImages;
}

/** What check 1 has matched so far, block by block of `before` (`boxReadsIntent`): the image in
 *  the form of each block (`images`), the blocks of the form already matched (`taken`), the blocks
 *  the intent takes away (`gone`), the images of the affected items (`affected`), each affected
 *  item's image with the task state the intent gives it (`tasks`), and the item a split adds: the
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

/** Check 1 on `block`, the item a split names, whose holder's image `expected` holds: the split
 *  item and the item the split adds are two items that read as it did, right in `expected`. In a
 *  split at the start, the old marker is the new empty item, before the split item, and the marker
 *  the key writes, `lead` characters past the start of the line of the caret, leads the split
 *  item; in any other split the new item stands after the split item. The split item keeps its
 *  task state, and the item the split adds takes an unchecked box where the intent asks for one
 *  and none otherwise. */
function matchSplitItem(
  check: CheckOne,
  matched: Matched,
  split: SplitIntent,
  block: ReadBlock,
  expected: ReadBlock | undefined
): Failure | undefined {
  const { before, caret, form, names, place, text, written } = check;
  const marker = lineStart(written, caret) + split.lead;
  const kept = split.start ? form.holders.get(marker) : form.image(block, expected);
  const fresh = form.holders.get(split.start ? place(block.at) : marker);
  if (kept === undefined || fresh === undefined || kept === fresh) {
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
  if (split.start ? fresh.at > kept.at : kept.at > fresh.at) {
    return failure(names.item, "the item the split adds stands on the wrong side", block);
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

/** The runs of the words the item a task's split adds holds after its box, out of `rest`, the runs
 *  of that item's first paragraph, where `whole` are the runs of the paragraph the split cuts;
 *  undefined where `rest` opens with no unchecked box. The new box takes the blanks that follow
 *  the split task's own box, which are no words, or one space or tab of its own. */
function wordsAfterNewBox(whole: readonly Run[], rest: readonly Run[]): readonly Run[] | undefined {
  const box = rest
    .slice(0, TASK_BOX_WIDTH)
    .map(([text, marks]) => `${text}${marks}`)
    .join("");
  if (box !== "[ ]") return undefined;
  const own = /^\[[ \txX]\]$/.test(
    whole
      .slice(0, TASK_BOX_WIDTH)
      .map(([text]) => text)
      .join("")
  );
  let blanks = 0;
  while (
    own &&
    /^[ \t]$/.test(whole[TASK_BOX_WIDTH + blanks]?.[0] ?? "") &&
    whole[TASK_BOX_WIDTH + blanks][1] === ""
  ) {
    blanks++;
  }
  const separator = whole.slice(TASK_BOX_WIDTH, TASK_BOX_WIDTH + blanks);
  const copied =
    blanks > 0 && sameRuns(rest.slice(TASK_BOX_WIDTH, TASK_BOX_WIDTH + blanks), separator);
  const one = /^[ \t]$/.test(rest[TASK_BOX_WIDTH]?.[0] ?? "") && rest[TASK_BOX_WIDTH][1] === "";
  return rest.slice(TASK_BOX_WIDTH + (copied ? blanks : one ? 1 : 0));
}

/** Check 1 on `block`, the paragraph a split cuts (`SplitIntent`). In a split at the start the
 *  split item keeps it whole, as its first block. In any other, its words with their marks, links
 *  and atoms stand across the split item and the item the split adds (`keptAcross`), a new item's
 *  unchecked box aside (`wordsAfterNewBox`), or the split leaves an inline HTML tag alone on the
 *  split item's line, or on a later line of the words right under those it keeps, as an HTML
 *  block (`keptAfterTag`). The new item's own words stand on lines before the first block that
 *  stood after the paragraph: a block the split moves into the new item, or a later one it would
 *  take in. They need not stand before where the paragraph's end goes, as a task's new box after
 *  blank lines does not. */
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
      !sameRuns(runs(first), runs(block)) ||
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
  const whole = runs(block);
  const restWords = rest === undefined ? [] : runs(rest);
  const restRuns = split.box ? wordsAfterNewBox(whole, restWords) : restWords;
  if (restRuns === undefined) {
    return failure(names.item, "the new item has no unchecked box", block);
  }
  const tagLine = left === undefined ? -1 : written.indexOf("\n", left.end) + 1;
  const tagged =
    left?.kind === "paragraph"
      ? after.find(
          (each) =>
            each.kind === "html" &&
            each.holder === left.holder &&
            !matched.taken.has(each) &&
            lineStart(written, each.at) === tagLine
        )
      : undefined;
  const leftRuns = left?.kind === block.kind ? runs(left) : undefined;
  const afterWords =
    leftRuns !== undefined &&
    tagged !== undefined &&
    sameRuns(whole.slice(0, leftRuns.length), leftRuns) &&
    keptAfterTag(whole.slice(leftRuns.length), tagged, restRuns);
  const keeps =
    left === undefined
      ? keptAcross(whole, [], restRuns)
      : left.kind === "html" && block.kind === "paragraph"
        ? keptAfterTag(whole, left, restRuns)
        : leftRuns !== undefined && (keptAcross(whole, leftRuns, restRuns) || afterWords);
  if (
    !keeps ||
    (left !== undefined && !take(matched, left)) ||
    (rest !== undefined && !take(matched, rest))
  ) {
    return failure(names.item, "the split paragraph's words are not kept", block);
  }
  if (afterWords && tagged !== undefined) take(matched, tagged);
  if (left !== undefined) matched.images.set(block, left);
  return undefined;
}

/** Check 1 on `block`, any block but the item a split names and the paragraph it cuts, whose
 *  holder's image `expected` holds: its image stands right in `expected` and matches no other
 *  block, and reads as it did, but for an item a lift moves, which reads as an item of the kind
 *  of the marker the intent names for it and has that marker, the paragraph of a box intent,
 *  which takes one space after the task's box and changes no other run, and the box of a lifted
 *  empty task, which may become unchecked. An affected item, one that `moves` into the new item
 *  or the item the intent names, holds the task state it held, or, for a box intent, the state of
 *  the box it spaces. */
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
  const reading = marker === undefined ? block.reading : `listItem ${/^\d/.test(marker)}`;
  const spaced = (whole: readonly Run[]): readonly Run[] => [
    ...whole.slice(0, TASK_BOX_WIDTH),
    [" ", ""],
    ...whole.slice(TASK_BOX_WIDTH),
  ];
  const relaxed =
    block === paragraph
      ? found.kind === block.kind && sameRuns(runs(found), spaced(runs(block)))
      : block === respelled && found.kind === "paragraph" && found.words === EMPTY_BOX;
  if (found.reading !== reading && !relaxed) return failure(item, "a block reads otherwise", block);
  if (marker !== undefined && markerToken(written, found.at) !== marker) {
    return failure(item, "a moved item's marker is not the one the intent names", block);
  }
  matched.images.set(block, found);
  if (moves || (block === item && intent.kind !== "remove")) matched.affected.push(found);
  if ((moves || block === item) && block.kind === "listItem") {
    const state =
      intent.kind === "box"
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

/** The split item and the item a split adds stand in one list, with no block between them, and
 *  the new empty item of a task's split at the start holds an unchecked box alone. Nothing to
 *  check where the intent is no split. */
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
  const [from, to] = split.start ? [fresh.at, kept.at] : [kept.at, fresh.at];
  if (
    after.some(
      (each) =>
        each.holder === kept.holder &&
        each !== kept &&
        each !== fresh &&
        each.at > from &&
        each.at < to
    )
  ) {
    return failure(names.item, "a block stands between the split item and the item the split adds");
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

/** Each affected item holds the task state GFM reads that the intent gives it (`tasks`), but no
 *  state is compared for a box alone where the intent gives one, which GFM reads as words
 *  (`boxAlone`). */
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
 *  each offset of `text` stands in `written`), never a marker that stays at an offset: in a split
 *  at the start, the old marker is the new empty item and the marker the key writes, `lead`
 *  characters past the start of the line of `caret`, the caret the form leaves, leads the split
 *  item (`matchSplitItem`). A block the intent moves goes where it says, one level only
 *  (`placements`), an item a lift moves with the marker the intent names for it (`MovedBlock`),
 *  so in the list of the item it goes beside (`movedBesideKept`). No block is dropped, duplicated
 *  or put where none stood (`noExtraBlock`). Each block the intent does not name keeps its kind,
 *  its words and its holder, which is compared as the image of the holder it had, never as a depth
 *  (`matchBlock`). Groups left in original lists stay intact and separate (`listsKept`). The
 *  paragraph a split cuts keeps its words (`matchSplitWords`). The new item stands right after the
 *  split item in its list, or the new empty item right before it (`splitItemsKept`), and the box of
 *  a lifted empty task may become unchecked. Each affected item holds the task state GFM reads that
 *  the intent gives it (`taskStatesKept`): its own, an unchecked box for a new item where the
 *  intent asks for one and none otherwise, and no state compared for a box alone, which GFM reads
 *  as words (`boxAlone`). Each list starts with the kind, delimiter and number the intent gives its
 *  first item (`listStartsKept`). Returns what check 2 compares (`read`, `comparedBlocks`); the
 *  first failure where the box reads anything else (`failed`). */
export function boxReadsIntent(
  text: string,
  written: string,
  before: readonly ReadBlock[],
  after: readonly ReadBlock[],
  place: (offset: number) => number,
  names: Named,
  caret: number
): BoxRead | { readonly kind: "failed"; readonly failure: Failure } {
  const { intent } = names;
  const split = intent.kind === "split" ? intent : undefined;
  const check: CheckOne = {
    after,
    before,
    caret,
    form: blockImages(written, after, place),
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
    listStartsKept(check, matched, split);
  return failed === undefined
    ? comparedBlocks(check, matched)
    : { failure: failed, kind: "failed" };
}
