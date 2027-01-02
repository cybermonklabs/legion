**Outcome:** Dispatch keeps the runs of its `merge-window` check, and its attempts to post them, in the two tables that hold those of every other check, and no open pull request gets a second run because of the move.

**Why:** INFRA-10507. Two pairs of tables hold the same kind of value: `merge_window_verdicts` and `merge_window_post_attempts` for one check, `check_run_verdicts` and `check_run_post_attempts` for the others. Each statement stood twice, and the budget of writes to GitHub added up both. This is the first of two releases: it moves the values and deletes no table, and a later one deletes the old pair.

**Change:**

- **Values:** the update copies each row into the newer pair, under the check name `merge-window`, and compares the two pairs in both directions. A row that differs stops the update. An attempt keeps its number, because GitHub holds it in the run's `external_id`.
- **Older releases:** until a later release deletes the old pair, triggers copy each write into the other pair. So an older build beside the new one, or after a return to it, finds each run.
- **Budget:** one write to GitHub counts once in each build. Both builds together stop at 60 writes in a minute and 480 in an hour, as one build does.
- **A run with no App:** an older build stores no App id. A row without one counts as a run of the App that the server signs as, and the next post stores the id. Where the configuration has the App's client id alone, the window reads the id from GitHub once. A write without an id keeps the one that the run already has. Until GitHub has named the App, a new run is stored without one, and the first write after that stores it.
- **Old rows:** the merge window prunes only the rows of its own check.
- **A stopped process:** until a later release deletes the old pair, one lock orders the writes of attempts for every installation. PostgreSQL ends a transaction that took this lock and then sends nothing for a second, in the older build too. A later pass does the ended write again.
- **GitHub's answer:** the transaction that stores a run or a refusal takes no such lock, in both builds. So a process that stalls there for 1 to 15 seconds still stores the answer, and the same verdict is not posted again.

**Proven by:** a test that runs a real older build (compiled from its own commit) and this build against one PostgreSQL database and a stand-in for GitHub. The older build posts runs, one of them with its answer lost. The migrations run while it serves. Then both builds take turns, and the older build starts again.

|Older build|Writes to GitHub, over 17 steps|30 s of both builds at 3 heads|A full minute's budget|
|---|---|---|---|
|`legion-envoy-v81.0.0`|the same as before this change|1 run per head|60 writes of 60|
|`legion-envoy-v65.6.0` (`14607803`), the rollback floor at that time|no second run; the comparison fails on rewritten text (below)|1 run per head|60 writes of 60|

The rollback floor is newer now. These runs are from an earlier head and do not include it. In each case the two pairs of tables held equal rows at the end. The migrations took 54 to 125 ms. The test fails when the old rows are not copied (3 extra runs), when the attempts get new numbers (1 extra run), without the triggers (83 writes in the minute), and when a copied attempt counts twice.

With `v65.6.0`, the floor build of that time, the step-by-step comparison fails, on the text of a run and never on the number of runs. The floor build rewrites the text of a run that a newer release posted, because `main` has since added a line to each summary. It does so beside `v81.0.0` on the old tables too. The test compared it with two records from before this change:

- **The floor beside `v81.0.0`:** step 14 differs. Both builds run there at the same moment, and it depends on which one posts first whether the floor rewrites the text. In the record from before this change it did, and in the run with this change it did not.
- **The floor beside itself:** step 11 differs. No newer text exists in that record, so nothing in it is rewritten.

**Not proven:** no run with two builds had this head when this text was written. The tester's runs beside `legion-envoy-v91.0.0` and `legion-envoy-v102.7.1` passed at `c6726dfa`. The lock of the journal has changed since then, so they do not stand for this head. The result goes to `c-values-kept`. At `3c0e46c0`, which has the code of #15158, the tester's run beside `v90.0.0` posted no run twice and had no deadlock. It ended as failed because of a comparison in the test itself, which counts rewritten texts. The limit of 480 writes in an hour was not tried with two builds at once: `TestTheHourCountsBothPublicationJournals` covers it for this build alone, with rows that an older build wrote. Nothing here ran against the real GitHub or on production data; production held 22,569 verdicts and 396 attempts at 04:59Z on 2027-01-01, and a copy of 25,000 and 500 took under 2 s.

