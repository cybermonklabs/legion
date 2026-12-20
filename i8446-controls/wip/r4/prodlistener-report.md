# ProdListener: W6 and W7

Implemented the scoped edits and wrote both W6 plant patches. Verification is **not run**: Main's later instruction transferred all compile, vet, test and formatter work to Main for serial combined-head verification. No such command was running when that instruction arrived, and none was started afterward. No passing-check or plant-catch claim is made here.

## Workspace and change

- Workspace: `/legion/scratch/tmp/i8446-r4-listener`.
- Change ID: `wvnqkosqrrqrrnzwoqmrynrwylnpmwwp`.
- Last observed commit ID: `a129211977d6ccf6a7543b11eb5753b0467893e2`.
- Parent: merge `2d61dfcfe6ee` (`INFRA-8446: merge main at c2d5629723e7`).
- No commit, description, bookmark, branch, tag, push, Job or Dispatch write was made.

Last `jj diff --stat` output:

```text
.../envoy/cmd/listener/relay_socket_fixture_test.go |  15 ++-
...ges/envoy/cmd/listener/relay_socket_live_test.go |  12 ++
packages/envoy/cmd/listener/relay_socket_test.go    | 103 ++++++++++++++++------
3 files changed, 96 insertions(+), 34 deletions(-)
```

## Files changed

### `packages/envoy/cmd/listener/relay_socket_live_test.go`

`TestARelaySocketRefusesAnotherSessionsSubjects` now sends an unsubscribe of its admitted sid 1, then a WebSocket ping, and waits for the pong after both refused subscription frames and before Dispatch's no-responders request. The unsubscribe flushes B's NATS connection in the production reader. The pong establishes that the reader finished that flush before the request begins.

Removed the changed test's old narrative comment, whose control description required the plant to flush itself. The new comment explains why the barrier is needed.

### `packages/envoy/cmd/listener/relay_socket_test.go`

`TestARelaySocketRefusesASubjectAndAReplyItWasNotGranted` now takes its own subscription as sid 1 before recording its subscription count. It refuses the foreign relay subject as sid 2 and the agent-stream control as sid 3. It then unsubscribes sid 1, pings, waits for the pong, and makes the no-responders request on the owner's separate, already-connected NATS connection. This matches the live row's ordering without a direct test-side flush of the replica's connection. The existing local subscription-count check, server subscription-list check, and refused-receipt assertions remain.

The local `refused` helper no longer returns an unused boolean. Removed the changed test's narrative control comment and the comment describing that obsolete return value.

Five W7 joins now distinguish a passing test from a test that has already failed, as detailed below.

### `packages/envoy/cmd/listener/relay_socket_fixture_test.go`

The shared client's reader cleanup now takes the same W7 branch. Removed the adjacent comment that narrated the cleanup's actions.

No production behavior changed, so product documentation and changelog are intentionally unchanged. The writable scope contains only the three test files.

## W7 joins: before, after and control hooks

Before each edit, the release/close steps were followed directly by the `testwait.Receive` listed below. After each edit:

1. Release/close actions run in their original order.
2. If `t.Failed()` is false, the identical `testwait.Receive` remains, preserving its give-up and its failure text.
3. Only if `t.Failed()` is true, a select waits for the worker or `time.After(testwait.CleanupShare)`. The timer branch checks the worker once more before reporting the cleanup-specific `t.Errorf` below. Thus a completion ready beside the timer is accepted.

No new common helper or test-only production hook was added. Existing control hooks should stay immediately after the listed release/close actions and before the new `if t.Failed()` branch. Worker hooks stay immediately after the native `defer close(...)`, so the control's deferred gate precedes the native completion close.

