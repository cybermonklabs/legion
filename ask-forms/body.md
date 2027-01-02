**Outcome:** Dispatch and the daemon no longer carry five old forms, and `legion stop`, `legion restart` and `legion status` never take a process for the daemon by its name.

**Why:** Four of these forms served a Dispatch or listener build older than the rollback floor, legion-envoy-v102.0.0. The fifth guessed from a process's name whether it was a daemon older than legion-v35.0.0. Every reader of the code still had to account for them. This is the task `ask-forms` of INFRA-10507.

**Change:**

- A registry entry with no process start time no longer counts as a running daemon. Where its process exists, `legion stop`, `legion restart` and `legion status` say that they cannot check it, signal nothing and keep the entry. `legion start` does not count such an entry as a running daemon either.
- The tables `merge_bot_tree_checks` and `github_read_claims` are dropped.
- The reference graph answers an ask's `anchored_to`, `owned_by` and `followed_by` from the ask's own tuples. The arms of `graph_edges` over `asks` and `ask_followers`, and the joins to them, are gone.
- A notification of a changed Legion project or of an issue's changed runs names it by number alone. The key that an older server sent is ignored.
- The two-build test of cursors no longer accepts awareness that is not sealed.

**Proven by:** the two-build test on the build cluster at `478519ae5c`, beside legion-envoy-v106.2.0, legion-envoy-v105.0.0 and the floor legion-envoy-v102.0.0: each build lists the asks that were opened before, during and after the migrations, and so does the older build alone. On the same commit without the new lines of the view, both builds list none. The real `legion status`, `stop` and `restart` were run on entries with no start time. The searches under "Contract change census" bound "every" and "none".

**Not proven:**

- No test ran beside legion-envoy-v107.0.0, which came out after this head was cut. Its commits add no migration and change no file of this change.
- Two parts of `dispatch_twobuild_same_test` are red at this head, on the build cluster too. The last row under "Verification" says why.
- No test ran on the production database. The counts of its rows come from read-only queries.
- The view waits for open reads of `graph_edges` when it is replaced, for at most half a second at each try. No test measures how many tries a busy server needs.

## Contract change census

| Contract | Producers | Readers | Change that a reader needs |
|---|---|---|---|
| `merge_bot_tree_checks` | none since legion-envoy-v90.0.0 | none since legion-envoy-v90.0.0 | none |
| `github_read_claims` | none since legion-envoy-v91.0.0 | none since legion-envoy-v91.0.0 | none |
| `graph_edges`, the edges out of an ask | the ask's tuples, which every build from the floor on writes with the row | `refs`, `graphcensus`, `GET /api/v1/references`, `GET /api/v2/references` | none: same columns, same edges |
| Notifications on the channels of Legion's state and of an issue's runs | servers send numbers since #19500 (`2aa7213eec`), an ancestor of the floor. Two Go test helpers and the browser tests' `legion-state-seed.ts` still sent a key | `legion.ProjectsOfSignals`, `workflowstore.IssuesOfSignals` | none. This change makes the three test senders send the number of the row they insert |
| The daemon's process start time, `processStart` in `.legion-identity-<hash>.json` of the state directory | every `legion start` since legion-v35.0.0; the deployments on 34.1.0, 30.47.0 and 28.13.1 write none | `legion stop`, `restart`, `status`, `start` | none in a pod, where a new build starts only after the old process is gone. On a machine, stop a daemon older than legion-v35.0.0 through its supervisor before you start the new build: the registry no longer refuses that start |

Searches, each for the names of the tables, of `ask_followers` and of the removed marks:

- The tree of `main` at `fcfeb0d916`, path by path: 1,407 paths, all read. Then each file and each migration that `main` changed from there to `eeefd05274`, which is 28 commits after the start of this branch: no new use, no new migration and no change to a file of this change. Outside this diff and the applied migrations, the two tables stand only in `tools/apimove` (the maps of a past file move), in two frozen files of `store/testdata`, and in the changelog line of an earlier release that said this drop would come.
- Every `pg_notify` in `packages`, `scripts`, `tools` and `docs`, and every use of the two channels by name or by constant: no sender of a key is left but the test that proves a planted key is caught.
- The migrations that open pull requests add: 396 files of 65 pull requests, from the 116 open ones whose file list names a migration or was too long for one answer. #22191 replaces `graph_edges` too, and #17900 and #14413 still name `merge_bot_tree_checks`. Their issues hold a comment that says what to do in each merge order.
- The stored functions, triggers, views and foreign keys of the production database, read-only on 2 January 2027: none names `merge_bot_tree_checks` or `github_read_claims` but the tables' own row-security policies. Both tables hold no row, and no row of `asks` or `ask_followers` names no node.
- theorem-labs/agent-infra, by code search: `merge_bot_tree_checks` stands only in a copied test file, and `github_read_claims` nowhere.

Order of the rollout: none. The floor build serves the new schema, and the head reads what the floor build writes.

## Verification

