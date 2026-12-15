import { joinEdits } from "./textarea-list-move";
import {
  blockImages,
  type Destination,
  destinationsOf,
  editedText,
  identities,
  keepsTypedBlocks,
  type MovedBlock,
  outline,
  placeAfter,
  placements,
  type ReadBlock,
} from "./textarea-list-readback";
import {
  type Block,
  boxBlocks,
  emptyItemChain,
  endsBreakRun,
  holdsWords,
  isEmptyItemChain,
  lineEndAt,
  lineStart,
  lineView,
  type NewlineEdit,
  quoteCounts,
  quotedBlankLine,
  quotesAt,
  readerBlocks,
  type SourceEdit,
  sourceLine,
} from "./textarea-list-source";
import { listTypingEdit } from "./textarea-list-typing";

/**
 * The newline key's one edit contract: what the key means to do (`NewlineIntent`), named from the
 * box's reading of the text before the key, and the one check that each result of the key passes
 * before the key writes it (`checkedNewline`). The plain form of each result is planned in
 * `textarea-list-newline.ts`. Reading the source is `textarea-list-source.ts`'s, and the blocks a
 * reading holds (`outline`), where each block of the text before the key stands in a form
 * (`blockImages`, `placements`) and the read-back of typed words (`keepsTypedBlocks`) are
 * `textarea-list-readback.ts`'s, which Tab's read-back shares.
 *
 * Words used below: the box's reading is `boxBlocks`, Dispatch's reading is `readerBlocks`. A
 * difference-(2) line is a line of list markers alone that the box reads as a chain of empty items
 * right under an item's words, where Dispatch's reading reads the markers as words or as a
 * heading's underline (`isEmptyItemChain`). A difference-(2) run is such a line and the empty
 * items the box reads under it on lines of their own, down to the first item with words.
 */

/** What the newline key means to do. Offsets are those of the text before the key.
 *
 *  - `split`: a split of the item whose marker starts at `item`. At the end of one of its own
 *    paragraphs or inside one (`start` false), the new item goes right after it, in the same
 *    list, and takes what follows the caret in that paragraph, `words` being where the paragraph
 *    starts, and every block the item holds after it. At the start of its first paragraph, or on
 *    an empty item that holds blocks (`start` true), a new empty item goes right before it, and
 *    the split item keeps its words, its task state and everything it holds; there the old marker
 *    becomes the new empty item and the marker the key writes leads the split item. `words` is
 *    undefined where the item opens with no paragraph. `box` is whether the item the key adds takes
 *    an unchecked box, and `bare` whether the new item's marker line holds no words of its own, at
 *    the end of the words or of a line inside them. The marker the key writes stands `lead`
 *    characters past the start of the line of the caret the plain form leaves, or before that
 *    start where `lead` is negative: at the start of a task's words that open on the line after
 *    its kept box, the caret ends on that line, under the marker (`keptBox` in
 *    `textarea-list-newline.ts`).
 *  - `lift`: the item whose marker starts at `item` moves out one level, as Shift+Tab moves it,
 *    with the blocks `moved` names (`itemLiftPlan` in `textarea-list-move.ts`).
 *  - `remove`: the marker of the empty item whose marker starts at `item` goes, and its line is
 *    left a paragraph line of its parent or the end of the list.
 *  - `box`: the item whose first paragraph starts at `words` with a task's box and words right
 *    after it becomes the task the box asks for, with a space after the box. */
export type NewlineIntent =
  | {
      readonly kind: "split";
      readonly start: boolean;
      readonly item: number;
      readonly words: number | undefined;
      readonly box: boolean;
      readonly bare: boolean;
      readonly lead: number;
    }
  | { readonly kind: "lift"; readonly item: number; readonly moved: readonly MovedBlock[] }
  | { readonly kind: "remove"; readonly item: number }
  | { readonly kind: "box"; readonly words: number };

/** The plain form of a result of the newline key: what it means to do (`intent`), its edits of the
 *  text before the key, in order of `start` and apart, and the caret it leaves. Where it joins a
 *  sublist's first marker onto its new marker line, `ownLine` holds the edits and caret of the
 *  form that puts the new marker on a line of its own above that sublist instead. */
export interface NewlinePlan {
  readonly intent: NewlineIntent;
  readonly edits: readonly SourceEdit[];
  readonly caret: number;
  readonly ownLine?: { readonly edits: readonly SourceEdit[]; readonly caret: number };
}

/** A word typed at the caret the newline key leaves: letters alone, so it opens no syntax of its
 *  own. */
export const TYPED_WORD = "Zed";

/** The words of a task's empty box, `[ ]`, as a reading holds words (`ReadBlock`): with no blank. */
const EMPTY_BOX = "[]";

/** The blocks of a text as the box (`box`) and as Dispatch (`raw`) read it. */
interface Readings {
  readonly box: readonly ReadBlock[];
  readonly raw: readonly ReadBlock[];
}

/** Both readings of `text`, from the one reading of the text the source keeps for both. */
function readings(text: string): Readings | undefined {
  const box = outline(text, boxBlocks(text));
  const raw = outline(text, readerBlocks(text));
  return box === undefined || raw === undefined ? undefined : { box, raw };
}

/** The block right before `block` in its holder among `blocks`, a reading's; undefined where it
 *  stands first there. Check 2 compares it with each block the intent names. */
function previousSibling(blocks: readonly ReadBlock[], block: ReadBlock): ReadBlock | undefined {
  const siblings = blocks.filter((each) => each.holder === block.holder);
  return siblings[siblings.indexOf(block) - 1];
}

/** The task state GFM reads for an item whose first block a reading reads as `first` in `text`:
 *  `x` for a checked box and a space for an unchecked one, where that block is a paragraph that
 *  opens with the box and holds words after it (`gfmTaskListItem`); none for a heading, which
 *  holds no task, and for any other block. */
function taskState(text: string, first: ReadBlock | undefined): string | undefined {
  if (first?.kind !== "paragraph") return undefined;
  const box = /^\[([ \txX])\](?:[ \t]*\r?\n|[ \t]+[^ \t\r\n])/.exec(
    text.slice(first.at, first.end)
  );
  return box === null ? undefined : box[1].toLowerCase() === "x" ? "x" : " ";
}

/** Whether `first`, an item's first block in a reading, holds a task's box alone: R7's differences
 *  (1) and (3) for an empty task, whose task state check 2 does not compare, as both readings read
 *  its box as words until words follow. */
function boxAlone(first: ReadBlock | undefined): boolean {
  return /^\[[xX]?\]$/.test(first?.words ?? "");
}

/** The blocks of the box's reading of the text before the key that the intent names: the item it
 *  splits, lifts or removes the marker of, or whose box it spaces (`item`); the paragraph the
 *  caret stands in (`paragraph`); the blocks a split moves into the new item (`into`); where a
 *  lift or a removal puts blocks (`moved`); and the box of a lifted empty task, which the lift
 *  writes unchecked (`respelled`). */
interface Named {
  readonly intent: NewlineIntent;
  readonly item: ReadBlock;
  readonly paragraph: ReadBlock | undefined;
  readonly into: ReadonlySet<ReadBlock>;
  readonly moved: ReadonlyMap<ReadBlock, Destination>;
  readonly respelled: ReadBlock | undefined;
}

/** The blocks of `before`, the box's reading of the text before the key, that `intent` names;
 *  undefined where `before` holds none of them. */