| Site | Before and passing-path receive | Already-failed timeout text | Final source locations and hook anchors |
|---|---|---|---|
| Shared client reader | `testwait.Receive(t, "the relay socket client's reader to stop", stopped)` | `the relay socket client's reader did not stop within %s during cleanup` | Fixture: `startRelaySocketClient` line 461; release `close(stopping)` line 475, `conn.Close` line 476; timeout line 484; passing receive line 488; native worker completion `defer close(stopped)` line 492. |
| Raw grace-row stop worker (`raw584stop`) | `testwait.Receive(t, "the listener's stop worker to return during cleanup", stopped)` | `the listener's stop worker did not return within %s during cleanup` | Unit file: worker `defer close(stopped)` line 537; cleanup releases `held` then closes `conn`; timeout line 587; passing receive line 591. |
| Raw grace-row reader (`raw584read`) | `testwait.Receive(t, "the stalled client's reader to stop", readerDone)` | `the stalled client's reader did not stop within %s during cleanup` | Unit file: cleanup releases `held` then closes `conn`; timeout line 620; passing receive line 624; native worker completion `defer close(readerDone)` line 628. |
| Stalled sender (`stalledsender`) | `testwait.Receive(t, "the stalled client's sender to stop", senderDone)` | `the stalled client's sender did not stop within %s during cleanup` | Unit file: `close(sending)` line 674, then `conn.Close`; timeout line 683; passing receive line 687; native worker completion `defer close(senderDone)` line 691. |
| Fragment reader (`fragmentreader`) | `testwait.Receive(t, "the fragment client's reader to stop", readerDone)` | `the fragment client's reader did not stop within %s during cleanup` | Unit file: cleanup closes `conn`; timeout line 857; passing receive line 861; native worker completion `defer close(readerDone)` line 865. |
| Byte-budget observer (`budgetobserver`) | `testwait.Receive(t, "the byte-budget observer to stop", watched)` | `the byte-budget observer did not stop within %s during cleanup` | Unit file: native worker completion `defer close(watched)` line 982; `stopWatching` line 994, `close(watching)` line 995; timeout line 1003; passing receive line 1007; cleanup registration line 1010. |

`stopWatching` remains a `sync.OnceFunc` used both by the body and cleanup. In a passing body it still waits on `testwait.Receive`, including the `budget-observer-never` control's give-up. The grace row's separate body receive of the listener's stop is unchanged.

### Tests reaching each dedicated join

- `raw584stop`: `TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace/the_listener's_stop`.
- `raw584read`: both `TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace/a_revoke` and `TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace/the_listener's_stop`.
- `stalledsender`: `TestARelaySocketWhoseWriteFailsIsDroppedAtOnce`.
- `fragmentreader`: `TestARelaySocketsPingGoesBetweenTheFragmentsOfAFrame`.
- `budgetobserver`: `TestARelaySocketsReplicaHoldsNoMoreThanItsBudget`.

### Tests reaching the shared reader join

The following are the callers that open a successful socket through `startRelaySocketClient`, including the opening-success controls in refusal tests. The four dedicated raw-reader/sender/observer tests above do not use this shared reader.

Non-live `relay_socket_test.go`:

```text
TestARelaySocketForwardsAFrameAndPublishesItsReceipt
TestARelaySocketPublishesOnlyAReceiptsWord
TestARelaySocketCarriesRefusalMeasurementsToTheOwningRelay
TestARelaySocketRefusesASubjectAndAReplyItWasNotGranted
TestAProbeOfASocketIsNeitherForwardedNorAnswered
TestAnOpenSocketClosesByTheBrokersAnswer
TestARelaySocketUpgradeIsRefusedAsTheWireSays
TestARelaySocketRefusesASessionThatIsNotOneSubjectToken
TestARelaySocketWhoseSubscriptionFallsBehindClosesSlowConsumer
TestARelaySocketsCloseGoesBetweenTheFragmentsOfAFrame
TestARelaySocketStaysOpenWhenTheNATSClientDropsAFrameAheadOfItsQueue
TestARelaySocketPastTheListenersCapIsRefused503
TestARelaySocketClosesOnABinaryFrame
TestARelaySocketClosesWhenItsSubscriptionIsLost
TestAnOpenSocketClosesAtItsTokensExpiry
TestARelaySocketDropsItsConnectionWhenTheClientAnswersTheClose
TestARelaySocketOfAPromptClientTakesABacklogPastItsPendingLimits
TestARelaySocketClosesOnAFrameOverItsReadLimit
TestARelaySocketClosesOnAFrameItCannotRead
TestARelaySocketRefusesASubscriptionPastItsLimit
TestARelaySocketHandlesASubWholeBeforeItReadsTheNextFrame
TestAPingAfterASubIsAnsweredAfterTheSubscribe
TestARelaySocketCarriesEveryValueOfAHeaderInOrder
TestANonEdgeListenerServesNoRelaySocket
```

