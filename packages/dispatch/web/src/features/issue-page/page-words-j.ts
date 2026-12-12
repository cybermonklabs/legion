/**
 * Part J's words for the new issue page. `page-words-parts.ts` joins them into `page-words.ts`.
 *
 * - `add` holds the part's new keys for the tables of `page-words.ts`. Key them by the table's
 *   name, and nest them as the table is: `add: { CONTROL_LABELS: { load_older: "Load older" } }`.
 * - A table of the part's own is a named export of this file. Make it with `freeze` from
 *   `./page-structure`. List it in `unasked` if the page draws it on load, or in `answers` if
 *   the page draws it only after an act of the reader. `page-words.ts` exports it again.
 * - Put a new key for a table of this file in this file, from any pull request.
 * - Import nothing from `page-words.ts`, not even a type. Import only the type `PartWords` from
 *   `./page-words-parts`, and values from `./page-structure`. A value import from
 *   `page-words.ts` or `./page-words-parts` makes an import cycle.
 */
import type { PartWords } from "./page-words-parts";

export default {
  add: {
    VERIFICATION_WORDS: {
      /** After a count of checks, which every count of them is written with: "1 check", "6
       *  checks". */
      check_many: "checks",
      check_one: "check",
      /** The link from a statement's proof context to the same statement in the Spec view
       *  (R5.4): Verification draws its words as context, and Spec is where it is read and
       *  acted on. */
      open_in_spec: "Open in Spec",
      /** The control under a check's first 50 results, and each 50 after them, that draws the
       *  next 50 in place, before the exact count of those still to draw and `results_left`:
       *  "Show the next 50 · 13 left" (R5.6). Paging is no fold: what it draws stays drawn. */
      next_results: "Show the next 50",
      results_left: "left",
    },
    STATE_LINES: {
      /** What the Spec view says over its columns, on load as much as later, of a group of its
       *  reads that stands failed, beside one Retry for the group
       *  (`spec-filter/SpecFilterBody.tsx`): the spec's blocks and their coverage, and the results
       *  and the Verification document's blocks. The second is not the outline's
       *  `results_unreadable`, which names the results read alone. */
      statements_unreadable: "Could not load the statements.",
      spec_results_unreadable: "Could not load the results.",
      /** A legacy results read has no version selector, so its current results cannot prove
       *  statements at a saved cut. The canonical versioned read supplies that evidence. */
      historical_results: "Results are unavailable at this version.",
    },
    CONTROL_LABELS: {
      /** The labels of the two rows under the sentences, each a control that turns a filter on:
       *  "How it gets done" the Plan filter, "What you will be shown" the Verification filter. */
      in_short_how: "How it gets done",
      in_short_shown: "What you will be shown",
    },
    GAP_LINES: {
      /** A check whose `serves` names no target at all (`tree-drafts.ts`'s `servePlacements`):
       *  it proves no statement, so it stands under the issue with nothing to prove. A check
       *  whose `serves` names a target that is no statement carries `serves_not_requirement`
       *  instead. */
      serves_nothing: "This check names no statement it serves.",
    },
    GAP_WORDS: {
      /** The check names nothing it serves, so no statement stands behind it. */
      serves_nothing: "No statement",
    },
  },
  unasked: [],
  answers: [],
} as const satisfies PartWords;
