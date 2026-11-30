# Rolling back the release that removes the project merge holds

This release removes the project merge holds (dispatch://INFRA-6534 R15).
Its daemon reads no project's merge holds document, its Dispatch consumer no longer hears that document's events, and no role prompt or skill reads the document before a sign-off, an enqueue or a merge.
Its migration `20261129041016_drop_merge_holds` deletes each queued `merge_holds_changed` row and each queued `notice` row of the kind `merge-holds-changed`, which this release decodes as neither, and writes the outbox's kind check (`outbox_kind_check`) again without `merge_holds_changed`: the list of `20261126164240_run_retros` with that kind taken out.
Its version stands above every list that names the kind, so it writes the check last on any database.
A Dispatch document event that the release before received and had not acknowledged, or had given up, is no fact of this release: its decoder refuses the subject, so the intake gives such a message up, and `legion intake discard` ends it.

**Every daemon of one database moves to this release, and back from it, together.**
The outbox holds the rows of every project that shares the database, and the kind check is one for all of them.
Once one daemon of this release has migrated the database, a daemon of the release before that still runs on it, for any project, queues a `merge_holds_changed` row at each change of its project's merge holds document, and the check refuses that row and the transaction that applies the event, so that daemon gives the event up.
So upgrade every daemon of the database in one window: stop each daemon of the release before, then start this release's.

At the rollback, the release before queues a `merge_holds_changed` row at each change of a project's merge holds document, and a check without the kind would refuse that row and fail the transaction that applies the document's event.
So a rollback runs the way back while no daemon of the database runs, then starts the release before for every project of the database:

1. Stop every daemon of the database, for every project.

2. Run the way back in one `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1` session, with the database as [Reaching the daemon's database by hand](../../kubernetes.md#reaching-the-daemons-database-by-hand) gives it.
   It is the last paragraph of the header of `20261129041016_drop_merge_holds.up.sql`:

   ```sql
   begin;
   alter table outbox drop constraint if exists outbox_kind_check;
   alter table outbox add constraint outbox_kind_check check (kind in (
     'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
     'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
     'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
     'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
     'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
     'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
     'merge_holds_changed', 'state_change', 'state_admission', 'state_boot', 'retro_bound'));
   delete from schema_version where version = 20261129041016;
   commit;
   ```

3. Start the release before, for every project of the database.

The check is the one `20261126164240_run_retros` wrote, so it admits every kind the release before writes.
The way back deletes no row: the release before decodes every kind this release queues.
The delete of the version row leaves the version the store reports (its highest recorded row, `schemaVersion` in `internal/store/store.go`) at the release before's: `20261129140936_pull_request_conflict_notice`, which landed before this release and stands above this migration's version, stays recorded.
At the roll-forward, the store finds no row of this version and runs the migration again, which deletes the rows the release before queued in the meantime and writes this release's list again.

The rollback loses each telling the migration deleted: after it, no architect and no merger is told of a change of the merge holds document made before the rollback, and each reads the document again only at its next sign-off or merge.
The release before's Dispatch consumer hears the document's events again only from the place it stands at its boot, so a change made while this release ran is told to nobody.
