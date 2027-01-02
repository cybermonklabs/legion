- **Outcome:** Two pull requests that each add a Dispatch migration no longer conflict in the list of the migrations that lock a standing table. And the lock test now refuses a migration that replaces a busy table with a relation of the same name.
- **Why:** Each such migration added its line at the end of `store/testdata/lock_form_migrations.txt`. So every open branch conflicted there whenever another one landed, and each conflict cost a merge and a new `ci` run. The file changed 20 times between 1 January 12:00Z and 2 January 03:40Z (INFRA-10507).
- **Change:** tests and the store's guide. Nothing that Dispatch runs changes.
  - A new migration gets an empty file of its name in `store/testdata/lock_form_migrations.d/`. The repository lists routes in the same way, in `internal/dispatch/api/testdata/internal-routes/`.
  - The old list stays as it is and is still read, so an open branch that added its line there goes on working.
  - Both tests that read the list read both places now: the lock test, and the test that gives `dispatch_reader` the right to read each new column.
  - The mark `nowait`, with which `main` lets one migration ask for its table without waiting (#17319), is read in the list and in a file of the directory. Such a file holds the word `nowait`, with the reason in lines that begin with `#`.
  - Both tests fail on a migration that stands in both places, on a line or a file that names no migration, and on a file that holds any other word.
  - The lock test no longer lets a migration drop a busy table, give its name to a view and take another table too. Before, it took the busy table for gone. The review of #22176 found this. A table that is not busy may be replaced in that way beside the tables to which it points.
  - The guide now says that a migration takes several tables in one statement and one mode, and that it gives no lock back.
- **Proven by:** `TestALockFormMigrationIsListedInOnePlace` gives the reader a list and a directory of its own: two cases that are right, and one for each of three faults. `TestALockFormMigrationAsksAtOnceByItsMarkInTheListOrInItsFile` gives it a mark in the list, a mark in a file, and a file with another word, which it refuses. `TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce` has six more cases. It refuses four: the busy table that a view replaces, a stronger lock given back, a drop of the busy table itself beside others, and a partitioned table without its partitions. It accepts two: a table that a view replaces, beside the table to which it points, and a dropped table with a name that `information_schema` has too. The control has one fact for both rules and looks the name up in every schema, as before. There the same test fails on those two (`f78d6d80bc` on `scratch/INFRA-10507-lock-form-directory-control`, run `20270102T063628Z-f78d6d80bc10-d520`). See Verification for the runs.
- **Not proven:** No migration uses the directory yet. So on the real files, both tests read the old list alone.

## Verification

The head is the merge of `main` at `133bd5829f`, with two files solved by hand: `migration_locks_test.go` and `README.md`. `lock_form_list_test.go` and `key_columns_reader_test.go` changed with them for the mark.

`"$LEGION_REMOTE_TEST" --ref ba237d5c2e72e10e3f353b50848ccc90e4244fc2 --bazel //packages/envoy/internal/dispatch/store:store_test_shard_1 --test-arg '-test.run=^(…)$'`, with `TestALockFormMigrationIsListedInOnePlace`, `TestALockFormMigrationAsksAtOnceByItsMarkInTheListOrInItsFile`, `TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation`, `TestAKeyColumnComesWithTheReadRolesRight`, `TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce` and `TestHeldRelationLockRuleAllowsOnlyOneExistingRelation`: pass. Run `20270102T131230Z-ba237d5c2e72-d3cf`, on the build cluster; the test events show that all six ran. `go_vet_linux` and `gazelle_test` pass in run `20270102T131350Z-ba237d5c2e72-1a72`. The whole `store_test` (30 parts) and `go_vet_darwin` pass in run `20270102T131505Z-ba237d5c2e72-cdd8`.

`python3 -m unittest -k selects_the_tests_that_read_them ci_selector_dropped_tests_test` in `.github/scripts`: passed at `773ba731a8`; not run again at this head. It has a new case: a file in the directory selects the store's own tests, and not those that read the migrations themselves.

The readers of the list, from `git grep lock_form_migrations` over the whole tree: these two tests, the selector's test, the store's guide and the list itself.

Checks: `dispatch results --issue INFRA-10507`, head ba237d5c2e72e10e3f353b50848ccc90e4244fc2. This pull request carries no check of its own.

