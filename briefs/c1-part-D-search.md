# Part D: search, meaning vectors and index builds

Read `local://c1-part-common.md` first; it applies here.

**Worktree and branch:** `/legion/scratch/tmp/c1-search`, branch `legion/INFRA-7303-c1-search`, scratch branch `legion/INFRA-7303-c1-search-scratch`.

**Paths (under `packages/envoy/internal/dispatch/`):**
- `store/meaning_vectors_*.go` (fill, graph build, indexes, owner repair, partitions, private, repeat pass, stale sweep);
- `store/search_*.go` and their tests in C1 (`search_indexes.go`, `search_items.go`, `search_index_compaction.go`, `search_indexes_test.go`, `search_indexes_hooks_test.go`, `search_word_counts_test.go`);
- `store/owed_indexes.go`, `store/retired_indexes.go`, `store/index_build_key_cleanup_test.go`;
- `store/text_tree_partitions.go`, `store/text_tree_partition_repair_test.go`, `store/partition_protection.go`;
- `store/key_fill_turn.go` and its tests, `store/workflow_task_attempt_keys_fill.go`;
- `embedqueue/counts.go`, `embedqueue/upkeep_recount.go`, `embedqueue/upkeep_recount_schedule_test.go`;
- `api/search/search_items.go` and `api/tests/search/search_items_worker_test.go`.

**Registry names your callers need that part A left out** (start from these): `FillMeaningVectorsBatch`, `LockIndexRetirement`, `LockOwedIndexBuild`, `LockSearchIndexBuild`, `LockSearchItems`, `LockTextTreePartition`, `LockWorkflowTaskAttemptKeysFill`, `MeaningVectorsOwnerTry`, `MeaningVectorsSetRepeatsCall`, `SearchCoverageIssueRefreshCall`, `TryMeaningVectorPartition`, `TryTextTreePartition`.

**What C1 does here, which stays:**
- It moves 8 of C1's 11 raw calls onto registry rows: the seven meaning-vector calls and `embedqueue/counts.go`'s. After your part, the registry search finds no CALL line in these files.
- Decision (b): an index build's session try stays one registry take per key, on its raw connection; it does not go through `TryKeys`, which is for a transaction only.
- The owed-index-build row's `Why` and `Guards` say what the code does: the search and meaning-vector builds defer on its key, and the give-way keys are the ones `store.go` lists.

**`ExecSessionLockWait`:** C1 removes it from `store/statement_timeout.go`, with the tests of it in `store/lock_waits_test.go`. Its last two callers are your `meaning_vectors_graph_build.go` and part E's GitHub GraphQL slot (`store/pool_github_graphql.go` since #22149). Both parts stop calling it; do not remove it in your part. Whichever of D and E lands second removes it, because the dead-code check then fails on it; I tell you if that is you.

**Checks of your own, at your head on the build cluster:** the store tests of these files (the `TestMeaningVector*`, `TestSearch*`, `TestOwed*`, `TestAnIndexBuild*`, `TestTextTree*`, `TestKeyFill*` families and every test in the files above: find the names and run them with one `store_test_shard_1 --test-arg '-test.run=^(...)$'`), the embedqueue and api search targets, and the api keyed-write guard. Then the control of the search: put one of the seven meaning-vector calls back to its raw SQL in a local copy (not committed), and show that the registry search prints it there and not at your head; send me both outputs.

**Body:** **Change** names the calls that moved onto rows and decision (b). **Not proven** names what no test here reaches.
