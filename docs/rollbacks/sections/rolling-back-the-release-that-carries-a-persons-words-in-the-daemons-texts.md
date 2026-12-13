# Rolling back the release that carries a person's words in the daemon's texts

**Do not pin an earlier image over a database that this release used.**
To undo part of this release, release a later version that reverts that part, and deploy that version.
The migrations' headers hold their schema effects, compatibility rules, ways back and any cleanup needed before a roll forward.
Run selected ways back only under [the database-wide rollback procedure](../../kubernetes.md#the-ways-back-a-rollback-runs); they do not make an earlier image able to decode this release's queued payloads.

This release writes each daemon text from a record of facts.
A text about a person's act carries the words of that act's Dispatch event: an ask's answer, a thread reply, a decline's note or a document review's reason.
The daemon keeps those words whole and bounds them when it renders the text, in separate attributed blocks.
A row recorded before the release can hold no words, author or time; the text then gives the act and its reference without inventing them.
An old queued task that is already text remains text, and older structured payloads remain readable by this release.
That forward compatibility does not let an earlier image read a payload that this release writes.

## Why re-pinning the earlier image fails

An earlier release decodes outbox payloads strictly (`DisallowUnknownFields` in `record/outbox.go`).
The new fields occur at the top of notices and role messages and inside their nested records and lists.
The payload types in `internal/record` and the kind records in `internal/texts` define them; no statement strips every new field from every affected row.
The text of a task itself is not decoded, so a task record sent as text adds no rejected payload key by itself.
The structured fields beside that text can still prevent an older reader from decoding its row.

A row with a field the earlier release does not know fails at every attempt and retries on its backoff.
A notice row also fails the project's state read through `WaitingNotices` and `pacedCatchUps`, so one row can fail `GET /legion/v1/state` for the whole project.
The earlier release's `releaseWaiting` decodes the notices waiting for ready architects too.
One rejected row makes that pass log `release the notices waiting for ready architects` and leaves those notices to their own delays.
A root architect's queued start that names a kept decision with the new words can also fail the project's whole admission pass: `RoleRuns` decodes queued starts while `readSlotHolders` reads each slot holder's architect.
Deleting or stripping one kind of row does not establish a safe rollback for the others.

## If an earlier image nevertheless ran

Its reads and writes name only columns it knows.
The added nullable columns therefore do not by themselves stop it from reading or writing its project's rows.
A migration acts once on the shared database, while each daemon acts only on its own project's rows.
A different project that stayed on the earlier image can keep running without decoding another project's queued rows.

An earlier daemon can leave an old act's words, author or report time beside a newer act that it writes.
Before a roll forward, stop each daemon that ran that image and take the cleanup steps in the affected migration headers, once for each such project with that project's key.
Other projects keep their words, authors and times.
Clearing words leaves the next text with the act and its reference but no quoted words; the reader reads those in Dispatch.
Clearing a report time leaves its summary and author without a time.
Clearing a gate's document issue makes the next text resolve the document from the store, else Dispatch at the send, else its bare artifact reference, until an approval records the issue again.
A drift item's recorded round fences it from a newer round, and a plan version is never overwritten for another document, so neither needs such a clear.

The earlier release reads a review decision with no refusal of unknown keys, but a write drops the added `author`, `person`, `submittedAt`, `bodyCut` and `id` keys.
After the roll forward, a task gives such a decision's review body as the earlier release stored it, without the lost attribution.
The whole decision is replaced together, so no older attribution stays beside a newer review.

Where a selected older way back drops a table, run each selected way back of a migration that added a column to that table first, as the printed order and their headers require.
Its version row must be re-armed with its column: otherwise the roll forward creates the table without that column and skips the migration that would add it.
The migration headers are the only source of those statements.