The first commit changes no behaviour. It names what the merge window's journal does (`createsTakeHalf`, `everyWriteHolds`, `createsUnconfirm`, `wakes`) apart from the tables that it writes. The second commit moves the tables. The third removes a dependency that nothing uses any more from `mergewindow/BUILD.bazel`. The fourth cuts a migration's wait for its lock from three seconds to one. The fifth, the tester's, adds tests only.

Then `main` is merged in, with #15158, which rewrote the same statements of the merge window. The merge keeps that change whole and puts its new `cancelUnsent` on the tables of this one. The commit after it repairs a fault that git does not show: the merge bot takes back a reservation that it did not use, and it looked for it in the old table, where it no longer is. The reservation then stayed in the budget. The next commit tightens three tests, as the tester asked. Then `main` is merged twice more: for #21025, which wrote the same function as this change and still named the old table, and for a change of the line in `evaluator.go` that starts a publication, where both sides stay.

The fix after them changes no SQL text. The journal now says only whether it wakes, and the statement names `MergeWindowChannel` itself, because `pgchannels_test` reads each channel from the source. The merge of `main` after it changes one test of this change: #21254 removed the variable through which it read a migration file, so it now fires the trigger itself. The next merge keeps both sides where #20086 adds two locks beside `check-run-journal`, and that lock keeps its place in the order. Three more merges of `main` follow. After the first, one commit gives the journal's lock its limit of one second. After the second, one commit corrects the header of the migration. The third takes this change into the five files that #22338 made of `evaluator.go`. The fourth puts the declaration of `check-run-journal` into the files that #21534 made for it. The last commit repairs the two findings of the review at `ed48b3d2`: the lock of the journal, and the App's id.

## How two builds write at one time

- **One lock before a write of an attempt.** A direct write of an attempt, in either table, takes the advisory lock `check-run-journal` in a statement trigger, before it locks a row. The older build writes the old pair first and the new build writes the new pair first, so without the lock they could wait for each other. The lock comes after the lock of an installation's budget, never before it. `TestAReservationTakesTheBudgetsLockBeforeTheJournals` holds that order.
- **No lock for the answer.** A write of a verdict takes none, and neither does an update that changes only an attempt's `unresolved`. The transaction that stores GitHub's answer consists of these two. It can do without: each build writes the window's verdicts only on the session that holds the lease `merge-window`, and until it commits, its attempt is unresolved for everyone else, while the cleanup deletes only resolved ones. The tester read this in the source of `v102.0.0` and `v102.3.0`.
- **A recovery that is ended posts nothing twice.** It begins with the attempt, so it keeps the lock and the limit. The limit ends the session that holds the lease, so each later write of that pass fails. The next pass finds the same state and recovers.
- **Nothing comes after that lock.** This is a reading of the code, not a run: I read each product statement that writes the four tables, in this change and in `main` at `f4b2cfd6`. No transaction takes another advisory lock after `check-run-journal`, and the triggers write only the four tables. So no cycle of advisory locks goes through it. The recording that the order tests use cannot show this, because it does not see a lock that a trigger takes. I did not read older releases.
- **One sequence.** Both attempts tables take new ids from one sequence, which starts above the last id of either.
- **A copy is not counted twice.** A copied attempt has `mirrored:` before its installation, so the older build's sum over both tables does not see it. The new build reads one table, under both names.
- **What ends this.** Once the rollback floor names this release, a later one compares the two pairs again and deletes the old pair, the copies, the name `mirrored:` and the lock in one step. No build from this release on names the old pair.

**The rule for the lock, measured** on PostgreSQL 18.7, with the SQL of both builds, ten connections, 25 seconds each, and the window's writes under a lease. The two pairs held the same rows after each run:

|Rule|Transactions|Deadlocks|
|---|---|---|
|The change: a lock for each write of an attempt, except one of `unresolved` alone|7,740|0|
|No lock for a session that holds the lease|2,340|9|
|No lock|3,666|23|

An earlier load test wrote with the statements of both builds at once, without a lease, and then summed each journal. Its first row is the change as it was until `ed48b3d2`, when writes of verdicts took the lock too. Each other row removes one of its rules.

