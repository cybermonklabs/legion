import {
  boxBlocks,
  isEmptyItemChain,
  micromarkBlocks,
  sourceLine,
} from "./textarea-list-box-reading";
import { editedText, placeAfter, placeBefore, type SourceEdit } from "./textarea-list-edits";
import type { Failure, Named, Readings } from "./textarea-list-newline-contract";
import {
  blockImages,
  boxAlone,
  type Destination,
  firstIn,
  identities,
  keepsTypedBlocks,
  outline,
  placements,
  type ReadBlock,
  sibling,
  taskState,
} from "./textarea-list-readback";
import {
  codeFence,
  lineBreakAfter,
  lineEndAt,
  lineStart,
  linesBetween,
} from "./textarea-list-reading";
import { quoteCounts } from "./textarea-list-tree";
import { listTypingEdit } from "./textarea-list-typing";

/** Checks 2 to 4 of the newline key's contract (`checkedNewline`), which read a form as micromark
 *  reads it and a word typed at its caret, and the comparison of the blocks after the item it
 *  names. */

/** A word typed at the caret the newline key leaves: letters alone, so it opens no syntax of its
 *  own. */
const TYPED_WORD = "Zed";

/** `block`'s words, those of a paragraph or a heading of `text`, with a backslash that ends its
 *  source taken off: where the box's paragraph ends at that backslash, it reads it as a literal
 *  one, and Dispatch, whose paragraph goes on past that line, reads it with the line break as a
 *  hard break, which holds no words. */
function wordsBeforeBreak(text: string, block: ReadBlock): string | undefined {
  const breaks = /(?:^|[^\\])(?:\\\\)*\\$/.test(text.slice(block.at, block.end));
  return breaks ? block.words?.slice(0, -1) : block.words;
}

/** Whether micromark's reading of `written`, which `edits` write from `text`, absorbs into `kept`,
 *  its paragraph or setext heading where the box, reading `written` as `box`, reads the paragraph
 *  `own`, only what it absorbed before the key, as check 2 allows: both start at the same
 *  place, and `kept` goes on past `own` over a contiguous run of whole lines, from the start of the
 *  first to the line break that ends the last, trailing blanks included, that no edit rewrites:
 *  the first a chain line right under `own`'s words, of an item `own`'s holder holds, and
 *  the lazy lines after it, a heading's underline among them. Before the key,
 *  `before`'s micromark reading absorbed exactly those lines into a block of the same kind, which
 *  its box reading read as a paragraph ending right above them, so no paragraph becomes a heading
 *  and no heading a paragraph, and `kept`'s words are `own`'s, the intent's, then the words it
 *  absorbed there. A backslash that ends the box's paragraph is Dispatch's hard break there, on
 *  both sides of the comparison (`wordsBeforeBreak`). */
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
  const wasOwnWords = wasOwn === undefined ? undefined : wordsBeforeBreak(text, wasOwn);
  if (wasOwn === undefined || wasWords === undefined || wasOwnWords === undefined) return false;
  if (text.indexOf("\n", wasOwn.end) + 1 !== from || !wasWords.startsWith(wasOwnWords)) {
    return false;
  }
  return (
    kept.words === `${wordsBeforeBreak(written, own) ?? ""}${wasWords.slice(wasOwnWords.length)}`
  );
}

/** Check 2: whether micromark's reading of `written`, which `edits` write from `text`, reads each
 *  block of `compared`, as the box reads it there (`after`), as the box does: at the same place,
 *  of the same kind and words, and right in the item or quote that starts at the same place,
 *  inside as many quotes; an item with the same own words, those of the paragraph or heading it
 *  opens with, and the same task state (`taskState`). Its words are what check 2 compares, not the
 *  kind of the block that holds them: a chain line the box reads as an empty item under
 *  them, which check 2 does not compare, micromark reads as a heading's underline, but a heading
 *  holds no task, so a task's words fail there. Where micromark absorbs untouched lines into that
 *  paragraph or heading, or into a compared paragraph, it may keep them where it absorbed the same
 *  lines into a block of the same kind before the key (`absorbs`). A supplied item on that first
 *  line may be absent from micromark's items, even after a split moves it, but only inside its
 *  intended owner's validated absorption: into the paragraph right above it in that owner, its
 *  words or a later paragraph of it. That owner must itself be compared, as an affected item
 *  or the block just before one, and exist with its intended holder and quotes. Every other item's
 *  existence, holder and quotes are compared all the same.
 *  Holders are compared by where their markers stand, never by depth. Both readings read a task's
 *  empty box as words until words follow, so its task state is not compared (`boxAlone`). A block of `priors`, just before an affected item, is not
 *  compared where micromark read it otherwise than the box before the key only because its reader
 *  held indented code open at its place (`holdsCodeOpen`), and reads it
 *  just as before after the key. Returns the failure where one reads otherwise. */
