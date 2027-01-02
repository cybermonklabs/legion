**Outcome:** Dispatch's database no longer holds seven tables and one index that no supported build uses, and nobody has to keep them working any more.

**Why:** Earlier releases stopped using these tables, but a server could still be rolled back to a build that needs them, so they stayed. No build from `legion-envoy-v79.0.0` on needs any of them, and `main`'s rollback floor is v102.0.0. Production has run v82.0.0 (`b19cafb0ef`) or later since 09:10Z on 2027-01-01 (INFRA-10507).

**Change:**
- This change raises no rollback floor: `main`'s v102.0.0 stands in every script, test and document, and it is newer than each release that still uses one of these tables.
- Three migrations drop `repo_projects`, `project_role_holder_marks`, `ci_loss_interior_scan` and the four `merge_bot_runner_*` tables. The server drops the index `events_repo_project` in the background once it serves, because an older build that still runs would build it again after a migration dropped it.
- `repo_projects` and `project_role_holder_marks` point to `projects`, so their drop needs its lock too. At each try the migration waits at most 500 ms for `projects` alone, and then takes the table that goes with `nowait`. So a read or save of a project waits behind each of the two files for half a second at most, and the runner tries again. `store/README.md` now gives this form for every migration that drops tables beside a busy one, and the lock-form test refuses a second table that stays, a dropped table that does not point to the busy one, a longer wait, and a wait for the dropped table.
- `20270101142001` ends the key fill of `project_role_holder_marks`. Its row in `key_fills` stays, because a server of an earlier release adds a missing row again at each start. The row gets both `started_at` and `done_at`: with `done_at` alone, the first try of an earlier release's fill after a rollback misses the table, and the fill stays stopped if that server ends in the one-second pause before its next try. Both times are the same, so the query in `server/backfills.md` that asks whether a fill has begun passes over this row.
- `doc_conditional_edit_queue`, which an earlier head dropped too, stays for a later change. Its drop needs `artifacts_row_security_propagate()` written again, and #20481 writes that function as well. The finished work is on `scratch/infra-10507-drop-edit-queue` (`3322fc7a3b`).

**Merge order:** #22176, which holds the rule for the locks of such a drop, is on `main` as `ee2d660d28`. This change holds the same text of it, so the two do not conflict. #22573 changes other lines and can land before or after this one.

- **Key fills:** the migrations may run while the key fill runs, because `20270101142001` ends the table's step before `20270101142003` drops the table. The one exception is a fill inside the step of `project_role_holder_marks`: it can miss the table once and passes over the step a second later. If its server ends within that second, the fill stays paused with a stop, and no row is lost; `key-fill clear-stop` and `paused = false` let it go on. So right before the merge, the row of that table in production's `key_fills` may not have a `started_at` without a `done_at`. `store/README.md` now gives this rule for every such drop.

**Proven by:** released servers, each on a database of its own, before, during and after the migrations. Most runs are of earlier heads, which dropped these seven tables and `doc_conditional_edit_queue` as well. The three files that drop the seven are the same bytes here. The test passes beside v98.0.0 and v79.0.0, the oldest release that needs none of the tables (`373a3ba16a` on `scratch/infra-10507-floor-drops-proof-merged`, run `20270101T183417Z-373a3ba16a50-5b01`), and beside v94.0.0 and v79.0.0 (`7d794e3673`). Beside v91.0.0, the rollback floor of that day, each step passes too, at a commit that drops the same seven tables as this head (`c26051a2ee`, run `20270102T022208Z-c26051a2eecd-6c7a`). That run is marked failed for six log lines on the column `embeddings.dead`, which `main` removes.

