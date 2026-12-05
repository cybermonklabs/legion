import { CONTROL_LABELS, DECISIONS_WORDS, sentenceCase } from "../page-words";
import type { ViewFilter } from "../view-row-tools";
import { decisionsIndex, type IndexedPart } from "./decisions-index";
import { DECISIONS_PART_ORDER } from "./decisions-part-order";
import type { DecisionsParts } from "./decisions-parts";

/**
 * The Decisions view's states in the view row's Filter menu (design parts 5 and 5.6): its parts,
 * each with how many entries it holds, and what each leaves of the view. `?state=` holds the one
 * on (`view-row-tools.tsx`). Pure: the body, the Parts index and the unit rows read the same rules.
 */

/** Every part the menu can turn on, in the view's order: every part but the address's own node,
 *  which outranks the view and stands in no part. */
export const DECISIONS_STATES: readonly IndexedPart[] = DECISIONS_PART_ORDER.filter(
  (part): part is IndexedPart => part !== "named"
);

/** A part's name, as the view heads it and its index line and the menu name it. */
export function partWord(part: IndexedPart): string {
  return part === "agents"
    ? sentenceCase(DECISIONS_WORDS.agents_many)
    : DECISIONS_WORDS.parts[part];
}

/** What the Decisions view hands its Filter control (`ViewFilter`): "All" with every entry its
 *  parts hold, then each part the view draws, in its order, with how many entries it holds, out
 *  of all of them (`decisionsIndex`, which draws no part that holds nothing). Its entries are of
 *  several kinds, so the counts are in no noun. No parts, while the view's reads are out, offer
 *  none. */
export function decisionsFilter(parts: DecisionsParts | undefined): ViewFilter {
  const lines = parts === undefined ? [] : decisionsIndex(parts);
  if (lines.length === 0) return { groups: [] };
  const all = lines.reduce((sum, line) => sum + line.count, 0);
  return {
    all,
    groups: [
      {
        heading: CONTROL_LABELS.index_decisions,
        states: lines.map(({ count, part }) => ({ count, token: part, word: partWord(part) })),
        total: all,
      },
    ],
  };
}

/** `parts` as part `on` leaves them: that part's entries, and the node the address names, which
 *  outranks the view; every part as it is under none. */
export function narrowedParts(parts: DecisionsParts, on: IndexedPart | undefined): DecisionsParts {
  if (on === undefined) return parts;
  return {
    agents: on === "agents" ? parts.agents : [],
    named: parts.named,
    open_questions: on === "open_questions" ? parts.open_questions : [],
    others: on === "others" ? parts.others : [],
    review: on === "review" ? parts.review : [],
    yours: on === "yours" ? parts.yours : [],
  };
}
