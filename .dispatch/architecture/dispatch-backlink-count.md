---
title: Issue backlink count
parent: dispatch-refs
depends_on: [dispatch-duty, dispatch-store]
paths: [packages/envoy/internal/dispatch/refs/backlink_credential_rule.txt]
---

Every relation the issue backlink count reads, and each of its partitions, carries the count's statement-level mark triggers.
So a write marks the issues it can change in its own transaction and waits for no worker (`TestTriggerInventoryFromIssueStatement`).
A restore with the triggers off, and a migration that replaces or rewrites such a relation, ends by marking every issue it can name.

A read answers only a stored count of its own build's definition.
The definition hashes the count statement, the constants it binds, the relations, columns, functions and views it reads, the visibility rendering, the triggers' text, and the code that turns a reader into the credential the statement binds (`refs/backlink_credential_rule.txt`).
So two builds of a release each answer their own counts, and a build with none stored for an issue answers the live count, or none, by the read's form.
`go test ./internal/dispatch/refs -run TestTheCredentialRuleIsTheCodeItReaches -update` rewrites the credential rule's text, and a rewrite gives the count a new definition, so the fill counts every issue again on deploy.

The daily sweep is within the rule that a timer only checks liveness: it rescans for what no change source can name, a mark lost after its write committed, as R11 requires.
Its other two timers check liveness at constant cost: the mark loop's probe reads one index entry, the oldest mark more than a second old, and the identity loop's hourly read is the catalog-row stamp alone, for DDL run outside any migration.
Each wakes its loop only when it finds work no notice announced; every other wake is a change source (`TestTheMarkLoopProbeWakesItForAnOverdueMarkAlone`, `TestTheIdentityLoopRefreshesOnItsWakes`).
