- **Outcome:** A migration can now drop a table that points to a busy one, such as `projects` or `artifacts`. Until now the lock rule refused each form of such a migration.
- **Why:** The drop of a table takes ACCESS EXCLUSIVE on each table that its foreign keys name. The rule let no migration stop the reads of a busy table beside another table, so such a table could not be dropped at all. The drops of INFRA-10507 (#20221), INFRA-10506, INFRA-10513 and INFRA-10022 (#21087) all need this form, and it comes alone so that none of them waits for another.
- **Change:** tests, the comments at the head of `busy_tables.txt` and `lock_form_migrations.txt`, and the store's guide. Nothing that Dispatch runs changes.
  - The rule has one more form. The migration waits at most 500 ms for the one busy table, while it holds no other. Then it takes the tables that it drops with `nowait`, in one statement or several. Each of them points to the busy one.
  - The rule refuses each other order, a longer wait, a command before or between the locks, a table that stays, and a table that does not point to the busy one.
  - A table that a migration drops no longer counts as a busy one or as one that long reads hold, whatever its name. So several `merge_bot_*` tables can go in one file.
  - The rule now refuses a migration that gives a lock back through a savepoint, since nothing checked such a lock fully. And it tells a dropped table from a renamed one.
  - The rule still refuses a migration in a lock form that leaves a table as it was, such as an `add column if not exists` of a column that is there. Only a table to which a dropped one points may stay as it was, because the drop changes nothing else in it.
  - `packages/envoy/internal/dispatch/store/README.md` shows the three statements to write.
- **Proven by:** `TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce` has 18 new cases, 4 that the rule accepts and 14 that it refuses. Each runs on a real PostgreSQL, beside another connection that holds the table. `TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation` passes each migration of `main` under the changed rule. Both ran at this head; see Verification.
- **Not proven:** No migration of `main` uses the new form yet, so only the test's own small tables show it here. #20221 holds the first two that do, `20270101142003` and `20270101142004`.

## Verification

`"$LEGION_REMOTE_TEST" --ref d892a7f6fa752a209b05e88d6a77ab863b3c622c --bazel //packages/envoy/internal/dispatch/store:store_test_shard_1 --test-arg '-test.run=^(…)$'`, with the three tests of the changed files: pass. Run `20270102T053102Z-d892a7f6fa75-8814`, on the build cluster. CI allows 60 s for one test. At the first commit of this change, the first of them took 82.0 s in the same kind of run, and 107.7 s in CI.

| Test | Time in this run |
|---|---|
| `TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation` | 12.3 s |
| `TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce` | 2.5 s |
| `TestHeldRelationLockRuleAllowsOnlyOneExistingRelation` | 0.1 s |

This change merges without a conflict onto `main` `370d17eebc`.

Checks: `dispatch results --issue INFRA-10507`, head d892a7f6fa752a209b05e88d6a77ab863b3c622c. This pull request carries no check of its own.