export function rawReadsNamed(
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
  const rawQuotes = quoteCounts(micromarkBlocks(written));
  const boxQuotes = quoteCounts(boxBlocks(written));
  // The quotes a block stands in: those around its holder, that holder counted where it is one.
  const quoted = (block: ReadBlock, counts: ReadonlyMap<number, number>) =>
    block.holder === undefined ? 0 : counts.get(block.holder.at);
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
    const own = sibling(after.box, block, -1);
    const kept = own === undefined ? undefined : raw.leaves.get(lineStart(written, own.at));
    if (kept !== undefined && kept.holder !== owner) return false;
    // A supplied item is empty: an item with words of its own is compared by them.
    if (own === undefined || words(firstIn(after.box, block)) !== "") return false;
    const line = lineStart(written, block.at);
    return (
      written.indexOf("\n", own.end) + 1 === line &&
      isEmptyItemChain(written, line) &&
      absorbed(own, kept)
    );
  };
  // An item the key leaves as it was, which Dispatch read otherwise than the box before the key
  // just as it does now, is no difference the key makes: the box read it alike before and after,
  // and so did Dispatch, its kind, words, holder and the blocks right in it included.
  const rawBefore = identities(text, before.raw);
  const heldIn = (blocks: readonly ReadBlock[], holder: ReadBlock) =>
    blocks
      .filter((each) => each.holder === holder)
      .map((each) => `${each.kind}\t${each.reading}\t${each.words ?? ""}`)
      .join("\n");
  const alikeBefore = (
    then: ReadBlock | undefined,
    now: ReadBlock | undefined,
    thenAll: readonly ReadBlock[],
    nowAll: readonly ReadBlock[]
  ) =>
    then === undefined || now === undefined
      ? then === now
      : then.kind === now.kind &&
        then.reading === now.reading &&
        then.words === now.words &&
        (then.holder === undefined
          ? now.holder === undefined
          : place(then.holder.at) === now.holder?.at) &&
        heldIn(thenAll, then) === heldIn(nowAll, now);
  const otherwiseBefore = (block: ReadBlock, read: ReadBlock | undefined) => {
    if (block.kind !== "listItem") return false;
    const was = placeBefore(edits, block.at);
    const wasEnd = placeBefore(edits, block.end);
    if (was === undefined || wasEnd === undefined || wasEnd - was !== block.end - block.at) {
      return false;
    }
    if (edits.some((edit) => edit.start < wasEnd && edit.end > was)) return false;
    const boxThen = before.box.find((each) => each.at === was && each.kind === block.kind);
    return (
      boxThen !== undefined &&
      alikeBefore(boxThen, block, before.box, after.box) &&
      alikeBefore(rawBefore.holders.get(was), read, before.raw, after.raw)
    );
  };
  const unread = compared.find((block) => {
    if (heldOpen(block)) return false;
    const read = block.holds
      ? raw.holders.get(block.at)
      : raw.leaves.get(lineStart(written, block.at));
    if (read === undefined) return !absorbedItem(block) && !otherwiseBefore(block, read);
    const own = block.kind === "listItem" ? firstIn(after.box, block) : undefined;
    const kept = block.kind === "listItem" ? firstIn(after.raw, read) : undefined;
    const otherwise =
      (read.reading !== block.reading && !absorbed(block, read)) ||
      read.holder?.at !== block.holder?.at ||
      read.holder?.kind !== block.holder?.kind ||
      quoted(read, rawQuotes) !== quoted(block, boxQuotes) ||
      (block.kind === "listItem" && words(kept) !== words(own) && !absorbed(own, kept)) ||
      (block.kind === "listItem" &&
        !boxAlone(written, own) &&
        taskState(written, own) !== taskState(written, kept));
    return otherwise && !otherwiseBefore(block, read);
  });
  return unread === undefined
    ? undefined
    : {
        check: 2,
        later: false,
        reason: `Dispatch reads the ${unread.kind} at ${unread.at} of the form otherwise`,
      };
}

