/**
 * The parts of the Decisions filter, by their own tokens, in the order the filter draws them
 * (root R2). A file of its own, importing nothing, so that the address of a part
 * (`issue-address.ts`'s `#part-<part>`) and the filter's model (`decisions-parts.ts`, which reads
 * `blockPath` from the address module) name the parts from one list without an import cycle.
 */
export const DECISIONS_PART_ORDER = [
  "named",
  "open_questions",
  "review",
  "yours",
  "others",
  "agents",
] as const;

/** One part of the filter, by its own token, which is its `data-decisions-part`. */
export type DecisionsPart = (typeof DECISIONS_PART_ORDER)[number];