function named(before: readonly ReadBlock[], intent: NewlineIntent): Named | undefined {
  const itemAt = intent.kind === "box" ? undefined : intent.item;
  const wordsAt = intent.kind === "split" || intent.kind === "box" ? intent.words : undefined;
  const paragraph =
    wordsAt === undefined
      ? undefined
      : before.find((block) => !block.holds && block.at === wordsAt);
  const item =
    itemAt === undefined
      ? paragraph?.holder
      : before.find((block) => block.holds && block.at === itemAt);
  if (item === undefined || (wordsAt !== undefined && paragraph === undefined)) return undefined;
  let moved = new Map<ReadBlock, Destination>();
  let into: readonly ReadBlock[] = [];
  let respelled: ReadBlock | undefined;
  if (intent.kind === "split" && !intent.start) {
    if (paragraph === undefined) return undefined;
    into = before.filter((block) => block.holder === item && block.at > paragraph.at);
  } else if (intent.kind === "lift") {
    const destinations = destinationsOf(before, intent.moved);
    if (destinations === undefined) return undefined;
    moved = destinations;
    respelled = before.find(
      (block) =>
        block.holder === item && block.kind === "paragraph" && /^\[[xX]?\]$/.test(block.words ?? "")
    );
  } else if (intent.kind === "remove") {
    moved.set(item, { kind: "gone" });
  }
  return { intent, into: new Set(into), item, moved, paragraph, respelled };
}

/** Why a form fails the contract: the check it fails, 1 to 4, what failed there, and whether it
 *  changes a block that stood after the named item, outside it (row X1). A preceding failure can
 *  be reported while the later-block comparison still finds such a change. */
interface Failure {
  readonly check: number;
  readonly reason: string;
  readonly later: boolean;
}

/** Check 1, its bytes: whether each of `edits`, the plain form's edits of `text`, writes only lines
 *  of the affected items the intent `names` holds, the item it names, the blocks a split moves into
 *  the new item and those a lift moves. A removal's plain form, its only form, also puts in blank
 *  lines, inside their quotes, at the start of a line; the blank lines of forms 2 to 4 are blank by
 *  construction. Each item of `respelled`, the list whose emptied marker line would read as a
 *  thematic break (`emptiesToBreak`), may take the other bullet, `-` and `*` swapped, and no other
 *  byte of its line changes, as the plan writes it there (`emptiedLine` in
 *  `textarea-list-newline.ts`). Literal code and HTML inside the affected items keep their values
 *  by check 1's readings, which leave out the columns R2 and R7 write. */
function keepsOtherLines(
  text: string,
  edits: readonly SourceEdit[],
  names: Named,
  respelled: readonly ReadBlock[]
): Failure | undefined {
  const affected = [names.item, ...names.into, ...names.moved.keys()];
  const from = Math.min(...affected.map((block) => lineStart(text, block.at)));
  const to = Math.max(...affected.map((block) => lineEndAt(text, block.end)));
  const blankLine = (edit: SourceEdit) =>
    names.intent.kind === "remove" &&
    edit.start === edit.end &&
    lineStart(text, edit.start) === edit.start &&
    /^(?:[ \t>]*\n)+$/.test(edit.text);
  const bullet = (edit: SourceEdit) =>
    edit.end === edit.start + 1 &&
    respelled.some((block) => block.at === edit.start) &&
    /^(?:-\*|\*-)$/.test(`${text[edit.start]}${edit.text}`);
  const outside = edits.find(
    (edit) => (edit.start < from || edit.end > to) && !blankLine(edit) && !bullet(edit)
  );
  return outside === undefined
    ? undefined
    : {
        check: 1,
        later: false,
        reason: `an edit of ${outside.start}..${outside.end} writes outside the affected items`,
      };
}

/** Whether the marker line of `item`, which a split at its start leaves at `at` in `plain`, the
 *  plain form, with nothing after that marker, would read as a thematic break: in `text`, the
 *  item's marker ends three or more markers of one bullet on its line (`endsBreakRun`), as in
 *  `- - - ` or `* - - - `. */
function emptiesToBreak(text: string, plain: string, item: ReadBlock, at: number): boolean {
  return /^[ \t]*$/.test(plain.slice(at + 1, lineEndAt(plain, at))) && endsBreakRun(text, item.at);
}

/** Check 1: whether `after`, the box's reading of `written`, a form of the result, is the intent
 *  `names` holds, matched to `before`, the box's reading of the text before the key, by identity
 *  (`blockImages`). Identity follows the operation's lineage (`place`, where each offset of the
 *  text before the key stands in `written`), never a marker that stays at an offset: in a split at
 *  the start, the old marker is the new empty item and the marker the key writes, `lead`
 *  characters past the start of the line of `caret`, the caret the form leaves, leads the split
 *  item. A block the intent
 *  moves goes where it says, one level only (`placements`).
 *  No block is dropped, duplicated or put where none stood. Each block the intent does not name
 *  keeps its kind, its words and its holder, which is compared as the image of the holder it had,
 *  never as a depth. Groups left in original lists stay intact and separate, except that a lift
 *  may split its destination list at the transferred item. That item may join the destination
 *  list. The paragraph a split cuts keeps its words across the split item and the new item, a new
 *  item's unchecked box aside. The new item stands right after the split item
 *  in its list, or the new empty item right before it, and the box of a lifted empty task may
 *  become unchecked. Returns the blocks of `after` check 2 compares, those the intent names and
 *  the block right before each in its holder, which alone are `priors`, and the blocks of
 *  `before` the intent takes away; the failure where the box reads anything else. */
