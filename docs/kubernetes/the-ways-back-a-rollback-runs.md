# The ways back a rollback runs

A store migration has no down file: what undoes it at a rollback is its way back.
`legiond ways-back` runs the ways back of a rollback in one transaction ("The command that runs them" below); where it refuses only a way back that holds `<PROJECT>` or an optional part, an operator runs them by hand instead (the manual route of step 5).
Not every migration carries a way back: one stays recorded, and a rollback past another needs the database restored from a backup ("What stays recorded" below).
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
A rollback past a daemon store migration that carries a way back runs that way back in place, on the project's database, before the earlier image starts.
From `legion-v30.0.2` to `legion-v28.13.1`, the 26 ways back run clean in the order below; `legion-v28.13.1` then applies no migration, reads each issue, plan, phase, step run and claim, and decodes each queued outbox row.
No daemon has run on the result, so how `legion-v28.13.1` drives a plan of several tasks that `legion-v30.0.2` left in flight is untested, and so is the time the ways back take on a production store: on a synthetic store of 20,000 issues they take 16 s.
A migration whose header says going back needs the database restored from a backup has no way back to run: a rollback past it restores the project's database from a point-in-time clone of a moment before that migration applied (its `schema_version.applied_at`).
The same restore is the fallback where a way back fails for a reason its header does not cover.
An unresolved replacement preparation (below) is no reason to restore: keep the schema and the current release.
The deployment's restore procedure gives the steps, which no rollback has run yet; a restore must start within 7 days of its restore point, the transaction logs the instance keeps (`TransactionLogRetentionDays` in `packages/envoy/infra/gcp/dispatch_cloud.go`), and loses every write made after that point and what the procedure lists beside it.

**Which ways back.**
A rollback takes back each migration that the store recorded (`schema_version`) and that the target release's `packages/daemon/internal/store/migrations` does not hold: it runs the way back of each one that carries one, and each other one stays recorded or needs a restore.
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

**The command that runs them.**
`legiond ways-back`, run with the image of the release the rollback leaves, is the automatic route of steps 3 and 5 below.
In one transaction it runs each procedure of "The SQL that belongs to no migration" whose entry applies, then the delete of the queued outbox rows that "Queued rows of an outbox kind the target release does not know" below says go, then the ways back the command above prints, in its order.
It takes none of the steps that steps 1, 4 and 6 give the operator: those stay steps the operator takes.
Choose the route before step 3, and take steps 3 and 5 by that route alone: a run after a manual step 3 runs the procedures and the deletes a second time, and a write by hand is outside the run's transaction.
The manual route is only for a rollback that the command refuses for nothing but a way back that holds `<PROJECT>` or an inner comment that marks an optional part, as step 5 says, and `legiond ways-back --plan` shows that before step 3.
It reads the database from `postgres_dsn` in the `legion.yaml` that `--config` names.
It names the target release by a checkout that holds the whole history of main, `--repository <dir> --target <tag or commit>`, or by the manifest that `legiond ways-back manifest --repository <dir> --target <tag or commit>` printed from one, `--target-manifest <file>`, so a cluster Job with no checkout can run it.
That manifest holds the target's migrations, the outbox kinds its daemon decodes, and for each procedure whether the target lacks the feature commit that procedure takes back.
The runner refuses a manifest that leaves out a field or gives one as `null`, and both commands refuse a shallow clone.

The projects of the database are each value of a column named `project` of a table in the search path, the project of each issue that `outbox` and `step_starts` queue, and the project that each daemon's hold session names.
Where a migration's way back runs, every project of the database rolls back, since the schema they share goes back: the procedures run for each of them, the delete takes the rows of every project, and `--project` must be left out or name every project of the database.
Where none runs, `--project <key>` names each project that rolls back, and the procedures and the delete take the rows of those projects alone.
Where no way back, no procedure and no delete applies, and each migration the target lacks stays recorded, the run writes nothing: it names each migration that stays recorded and changes no row.

Before it writes anything, it refuses, and names what it refuses:

- a daemon that runs on the database: a session named as a daemon's hold (`legion <project> boot …`), or a session that holds the daemon lock or the leader gate of a project of the database, or the claim index build's lock;
- another session that holds a lock on `schema_version`, by its process ID and `application_name`, or a prepared transaction that holds one, by its name; the run then reads nothing more, because that session may hold the ledger in a mode that keeps each read of it waiting;
- a way back that holds `<PROJECT>`, or an inner comment that marks an optional part;
- a way back of more than one transaction, or with a statement that runs only outside a transaction, such as `create index concurrently`, `reindex schema` or `vacuum`;
- a migration that carries no way back and that `waysback.NoWayBack` (`packages/daemon/internal/waysback/nowayback.go`) does not name, or names as one whose rollback needs a restore;
- a project that rolls back past `20261228153458_task_workflow_imports` and has a row in `task_workflow_imports`: an import with Dispatch's receipt, an import prepared with no receipt, which may have been sent, or work the upgrade staged for the import, as [its rollback note](../rollbacks/20261228153458_task_workflow_imports.md) says to keep such a project on the task release;
- in a run that writes, a sequence of the database that the run's role cannot alter, because another role owns it, whatever the grants of the run's role on it: a column's identity draws from its sequence with no grant, and a `SECURITY DEFINER` function draws as its owner;
- the case of step 4;
- a version that the store recorded or the target holds and this release does not;
- a file of `packages/daemon/internal/store` it has no rule for;
- a queued outbox row of a kind that the target does not decode and that `waysback.OutboxRules` gives no rule, or whose rule names a procedure that does not apply;
- a `--project` key with a character other than a letter, a digit or an underscore;
- where a way back runs, a `--project` that does not name exactly the projects of the database, or a project key of the database with a character other than a letter, a digit or an underscore where a procedure runs.

A run takes, without waiting, `schema_version` in the mode that keeps every other session from reading it, the daemon lock and the leader gate of each project of the database and of each project that `--project` names, and the claim index build's lock, and holds them until it ends.
A daemon's boot takes its project's hold, then reads `schema_version`, and only then writes, so a daemon of any project that starts during the run, a project the run never read included, waits for the run to end and reads the ledger the run leaves; a daemon that started before the run is a hold session that the run reads and refuses.
It moves the leader epoch of each project it takes back on and clears its boot, so a daemon that held one of those projects before the run is deposed, and its gate refuses each write it sends after the run.
Just before the commit, it reads again the daemons' hold sessions and lock holders, the projects of the database, and the locks it must hold, and refuses a daemon that started, a project that appeared, or a lock it lost.
Before its first write, it alters each sequence of the database to the increment it has, which changes nothing of the sequence but makes PostgreSQL write it again in storage that the run's transaction owns, and holds that lock until it ends: a rollback of the run then takes back what a statement did to the sequence, through `setval`, `nextval`, a column's default or identity, or a function, and no other session draws from it during the run.
Where a way back, a procedure or the commit refuses, the whole transaction rolls back, what it did to a sequence included, so the run changes nothing and the release the rollback leaves can start again.
Where the reply to the commit is lost, the run asks the server whether the transaction committed: where the server says it committed, the run is done; where the server says it did not, the run exits 1 and changed nothing; where the server cannot say, the run prints the transaction's ID and exits 4.
A plan cannot tell whether that transaction committed: a run where only a procedure runs leaves a plan as it was.
Before anything else runs on the store, run `legiond ways-back --outcome <transaction ID> --config <legion.yaml>`: it reads only whether that transaction committed (`pg_xact_status`), and exits 0 where it did, 1 where it did not, and 4 while the store still cannot say.
It prints each notice that the server sends, such as the list a way back raises for the operator, as `NOTICE from <migration or procedure>: <message>`.

`--plan` prints the migrations it would take back in their order, the projects, each procedure with its feature commit, what it does with the queued rows of each kind the target does not decode, each daemon it finds and each refusal, in a read-only transaction that takes no advisory lock and no lock of its own, only the read locks of its queries, so it is safe while the daemons run.
A plan refuses a daemon that it finds, as a run does.
A plan does not run the ways back, so it cannot predict a refusal that a way back raises from the rows it reads, such as the refusal of `20261229143831_kept_forgotten`'s way back of an approval its target could lose.
It exits 0 when it is done or has nothing to do; 1 on an error after which the store holds no write of the run, such as a database it cannot reach, a manifest it cannot read, or a transaction that rolled back or that the server says did not commit; 2 on a usage error; 3 on a refusal, which changed nothing; and 4 where the server cannot say whether the commit landed, so the store holds all of the run's writes or none of them.
With `--plan`, 3 says that a run would refuse.

**How to run them.**

1. Read the header of each migration the command printed, and take the steps they ask for before its way back, such as a list to save from a read or an issue to let reach its next step's start.
   Read "The SQL that belongs to no migration" below as well, and take here the steps its entries place while this release still runs, such as the Dispatch check that `attestation_record_way_back.sql` says to stop requiring before the daemon goes back.
   The command prints none of those procedures, and `legiond ways-back` takes none of the steps they place before the daemons stop, so this step is the only place a rollback meets those steps.

