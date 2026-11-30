# Rolling back the release that tells a holder of an approved new version

This release's migration `20261119203047_design_news` adds the tables `design_news_told` (with its columns `opening_seq` and `unreached`), `design_changes` and `design_history_unread`, the columns `pending_task_deliveries.design_news`, `carried_news`, `carried_ran` and `news_only`, the functions `design_news_known`, `design_news_folded`, `design_news_opening_settled`, `design_news_opening_told`, `design_news_current`, `design_news_credits`, `design_news_openings` and `design_news_told_in`, and the outbox kind `design_changes`.
No statement of the release before this one names the three tables, the four new columns or the eight functions, and this migration's kind list names every kind of the list the release before set, `step_record` of `20261117000528_outbox_kinds_with_the_step_record`, `plan_record` of `20261117023932_outbox_kinds_with_the_plan_record`, `conflict_confirm` and `merge_forward` of `20261119003157_conflict_reads_and_merge_forward`, and `phase_ended`, which that list keeps, among them, with `design_changes` added, so the schema needs no restore.
Its version stands above `20261119003157`, so the list of that migration never runs after it.
Four migrations write the list after it, the design-gate basis's `20261122154643_outbox_kinds_with_the_basis_seeds` (dispatch://INFRA-3320), the release whose daemon tells a held role of a merge hold (`20261126110259_merge_holds_changed`), `20261126163320_state_events` and then the release that runs a closed issue's retro after its close (`20261126164240_run_retros`), whose list is the last word of the kind check, and each list keeps `design_changes`.
A `design_changes` row that this release queued waits in the outbox under the earlier daemon, which runs no lane of that kind, and it runs once this release is back.

**Four statements must run before the earlier image is pinned.**
The earlier release decodes each outbox payload strictly (`record.DecodeOutboxPayload`, `DisallowUnknownFields` in `record/outbox.go`), and it does not know two members that this release adds to a payload.
It refuses on every attempt a `supervise` row that carries `news`, which is a news-only start.
Such a start waits while its claim works a turn, and a merger's start waits while its design gate is closed.
It also refuses on every attempt a `design_gates_publish` row that carries `holds`, which is every such row this release queued with at least one entry (an emptied set carries none).
Its `RoleRuns` decodes each queued supervise row of the role and generation it reads, so each admission pass that reads that role's run fails too.
Its `pending_task_deliveries` upsert names only its own columns, and its `on conflict ... do update` leaves `design_news`, `carried_news`, `carried_ran` and `news_only` as this release wrote them.
So a delivery that it writes over keeps the news of the task it replaced and the copy of that news a prompt carried (`carried_news`).
Each item and each opening of that copy names the run it was rendered in, the generation of its issue and the generation of its tree's root (`generation` and `tree_generation`), and counts only while the record still holds both (`design_news_current`).
After a roll forward, this release would count each one that still does, in `design_news_told_in`, as the credit of whatever delivery the earlier release confirmed in that row.
This release marks a pending task that it queued for news alone in its own column, `news_only`, and the earlier release reads no such mark.
So the earlier release reads such a task as its claim's phase task, and a task it writes over such a row keeps the mark, which this release would read after the roll forward as a task of news alone.
It also reads a root architect's untaken news-only task as a start of that architect's work on its way (`workflow.ArchitectStartPending`), so its sweep would send that architect no entry its row is owed until a turn took the news.
Stop this release's daemon, run these four statements, and then start the release before it:

```sql
delete from outbox where kind = 'supervise' and payload ? 'news';
update outbox set payload = jsonb_set(payload, '{gates}',
    (select coalesce(jsonb_agg(gate - 'holds' order by position), '[]'::jsonb)
      from jsonb_array_elements(payload -> 'gates') with ordinality as entry (gate, position)))
  where kind = 'design_gates_publish' and jsonb_typeof(payload -> 'gates') = 'array';
delete from pending_task_deliveries where news_only;
update pending_task_deliveries set design_news = null, carried_news = null
  where design_news is not null or carried_news is not null;
```

