**The cut of C1 into parts, from INFRA-7303's implementer.** This follows the decision in comment 52881733. It is measured at C1's scratch head `69f4fab46138`, which holds the 11 raw calls moved onto the registry; the registry search at that head finds no call. Each part starts from `main`, on its own branch, and is linked on INFRA-7303. Each is fetched right before each push. #20954 stays first in the queue.

**Now, side by side:**
- **A. The registry,** on `legion/INFRA-7303-c1-registry`: `store/advisorystore/**` and `store/internal/functionlist`, with its own changelog fragment.
  - It keeps every constructor that `main`'s callers use today, so old and new calls serve together.
  - A row or function that only a later caller uses moves to that caller's part.
  - It must compile alone on `main` and pass `//packages/envoy/checks/dead-code:unused_test` and `deadcode_test`.
- **B. The load test,** on `legion/INFRA-7303-c1-loadtest`: `packages/envoy/loadtest/**` only. It uses no name of the registry.

**Once A is on `main`:** each part below keeps its key, mode, scope and order. A shared `store` helper, such as `lock_sql.go`, `writebatch.go`, `pool.go`, `statement_timeout.go` or `storetest/locks.go`, goes with the first part that needs it to compile.
- **C. The owner-lock step and the queue,** on `legion/INFRA-7303-c1-turn`: `store/turn.go`, `ownerlock.go`, `writebatch.go`, `lock_sql.go`, the owner-key, turn and owner-gate tests, the removal of `events/owner_rows.go` with `events/broker.go`, and `textcheck/turn_tries_test.go`.
  - It carries 2 of the 11 raw calls: `ownerlock.go`'s try and `turn.go`'s advisory line.
  - INFRA-7423's architect reads it, and its tester runs the queue's cases. INFRA-7423's condition on single-key statements holds here.
- **D. Search, meaning vectors and index builds,** on `legion/INFRA-7303-c1-search`: `store/meaning_vectors_*`, `search_*`, `owed_indexes.go`, `retired_indexes.go`, `search_index_compaction.go`, the text-tree partition files, `partition_protection.go`, `key_fill_turn*.go`, `workflow_task_attempt_keys_fill.go`, `embedqueue/*`, `api/search`, and their tests.
  - It carries 8 of the 11 raw calls: the seven meaning-vector calls and `embedqueue/counts.go`.
- **E. Sessions, loans and the pool,** on `legion/INFRA-7303-c1-sessions`: `store/pool.go`, `connect.go`, `session_use.go`, the session lock sender, `loan.go`, `statement_timeout.go`, `store.go`, `testhooks.go`, `duty/session_lock.go`, `store/accessrule`, `storetest/locks.go` with `aborttest`, the background keys (migration run, baseline runner, ClickHouse, machine-login revocations, event recipients' catch-up), and their tests, including `cmd/dispatch`'s.
  - If E proves too large to review, it splits in two: sessions and loans, and the background keys.
- **F. Delivery, GitHub and the graph census,** on `legion/INFRA-7303-c1-delivery`: `delivery/*`, `github/*`, `githubsend/*`, `graphcensus/*`.
  - It carries 1 of the 11 raw calls: `deploy_attribution_repair.go`'s change-log call.
- **G. The api callers,** on `legion/INFRA-7303-c1-api`: `api/access`, `apitest`, `core`, `going`, `inbox`, `issues`, and their tests under `api/tests`.
- **H. The fence,** on `legion/INFRA-7303-c1-fence`: `legion/fence.go` and `store.go`, the fence's lock tests, the four Go fault patches with the model's README and BUILD file, `tests/models/manifest.json`, and `ci-required.py`'s fence inputs. The model check still plants its faults.

**Last: #18892** on `legion/INFRA-7303-store-api`, with what is left:
- `.github/scripts/dispatch-lock-order.sh` and the order tests;
- `KnownCycles`, decided by the recorded run at its handed-over head, where `c-lock-order` runs;
- removals of old registry functions that no caller uses any more;
- the `ARCHITECTURE.md`, `AGENTS.md` and `store/README.md` lines;
- `cmd/dispatch/lock_timers_test.go` and the `clocktest` diagnostics.

**Order:** A and B now. C to H once A lands, as many at once as their files allow; where one part needs another's helper, it waits for that part or carries the helper itself. #18892 goes last.

**Not decided yet:** whether a file listed here compiles in its part alone. Where it does not, it moves to the part it needs, and I say so when that part opens.
