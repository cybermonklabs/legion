---
title: Agent-edit share
---
## Agent-edit share

`envoy-dispatch agent-edit-share --from <RFC 3339 time> --hours <n>` reads request-log lines from stdin and the document histories in `DATABASE_URL`.
It reads each document in read-only repeatable-read transactions, runs no migration and writes no stored data.
It holds a database connection only across reads that follow one another, and closes it before it computes on what it read, so it holds at most one connection and none idle while it computes.
Use a read-only login and a read replica when scanning production histories.
The command prints aggregate counts, shares and a verdict, never document text, document ids, request paths or callers.

An agent edit is an edit line answered 200.
Edit lines answered a server error or 499 leave the edit's outcome unknown: the command prints their count by status and keeps them out of every share.
The verdict uses the share of agent edits whose possible document states contain verbatim text that does not read back at its place.
It reports a low share counting definite cases and a high share adding uncertain cases.
It also reports the share classified from each document's current stored tree, low and high; the high share counts an edit whose document's current tree is unknown as flagged.
Exit 0 means the high share and the high current-tree share are at most 10%; exit 1 means either is above 10%; exit 3 means the result is inconclusive, because the window holds no agent edit or a write line exceeded the keyed-write duration bound; exit 2 means the command could not run.
Folded footnote labels have a separate bracket and warning, not part of this verdict.

`--print-filter`, with the same window flags, prints the `gcloud logging read` filter without reading stdin or opening a database.
`envoy-dispatch agent-edit-share --tally` instead counts `dispatch: agent edit` lines from stdin, reporting warm/cold paths, whole-render causes and the share naming `verbatim text`.
The tally takes no window flags and opens no database.
