/**
 * What an issue's due date control says when Dispatch refuses the day it saved, one sentence per
 * refusal Dispatch gives a code of its own, in place of Dispatch's message, which names the field
 * by its wire token. `input` is `DUE_DATE_INPUT`: a value that is no day of the calendar written
 * `YYYY-MM-DD` (`parseIssueDueDate`, `packages/envoy/internal/dispatch/api/issue_due_date.go`).
 * The same day sent again is refused again, so a line that says one of these offers no Retry
 * (`DueDateControl`).
 *
 * Both issue pages say these words. Today's page says them through `DueDateControl`, which reads
 * them here. The new issue page says them from its own list, whose `DUE_DATE_REFUSALS`
 * (`features/issue-page/page-words.ts`) takes this table in. The table is here, in a file of data
 * that imports nothing, because a chunk of today's pages may hold this file and holds nothing of
 * the new page's word list (`web/scripts/today-chunks.ts`, rule 1).
 */
export const DUE_DATE_REFUSAL_WORDS = Object.freeze({
  input: "Dispatch takes a due date only as a day of the calendar.",
} as const);

/** One refusal of a due date that the pages have a sentence for. */
export type DueDateRefusalWords = keyof typeof DUE_DATE_REFUSAL_WORDS;