function boxReadsIntent(
  written: string,
  before: readonly ReadBlock[],
  after: readonly ReadBlock[],
  place: (offset: number) => number,
  names: Named,
  caret: number
):
  | {
      readonly compared: readonly ReadBlock[];
      readonly gone: ReadonlySet<ReadBlock>;
      readonly priors: ReadonlySet<ReadBlock>;
    }
  | Failure {
  const { holders, image: imageOf, leaves, startsAt } = blockImages(written, after, place);
  const { intent, into, item, moved, paragraph, respelled } = names;
  const fail = (reason: string, block?: ReadBlock): Failure => ({
    check: 1,
    later: block !== undefined && block.at >= item.end,
    reason: block === undefined ? reason : `${reason}: the ${block.kind} at ${block.at}`,
  });
  const split = intent.kind === "split" ? intent : undefined;
  const images = new Map<ReadBlock, ReadBlock>();
  const taken = new Set<ReadBlock>();
  const gone = new Set<ReadBlock>();
  const affected: ReadBlock[] = [];
  const take = (block: ReadBlock) => {
    if (taken.has(block)) return false;
    taken.add(block);
    return true;
  };
  // The item a split adds: the new item, or the new empty item before the split item.
  let added: ReadBlock | undefined;
  for (const placed of placements(before, moved)) {
    const { block } = placed;
    if (placed.kind === "gone") {
      if (startsAt(block) !== undefined) {
        return fail("a block the intent takes away stands", block);
      }
      gone.add(block);
      continue;
    }
    if (placed.kind === "fault") return fail(placed.fault, block);
    const { holder } = placed;
    const moves = into.has(block);
    const expected = moves ? added : holder === undefined ? undefined : images.get(holder);
    if ((moves || holder !== undefined) && expected === undefined) {
      return fail("a block's holder stands nowhere", block);
    }
    if (split !== undefined && block === item) {
      const marker = lineStart(written, caret) + split.lead;
      const kept = split.start ? holders.get(marker) : imageOf(block, expected);
      const fresh = holders.get(split.start ? place(block.at) : marker);
      if (kept === undefined || fresh === undefined || kept === fresh) {
        return fail("the split item and the item the split adds are not two items", block);
      }
      for (const each of [kept, fresh]) {
        if (each.reading !== block.reading || each.holder !== expected || !take(each)) {
          return fail("the split item or the item the split adds stands elsewhere", block);
        }
      }
      if (split.start ? fresh.at > kept.at : kept.at > fresh.at) {
        return fail("the item the split adds stands on the wrong side", block);
      }
      images.set(block, kept);
      added = fresh;
      affected.push(kept, fresh);
      continue;
    }
    if (split !== undefined && block === paragraph) {
      const kept = images.get(item);
      if (kept === undefined || added === undefined) {
        return fail("the split paragraph's item stands nowhere", block);
      }
      if (split.start) {
        const first = after.find((each) => each.holder === kept);
        if (
          first === undefined ||
          first.kind !== block.kind ||
          first.words !== block.words ||
          !take(first)
        ) {
          return fail("the split item does not keep its words", block);
        }
        images.set(block, first);
        continue;
      }
      const own = leaves.get(lineStart(written, place(block.at)));
      const left = own !== undefined && own.holder === kept && !taken.has(own) ? own : undefined;
      const fresh = added;
      // The new item's own words stand on lines before the first block that stood after the
      // paragraph: a block the split moves into the new item, or a later one it would take in.
      // They need not stand before where the paragraph's end goes, as a task's new box after
      // blank lines does not.
      const next = before.find((each) => each.at >= block.end);
      const bound = next === undefined ? Infinity : lineStart(written, place(next.at));
      const rest = after.find(
        (each) => each.holder === fresh && lineStart(written, each.at) < bound
      );
      if (rest !== undefined && rest.kind !== "paragraph") {
        return fail("the new item opens with another block than words", block);
      }
      let restWords = rest?.words ?? "";
      if (split.box) {
        if (!restWords.startsWith(EMPTY_BOX)) {
          return fail("the new item has no unchecked box", block);
        }
        restWords = restWords.slice(EMPTY_BOX.length);
      }
      if (
        (left !== undefined && (left.kind !== block.kind || !take(left))) ||
        (rest !== undefined && !take(rest)) ||
        `${left?.words ?? ""}${restWords}` !== block.words
      ) {
        return fail("the split paragraph's words are not kept", block);
      }
      if (left !== undefined) images.set(block, left);
      continue;
    }
    const found = imageOf(block, expected);
    if (found === undefined) return fail("a block stands nowhere", block);
    if (found.holder !== expected) return fail("a block stands in another holder", block);
    if (!take(found)) return fail("two blocks stand as one", block);
    const relaxed =
      block === paragraph
        ? found.kind === block.kind && found.words === block.words
        : block === respelled && found.kind === "paragraph" && found.words === EMPTY_BOX;
    if (found.reading !== block.reading && !relaxed) return fail("a block reads otherwise", block);
    images.set(block, found);
    if (moves || (block === item && intent.kind !== "remove")) affected.push(found);
  }
  // Each list of `before` stands as one list of the form, and no two lists as one, so a form that
  // splits a list or joins it to the list next to it, as a change of its bullet can, reads another
  // intent though every item keeps its holder. An item a lift moves leaves its list by intent, and
  // goes right after the item it goes beside, in that item's list, as Shift+Tab puts it: with a
  // bullet of its own it parts that list there (`cuts`), and the items before it and those after
  // it each stay one list, apart or together.
  const cuts = new Map<number, number>();
  for (const [block, to] of moved) {
    if (to.kind !== "beside") continue;
    const other = before.find((each) => each.holds && each.at === to.item);
    if (other?.list !== undefined) cuts.set(other.list, block.at);
  }
  const lists = new Map<string, number>();
  const owners = new Map<number, number>();
  for (const block of before) {
    const image = images.get(block);
    if (block.list === undefined || image === undefined || moved.has(block)) continue;
    if (image.list === undefined) return fail("an item stands in no list", block);
    const cut = cuts.get(block.list);
    const part = `${block.list}${cut !== undefined && block.at > cut ? " after" : ""}`;
    const list = lists.get(part);
    if (list !== undefined && list !== image.list) {
      return fail("the items of one list stand in two lists", block);
    }
    const owner = owners.get(image.list);
    if (owner !== undefined && owner !== block.list) return fail("two lists stand as one", block);
    lists.set(part, image.list);
    owners.set(image.list, block.list);
  }
  if (split !== undefined) {
    const kept = images.get(item);
    const fresh = added;
    if (kept === undefined || fresh === undefined) return fail("the split item stands nowhere");
    if (split.start && split.box) {
      const box = after.find((each) => each.holder === fresh);
      if (box?.kind !== "paragraph" || box.words !== EMPTY_BOX || !take(box)) {
        return fail("the new empty item has no unchecked box");
      }
    }
    if (fresh.list !== kept.list) return fail("the item the split adds stands in another list");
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
      return fail("a block stands between the split item and the item the split adds");
    }
  }
  const extra = after.find((block) => !taken.has(block));
  if (extra !== undefined) {
    return fail(`a block stands where none stood: the ${extra.kind} at ${extra.at} of the form`);
  }
  const compared = new Set<ReadBlock>();
  for (const block of affected) {
    compared.add(block);
    const prior = previousSibling(after, block);
    if (prior !== undefined) compared.add(prior);
  }
  if (intent.kind === "remove") {
    const kept = previousSibling(before, item);
    const image = kept === undefined ? undefined : images.get(kept);
    if (image !== undefined) compared.add(image);
  }
  const priors = new Set([...compared].filter((block) => !affected.includes(block)));
  return { compared: [...compared], gone, priors };
}

/** Whether Dispatch's reading of `written`, which `edits` write from `text`, absorbs into `kept`,
 *  its paragraph or setext heading where the box, reading `written` as `box`, reads the paragraph
 *  `own`, only what it absorbed before the key, as check 2 allows: both start at the same
 *  place, and `kept` goes on past `own` over a contiguous run of whole lines, from the start of the
 *  first to the line break that ends the last, trailing blanks included, that no edit rewrites:
 *  the first a difference-(2) line right under `own`'s words, of an item `own`'s holder holds, and
 *  the lazy lines after it, a heading's underline among them. Before the key,
 *  `before`'s Dispatch reading absorbed exactly those lines into a block of the same kind, which
 *  its box reading read as a paragraph ending right above them, so no paragraph becomes a heading
 *  and no heading a paragraph, and `kept`'s words are `own`'s, the intent's, then the words it
 *  absorbed there. */
function absorbs(
  text: string,
  written: string,
  edits: readonly SourceEdit[],
  before: Readings,
  box: readonly ReadBlock[],
  own: ReadBlock | undefined,
  kept: ReadBlock | undefined
): boolean {
  if (own?.kind !== "paragraph" || kept === undefined || kept.at !== own.at) return false;
  if (kept.kind !== "paragraph" && kept.kind !== "heading") return false;
  const line = written.indexOf("\n", own.end) + 1;
  if (line === 0 || kept.end <= line || !isEmptyItemChain(written, line)) return false;
  const holder = own.holder;
  const supplied = box.some(
    (block) =>
      block.kind === "listItem" && block.holder === holder && lineStart(written, block.at) === line
  );
  const from = placeBefore(edits, line);
  // A following marker can replace the paragraph's terminating line break with its own first
  // newline. Map its last untouched character instead of treating that new boundary as content.
  const last = placeBefore(edits, kept.end - 1);
  if (!supplied || from === undefined || last === undefined) return false;
  const to = lineBreakAfter(text, last + 1);
  const end = lineEndAt(text, last + 1);
  if (
    edits.some(
      (edit) =>
        edit.end >= from &&
        edit.start <= to &&
        !(edit.start === end && edit.end === end && /^\r?\n/.test(edit.text))
    )
  ) {
    return false;
  }
  const kind = kept.kind;
  const was = before.raw.find(
    (block) => block.kind === kind && block.at < from && lineBreakAfter(text, block.end) === to
  );
  const wasOwn = before.box.find((block) => block.kind === "paragraph" && block.at === was?.at);
  const wasWords = was?.words;
  const wasOwnWords = wasOwn?.words;
  if (wasOwn === undefined || wasWords === undefined || wasOwnWords === undefined) return false;
  if (text.indexOf("\n", wasOwn.end) + 1 !== from || !wasWords.startsWith(wasOwnWords)) {
    return false;
  }
  return kept.words === `${own.words ?? ""}${wasWords.slice(wasOwnWords.length)}`;
}

