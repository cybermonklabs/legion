import type { Write } from "./write-store";

// How the pending-writes indicator (`PendingWritesIndicator.tsx`) reads each write it lists:
// whether the reader sees it at all yet, whether the write waits its turn, whether it waits for a
// sign-out in another tab, and how much of its upload has gone up. Other surfaces share two of
// them: the issue header's writes discard a pick that is still waiting to send (`waitingToSend`,
// `features/issue/useIssueFieldWrite.ts`), and what a sign-out asks about and what a signed-out
// page keeps list only the writes the reader sees (`seenNow`, `app.tsx`'s `unsentChanges`,
// `KeptWrites.tsx`). So these readings live here, apart from the indicator, and those surfaces
// read them without importing it.

/** Whether the reader sees `row` now, wherever it shows (`Write.presentation`): never a quiet one
 *  (a read mark), and one shown only once refused (`once-refused`: a board's not-kept mark) only once
 *  it is, so nothing of it is named, counted or asked about while it waits its turn or is out. */
export function seenNow(row: Write): boolean {
  return row.presentation === "once-refused"
    ? row.status === "refused"
    : row.presentation !== "quiet";
}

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
