/**
 * The names of Details' controls that a test or another control finds them by, in a module that
 * imports only the words both issue pages say (`../issue/shared-page-words.ts`): the browser
 * tests import these, and `IssueMargin.tsx`, which draws Referenced by's count, reaches the
 * document schema's JSON (through `ReferencedBy`), which Playwright's Node does not load.
 */

import { SHARED_CONTROL_LABELS, SHARED_PROPERTY_LABELS } from "../issue/shared-page-words";

/**
 * The name the blocked-by control answers to: the word it shows and what it opens, in the words
 * the box it opens is named by ("Issues CORE-1 waits on"), so a voice user saying what they read
 * presses it (WCAG 2.5.3) and every reader hears one sentence: "Add issues CORE-1 waits on". The
 * sidebar's Blocked by row draws that control on both issue pages (`issue/BlockedByControl.tsx`),
 * and the rows that read a control by this name read it there (`e2e/issue-page-h.e2e.ts`,
 * `e2e/header-ask-card.e2e.ts`).
 */
export function blockedByControlName(issueKey: string, blockerCount: number): string {
  const verb = blockerCount === 0 ? SHARED_CONTROL_LABELS.add : SHARED_CONTROL_LABELS.edit;
  return `${verb} issues ${issueKey} waits on`;
}

/** The text and name of Referenced by's control: its label, and how many rows the list it opens
 *  shows (`listedEdges`) once that list has been read; undefined before then, when the control
 *  reads its label alone. A count of zero is the fact Details draws in place of a control. */
export function referencedByControlName(count: number | undefined): string {
  return count === undefined
    ? SHARED_PROPERTY_LABELS.referenced_by
    : `${SHARED_PROPERTY_LABELS.referenced_by} (${count})`;
}