/** Where the line break that ends the line of the last character before `end` in `text` stands,
 *  or the end of `text` where no line break follows: past any blanks after a block's end. */
function lineBreakAfter(text: string, end: number): number {
  const at = text.indexOf("\n", Math.max(end - 1, 0));
  return at === -1 ? text.length : at;
}

/** Where `at`, an offset of the text `edits` write, stood in the text before them; undefined
 *  inside the text an edit writes. */
function placeBefore(edits: readonly SourceEdit[], at: number): number | undefined {
  let shift = 0;
  for (const edit of edits) {
    const from = edit.start + shift;
    if (at < from) break;
    if (at < from + edit.text.length) return undefined;
    shift += edit.text.length - (edit.end - edit.start);
  }
  return at - shift;
}

/** Check 2: whether Dispatch's reading of `written`, which `edits` write from `text`, reads each
 *  block of `compared`, as the box reads it there (`after`), as the box does: at the same place,
 *  of the same kind and words, and right in the item or quote that starts at the same place,
 *  inside as many quotes; an item with the same own words, those of the paragraph or heading it
 *  opens with, and the same task state (`taskState`). Its words are what check 2 compares, not the
 *  kind of the block that holds them: a difference-(2) line the box reads as an empty item under
 *  them, which check 2 does not compare, Dispatch reads as a heading's underline, but a heading
 *  holds no task, so a task's words fail there. Where Dispatch absorbs untouched lines into that
 *  paragraph or heading, or into a compared paragraph, it may keep them where it absorbed the same
 *  lines into a block of the same kind before the key (`absorbs`). A supplied item on that first
 *  line may be absent from Dispatch's items, even after a split moves it, but only inside its
 *  intended owner's validated absorption. That owner must itself be compared, as an affected item
 *  or the block just before one, and exist with its intended holder and quotes. Every other item's
 *  existence, holder and quotes are compared all the same.
 *  Holders are compared by where their markers stand, never by depth. Both readings read a task's
 *  empty box as words until words follow, so its task state is not compared, as R7's differences
 *  (1) and (3) say (`boxAlone`). A block of `priors`, just before an affected item, is not
 *  compared where Dispatch read it otherwise than the box before the key only because its reader
 *  held indented code open at its place, the cause row X4 names (`holdsCodeOpen`), and reads it
 *  just as before after the key. Returns the failure where one reads otherwise. */
function rawReadsNamed(
  text: string,
  written: string,
  edits: readonly SourceEdit[],
  before: Readings,
  after: Readings,
  compared: readonly ReadBlock[],
  priors: ReadonlySet<ReadBlock>
): Failure | undefined {
  const place = placeAfter(edits);
  const heldOpen = (block: ReadBlock) => {
    const was = priors.has(block) ? placeBefore(edits, block.at) : undefined;
    if (was === undefined || !holdsCodeOpen(text, before.raw, was)) return false;
    const then = before.raw.filter((each) => each.at === was);
    const now = after.raw.filter((each) => each.at === block.at);
    const boxThen = before.box.filter((each) => each.at === was);
    return (
      boxThen.some((each) => !then.some((read) => read.kind === each.kind)) &&
      then.length > 0 &&
      then.length === now.length &&
      then.every(
        (each, index) =>
          each.kind === now[index].kind &&
          each.reading === now[index].reading &&
          (each.holder === undefined
            ? now[index].holder === undefined
            : place(each.holder.at) === now[index].holder?.at)
      )
    );
  };
  const raw = identities(written, after.raw);
  const rawQuotes = quoteCounts(readerBlocks(written));
  const boxQuotes = quoteCounts(boxBlocks(written));
  // The quotes a block stands in: those around its holder, that holder counted where it is one.
  const quoted = (block: ReadBlock, counts: ReadonlyMap<number, number>) =>
    block.holder === undefined ? 0 : counts.get(block.holder.at);
  const first = (blocks: readonly ReadBlock[], item: ReadBlock) =>
    blocks.find((each) => each.holder === item);
  const words = (block: ReadBlock | undefined) =>
    block?.kind === "paragraph" || block?.kind === "heading" ? block.words : "";
  const absorbed = (own: ReadBlock | undefined, kept: ReadBlock | undefined) =>
    absorbs(text, written, edits, before, after.box, own, kept);
  const absorbedItem = (block: ReadBlock) => {
    if (block.kind !== "listItem" || block.holder?.kind !== "listItem") return false;
    const holder = block.holder;
    if (!compared.includes(holder)) return false;
    const owner = raw.holders.get(holder.at);
    if (
      owner === undefined ||
      owner.reading !== holder.reading ||
      owner.holder?.at !== holder.holder?.at ||
      owner.holder?.kind !== holder.holder?.kind ||
      quoted(owner, rawQuotes) !== quoted(holder, boxQuotes)
    ) {
      return false;
    }
    const own = first(after.box, holder);
    const kept = first(after.raw, owner);
    // A supplied item is empty: an item with words of its own is compared by them.
    if (own === undefined || words(first(after.box, block)) !== "") return false;
    const line = lineStart(written, block.at);
    return (
      written.indexOf("\n", own.end) + 1 === line &&
      isEmptyItemChain(written, line) &&
      absorbed(own, kept)
    );
  };
  const unread = compared.find((block) => {
    if (heldOpen(block)) return false;
    const read = block.holds
      ? raw.holders.get(block.at)
      : raw.leaves.get(lineStart(written, block.at));
    if (read === undefined) return !absorbedItem(block);
    const own = block.kind === "listItem" ? first(after.box, block) : undefined;
    const kept = block.kind === "listItem" ? first(after.raw, read) : undefined;
    return (
      (read.reading !== block.reading && !absorbed(block, read)) ||
      read.holder?.at !== block.holder?.at ||
      read.holder?.kind !== block.holder?.kind ||
      quoted(read, rawQuotes) !== quoted(block, boxQuotes) ||
      (block.kind === "listItem" && words(kept) !== words(own) && !absorbed(own, kept)) ||
      (block.kind === "listItem" &&
        !boxAlone(own) &&
        taskState(written, own) !== taskState(written, kept))
    );
  });
  return unread === undefined
    ? undefined
    : {
        check: 2,
        later: false,
        reason: `Dispatch reads the ${unread.kind} at ${unread.at} of the form otherwise`,
      };
}

/** A shared marker identifies counterparts, not agreement: before the key, Dispatch can read a
 *  supplied item with other own words or under another holder. An item's own words are those of
 *  its opening paragraph or heading, as in check 2. A difference-(2) item that is neither affected
 *  nor just before one needs no equality, and neither does what it holds. */
