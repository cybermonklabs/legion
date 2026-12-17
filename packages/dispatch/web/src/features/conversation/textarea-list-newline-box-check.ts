import { sourceLine } from "./textarea-list-box-reading";
import { editedText, placeAfter, type SourceEdit } from "./textarea-list-edits";
import {
  boxSpelledAt,
  lineColumn,
  markerAt,
  markerToken,
  newMarkerPadding,
  numberedMarker,
  opensWithBlockOpener,
  opensWithBox,
  quotedBlankLine,
  TASK_BOX_WIDTH,
  taskBoxState,
} from "./textarea-list-marker";
import { bytesKeptAcross } from "./textarea-list-newline-bytes";
import { caretPlaced } from "./textarea-list-newline-caret-check";
import type {
  Failure,
  FormReading,
  Named,
  Readings,
  SplitIntent,
} from "./textarea-list-newline-contract";
import {
  inlineRuns,
  keptAcross,
  keptAfterTag,
  type Run,
  runsBefore,
  sameRuns,
  UNMARKED,
  wordsAfterNewBox,
} from "./textarea-list-newline-runs";
import { opensItemContent } from "./textarea-list-place";
import {
  type BlockImages,
  blockImages,
  boxAlone,
  firstIn,
  movedReading,
  placements,
  type ReadBlock,
  sibling,
  taskState,
} from "./textarea-list-readback";
import { lineEndAt, lineStart, linesBetween } from "./textarea-list-reading";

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
 *  for the columns the split item's marker moves there, to `lead` characters into that line, or to
 *  the marker that line holds where the split keeps a task's box whose words open on the next line
 *  (`lead` negative): a footnote definition's first line takes the definition's indent in place of
 *  its label, which its later lines keep. A backslash the key puts in right at the block's start
 *  escapes it and moves no column. */
function moveOf({ before, edits, names, place, result, text }: ByteRule, block: ReadBlock): number {
  const { intent, item } = names;
  const split = intent.kind === "split" && block === item;
  const lead = split ? (firstIn(before, item) ?? item) : block;
  const at = place(lead.at) - escapesAt(edits, lead.at);
  const line = lineStart(result, at);
  const newMarker =
    split && intent.start && lead !== item
      ? intent.lead >= 0
        ? line + intent.lead
        : sourceLine(result, line).pieces.find((piece) => piece.kind === "list")?.start
      : undefined;
  const marker =
    newMarker === undefined ? 0 : lineColumn(result, newMarker) - lineColumn(text, item.at);
  const start = startColumn(result, at) - startColumn(text, lead.at) - marker;
  // A tab after an empty item's marker can take up the columns a move adds, so the column the
  // block starts at shows the move where its line's content column does not.
  return start !== 0
    ? start
    : sourceLine(result, line).contentColumn -
        sourceLine(text, lineStart(text, lead.at)).contentColumn -
        marker;
}

/** Whether the backslash that `edit` puts in at the content of a line of an affected block escapes
 *  what the key's escape pass escapes there: a character that can open block syntax
 *  (`opensWithBlockOpener`), but a task's box only where it opens an item's first paragraph at the
 *  item's first content before the key (`opensItemContent`), the one place GFM reads a task, and
 *  GFM reads it as one at the column the backslash takes, before a blank or the line's end
 *  (`opensWithBox`), as a move can make words a task's box. Whether the escaped character would
 *  open block syntax without it is left to check 1's readings. */
function escapesOpening(
  { before, edits, place, result, text }: ByteRule,
  edit: SourceEdit
): boolean {
  const escaped = text.slice(edit.start, lineEndAt(text, edit.start));
  // A backslash keeps a number words only after its digits, which `inPrefix` takes there.
  if (!boxSpelledAt(escaped, 0)) return opensWithBlockOpener(escaped, { digits: false });
  const words = before.find((block) => block.kind === "paragraph" && block.at === edit.start);
  const item = words?.holder;
  if (item?.kind !== "listItem" || firstIn(before, item) !== words) return false;
  if (!opensItemContent(text, item.at, edit.start)) return false;
  const box = place(edit.start);
  return opensWithBox(escaped, lineColumn(result, box - escapesAt(edits, edit.start)));
}

