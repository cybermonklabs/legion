# The ways back a rollback runs

A store migration has no down file: what undoes it at a rollback is its way back, which an operator runs.
Each migration's way back is written once, in its own file under `packages/daemon/internal/store/migrations`, as the last paragraph of its header: the SQL to run, each line behind `--` and one space, its last line ending with `;`.
A header whose last paragraph says the migration "carries no way back" supplies no required rollback SQL.
Its earlier prose can still describe optional manual cleanup.
The command below does not print that optional cleanup as a way back.
A rollback past such a migration can still cost something, such as a restore of the database from a backup, or rest on another migration's way back that undoes it, and its header's paragraphs are the one place where that is written, so read the header of each migration the command prints as carrying no way back too; many older headers say only that the migration carries no way back.
The paragraphs above a way back say what it does and what it costs, and an inner comment of the block (`-- -- Block A: …`) marks a part that runs only in some rollbacks.
`migrations.WayBack` reads a header the same way, and `TestEachMigrationCarriesItsWayBackOrSaysItCarriesNone` holds every migration to one or the other.
This guide and `docs/rollbacks/` keep no shared migration inventory and copy no migration-owned rollback SQL.
A required atomic group names its members without copying their SQL.

**The way back, and its fallback.**
A rollback past a daemon store migration runs its way back in place, on the project's database, before the earlier image starts.
From `legion-v30.0.2` to `legion-v28.13.1`, the 26 ways back run clean in the order below; `legion-v28.13.1` then applies no migration, reads each issue, plan, phase, step run and claim, and decodes each queued outbox row.
No daemon has run on the result, so how `legion-v28.13.1` drives a plan of several tasks that `legion-v30.0.2` left in flight is untested, and so is the time the ways back take on a production store: on a synthetic store of 20,000 issues they take 16 s.
A migration whose header says going back needs the database restored from a backup has no way back to run: a rollback past it restores the project's database from a point-in-time clone of a moment before that migration applied (its `schema_version.applied_at`).
The same restore is the fallback where a way back fails for a reason its header does not cover.
An unresolved replacement preparation (below) is no reason to restore: keep the schema and the current release.
The deployment's restore procedure gives the steps, which no rollback has run yet; a restore must start within 7 days of its restore point, the transaction logs the instance keeps (`TransactionLogRetentionDays` in `packages/envoy/infra/gcp/dispatch_cloud.go`), and loses every write made after that point and what the procedure lists beside it.

**Which ways back.**
A rollback runs the way back of each migration that the store recorded (`schema_version`) and that the target release's `packages/daemon/internal/store/migrations` does not hold.
A version does not say which release added a migration: one that landed late can stand below the migrations of an earlier release, so compare the two sets, never the versions alone.

**In what order.**
The ways back run newest first, whatever the version: in the reverse of the order the store applied the migrations, `order by applied_at desc, version desc` on `schema_version`.
`Migrate` applies the migrations a store lacks in version order, each in a transaction of its own (`internal/store/store.go`), so this order takes the store back the way it came, and two migrations recorded at one moment come off the higher version first.

