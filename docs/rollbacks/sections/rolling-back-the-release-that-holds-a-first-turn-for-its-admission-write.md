# Rolling back the release that holds a first turn for its admission write

When this release admits a root that is `todo`, it queues the move to `in_progress` as a status row of its own kind, `admission`. The row carries the generation of the grant (`admissionGeneration`). The root's first turn, and each start of its tree, waits until that row ends.
An earlier release decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`) and refuses a status row of a kind it does not know (`record.validateOutboxPayload`). A queued admission row therefore fails on its backoff for ever, and the root stays `todo` in Dispatch while its turns run.
Stop the daemon of the project that rolls back. Before the earlier image is pinned, run [`admission_write_way_back.sql`](../../../packages/daemon/internal/store/admission_write_way_back.sql). Replace `<PROJECT>` with that project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
The statement gives each queued admission row of that project the kind `ordinary` and takes off `admissionGeneration`. It leaves the row's status, its attempts, its due time and every other row and project as they are. A second run changes nothing (`admission_write_way_back_test.go` beside it runs it over a store). Where no admission row stands, it changes nothing.
The earlier release then decodes each such row as the `in_progress` over `todo` write that it queues itself at a promotion, and writes it.

This change writes no column and runs no migration.
The pass reason `admission_refused` is a word of the daemon's log line alone.
