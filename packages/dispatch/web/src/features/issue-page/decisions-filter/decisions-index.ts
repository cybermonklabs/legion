import { DECISIONS_PART_ORDER, type DecisionsPart } from "./decisions-part-order";
import type { DecisionsParts } from "./decisions-parts";

/**
 * The Decisions view's index (design part 3.2, the Parts section of the Contents pane and the
 * Outline sheet): one line for each part of root R2 the view draws, in the view's order, with how
 * many entries it holds. It is read from the parts the view draws (`decisionsParts`, as
 * `useDecisionsEntries` hands them over the tree the Decisions filter leaves), so it narrows with
 * the view's filter, and a part the view does not draw - one that holds nothing - has no line.
 * The node an address names outside every part (`named`) is no part. Pure: the slot draws it,
 * and the unit rows read it.
 */

/** A part the index can name: every part but the address's own node. */
export type IndexedPart = Exclude<DecisionsPart, "named">;

/** One line of the Parts index. */
export interface DecisionsIndexLine {
  readonly count: number;
  readonly part: IndexedPart;
}

/** The Parts index of `parts`. */
export function decisionsIndex(parts: DecisionsParts): readonly DecisionsIndexLine[] {
  return DECISIONS_PART_ORDER.flatMap((part) =>
    part === "named" || parts[part].length === 0 ? [] : [{ count: parts[part].length, part }]
  );
}
