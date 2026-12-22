# Rolling back the release that tells an architect its base merged

This release tells the architect of stacked work that its base merged, as a notice of its own, `base-merged`.
When the daemon records the merge of a pull request, it queues one `base-merged` on the issue of each open pull request on the merged pull request's branch whose issue is the daemon's own on that repository and project (`workflow.Engine.tellBaseMerged`, through `ownPullRequest`), and the notice reaches that issue's architect by the walk every notice of that issue takes.
It queues them once for each merge, in whatever phase the merged issue stands, and moves no phase, slot or hold.

The release before this one decodes an outbox payload strictly (`record.DecodeOutboxPayload`, `DisallowUnknownFields`), and its list of notice kinds has no `base-merged`.
It refuses a queued `base-merged` row at every attempt, and that row retries for ever on its issue's lane.
So a rollback deletes those rows of the project that rolls back while that project's daemon is stopped.
Stop the daemon of the project that rolls back, then run the statement below in one `psql` session (`PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1`), with `<PROJECT>` the key of that project.
It deletes the queued `base-merged` rows of that project and no row of another project:

```sql
delete from outbox where kind = 'notice' and payload->>'kind' = 'base-merged' and split_part(issue, '-', 1) = '<PROJECT>';
```

Then start the release before.
The delete costs the architect of each deleted notice its wake for that merge.
Under the release before, an architect has no rule for stacked work, so whoever rolls back checks each stacked issue still in `accepting` by hand until the roll-forward; after the roll-forward, the rule's `Chain` clause covers that issue at its acceptance.
This change writes no column and runs no migration, so no dump and no `alter table` belong here.

## Rolling back the release that also tells an architect after retarget

The earlier release can still deliver notices that are already queued. It does not decode
`base_merge_clock_read`, the GitHub read that resolves uncertain waits, and cannot resume
waits for a pull request whose base already moved.

Stop every daemon that shares the database before running the way back in
`packages/daemon/internal/store/migrations/20261222093044_pull_request_base_merge_waits.up.sql`.
It removes the outstanding reads, the waits and their saved merge evidence, and the creation
and retarget provenance columns. It leaves queued `base-merged` notices intact.
If rolling back the tree write fence too, apply this way back first.