/** Whether `edit` changes `line`, a line of an affected block that the intent does not write, only
 *  in its columns before its content: by a backslash, after an ordered marker's number or before
 *  what the escape pass escapes (`escapesOpening`), or where it moves the line's content, or the
 *  first of what stands after it on a line that holds none, as an empty item's marker, as far as
 *  the innermost affected block that holds the line moves (`moveOf`). An edit with only blanks
 *  after it on such a line moves no column. */
function inPrefix(rule: ByteRule, edit: SourceEdit, line: number): boolean {
  const { affected, edits, place, result, text } = rule;
  const content = sourceLine(text, line).contentStart;
  const backslash = edit.start === edit.end && edit.text === "\\";
  const token = backslash ? markerToken(text, content) : undefined;
  // The editor's writer escapes an ordered marker's `.` or `)` after its number, as `1\)`.
  const delimiter =
    token !== undefined && numberedMarker(token) && edit.start === content + token.length - 1;
  if (edit.start < line || (edit.end > content && !delimiter)) return false;
  const innermost = affected
    .filter((block) => lineStart(text, block.at) <= line && line <= lineStart(text, block.end))
    .reduce<ReadBlock | undefined>(
      (inner, block) => (inner === undefined || block.at > inner.at ? block : inner),
      undefined
    );
  if (innermost === undefined) return false;
  if (backslash) return delimiter || (edit.start === content && escapesOpening(rule, edit));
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
 *  puts in after the emptied line (`blankLines`), as the key writes one there (`quotedBlankLine`),
 *  or the bullet a split whose emptied marker line would read as a thematic break gives an item of
 *  its list in place of the marker's one byte. */
function namedEdit({ before, names, text }: ByteRule, edit: SourceEdit): boolean {
  const { intent, item } = names;
  if (intent.kind === "remove") {
    const start = lineStart(text, item.at);
    const blankAfter = text.indexOf("\n", item.at) + 1;
    const head = markerAt(text, item.at);
    return (
      edit.start === edit.end &&
      edit.start === blankAfter &&
      intent.blankLines.includes(edit.start) &&
      head !== undefined &&
      edit.text === quotedBlankLine(text, start, head)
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
 *  as that block's first line; and by a backslash put in before what can open block syntax, after
 *  an ordered marker's number or before a task's box that opens an item's words where GFM reads it
 *  at that column (`escapesOpening`), as the editor's writer escapes a line that would read
 *  otherwise once the key moves the lines around it. Where a block a split moves into the new item
 *  lands, its first line, and whether a backslash before what can open block syntax is needed
 *  there, are not bytes this check judges: check 1's readings judge them, so a block one column
 *  further, or left where it stood, passes where both readings read it as the key's plan does.
 *  The intent's own blank line after a removal and bullets (`namedEdit`), with `before`, the box's
 *  reading of `text`, are allowed too. The blank lines of the forms after the plain form are blank
 *  by construction. The words of the paragraph a split cuts keep their bytes by a rule of their
 *  own (`matchSplitWords`). Literal code and HTML inside the affected items keep their values by
 *  check 1's readings, which leave out the columns a list key writes. */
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

/** The marker a list's first item reads as, by what CommonMark reads of it: a bullet, or a number
 *  read as one and its delimiter. */
function listMarks(token: string | undefined): string | undefined {
  return token !== undefined && numberedMarker(token)
    ? `${Number(token.slice(0, -1))}${token.at(-1)}`
    : token;
}

/** What every step of check 1 reads (`boxReadsIntent`): the form (`FormReading`), the marker a
 *  lift writes for each item it moves, by where its marker starts (`markers`), and the blocks of
 *  `after` by identity (`form`, `blockImages`). */
interface CheckOne extends FormReading {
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

/** Whether the marker that a form writes at `at` in `written` for `split` takes the columns of
 *  blanks after it that the key writes there (`newMarkerPadding`) after a marker of the list of
 *  `item`, the split item, as `text`, the text before the key, reads it: its line holds words where
 *  anything stands past those blanks, but for a split that leaves the new marker line no words. */
function paddedAsKey(
  text: string,
  written: string,
  split: SplitIntent,
  item: ReadBlock,
  at: number
): boolean {
  const token = markerToken(written, at);
  if (token === undefined) return false;
  const tokenEnd = at + token.length;
  const lineEnd = lineEndAt(written, tokenEnd);
  const words = written.slice(tokenEnd, lineEnd).search(/[^ \t]/);
  const holdsWords = !split.bare && words !== -1;
  // The split item's marker is read only where its width counts: reading the text before the key
  // again can cost a parse once the forms' readings have taken its place in the cache.
  const head = holdsWords ? markerAt(text, item.at) : { width: 0 };
  if (head === undefined) return false;
  const blanksEnd = words === -1 ? lineEnd : tokenEnd + words;
  const padding = lineColumn(written, blanksEnd) - lineColumn(written, tokenEnd);
  return padding === newMarkerPadding(head, token, holdsWords);
}

/** Check 1 on `block`, the item a split names, whose holder's image `expected` holds: the split
 *  item and the item the split adds are two items that read as it did, right in `expected`, found
 *  by the intent, not by the caret. In a split at the start, the old marker is the new empty item
 *  and the split item is the block right after it, led by the marker the key writes; in any other
 *  split the new item, whose marker is the one the key writes, is the block right after the split
 *  item. That marker stands `lead` characters past the start of its line, the line of the caret
 *  the form leaves, after quotes and blanks alone, where `lead` is not negative, or the plan errs
 *  (`misplaced`). Its bytes are judged first, as a marker written off its lead can leave its
 *  holder, where no item would match it, while a marker the readers do not read as an item at all
 *  is no error of the plan. On a new marker line with no words and on the one that leads the split
 *  item at its start, a kept box's whose words open below included, the plan errs too where that
 *  marker takes other columns of blanks after it than the key writes there (`paddedAsKey`). The
 *  split item keeps its task state, and the item the split adds takes an unchecked box where the
 *  intent asks for one and none otherwise. */
function matchSplitItem(
  check: CheckOne,
  matched: Matched,
  split: SplitIntent,
  block: ReadBlock,
  expected: ReadBlock | undefined
): Failure | undefined {
  const { after, before, caret, form, names, text, written } = check;
  const reason = "the marker the key writes stands elsewhere than its lead";
  const line = lineStart(written, caret);
  const leadAt = line + split.lead;
  if (
    split.lead >= 0 &&
    (!/^[ \t>]*$/.test(written.slice(line, leadAt)) || markerToken(written, leadAt) === undefined)
  ) {
    return { ...failure(names.item, reason, block), misplaced: true };
  }
  const placed = form.image(block, expected);
  const next = placed === undefined ? undefined : sibling(after, placed, 1);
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
    return { ...failure(names.item, reason, block), misplaced: true };
  }
  if ((split.bare || split.start) && !paddedAsKey(text, written, split, names.item, marker.at)) {
    const padded = "the marker the key writes is padded otherwise than its item";
    return { ...failure(names.item, padded, block), misplaced: true };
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

/** The runs of the words of `block`, a paragraph or a heading of either reading check 1 reads, from
 *  its node in the box's reading (`inlineRuns`); none for any other block. */
function wordsOf(check: CheckOne, block: ReadBlock): Run[] {
  const node = check.leafOf(block);
  return node?.type === "paragraph" || node?.type === "heading" ? inlineRuns(node.children) : [];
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

/** Whether a split that cuts `block` at `cut` keeps its bytes in `left`, the split item's block on
 *  its first line, and `rest`, the new item's words, past the unchecked box the new item takes
 *  where `box` (`bytesKeptAcross`); a block other than a paragraph is not judged here. */
function splitBytesKept(
  check: CheckOne,
  block: ReadBlock,
  cut: number,
  left: ReadBlock | undefined,
  rest: ReadBlock | undefined,
  box: boolean
): boolean {
  const node = check.leafOf(block);
  if (node?.type !== "paragraph") return true;
  const span = (each: ReadBlock | undefined) => {
    if (each === undefined) return undefined;
    const leaf = check.leafOf(each);
    const words = leaf?.type === "paragraph" ? leaf.children : [];
    return { span: [each.at, each.end] as const, words };
  };
  return bytesKeptAcross({
    box,
    cut,
    left: span(left),
    nodes: node.children,
    rest: span(rest),
    text: check.text,
    words: [block.at, block.end],
    written: check.written,
  });
}

/** Check 1 on `block`, the paragraph a split cuts (`SplitIntent`). In a split at the start the
 *  split item keeps it whole, as its first block. In any other, its words with their marks, links
 *  and atoms stand across the split item and the item the split adds, those before the intent's
 *  `cut` in the split item and the others in the new item, a new item's unchecked box aside
 *  (`wordsAfterNewBox`, `splitWordsKept`). In either, its bytes stand as they did but for what the
 *  split writes at its cut and what GFM's reading asks it to change there (`splitBytesKept`), but
 *  where the split leaves an inline HTML tag alone on a line, which GFM reads as an HTML block
 *  there, and the readings alone judge it. The new item's own words stand on lines before the
 *  first block that stood after the paragraph: a block the split moves into the new item, or a
 *  later one it would take in. They need not stand before where the paragraph's end goes, as a
 *  task's new box after blank lines does not. */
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
      !sameRuns(wordsOf(check, first), wordsOf(check, block)) ||
      !splitBytesKept(check, block, block.at, undefined, first, false) ||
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
  const tag = tagged !== undefined || (left !== undefined && left.kind !== block.kind);
  if (!tag && !splitBytesKept(check, block, split.cut, left, rest, split.box)) {
    return failure(names.item, "the split paragraph's bytes are not kept", block);
  }
  if (tagged !== undefined) take(matched, tagged);
  if (left !== undefined) matched.images.set(block, left);
  return undefined;
}

/** Check 1 on `block`, any block but the item a split names and the paragraph it cuts, whose
 *  holder's image `expected` holds: its image stands right in `expected` and matches no other
 *  block, and reads as it did, but for an item a lift moves, which reads as an item of the kind
 *  of the marker the intent names for it and has that marker, the paragraph of a box intent,
 *  which takes one space after the task's box and changes no other run, and the box of a lifted
 *  empty task, which may become unchecked. An affected item, one that `moves` into the new item or
 *  the item the intent names, is one of the items whose images check 2 compares. Every item holds
 *  the task state it held, or, for the item of a box intent, the state of the box it spaces. */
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
    { character: " ", code: false, key: "", kind: "character", marks: UNMARKED, strikes: 0 },
    ...whole.slice(TASK_BOX_WIDTH),
  ];
  const relaxed =
    block === paragraph
      ? found.kind === block.kind && sameRuns(wordsOf(check, found), spaced(wordsOf(check, block)))
      : block === respelled && found.kind === "paragraph" && found.words === EMPTY_BOX;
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
 *  where the intent gives one, which GFM reads as words (`boxAlone`). A task whose `[\t]` box the
 *  form keeps as it stood, on a line it moves to a column where GFM reads the box as words, fails
 *  as `keptTabBox`. */
function taskStatesKept(check: CheckOne, matched: Matched): Failure | undefined {
  const { after, names, written } = check;
  for (const [image, state] of matched.tasks) {
    const first = firstIn(after, image);
    if (state !== undefined && boxAlone(written, first)) continue;
    const now = taskState(written, first);
    if (now !== state) {
      const keptTabBox =
        state !== undefined &&
        now === undefined &&
        first !== undefined &&
        written.startsWith("[\t]", first.at);
      const reason = `an item's task state is not the intent's: the listItem at ${image.at}`;
      return keptTabBox
        ? { ...failure(names.item, reason), keptTabBox }
        : failure(names.item, reason);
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
    const prior = sibling(after, block, -1);
    if (prior !== undefined) compared.add(prior);
  }
  if (intent.kind === "remove") {
    const kept = sibling(before, item, -1);
    const image = kept === undefined ? undefined : matched.images.get(kept);
    if (image !== undefined) compared.add(image);
  }
  const priors = new Set([...compared].filter((block) => !matched.affected.includes(block)));
  const home = item.holder === undefined ? undefined : matched.images.get(item.holder);
  return { compared: [...compared], gone: matched.gone, home, kind: "read", priors };
}

/** Whether a removal of `item` writes words or a block on a line it writes, from the start of its
 *  marker's line to the start of the line after it, the blank lines it puts there included: the
 *  removal leaves those lines its holders' prefix and blanks alone, so the only blocks that start
 *  there are those that stood before its marker on its line, the items, quote and definition that
 *  hold it, and no words that start above them go on there, as a lazy line or an underline that
 *  joins the words above would. */
function removalWritesBlock(
  { after, before, form, place, text, written }: CheckOne,
  item: ReadBlock
): boolean {
  const start = lineStart(text, item.at);
  const next = lineEndAt(text, item.at) + 1;
  const from = start === 0 ? 0 : place(start - 1) + 1;
  const to = next > text.length ? written.length : place(next);
  const holders = before.filter(
    (block) => block.at < item.at && lineStart(text, block.at) === start
  );
  return after.some((block) =>
    block.at < from
      ? (block.kind === "paragraph" || block.kind === "heading") && block.end > from
      : block.at < to &&
        !holders.some((holder) =>
          holder.kind === "blockquote"
            ? block.kind === "blockquote"
            : form.startsAt(holder) === block
        )
  );
}

/** Check 1 on each block of `before` in order, as the intent places it (`placements`): a block the
 *  intent takes away stands nowhere in the form, and any other block's holder has an image, which
 *  holds that block's image, as the item a split names (`matchSplitItem`), the paragraph it cuts
 *  (`matchSplitWords`) or any other block (`matchBlock`) has it. A removal writes no words or
 *  block on the lines it writes (`removalWritesBlock`), or the plan errs (`misplaced`), whatever
 *  else fails: that is judged first, as such words can change the blocks before the item, and a
 *  block they write can stand where the item stood. The first failure, or none. */
function matchPlacements(
  check: CheckOne,
  matched: Matched,
  split: SplitIntent | undefined
): Failure | undefined {
  const { intent, into, item, moved, paragraph } = check.names;
  if (intent.kind === "remove" && removalWritesBlock(check, item)) {
    const reason = "a block stands on a line the removal writes";
    return { ...failure(item, reason, item), misplaced: true };
  }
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
 *  item's list (`splitItemsKept`), and the box of a lifted empty task may become unchecked. The
 *  caret, `caret`, stands where the intent puts it (`caretPlaced`), judged before task states, so
 *  a task's kept `[\t]` box, which changes nothing, hides no misplaced caret. Each item holds the
 *  task state GFM reads that the intent gives it (`taskStatesKept`): its own, the box's for the
 *  item of a box intent, an unchecked box for a new item where the intent asks for one and none
 *  otherwise, and no state compared for a box alone, which GFM reads as words (`boxAlone`). Each
 *  list starts with the kind, delimiter and number the intent gives its first item
 *  (`listStartsKept`). Returns what check 2 compares (`read`, `comparedBlocks`); the first failure
 *  where the box reads anything else (`failed`). */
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
    caretPlaced({ ...check, added: matched.added, kept: matched.images.get(names.item) }) ??
    taskStatesKept(check, matched) ??
    listStartsKept(check, matched, split);
  return failed === undefined
    ? comparedBlocks(check, matched)
    : { failure: failed, kind: "failed" };
}
