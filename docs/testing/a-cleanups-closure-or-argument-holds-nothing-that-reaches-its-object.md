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
GODEBUG=checkfinalizers=1 go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -timeout 34m ./internal/dispatch/docs/
```

It prints `WARNING: LIKELY CLEANUP/FINALIZER ISSUES`, then one `is reachable from cleanup or cleanup argument` line per site naming that site's file and line, and ends the run with `fatal error: detected possible issues with cleanups and/or finalizers`.
The rule covers the cleanup's argument as well as its closure, so an argument that reaches the object is the same defect: the room load `keepInstance` passed reached a document of its own, which is the finding this job made on a head where the closure itself was already weak, and the comment on that cleanup names the path it took (dispatch://INFRA-1085).
A run that reports nothing is no proof on its own: the check runs at a garbage collection, so a short run can pass with the path present.
`GOGC=10` beside the detector makes a single test likelier to fire it, not certain, so repeat the run before you read a quiet one as a clean one: with this fix reversed, `TestALiveWritesAskBlockKeepsItsWriterWhenAnotherProcessSettlesIt` under `GOGC=10 GODEBUG=checkfinalizers=1` fired in 2 of 3 runs for the implementer and in 1 of 6 for the reviewer, and at the fixed head it was quiet in 9 of 9.
CI runs it in the document package's race tests, the numbered shards of `docs_test`, `docs_room_bus_test`, `docs_room_bus_replay_test`, `docs_room_bus_relay_test` and `docs_room_bus_awareness_test`:
`GODEBUG=checkfinalizers=1` is in the `env` of the package's `go_test`, `docs_test` (`packages/envoy/internal/dispatch/docs/BUILD.bazel`), each `go_test_part` of the package takes that `env` unless it gives its own (`bazel/go/defs.bzl`), and `docs_alone_test`, which gives its own, writes the variable again, so one run of the package's tests serves both detectors.
The same `env` reaches the package's plain Bazel test targets:

- `docs_norace_test` checks settlement past ygo's default pending queue.

- `docs_norace_rebuild_test` checks upload rebuilds past the decode cap.

- `docs_norace_unloadable_test` checks the read and the rebuild of a document that does not load, also where its latest saved version is past the cap of items.

- `docs_norace_rebuild_past_cap_test`, `docs_norace_rebuild_past_cap_waiting_test` and `docs_norace_rebuild_unreadable_test` check document rebuilds past the cap of items.

- `docs_norace_placement_test` and `docs_norace_conditional_placement_test` check insert placement past the decode cap.

- `docs_norace_settlement_item_limit_test` checks the settlement of a document just below the decode cap.

- `docs_norace_render_test` runs the full-size render storms.

- `docs_history_words_test`, `docs_history_paragraphs_test` and `docs_history_pages_test` check stored-history size and page edits across fifty rewrites.

- `docs_edit_rebuild_test` checks edit rebuilds and near-cap decisions, and `docs_edit_rebuild_refusal_test` checks refusals of a rebuild while a room may be open.

- `docs_norace_joined_text_test` checks that text typed one letter at a time is joined before a document's items are counted.

- `docs_norace_joined_items_test` checks that an edit counts a document's items as the next load counts them.

- `docs_alone_test` checks the transaction ID window and runs alone when Bazel executes it locally (`exclusive-if-local`).

Each run of the package's tests carries a second check Go's detector does not make, in the binary's own output (the target's `test.log`):
the package's `TestMain` prints `docs: <built> services built, <alive> still alive after <duration>` once the tests have run, and the line after it names each test that built a service still alive at the end of the run.
A test that builds a `*Service` registers a cleanup that shuts it down, with `testcleanup.Add`.
A service a test left running holds its rooms, and their documents, for the rest of the binary's run.
`Timer.Stop` does not free a timer's callback: the runtime keeps a stopped timer in the heap of the P that armed it until that P next clears its stopped timers or the timer's own time comes, and an idle P clears them only when it next runs, which depends on the machine's load.
So the check flushes the stopped timers before each look (`flushStoppedTimers` in `packages/envoy/internal/dispatch/docs/service_leak_test.go`): one P takes over the timers of the others, which drops the stopped ones, and then clears its own, because the check has just stopped more timers than a quarter of its heap.
A shut-down service that only a stopped timer holds passes.
One that a running timer, a goroutine or a variable holds fails the run, and so does one that was never shut down.
The check therefore does not show a stopped timer that keeps a service in memory for hours.
A settlement timer's callback holds the service and the room's state weakly for that reason (`scheduleSettleAfterLocked` in `packages/envoy/internal/dispatch/docs/settlement_timer.go`): held strongly, a stopped one keeps its shut-down service for as long as the timer was set for.
`TestAScheduledSettlementHoldsNeitherItsServiceNorItsRoom` guards that hold.

`packages/envoy/internal/dispatch/docs` is the only package of this repository that registers a cleanup today, and no repository-wide check holds that true:
`grep -rn "runtime.AddCleanup\|runtime.SetFinalizer" --include=*.go .` finds those two sites and nothing else.
A `runtime.AddCleanup` or `runtime.SetFinalizer` added in another package puts `GODEBUG=checkfinalizers=1` in the `env` of that package's `go_test` in its `BUILD.bazel`, with a `# keep` comment as `docs_test`'s has, and in the `env` of each of its `go_test_part` targets that gives its own, in the same pull request, rather than in a target or a job that runs its tests again:
every unit that runs the package's tests then runs them under the detector.