2. Stop every project's daemon on that database, and keep each stopped until the last step.

3. On the automatic route, take nothing here by hand: `legiond ways-back` runs these procedures and this delete itself, in this order, in the transaction of step 5.
   On the manual route, run, with every daemon still stopped, each procedure of "The SQL that belongs to no migration" below whose entry applies to this rollback.
   They belong to changes that carry no migration, so no header holds them and the command above does not print them; run them before step 5 runs the first way back, unless their entry names another moment.
   Then delete the queued rows of each outbox kind that the target release does not know and that no way back takes care of, as "Queued rows of an outbox kind the target release does not know" below says.
   That delete comes second, and never first: a procedure above can couple the rows it takes to a rewrite in one transaction, as `attestation_record_way_back.sql` couples its `attestation_record` deletes to its `plan_record` rewrite, and a delete that took those rows before the transaction began would stay deleted when the rewrite failed.

4. Where the command printed the way back of `20261204000400_tree_run` and not that of `20261201223437_done_by_checks`, add block A of the way back of `20261201223437_done_by_checks` to what it printed, once for each project, at the place of `20261201223437` in that order, which `select version from schema_version order by applied_at desc, version desc` shows.
   The release the rollback goes to then holds that migration but none of the code that writes the rows its block A takes out.

5. On the automatic route, run `legiond ways-back` here, with every daemon still stopped, first with `--plan` and then without it.
   It runs the procedures and the delete of step 3 and then each way back the command printed, in that order and in one transaction, and refuses by name a rollback that step 4 applies to.
   Where it refuses, it changed nothing.
   Where it refuses only a way back that holds `<PROJECT>` or an inner comment that marks an optional part (`-- -- Block A`), which the manual route below runs by hand, take steps 3 and 5 by the manual route from their start.
   Every other refusal stops the rollback: resolve what it names, such as a daemon that runs or a lock another session holds, and run the command again; the manual route does not make such a step safe.

   On the manual route, run each way back the command printed, and the block A of step 4 where it applies, in that order, as the lines below say.
   Use `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1`, as [Reaching the daemon's database by hand](reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand) says.
   Run them separately unless their procedure requires a grouped transaction.
   The saved-workspace ways back require one transaction for their selected group blocks, not separate executions.
   Complete any prerequisite ways back before that group, as their headers require.
   Keep the other ways back in their printed order.
   A way back that holds `<PROJECT>` runs once for each project that rolls back, with `<PROJECT>` that project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
   A part that an inner comment marks runs only where that comment says.
   Where a statement fails, `ON_ERROR_STOP` stops `psql` there.
   Fix what the error names, as the paragraphs above that way back say, before continuing.
   Rerun a failed grouped transaction from its beginning, not from the statement that failed.
   Rerun an ungrouped way back before the next one.
   On either route, where a way back refuses work that only the release the rollback leaves can resolve, as those of `20261213172834_claim_pod_replacement_hold` and `20261209072212_children_wait_owner` refuse an open preparation or a wait beside another task, those of the two `issue_stopped_by` migrations refuse a stop their target cannot keep or a queued row their target cannot read (SQLSTATE `LGW04`), and that of `20261229143831_kept_forgotten` refuses an approval that its target could lose, start that release again.
   After a refused run of `legiond ways-back`, the store is as it was before the run.
   After a refusal on the manual route, that release's `Migrate` applies again each migration whose way back deleted its version row (each of the 26 from `legion-v30.0.2` does), though what those ways back deleted stays deleted.
   Resolve what the refusal names with it running, then start again from step 1.

6. Take the steps that come after the ways back: those that each printed migration's header asks for after its way back, such as issues of a saved list to set back to `todo`.
   Take also the steps of a crossed release that adds no store migration, which no header can carry.
   Each removes a key of `legion.yaml` that an earlier release refuses by name, so its daemon does not start while the key stands.
   Take them now, with every daemon still stopped, before step 7 pins the earlier image.
   They ask for nothing before step 2 and nothing after step 7.

   - A rollback below contract 144, cybermonklabs/legion#4021, the release that guards an issue pod's memory, takes `runtime.kubernetes.memory_guard` out of `legion.yaml` before the earlier image is pinned, since a release before it refuses the key by name, and runs no SQL.
     It adds no store migration, and the note its guard sends is a `role_message` outbox row, a kind a release before it already decodes.

   - A rollback past the controller memory guard, contract 217, cybermonklabs/legion#4273, also takes `runtime.kubernetes.memory_guard.controller_pod` out of `legion.yaml`; a microVM controller pod returns to gVisor at that image's first launch that replaces it.

7. Pin the earlier image only then, and start the daemons.

**What stays recorded.**
A migration that carries no way back, and one whose way back keeps its version row, stays in `schema_version` after the rollback.
The earlier release's `Migrate` applies only the migrations it holds that the store lacks, and the roll forward finds such a version recorded and applies nothing of it again, so what that migration added stays in place across both.
The highest version the store records, which `legion state` reports, can then be one the earlier release does not hold.
`legiond ways-back` lets a migration that carries no way back stay recorded only where `waysback.NoWayBack` names it `Kept`.
It refuses one that the table names `Restore`, one that the table names `Kept` and whose header asks for a restore, and one that the table does not name.
A `Kept` migration can still keep a project on this release: a rollback past `20261228153458_task_workflow_imports` keeps its tables, but the earlier release cannot take back the work a project staged for Dispatch's task workflow.
`waysback.crossings` (`packages/daemon/internal/waysback/crossings.go`) names each such migration with the rows that keep a project, and the runner refuses each project that rolls back and has such a row, in a plan and in a run, before it writes.
`TestNoWayBackClassifiesEachMigrationThatCarriesNoWayBack` fails while a migration that carries no way back has no entry, so a new one gets its entry when it lands.

**Queued rows of an outbox kind the target release does not know.**
An outbox kind is a constant of `record.OutboxKind` in `packages/daemon/internal/record/outbox.go`, and the three state kinds, `state_change`, `state_admission` and `state_boot`, are constants of `packages/daemon/internal/stateevent/stateevent.go`.
Up to `20261207062440_drop_outbox_kinds`, a new kind came with a migration that added it to the store's list of kinds, and that migration's header says what a rollback past it does with the kind's queued rows: its way back deletes them where they must go, after it reads them, such as the pending merge reads that the way back of `20261201223438_merged_new_work` lists before it deletes its `merge_read` rows.
A kind added after `20261207062440_drop_outbox_kinds` needs no migration of its own; another migration's way back may still delete its queued rows.
The target release puts such a kind in no outbox lane (`record.LaneKinds`), so any row that no way back deletes waits through the rollback and runs at the roll forward, when what it tells can be long over.
The way back of `20261207062440_drop_outbox_kinds` puts back the table `outbox_kinds` with the kinds listed in its header, and the foreign key from `outbox.kind` to it, which refuses a queued row of any other kind with SQLSTATE 23503, naming the kind, and changes nothing.
It restores `agent_message` only while `20261203093000_outbox_kind_agent_message` is recorded: if that migration arrived after the table drop, its way back runs first, and the table must not regain its rolled-back kind.
On the manual route, with every daemon stopped, before the first way back, list the kinds the outbox holds, `select kind, count(*) from outbox group by kind`, and delete the queued rows of each kind that no `OutboxKind` constant of the target release names (`git show <tag>:packages/daemon/internal/record/outbox.go` and `git show <tag>:packages/daemon/internal/stateevent/stateevent.go`) and that the way back's restored table does not hold (the `insert` statements of the way back in `packages/daemon/internal/store/migrations/20261207062440_drop_outbox_kinds.up.sql`), `delete from outbox where kind = '<kind>';`.
Leave the rows of the restored kinds to the ways back: a delete before them would take rows that a way back reads first, such as those merge reads.
Where the way back of `20261207062440_drop_outbox_kinds` refuses a row all the same, the error names a kind its list lacks: delete that kind's rows and run it again.

On the automatic route, `legiond ways-back` takes the queued rows of each kind that the target does not decode by the rule of `waysback.OutboxRules` in `packages/daemon/internal/waysback/rules.go`:

- the rows of a kind that the selected way back of `20261207062440_drop_outbox_kinds` puts back stay for the ways back;
- a kind whose rule names a procedure, `attestation_record` and `stacked_carry_read`, keeps its rows for that procedure, and the run deletes the rows the procedure leaves; where that procedure does not apply, the run refuses;
- the run deletes the rows of each other kind with a rule;
- the run refuses a kind with no rule, by name: a release newer than the runner's wrote it, so run the ways back with the image of that release, or give the kind a rule.

The run deletes those rows after the procedures and before the first way back, and a kind that a release after the runner's adds has no rule, so the run refuses its rows.

**Queued rows whose payload carries a key the target release does not know.**
The section above takes a queued row whose *kind* the target release does not name.
A row of a kind that release does know can still carry a payload key it does not know, and that row fails for the same reason and is caught by none of the steps above: the target release decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`), and a decode error is a permanent refusal for no kind (`permanentRefusal` in `internal/daemon/outbox.go`), so such a row fails at every attempt and is retried on its backoff until the roll forward.
Several of these rows cost more than their own delivery: a `notice` row of a kind or key the target release cannot decode is one of the rows `WaitingNotices` returns, the state source reads every one of them through `pacedCatchUps`, and the decode fails there too, so `GET /legion/v1/state` fails for the whole project — `legion state` and the controller's state reads with it — and the release of an architect's waiting notices (`releaseWaiting`) fails the same way.
A role's `read_record` fails with it for the issue that the row names, and for every issue where the target release still makes one issue's record from the state of the whole project (it has no `WaitingNoticesOfIssue` in `packages/daemon/internal/record`).
A queued `state_change` row that cannot be decoded holds back every later state row of its project, so Dispatch would hear no state event of the project again, the earlier release's own boot event included.

The steps below belong to changes that carry no store migration, so the command above prints no header for them and the ways back hold no place for them.
`legiond ways-back` runs each entry that applies, once for each project it takes back, before the delete of queued rows and the first way back.
On the manual route, unless an entry says otherwise, run its statement with every daemon of the database stopped, after step 2 and before step 5 runs the first way back, through `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1`.
`<PROJECT>` is the project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
A statement that names the project takes the rows of the project that rolls back alone (`split_part(issue, '-', 1)` is a row's project, since a project key holds no hyphen), so one project can roll back while another stays on this release.
Each statement runs again with no error, and a second run changes nothing.

*The SQL that belongs to no migration.*
`packages/daemon/internal/store/` holds the procedures below beside the migrations.
Each is a file that `legiond ways-back` or an operator runs, not a way back of a migration, so the command above does not print it: this list, and the table `Features` in `packages/daemon/internal/waysback/features.go` that the runner reads, are where a rollback finds it.
An entry applies to a rollback where the target release lacks the change its procedure takes back: where the feature commit that `Features` names for the file is not an ancestor of the target's commit (`git merge-base --is-ancestor <feature> <target>` exits 1).
Whether the target's checkout holds the file is no test of that: some files moved into `packages/daemon/internal/store/` long after their change, as `fee55f80` moved `plan_needs_way_back.sql`, `step_variant_way_back.sql`, `followed_topic_way_back.sql` and `check_look_way_back.sql` out of this guide on 2026-12-10, and `14bf4b8d` moved `deployment_roles_way_back.sql` out of `docs/rollbacks/` on 2026-12-29.
The runner refuses a file of `packages/daemon/internal/store/` that `Features` does not name, unless `NotRollbackSQL` in the same file says it is no rollback's, as it says of `obsolete_holds_precheck.sql`, the read-only check before an upgrade past `20261223231252_obsolete_holds`.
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

- `deployment_roles_way_back.sql`, for a rollback below the release that brought the roles of a deployment and the step phase (`20261130141605_deployment_roles`).
  That release queues work for a role of the deployment, controller notices of a pod that such a role waits for (`pod-wait-held`), the role of a running step on each issue of a catch-up (`stepRole`), and state events that name either, and an earlier release knows neither those roles nor that phase.
  Run it with the daemon of the project that rolls back stopped, before the earlier image is pinned.
  It deletes that project's queued work for a role outside the six an earlier release knows, its `pod-wait-held` notices, its hook prompts of a move that leaves or reaches `step`, its state events that name `stepRole` or a claim of such a role, and its conflict notices to such a claim, and it takes `stepRole` off each issue of its queued catch-ups.

*The procedures below are retired: a rollback from this release meets no row they take.*
Each is kept because a checkout of an older release still holds it, and its own release's rollback still runs it from that checkout.
`legiond ways-back` runs each of them where its entry of `Features` applies, and finds no row to take.
`stalled_merge_way_back.sql` takes `stalledMerges` off a queued controller tick; this release writes no such key (`record.ControllerTick` has none) and `20261228153529_admission_timer_notices_dropped` takes it off every queued tick it found, so no row of this release can carry it.
`stacked_carry_read_way_back.sql` deletes queued `stacked_carry_read` rows; that kind is retired, and this release refuses such a row as an `unknown kind` (`record`'s outbox decode).
`packages/daemon/internal/store/forward_merge_carry_way_back.sql` is gone: it, its test, its page and the `carry` key it took went together with the move of Legion scheduling to Dispatch tasks, and `20261228153512_github_read_rows_removed` deletes every queued `forward_merge_read` row whatever it carries.
