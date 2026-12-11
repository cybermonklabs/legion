import type { Decision, DecisionEntry } from "../../api/types";

/**
 * One decision of the decisions read, built by hand, which the decision card's own tests read
 * (`DecisionCard.test.tsx`, `adapters.test.ts`, `change-anchor.test.ts`) and the Decisions
 * filter's fixtures and tests import from here
 * (`issue-page/decisions-filter/decisions-fixtures.ts` exports none of it). It lives here, so no
 * file under `features/decision-card/` imports one under `features/issue-page/` (R22).
 */

export const KEY = "CORE-1";

/** The address of one agent's decision, which is one `decision` block of the issue's spec. */
export const decisionRef = (block: string) => `dispatch://${KEY}/spec#b-${block}`;

/** A decision as a case writes it: the read's `Decision`, and who decided it where the case names
 *  someone other than the decider the entry built of it gives it. */
export type MadeDecision = Decision & { readonly decided_by?: DecisionEntry["decided_by"] };

/** One agent's decision, a `decision` block of the spec, as the decisions read answers it: it
 *  waits for review unless the case says otherwise. A case that names a person in its
 *  `decided_by` makes it that person's decision, which the server answers as waiting for none,
 *  so that case says `waiting_review: false` as well. */
export function decision(block: string, partial: Partial<MadeDecision> = {}): MadeDecision {
  return {
    asks: [],
    block_id: block,
    changed_at: "2026-11-10T12:00:00Z",
    changed_version: 1,
    heading: `The decision ${block}.`,
    kept: null,
    kind: "agent",
    links: [],
    ref: decisionRef(block),
    replaced: false,
    text: `:::decision{#${block}}\nThe decision ${block}.\n:::\n`,
    text_sha256: `sha256:${block}`,
    unsure: false,
    waiting_review: true,
    ...partial,
  };
}
