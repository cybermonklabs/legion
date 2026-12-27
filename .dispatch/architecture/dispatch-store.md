---
title: Postgres store and migrations
parent: dispatch-platform
depends_on: {clock: build, contracts: build, dispatch-auth: build, dispatch-broadcast: runtime, dispatch-duty: build, dispatch-github: build, dispatch-model: runtime, dispatch-platform: build, dispatch-versions: build, pgmigrate: build, dispatch-lib: build, envoy-listener: build}
paths: [packages/envoy/internal/dispatch/store, packages/envoy/internal/dispatch/store/accessrule, packages/envoy/internal/dispatch/store/dpopreplay, packages/envoy/internal/dispatch/store/peoplestore, packages/envoy/internal/dispatch/store/projectowners, packages/envoy/internal/dispatch/store/migrations, packages/envoy/internal/dispatch/asof, packages/envoy/internal/dispatch/eventidtest, packages/envoy/poolguard, packages/envoy/internal/dispatch/xidwindowtest]
---

The store's row-security list defines each relation's class and the rows that give it its keys.
Backfills and key propagation use that same list; a relation without an entry fails the migrated-catalog test.
Backfill progress commits with each batch, while the server holds the fill's process-wide lease.
Copied-protection repair follows the same advisory-owner-before-item order as serving writers.
Bounded fills capture stable item identifiers before waiting and recheck provenance under the acquired owners; a changed owner aborts the batch for the existing caller to retry.
Session-reader parties require a recorded history-completeness boundary and no earlier use; session-use metadata alone proves neither.
Transcript migrations preserve the earlier project restrictions before switching readers to the session row.
