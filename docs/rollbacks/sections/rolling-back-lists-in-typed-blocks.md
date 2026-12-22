# Rolling back lists in typed blocks

This Dispatch release lets a requirement, a check, a plan task and a reading hold any block a decision holds, a list among them: each type's `content_versions` entry `block+` is read and created from block schema version 20 (`internal/dispatch/pmdoc/schema/blocks.json`).
The build before this release reads a document that holds such a block as outside its schema.

A rollback here is an operator's start of the earlier image on the database this release migrated.
The Compose deployer refuses that start by its own rule (`packages/envoy/deploy/README.md`).
Its migrations need no SQL to roll back: the `content_versions` entries are additive, and the earlier build skips them, as each migration's header says.

**While both builds serve, every page is read-only.**
The page admission over the live servers admits no page of either build as writable while a server of each is live ([Two builds at once](https://github.com/cybermonklabs/legion/blob/main/docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once), "Content shapes").
Once the last server of this release stops, a page of this release stays read-only until it reloads onto the earlier build's page.

**On the earlier build, a document that holds a list is outside the schema.**
It answers `409 DOC_SCHEMA` on that build's routes, and its document socket closes with `4409` before any sync.
Agents' reads of such a document, the Legion daemon's among them, answer `DOC_SCHEMA` there too, so work whose plan holds a list waits for the roll forward.
That build refuses a write that puts a list in one of the four types, and every other document works there as before.
It offers every reader of a document outside its schema a repair upload that replaces the whole document, and takes that upload from any signed-in caller, so a repair or a rebuild asked of it rewrites such a document without its lists.
A list dropped so stays in the document's numbered versions; write it back from them after the roll forward, since the earlier build refuses it.

**A page's unsent edits stay out of the earlier build's page.**
A page of this release keeps its unsent edits in an IndexedDB database of its own, `dispatch-pending-rows`, which the earlier build's page never opens, so a reload onto that page never restores an edit that holds a list.
A page of this release finds them there again after the roll forward.

**Roll forward by starting this release's image again.**
Every document that holds a list opens and is editable again.
