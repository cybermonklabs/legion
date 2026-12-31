---
title: Agent-edit share
---
## Agent-edit share

`envoy-dispatch agent-edit-share --from <RFC 3339 time> --hours <n>` says which share of a day's agent edits changed a document that Dispatch must render whole.
It reads the lines of Dispatch's log on stdin and the documents' stored history from `DATABASE_URL`.
It prints counts, shares and a verdict, and never a document's text, a document id, a request path or a caller.

`--print-filter`, with the same window, prints the Cloud Logging filter that selects the lines, and reads nothing:

```sh
filter="$(envoy-dispatch agent-edit-share --from "$from" --hours 24 --print-filter)"
gcloud logging read "$filter" --format=json |
  jq -r '.[] | .textPayload // (.jsonPayload | tojson)' |
  envoy-dispatch agent-edit-share --from "$from" --hours 24
```

Each line must be a line of the server's log, in the JSON form or in the older text form.
A line that is neither ends the command, since a partial log would give a partial share.

### The database it reads

The command runs no migration and writes nothing.
It reads each document in read-only, repeatable-read transactions, so give it a read-only login, and a read replica for a production database.
The login needs `SELECT` on `artifact_versions`, `artifact_version_forms`, `doc_updates` and `doc_guarded_ranges` alone.
It opens one connection at a time and closes it before it judges what it read.
It reads the documents under the block schema of its own build, so run a build at least as new as the server's.

### The shares

An agent edit is an edit line of an agent that was answered 200.
An edit answered 499 or a server error may or may not have been stored: the command counts these by status and leaves them out of each share.

The access log does not say which stored state an edit started from, so the command takes each state that the edit could have read or written.
An edit is flagged where each of these states holds text that is written as it stands and does not read back at its place.
Where the states differ, or one of them cannot be read, the edit is uncertain: the low share leaves it out and the high share counts it.

- `share` and `narrowed share` count by the states at the time of the edit.
  The first flags each block that holds such text, the second only a block that does not read back.

- `narrowed current trees` counts by each document's newest stored state.

- `current trees holding` counts the edits whose document now holds a block that reads as none or as several, a text that carries one mark type twice, or a block whose rendering the parser refuses.
  Its `any` line also counts the flagged edits and those whose document has no readable state.

- `folded labels` counts the documents where two spellings of a footnote label read as one.
  It does not change the verdict.

|Exit|Verdict|
|---|---|
|0|The high narrowed share, the high share by the current trees and the `any` share are each at most 10%.|
|1|One of them is above 10%.|
|2|The command could not run.|
|3|Inconclusive: the window holds no agent edit, or a request ran longer than 10 minutes.|

### The bounds of a state

The stored rows carry times of their own, which are not the request's, so the command widens the range of each edit:

- 2 seconds at each end, since a server's clock and the database's can differ.

- 10 minutes and 10 seconds before it for a stored version, because a version carries the time its transaction started and a keyed write can run for 10 minutes and then record its answer.

- 15 minutes after it for a stored update, which a document's room can hold before it stores it.

The filter asks for the lines of 15 minutes before and after the window, since a line is written when its request ends.
The report names what these bounds do not cover on its `residue` lines.

### Whole renders in the log

`envoy-dispatch agent-edit-share --tally` counts the `dispatch: agent edit` lines on stdin instead.
It prints the edits of a document that was in memory (`warm`) and of one that was not (`cold`), and the causes of each whole render.
It takes no window and opens no database.