function agreedBefore(
  text: string,
  before: Readings,
  names: Named
): ReadonlyMap<ReadBlock, ReadBlock> {
  const box = identities(text, before.box);
  const affected = [names.item, ...names.into, ...names.moved.keys()];
  const compared = new Set([
    ...affected,
    ...affected.map((block) => previousSibling(before.box, block)),
  ]);
  const excluded = new Set<ReadBlock>();
  const first = new Map<ReadBlock, ReadBlock>();
  for (const blocks of [before.box, before.raw]) {
    for (const block of blocks) {
      if (block.holder !== undefined && !first.has(block.holder)) {
        first.set(block.holder, block);
      }
    }
  }
  for (const block of before.box) {
    if (
      (block.holder !== undefined && excluded.has(block.holder)) ||
      (block.kind === "listItem" &&
        !compared.has(block) &&
        isEmptyItemChain(text, lineStart(text, block.at)))
    ) {
      excluded.add(block);
    }
  }
  const own = (item: ReadBlock) => {
    const block = first.get(item);
    return block?.kind === "paragraph" || block?.kind === "heading" ? block.words : "";
  };
  const agreed = new Map<ReadBlock, ReadBlock>();
  for (const block of before.raw) {
    const kept = block.holds
      ? box.holders.get(block.at)
      : box.leaves.get(lineStart(text, block.at));
    if (
      kept === undefined ||
      excluded.has(kept) ||
      kept.reading !== block.reading ||
      kept.holder?.at !== block.holder?.at ||
      kept.holder?.kind !== block.holder?.kind
    ) {
      continue;
    }
    if (block.kind === "listItem" && own(kept) !== own(block)) continue;
    agreed.set(block, kept);
  }
  return agreed;
}

/** Check 3 protects only pre-key agreement, including an item's own words and holder, and
 *  excludes unaffected supplied subtrees (`agreedBefore`). The split paragraph's words, a
 *  respelled task box and removed blocks are already judged by their intent in checks 1 and 2. */
function rawKeepsAgreed(
  written: string,
  before: Readings,
  after: Readings,
  place: (offset: number) => number,
  names: Named,
  gone: ReadonlySet<ReadBlock>,
  agreed: ReadonlyMap<ReadBlock, ReadBlock>
): Failure | undefined {
  const read = identities(written, after.raw);
  const lost = before.raw.find((block) => {
    const kept = agreed.get(block);
    if (
      kept === undefined ||
      kept === names.paragraph ||
      kept === names.respelled ||
      gone.has(kept)
    ) {
      return false;
    }
    if (block.kind === "listItem") {
      return read.holders.get(place(block.at))?.kind !== "listItem";
    }
    if (block.holds) return false;
    return read.leaves.get(lineStart(written, place(block.at)))?.reading !== block.reading;
  });
  return lost === undefined
    ? undefined
    : {
        check: 3,
        later: lost.at >= names.item.end,
        reason: `Dispatch loses or changes the ${lost.kind} at ${lost.at} it read as the box did`,
      };
}

/** Check 4: whether a word typed at `caret` in `written` keeps every block `written` holds but
 *  the paragraph it begins (`keepsTypedBlocks`), typed as R7 types it (`listTypingEdit`). Returns
 *  the failure where it changes one. */
function typedWord(written: string, caret: number): Failure | undefined {
  const typing = listTypingEdit(written, caret, TYPED_WORD) ?? {
    caret: caret + TYPED_WORD.length,
    end: caret,
    start: caret,
    text: TYPED_WORD,
  };
  return keepsTypedBlocks(written, typing)
    ? undefined
    : { check: 4, later: false, reason: "a word typed at the caret changes a later block" };
}

/** Whether Dispatch's reading of `plain`, the plain form, still holds indented code open at `at`,
 *  the empty marker's place: it reads no item there, and the last block it reads before that line
 *  is indented code, not fenced (row X4). */