|Form|Result|
|---|---|
|As built, 30 s|6,751 transactions, 0 deadlocks, 0 lost writes, 0 of 3,869 sums wrong, slowest 322 ms|
|No lock before the first write, 6 s|5 deadlocks, slowest 7.9 s|
|A write before the budget's lock, 6 s|22 deadlocks|
|The copy keeps the plain installation, 6 s|381 of 759 sums wrong|
|Each table numbers its own rows|refused at once: duplicate key|
|The copies ignore a delete, 6 s|the tables differ by 162 rows, 287 of 693 sums wrong|

## Contract change census

- **Writers of the four tables:** `internal/dispatch/mergewindow` alone (`check_write_budget.go`, `evaluator.go`, `conflict_answers.go`, `post_verdicts.go`, `evaluator_state.go`, `publisher.go`, `check_publisher.go`). The merge bot reserves its writes through `mergewindow.ReserveCheckWrite`, and its reservations now carry the check name `merge-bot`. It deletes one that it did not use in `mergebot/mergebotgithub/land_writes.go`.
- **Readers:** the same files, and `internal/dispatch/delivery/window_queue.go` (`carryAgainstHeld`), which now reads the rows with the check name `merge-window`. Search: `git grep -n -E "merge_window_(verdicts|post_attempts)|check_run_(verdicts|post_attempts)"` over the whole repository. Outside `packages/envoy/internal/dispatch` only `packages/dispatch/e2e/reset.ts` names them, and it empties all four.
- **Other repositories:** `theorem-labs/agent-infra` at `be246363` names none of the four tables. The same search found `dispatchReadWithheld`, a name that is there.
- **Open pull requests:** 735 were open at 14:20Z on 2027-01-01. I read the changed lines of 323 of them: each one that touches a directory where these tables can be named, and each one that changes more than 100 files. In product code, 26 repeat the lines that #15158 brought to `main`, the delete in `mergebot/mergebotgithub/land_writes.go` among them (#19423, #19887, #19911, #19984, #20534 and 21 more). Those lines now name the new tables, so a merge of `main` into such a branch takes them or shows a conflict. #6820 rewrites statements of the merge window on the old tables, and GitHub shows it in conflict with `main` already. The others name the tables in lists that keep them, in tests, in load-test files, or in migrations that the newest baseline covers.
- **#20938, which deletes the old migration files:** it is on `main`, and its first part came before it as #21254. That first part broke one test of this change without a conflict in git, and `4cd3f9b9` repairs that.
- **In the database:** no function, trigger, view, policy or foreign key named the four tables at schema `20270101011039` (`pg_proc.prosrc`, `pg_trigger`, `pg_views`, `pg_policies`, `pg_constraint`). The same query for `check_results` found 9 functions.
- **`CheckPublisher`:** its fields, `Publish` and `CheckRunTables` stay. `WindowTables` is removed, because nothing outside the package used it.
- **Rollout:** any order. The migrations run first, and an older process beside a new one reads and writes the old pair. A return to an older release needs no step.

## Verification

- **At `4cd3f9b9`, two merges of `main` before `7d849227`:** `ci` passed with 258 targets, among them `pgchannels_test`, `//:gazelle_test`, `go_vet_linux`, `go_vet_darwin` and every part of `delivery_test`. `ci` does not run the larger suites on a pull request, so these ran on the cluster, and every part passed: `mergewindow_test` (4), `mergewindow_check_states_test`, `mergebotgithub_test`, `store_test` (30) and `advisorystore_test` (8).
- **At `3c0e46c0`, the merge of `main` after it:** `ci` passed with 258 targets, every part of `advisorystore_test` among them. That merge changes three lists of locks by hand, and `advisorystore_test` checks the keys and the published list. Three of its tests compare the order with a recording of real lock takes. They skip without one, and no CI job makes one. The order of this change's lock after the post budget's has its own test, `TestAReservationTakesTheBudgetsLockBeforeTheJournals`, which passed at `4cd3f9b9`.
- **At `7d849227`, before the merge of `main` at `47963a60`:** `ci` passed. It repairs `398e3b78`, the merge of `main` at `2b6ad40a`, where `ci` failed: #21396 had put the file with two test helpers behind the build tag `testhooks`, and `check_run_journal_mirror_migration_test.go`, which uses them, now has that tag too.
- **At this head, `4c1ec4f8`:** @@RESULT@@
  - `TestTheAnswerToAPostWaitsForNoLockAndOutlastsAStall` stores a run and a refusal with each build's SQL. It stalls for 1.3 seconds between the two statements, while another transaction holds the lock.
  - `TestAStallWhileTheWindowStoresAnAnswerPostsNothingTwice` stalls the window itself: in a confirmation while an earlier success is held, in a refusal and in a recovery.
  - **Control:** @@CONTROL@@
  - `TestTheWindowKeepsTheRunThatTheReleaseBeforePosted` and `TestARunKeepsItsAppWhereTheWriterCannotNameOne` cover the App's id where the configuration has the client id alone: after a copied row, after a recovery, and where GitHub does not answer.
  - The merge of `main` at `7d673cb7` leaves the 1,434 lines that this change adds and removes as they were at `ed48b3d2`. The lock's declaration stands in `families.go` and `statements.go` now, where #21534 moved the others.
