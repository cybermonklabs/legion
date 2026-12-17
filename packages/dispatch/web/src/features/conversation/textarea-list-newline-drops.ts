import { splitMarks } from "./textarea-list-inline";
import type { CutWords, SplitBytes } from "./textarea-list-newline-bytes";
import type { MarkCut } from "./textarea-list-newline-mark-runs";
import { fewestDrops } from "./textarea-list-newline-mark-split";
import {
  keptLeavingOut,
  nestsInKind,
  readLeftOut,
  type SplitWords,
} from "./textarea-list-newline-runs";
import { paragraphRuns } from "./textarea-list-pairing";

/**
 * The marks a split of a paragraph may leave out, as the newline key's byte rule judges them
 * (`textarea-list-newline-bytes.ts`): an emphasis or a strong beside the cut that a mark of its
 * kind further out still gives its words, only where no spelling of the side keeps every mark,
 * and no more of them, by count, than the fewest any choice of the side leaves out, which the mark
 * split's pass counts from the run table (`fewestDrops`), the check's one call into the pass. Which
 * marks a side leaves out is read from GFM's reading of the written words (`readLeftOut`), and
 * whether those words keep every other mark is read back with micromark (`keptLeavingOut`).
 */

/** An emphasis or a strong beside the cut on a side of a split, which the cut stands in or which
 *  closes or opens where the split writes: its place among the paragraph's marks, where its
 *  opening and its closing delimiters stand in the form, or would stand where the side leaves it
 *  out (`places`, `dropped`, `ByteChanges`' `nested`), as the byte rule holds the form's bytes, and
 *  whether it is the split item's (`left`) or the new item's. */
export interface SideMark {
  readonly mark: number;
  readonly places: readonly [number, number];
  readonly dropped: boolean;
  readonly left: boolean;
}

/** What `split` writes at its cut as the pass reads a writer's place (`MarkCut`), from the form:
 *  the marks the cut stands in, where the split item's words end and the new item's start, and
 *  the characters right beside the delimiters the form writes there, "" at a line's start or end. */
function markCut(split: SplitBytes, words: CutWords, marks: readonly SideMark[]): MarkCut {
  const { cut, nodes, text, written } = split;
  const { leftEdge, marks: all, rightEdge, spanning } = words;
  const charAt = (at: number) => (/^[\r\n]?$/.test(written[at] ?? "") ? "" : written[at]);
  const spans = new Set(spanning);
  const block = (left: boolean) =>
    marks.filter((each) => each.left === left && !each.dropped && spans.has(all[each.mark]));
  const width = (mark: number) => all[mark].open[1] - all[mark].open[0];
  const closers = block(true);
  const openers = block(false);
  const after =
    closers.length === 0
      ? ""
      : charAt(Math.max(...closers.map((each) => each.places[1] + width(each.mark))));
  const before =
    openers.length === 0 ? "" : charAt(Math.min(...openers.map((each) => each.places[0])) - 1);
  return {
    after,
    before,
    cut: leftEdge ?? cut,
    innerAfter: after,
    innerBefore: before,
    marks: splitMarks(text, nodes, cut).marks,
    openingEscaped: false,
    resume: rightEdge ?? cut,
  };
}

/** Whether the words of `split` keep every mark of the words it cut, over each character as many
 *  times, but for the emphases and strongs each side leaves out as GFM reads its words, each of
 *  them one of `nested`, those beside the cut that a mark of their kind further out still gives
 *  their words (`readLeftOut`, `keptLeavingOut`), and whether each side leaves out, by count, no
 *  more of them than the fewest any choice of its marks does (`fewestDrops`). `marks` are the
 *  emphases and strongs beside the cut as the byte rule holds the form's bytes (`SideMark`): those
 *  of a side where it leaves out none of `nested` are none. Only words that nest an emphasis or a
 *  strong in one of its kind read otherwise here than check 1's runs read them (`keptAcross`). */
export function marksKept(
  split: SplitBytes,
  words: CutWords,
  nested: readonly number[],
  marks: readonly SideMark[]
): boolean {
  const { box, cut, left, nodes, rest, text } = split;
  if (!nestsInKind(nodes)) return true;
  const read: SplitWords = {
    box,
    cut,
    left: left?.words ?? [],
    nodes,
    rest: rest?.words ?? [],
    text,
  };
  const covered = new Set(nested);
  const candidates = marks
    .filter((each) => covered.has(each.mark))
    .map((each) => ({ left: each.left, ...words.marks[each.mark] }));
  const out = readLeftOut(read, candidates);
  if (out === undefined || !keptLeavingOut(read, out)) return false;
  if (out.length === 0) return true;
  const scopes = fewestDrops(text, nodes, paragraphRuns(text, nodes), markCut(split, words, marks));
  for (const { left: leftSide, right } of scopes) {
    for (const [side, onLeft] of [
      [leftSide, true],
      [right, false],
    ] as const) {
      const judged = new Set(side.marks);
      const count = out.filter((each) => each.left === onLeft && judged.has(each.open[0])).length;
      // A side that leaves out none leaves out no more than any choice.
      const fewest = count === 0 ? undefined : side.drops();
      if (fewest !== undefined && count > fewest) return false;
    }
  }
  return true;
}