Non-live `relay_socket_caller_test.go`:

```text
TestAReplicaServesOnePersonNoMoreSocketsThanTheirCap
TestOnePersonsSocketsHoldNoMoreThanTheirShareOfTheBudget
TestAPersonsClosedSocketsGiveTheirPlacesBack
TestAFrameTheReplicaRefusesLeavesNothingOnItsPerson
TestARelaySocketGivesItsPlaceBackOnlyAfterItsPumpsLastFrame
TestARelaySocketForwardsNoFrameWhoseReceiptNamesAnotherSession
```

Non-live `relay_socket_reconnect_test.go`:

```text
TestAReceiptARelaySocketPublishesWhileNATSReconnectsFailsByName
```

`natslive` `relay_socket_live_test.go`:

```text
TestARelaySocketCarriesFramesAndReceiptsUnderTheEdgeGrant
TestARelaySocketRefusesAnotherSessionsSubjects
TestAProbeOfASocketSessionReadsConnected
TestAnOpenSocketClosesWhenItsTokenExpires
TestAnOpenSocketClosesWhenItsTokenIsRevoked
TestAnOpenSocketClosesAfterAResetRevokesItsLogin
TestAnOpenSocketClosesWhenItsPersonLosesTheProject
TestAnOpenSocketClosesWhenTheAnswersProjectsChange
TestAnOpenSocketClosesWhileTheBrokerCannotBeAsked
TestAnOpenSocketClosesWhenItsPersonIsHeld
TestAnOpenSocketClosesWhenItsPersonsDeadlinePasses
```

`natslive` `edge_frame_rule_test.go`, via `scopeRig.openSocket`:

```text
TestAnEdgeRelaysOnlyItsTokensProjects
TestARelaySocketWithNoFreshAnswerHoldsAGitHubEventForItsSession
```

Source searches found no other callers of `startRelaySocketClient`, `newRelaySocketRig` or `newRelaySocketReplica` outside these files and their fixture. CodeGraph reported that this workspace has no index; source was read instead. No index was built.

## W6 plants

- Live: `/legion/scratch/tmp/i8446/r4/plants/w6-live-unflushed-sub.patch`.
  - Unified diff against this head's unchanged `packages/envoy/cmd/listener/relay_socket.go`.
  - In the refused-subscription branch, only another relay subject gets a stray `Subscribe(frame.Subject, ...)` forwarding through `socket.forward`. The branch retains the sid in the socket for ordinary cleanup, still answers `subject_not_granted`, and makes no flush call. Agent-stream control remains refused without a SUB.
  - Outcome: **not run**, including with/without barrier. Needs the later hosted Docker route.
- Non-live: `/legion/scratch/tmp/i8446/r4/plants/w6-nonlive-unflushed-sub.patch`.
  - Unified diff against this head's `packages/envoy/cmd/listener/relay_socket_test.go`.
  - Queues a stray other-session forwarding SUB after the local `NumSubscriptions` check and immediately before the unsubscribe/ping barrier. It registers unsubscribe cleanup and has no flush of its own.
  - Outcome: **not run**, with or without the plant. The requested non-race pod run would count as no catch even if it fails; the counted run remains the later race Job.

The plants are not applied to the repository. Patch applicability has not been exercised. A raw nats.go `Subscribe` also wakes its asynchronous flusher; absence of an explicit plant flush alone is not evidence that every barrierless run will let the plant slip. Main's live controls must measure that outcome rather than infer it.

## Checks and results

There are no compile, vet, test, gofmt or behavior-run outputs to paste. Main explicitly instructed: “Finish edits, then report; start no further compile/vet/test/formatter after any command already running. I will run final combined-head verification serially.” The commands below are the required checks handed back, **not commands run by this worker**.