- **At `ed48b3d2`, the merge of `main` at `f4b71830`:** `ci` failed, because `main` then had two migrations with the number `20270102020000`. #22486 repaired that. The larger suites did not run at that commit.
  - #22338 split `mergewindow/evaluator.go` into five files. Git showed a conflict in that file alone. Nine statements of this change stood in the new files, on the old tables again. They are on the new tables now.
  - The lines that this change adds and removes in the five files are the lines that it added and removed in `evaluator.go` at `c6726dfa`, where the tests below ran. The only others are two imports that `post_plan.go` no longer needs. I compared both lists with `diff`.
  - Each of the 1,693 declarations of `mergewindow` and the 291 of `mergebotgithub` is the one that the merge has to give: this change's where only this change touched it, and that of `main` elsewhere. No declaration was changed on both sides.
  - Outside migrations and tests, only lists of tables, the names of two trigger functions and the description of the lock name the old pair. Search: `git grep -nE 'merge_window_(verdicts|post_attempts)' <head> -- packages/envoy/internal packages/envoy/cmd ':!*/migrations/*' ':!*_test.go'`.
- **At `c6726dfa`, the commit before `ed48b3d2`:** `ci` passed. These targets passed on the cluster, all 76 of them (run `20270102T034647Z-c6726dfa0ea3-befb`): `mergewindow_test`, `mergewindow_check_states_test`, `mergebotgithub_test`, `store_test`, `advisorystore_test` and `//packages/envoy:go_vet_linux`, each with every part.
  - It merges `main` at `5b98d729`. One file was resolved by hand: in `mergewindow/evaluator_state.go`, the window takes the title that GitHub shows in the two new cases of #22093 as well, and still for its own check alone.
  - #22093 also brought `mergewindow/fact_wait_test.go`, which named the old pair in four statements. Git shows no conflict there. They name the new pair now.
  - That commit changes only the header of `20270101063133_check_run_journal_mirror.up.sql`.
- **At `1414d7de`, which adds the limit of one second on the journal's lock:** 66 of 67 tests of the four larger suites passed (run `20270102T025122Z-1414d7debc14-50db`). `TestAMigrationCancelsTheGraphInItsWayAndNoOther` failed. It expected two index builds that run at once to finish in a fixed order, and it does not use these tables. #22035 corrected it on `main`, and the next merge brought that in.
  - `TestAStoppedProcessHoldsUpAnotherInstallationForUnderThreeSeconds` is new and passed. It stops a process with two connections at the lock, for each build's writes, and gives the write of another installation three seconds.
  - On PostgreSQL 18.7, with the SQL of each build's write, that other write went through after 1.0 s behind one stopped connection, and after 2.0 to 2.1 s behind two. Without the limit it had not gone through after 14 s. The stopped writes were not stored.
- **At `d19378dc`, the merge of `main` before that:** `ci` passed with 311 tests, every part of `delivery_test` and `advisorystore_test` among them. The four larger suites passed on the cluster too: `mergewindow_test`, `mergewindow_check_states_test` and `mergebotgithub_test` with 6 of 6 (run `20270102T014958Z-d19378dc82b0-30f6`), and `store_test` with 61 of 61 (run `20270102T021518Z-d19378dc82b0-2fb7`). The merge brings in `main` at `47963a60`, which holds `legion-envoy-v102.5.0`. Three files were resolved by hand, and each keeps both sides:
  - `mergewindow/evaluator_state.go`: the read of the pass state takes the new column `not_read_since` and looks for unresolved attempts in `check_run_post_attempts`.
  - `mergewindow/evaluator.go`: a publication carries the App's id and the new mark `unanswered`.
  - `store/advisorystore/rows.go`: the deferred index lock is gone, as on `main`, and `check-run-journal` stays.

  `TestARefusedCheckWriteLeavesUnansweredConflictQuestionsToThePassRetry`, which is new on `main`, now spends the hour's writes in `check_run_post_attempts`. `main` changed none of the transactions that write the four tables.