**The command that prints them.**
Run it from the root of a checkout of the release the rollback leaves, with `<tag>` the release it goes to, such as `legion-v26.95.0`, and the database as [Reaching the daemon's database by hand](reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand) gives it:

```sh
(
  held=$(git ls-tree -r --name-only <tag> packages/daemon/internal/store/migrations |
    sed -n 's|.*/0*\([1-9][0-9]*\)_[^/]*\.up\.sql$|\1|p')
  [ -n "$held" ] || { echo "<tag> holds no store migration" >&2; exit 1; }
  recorded=$(PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -A -t -v ON_ERROR_STOP=1 \
    -c 'select version from schema_version order by applied_at desc, version desc') || exit 1
  files=$(git ls-files 'packages/daemon/internal/store/migrations/*.up.sql')
  printf '%s\n' "$recorded" | grep -vxF "$held" | while read -r version; do
    file=$(printf '%s\n' "$files" | grep -E "/0*${version}_[^/]*\.up\.sql$") ||
      { echo "no migration of this checkout has version $version" >&2; exit 1; }
    awk -v name="$(basename "$file" .up.sql)" '
      !/^--/ { exit }
      { line = substr($0, 3) }
      line ~ /^[ \t]*$/ { n = 0; next }
      { sub(/^ /, "", line); block[++n] = line }
      END {
        if (n && block[n] ~ /;[ \t]*$/) { print "-- " name; for (i = 1; i <= n; i++) print block[i]; print ""; exit }
        for (i = 1; i <= n; i++) text = text " " block[i]
        gsub(/[ \t]+/, " ", text)
        if (text ~ /carries no way back/) { print "-- " name " carries no way back"; print ""; exit }
        print name ": its header holds no way back" > "/dev/stderr"; exit 1
      }' "$file" || exit 1
  done
)
```

For each such migration, in that order, it prints a line `-- <migration>` and then the migration's way back as the last paragraph of its header holds it, or the one line `-- <migration> carries no way back`, and a blank line after each.
It reads the store and runs nothing.
It refuses with `<tag> holds no store migration` where `<tag>` names no release, and it stops with `no migration of this checkout has version <version>` where the store recorded a migration that the checkout does not hold: the store ran a newer release, so check out that one.

**How to run them.**

1. Read the header of each migration the command printed, and take the steps they ask for before its way back, such as a list to save from a read or an issue to let reach its next step's start.
   Do not roll back past `20261224031757_task_workflow_imports`.
   Once a project's work is in Dispatch's task workflow, Dispatch holds its current work, and no earlier release can take it back: keep that project on the task release.

2. Stop every project's daemon on that database, and keep each stopped until the last step.

3. Delete the queued rows of each outbox kind that the target release does not know and that no way back takes care of, as "Queued rows of an outbox kind the target release does not know" below says.

4. Where the command printed the way back of `20261204000400_tree_run` and not that of `20261201223437_done_by_checks`, add block A of the way back of `20261201223437_done_by_checks` to what it printed, once for each project, at the place of `20261201223437` in that order, which `select version from schema_version order by applied_at desc, version desc` shows.
   The release the rollback goes to then holds that migration but none of the code that writes the rows its block A takes out.

5. Run each way back the command printed, and the block A of step 4 where it applies, in that order.
   Use `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1`, as [Reaching the daemon's database by hand](reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand) says.
   Run them separately unless their procedure requires a grouped transaction.
   The saved-workspace ways back require one transaction for their selected group blocks, not separate executions.
   The headers of `20261225183748_issue_stopped_by` and `20261225041905_issue_stopped_by` each require one transaction for every printed way back from the first through their own, as each header says.
   Complete any prerequisite ways back before that group, as their headers require.
   Keep the other ways back in their printed order.
   A way back that holds `<PROJECT>` runs once for each project that rolls back, with `<PROJECT>` that project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
   A part that an inner comment marks runs only where that comment says.
   Where a statement fails, `ON_ERROR_STOP` stops `psql` there.
   Fix what the error names, as the paragraphs above that way back say, before continuing.
   Rerun a failed grouped transaction from its beginning, not from the statement that failed.
   Rerun an ungrouped way back before the next one.
   Where a way back refuses work that only the release the rollback leaves can resolve, as those of `20261213172834_claim_pod_replacement_hold` and `20261209072212_children_wait_owner` refuse an open preparation or a wait beside another task, and those of the two `issue_stopped_by` migrations refuse a stop their target cannot keep or a queued row their target cannot read (SQLSTATE `LGW04`), start that release again: its `Migrate` applies again each migration whose way back deleted its version row (each of the 26 from `legion-v30.0.2` does), though what those ways back deleted stays deleted.
   Resolve what the refusal names with it running, then start again from step 1.

6. Take the steps that come after the ways back: those that each printed migration's header asks for after its way back, such as issues of a saved list to set back to `todo`.

7. Pin the earlier image only then, and start the daemons.

**What stays recorded.**
A migration that carries no way back, and one whose way back keeps its version row, stays in `schema_version` after the rollback.
The earlier release's `Migrate` applies only the migrations it holds that the store lacks, and the roll forward finds such a version recorded and applies nothing of it again, so what that migration added stays in place across both.
The highest version the store records, which `legion state` reports, can then be one the earlier release does not hold.

**Queued rows of an outbox kind the target release does not know.**
An outbox kind is a constant of `record.OutboxKind` in `packages/daemon/internal/record/outbox.go`, and the three state kinds, `state_change`, `state_admission` and `state_boot`, are constants of `packages/daemon/internal/stateevent/stateevent.go`.
Up to `20261207062440_drop_outbox_kinds`, a new kind came with a migration that added it to the store's list of kinds, and that migration's header says what a rollback past it does with the kind's queued rows: its way back deletes them where they must go, after it reads them, such as the pending merge reads that the way back of `20261201223438_merged_new_work` lists before it deletes its `merge_read` rows.
A kind added after `20261207062440_drop_outbox_kinds` needs no migration of its own; another migration's way back may still delete its queued rows.
The target release puts such a kind in no outbox lane (`record.LaneKinds`), so any row that no way back deletes waits through the rollback and runs at the roll forward, when what it tells can be long over.
The way back of `20261207062440_drop_outbox_kinds` puts back the table `outbox_kinds` with the kinds listed in its header, and the foreign key from `outbox.kind` to it, which refuses a queued row of any other kind with SQLSTATE 23503, naming the kind, and changes nothing.
It restores `agent_message` only while `20261203093000_outbox_kind_agent_message` is recorded: if that migration arrived after the table drop, its way back runs first, and the table must not regain its rolled-back kind.
So with every daemon stopped, before the first way back, list the kinds the outbox holds, `select kind, count(*) from outbox group by kind`, and delete the queued rows of each kind that no `OutboxKind` constant of the target release names (`git show <tag>:packages/daemon/internal/record/outbox.go` and `git show <tag>:packages/daemon/internal/stateevent/stateevent.go`) and that the way back's restored table does not hold (the `insert` statements of the way back in `packages/daemon/internal/store/migrations/20261207062440_drop_outbox_kinds.up.sql`), `delete from outbox where kind = '<kind>';`.
Leave the rows of the restored kinds to the ways back: a delete before them would take rows that a way back reads first, such as those merge reads.
Where the way back of `20261207062440_drop_outbox_kinds` refuses a row all the same, the error names a kind its list lacks: delete that kind's rows and run it again.

**Queued rows whose payload carries a key the target release does not know.**
The section above takes a queued row whose *kind* the target release does not name.
A row of a kind that release does know can still carry a payload key it does not know, and that row fails for the same reason and is caught by none of the steps above: the target release decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`), and a decode error is a permanent refusal for no kind (`permanentRefusal` in `internal/daemon/outbox.go`), so such a row fails at every attempt and is retried on its backoff until the roll forward.
Several of these rows cost more than their own delivery: a `notice` row of a kind or key the target release cannot decode is one of the rows `WaitingNotices` returns, the state source reads every one of them through `pacedCatchUps`, and the decode fails there too, so `GET /legion/v1/state` fails for the whole project — `legion state`, every role's `read_record` and the controller's state reads with it — and the release of an architect's waiting notices (`releaseWaiting`) fails the same way.
A queued `state_change` row that cannot be decoded holds back every later state row of its project, so Dispatch would hear no state event of the project again, the earlier release's own boot event included.

The steps below belong to changes that carry no store migration, so the command above prints no header for them and the ways back hold no place for them.
Unless an entry says otherwise, run its statement with every daemon of the database stopped, after step 2 and before step 5 runs the first way back, through `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1`.
`<PROJECT>` is the project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
A statement that names the project takes the rows of the project that rolls back alone (`split_part(issue, '-', 1)` is a row's project, since a project key holds no hyphen), so one project can roll back while another stays on this release.
Each statement runs again with no error, and a second run changes nothing.

*The SQL that belongs to no migration.*
`packages/daemon/internal/store/` holds the procedures below beside the migrations.
Each is a file an operator runs, not a way back of a migration, so nothing prints it: this list is where a rollback finds it.
Print one for inspection with the project's key in place of `LEGION`, then run it:

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/<name>_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/<name>_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

- `todo_wake_way_back.sql`, for a rollback below the release that holds a todo wake until admission judges it.
  That release holds a controller `todo` notice in the outbox until an admission pass judges whether a slot is free; the held row's `next_at` is `2100-01-01 00:00:00+00`, not a publication deadline (`record.TodoHeldAt`).
  An earlier daemon understands the payload but never releases a held row, which would suppress later todo notices for that project.
  Run it with the project's daemon stopped and before the earlier image is pinned; do not run it while that project's daemon is running.
  It makes only that project's held controller todo notices due at their original event time plus 30 seconds, changes neither the issue nor the payload, and leaves other projects, other notice kinds and already-released rows untouched.
  The earlier daemon publishes each released notice when it is due, or at its next outbox turn if the original due time has passed.

- `followed_topic_way_back.sql`, for a rollback below the release that wakes a role on a followed topic.
  That release queues a `supervise` start with wake kind `followed_topic` when a message on a followed topic wakes a released role, and an earlier daemon does not recognize that wake kind and retries the start every time it fails to decode the row.
  It rewrites each unfinished `supervise` start with wake kind `followed_topic` to `agent_message` for that project, keeps the wake detail and the rest of the payload unchanged, and the earlier daemon decodes `agent_message` and wakes the same claim the same way.
  The outbox deletes finished rows, so the statement has no completion flag to check.

- `first_message_way_back.sql`, for a rollback below the release that starts a role on its first message.
  That release queues a `supervise` start marked `firstMessage` (`record.SuperviseRequest.FirstMessage`) when Envoy keeps a message for a role of a live task of an issue that has no claim of that role, and an earlier daemon does not know `firstMessage`, so a queued row that carries it fails its decode at every attempt and is retried on its backoff for good.
  It belongs to no migration, so it holds no place of its own in the order of the ways back, and no way back reads the key: run it with every daemon of the database stopped (step 2) and before the earlier image is pinned (step 7), beside the deletes of queued rows of kinds the target release does not know, before the first way back.
  It takes the key off each queued `supervise` row of that project that carries it and changes nothing else of the payload, so each row keeps its retry state.
  What it costs: the earlier daemon runs each such row as an ordinary start of the role, a role message's wake start with no mark, so it holds none of the role's later starts behind it, and the role's phase work can reach the role before the message does.
  For a reviewer whose issue has no recorded pull request yet, that start costs more: the earlier release refuses a reviewer launch with no recorded pull request, three times, and then the claim fails, so the issue's architect is told in a `worker-died` notice of the reviewer; that failure holds nothing, since reviewing is not the issue's phase, and the reviewer's later start relaunches it.
  Deleting such a row, instead of taking its key off, avoids that start; there is no statement for the delete, because a row whose start already ran stays queued until its message starts a turn (`awaitFirstMessageTurn` in `internal/daemon`), and deleting it does not take back the claim that start made.

- `plan_needs_way_back.sql`, for a rollback below the release that records each task's needs.
  That release writes the tasks each task needs on every `plan_record` row: each task of the row's `tasks` carries `needs`, the ids of the tasks it needs, `[]` for none (`PlanRecordTask` in `record/outbox_dispatch.go`); the release before has no `needs` in its `PlanRecordTask`, so each such row still queued at the rollback fails at every attempt and that run's plan never reaches Dispatch.
  Run it with the project's daemon stopped and before the earlier image is pinned.
  It takes `needs` off each task of each queued `plan_record` row of that project and leaves the rest of the row as it was.
  It strips the member rather than deleting the rows because each row is a write of a run's plan to Dispatch, the first one at the start of the run's work, not a copy Dispatch already holds: a deleted row would leave the run with no plan in Dispatch until Legion takes a later version of the owner's plan, while a stripped row is the write the release before would have made.

- `attestation_record_way_back.sql`, for a rollback below the release that publishes attestations.
  That release queues an `attestation_record` row for each write of `task_attestations`, and writes each task's attesters on every `plan_record` row under `attesters`.
  Before rolling a project's daemon back, stop requiring the Dispatch check in every repository that project serves: the earlier daemon can revoke a pass without publishing the revocation, so Dispatch could still read the old pass during the rollback.
  That is a step for the runbook's step 1, with this release still running, not for step 6.
  Then, with the project's daemon stopped and before the earlier image is pinned, run the procedure once.
  It deletes each queued `attestation_record` row of that project, and takes `attesters` off each task of each queued `plan_record` row of that project, leaving the rest of the row as it was; both statements commit together, so a failed plan update leaves the queued attestation records intact.
  The attestation rows are deleted, though the release before would leave them alone, because it still writes `task_attestations` and queues no record of them: a row left in place would send Dispatch, at the roll forward, a fact the daemon may since have replaced.
  The daemon's own `task_attestations` rows stay, so its completion rules read them as before.

- `step_variant_way_back.sql`, for a rollback below the release that names the variant on each step record.
  Where a draw put an issue in an experiment's group, by an arm that sets `plan`, that release writes the experiment and the variant drawn as two more members, `experiment` and `variant`, of the issue's `step_record` rows, and keeps each start's whole write in `step_starts.record`, so a kept start carries the two members too.
  A queued row and a kept start must lose the pair before the earlier image is pinned: an earlier release knows neither member, so such a row fails its decode at every attempt, and a kept start can become such a row later, because at the next roll forward `20261117064152_step_starts_roll_forward` copies the kept start of each run an earlier release ended into a new `step_record` row.
  Run it with the daemon of the project that rolls back stopped, before its earlier image is pinned.
  It deletes no row and changes no other member of a payload or a kept start, so each row keeps its retry state and then writes its record, with its rating where it carries one, under the earlier release.
  What it costs is the variant of each of those records that had not reached Dispatch: the read of that issue's steps and the read of the project's finished issues name no variant for that run, and nothing else of the issue changes.

- `design_gate_states_way_back.sql`, for a rollback below the release that publishes each design gate's opening and closing.
  Each write of a design gate that moves one step's answer, open or closed (`record.GateOpen`), queues a state event (`state_change`) whose changes are `designGate`, each naming its step as `step` (`stateevent.FieldDesignGate`).
  A queued state event that names `designGate` must be deleted before the earlier image is pinned: an earlier release knows no change's `step`, and its check of a state change refuses a field outside its six, so such a row fails its decode at every attempt and never finishes, and it holds back every later state row of its project.
  Run it with the daemon of the project that rolls back stopped, before its earlier image is pinned; a state row carries the project key alone in place of an issue key, which the same predicate reads.
  The statement deletes the row: no write of that release queues `designGate` beside another field, so the row carries nothing else.
  Dispatch reads each project's state events in sequence order, so the first message after a deleted row starts past the sequence Dispatch expects, and Dispatch takes the daemon's whole state again (`GET /legion/v1/state`); a message that carried rows on both sides of a deleted row skips a sequence inside it, Dispatch refuses that message, logging `legion intake: decode a state message; acknowledging it` at ERROR, and the next message is then the gap that makes the whole read.
  The earlier release queues a boot event when it starts, after every row still queued, so that whole read comes at the latest with that event.
  What the deleted rows cost is the time of each opening and closing they named, which no other record keeps.

- `generation_way_back.sql`, for a rollback below the release that publishes issue generations.
  The daemon queues a `state_change` with the `generation` field (`stateevent.FieldGeneration`) on an issue's first write and whenever its generation changes; the earlier daemon rejects that field and retries the row without delivering it, and that row holds up every later state event for the project, including the earlier daemon's boot event.
  After stopping the daemons, run it once for each project rolling back, before starting the earlier image.
  It removes `generation` from the project's queued changes and preserves the remaining fields in order, and it deletes a row only if `generation` was its only change, because the earlier daemon rejects empty changes too.
  When a message starts past the expected sequence, Dispatch reads the daemon's whole state again; if a message carries rows on both sides of a deleted row, it skips a sequence inside the message, Dispatch refuses that message and logs `legion intake: decode a state message; acknowledging it` at ERROR, and the next message starts past the expected sequence and triggers the whole read.
  `20261222161319_blocker_merge_reads` names this procedure as the cleaning its header asks for.

- `blocked_cycle_way_back.sql`, for a rollback below the release that names a `blocked_by` cycle.
  That release writes a new field, `cycle`, on a row of `blocked` in the controller tick notice: the issue above the row's issue on its own Dispatch parent chain that one of its own `blocked_by` links names while that issue waits for it.
  An earlier release knows no such field, so a tick notice still queued at the rollback that names a cycle fails on its backoff for ever and the tick reaches nobody.
  Run it with the daemon of the project that rolls back stopped, before the earlier image is pinned.
  It takes `cycle` off each row of `blocked` of each queued controller notice of that project and leaves every other field, every other row and every other project's notices as they are.
  What the strip costs is one word of one wake: the tick that row carries then names the child of the cycle as waiting on the issue above it, as the earlier release names it, and the next tick of the daemon that runs is whole again.
  A tick notice still queued with a held row of `root_merge_read` needs no strip: the earlier release decodes the word as the string it is.
  `packages/daemon/internal/api/contract_20261220050804_blocked-cycle-and-merge-read.go` names this procedure too.

- `check_look_way_back.sql`, for a rollback below the release whose check report names its check.
  Before returning to a daemon that chooses a check report from the claim's state, stop the new daemon and run it for each project being rolled back.
  Without this reset the old daemon can mistake a later phase completion for a check report, because a phase task no longer clears the kept look (`claims.serving_check_look`).
  It clears only kept looks on claims whose issues still run: done issues keep their looks so the old daemon can attribute their production reports, and another project's claims stay unchanged.
  Then start the previous daemon with its matching plugin and worker image.
  This step is needed only when that previous daemon lacks the explicit `checkOpenedAt` request field.

- `deployment_roles_way_back.sql`, for a rollback below the release that removed the deployment's `roles` setting (daemon API contract entry 20261221104757, `deployment-roles-setting-removed`).
  No page of this repository ever named it: it arrived on `main` with the merge that deleted `docs/rollbacks/` and has had no operator text until this entry, so what follows is its own comment lines and nothing more.
  Its three statements take, for one project, the controller's queued notices of a pod a role of the deployment waits for (`controller_notice` of kind `pod-wait-held`), the role of the running step on each issue of the catch-ups it still has queued (`stepRole`), and the work it still has queued for a role of the deployment.
  Run it with that project's daemon stopped and before the earlier image is pinned.
  Its first statement is the `pod-wait-held` delete that a rollback below the release that tells the controller of a start that waits for its pod needs, so that rollback is covered here and needs no statement of its own.

*The procedures below are retired: a rollback from this release meets no row they take.*
Each is kept because a checkout of an older release still holds it, and its own release's rollback still runs it from that checkout.
`stalled_merge_way_back.sql` takes `stalledMerges` off a queued controller tick; this release writes no such key (`record.ControllerTick` has none) and `20261228153529_admission_timer_notices_dropped` takes it off every queued tick it found, so no row of this release can carry it.
`stacked_carry_read_way_back.sql` deletes queued `stacked_carry_read` rows; that kind is retired, and this release refuses such a row as an `unknown kind` (`record`'s outbox decode).
`packages/daemon/internal/store/forward_merge_carry_way_back.sql` is gone: it, its test, its page and the `carry` key it took went together with the move of Legion scheduling to Dispatch tasks, and `20261228153512_github_read_rows_removed` deletes every queued `forward_merge_read` row whatever it carries.

*Payload keys with no procedure of their own.*
Each statement below belongs to a change that carries neither a migration nor a file in `packages/daemon/internal/store/`.

- **A controller tick that names what nothing starts.**
  The release writes a new field, `held`, on the controller tick notice: every issue the daemon's record holds in the workflow that stands in neither `admission.active` nor `admission.waiting`, each with one word for why nothing of it runs and the issues that hold it.
  An earlier release knows no such field, so a controller notice still queued at the rollback fails on its backoff for ever and the tick reaches nobody.
  Run this with the daemon stopped, before the earlier image is pinned:

  ```sql
  update outbox set payload = payload - 'held' where kind = 'controller_notice' and payload ? 'held';
  ```

  What the strip costs is one line of one wake: the tick that row carries then names the blocked issues alone, which is what the earlier release's controller reads anyway, and the next tick of the daemon that runs is whole again.
  The state's own key, `admission.held`, is served by the new daemon alone: no row holds it, no pod reads it from a queue, and the route already strips it for a caller whose plugin is below the contract that added it.

- **A held production check its closed tree cannot start.**
  The release tells the project's controller when a closed tree cannot start a production check's role or its pod needs operator action before it can be replaced, as a `controller_notice` row with payload kind `production-check-held`, and a `check_wake` row with `recheckHold` checks whether the role can start before it opens a new look.
  An earlier daemon cannot decode the notice kind or the recheck field; delete those rows first so the earlier daemon does not retry them.
  Stop the project's daemon before pinning the earlier image, and run this statement with the daemon stopped:

  ```sql
  delete from outbox
  where split_part(issue, '-', 1) = '<PROJECT>'
    and ((kind = 'controller_notice' and payload->>'kind' = 'production-check-held')
      or (kind = 'check_wake' and payload->>'recheckHold' = 'true'));
  ```

  The controller will not receive the deleted notices.
  This statement changes neither a production check nor its bound.
  Without the recheck row, an open held check waits for its existing bound.
  If the earlier daemon cannot run the last look and receives no report, the check closes as not run.

- **Undelivered hook prompts named on the issue.**
  The release holds a hook prompt the Envoy listener refuses to keep in the prompt's own outbox row, and names each prompt that ends undelivered in a Dispatch message on the issue, held for an hour so that every prompt to the same role that ends in that hour joins it.
  The held message's outbox row carries a new field, `hook_prompts`, beside its `body`, and the prompt that opens such a message also queues a notice to the issue's architect of a new kind, `hook-prompt-undelivered`.
  An earlier release knows neither the field nor the kind, so a held message or a notice still queued at the rollback fails on its backoff for ever: the issue never gets the message, and the notice fails every state read that passes it.
  Run this with the daemon stopped, before the earlier image is pinned:

  ```sql
  update outbox set payload = payload - 'hook_prompts' where kind = 'dispatch_message' and payload ? 'hook_prompts';
  delete from outbox where kind = 'notice' and payload->>'kind' = 'hook-prompt-undelivered';
  ```

  The strip costs the message nothing: its `body` holds the text the release wrote from the field at its last write, and the earlier release posts that body when the row comes due.
  The delete costs the architect the notice of each message still held, which names nothing the message does not.
  Roll the Envoy listener back before the daemon: an earlier daemon ends a hook prompt's row, and a phase-ended message's row, at the `404` a listener of this release answers it, and the message is lost, where an earlier listener keeps either for the role's next holder, as the earlier daemon expects.
  That is an order for step 7, which pins the earlier image, not a statement for step 5 or step 6.

- **The notices of a claim write the store refused.**
  The release tells the issue's architect and the project's controller of each refused claim write once, in a notice of a new kind, `claim-write-refused`: a `notice` row to the architect and a `controller_notice` row to the controller.
  An earlier release refuses a row of that kind at each attempt (`unknown notice kind`), so the row fails on its backoff for ever, and while that backoff holds the row ahead of now, the row fails every read of the project's state that passes it.
  Run this with the daemon stopped, before the earlier image is pinned:

  ```sql
  -- The notices to an architect and to the controller of a claim write the store refused.
  delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'claim-write-refused';
  ```

  Each deleted row costs one architect, or the controller, one notice of one refused claim write, and the refusal's lines stay in the daemon's log.
  The release records each refusal it told as a row of `processed_events`, whose id is `claim-write-refused:<claim>:<generation>:<SQLSTATE>:<constraint>`; an earlier release reads no such row, so the rollback needs no statement for those rows.

- **The unsent `memory-guard-kill` notices of the controller's pod.**
  A rollback below the release that guards the controller's pod's memory has two steps of its own.
  First, `controller_pod` must come out of `legion.yaml`: an earlier loader refuses the member by name (`unknown key runtime.kubernetes.memory_guard.controller_pod`), so its daemon does not start while the member stands.
  Take `controller_pod` out before the earlier image is pinned — before step 7, not in step 6 — and `legion config check` on the earlier image reads the file clean; a file that never set the member needs nothing.
  Second, delete the unsent `memory-guard-kill` notices, once.
  Each kill is a `controller_notice` outbox row whose payload's `kind` is `memory-guard-kill`; a sent notice leaves no row, so the rows that stand are the notices that release wrote and had not sent when its daemon stopped.
  An earlier release cannot send them: it refuses a controller notice of a kind it does not know (`unknown controller notice kind`), and its runner retries such a row on its backoff for ever.
  Stop that release's daemon, and run the block below once before the earlier release starts:

  ```sh
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1 <<'SQL'
  begin;
  delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'memory-guard-kill';
  commit;
  SQL
  ```

  It prints `BEGIN`, `DELETE <n>` for the notices it drops, and `COMMIT`; a rerun prints `DELETE 0` and changes nothing.
  The controller is not told of the kills those rows held, and the `ended` line of each kill stays in the `controller` container's log.
  That release adds no store migration, so nothing else in the database needs a statement.
  The controller's pod of that release's image runs on under an earlier daemon with the guard off: that daemon's answer to its launcher's hello carries no `memoryGuard` member, which the guard reads as "off", so from that answer on the guard ends nothing and the launcher sends no `launcher_memory_kill` frame on that connection.
  Such a pod is bounded by the kernel's stop of the whole container alone, until a launch that installs nothing replaces it with a pod of the earlier image.

- **A task whose steps run in another order.**
  The release takes a plan whose steps stand in another order than today's: the planner at any place, and the tester, the reviewer and the owner's acceptance in any order after the implementer (`Supported` in `internal/plan/validate.go`).
  The release before refuses that order wherever it reads it, so a rollback has three things to settle first, in this order.

  1. Let no task in another order run, with this release still running, before step 2 stops the daemons.
     The release before builds each task's moves from today's order, whatever its plan rows say: its table of moves back holds only a move to an earlier phase of today's order (`backwardRows` over `phase.BackwardPairs`), and it counts a move as a move back by today's order.
     So over a task of `implementer reviewer tester` it would count the review's approval, `reviewing` to `testing`, as a move back, with a pass, the pair `reviewing-testing` and the hooks it fires; it would hold no move for the tester's move back to `reviewing`; and over `implementer acceptance:owner reviewer` it would start the reviewer after the sign-off with the reviewer's own record of the phase, not the implementer's report.
     List each task of the project that is in the workflow and runs in another order:

     ```sql
     select distinct a.issue, a.task, t.state
     from plan_steps a
     join plan_steps b on b.issue = a.issue and b.generation = a.generation and b.task = a.task and b.position > a.position
     join plan_tasks t on t.issue = a.issue and t.generation = a.generation and t.task = a.task
     join issues i on i.key = a.issue and i.generation = a.generation
     where split_part(a.issue, '-', 1) = '<PROJECT>' and t.state not in ('done', 'left')
       and array_position(array['planner', 'implementer', 'tester', 'reviewer', 'acceptance'], a.role)
         > array_position(array['planner', 'implementer', 'tester', 'reviewer', 'acceptance'], b.role);
     ```

     Roll back only when it lists no row.
     For each row, let the issue run to `done`, or have its architect stop the task (`stop_task`) and give it a later version of the plan whose steps stand in today's order (`register_plan`), which starts that task at its first step.
     A task that runs the project's `default_steps` is listed the same way, since its steps are written to `plan_steps` too.

  2. Make `legion.yaml` one the release before takes, before step 7 pins the earlier image.
     Its loader refuses `projects.<KEY>.default_steps` in another order than today's (`readDefaultSteps` in `config/stage3.go`), and a hook whose `moves` names a pair that is no move back of today's order (`readHookMoves`).
     This release takes seven pairs more than that one: `planning-implementing`, `planning-testing`, `planning-reviewing`, `planning-accepting`, `testing-reviewing`, `testing-accepting` and `reviewing-accepting`.
     So put each project's `default_steps` in today's order, or remove the key, and remove those seven pairs from each hook, before you pin the earlier image; a daemon of the release before does not start on a file it refuses.
     Run the earlier release's `legion start --check-config` on the file to see it taken.

  3. Delete the hook prompts the release before refuses, with the daemon stopped, before the earlier image is pinned.
     A `hook_prompt` row of a move back in another order names a pair the release before does not take: its decode refuses it, which is no permanent refusal for that kind, so it fails the row at every attempt and its words reach nobody.

     ```sql
     delete from outbox where kind = 'hook_prompt' and split_part(issue, '-', 1) = '<PROJECT>'
       and (array_position(array['planning', 'implementing', 'testing', 'reviewing', 'accepting', 'retro', 'merging'], payload->>'to')
         < array_position(array['planning', 'implementing', 'testing', 'reviewing', 'accepting', 'retro', 'merging'], payload->>'from')) is not true;
     ```

     A deleted row is a hook's words that no worker reads for that move.
     The counts of moves back a task's row holds (`plan_tasks.backward_moves`) can keep a pair in another order; the release before reads the map and lists only its own pairs in a hook's words, so such a count stays and harms nothing.

- **The deployment's plan guidance.**
  The release that gives each owner the deployment's plan guidance adds one top-level key to `legion.yaml`, `plan_guidance`: the path of a Markdown file that the daemon reads at boot and appends to the system prompt of each owner alone.
  It adds no store migration, no column and no outbox kind, so there is no SQL to run and nothing to undo in the database.
  `plan_guidance` must come out of `legion.yaml` before the earlier image is pinned, in the change that makes step 7's pin: an earlier loader knows no such key and refuses the file by name (`unknown key plan_guidance`), so its daemon does not start while the key stands.
  The copy the daemon wrote under its state directory, `plan-guidance.md`, is read by no earlier release and costs it nothing where it stays.
  What the rollback costs is the guidance: an owner of the earlier release composes its prompt without it, and writes its plans from Legion's own text alone.
  Legion requires none of the guidance, and no refusal of a plan reads it, so no plan given under this release is refused after the rollback for the guidance.

**Changes that need no statement, and the order they do need.**
A change can constrain a rollback without putting a row or a column in its way.

- **The status writes that name their reading** (daemon API contract entry 20261129202346).
  The release adds no store migration, no outbox kind or payload key, and no `legion.yaml` key, and writes nothing in the database the earlier release cannot read.
  To roll back, re-pin the earlier daemon with its own plugin and worker image, and run that release's `legion controller start` and its `legion issue status`, with no `--sequence`, against the earlier daemon.
  An earlier daemon refuses `expectedSequence`, a member it does not read; an earlier `pi-legion` sends none, which this daemon refuses with `400 MISSING_FIELD`; so run the `legion` of the daemon's own release.
  Under `controller: operator`, the daemon refuses to mint a grant for a controller whose registration recorded another plugin contract than its own (`409 STALE_PLUGIN_CONTRACT`), so stop `legion controller start` and run it again with the matching release's `legion` and `pi-legion` installed.

- **Dispatch's notice receiver.**
  The daemon sends queued notices, status reasons and row-based reassert fences to `POST /api/v2/issues/{key}/notice-comments`, retains the same raw row, creation time, marker and `legion-<PROJECT>-outbox-<row>` HTTP key when a receiver does not serve that route, and never falls back to an ordinary comment or message write.
  Deploy Dispatch's notice receiver before relying on that path where the deployment can order them; there is no startup probe or fleet floor.
  Rolling Dispatch back removes availability of the new route but requires no database change, and already stored escaped comments remain inert and readable by the earlier receiver.
  The earlier receiver's search is the exception: it ranks a block by its whole text, so a stored notice with one very long block can make a whole search page fail there; to end that failure, deploy a Dispatch with this change again.
  Rolling the daemon back to a comment-posting build without the notice route restores ordinary comment sending and its size-refusal risk for enlarged queued bodies.
  That build still finds stored notices in both comment and message events, and its changed route can meet `422 KEY_REUSED` until the original key expires, delaying the notice and, for a status reason, that issue's later status rows.
  Do not replace the row or key to avoid that wait: marker recovery first finds a committed earlier post without creating a duplicate.
  The notice route adds no migration to remove.

- **The Dispatch release that takes a result's role from its session** (`20261128161114_check_results_no_role`).
  Deploy it after the daemon publishes: deploy that Dispatch release only after `GET /api/v1/issues/<KEY>/role-holders` on each running Legion issue lists the session of each running role.
  Before that, each Legion role session records its results with no role, and the answer of each write tells it so.
  A session whose role changed waits for the daemon's next publication to land, and in that time Dispatch takes the role from the set it holds: a new session records with no role, and the session of an ended claim keeps its role for a time.
  There is no rollback of Dispatch past it: each release before it is below Dispatch's rollback floor, and the migration's own header says what a rollback that did go past it would cost — putting the narrower role check back refuses each row that carries the empty role.
  That header is pinned by its `pgmigrate` identity (`packages/envoy/internal/dispatch/store/README.md`: an edit of a comment must append the previous file's identity), which is why this deploy order is written here and not in it.
