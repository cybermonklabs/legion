// A row of the expert-path report for a read of the release before: that build's Inbox page reads
// GET /api/v1/inbox, and since request logs of that build are still in the report's window, the
// report keeps that read's row in the Inbox first screen, with samples or without. The row is data
// and calls nothing, so the acceptance driver's search for callers of the reads this release
// replaced spares this file by its path (`e2e/acceptance/one-inbox-callers.sh`, `callers_spared`).

export const inboxReadRow = ["Inbox first screen", "Server GET /api/v1/inbox"] as const;