The first statement deletes each news-only start.
The news that such a start would tell stays owed in `design_news_told`, so this release sends it again after the roll forward.
The second statement takes `holds` out of each entry of a design-gates publish, and it leaves the step and the document, which the release before sends too.
The third statement deletes each pending task that was queued for news alone, so no row holds the `news_only` mark, and each row the earlier release inserts takes the column's default, `false`.
Such a task has no entry and no kept decisions, and its claim refers to it by no column, so the claim then holds no pending task, as it does once a task it worked is retired.
The earlier release then gives that claim its phase task where one is owed, and never takes the news task for it.
A confirmed news-only task's credit is its own row until its turn's result made it final (`carried_ran`), so the third statement ends that credit with the row, and this release tells that news again after the roll forward.
A credit made final was folded into `design_news_told` and stands.
An untaken task's news stays owed there, since no credit holds it, so this release sends that news again after the roll forward too.
The fourth statement takes the news, and the copy of it a prompt carried, off each task delivery that is still pending, which is now a phase task.
The task's text still holds that news, and a delivery that carries no copy holds no credit, so this release tells that news again after the roll forward.
A confirmed delivery's copy goes too.
Where its turn's result had not yet said the turn ran, that copy was the delivery's credit, the only record that the holder took that news, so the fourth statement gives that credit back, and this release tells that news again after the roll forward: told twice, never lost.
Where the result had come (`carried_ran`), the write that recorded it folded the copy into `design_news_told`, and that stands.
The earlier release writes neither `carried_news` nor `carried_ran`, so after the fourth statement no row holds a copy for a roll forward to count, and a `carried_ran` it leaves standing on a row with no copy counts for nothing.

The four statements leave the two keys that the project pause adds to a `start` row, `wakeKind` and `pause`, where they stand: a news-only start carries neither, and the release of the project pause decodes both.
A rollback that also goes past the project pause, to a release before both, runs these four statements first.
The first two steps of [Rolling back the project pause](rolling-back-the-project-pause.md) come before them, while this release still runs, because this release resumes a paused project as that release does.
Then stop this release's daemon, run these four statements, run that section's three statements, and pin the earlier image.
The two sets of statements touch no row in common.

**Three costs of a rollback that no statement undoes.**
The first cost exists only where `gates.design` gates `spec` and not `criteria`: the key is unset, `root-issues`, or a list such as `[spec]`.
Under such a setting, this release holds a tree on a `criteria` row too, once its root registered its Verification document as `criteria` (`record.JoinsByRegistration`).
The earlier release reads only the steps the deployment gates: its `TreeGate.Open` reads the rows of `RequiredSteps` alone, and it ignores a row of a step it does not gate.
So a tree that this release holds on a registered `criteria` row, whose new Verification version waits for a person's approval, opens on `spec` alone after the rollback: its merger starts, and its children are released.
Under such a setting, run this read before the rollback to find those trees:

```sql
select issue from design_gates where step = 'criteria' and approved_version is distinct from latest_version;
```

If the read names a tree, park that tree's root before the rollback.
A tree that may merge on its approved spec alone needs no park.
Under a `gates.design` list that names `criteria`, the earlier release holds such a tree on its `criteria` row too.
Under `off`, neither release holds a tree on a `criteria` row.
So under either of those two settings, a tree that the read names needs no park.
The second cost is the told rows of a cleared generation: this release deletes the `design_news_told` rows of an issue when it clears the issue's generation, and the earlier release does not know that table.
So an issue that re-enters the workflow during the rollback keeps its old generation's rows, and after the roll forward `BaselineTold` leaves an existing row as it is.
The new generation's holders are then owed news of versions their work never stood on, and each gets one news task for them, which it reads against its work.
The third cost is work that first starts while the earlier release runs.
An issue can enter its first working phase, and a tree's gate can open for the first time, during the rollback, and the earlier release writes no told row for either.
This release writes those rows only where the work starts (`BaselineTold`, from `Engine.enter` in `workflow/effects.go`, the first opening in `workflow/gate.go` and a re-admission in `admit/admit.go`), and the migration's seed does not run again at the roll forward.
So after the roll forward each such holder's row does not know the version its work started from, and `OwedNews` owes it that version (`owedItems` in `record/design_news.go`).
The reconcile fills the row from the version a person approved before it (`ApprovedVersionBefore`), and the holder gets one news task about the version its work started from, which it reads against its work.

**Every daemon sharing the database moves together.**
Several projects' daemons can share one database ([Daemon-launched controller](../../kubernetes.md#daemon-launched-controller), step 3), and `outbox` and `pending_task_deliveries` are one table each for all of them, so the statements act on the rows of every project.
Roll back every daemon of one database in the same change, and run the statements only when all of those daemons are stopped.
