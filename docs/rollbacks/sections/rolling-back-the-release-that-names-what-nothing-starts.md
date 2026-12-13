# Rolling back the release that names what nothing starts

This release writes a new field, `held`, on the controller tick notice: every issue the daemon's record holds in the workflow that stands in neither `admission.active` nor `admission.waiting`, each with one word for why nothing of it runs and the issues that hold it.
An earlier release decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`) and knows no such field, so a controller notice still queued at the rollback fails on its backoff for ever and the tick reaches nobody.
Run this with the daemon of the project that rolls back stopped, before its earlier image is pinned, with `<PROJECT>` replaced by the project's key (`project` in its `legion.yaml`).
The outbox is shared by every project's daemon on the database, and the statement takes that project's rows alone.
`split_part(issue, '-', 1)` is a row's project, and the project key of a controller notice that names no issue:

```sql
update outbox set payload = payload - 'held' where kind = 'controller_notice' and payload ? 'held' and split_part(issue, '-', 1) = '<PROJECT>';
```

What the strip costs is one line of one wake: the tick that row carries then names the blocked issues alone, which is what the earlier release's controller reads anyway, and the next tick of the daemon that runs is whole again.

Nothing else of this release needs a rollback step.
The state's own key, `admission.held`, is served by the new daemon alone: no row holds it, no pod reads it from a queue, and the route already strips it for a caller whose plugin is below the contract that added it (`api.stateFor`, `withoutHeld`).
This change writes no column and runs no migration, so no dump and no `alter table` belong here.
