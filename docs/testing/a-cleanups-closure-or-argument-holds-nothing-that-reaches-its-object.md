# A cleanup's closure or argument holds nothing that reaches its object

A `runtime.AddCleanup` or `runtime.SetFinalizer` closure captures, and its argument carries, nothing that reaches the object the cleanup is attached to.
`runtime.AddCleanup` says what that costs: "If ptr is reachable from cleanup or arg, ptr will never be collected and the cleanup will never run."
The runtime keeps a cleanup's closure and its argument alive for as long as the object it is attached to, so either of them reaching that object makes the object immortal, and everything the object holds with it.
In `packages/envoy/internal/dispatch/docs` the object is a room's live document, and the service and each of its listings reach every resident document through ygo's room table.
A cleanup whose closure or argument holds the service or a listing strongly therefore keeps every room the service has loaded in memory, with its replica and its trees.

Hold the owner through a `weak.Pointer` instead, and do nothing when its `Value()` is nil, as that package's `keepInstance` (`roomcursor.go`) and `listResident` (`tree.go`) do: the cleanup drops its entry while the owner is alive, and an owner that is gone has no map left to drop it from.
Hold weakly what the argument would carry as well, and pass `struct{}{}`, which reaches nothing, as `keepInstance` does with its room load.
A pointer to a field of the owner counts as the owner, since a field and the value holding it are one allocation.
`weak.Make` takes such an interior pointer and that weak pointer dies with the whole allocation, which is how `listResident` holds the listing it was given, `Service.instances` or `Service.replicas`.

Go's own detector finds a closure that reaches its object:

```sh
cd packages/envoy
GODEBUG=checkfinalizers=1 go test -count=1 -timeout 34m ./internal/dispatch/docs/
```

It prints `WARNING: LIKELY CLEANUP/FINALIZER ISSUES`, then one `is reachable from cleanup or cleanup argument` line per site naming that site's file and line, and ends the run with `fatal error: detected possible issues with cleanups and/or finalizers`.
The rule covers the cleanup's argument as well as its closure, so an argument that reaches the object is the same defect, and the detector reports it even where the closure itself is weak: `keepInstance`'s room load reaches a document of its own, and the comment on that cleanup names the path.
A run that reports nothing is no proof on its own: the check runs at a garbage collection, so a short run can pass with the path present.
`GOGC=10` beside the detector makes a single test likelier to fire it, not certain: with such a path present, one test that loads rooms, such as `TestALiveWritesAskBlockKeepsItsWriterWhenAnotherProcessSettlesIt` under `GOGC=10 GODEBUG=checkfinalizers=1`, fires it in some runs and is quiet in others.
So repeat the run before you read a quiet one as a clean one.
CI runs the detector in all three native legs of `envoy-go-race-docs` (`.github/workflows/ci-job-envoy-go-race-docs.yaml`).
Each leg runs `go test -json -race -count=1 -timeout 60m` with `GODEBUG=checkfinalizers=1`, so one run serves both detectors.
Bazel does not execute or select these legs.

For the Bazel plain runs, `GODEBUG=checkfinalizers=1` is in the `env` of `docs_test`, the package's `go_test` (`packages/envoy/internal/dispatch/docs/BUILD.bazel`).
Each `go_test_part` takes that `env` unless it gives its own (`bazel/go/defs.bzl`).
`docs_alone_test` gives its own `env` and sets the variable again.
The same `env` reaches the package's Bazel targets in two plain units of `envoy-go` for tests the race build omits or shrinks:
`envoy-go/race-impossible` ("Test what the race build cannot run at all or at full size") for the memory bounds, the render storms, the upload past the decode cap and the settlement past ygo's default queue, and `envoy-go/alone` ("Test the timing-sensitive and xid-window rows, alone") for the xid window rows.
Both are slow suites:
the merge queue runs each when Bazel reaches one of its targets against the queue's base, which is where their result normally comes from, and a pull request runs one only under that suite's `lane:` label, for a need the pull request names (`.github/ci-notes/ci.md`, "Which lane a job runs in: the pull request or the merge queue").

The race run streams the test binary's own output (`go test -json`) and carries a check Go's detector does not make.
After the tests, `TestMain` prints `docs: <built> services built, <alive> still alive after <duration>`.
For each service in that count, it prints the test that built it and whether shutdown never started, is still running, or returned.
A service whose shutdown never started fails the run before the report waits for collection.
Otherwise the report waits for shutdown and collection through `testwait.InMain`.
Its only bound is 30 s before the test binary's deadline.
With `-timeout 0`, the wait has no deadline.
A test that builds a `*Service` registers a cleanup that shuts it down, with `testcleanup.Add`.
A service a test left running holds its rooms, and their documents, for the rest of the binary's run.
A service that was shut down is still alive at the end of the run when a callback of one of its stopped timers holds it.
`Timer.Stop` does not free the callback: the runtime keeps a stopped timer in the heap of the P that armed it until that P next clears its stopped timers or the timer's own time comes, and an idle P clears them only when it next runs, which depends on the machine's load.
A settlement timer's callback therefore holds the service and the room's state weakly (`scheduleSettleAfterLocked` in `packages/envoy/internal/dispatch/docs/service.go`).
A callback that held them strongly would keep a shut-down service alive until its stopped timer's own time came, an hour under a test's `settle = time.Hour`, and the check would fail whenever the P that armed the timer had not yet cleared it when the run ended.

`packages/envoy/internal/dispatch/docs` is the only package of this repository that registers a cleanup today, and no repository-wide check holds that true:
`grep -rn "runtime.AddCleanup\|runtime.SetFinalizer" --include=*.go .` finds those two sites and nothing else.
A `runtime.AddCleanup` or `runtime.SetFinalizer` added in another package puts `GODEBUG=checkfinalizers=1` in the `env` of that package's `go_test` in its `BUILD.bazel`, with a `# keep` comment as `docs_test`'s has, and in the `env` of each of its `go_test_part` targets that gives its own, in the same pull request, rather than in a target or a job that runs its tests again:
every unit that runs the package's tests then runs them under the detector.
