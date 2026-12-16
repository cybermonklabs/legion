import type { SourceEdit } from "./textarea-list-edits";
import type { Failure, Named } from "./textarea-list-newline-intent";
import { previousSibling } from "./textarea-list-newline-reader-check";
import { blockImages, placements, type ReadBlock } from "./textarea-list-readback";
import { lineEndAt, lineStart } from "./textarea-list-reading";

/** Check 1 of the newline key's contract: the box reads the intent, and no line outside the items
 *  it names changes but as the intent names (`textarea-list-newline-intent.ts`). */

/** The words of a task's empty box, `[ ]`, as a reading holds words (`ReadBlock`): with no blank. */
const EMPTY_BOX = "[]";

/** Check 1, its bytes: whether each of `edits`, the plain form's edits of `text`, writes only lines
 *  of the affected items the intent `names` holds, the item it names, the blocks a split moves into
 *  the new item and those a lift moves. Outside them a removal also puts in the blank lines its
 *  intent names (`blankLines`), and a split whose emptied marker line would read as a thematic
 *  break gives each item of its list, as `before`, the box's reading of `text`, reads it, the
 *  bullet its intent names (`bullet`), in place of the marker's one byte. The blank lines of the
 *  forms after the plain form are blank by construction. Literal code and HTML inside the affected
 *  items keep their values by check 1's readings, which leave out the columns a list key writes. */
export function keepsOtherLines(
  text: string,
  edits: readonly SourceEdit[],
  names: Named,
  before: readonly ReadBlock[]
): Failure | undefined {
  const { intent } = names;
  const affected = [names.item, ...names.into, ...names.moved.keys()];
  const from = Math.min(...affected.map((block) => lineStart(text, block.at)));
  const to = Math.max(...affected.map((block) => lineEndAt(text, block.end)));
  const blankLine = (edit: SourceEdit) =>
    intent.kind === "remove" && edit.start === edit.end && intent.blankLines.includes(edit.start);
  const respelled =
    intent.kind === "split" && intent.bullet !== undefined
      ? before.filter((block) => block.kind === "listItem" && block.list === names.item.list)
      : [];
  const bullet = (edit: SourceEdit) =>
    intent.kind === "split" &&
    edit.end === edit.start + 1 &&
    edit.text === intent.bullet &&
    respelled.some((block) => block.at === edit.start);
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
export function boxReadsIntent(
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