- **Beside v102.0.0, the rollback floor, and v103.0.1** (`cb0e4883ee` on `scratch/INFRA-10507-proof-next`, run `20270102T055356Z-cb0e4883ee7c-538e`): while the migrations ran, the two servers took 75 and 14 edits, the longest 0.10 s, and answered 391 and 87 reads of the projects. None failed. Each build read what the other wrote, and the next start of the new build dropped the index at once. The run is marked failed for one log line of each older server after the return: it cannot build `ci_merged_head_runs_pull_request`, the index of a table that INFRA-10506 dropped, and that change's fragment says so. No log names one of the seven tables.
- While the migrations ran, each old server took edits and answered reads of the projects, and none failed.
- Beside the new build, and again alone after it stopped, each old server wrote and read a project's repository, role holders, an edit, and a project document that is renamed and moved. No log named a missing table, column or function.
- After the index `events_repo_project` was built again, as an older server can, the next start of the new build dropped it. In one run that took 65 ms. In another it took one minute: another session held the lock of an index at the first try, and the server tries again after a minute.
- **The key fill of a released server, on a database that these migrations changed:** v102.5.0 ends its fill, with the step of `project_role_holder_marks` and the later ones open, and with every step open. v91.0.0 ends it with that step and the later ones open (`c26051a2ee` on `scratch/infra-10507-proof-seven-2`, run `20270102T020526Z-c26051a2eecd-137f`; the SQL of the migrations is the same here).
- **The control:** the test finds a dropped table that a server still uses. v71.0.0 uses `doc_conditional_edit_queue`, which those heads dropped: its edit gets HTTP 500, and its log says that the table does not exist. Runs `20270101T180301Z-7d794e367365-175b` and `20270101T190113Z-373a3ba16a50-0863`.
- **How long a request waits:** while the migrations ran beside v79.0.0, the longest edit took 0.14 s in one run and 0.27 s in the other, and the longest read of the projects 55 ms. No request failed. Under load, with three such waits where this head has two, the three took 1.33 to 1.46 s together, and the longest issue creation 1.65 s against 0.99 s with no migration (`7272334550`).

**Not proven:**
- **The released servers at exactly this head:** the newest run is of the merge just before it, and the others are of earlier commits. The SQL of the four migrations is the same in all.
- **The key fill of v102.0.0 itself:** it did not run on a database that these migrations changed. v102.5.0's did.
- **On production's data:** the migrations ran on test databases only. Production's row counts are under "Stored values".
- **The `search_term_*` tables** are not part of this change. They go after #20148, as the plan says.

## Contract change census

The contract is the schema that a running build finds.

