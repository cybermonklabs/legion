---
title: Stored display trees
parent: dispatch-server
depends_on: [dispatch-docs, dispatch-duty, dispatch-model, dispatch-pmdoc, dispatch-store]
paths: [packages/envoy/internal/dispatch/texttrees, packages/envoy/internal/dispatch/texttreefill]
---
`text_trees` is a cache of display trees keyed by the markdown's SHA-256, display mode and parser version.
The retention rule keeps a tree for up to 30 days from when it was stored, not from when its text was written, and keeps only parser versions at or above the version bound.
The bound is the newest parser version at or below the running build's version whose fill finished at least 24 hours ago.
A finished cursor with no `done_at` counts as having finished long ago; if no fill qualifies, the pass deletes nothing by version.

`texttreefill.Run` starts at boot and runs once an hour across the serving processes under the `text-tree-fill` lease.
Each pass deletes trees below the version bound and then trees past the age bound, one batch per transaction, with at most 200 rows and 8 MiB of tree data per batch unless a single row exceeds 8 MiB.
It then fills this build's parser version with the trees of non-document texts written in the last 30 days, newest first.
No document version write stores a display tree, and the fill skips document versions.

One release emptied the cache in two steps: `20261202100001_text_trees_retire` renamed the original table and installed an empty replacement under the same name, and `20261202100002_text_trees_retired_drop` dropped the retired table.
Neither migration changed the source markdown.

When an API text read needs a display tree absent from both the process's display cache and the table, it parses the markdown and answers the same tree it would have returned from storage.
The read stores the built tree in the background for later reads, including when the text is a document version's.
A `/api/v1` text read at a cut, a past time, answers the tree but stores nothing.
No `/api/v2` row reads text at a cut.