- **Every part of the package suites, at `084f2bec`** (`legion-remote-test --bazel`, one label for each part, 120 in all): `mergewindow_test` (4 parts), `delivery_test` (32), `store_test` (30), `advisorystore_test` (8), `mergebotgithub_test`, the 20 parts of the down-file walk and the smaller targets of these packages pass. `//packages/envoy:go_vet_linux`, which builds the tests without the tag `testhooks` too, passes.
- **One part of that took two runs:** the down-file walk ran out of its time in 6 of its 20 parts on a slower machine, and all 20 passed in a second run at the same commit, in 15 to 35 seconds. Three of the six walk only migrations that are older than the two of this change.
- **The merge bot's unused reservation:** `TestLandCheckGuardCanRefuseAfterReservationWithoutSpendingIt` fills the hour up to its last write, refuses one write before it is sent, and then sends one. With the old delete it fails with "merge bot check-write budget exhausted". With the new one it passes. It asks the budget and names no table.
- **The merge itself:** `legion-carry`, run in the two steps that it asked for, gives the same tree as the first merge commit, `f8910b2c`. For the second merge it leaves one conflict, `mergewindow/publisher.go`, and with that file resolved it gives the same tree as `345fb356`.
- **The migrations' place:** none of the migrations that `main` (`f4b71830`) has after its newest baseline names one of these tables or a function of this change, and the two migrations use only functions of their own.
- **The older build beside this one:** the test above, at `2008b8e2` merged with `main` at `6397317c`, before #15158. After that run, the numbers in the migrations' names changed, `main` was merged in, one unused line left a BUILD file, and the first migration's lock wait went from 3 s to 1 s.
- **The whole server of each older build on the new schema:** `//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test`, limited to `TestThePreviousReleaseServesTheSchemaOfThisTree`, passes with `legion-envoy-v81.0.0` and with `legion-envoy-v65.6.0`, at `c4288bca`. That was before #15158. The head differs from it by that BUILD line, that lock wait, the limit of the journal's lock, the later commits and the merges of `main`.
- **Values:** a separate script compared each row before and after the migrations, in six runs of up to 25,000 verdicts and 500 attempts: none missing, none extra, none different.
- **Package tests**, with the change merged into `main`: `mergewindow`, `mergebot/mergebotgithub`, `delivery` and `store/advisorystore`, and the tests of `store` that read migrations, triggers and generated lists. `TestTheCIIntakeWritesALineForEachAnswerToItsDurable` needs DuckDB, which only Bazel gives it; it passed in this pull request's CI.
- **At `a09a0c9a`, before this merge,** `mergewindow_test`, `mergebotgithub_test` and `store_test` passed under Bazel. An earlier version of this text said "in full". That was wrong: each name runs only the first part of its suite, 1 of 4 for `mergewindow_test` and 1 of 30 for `store_test`. The run above names every part.
- **A write's wait behind a migration:** `20270101063132` waits at most one second for `check_run_verdicts`, and the runner tries again after a wait that times out. In a scratch database, behind a long read and the waiting migration, a write took 0.91 s (2.93 s with the limit of three seconds). `20270101063133` takes its four tables with `nowait`. With production's row counts (22,569 and 396) and a writer on each of the four tables, the longest wait of a write was 270 to 309 ms in each of five runs (the tester's measurement, with the one-second limit in place).
- **The store tests with that lock wait,** at `d2fc921a`: `go vet` is clean, and `store/advisorystore`, `mergebot/mergebotgithub` and the tests of `store` that read migrations, locks, triggers and generated lists pass.
- **First commit alone:** the whole `mergewindow` suite passes on it.
- **Lint, before the merges of `main`:** the pinned Squawk 2.75.0 finds nothing in the two migrations, `go generate` changes nothing, and `go vet` and `gofmt` are clean.

Checks: `dispatch results --issue INFRA-10507`, head `4c1ec4f8028b55e7bec0210ad3302390b2928fe6`
