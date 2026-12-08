20261127171352_production_check_look_id, of dispatch://INFRA-3518, adds `production_checks.look_id`, `production_checks.look_id_look`, `production_checks.look_id_opened_at`, `production_checks.opened_generation` and `pending_task_deliveries.look_id`, null on every row it finds, and touches none of the six, so the block holds over it and leaves the five columns standing, which the earlier release names in no statement; a rollback to a release before it takes the steps of its own section first, with every daemon of the database stopped: [Rolling back the release whose look report gives its look id](#rolling-back-the-release-whose-look-report-gives-its-look-id) says what that section's block does and why, and the migration's own header carries that block.

# Rolling back the release whose look report gives its look id

This release gives each look of a production check a secret look id, which only the task of that look gives the checking role.
A check report gives that id back as `lookId`, and the route takes the report's look from it ([Rolling back the release whose check report names its check](sections/rolling-back-the-release-whose-check-report-names-its-check.md#rolling-back-the-release-whose-check-report-names-its-check) gives the refusals).
A look's task ends when its look ends: the start of a look carries the look's id as `lookId`, and a supervise row of the op `retire_look` ends the task where its look ends.
A check stays open when a child re-enters or a root is re-admitted.
The daemon closes an open check as `not_run` when it starts a next change.
After re-entry or re-admission, a later merge into the default branch closes the earlier check as `not_run` if it replaces that check.
Leaving the workflow without such a merge also closes the earlier check as `not_run`.
If that check's bound comes due during the re-entered or re-admitted run and no look is open, the daemon closes it as `not_run` instead of starting the last look.
Its migration `20261127171352_production_check_look_id` adds five columns, null on every row it finds: `production_checks.look_id`, `production_checks.look_id_look`, `production_checks.look_id_opened_at`, `production_checks.opened_generation` and `pending_task_deliveries.look_id`.

Each boot of this release gives a look id and a new task of that look, through a start that carries `lookReissue`, to each open look that has no id of its own: a look that an older daemon started, or a look whose check holds an id made for another look or for the check that a later merge replaced (`ProductionCheck.CurrentLookID`).
It does the same for each open look of an issue out of the workflow that has a task with no look id or another one: a pending task of that look on the checking role's claim whose delivery holds such an id, or a start of that look queued for that role that carries such an id.
It gives no new look id where a task of that look gives the current id, since that task reaches the checking role.
An open look keeps its id when a child re-enters or a root is re-admitted.
The checking role reports with that id.
The boot also gives each open check that has no `opened_generation` the generation of its issue, less one where the issue is in the workflow.
The daemon closes the earlier check as `not_run` when a re-entered child or a re-admitted root leaves without a replacement merge to check.
This also applies when the listing's reconcile after boot records the departure.
A merge into a stacked base provides a replacement at departure only if a later merge has already brought the change into the default branch.
No open look of the earlier check then needs a task.

**Four things of this release need SQL before the earlier image runs on this database.**

- The release before decodes an outbox payload strictly (`record.DecodeOutboxPayload`, `DisallowUnknownFields`) and knows neither `lookId` nor `lookReissue`, so it fails a supervise row that carries either at every attempt.
  A start without the two keys runs under the release before as a start of its look.
  Its task still gives the look id and asks for `look_id`, and so does the task of a delivery that a claim holds (`pending_task_deliveries.task`).
  The earlier plugin's `handoff_complete` accepts no field that it does not know, so it refuses a report that gives `look_id`, and the checking role then sends the report again without it.

- The release before knows no op `retire_look`, so it fails such a row at every attempt too.
  The row holds nothing that the release before can run.

- The release before closes a child's check at the child's re-entry, and no leave of a run closes a check under it.
  Without this block, the earlier release would leave a re-entered child's open check in place after rollback and would start looks again after the child next leaves the workflow.
  The block closes each such check `not_run`, as the release before would have closed it at the re-entry.

- The release before's upsert of a new check names only its own columns, so it leaves `opened_generation` of the check it replaces in place.
  At the roll forward this release would then read the new check as opened in the generation of the check it replaced, so the block clears the column on every check of the project.

