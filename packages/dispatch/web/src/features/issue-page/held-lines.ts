import { createContext, useContext } from "react";

import type { DisplayTree } from "../../api/types";
import { headlineNow, type ReferenceNaming } from "../refs/markdown-engine";

/**
 * The line a block chip holds its place with until the page's names read has named its target
 * (R3, the architect's choice 1 on the check row that grew by a line at `da175e7a`): each block of
 * this issue the tree holds, by its address, read from the tree's own reading of the block's words
 * (`TreeNode.tree`) as the names store reads a block's line from the names read's reading of it
 * (`refs/reference-names.tsx`'s `chipLineReading`): its first block that holds words
 * (`firstWordedBlock`). A row's tie names a block only once that read answers (`NodeRow.tsx`'s
 * `Chip`), and drew nothing before, so a trail grew by every chip's words as the names came, ran
 * past the words' last line and took a line of its own. With this line a chip is drawn from the
 * first drawing with the tree's name of its block, invisible, and shown once the names read has
 * named it.
 *
 * The tree's owner holds it for the page (`issue-tree-owner.tsx`), so a slot drawn with no owner
 * above it, as an existing case draws one, holds none and draws its chips as before. It holds none
 * either while the names read stands refused, which names no chip: a chip drawn invisible then
 * would stay so with the load ended, where the page draws nothing.
 *
 * While the outline's first screen's prefix stands without the rest of the tree
 * (`outline-first-screen.ts`), a chip of the prefix may name a block outside it: the line of such
 * a block is read from the answer, by its address, through the placement pass's index of the
 * whole answer (`readingOf`), so the chip holds its place from the first drawing as it would
 * under the whole tree.
 *
 * The provider that builds the lines from the tree is `held-chip-lines.tsx`'s; this module holds
 * what reads them, and imports nothing of the page's model, so a row's words read the lines of
 * the blocks they cite (`RowText.tsx`) and still import none of it (`RowText.closure.test.ts`).
 */
export const HeldChipLines = createContext<HeldLines | undefined>(undefined);

/** The line held for each block by its address (`HeldChipLines`). */
export type HeldLines = Pick<ReadonlyMap<string, DisplayTree>, "get">;

/** The lines the tree holds for its blocks (`HeldChipLines`), or undefined where no owner holds
 *  lines or the names read stands refused: for a caller that looks up the blocks it cites. */
export function useHeldChipLines(): HeldLines | undefined {
  return useContext(HeldChipLines);
}

/** How a held line is read as words: as the names store reads the line it projects beside a
 *  block's name (`refs/reference-names.tsx`'s `useReadingName` under its `NAME_NAMING`), so a
 *  name inside the line resolves nothing. */
const LINE_NAMING: ReferenceNaming = { names: new Map(), readsNone: true };

/** Each held line's words, read once for each line (`heldLineWords`): `null` for a line that reads
 *  as no words. */
const wordsOfLine = new WeakMap<DisplayTree, string | null>();

/**
 * The words `line`, a line the tree holds for a block (`HeldChipLines`), reads as: the words the
 * names store projects beside the block's name once the names read answers
 * (`KnownReferences.lines`), read now by the engine. Undefined while the engine loads, and for a
 * line that reads as no words. A row's words draw a block they cite as a chip in place by these
 * words until the store holds its line (`RowText.tsx`'s `useHeldKnownReferences`), so the chip
 * holds from its first drawing the words the names read names it by, and the words after it move
 * no line when that read answers (R3). Each line is read once, however many rows cite its block,
 * as the store projects each name once (decision 102).
 */
export function heldLineWords(line: DisplayTree): string | undefined {
  let words = wordsOfLine.get(line);
  if (words === undefined) {
    const headline = headlineNow(line, Number.POSITIVE_INFINITY, LINE_NAMING);
    if (headline === undefined) return undefined;
    words = headline.text === "" ? null : headline.text;
    wordsOfLine.set(line, words);
  }
  return words ?? undefined;
}
