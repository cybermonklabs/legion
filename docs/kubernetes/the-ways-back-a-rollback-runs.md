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
A release's section supplies supplemental steps, such as a non-SQL action or SQL that belongs to no migration.
A required atomic group names its members without copying their SQL.

**The way back, and its fallback.**
A rollback past a daemon store migration runs its way back in place, on the project's database, before the earlier image starts.
From `legion-v30.0.2` to `legion-v28.13.1`, the 26 ways back run clean in the order below; `legion-v28.13.1` then applies no migration, reads each issue, plan, phase, step run and claim, and decodes each queued outbox row.
No daemon has run on the result, so how `legion-v28.13.1` drives a plan of several tasks that `legion-v30.0.2` left in flight is untested, and so is the time the ways back take on a production store: on a synthetic store of 20,000 issues they take 16 s.
A migration whose header says going back needs the database restored from a backup has no way back to run: a rollback past it restores the project's database from a point-in-time clone of a moment before that migration applied (its `schema_version.applied_at`).
The same restore is the fallback where a way back fails for a reason its header and its page do not cover.
A refusal whose page says to keep the current release, as an unresolved replacement preparation's does (below), is no reason to restore: keep the schema and the current release.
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

**Before rolling back past Dispatch run reports.**
Use the current release's `legion prepare-downgrade --config <path-to-legion.yaml>` while each project's current daemon is running.
When the daemon has an attempted bind to verify, Dispatch must support downgrade retirement.
On a shared box, run it as the Unix user that runs `legiond`.
On Kubernetes, run the same command inside the current daemon container before scaling the Deployment to zero.
The command uses the daemon's identity-checked local socket, with the same Unix-user access as `legion stop`.
Continue to the stop and re-pin steps only after preparation succeeds for each project whose database you will roll back.
When the target can use the current configuration and schema, a shared-box operator can stage the earlier `legiond` beside the current `legion` and use `legion restart --prepare-downgrade <project>` to make one command verify the drain, stop the current daemon and start the staged binary.

Preparation closes new report binding admission for the project and waits for a bind already in flight.
The current daemon keeps that restriction across restarts.
It applies or returns accepted reports through their original sessions, waits for any return notice to leave the outbox, and verifies the retirement of each tracked launch in Dispatch before reporting completion.
If the command fails, keep this release running and retry after resolving the reported read, receipt or retirement failure.
Dispatch seals an absent launch whose bind was attempted, so a delayed bind cannot reopen it.
When the exact report's launch was already retired or Legion finds its original work obsolete, Dispatch records the receipt as returned with its reason and keeps the report readable.

If you cancel a downgrade, or upgrade again without running the SQL that removes the report tables, run `legion cancel-downgrade --config <path-to-legion.yaml>` on the current daemon.
The current daemon logs a closed admission at boot and keeps it until an operator reopens it.
Reopening also queues a replacement report identity for workers whose exact retired binding still names their current work.
An eligible worker between turns resumes its existing session, receives the replacement identity for the same run, and uses it for the next report.
Old identities stay retired.

Manually starting an earlier binary can bypass this procedure.
With the current Dispatch producer, a new report submission or binding is refused when a competing started run in the same step slot has no start ordinal, as an earlier writer may leave it.
The refusal protects the slot from an ambiguous report and leaves stored receipts available for exact recovery when the corresponding daemon returns.

**How to run them.**

1. Read the header of each migration the command printed, and its file `docs/rollbacks/<migration>.md` where one exists, and take the steps they ask for before its way back, such as a list to save from a read or an issue to let reach its next step's start, and those that the section of each release the rollback goes past asks for before its ways back, such as a read that has to come back empty, or a project to resume while that release still runs.

2. Stop every project's daemon on that database, and keep each stopped until the last step.

3. Delete the queued rows of each outbox kind that the target release does not know and that no way back takes care of, as "Queued rows of an outbox kind the target release does not know" below says.

4. Where the command printed the way back of `20261204000400_tree_run` and not that of `20261201223437_done_by_checks`, add block A of the way back of `20261201223437_done_by_checks` to what it printed, once for each project, at the place of `20261201223437` in that order, which `select version from schema_version order by applied_at desc, version desc` shows.
   The release the rollback goes to then holds that migration but none of the code that writes the rows its block A takes out, as [Rolling back the release that closes an issue when its checks pass](../rollbacks/20261201223437_done_by_checks.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass) says.

