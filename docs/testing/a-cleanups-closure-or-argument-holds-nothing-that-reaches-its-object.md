# A cleanup's closure or argument holds nothing that reaches its object

A `runtime.AddCleanup` or `runtime.SetFinalizer` closure captures, and its argument carries, nothing that reaches the object the cleanup is attached to.
`runtime.AddCleanup` says what that costs: "If ptr is reachable from cleanup or arg, ptr will never be collected and the cleanup will never run."
The runtime keeps a cleanup's closure and its argument alive for as long as the object it is attached to, so either of them reaching that object makes the object immortal, and everything the object holds with it.
In `packages/envoy/internal/dispatch/docs` the object is a room's live document, and two closures held the service and one of its listings, each of which reaches every resident document through ygo's room table:
every room the tests loaded then stayed in memory with its replica and its trees, which is what took the package's race run in CI over its runner's memory (dispatch://INFRA-1085).

Hold the owner through a `weak.Pointer` instead, and do nothing when its `Value()` is nil, as that package's `keepInstance` (`roomcursor.go`) and `listResident` (`tree.go`) do: the cleanup drops its entry while the owner is alive, and an owner that is gone has no map left to drop it from.
Hold weakly what the argument would carry as well, and pass `struct{}{}`, which reaches nothing, as `keepInstance` does with the room load its cleanup once took as its argument.
A pointer to a field of the owner counts as the owner, since a field and the value holding it are one allocation.
`weak.Make` takes such an interior pointer and that weak pointer dies with the whole allocation, which is how `listResident` holds the listing it was given, `Service.instances` or `Service.replicas`.

Go's own detector finds a closure that reaches its object:

```sh
cd packages/envoy
GODEBUG=checkfinalizers=1 go test -count=1 -timeout 34m ./internal/dispatch/docs/
```

It prints `WARNING: LIKELY CLEANUP/FINALIZER ISSUES`, then one `is reachable from cleanup or cleanup argument` line per site naming that site's file and line, and ends the run with `fatal error: detected possible issues with cleanups and/or finalizers`.
The rule covers the cleanup's argument as well as its closure, so an argument that reaches the object is the same defect: the room load `keepInstance` passed reached a document of its own, which is the finding this job made on a head where the closure itself was already weak, and the comment on that cleanup names the path it took (dispatch://INFRA-1085).
A run that reports nothing is no proof on its own: the check runs at a garbage collection, so a short run can pass with the path present.
`GOGC=10` beside the detector makes a single test likelier to fire it, not certain, so repeat the run before you read a quiet one as a clean one: with this fix reversed, `TestALiveWritesAskBlockKeepsItsWriterWhenAnotherProcessSettlesIt` under `GOGC=10 GODEBUG=checkfinalizers=1` fired in 2 of 3 runs for the implementer and in 1 of 6 for the reviewer, and at the fixed head it was quiet in 9 of 9.
CI runs it in the document package's race tests, `docs_test` and its numbered shards:
`GODEBUG=checkfinalizers=1` is in the `env` of the package's `go_test`, `docs_test` (`packages/envoy/internal/dispatch/docs/BUILD.bazel`), each `go_test_part` of the package takes that `env` unless it gives its own (`bazel/go/defs.bzl`), and `docs_alone_test`, which gives its own, writes the variable again, so one run of the package's tests serves both detectors.
The same `env` reaches the package's plain Bazel test targets:

- `docs_norace_test` checks settlement past ygo's default pending queue.

- `docs_norace_block_index_budget_one_item_test`, `docs_norace_block_index_budget_rewrite_test` and `docs_norace_block_index_budget_reindex_test` hold the in-request block index to its time budget, one path each.

- `docs_norace_large_holder_copy_test` and `docs_norace_history_copy_test` run the tests of the block texts' copy whose large or many holders make `refs.HoldTexts` build suffix arrays, which take most of the test's time under the race detector.
  The other tests of the copy run in `docs_test`.

- `docs_norace_table_sizes_test` measures the bytes per item of the block texts' and the document updates' tables, each over a fixture of production's shape that takes most of the test's time to write.

- `docs_norace_rebuild_test` and `docs_norace_decisions_rebuild_test` check upload and decisions rebuilds past the decode cap.

- `docs_norace_placement_test` and `docs_norace_conditional_placement_test` check insert placement past the decode cap.

- `docs_norace_render_test` runs the full-size render storms.

- `docs_edit_rebuild_test` checks edit rebuilds past the decode cap, and `docs_edit_rebuild_refusal_test` their refusals.

- `docs_alone_test` checks the transaction ID window and runs alone when Bazel executes it locally (`exclusive-if-local`).

Each run of the package's tests carries a second check Go's detector does not make, in the binary's own output (the target's `test.log`):
the package's `TestMain` prints `docs: <built> services built, <alive> still alive after <duration>` once the tests have run, and the line after it names each test that built a service still alive at the end of the run.
A test that builds a `*Service` registers a cleanup that shuts it down, with `testcleanup.Add`.
A service a test left running holds its rooms, and their documents, for the rest of the binary's run.
A service that was shut down is still alive at the end of the run when a callback of one of its stopped timers holds it.
`Timer.Stop` does not free the callback: the runtime keeps a stopped timer in the heap of the P that armed it until that P next clears its stopped timers or the timer's own time comes, and an idle P clears them only when it next runs, which depends on the machine's load.
A settlement timer's callback therefore holds the service and the room's state weakly (`scheduleSettleAfterLocked` in `packages/envoy/internal/dispatch/docs/service.go`): held strongly, a stopped one kept its shut-down service for up to an hour under a test's `settle = time.Hour`, and the check failed on a loaded machine in nearly every run (dispatch://INFRA-3904).

`packages/envoy/internal/dispatch/docs` is the only package of this repository that registers a cleanup today, and no repository-wide check holds that true:
`grep -rn "runtime.AddCleanup\|runtime.SetFinalizer" --include=*.go .` finds those two sites and nothing else.
A `runtime.AddCleanup` or `runtime.SetFinalizer` added in another package puts `GODEBUG=checkfinalizers=1` in the `env` of that package's `go_test` in its `BUILD.bazel`, with a `# keep` comment as `docs_test`'s has, and in the `env` of each of its `go_test_part` targets that gives its own, in the same pull request, rather than in a target or a job that runs its tests again:
every unit that runs the package's tests then runs them under the detector.
