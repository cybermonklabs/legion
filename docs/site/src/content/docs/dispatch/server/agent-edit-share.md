---
title: Agent-edit share
---
## Agent-edit share

`envoy-dispatch agent-edit-share --from <RFC 3339 time> --hours <n>` reads request-log lines from stdin and the document histories in `DATABASE_URL`.
It opens one database connection, reads each document in read-only repeatable-read transactions, runs no migration and writes no stored data.
Use a read-only login and a read replica when scanning production histories.
The command prints aggregate counts, shares and a verdict, never document text, document ids, request paths or callers.

The verdict uses the share of edits whose possible document states contain verbatim text that does not read back at its place.
It reports a low share counting definite cases and a high share adding uncertain cases, plus the share classified from each document's current stored tree.
Exit 0 means the high share and current-tree share are at most 10%; exit 1 means the low share or current-tree share is above 10%; exit 3 means the result is inconclusive or a write line exceeded the keyed-write duration bound; exit 2 means the command could not run.
Folded footnote labels have a separate bracket and warning, not part of this verdict.

`--print-filter`, with the same window flags, prints the `gcloud logging read` filter without reading stdin or opening a database.
`envoy-dispatch agent-edit-share --tally` instead counts `dispatch: agent edit` lines from stdin, reporting warm/cold paths, whole-render causes and the share naming `verbatim text`.
The tally takes no window flags and opens no database.