5. Run each way back the command printed, and the block A of step 4 where it applies, in that order.
   Use `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1`, as [Reaching the daemon's database by hand](reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand) says.
   Run them separately unless their procedure requires a grouped transaction.
   The [saved-workspace procedure](../rollbacks/20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace) requires one transaction for its selected group blocks, not separate executions.
   Follow its full-crossing and partial-crossing conditions.
   Complete any prerequisite ways back before that group, as their headers require.
   Keep the other ways back in their printed order.
   A way back that holds `<PROJECT>` runs once for each project that rolls back, with `<PROJECT>` that project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
   A part that an inner comment marks runs only where that comment says.
   Where a statement fails, `ON_ERROR_STOP` stops `psql` there.
   Fix what the error names, as the paragraphs above that way back say, before continuing.
   Rerun a failed grouped transaction from its beginning, not from the statement that failed.
   Rerun an ungrouped way back before the next one.
   Where a way back refuses work that only the release the rollback leaves can resolve, as those of `20261213172834_claim_pod_replacement_hold` and `20261209072212_children_wait_owner` refuse an open preparation or a wait beside another task, start that release again: its `Migrate` applies again each migration whose way back deleted its version row (each of the 26 from `legion-v30.0.2` does), though what those ways back deleted stays deleted.
   Resolve what the refusal names with it running, then start again from step 1.

6. Take the steps that come after the ways back: those that each printed migration's header, and its file `docs/rollbacks/<migration>.md` where one exists, ask for after its way back, such as issues of a saved list to set back to `todo`, and those of each such release that no migration holds, which its section gives, such as a key to take out of `legion.yaml`.

7. Pin the earlier image only then, and start the daemons.

**What stays recorded.**
A migration that carries no way back, and one whose way back keeps its version row, stays in `schema_version` after the rollback.
The earlier release's `Migrate` applies only the migrations it holds that the store lacks, and the roll forward finds such a version recorded and applies nothing of it again, so what that migration added stays in place across both.
The highest version the store records, which `legion state` reports, can then be one the earlier release does not hold.

**Queued rows of an outbox kind the target release does not know.**
An outbox kind is a constant of `record.OutboxKind` in `packages/daemon/internal/record/outbox.go`, and the three state kinds, `state_change`, `state_admission` and `state_boot`, are constants of `packages/daemon/internal/stateevent/stateevent.go`.
Up to `20261207062440_drop_outbox_kinds`, a new kind came with a migration that added it to the store's list of kinds, and that migration's header says what a rollback past it does with the kind's queued rows: its way back deletes them where they must go, after it reads them where its section says, such as the pending merge reads that the way back of `20261201223438_merged_new_work` lists before it deletes its `merge_read` rows.
A kind added after `20261207062440_drop_outbox_kinds` needs no migration of its own; another migration's way back may still delete its queued rows.
The target release puts such a kind in no outbox lane (`record.LaneKinds`), so any row that no way back deletes waits through the rollback and runs at the roll forward, when what it tells can be long over.
The way back of `20261207062440_drop_outbox_kinds` puts back the table `outbox_kinds` with the kinds listed in its header, and the foreign key from `outbox.kind` to it, which refuses a queued row of any other kind with SQLSTATE 23503, naming the kind, and changes nothing.
It restores `agent_message` only while `20261203093000_outbox_kind_agent_message` is recorded: if that migration arrived after the table drop, its way back runs first, and the table must not regain its rolled-back kind.
So with every daemon stopped, before the first way back, list the kinds the outbox holds, `select kind, count(*) from outbox group by kind`, and delete the queued rows of each kind that no `OutboxKind` constant of the target release names (`git show <tag>:packages/daemon/internal/record/outbox.go` and `git show <tag>:packages/daemon/internal/stateevent/stateevent.go`) and that the way back's restored table does not hold (the `insert` statements of the way back in `packages/daemon/internal/store/migrations/20261207062440_drop_outbox_kinds.up.sql`), `delete from outbox where kind = '<kind>';`.
Leave the rows of the restored kinds to the ways back: a delete before them would take rows that a way back reads first, such as those merge reads.
Where the way back of `20261207062440_drop_outbox_kinds` refuses a row all the same, the error names a kind its list lacks: delete that kind's rows and run it again.