| Table | The release that stopped its use | What still named it on `main` |
|---|---|---|
| `project_role_holder_marks` | v42.3.0 (#12167) | `key_fills` |
| `repo_projects`, `events_repo_project` | v44.0.0 | the registry of row security |
| `merge_bot_runner_*` (four) | v73.0.0 (#18674) | the registry of row security |
| `ci_loss_interior_scan` | v79.0.0 (#19099) | the registry of row security |

- **Searched:** each name in all files of `main`; in `pg_proc.prosrc` and the triggers of the production database; in theorem-labs/agent-infra, whose export names none of them; and in the files that each open pull request changes.
- **Names that stay:** merged migrations and the tests of those migrations; `project_role_holder_marks` in `droppedTables` (`row_security_migrations.go`), because the tests render the merged migrations and compare them word for word; `testdata/standing_tables.txt`, which never changes; `events_repo_project` in `retired_indexes.go`, because the newest baseline makes that index and no migration drops it, so the entry is what removes it; and the stored event type `settings.repo_project.updated`.
- **Open pull requests that meet this one:** #21530 (INFRA-9582) leaves `project_role_holder_marks` to this change and lands after it.
- **Stored values:** no value moves, so no migration logs a count. Production held 43 rows of `repo_projects`, which the owner chose to delete, and 5 of `project_role_holder_marks`, each the time at which a finished job looked at a project. The other tables held none.
- **Rollout:** a normal rolling deploy. This change needs v79.0.0 or later on every serving process. `main` already asks for more: since #20660, every serving process must hold #19560, which v82.0.0 is the first release to hold, and the documents keep that note.

## Verification

`store_test` ran in whole at `7a04a832ad`, the merge just before this head. This head adds the `main` of 05:47Z, the guide's new rule on the key fill, and the lock test's files as #22176 has them. So the lock tests ran again here. The other runs are at earlier commits of this change, with the same bytes in `20270101142003`, `142004` and `142006`.

| What | Commit | Result |
|---|---|---|
| The lock tests and `TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks` | `7a4decab95`, this head | pass. Run `20270102T061043Z-7a4decab953c-8d0b` |
| `store_test` (30 parts), `store_generated_sql_test`, `store_table_classes_test`, `store_one_source_test`, `storetest_test`, `squawk_migrations`, `dispatch_previous_schema_test` | `7a04a832ad` | 35 of 36 pass. Part 27 of `store_test` fails on time alone: `TestTheFillRepairsTheDirectPostsFromBefore`, a test of `main`, took 61.1 s against the limit of 60 s, beside the 35 others. Run `20270102T054633Z-7a04a832adc6-1e13` |
| `store_generated_sql_test`, `store_table_classes_test`, `store_one_source_test`, `storetest_test`, `edited_migrations` | `be9432cdf4` | pass |
| `go_vet_linux`, `gazelle_test` | `be9432cdf4` | fail, for a fault that `main` had at that moment: the build file of the route tests lacked a package. #21232 repairs it, and this head holds that. |
| `store_calibration_test`, `squawk_migrations`, `changelog_fragments_test`, `gazelle_test`, `dispatch_previous_schema_test`, `readiness_test`, `dispatch-seed_test` (15 parts), `dispatch-seed_embedding_state_test` | `ac47a813a9` | pass |
| `dispatch_twobuild_previous_test`, 23 parts, beside v94.0.0 | `87b0c266ef` | 22 pass. One failed on time alone: `TestTwoReleasesEditAPictureAfterEachOther`, 63 s against 60 s. |
| `dispatch_test` (24 parts), `dispatch_multiprocess_test` (16 parts), and the tests of the API, `asof` and the deliveries that this change edits: 73 targets | `87b0c266ef` | 67 pass. The other 6 pass when they run again with less beside them: part 14 of `dispatch_test` and `asof_test` at `be9432cdf4`, and `dispatch_multiprocess_test`, `rest_test_shard_1`, `delivery_test_shard_11` and `asof_test` at `c0170a1688`. |

- **The red `ci` at `87b0c266ef`:** `go_vet_linux` builds the store's tests without the tag `testhooks`, and a file without the tag called a method that only a tagged file has. The value now goes through a field.
- **The merges of `main` after that:** `main` raised the floor to v102.0.0, so the floor values and the sentence on older builds of this change gave way to `main`'s. `events_repo_project` stands in `retired_indexes.go` after the three narrow indexes, and the tests keep `main`'s lists with that one name added. `main` split `row_security_classes.go` in three (#22102): `repositoryOf` leaves `row_security_edges.go`, and the field `OfRepository` stands in `row_security_table.go`. Each entry of the list equals `main`'s or this change's. No migration of this change writes a stored function, and no newer file on `main` names a dropped table.
- **The red `ci` at `18dbae7ab2`:** 795 of 797 tests passed, `go_vet_linux` among them. `e2e_layout_shard_21` compares two reads of a page from the same build, and the page moved between them. `dispatch_memory_stored_tables_links_test` ran out of time while it waited for a server to end, with no memory bound exceeded.
- **A test that this change made fail:** v82.0.0 builds `events_repo_project` at its start where the index is missing. `TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold` held a transaction with a snapshot, that build waited for it, and the test's own `drop function` waited for the build. The transaction now keeps no snapshot. Before the change the test failed in every repeat (`7c679a23f4`, `632a21629b`), and after it all repeats pass (`2c092fabf5`). #20173 has moved the helper, and the change with it, to `outbox_stored_comments_test.go`.
- **The lock form:** the lock-form test and its guide are those of #22176, where their cases and times are. The test of all migrations takes 21.8 s at this head, and the limit is 60 s. With one reader holding `projects`, `TestTheDropOfRepoProjectsKeepsNoReadOfProjectsWaitingForASecond` refuses a read that waits a second.

Checks: `dispatch results --issue INFRA-10507`, pull request head `7a4decab953c7eddfcdb550dee627be55183a6ce`.
