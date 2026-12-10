20261210084214_legacy_reviewer_runs writes the ended run of each reviewer's step that no start recorded and whose `phases` row keeps a review decision, the run the state reads that decision through; it reads `phases.entry`, `phases.entry_task` and `phases.entry_raised_at`, three of the six, and writes none of them, so the block holds over it, and it writes no outbox kind check and inserts no row into `outbox_kinds`; a rollback past it runs [Rolling back the release that gives an earlier reviewer's decision its run](#rolling-back-the-release-that-gives-an-earlier-reviewers-decision-its-run), its own section.

## Rolling back the release that gives an earlier reviewer's decision its run

The migration `20261210084214_legacy_reviewer_runs.up.sql` writes one ended run for each reviewer's `phases` row that holds a decision and an entry above 0, stamped with a reviewer's step of its issue's current plan that no task stands at, running or held, unless its tree's root lingers, where that step's place holds no run, or its latest run is of an earlier generation and reads `uncounted`.
Such a reviewer ran before the daemon recorded the runs of steps, or under the release a rollback below the release that records each step went back to, and `20261207052831_step_runs` stamped its row but gave its entry to no run.
The run takes the count the daemon's boot gives such a run: 0 where the place holds no run, else one past the `uncounted` row, so there the place's next start counts one more.
Where it follows an `uncounted` row it marks that row ended, as the boot's open does, so the row keeps its key and count and its claim no longer reads as working a step.
Its claim, entry facts and moment are the row's; it names no pull request, keeps no record and changes no other row.

Run the way back below in a rollback to a release that does not hold this migration, with every project's daemon on that database stopped.
It is first in [the release rollback order](20261207052831_step_runs.md#release-rollback-order), before `20261209072212_children_wait_owner`, `20261208231848_step_run_waits`, `20261207052831_step_runs` and the rest of that release, and before the older `20261208143936_step_commits` release.
`git ls-tree -r --name-only <tag> packages/daemon/internal/store/migrations` lists the migrations the release of `<tag>` holds, and `select version from schema_version order by version desc` lists the versions the store recorded.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`; it is one transaction, and it runs again with no error.

```sql
begin;
delete from schema_version where version = 20261210084214;
commit;
```

The header of `20261210084214_legacy_reviewer_runs.up.sql` carries this same block.

The way back deletes only this migration's version row and keeps every run the migration wrote, and the ended mark it gave each `uncounted` row it followed: nothing marks such a run as the migration's, since an earlier release left ended runs with no record too.
The release before reads both as ended runs of their place, so its state serves the decision too.
The roll forward finds each such place's latest run ended, so it writes no run twice.
A rollback below `20261207052831_step_runs` folds each place to its latest run, which keeps such a run and drops the row below it, and copies the run's entry facts back onto the `phases` row they came from, writing `entry_given_entry` and `entry_given_generation` from the run where the row holds a given task, as it does for each run.
