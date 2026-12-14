import { SendStoppedError } from "./keyed-write";
import type { Write } from "./write-store";

// How the pending-writes indicator (`PendingWritesIndicator.tsx`) reads each write it lists:
// whether the write waits its turn, whether it waits for a sign-out in another tab, how much of
// its upload has gone up, and whether its row speaks Dispatch's refusal. Other surfaces share
// some of them: the issue header's writes discard a pick that is still waiting to send
// (`waitingToSend`, `features/issue/useIssueFieldWrite.ts`), and a surface that also draws a
// refusal the row speaks draws it with no `alert` role (`refusalSpokenByIndicator`). So these
// readings live here, apart from the indicator, and those surfaces read them without importing
// it.

/** Whether `row` waits its turn behind an earlier write to its target and was never sent. */
export function waitingToSend(row: Write): boolean {
  return row.status === "queued" && !row.sent;
}

/** Whether `row` waits for its person's sign-out in another tab of this browser: none of its
 *  attempts starts until that tab says how it ended (`Writes.holdFor`). A refused one waits for
 *  nothing. */
export function heldForSignOut(row: Write): boolean {
  return row.signingOutElsewhere && row.status !== "refused";
}

/** How much of `row`'s upload has gone up, while its body is still going up on its first try;
 *  `undefined` for any other write. Until an attempt of it has failed, it is uploading, not being
 *  tried again. */
export function uploadedPercent(row: Write): number | undefined {
  return (row.status === "sending" || row.status === "late") && !row.retried
    ? row.uploaded
    : undefined;
}

/** Whether the indicator lists `row` with Dispatch's refusal as its row's `alert`
 *  (`sr-shell-pending-refused`): a refused write it shows that no surface claims, which ended
 *  with Dispatch's verdict rather than stopped, interrupted or expired (`SendStoppedError`). Such
 *  a refusal is spoken once, by that row, so any other line that draws it takes no `alert`
 *  role. */
export function refusalSpokenByIndicator(row: Write): boolean {
  return (
    row.presentation === "indicator" &&
    row.status === "refused" &&
    !row.claimed &&
    !(row.refusal instanceof SendStoppedError)
  );
}