Working directory for Go commands: `packages/envoy` in the combined workspace.

```sh
gofmt -l cmd/listener/relay_socket_live_test.go cmd/listener/relay_socket_test.go cmd/listener/relay_socket_fixture_test.go
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 go vet -p=1 ./cmd/listener/
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 go vet -p=1 -tags natslive ./cmd/listener/
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 go test -p=1 -c -o "$RUN/listener.test" ./cmd/listener/
```

For each exact non-live test name above and each dedicated-join top-level test, run once per invocation, serially under the same lock:

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 "$RUN/listener.test" -test.run '^EXACT_NAME$' -test.count=1 -test.v -test.parallel=2 -test.timeout=3m
```

Use a fresh `$RUN` from `mktemp -d`. Where a test needs database environment, set `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` to `$LEGION_TEST_PG_DSN`, not the sessions database. Socket tests still need the prescribed long `TMPDIR`/`GOTMPDIR` run; none was exercised here.

The changed wrong-subscription test is the normal-input and wrong-input exercise: an admitted own subscription, foreign-subject refusals, no-responders request, and refused receipt publish. It has not been executed by this worker.

## Verification left to Main / Jobs

All tests listed above remain unrun by this worker. No first-five subset was run because the later instruction stopped worker verification altogether.

### Non-live pod checks still required

- Gofmt, both vet commands and one non-race listener binary compile.
- Each non-live shared-reader caller listed above, plus:
  - `TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace`.
  - `TestARelaySocketWhoseWriteFailsIsDroppedAtOnce`.
  - `TestARelaySocketsPingGoesBetweenTheFragmentsOfAFrame`.
  - `TestARelaySocketsReplicaHoldsNoMoreThanItsBudget`.
- Wrong-subscription test once with the non-live plant and once without it. Plant failure must be attributable to the stray subscription/request, not setup.

### Builds Job

- Listener race compilation (not in this pod).
- Counted `-race` planted non-live wrong-subscription test, with its head pass.
- Every non-live caller above that Main does not run within the pod allowance, and the dedicated-join tests, by exact name. No worker timing evidence is available to shorten this list.

### Hosted Docker route, not a builds Job

- `TestARelaySocketRefusesAnotherSessionsSubjects` on the head and live plant, with the barrier and without it as W6 requires. Keep the hosted-run prints and `TESTCONTAINERS_RYUK_DISABLED=true`.
- The other `natslive` shared-reader callers listed above remain unrun here too; run on the route appropriate to their dependencies.

### W7 disposable controls owned by Main

Main took ownership of rebuilding and running all `cleanup-*` and `budget-observer-never` overlays, including the 584/unit/P584 head-derived copies. This worker did not change the controls tree.

The already-failed timeout text in the join table must replace old `gave up waiting for ...` expectations in the cleanup-never controls. The passing-body `budget-observer-never` expectation stays `gave up waiting for the byte-budget observer to stop`, since that arm still uses `testwait.Receive` before the test has failed.

Remake the head overlays from the final combined head with their hooks and plants for:

```text
cleanup-raw584read-early
cleanup-raw584read-never
cleanup-raw584stop-early
cleanup-raw584stop-never
cleanup-fragmentreader-early
cleanup-fragmentreader-never
cleanup-stalledsender-early
cleanup-stalledsender-never
budget-observer-never
584 head
unit-wrong-subscription planted-head base
P584-queue planted-head base
P584-upgrade planted-head base
P584-upgrade-refused planted-head base
```

Also remake any shared-reader `cleanup-*` controls the final manifest adds, using the fixture's shared reader hook anchors above. Fixed-tree bases keep their own hooked files. Each arm and base still needs its manifest exit/text checked through `forced-run.sh`; no prior run is carried as W7 evidence.

## Departures and uncertainty

- The later instruction transferred every acceptance check and the behavior/plant runs to Main. This report is implementation handoff, not a claim that acceptance has passed.
- The required controls rebuild/run is Main's explicit assignment, outside this worker's writable scope.
- The live test was not run because the brief says the pod lacks its required host Docker daemon.
- No named check was silently treated as passed or replaced by source inspection.
