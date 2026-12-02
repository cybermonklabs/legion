# Rolling back the release whose owner's plan picks the steps

This release's migration `20261117034837_issue_plans.up.sql` adds three tables, `issue_plans`, `plan_tasks` and `plan_steps`, and two columns, `phases.step_task` and `phases.step_place`.
The tables hold the plan of each issue that has one: each version of it given at a generation, which is the owner's version of its plan document or the project's default steps, each task of that plan with where the task stands and its counts of returns, and each step of a task by its place.
The columns hold the step a role's phases row runs for an issue with plan rows.
An earlier release boots with all five in place: its phases reads and writes name each column they touch, and it names none of the three tables, so it reads none of them, and every row it inserts takes the columns' defaults, which read as no step.
This release also queues rows an earlier release cannot decode.
It tells an architect of three new kinds of notice: `task-stopped`, the stop of a task, whose notice of an owner's stop names the architect that made it (`stoppedBy`); `retro-held`, a parent held before its retro while an issue beneath it or a root that rests on its approval is still in the workflow, or a Dispatch child of it is open; and `plan-not-taken`, a plan that an issue's first step passed over, at this release a plan of an earlier owner (from the release whose experiment sets how each issue is done, also a plan of an issue whose experiment's group takes none).
A `controller_notice` row takes every kind an architect is told, these three among them.
It writes one new supervise op, `step_stop`: the stop of the process of the step a stopped task ran, with its session kept.
An earlier release decodes a `notice`, a `controller_notice` and a `supervise` row strictly: its decode refuses a notice kind it does not know (`unknown notice kind`, `validNoticeKinds` in `record/outbox.go`), a field it does not hold, such as `stoppedBy`, and an op it does not know (`unknown supervise operation`, `validSuperviseOp`), which is no permanent refusal for those kinds (`permanentRefusal` in `internal/daemon/outbox.go`), so it fails the row at every attempt and retries it on its backoff until the roll-forward.
The refusal of a `step_stop` row also fails every read of that role's run at that generation, because `RoleRuns` in `record/store.go` decodes the queued supervise rows of each run it reads, and the transaction that makes the read fails with it.
This release also writes two new reasons of a hold on `issues.hold_reason`: `task-stopped`, an issue its owner or a failed step stopped the task of, and `children`, a parent whose task's last step is not the owner's acceptance, held before its retro for the issues beneath it, the roots that rest on its approval or its open Dispatch children.
An earlier release serves `holdReason` as the record holds it, and its plugin reads the key with the one value `escalated` (`LegionStateResponse` in that release's `packages/contracts/src/legion-api.ts`) and refuses the whole state body for another, so every agent's `read_record` and each completion's read of the state on that project would fail while any issue stands held for either reason.

At the rollback, with every project's daemon on that database stopped and before the earlier image is pinned, run the way back below in one `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1` session, with `<PROJECT>` the key of the project whose daemon rolls back.
On a store that cybermonklabs/legion#5310's release or a later one migrated, also run the way back in the header of `20261124033010_plan_earlier_givers.up.sql` in that session, before or after the block below: it drops `issue_plans.earlier_givers` where the table still stands and deletes that migration's version row, so the roll-forward's `Migrate` adds the column again to the table it creates.
Each of its statements runs again with no error, so it runs in each project's session as the block below does.
On a store that the task copies' release or a later one migrated, first run the way back in the last paragraph of `20261202072600_task_copies.up.sql` in that session.
The next ways back, where applicable, are [merged new work](rolling-back-the-release-that-adds-the-request-kind-the-merge-read-kind-and-the-never-merged-column.md), the [two done-by-checks blocks](rolling-back-the-release-that-closes-an-issue-when-its-checks-pass.md), [controller publication](../migrations/20261201022639_project_controller_publish.md#roll-back-controller-publication), `20261129041016_drop_merge_holds.up.sql` ([project merge holds](rolling-back-the-release-that-removes-the-project-merge-holds.md)), the givers' way back, and the block below, in that order.
The controller publication rollback deletes pending `project_controller_publish` rows before an older check is restored.
The task copies rollback deletes each queued `task_branch` row, writes the outbox's kind check again as `20261201223438_merged_new_work` wrote it, drops `plan_tasks.branch` and `plan_tasks.join_conflicts` where the table still stands and the table `plan_branches`, and deletes that migration's version row, so the roll-forward's `Migrate` adds the two columns again to the `plan_tasks` it creates and creates `plan_branches` again.
Left out, that version row stays, the roll-forward creates `plan_tasks` without the two columns, and every read of the plan tasks fails (`column plan_tasks.branch does not exist`).
Each of its statements runs again with no error too, so it runs in each project's session as well.
An earlier release refuses a `legion.yaml` that names `projects.<KEY>.default_steps`, with `Unknown key "projects.<KEY>.default_steps"` (`readProject` in `config/stage3.go`), so remove that key from `legion.yaml` before you pin the earlier image, where the file sets it.
The block below drops the three tables and the two columns and deletes the migration's version row, so the roll-forward's `Migrate` runs the migration again (`versionRecorded` in `internal/store/store.go` decides each migration on its own row).
The drop of `plan_tasks` takes with it `plan_tasks.parent_ref`, which a later migration, `20261124022547_plan_tasks_parent_ref.up.sql`, adds.
So the block deletes that migration's version row too, and the roll-forward adds the column again to the table it creates.
That part is owed to the roll-forward, not to the earlier release.
Left in place, the place a task stands at goes stale while the earlier release moves its issue along today's fixed line, and after the roll-forward the walk would start that issue from the stale place.
With the tables and the columns dropped, each issue the earlier release moved has no plan rows after the roll-forward and walks today's line.
It also deletes the queued rows that the earlier release cannot decode, and clears the two hold reasons it cannot read, which are owed to that release: the notices and the controller notices of the three kinds, the `step_stop` rows, and each `task-stopped` and `children` reason, which leaves that issue held with no reason, a plain hold.
The outbox and the issue records are shared by every project's daemon on the database, so each of those deletes and the update take the rows of the project that rolls back alone (`split_part(issue, '-', 1)` and `split_part(key, '-', 1)` are a row's project, since a project key holds no hyphen).
The tables and the columns are the database's, so every project's daemon on it rolls back too: a daemon of this release left running fails every write of an issue once the tables are gone, since each write reads the issue's plan (`WriteIssue` in `workflow/line.go`), and makes them again at its next boot.
Run the block once for each project, and a later run drops nothing again and deletes that project's rows.

```sql
begin;
drop table if exists plan_steps;
drop table if exists plan_tasks;
drop table if exists issue_plans;
alter table phases drop column if exists step_task, drop column if exists step_place;
delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' in ('task-stopped', 'retro-held', 'plan-not-taken') and split_part(issue, '-', 1) = '<PROJECT>';
delete from outbox where kind = 'supervise' and payload->>'op' = 'step_stop' and split_part(issue, '-', 1) = '<PROJECT>';
update issues set hold_reason = null where hold_reason in ('task-stopped', 'children') and split_part(key, '-', 1) = '<PROJECT>';
delete from schema_version where version = 20261117034837;
delete from schema_version where version = 20261124022547;
commit;
```

The header of `20261117034837_issue_plans.up.sql` carries this same block.

What the way back costs is every plan given before the rollback, which its owner gives again, and each delivery a deleted row had still to make.
A deleted `task-stopped` notice is a stop its issue's architect is never told of: which task stopped, and which architect or which failed step stopped it.
A deleted `retro-held` notice is a hold its parent's architect is never told of, with the issues the retro waits for.
A deleted `plan-not-taken` notice is a plan an issue's first step passed over that the issue's architect is never told of: a plan of an earlier owner, which it is then not asked to give again as its own, or, once the release whose experiment sets how each issue is done has run, a plan of an issue whose experiment's group takes none.
A deleted controller notice of one of those kinds is the same telling, lost to the controller.
A deleted `step_stop` row costs the stop of one step's process: that process runs on until its issue closes, and the way back drops the task's stop with the plan rows.
An issue whose `task-stopped` reason the way back cleared is a plain hold under the earlier release: its architect's retry, or a person's `todo` on a root, starts the role of the phase it is held from again, the step the stop ended, on today's line.
A parent whose `children` reason it cleared is a plain hold too, and the earlier release does not wait for the issues that hold it: a retry would start the parent's next phase while they still run, so leave it held until the issues beneath it and the roots that rest on its approval have left the workflow and its Dispatch children are closed.
That release also reads a hold from `retro` as accepted, and it holds each issue that stands at `admitted` beneath an accepted parent until the parent closes (`HeldUnderAccepted` in `record/project.go`), so such an issue never starts while the parent waits for it.
So where an issue beneath the parent still stands at `admitted`, have the architect that owns the parent write `backlog` on it, and run it again with `rerun_child` once the issues beneath it have left the workflow: that is the restart the earlier release's rules for ending a child name.
A root takes no such write, since that release sets back an architect's status on the tree root: a retry of it runs its retro and its merge without that issue's work, and the issue runs after the tree closes, as a root of its own, so ask a person before you retry it.
The counts of returns of a task lived on its `plan_tasks` row, which this release wrote in place of the implementer's phases row; the earlier release reads that row's counts again, which stood still while this release ran the issue, so `review_round_cap` and the work-back hooks count from those older values.
After a roll-forward, an issue still held for either reason with no plan rows, which a way back run without the update leaves, is read as a plain hold too: no plan holds a run that has no plan rows, so a retry releases it, and the last issue beneath such a parent to leave starts no retro.
A run of a step that was open at the rollback stays open in `step_starts`, which the way back keeps, where the earlier release numbers its place another way: every run of an owner's task, since that release ends a run of the task `default` alone (`endStep` and `stepOf` in `workflow/steps.go`), and a run of the task `default` on a project whose `default_steps` leave out a step of today's line before the step that ran, since that release numbers each place by today's line.
Nothing ends such a run: Dispatch keeps its start with no end, which `dispatch steps --issue <KEY>` lists, so read it as a run the rollback stopped.
While it stands open, the earlier release reads its agent as the agent of a running step of the issue, so each request of that agent on the issue, and each that names no issue, waits up to 5 seconds for the agent's stream before it applies (`RunsAStepOn` and `RunsAStep` in `api/fact_apply.go`).
