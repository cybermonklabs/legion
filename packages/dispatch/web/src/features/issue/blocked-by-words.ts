import { MAX_ISSUE_BLOCKERS } from "@legion/contracts/dispatch-api-constants";

/**
 * What the blocked-by editor says when Dispatch refuses the list it saved
 * (`BlockedByControl.tsx`), one sentence per refusal, in place of the server's message, which
 * names the field by its wire token (`blocked_by issue CORE-9 not found`, R21). Each sentence is
 * cut where the issue it is about goes: that key is the server's detail and the reader's own
 * text, drawn between `before` and `after`. `BLOCKED_BY_INPUT` is three refusals, told apart by
 * the key it names: no issue, the issue itself, or none at all for a list over the limit; and
 * `DEPENDENCY_CYCLE` is two, the issue the list would make wait on itself, or none for a chain
 * longer than Dispatch follows (`packages/envoy/internal/dispatch/api/issue_parent.go`).
 *
 * Both issue pages say these words. Today's page says them through `BlockedByControl`, which reads
 * them here. The new issue page says them from its own list, whose `BLOCKED_BY_REFUSALS`
 * (`features/issue-page/page-words.ts`) takes this table in. The table is here, in a file of data
 * that imports only the limit its last sentence names, from the contract's constants, because a
 * chunk of today's pages may hold this file and holds nothing of the new page's word list
 * (`web/scripts/today-chunks.ts`, rule 1).
 */
export const BLOCKED_BY_REFUSAL_WORDS = Object.freeze({
  cycle: Object.freeze({
    after:
      " would then wait on itself, through the issues it waits on, its parent or its children.",
    before: "",
  } as const),
  itself: Object.freeze({
    after: " is this issue, and an issue cannot wait on itself.",
    before: "",
  } as const),
  not_found: Object.freeze({ after: ".", before: "There is no issue " } as const),
  too_deep: Object.freeze({
    after: "",
    before:
      "These issues wait on one another through more links than Dispatch follows, so it cannot check them for a loop.",
  } as const),
  too_many: Object.freeze({
    after: "",
    before: `An issue can wait on at most ${MAX_ISSUE_BLOCKERS} issues.`,
  } as const),
} as const);

/** One refusal of a blocked-by list the pages have a sentence for. */
export type BlockedByRefusalWords = keyof typeof BLOCKED_BY_REFUSAL_WORDS;
