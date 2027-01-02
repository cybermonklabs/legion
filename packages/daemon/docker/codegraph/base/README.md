# codegraph-base

The pod step of INFRA-6812. It gives a checkout of a listed repository a CodeGraph index that starts from a verified
base in the pod store, then runs stock sync on the checkout's own changes. The comments in `lib/prepare.mjs` and
`lib/podstore.mjs` describe the steps and the store.

## Shared-page indexes and moved checkouts

Where the image installs the cgcow layer (`../cgcow`), `prepare` makes `.codegraph/codegraph.db` a pointer to a
container that holds only the checkout's changed pages, over a base in the pod store.

- When the checkout and the store are on one filesystem, the container keeps a hard link to the base (`base_ref`
  "link"). gc can delete the store's name of that base; the link keeps the data, and the base does not count toward
  the store's limit.
- When they are on two filesystems, the container names the base by its store path (`base_ref` "path"). A reader
  record in the store, `<repository dir>/readers/<sha256 of the container path>.json`, keeps that base while the
  pointer next to the container names it.

A reader record names the container by its absolute path. After you move a checkout with a path-mode index, the next
`codegraph` read in it (a query, search or other read, or sync, through the image's `codegraph`) rewrites the record at
the new path. Until then, gc keeps the base for **24 hours** after the old path went (`READER_GRACE_MS`). If nothing
reads the moved checkout's index in those 24 hours, gc deletes the base. The index then fails with
`cgcow: base missing or unreadable` when SQLite opens it directly. The next `codegraph` read through the image's
`codegraph` finds no usable index and installs it again, as do `codegraph init` and `codegraph-base prepare`.

The rewrite waits up to 10 seconds for the pod store's lock of the base's repository. If another process holds that
lock for the whole wait, the read goes on without the rewrite and prints one line on stderr:
`codegraph-base reader: the pod store's lock stayed busy for 10 s, ...`. The next read tries again. If no read succeeds
in the 24 hours, the base is deleted and the index is installed again, as above.

A prepare that replaces a path-mode index also rewrites the replaced index's record at the current path before it
commits, under the store lock of the replaced index's repository and, when the new index is for another repository
(the checkout's origin changed), under that repository's lock too. If the index directory has no `base-receipt.json`,
prepare first reads the container's header without a lock to learn which repository's lock to take. A gc pass that
runs between that read and the lock is the same 24-hour case as above.