function holdsCodeOpen(plain: string, raw: readonly ReadBlock[], at: number): boolean {
  if (raw.some((block) => block.kind === "listItem" && block.at === at)) return false;
  const line = lineStart(plain, at);
  const last = raw.filter((block) => !block.holds && block.at < line).at(-1);
  return last?.kind === "code" && !/^[ \t]*(?:`{3}|~{3})/.test(plain.slice(last.at));
}

/** A blank line a form puts in: its text, put in where the line that starts at `at` in the plain
 *  form starts. */
interface Blank {
  readonly at: number;
  readonly text: string;
}

/** A form of the key's result: the blank lines it puts in the plain form, and its name for an
 *  unlisted case's report. */
interface Form {
  readonly name: string;
  readonly blanks: readonly Blank[];
}

/** The blank line before the line that starts at `line` in `text`, read as `tree`, inside the
 *  quotes that go on from the line before to that line (`quotedBlankLine`): those that hold the
 *  line break between them, whether or not `tree` reads an item on the line. Undefined at the
 *  text's start and where the line before holds no words inside those quotes: a blank line already
 *  stands there. */
function blankBefore(text: string, tree: readonly Block[], line: number): Blank | undefined {
  if (line === 0) return undefined;
  const quotes = quotesAt(tree, line - 1);
  if (!holdsWords(text, lineStart(text, line - 1), quotes)) return undefined;
  return { at: line, text: quotedBlankLine(text, line, lineView(sourceLine(text, line), quotes)) };
}

/** The topmost line of the run that `seed` stands in or right after: the walk goes up through
 *  empty holders and back through earlier empty siblings, down to an item with words. A holder
 *  whose words stand before the current line ends the run there, since that line is then directly
 *  under those words. A lift leaves the run in the text before the key, so the walk reads that
 *  text and its box reading. */
function runTop(
  text: string,
  box: readonly ReadBlock[],
  seed: ReadBlock | undefined
): number | undefined {
  let top: number | undefined;
  for (let block = seed; block !== undefined; ) {
    if (block.kind === "blockquote") {
      block = block.holder;
      continue;
    }
    if (block.kind !== "listItem") break;
    const line = lineStart(text, block.at);
    if (isEmptyItemChain(text, line)) {
      top = line;
      const { at, holder } = block;
      const words = box.some(
        (each) =>
          each.holder === holder &&
          each.at < at &&
          (each.kind === "paragraph" || each.kind === "heading")
      );
      if (words) break;
      block = holder;
      continue;
    }
    if (top !== undefined) break;
    const item = block;
    if (box.find((each) => each.holder === item)?.kind === "paragraph") break;
    const prior = previousSibling(box, block);
    block = prior?.kind === "listItem" ? prior : block.holder;
  }
  return top;
}

/** The starts of the lines of `text` from the one that holds `from` through the one that holds
 *  `to`. */
function linesBetween(text: string, from: number, to: number): number[] {
  const lines: number[] = [];
  for (let at = lineStart(text, from); at <= to; ) {
    lines.push(at);
    const next = text.indexOf("\n", at) + 1;
    if (next === 0) break;
    at = next;
  }
  return lines;
}

/** The items the box reads on the line that starts at `line`. */
function itemsOn(text: string, box: readonly ReadBlock[], line: number): ReadBlock[] {
  return box.filter((block) => block.kind === "listItem" && lineStart(text, block.at) === line);
}

/** The item that holds `block`, past any quote between them. */
function itemHolder(block: ReadBlock): ReadBlock | undefined {
  let holder = block.holder;
  while (holder?.kind === "blockquote") holder = holder.holder;
  return holder;
}

/** Whether `block` holds nothing but items in the box's reading `box`, inside quotes too. */
function holdsOnlyItems(box: readonly ReadBlock[], block: ReadBlock): boolean {
  return box.every(
    (each) =>
      each.holder !== block ||
      each.kind === "listItem" ||
      (each.kind === "blockquote" && holdsOnlyItems(box, each))
  );
}

/** Whether the line that starts at `line` holds empty items of the run on the line above it: the
 *  items of both lines hold nothing but items, and an item of this line is held by one of that
 *  line. */
function continuesRun(text: string, box: readonly ReadBlock[], line: number): boolean {
  if (line === 0) return false;
  const above = itemsOn(text, box, lineStart(text, line - 1));
  const items = itemsOn(text, box, line);
  return (
    above.length > 0 &&
    [...above, ...items].every((block) => holdsOnlyItems(box, block)) &&
    items.some((block) => {
      const holder = itemHolder(block);
      return holder !== undefined && above.includes(holder);
    })
  );
}

/** Whether the line that starts at `line` is the topmost line of a difference-(2) run: a line of
 *  difference-(2) items, not one of the empty items that a run above it holds. */
function isRunTop(text: string, box: readonly ReadBlock[], line: number): boolean {
  return isEmptyItemChain(text, line) && !continuesRun(text, box, line);
}

/** Dispatch's paragraph or heading, in its reading `raw` of `text`, that holds the line that
 *  starts at `line`. */
function wordsHolding(text: string, raw: readonly ReadBlock[], line: number) {
  return raw.find(
    (each) =>
      (each.kind === "paragraph" || each.kind === "heading") &&
      lineStart(text, each.at) <= line &&
      line <= each.end
  );
}

/** The lines that check 2 lets stay absorbed (`absorbs`): under the words of a compared block, an
 *  affected item or the block just before one, the difference-(2) line right under them and the
 *  lines after it that Dispatch's reading before the key takes into that block's paragraph or
 *  heading, where no edit of the plan, `edits`, rewrites them, other than an affected item's own
 *  line, nor writes between them and those words, as the new marker line of a split at the end of
 *  the words does, which moves them out of the words, and where that item keeps its task state
 *  there (`taskState`). */
function absorbedLines(
  text: string,
  { box, raw }: Readings,
  affected: readonly ReadBlock[],
  edits: readonly SourceEdit[]
): Set<number> {
  const lines = new Set<number>();
  const own = affected.map((block) => lineStart(text, block.at));
  for (const block of [...affected, ...affected.map((each) => previousSibling(box, each))]) {
    const words =
      block?.kind === "paragraph"
        ? block
        : box.find((each) => each.holder === block && each.kind === "paragraph");
    if (words === undefined) continue;
    const kept = raw.find(
      (each) =>
        each.at === words.at &&
        (each.kind === "paragraph" || each.kind === "heading") &&
        each.end > words.end
    );
    const under = text.indexOf("\n", words.end) + 1;
    if (kept === undefined || under === 0 || !isEmptyItemChain(text, under)) continue;
    const opens = block?.kind === "listItem" && box.find((each) => each.holder === block) === words;
    if (opens && !boxAlone(words) && taskState(text, words) !== taskState(text, kept)) continue;
    const to = lineBreakAfter(text, kept.end);
    const end = lineEndAt(text, kept.end);
    const rewritten = edits.some(
      (edit) =>
        (edit.start >= words.end && edit.start < under) ||
        (edit.end >= under &&
          edit.start <= to &&
          !(edit.start === end && edit.end === end && /^\r?\n/.test(edit.text)))
    );
    if (rewritten) continue;
    for (const line of linesBetween(text, under, kept.end)) {
      if (!own.includes(line)) lines.add(line);
    }
  }
  return lines;
}

/** Removals already have the row's separators, so only the supplied-run separators can add a
 *  distinct form. Every separator is derived from the text before the key, `text`, and its
 *  readings: the plain reading cannot recover a lifted item's original holder or run.
 *
 *  Form 3 writes a blank line before the topmost line of each run that holds the empty marker's
 *  place, is an affected item or stands just before one in its holder, as the box's runs reach
 *  them (`runTop`). A run also holds a place where Dispatch's reading before the key takes the
 *  run's topmost line into one paragraph or heading with the line of the empty marker or the
 *  emptied line (at `emptyPlace`), of an affected item, of the block just before one or of an
 *  affected item's holder, above or below it. A run that stands right under a line Dispatch took
 *  into the words of a run that form 3 separates gets a blank line too, run after run. For a lift,
 *  the line of list markers alone that the lift leaves where a lifted item stood is a run too.
 *  Form 3 skips a line that check 2 lets stay absorbed (`absorbedLines`), a run whose topmost line
 *  becomes the empty marker's line, which is form 2's, and one whose topmost line stands right
 *  under the marker line of an empty item as the first block of that item in `written`, the box's
 *  reading of `plain`: the empty marker's item, or any other whose marker line holds nothing past
 *  its marker. A blank line there would end that item before its blocks (table v41 line 37). */
function blankForms(
  text: string,
  plain: string,
  edits: readonly SourceEdit[],
  before: Readings,
  written: readonly ReadBlock[],
  names: Named,
  place: (offset: number) => number,
  empty: number | undefined,
  emptyPlace: number
): readonly Form[] {
  if (empty === undefined && names.intent.kind !== "remove") return [];
  const { box, raw } = before;
  const affected = [names.item, ...names.into, ...names.moved.keys()];
  // A lift's destination holder can supply the run that holds the lifted item's new place. A
  // non-item predecessor, such as a later paragraph, leaves its previous item as the context.
  const destinations = [...names.moved.values()].map((to) =>
    to.kind === "beside"
      ? box.find((block) => block.holds && block.at === to.item)?.holder
      : undefined
  );
  const previous = affected.map((block) =>
    box
      .filter(
        (each) => each.holder === block.holder && each.kind === "listItem" && each.at < block.at
      )
      .at(-1)
  );
  const tree = boxBlocks(plain);
  const emptyLine = empty === undefined ? undefined : lineStart(plain, empty);
  const second = emptyLine === undefined ? undefined : blankBefore(plain, tree, emptyLine);
  const emptyItem = written.find((block) => block.kind === "listItem" && block.at === empty);
  const firstUnderEmpty = new Set(
    written.flatMap((item) => {
      if (item.kind !== "listItem") return [];
      const first = written.find((block) => block.holder === item);
      if (first === undefined) return [];
      const markerLine = lineStart(plain, item.at);
      const line = lineStart(plain, first.at);
      if (line === markerLine || lineStart(plain, line - 1) !== markerLine) return [];
      const end = plain.indexOf("\n", item.at);
      const bare = /^(?:[-+*]|\d{1,9}[.)])[ \t]*$/.test(plain.slice(item.at, end));
      return item === emptyItem || bare ? [line] : [];
    })
  );
  const absorbed = absorbedLines(text, before, affected, edits);
  const places = [
    emptyPlace,
    ...affected.flatMap((block) => [block.at, previousSibling(box, block)?.at, block.holder?.at]),
  ];
  const reached = places.flatMap((at) => {
    const words = at === undefined ? undefined : wordsHolding(text, raw, lineStart(text, at));
    return words === undefined
      ? []
      : linesBetween(text, words.at, words.end).filter((line) => isRunTop(text, box, line));
  });
  const walked = [...destinations, names.item.holder, ...affected, ...previous].map((seed) =>
    runTop(text, box, seed)
  );
  // A run right under a line that Dispatch took into the words of a separated run, or of an
  // affected item, is separated too: where the box reads that line as a block of its own and
  // check 2 does not let it stay absorbed, every passing form frees it. A block of its own that
  // goes on past that line, as a paragraph Dispatch took in whole, frees the run right under its
  // last line.
  const freed = (words: ReadBlock | undefined) =>
    words === undefined
      ? []
      : linesBetween(text, words.at, words.end)
          .filter((line) => !absorbed.has(line))
          .flatMap((line) => {
            const own = box.filter((block) => lineStart(text, block.at) === line);
            if (own.length === 0) return [];
            const lasts = own
              .filter((block) => !block.holds)
              .map((block) => lineStart(text, block.end));
            return [line, ...lasts].map((last) => text.indexOf("\n", last) + 1);
          })
          .filter((under) => under > 0 && isRunTop(text, box, under));
  const affectedWords = affected.map((block) => {
    const item = raw.find((each) => each.kind === "listItem" && each.at === block.at);
    return raw.find(
      (each) => each.holder === item && (each.kind === "paragraph" || each.kind === "heading")
    );
  });
  // A lift's run is also the line of list markers alone that it leaves where a lifted item stood,
  // which a line of words above, in either reading, would take in as words or as its heading's
  // underline: judged by the line's text from its first marker, as the box judges a chain line.
  const left =
    names.intent.kind === "lift"
      ? [...names.moved.keys()]
          .map((block) => lineStart(text, block.at))
          .filter((line) => {
            const read = sourceLine(plain, lineStart(plain, place(line)));
            const at = read.pieces.find((piece) => piece.kind === "list")?.start;
            return at !== undefined && emptyItemChain(plain.slice(at, read.end));
          })
      : [];
  const thirds = new Map<number, Blank>();
  const separated = new Set<number>();
  const pending = [...walked, ...reached, ...affectedWords.flatMap(freed), ...left];
  while (pending.length > 0) {
    const top = pending.pop();
    if (top === undefined || separated.has(top) || absorbed.has(top)) continue;
    const line = lineStart(plain, place(top));
    if (line === emptyLine || firstUnderEmpty.has(line)) continue;
    const blank = blankBefore(plain, tree, line);
    if (blank === undefined) continue;
    separated.add(top);
    thirds.set(blank.at, blank);
    let end = top;
    for (let next = text.indexOf("\n", top) + 1; next > 0 && continuesRun(text, box, next); ) {
      end = next;
      next = text.indexOf("\n", next) + 1;
    }
    for (const words of raw) {
      if (words.kind !== "paragraph" && words.kind !== "heading") continue;
      const first = lineStart(text, words.at);
      if (first >= top && first <= end) pending.push(...freed(words));
    }
  }
  const third = [...thirds.values()].sort((a, b) => a.at - b.at);
  const forms: Form[] = [];
  if (second !== undefined) {
    forms.push({ blanks: [second], name: "a blank line before the empty marker's line" });
  }
  if (third.length > 0) {
    forms.push({ blanks: third, name: "a blank line before the difference-(2) run" });
    if (second !== undefined) forms.push({ blanks: [second, ...third], name: "both blank lines" });
  }
  return forms;
}

/** `edits`, in order of `start` and apart, with `put` written where the text they write holds
 *  `at`: as an edit of its own where that text keeps the text before them, also right before an
 *  edit that starts there, and anywhere else inside the text of the edit that writes `at`. */
function putAt(edits: readonly SourceEdit[], at: number, put: string): SourceEdit[] {
  let shift = 0;
  for (const [index, edit] of edits.entries()) {
    const from = edit.start + shift;
    if (at <= from) {
      const own = { end: at - shift, start: at - shift, text: put };
      return [...edits.slice(0, index), own, ...edits.slice(index)];
    }
    if (at < from + edit.text.length) {
      const text = `${edit.text.slice(0, at - from)}${put}${edit.text.slice(at - from)}`;
      return [...edits.slice(0, index), { ...edit, text }, ...edits.slice(index + 1)];
    }
    shift += edit.text.length - (edit.end - edit.start);
  }
  return [...edits, { end: at - shift, start: at - shift, text: put }];
}

/** Whether a protected block that stood after the named item, outside it, changes in either
 *  reading of the form, whichever check failed first. The box protects every such block.
 *  Dispatch protects only blocks of check 3's pre-key agreement (`agreedBefore`). Both views
 *  follow source lineage and intentional moves (`blockImages`, `placements`), so a block a split
 *  moves from inside its item is not later damage. */
function changesLaterBlocks(
  written: string,
  before: Readings,
  after: Readings,
  place: (offset: number) => number,
  names: Named,
  agreed: ReadonlyMap<ReadBlock, ReadBlock>
): boolean {
  const movedSources = new Map<number, ReadBlock>();
  for (const block of names.moved.keys()) movedSources.set(block.at, block);
  const changed = (was: readonly ReadBlock[], now: readonly ReadBlock[], raw: boolean) => {
    const { image } = blockImages(written, now, place);
    const images = new Map<ReadBlock, ReadBlock>();
    const moved = new Map<ReadBlock, Destination>();
    for (const block of was) {
      const named = movedSources.get(block.at);
      const to = named?.kind === block.kind ? names.moved.get(named) : undefined;
      if (to !== undefined) moved.set(block, to);
    }
    for (const placed of placements(was, moved)) {
      if (placed.kind === "gone") continue;
      if (placed.kind === "fault") return false;
      const { block, holder } = placed;
      const expected = holder === undefined ? undefined : images.get(holder);
      const found = image(block, expected);
      if (
        block.at >= names.item.end &&
        (!raw || agreed.has(block)) &&
        (found === undefined ||
          found.reading !== block.reading ||
          found.holder !== expected ||
          (holder !== undefined && expected === undefined))
      ) {
        return true;
      }
      if (found !== undefined) images.set(block, found);
    }
    return false;
  };
  return changed(before.box, after.box, false) || changed(before.raw, after.raw, true);
}

/** The first of checks 1 to 4, past check 1's bytes, that `written`, a form of the result that
 *  `edits` make of `text`, fails, for the intent `names` holds and `before`, the readings of `text`,
 *  where `after` reads `written` and the caret stands at `caret`; undefined where it passes them
 *  all. */
function formFailure(
  text: string,
  written: string,
  edits: readonly SourceEdit[],
  before: Readings,
  after: Readings,
  names: Named,
  agreed: ReadonlyMap<ReadBlock, ReadBlock>,
  caret: number
): Failure | undefined {
  const place = placeAfter(edits);
  const read = boxReadsIntent(written, before.box, after.box, place, names, caret);
  const failure =
    "check" in read
      ? read
      : (rawReadsNamed(text, written, edits, before, after, read.compared, read.priors) ??
        rawKeepsAgreed(written, before, after, place, names, read.gone, agreed));
  if (failure !== undefined) {
    return failure.later || !changesLaterBlocks(written, before, after, place, names, agreed)
      ? failure
      : { ...failure, later: true };
  }
  return typedWord(written, caret);
}

/** Which of R7's refusals a case where no form passes is, from `failed`, the check each form
 *  failed: row X3 where a form that passed the first three checks failed the typed word; row X4
 *  where Dispatch's reading of `plain`, the plain form (`raw`), still holds indented code open at
 *  `empty`, the empty marker's place; row X1 where `intent` changes an empty item or adds an item
 *  whose marker line holds no words, and every form changes a block that stood after the item it
 *  names, even where an earlier block supplied its first failure. For the split of an empty item
 *  that holds a sublist (`sublistSplit`), X1 also takes a form that fails check 1 or 2, the
 *  readings of the items the intent names, where some form changes such a later block: the new
 *  empty item right before the split item can take in its holder's next block. Undefined for any
 *  other case. */
function refusal(
  intent: NewlineIntent,
  sublistSplit: boolean,
  failed: readonly { readonly failure: Failure }[],
  plain: string,
  raw: readonly ReadBlock[],
  empty: number | undefined
): "X1" | "X3" | "X4" | undefined {
  if (failed.some(({ failure }) => failure.check === 4)) return "X3";
  if (empty !== undefined && holdsCodeOpen(plain, raw, empty)) return "X4";
  const emptyOrBare =
    intent.kind === "lift" || intent.kind === "remove" || (intent.kind === "split" && intent.bare);
  if (emptyOrBare && failed.every(({ failure }) => failure.later)) return "X1";
  if (
    sublistSplit &&
    failed.every(({ failure }) => failure.later || failure.check <= 2) &&
    failed.some(({ failure }) => failure.later)
  ) {
    return "X1";
  }
  return undefined;
}

/** The error for a case where no form passes and none of R7's refusals is the key's no-op: the
 *  text, the caret, the intent and each form's failed check. No result goes unchecked, and the key
 *  makes up no refusal of its own, so it reports such a case rather than change nothing. */
function unlisted(
  text: string,
  caret: number,
  intent: NewlineIntent,
  failures: readonly string[]
): Error {
  const report = JSON.stringify({ caret, failures, intent, text });
  return new Error(`The newline key has no passing form and no named refusal: ${report}`);
}

/** The empty marker's place in `written`, the text that `edits` write for `intent`, with the
 *  caret they leave at `at`, where `item` names the intent's item before the key: the item for a
 *  lift and for a split at the start of the words, and the new marker for any other split. */
function emptyMarkerAt(
  intent: NewlineIntent,
  item: ReadBlock,
  edits: readonly SourceEdit[],
  written: string,
  at: number
): number | undefined {
  if (intent.kind === "lift" || (intent.kind === "split" && intent.start)) {
    return placeAfter(edits)(item.at);
  }
  return intent.kind === "split" ? lineStart(written, at) + intent.lead : undefined;
}

/** The newline key's result for `plan` on `text` with the caret at `caret`, or a result that
 *  changes nothing. Its forms are tried in order: the plain form, and for a split or a lift a blank
 *  line before the empty marker's line, before the topmost line of each relevant difference-(2)
 *  run, and at both places (`blankForms`). A plain form that joins a sublist's first marker onto
 *  the new marker line is followed by the form with that marker line on a line of its own and
 *  then by that form's blank lines instead (`ownLine`), four forms in all at most. A removal
 *  already writes the row's empty-line separators, and tries only the supplied-run separators
 *  next. Inside a quote each blank carries the quote's markers.
 *  The first form that passes all four checks is written: the
 *  box reads the intent and no line outside the affected items changes but by a blank line
 *  (`keepsOtherLines`, `boxReadsIntent`), Dispatch reads the items the intent names and the block
 *  right before each as the box does (`rawReadsNamed`), Dispatch keeps each block it read as the
 *  box did (`rawKeepsAgreed`), and a word typed at the caret the form leaves keeps every later
 *  block (`typedWord`). Where no form passes, the key changes nothing in R7's three refusals
 *  (`refusal`): where every form that passed the first three checks failed the typed word (row
 *  X3); where Dispatch still holds indented code open at the empty marker's place (row X4); and
 *  where a change on an empty item, or a new item whose marker line holds no words, would change a
 *  later block that no form keeps (row X1). The plan's own no-op is row X2's (`newlinePlan`). Any
 *  other case throws `unlisted`'s error. Each text is read once, both views together: the text
 *  before the key, each form and each typed word, nine readings at most. */
export function checkedNewline(text: string, plan: NewlinePlan, caret: number): NewlineEdit {
  const { intent } = plan;
  const before = readings(text);
  const names = before === undefined ? undefined : named(before.box, intent);
  const plain = editedText(text, plan.edits);
  const first = readings(plain);
  const unplaced: Failure = {
    check: 1,
    later: false,
    reason: "a block of the form has no place in it",
  };
  if (before === undefined || names === undefined) {
    throw unlisted(text, caret, intent, ["the box reads no block the intent names"]);
  }
  if (first === undefined || plan.edits.length === 0) {
    const reason = first === undefined ? unplaced.reason : "the form writes no edit";
    throw unlisted(text, caret, intent, [`the plain form: check 1, ${reason}`]);
  }
  const agreed = agreedBefore(text, before, names);
  const failed: { readonly form: string; readonly failure: Failure }[] = [];
  let tried = 0;
  // Tries the forms of one way to write the result, `edits` with the caret at `at`, whose plain
  // form `written` reads as `read`: that plain form and, where `blanks`, its forms with blank
  // lines, while fewer than four forms were tried; for the own-line form (`own`) under its name.
  // Every form writes the plain form's edits and blank lines alone, so check 1's bytes judge
  // those edits once for them all, and no form is tried where they fail. Returns the key's edit
  // where a form passes.
  const tryForms = (
    edits: readonly SourceEdit[],
    at: number,
    written: string,
    read: Readings,
    blanks: boolean,
    own: boolean
  ): NewlineEdit | undefined => {
    const placed = placeAfter(edits);
    const item = placed(names.item.at);
    const empty = emptyMarkerAt(intent, names.item, edits, written, at);
    const breaks =
      intent.kind === "split" && intent.start && emptiesToBreak(text, written, names.item, item);
    const respelled = breaks
      ? before.box.filter((block) => block.kind === "listItem" && block.list === names.item.list)
      : [];
    const bytes = keepsOtherLines(text, edits, names, respelled);
    if (bytes !== undefined) {
      failed.push({ failure: bytes, form: own ? "every own-line form" : "every form" });
      return undefined;
    }
    const forms: readonly Form[] = [
      { blanks: [], name: own ? "the own-line form" : "the plain form" },
      ...(blanks
        ? blankForms(
            text,
            written,
            edits,
            before,
            read.box,
            names,
            placed,
            empty,
            intent.kind === "split" ? caret : names.item.at
          ).map((form) => (own ? { ...form, name: `the own-line form with ${form.name}` } : form))
        : []),
    ];
    for (const { blanks: lines, name } of forms) {
      if (tried === 4) return undefined;
      tried++;
      const shift = (offset: number) =>
        lines.reduce((to, blank) => (offset >= blank.at ? to + blank.text.length : to), offset);
      const made = [...lines]
        .sort((a, b) => b.at - a.at)
        .reduce<readonly SourceEdit[]>((all, blank) => putAt(all, blank.at, blank.text), edits);
      const result = lines.length === 0 ? written : editedText(text, made);
      const after = lines.length === 0 ? read : readings(result);
      const left = shift(at);
      const failure =
        after === undefined
          ? unplaced
          : formFailure(text, result, made, before, after, names, agreed, left);
      if (failure === undefined) {
        const joined = joinEdits(text, made[0].start, made[made.length - 1].end, made);
        return { caret: left, end: joined.end, start: joined.start, text: joined.replacement };
      }
      failed.push({ failure, form: name });
    }
    return undefined;
  };
  const ownLine = plan.ownLine;
  const edit = tryForms(plan.edits, plan.caret, plain, first, ownLine === undefined, false);
  if (edit !== undefined) return edit;
  if (ownLine !== undefined) {
    const ownPlain = editedText(text, ownLine.edits);
    const ownRead = readings(ownPlain);
    const ownEdit =
      ownRead === undefined
        ? undefined
        : tryForms(ownLine.edits, ownLine.caret, ownPlain, ownRead, true, true);
    if (ownEdit !== undefined) return ownEdit;
    if (ownRead === undefined) failed.push({ failure: unplaced, form: "the own-line form" });
  }
  const empty = emptyMarkerAt(intent, names.item, plan.edits, plain, plan.caret);
  const sublistSplit =
    intent.kind === "split" &&
    intent.start &&
    intent.words === undefined &&
    before.box.find((block) => block.holder === names.item)?.kind === "listItem";
  if (refusal(intent, sublistSplit, failed, plain, first.raw, empty) !== undefined) {
    return { caret, end: caret, start: caret, text: "" };
  }
  throw unlisted(
    text,
    caret,
    intent,
    failed.map(({ failure, form }) => `${form}: check ${failure.check}, ${failure.reason}`)
  );
}