/** A shared marker identifies counterparts, not agreement: before the key, micromark can read a
 *  supplied item with other own words or under another holder. An item's own words are those of
 *  its opening paragraph or heading, as in check 2. A chain item that is neither affected
 *  nor just before one needs no equality, and neither does what it holds. */
export function agreedBefore(
  text: string,
  before: Readings,
  names: Named
): ReadonlyMap<ReadBlock, ReadBlock> {
  const box = identities(text, before.box);
  const affected = [names.item, ...names.into, ...names.moved.keys()];
  const compared = new Set([
    ...affected,
    ...affected.map((block) => sibling(before.box, block, -1)),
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
export function rawKeepsAgreed(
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

/** Whether the word that `typing` types into `written` at `word` stands in a paragraph past the
 *  start of that paragraph's words, both as `written` holds them and once typed, and changes no
 *  other block of `written`: each keeps its identity (`blockImages`), reading and holder. The
 *  typed word can change its own paragraph's marks, as where it ends a bare web address that let
 *  a mark close, so where the words start is read in `written` too. */
function typedInsideWords(written: string, typing: SourceEdit, word: number): boolean {
  const before = outline(written);
  const typed = editedText(written, [typing]);
  const after = outline(typed);
  if (before === undefined || after === undefined) return false;
  const was = before.find(
    (block) => block.kind === "paragraph" && block.at <= typing.start && typing.start <= block.end
  );
  const words = after.find(
    (block) => block.kind === "paragraph" && block.at <= word && word < block.end
  );
  if (words === undefined || words.wordsAt === word || was?.wordsAt === typing.start) {
    return false;
  }
  const { image } = blockImages(typed, after, placeAfter([typing]));
  const images = new Map<ReadBlock, ReadBlock>();
  const taken = new Set<ReadBlock>();
  for (const block of before) {
    const holder = block.holder === undefined ? undefined : images.get(block.holder);
    if (block.holder !== undefined && holder === undefined) return false;
    const found = image(block, holder);
    if (found === undefined || found.holder !== holder || taken.has(found)) return false;
    if (found !== words && found.reading !== block.reading) return false;
    images.set(block, found);
    taken.add(found);
  }
  return taken.size === after.length;
}

/** Check 4: whether a word typed at `caret` in `written` keeps every block `written` holds but
 *  the paragraph it begins (`keepsTypedBlocks`), typed as list typing types it (`listTypingEdit`).
 *  Where it changes only the paragraph it stands in, past that paragraph's start, the caret stands
 *  inside words, not where the form's words begin, which is check 1's. For a removal (`removed`),
 *  that paragraph must also stand in `home`, the image in `written` of the block the removed item
 *  stood in, or in none where it stood in none: the line the marker leaves stays in that quote,
 *  item or footnote, check 1's too. Returns the failure where it does not. */
export function typedWord(
  written: string,
  caret: number,
  removed?: { readonly home: ReadBlock | undefined }
): Failure | undefined {
  const typing = listTypingEdit(written, caret, TYPED_WORD) ?? {
    caret: caret + TYPED_WORD.length,
    end: caret,
    start: caret,
    text: TYPED_WORD,
  };
  const word = typing.start + typing.text.indexOf(TYPED_WORD);
  if (!keepsTypedBlocks(written, typing)) {
    return typedInsideWords(written, typing, word)
      ? {
          check: 1,
          later: false,
          misplaced: true,
          reason: "a word typed at the caret does not begin its paragraph",
        }
      : { check: 4, later: false, reason: "a word typed at the caret changes a later block" };
  }
  if (removed === undefined) return undefined;
  const typed = outline(editedText(written, [typing]))?.find(
    (block) => block.kind === "paragraph" && block.at <= word && word < block.end
  );
  // The word is typed past the start of the block that held the removed item, so that block
  // starts at the same offset in both texts.
  const stays =
    typed !== undefined &&
    typed.holder?.kind === removed.home?.kind &&
    typed.holder?.at === removed.home?.at;
  return stays
    ? undefined
    : {
        check: 1,
        later: false,
        misplaced: true,
        reason: "a word typed at the caret leaves the removed item's holder",
      };
}

/** Whether micromark's reading of `plain`, the plain form, still holds indented code open at `at`,
 *  the empty marker's place: it reads no item there, and the last block it reads before that line
 *  is indented code, not fenced. */
export function holdsCodeOpen(plain: string, raw: readonly ReadBlock[], at: number): boolean {
  if (raw.some((block) => block.kind === "listItem" && block.at === at)) return false;
  const line = lineStart(plain, at);
  const last = raw.filter((block) => !block.holds && block.at < line).at(-1);
  return last?.kind === "code" && codeFence(plain, last.at) === undefined;
}

/** CommonMark's HTML blocks of kinds 1 to 5, by how each opens and the condition that ends it,
 *  past which the block goes on over blank lines until its container ends: a `script`, `pre`,
 *  `style` or `textarea` tag, a comment, a processing instruction, a declaration and CDATA. Each
 *  opening pattern takes only what micromark reads before it starts to look for the end, so the
 *  end may share characters with the opening: micromark ends `<!-->` and `<!--->` from the comment's
 *  `--` and `<?>` from the instruction's `?`. It reads the `]` before CDATA's `>` in pairs, so
 *  `]]]>` ends no CDATA. */
const ENDED_HTML: readonly (readonly [RegExp, RegExp])[] = [
  [/^<(?:script|pre|style|textarea)(?=[\s>]|$)/i, /<\/(?:script|pre|style|textarea)>/i],
  [/^<!(?=--)/, /-->/],
  [/^<(?=\?)/, /\?>/],
  [/^<![A-Za-z]/, />/],
  [/^<!\[CDATA\[/, /(?:^|[^\]])(?:\]\])+>/],
];

/** Where the HTML block of kinds 1 to 5 opens, in micromark's reading of `text` (`raw`), whose last
 *  line is the one right before the line of `at`, with its end condition unmet (`ENDED_HTML`) in
 *  the block's content, its later lines' quote prefixes and indents left out, so only the end of
 *  its container, the marker at `at`, ends it there: the offset of its `<`. Undefined where no
 *  such block stands there. */
export function openHtmlBefore(
  text: string,
  raw: readonly ReadBlock[],
  at: number
): number | undefined {
  const line = lineStart(text, at);
  for (const block of raw) {
    if (block.kind !== "html" || text.indexOf("\n", block.end - 1) + 1 !== line) continue;
    const lines = linesBetween(text, block.at, block.end - 1).map((start, index) =>
      text.slice(
        index === 0 ? block.at : sourceLine(text, start).contentStart,
        lineEndAt(text, start)
      )
    );
    const source = lines.join("\n").replace(/^[ \t]+/, "");
    const opening = lineEndAt(text, block.at) - lines[0].replace(/^[ \t]+/, "").length;
    const open = ENDED_HTML.some(([opener, end]) => {
      const found = opener.exec(source);
      return found !== null && !end.test(source.slice(found[0].length));
    });
    if (open) return opening;
  }
  return undefined;
}

/** Whether a protected block that stood after the named item, outside it, changes in either
 *  reading of the form, whichever check failed first: its reading, its holder, or its list, where
 *  it joins the list of an item of another list. The box protects every such block.
 *  micromark's reading protects only blocks of check 3's pre-key agreement (`agreedBefore`). Both views
 *  follow source lineage and intentional moves (`blockImages`, `placements`), so a block a split
 *  moves from inside its item is not later damage. */
export function changesLaterBlocks(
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
    // For each list of the form, the list of the text before the key whose items it holds.
    const lists = new Map<number, number>();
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
      const later = block.at >= names.item.end && (!raw || agreed.has(block));
      if (
        later &&
        (found === undefined ||
          found.reading !== block.reading ||
          found.holder !== expected ||
          (holder !== undefined && expected === undefined))
      ) {
        return true;
      }
      if (found?.list !== undefined && block.list !== undefined && !moved.has(block)) {
        const owner = lists.get(found.list);
        if (later && owner !== undefined && owner !== block.list) return true;
        lists.set(found.list, block.list);
      }
      if (found !== undefined) images.set(block, found);
    }
    return false;
  };
  return changed(before.box, after.box, false) || changed(before.raw, after.raw, true);
}
