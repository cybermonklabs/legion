---
title: Postgres store and migrations
parent: dispatch-platform
depends_on: {clock: build, contracts: build, dispatch-auth: build, dispatch-broadcast: runtime, dispatch-duty: build, dispatch-github: build, dispatch-model: runtime, dispatch-platform: build, dispatch-versions: build, pgmigrate: build, dispatch-lib: build, envoy-listener: build}
paths: [packages/envoy/internal/dispatch/store, packages/envoy/internal/dispatch/store/accessrule, packages/envoy/internal/dispatch/store/dpopreplay, packages/envoy/internal/dispatch/store/peoplestore, packages/envoy/internal/dispatch/store/projectowners, packages/envoy/internal/dispatch/store/migrations, packages/envoy/internal/dispatch/asof, packages/envoy/internal/dispatch/eventidtest, packages/envoy/poolguard, packages/envoy/internal/dispatch/xidwindowtest]
---

The store's row-security list defines each relation's class and the rows that give it its keys.
Backfills and key propagation use that same list; a relation without an entry fails the migrated-catalog test.
Backfill progress commits with each batch, while the server holds the fill's process-wide lease.
Stored content keys, person parties and copied-source restrictions are stamped in the writer's transaction.
Historical copies keep their stamped protection when a live source moves.
Retained invalidations and deleted-vector work keep independently captured source protection, rather than treating mutable output keys as evidence of their own correctness.
Only an actual document deletion establishes the deployment-owned revision identity; an unknown identifier remains incomplete.
Dependent revision maintenance flushes actual deletion events before checking missing parents, because one statement can delete a document and its children in either order.
Deletion maintenance bumps an issue only while that issue survives; direct writes still require a live issue.
Transient refresh rows are created from present owners after their serialization boundary, so deferred deletion does not require a missing-parent exception.
Installed-surface registration controls which fills and child updates can run, independently of the complete catalog checks required before privacy activation.
Later domain stages compare their complete generated function sets with the preceding registry and install every changed recipient after the domain schema exists.
Protection-only pull-request item records keep authenticated own-word evidence separate from current links, so removing a link removes its claim without erasing the pull request's own restrictions.
The existing block-walk fill settles legacy item claims before filling their dependent target keys and commits both with its recorded progress.
Request policies compare stored keys with transaction-local viewer settings; server caches require narrow operations rather than a table-wide request grant.
Deferred derived writes retain their declared owner operation and restore the request role after execution.
