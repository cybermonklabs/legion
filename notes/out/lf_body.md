- **Outcome:** Two pull requests that each add a Dispatch migration no longer conflict in the list of the migrations that lock a standing table. And the lock test now refuses a migration that replaces a busy table with a relation of the same name.
- **Why:** Each such migration added its line at the end of `store/testdata/lock_form_migrations.txt`. So every open branch conflicted there whenever another one landed, and each conflict cost a merge and a new `ci` run. The file changed 20 times between 1 January 12:00Z and 2 January 03:40Z (INFRA-10507).
- **Change:** tests and the store's guide. Nothing that Dispatch runs changes.
  - A new migration gets an empty file of its name in `store/testdata/lock_form_migrations.d/`. The repository lists routes in the same way, in `internal/dispatch/api/testdata/internal-routes/`.
  - The old list stays as it is and is still read, so an open branch that added its line there goes on working.
  - Both tests that read the list read both places now: the lock test, and the test that gives `dispatch_reader` the right to read each new column.
  - Both tests fail on a migration that stands in both places, and on a line or a file that names no migration.
  - The lock test counts a table as dropped only when no relation has its name any more. Before, a migration could drop a busy table, create a view of that name and take another table too, and the test accepted it. The review of #22176 found this.
  - The guide now says that a migration takes several tables in one statement and one mode, and that it gives no lock back.
- **Proven by:** `TestALockFormMigrationIsListedInOnePlace` gives the reader a list and a directory of its own: two cases that are right, and one for each of the three faults. `TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce` has four more cases, all refused: the replaced table, a stronger lock given back, a drop of the busy table itself beside others, and a partitioned table without its partitions. See Verification for the runs.
- **Not proven:** No migration uses the directory yet. So on the real files, both tests read the old list alone.

## Verification

`"$LEGION_REMOTE_TEST" --ref @@HEAD@@ --bazel //packages/envoy/internal/dispatch/store:store_test_shard_1 --test-arg '-test.run=^(…)$'`, with `TestALockFormMigrationIsListedInOnePlace`, `TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation`, `TestAKeyColumnComesWithTheReadRolesRight`, `TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce` and `TestHeldRelationLockRuleAllowsOnlyOneExistingRelation`: pass. Run `@@RUN@@`, on the build cluster.

`python3 -m unittest -k selects_the_tests_that_read_them ci_selector_dropped_tests_test` in `.github/scripts`: pass. It has a new case: a file in the directory selects the store's own tests, and not those that read the migrations themselves.

The readers of the list, from `git grep lock_form_migrations` over the whole tree: these two tests, the selector's test, the store's guide and the list itself.

Chain: this stands on #22176, which changes the same lines of the guide and of the test, and lands first. Until then the first @@N@@ commits here are those of #22176.

Checks: `dispatch results --issue INFRA-10507`, head @@HEAD@@. This pull request carries no check of its own.
