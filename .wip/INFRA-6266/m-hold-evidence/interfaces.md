# Capacity hold baseline replay interfaces

Baseline: `5dd96109c02aa298ac93eeeeada36be58cadc953`.
`replay-baseline.sh` archives that commit into a private `mktemp -d` of `$TMPDIR`, overlays only the pipeline/model files and the draft test, and runs `TestCapacityHoldModelAgreesWithTheCode` by name.
It changes no production Go file except when its explicit `negative` mode applies `code-strict-priority.patch`.
The exact extracted tree is recorded in `baseline-tree.txt` or `negative-tree.txt`.

## Real rig and observations

The draft is a same-package `wakepace` test.
It reuses `newPaceClock`, `paceClock.Now`, `At`, `advance`, `late` and `waitingTimers` from the baseline's `pacer_test.go`.
All queue decisions come from real `Pacer.Join`, `turn`, `share`, `Place.Bind`, `Leave`, `Mark`, `Estimate`, `Before`, `Queue` and `Let`.
All reservations come from real `Limiter.Reserve`; the direct-limiter traces also cover rate zero and negative rate, burst one/two/zero/negative, a backward clock, idle refill and negative jitter.
The callback observer records only actual invocations made by production code, with their binding identities and Lets; it has no actual-side queue, timer, token, share or hold counter.

After each event, the adapter compares the real limiter's theoretical arrival time, interval and burst, real pacer queue membership and order, reserved-turn flag, pending moment, run (quotiented at three), total turns, place lifecycle/queue/joined count, Let, Estimate, Before, and callback observations.
The expected Estimate and Before values are observations computed by the Quint model itself in `queries`, not a second Go implementation of share or ahead.
A separate-pacer Before probe drives the public refusal directly.
Each trace uses the actual thirty-second clock grid, with the production `origin` shifted so model instant one is origin and model zero remains the unset sentinel.

## Event mapping

| Model input | Actual call |
| --- | --- |
| `first`, `second` | `Pacer.Join(First/Second)`. Slot allocation is just storage for the returned real pointer. |
| `bindN`, `rebindN`, `detachN` | `Place.Bind`, observer identity one, two, or nil. The synchronous Let and bool are compared immediately. |
| `leaveN`, `markN` | `Place.Leave`, `Place.Mark`; Mark's return value is compared immediately. |
| `tick` | `paceClock.advance(30*time.Second)`, firing each due timer in its moment/arming order. |
| `late` | `paceClock.late(2*time.Minute)`, firing due timers at the moved time and permitting their due-now successors. |
| `callbackN` | Observe one callback that production already invoked. Nothing is computed or run in place of the callback. This is the model's independent callback-scheduling observation. |
| `reserve` in the direct-limiter module | `Limiter.Reserve` with the trace's exact wall time and jitter. Compare release and theoretical arrival time after each call. |

The eleven pacer cases are `share`, `leave`, `bind`, `mark`, `jitter`, `empty`, `detach`, `reenter`, `late`, `gone` and `out`.
The six direct-limiter cases are `one`, `two`, `zero_burst`, `negative_burst`, `off` and `negative_rate`.
All use seed `0x626605`, one trace and one sample; pacer traces have twelve events and limiter traces eight.
Each case executes the published protocol's own events or its `reserve` decision, imported from the model.

## Missing interfaces, not behavioural passes

| Rule | Available baseline interface | Exact missing operation or observation | Owner and first permanent test |
| --- | --- | --- | --- |
| Three reports from two claims trips; last qualifying report extends; restart clears the hold | `Limiter`, `Pacer`, existing wake queues and timers | No `wakepace.Hold`, refusal input, end state, hold timer or restart hook. No substitute refusal adapter is installed. | p8, `TestTheHoldsStateTable`; `TestCapacityHoldModelAgreesWithTheCode` extends this draft once the API exists. |
| Each launch's running count reaches the hold once | Existing `supervise` claim generation and accepted activity | No `supervise.CapacityReports` sink, `capacityRefusals` field or per-launch capacity count. A same-package wakepace test cannot import supervise because supervise already imports wakepace. | p8, `TestEachNewCapacityRefusalOfAClaimReachesTheHoldOnce`, `TestTheActivityRouteTakesTheRefusalCount`. |
| Hold suppresses reservations, let-outs and estimates while preserving running work | Real `Pacer.Join`, `turn`, `Place.Estimate` | No way to install or report a provider capacity hold. Ignoring reports in an adapter and then claiming a release discrepancy would be a fabricated comparison. | p8, `TestTheHoldsStateTable`. |
| No waiting issue or owed first phase admitted, held count bounded by line, one pass at end | Real `Admission.promoteHolds`, pause read and existing fact intake | No admission hold reader, held-admission count, `CapacityHoldEnded` fact or `passFact` case. The wakepace rig is not the admission database rig. | p8, `TestACapacityHoldAdmitsNothingAndCountsWhatItHolds`, `TestTheEndOfAHoldRunsAnAdmissionPass`. |
| Controller and person-facing request bypass hold | Existing `gatePaces` and `exemptWake` in supervise | The existing identity/request exemptions are outside this package, and the provider hold to test against does not exist yet. | p8, `TestTheHoldsStateTable`; whole-daemon `TestACapacityHoldStopsLaunchesAndAdmissionsAndEndsWithNoBurst`. |
| One start and end log line; state shows cause and held counts | Existing daemon state route and log rig | No capacity-hold state fields, cause, count or log hooks. | p8, `TestTheStateGivesTheHoldItsCauseAndItsCounts`, `TestAHoldLogsOneLineAtItsStartAndOneAtItsEnd`. |
| Host retries each count once and report within five seconds | pi-legion host events; Claude bridge stream parser | Not a Go pacer operation. No invented model host parses fixture output. | p8 c-pace (1), including `TestTheBridgeReportsEachCapacityRetryOnce`. |

These gaps do not narrow the model's properties.
They cannot be counted as replay agreement or as an unexpected baseline defect.
Every hold difference is already a requirement of p8; no fixing Go edit is authorized in this model workspace.
The observed replay verdicts and any reachable behavioral differences are recorded verbatim in `baseline-replay.log`.

## Negative control

`faults/code-strict-priority.patch` changes production `share` to strict First priority.
`bash replay-baseline.sh WORKSPACE negative` applies it in a fresh archive and runs only the named replay's `share` subtest.
The first disagreement must concern Second's fourth turn or its equivalent queue-order estimate before that turn, not a compile error, missing model or missing tool.
The exit code and first disagreement are in `negative-replay.log`.
