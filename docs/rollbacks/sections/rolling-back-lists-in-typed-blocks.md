# Rolling back lists in typed blocks

This Dispatch release lets a requirement, a check, a plan task and a reading hold any block a decision holds, a list among them: each type's `content_versions` entry `block+` is read and created from block schema version 23 (`internal/dispatch/pmdoc/schema/blocks.json`).
The build before this release reads a document that holds such a block as outside its schema.

A rollback here is an operator's start of the earlier image on the database this release migrated.
The Compose deployer refuses that start by its own rule (`packages/envoy/deploy/README.md`).
Its migrations need no SQL to roll back: the `content_versions` entries are additive, and the earlier build skips them, as each migration's header says.

**Stop this release's processes cleanly first.**
Stop each process of this release with `SIGTERM`, so that it settles its rooms and stores each document's last edits as a version before it exits.
A list that no version holds, such as one typed in the two seconds before a process stopped without settling, is not restored by anything below.

**While both builds serve, every page is read-only.**
The page admission over the live servers admits no page of either build as writable while a server of each is live ([Two builds at once](https://github.com/cybermonklabs/legion/blob/main/docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once), "Content shapes").
Once the last server of this release stops, a page of this release stays read-only until it reloads onto the earlier build's page.

**On the earlier build, a document that holds a list is outside the schema.**
Its text and document reads of such a document answer `409 DOC_SCHEMA`, and its document socket closes with `4409` before it sends any of the document.
A block read by version number, such as the Legion daemon's read of a plan, answers `409 DOC_NEWER_CONTENT` for a version that declares this release's schema version, so work whose plan holds a list waits for the roll forward.
A plain read of a version still answers its stored Markdown, lists included.
That build refuses a write that puts a list in one of the four types, and every other document works there as before.
It offers every reader of a document outside its schema a repair upload, which replaces the whole document from its Markdown without its lists, and it takes that upload from any signed-in caller, so a repair or a rebuild asked of it rewrites such a document without its lists.

**A page's unsent edits stay out of the earlier build's page.**
A page of this release keeps its unsent edits in an IndexedDB database of its own, `dispatch-pending-rows`, which the earlier build's page never opens, so a reload onto that page never restores an edit that holds a list.
A page of this release finds them there again after the roll forward.

**Roll forward by starting this release's image again.**
Every document that holds a list opens and is editable again.
Within one pass of its cursor, this release marks each document whose block index, windows or mention excerpts the earlier build wrote without the widened content its latest version holds, and the block index derives that document again in its next round; the `dispatch: block index` line counts the documents it marked as `rederived=`.

**Restore a dropped list from the document's versions.**
A block that a repair or an older page removed during the roll or the rollback stays in each version that held it.
A day after the last roll forward, run `envoy-dispatch widened-losses --since <this release's first start>` once, with `DATABASE_URL` naming the database.
It prints one line for each block that a version written since that time held with widened content and the document's current version lacks, or holds without it: the document's id, its key, the block's id and the newest version that holds the block.
It also prints an `unreadable` line for each version it cannot read, and a `settlement owed` line for each document whose live text can be ahead of the version it compared, so run it again once that document settles.
Check each listed block before you restore it.
The listing also names lists that people removed on purpose: leave those out.
Run it a day after the roll forward, since a repair can reach a process of this release as an ordinary replacement and a keyed write retries for a day, and this release refuses neither.
A person inserts the block from that version into the current document, through the editor or the edits route's anchored insert, which keeps the edits made since; never restore the whole older version.