| What ran | Where | Result |
|---|---|---|
| 29 test targets and suites, 469 tests, with the two-build tests beside legion-envoy-v105.0.0 and the floor legion-envoy-v102.0.0: `legion-remote-test --bazel <label>` | build cluster, at `8dcf69f6fe` | 463 passed, 6 failed. `TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe` passed beside both builds. Two failures were wrong expectations in tests, corrected since: `board_visibility_test` and `store_test_shard_25`. Four ran out of time on a full machine, with no wrong result: `dispatch_test_shard_11`, `dispatch_issue_list_test`, `delivery_test_shard_1` and `store_generated_sql_test` |
| 25 more targets, 338 tests: each package that names `graph_edges`, `ask_followers` or a dropped table and was not among the 29, and the tests corrected since | build cluster, at `db24d33f9e` | 324 passed, `store_test_shard_25` among them. 14 failed: 12 ran out of time, and `one_list_settings_test` and `issues_test_shard_2` are repaired on `main` since |
| The corrected notification tests: `board_visibility_test` and both parts of `api/tests/sight:sight_test` | GitHub, [at `0a9bad14ea`](https://github.com/cybermonklabs/legion/actions/runs/53265388095) | passed |
| The four targets that ran out of time in the first row | GitHub, [at `0a9bad14ea`](https://github.com/cybermonklabs/legion/actions/runs/53265392675) | three passed. `dispatch_issue_list_test` failed on a fault of the older `main`, repaired there by #22479 |
| The browser file that waits for Legion's state to change on an open page, `e2e/issue-page-h.e2e.ts` | GitHub, [at `0a9bad14ea`](https://github.com/cybermonklabs/legion/actions/runs/53265396189) | passed |
| The 14 targets that failed in the second row, with `dispatch_issue_list_test` and `issues_test_shard_3` | GitHub, at `478519ae5c`: [API](https://github.com/cybermonklabs/legion/actions/runs/53271298052), [outbox and issue list](https://github.com/cybermonklabs/legion/actions/runs/53271301037), [two search tests alone](https://github.com/cybermonklabs/legion/actions/runs/53274240818) | all 16 passed. `hidden_mark_rows_test` and `one_list_main_messages_test` ran out of time beside the five other API targets and passed alone, in 33 s and 30 s. [The same two alone on `main` at `0e4f9c2a95`](https://github.com/cybermonklabs/legion/actions/runs/53274237589) took 40 s and 41 s |
| `//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test` beside both older builds | build cluster, at `478519ae5c`, run `20270102T085827Z-478519ae5cb1-7b3c` | passed, all 23 parts: 403 cases passed, none failed, and 12 that do not apply to so new a previous build were skipped. `TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe` passed in both parts, `previous-release` (legion-envoy-v105.0.0) and `rollback-floor` (legion-envoy-v102.0.0) |
| The same target beside legion-envoy-v106.2.0, the newest release that this head contains, and the floor | build cluster, at `478519ae5c`, run `20270102T092506Z-478519ae5cb1-1e16` | passed, with the same counts and both parts of the same test |
| Its negative control: the same test on `478519ae5c` without the two lines by which the view answers an ask's `anchored_to`, `owned_by` and `followed_by` (`8c300bc899`) | build cluster, run `20270102T081905Z-8c300bc899e0-1fb7` | failed as it must, in `TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe` alone. Beside each older build, both builds answer none of the three asks that were opened before, during and after the migrations, and so does the older build alone. The other 22 of 23 parts passed |
| `legion status`, `legion stop` and `legion restart`, built from this head and from `main`, each on a registry entry with no start time whose process is alive | build cluster | run `20270102T083857Z-478519ae5cb1-e139`: with no start time in the registry entry, and with a damaged one, all 12 calls refused with exit 1, signalled no process and kept the entry. The binary of `main` (`0e4f9c2a95`) in the same run, beside a live process that does not look like `legion`: `status` answers "not running", and `stop` and `restart` remove the entry |
| The daemon's `//packages/daemon/cmd/legion:legion_test`, 12 shards | GitHub, [at `8dcf69f6fe`](https://github.com/cybermonklabs/legion/actions/runs/53262605286) | passed |
| "Larger package tests", which `main` does not require | GitHub, [on this head merged into `main` at `72e6d2006f`](https://github.com/cybermonklabs/legion/actions/runs/53277785713) | red in five targets. Two browser targets, `e2e_full_shard_2069` and `e2e_full_shard_2165`, passed when they ran alone [on the same merge](https://github.com/cybermonklabs/legion/actions/runs/53280667988) and [on that `main`](https://github.com/cybermonklabs/legion/actions/runs/53280654581). Part 19 of `dispatch_twobuild_previous_test` and part 14 of `dispatch_twobuild_same_test` passed every case, but one case in each took 62 s against a limit of 60 s. Part 10 of `dispatch_twobuild_same_test` stood still: four tests hold all server slots and wait for a database whose builder waits for a slot. The cluster run `20270102T095113Z-478519ae5cb1-47a5` shows the same stop, and one case of 62 s. On `main` at `0e4f9c2a95`, without this change, the target passed in the one run made (`20270102T100624Z-0e4f9c2a9532-cf39`). This change is not the cause: the same part stops, with the same tests waiting, [on a branch that does not hold it](https://github.com/cybermonklabs/legion/actions/runs/53284071835). #23031 repairs the stop and moves the slow tests |

`8dcf69f6fe`, `0a9bad14ea` and `db24d33f9e` stand on `main` at `3ebb3a0cd4`; `478519ae5c` stands on `main` at `0e4f9c2a95`, with the same change line for line. Between the first of them and `478519ae5c`, this change differs in four test files: `legion_issue_socket_test.go`, `live_visibility_test.go`, `migration_locks_test.go` and `legion-state-seed.ts`.

Checks: `dispatch results --issue INFRA-10507` at `478519ae5cb1e4fd0ad0639e5e11146144b853a8`