The block keeps every look id, with the look and the check instance it was made for, and leaves to the boot of the roll forward each look that needs a new look id.
Whether a look needs one depends on the state of its issue at the roll forward, and the block runs before it, so the block cannot know that state.
Clearing the id can lose a report from a root re-admitted before or after the block runs.
The checking role can hold the id from its look's task, and the daemon accepts a report with that id while the re-admitted root runs.
The release before's one write of a delivery names no look id, so it leaves a new delivery with no look id, or with the look id of the delivery that it replaces.
It writes a task of a look only when it starts a new look, or when it runs a start of a look that this release queued and the block took `lookId` off, whose text is this release's and gives the look id that the start carried.
A start gives its task once, so a delivery that the release before writes holds no look id, or an id that its task does not give.
At the roll forward this release sends a look's task only while the look id its delivery holds is the current look's, so it drops such a task, and the boot gives the look a new look id and a new task where this section's paragraph on the boot says.
The operator's claim view withholds the look id of each look-id line of a task's text, whatever look id the delivery holds, so a delivery that holds no look id shows none.

Stop every daemon of the database.
Then run the block below in one `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1` session ([Reaching the daemon's database by hand](../kubernetes.md#reaching-the-daemons-database-by-hand)), once for each project that rolls back, with `<PROJECT>` replaced by the project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
Then pin the earlier daemon, with its matching plugin and worker image, for each project that rolls back, and start the daemon of every other project of the database again on this release.
A rollback past the release whose check report names its check runs this block first, then that section's reset.

```sql
begin;
-- The look id and the reissue mark on each supervise row one project still has queued.
update outbox set payload = payload - 'lookId' - 'lookReissue'
where kind = 'supervise' and (payload ? 'lookId' or payload ? 'lookReissue')
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The end of a look's task, on each supervise row one project still has queued.
delete from outbox where kind = 'supervise' and payload->>'op' = 'retire_look'
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The open check of each child of one project that runs again.
update production_checks as c set closed_at = now(), outcome = 'not_run', look_open = false
from issues as i
where c.issue = i.key and c.closed_at is null
  and i.project = '<PROJECT>' and i.key <> i.tree
  and i.phase <> 'done' and i.status not in ('triage', 'icebox', 'backlog', 'done');
-- The generation each check of one project opened in.
update production_checks set opened_generation = null
where opened_generation is not null and project = '<PROJECT>';
commit;
```

A child that runs again is an issue that is not the root of its tree (`key <> tree`) and that is in the workflow (`record.InWorkflow`): its status is none of `record.OutOfWorkflowStatuses`, and its phase is short of `done`.
A root in the workflow keeps its open check, as it does under the release before, and so do a done issue and a parked one.
The outbox and the production checks are one table each for every project's daemon on the database, so each statement takes the rows of the project that rolls back alone: `split_part(issue, '-', 1)` is a queued row's project, since a project key holds no hyphen, and a check carries its project.
A daemon that stays on this release keeps its own look ids, reissue marks, `retire_look` rows and generations.
A second run of the block changes nothing.

The header of `20261127171352_production_check_look_id.up.sql` carries this same block.

The block drops none of the five columns and deletes no version row, so the roll forward applies nothing.
The release before names none of the five columns in a statement, so it writes none of them.
Its upsert of the check that a later merge opens, and its start of the next look of a check, leave each look id that the block kept as this release wrote it.
Such a look id names no look: this release reads an id as the current look's only for the look number and the check instance it was made for (`ProductionCheck.CurrentLookID`), so the first boot of the roll forward gives that look a new look id and a new task, as this section's paragraph on the boot says.
Until then, the release before takes a report's look from the turn the claim is in, as it did before this release.

`internal/store`'s `TestTheWayBackStripsTheLookIDRowsAndClosesTheChecksOfChildrenThatRunAgain` runs the header's block over queued rows of two projects with and without the two keys, `retire_look` rows, and the checks, each with a look id, of a child that runs again, of a done child, of a parked child, of a root in the workflow, of a child whose check closed already, of a done root whose check is open, of a done root whose check closed, and of another project's done root and child.
It holds that the block keeps the look id of every check of both projects, open or closed, the done and parked issues' among them.
`internal/textcheck`'s `TestTheLookIDWayBackIsOneTextInTheHeaderAndTheGuide` holds the header's block to this block, so change the two in one commit.
