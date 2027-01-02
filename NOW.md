# Where things stand at 11:15Z on 2027-01-02

Read this first. `README.md` has the commits and the tools. #20252 is no longer mine.

## 1. #20257 has no lock any more: both builds take an attempt's rows in the older build's order

- **Decision:** dispatch://INFRA-10507/comment/28f121d7-663c-4552-b553-a32f1543cec5 (architect). The three texts of `check_run_journal_lock()` are history (`notes/lock.sql`, `lock.v2.sql`, `lock.v3.sql`). tester-4, reviewer-4 and I each looked in the source for a pair of writes that breaks the order, and found none.
- **The commit:** `c4de7292ce3666eeb23ded743794513fe44aea5d` on `scratch/INFRA-10507-turn`, parent `0eaea3ca` (App id), parent `2100a4b8` (second text of the lock), parent `4c1ec4f8` (the pull request's head). Made by `tools/in_turn.py`, `tools/in_turn_tests.py`, `tools/in_turn_rest.py`. Sent to tester-4, reviewer-4 and the architect at 11:13Z. Not compiled yet.
- **Form:** SQL function `check_run_attempts_in_turn(ids bigint[])` locks the old rows in order of id and returns the ids. `inTurn(condition)` in `mergewindow/publisher.go`, 14 places. The window's test harness has a trigger that refuses a write out of turn.
- **Controls:** `k1.message` (locks nothing; branch `scratch/INFRA-10507-turn-k1`) and `k2.message` (locks the first row alone and brings back the limit of one idle second; `-k2`). k1 has to fail `TestTwoBuildsWriteOneAttemptInTurn` and most window tests (by the harness's trigger). k2 has to fail its deferral, its last check, and the stalled recovery in `TestAStallWhileTheWindowStoresAnAnswerPostsNothingTwice`.
- **Next:** run the six labels at `c4de7292`, then the controls. Ask implementer-9 and implementer-8 for the launch slot first. Use `LEGION_REMOTE_TEST_SRC_BUNDLE=off`, and `--request-limits --cpus 32` against the 45 s limits of the store targets.
- **The train:** g0102-5 does not compile and never lands. g0102-5b replaces it, final commit at about 11:20Z. Commands at the top of dispatch://INFRA-10507/comment/90888498-3bc2-487d-bd6a-b6ad5e24059b. Join `c4de7292` with that group on a scratch branch (`bash tools/join_g5b.sh <folder> <repository> <head> <group>`; it worked on the interim commit `cface243`; `running_holder_test.go` stays), run it, and send its id to tester-4 (their long list runs on it) and reviewer-4.
- **Push** to `legion/INFRA-10507.check-journal` once, when that group is on `main`: merge `main` with the same solution. Then the description from `notes/body.m8.md` (places `@@...@@`), and tell the architect, tester-4 and reviewer-4.

## 2. The deletion (plan task `second-wave`)

- `6c3cc161` did not pass and is of the old form. Rebuild it once #20257 has its new head. New in it: the migration gives `check_run_attempts_in_turn` a body that only returns ids, `inTurn` and the harness's trigger go from Go, and there is no lock to take out. `tools/w5.sh` and `tools/resolve5.py` are for the old form.
- Post the result with `notes/w5.comment.md` under dispatch://INFRA-10507/comment/3750fafb-d556-45d3-b27e-d976043b1c7d.

## 3. The older lock's controls

- Run `20270102T101601Z-7d5b59ea82b7-1d42` (`notes/lkc.count`): both new tests of that form passed 49 of 49, the three broken forms failed. `store_test_shard_7` ran 1,765 s because one broken form hung. All of this is history now.

## 11:22Z

- tester-4, reviewer-4, the architect and the outside reviewer have read `c4de7292` and find nothing that blocks it.
- At the final head the outside reviewer wants green, each by name: `go_vet_linux`, `go_vet_darwin`, `store`, `store/advisorystore`, `mergewindow`, `mergebot/mergebotgithub`, and a result of `c-values-kept`. `tools/run.sh <folder> <name> <commit> all` runs these; `controls` instead of `all` runs the two for k1 and k2.
- tester-4 wants with the joined commit: the newest release inside it, and whether it still has exactly two migrations of this change (it has: 20270101063132 and 20270101063133).
- The deletion on `c4de7292` is `ec1eed28`, made with `tools/w6.sh`, not compiled, not pushed. Make it again on the final head. Comment: `notes/w5.comment.md`.

## 11:44Z

- **The head for #20257 is now `94b6cb47`** on `scratch/INFRA-10507-turn`: `c4de7292`, then `809e3cfd` (window test of the second condition), then `94b6cb47` (`beginPublication` stores the App's id).
- **The join with the final g0102-5b (`eb50b83d`) is `8d8e0a65c379f003ba0133f93915a9613c500bf2`**, branch `scratch/INFRA-10507-join-g5b`. Sent to tester-4 and reviewer-4. Made with `tools/join_final2.sh <folder> <repository> <head>`.
- **The architect needs its full SHA by 12:45Z, with `go_vet_linux` and `go_vet_darwin` green**, for the train's next group (TEST-ONLY). Send the SHA and the run id.
- Runs: `c4de7292` passed 67 of 67 (`20270102T112114Z-c4de7292ce36-3234`; the launcher ended with code 70, because the memory guard killed its download here). The small targets and `go_vet_darwin` passed 23 of 23 there. k1 and k2 run. The join's run (`tools/run-join.sh`, log `join.log`) is starting.
- Still to launch: k4 (`scratch/INFRA-10507-turn-k4`, label `mergewindow:mergewindow_test` alone: `run2.sh <folder> k4 <commit> window`). Two tests have to fail there: `TestARecoveryKeepsTheReceiptThatItWaitedFor`, `TestARefusedChangeOfARunOfTheReleaseBeforeStoresItsApp`. k3 is no longer needed.
- Order of launches: implementer-8, `implementer` (#20148), the join, implementer-9, then k4. Write to implementer-9 when the join's Job is created.
- Passed by the architect, named under "Not proven": a deadlock after a stall of over an hour.
- Never edit a script in place while a shell runs it: write it under a new name.

## 11:47Z

- The join's run is on the cluster: `20270102T114547Z-8d8e0a65c379-0eb7` (log `join.log`).
- k1 (`20270102T...-d2200eff0603`) failed as it has to: each of the 18 pairs of `TestTwoBuildsWriteOneAttemptInTurn` ends as a deadlock, the guard refuses the writes in 156 window tests, and `TestTheMigrationsFunctionListIsTheMigrations` sees another list. Read such a log with `tools/fails2.py`.
- Launches after the join: implementer-9, implementer-8 (one more), then k4 (`ae9dd88a`).

## 12:00Z

- **The commit for the train is now `2e093c677b26157cf5e9abb575bd6918f48c862a`** (branch `scratch/INFRA-10507-join-10576`): `94b6cb47` on `2ebd1003`, #22458's join with the group. Sent to the architect and reviewer-4. They need both vets green there by 13:00Z. Run: `tools/run-j7.sh`, log `j7run.log`.
- All my files are the same bytes in `8d8e0a65` and `2e093c67`. tester-4's long list runs on `8d8e0a65`.
- The description: `tools/fill.py notes/body.m8.md <out> <head> "<final run>"`. `@@K4@@` waits for k4's run.
- After the group is on `main`: merge `main` into `94b6cb47` with the same solution (`tools/join_g5b.sh <folder> <repository> 94b6cb47 <main>`), compare the tree with `2e093c67`, push once to `legion/INFRA-10507.check-journal`.

## 12:06Z: this replaces the part of 12:00Z

- **The head for #20257 is `9682c7c6a54d564496f319d2cbeb0c7b3a840ebf`** (`scratch/INFRA-10507-turn`): `94b6cb47` with one corrected test. **The commit for the train is `bc26c47231c8c09ec8405fdb654600f7467c9cb3`** (`scratch/INFRA-10507-join-10576b`). Sent to the architect, reviewer-4 and tester-4. `2e093c67` is out.
- The run on `8d8e0a65` (`20270102T114547Z-8d8e0a65c379-0eb7`): 75 of 78, both vets green. Failed: that test (fixed), `store_test_shard_10` (one test 64 s, cap 60 s) and `store_generated_sql_test` (gave up before its deadline). The last two have to pass on `bc26c472`. If one fails there again, run only that one once more and say so.
- Control k4 is now `0372f37f51376f3e3f8c4cd4c7be191247aa55c3` (`scratch/INFRA-10507-turn-k4b`), mode `window`, after tester-4's launch. Not launched.
- Run on `bc26c472`: `tools/run-j8.sh`, log `j8run.log`. The architect waits for its vets by 13:00Z.

## 12:14Z

- **The architect needs both vets green on `bc26c472` by 12:48Z**, because the group now closes at 12:55Z. Else the group after, which closes at about 14:00Z. Run `20270102T120940Z-bc26c47231c8-8c7a`, Job `legion-rt-dgtwf` on `theorem-us-central1`, log `j8run.log`.
- tester-4's list runs on `bc26c472` itself. Its four launches come before my k4b; it writes a line after the last.
- The deletion builds on `9682c7c6` (`0f777b97`, not compiled, not pushed): `tools/w7b.sh <folder> <repository> <head>` with an empty or missing `w7.merge`. It renumbers the two migrations to `20270102120000` and `…120001`, after the group's newest. Look at main's newest before the last run.

## 12:29Z

- **Both vets are green on `bc26c472`** (run `20270102T120940Z-bc26c47231c8-8c7a`), sent to the architect at 12:28Z. 73 of 78 targets passed. Five `store` targets failed on time limits only: `store_test_shard_7`, `store_test_shard_17`, `store_down_files_5_test`, `store_down_files_8_test`, `store_generated_sql_test`. They run again alone: `tools/run3.sh`, name `five`, under the pod's launch lock.
- reviewer-4's session is stopped with a wait until 13:15Z. It has read `2e093c67`, not the three test lines in `bc26c472`. The architect knows.
- Next: result of `five` to the architect and reviewer-4, then k4b (`0372f37f`, `run3.sh … //packages/envoy/internal/dispatch/mergewindow:mergewindow_test`) after tester-4's line.

## 12:59Z

- **Every named target has passed on `bc26c472`:** run `20270102T120940Z-bc26c47231c8-8c7a` (73 of 78, both vets) and run `20270102T124319Z-bc26c47231c8-bb79` (the other five alone, 5 of 5; log only in the store, `notes/five.pod.log`). Sent to the architect and reviewer-4.
- k4b runs: `20270102T124822Z-0372f37f5137-bd3d`, log `k4b.log`. It has to fail in exactly two tests.
- The guard kills `gcloud` in the pod. `tools/gs.sh <bucket> <object> <file>` reads an object with curl as the same account.
- The launch lock is over: `tools/run4.sh`, one launch at a time, 2 GiB free.

## 13:02Z

- **The control k4b failed as it must:** exactly `TestARecoveryKeepsTheReceiptThatItWaitedFor` and `TestARefusedChangeOfARunOfTheReleaseBeforeStoresItsApp` (run `20270102T124822Z-0372f37f5137-bd3d`, log only in the store). Sent to the architect and reviewer-4. No run is owed any more.
- **The architect, 12:59Z:** no more long suites on the join. #20257's chain is in the train's group g0102-6, which tests until about 14:00Z. At the real head, name the train's run; the architect sends its id.
- **Push to `legion/INFRA-10507.check-journal` as soon as g0102-5b is on `main`** (not g0102-6): `tools/join_g5b.sh <folder> <repository> 9682c7c6a54d564496f319d2cbeb0c7b3a840ebf <main>`, compare my files with `bc26c472`, push once. I am subscribed to #22478 (it removes `running_holder.go`) and #23430 (the group's last).
- **Description:** `tools/fill.py notes/body.m8.md <out> <head> "$(cat notes/final.txt)"`, then replace `@@TRAIN@@` with the train's run, or take it out.
- Then the deletion for `second-wave`: `tools/w7b.sh`, run, post the result under comment 3750fafb.

## 13:56Z

- **#20257 is pushed: `b24ba33d34304c1c9b778b34629b432b5908e46c`** = `9682c7c6` merged with `main` at `bf010ca7` (#22941 is there, #22330 is not). The description is set (`notes/body.final.md`). Sent to the architect, tester-4 and reviewer-4. CI runs; no suite of mine ran at this head.
- My change is the same line for line as in `bc26c472`, except one line in `running_holder_test.go`.
- **Next: when #22330 is on `main` (about 14:50Z),** merge `main` into `b24ba33d` once more. Only `running_holder_test.go` should clash: delete it. Then push, set the head in the description (take out the exception), and tell the three.
- Then the deletion for `second-wave` (`tools/w7b.sh`) on that head, its run, and the comment.
