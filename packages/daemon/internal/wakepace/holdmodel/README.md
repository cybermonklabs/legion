# Capacity refusals, pacing and admission

This Quint model states INFRA-6266 R5 (spec v11, approved plan v50), including INFRA-5802 v2 R3 and R4 as R5 replaces them.
Plan v50's **Part 8** replaces the older detailed p8 items 1 and 3: reports contain dated refusal entries, and the hold judges every qualifying minute of those dates, in any arrival order.
The approval records plan SHA-256 `855d45ffc8effe2511913465e717a4dc95521b879dae980fb23e4a4177345bc6`.
It does not retain the older count-plus-last-time reconstruction or receipt-relative lease.

The model covers the existing limiter, two-queue pacer and place operations; p8's report sink and capacity hold; and the capacity decisions at admission and entry-work boundaries.
A pacer's `held` is one reserved timer turn, not provider capacity.
The capacity hold has its own dated reports, end, outstanding end timers and applied-end marker.
`aReleasedPlaceKeepsItsLet` proves a pacer record frame condition, **not** preservation of a physical process or its turn.
The physical process/turn frame belongs to m-claim v4, m-pod and c-pace-live.

## Run it

From the repository root, with the pinned Quint tools installed:

```sh
go -C tools run ./models/cmd/models validate
go -C tools run ./models/cmd/models run m-hold --depth ci --property aThirdReportFromASecondClaimTrips --stage typecheck --stage test --jobs 1
go -C tools run ./models/cmd/models run m-hold --depth sim --seed 0x626605 --samples 1000 --steps 11 --jobs 1
```

The witness filter applies only to the stage-only typecheck/test command.
It does not filter the named tests or change any fault's stages.
Without the filter, the runner reports unselected exhaustive faults as `NOTRUN` and exits three, even if typecheck and the tests pass.
TLC and exhaustive timing belong in `formal-models` or a build Job, not an issue pod.
A sample that finds no violation is not an exhaustive proof.

## Files, state and inputs

| File | Purpose |
| --- | --- |
| `protocol.qnt` | Whole limiter/pacer/place decisions, dated report and high-water decisions, hold/timer decisions, admission and entry permission fragments, independent monitors and fault selector. |
| `hold.qnt` | Scheduler, hold properties, named witnesses and the original 28 named test bodies. |
| `regressions.qnt` | 37 review regressions, including the four parent counterexamples, six arrival orders, overflow, delayed timers, exemptions and entry-route classes. |
| `scenarios.qnt` | Row zero offers every enabled event and every saved report payload; fixed rows reach the cases that sampling can otherwise miss. |
| `ci.qnt` | Explicit action/property exports, two places and claims, two launches, nine generated refusal numbers and eleven events. It imports rather than duplicates the named runs. |
| `deep.qnt` | The same properties and decisions at twenty-four events. |
| `faults/*.patch` | 38 model faults and one real Go share fault. |

At least half the samples select unrestricted row zero.
Every scripted row is also possible there; scripts do not replace exhaustive interleavings.
Simulation and exhaustive checking use the same effective entry at each depth.

One model tick is thirty seconds.
The positive rate is one wake per minute (interval two ticks), the refusal minute is two ticks, and the lease four.
The generated jitter is zero or one tick, inside `[0, interval)`.
`Reserve` also retains the defensive negative-jitter clamp, tested outside that normal generator range.
Times are wall-clock instants, as production's `Round(0)` makes them; instant one is the initial clock and zero is the unset sentinel.
The finite grid covers equality and strict inequalities at the minute and lease boundaries, not nanosecond rounding at arbitrary rates.

Each place contains its lifecycle state, queue, joined-turn count, release time and turns, bound callback identity, and a witness tag recording that it actually waited in capacity.
The two place slots are allocations of new identities when reused, never mutation of a production pointer already handed out.
Waiting slots and unconsumed release obligations cannot be reused.
Callback identities one and two distinguish replacement; zero is `Bind(nil)`.
Callbacks are separately observed after a turn arms its successor, outside the pacer lock.
An unconsumed callback release is not called a running role.

### Dated report payloads: approved v50

The environment's host state supplies each launch's cumulative count and refusal history.
A report is an actual immutable payload: generation, cumulative count and a newest-first list of at most eight entries, each with its launch-local number and monotonic age in milliseconds.
Generated ages are exact multiples of 30000 ms on this time grid.
The receiver dates an entry as `receipt - ageMs/30000` ticks.
An omitted cumulative increment gives the hold **nothing**; no date is inferred from another entry.

Payload snapshots are retained separately from current host state, so row zero can deliver an earlier count or launch after a newer one.
The generation-fenced claim boundary rejects a payload from a launch other than the current one.
For the current launch, the sink compares every listed entry with the **pre-batch** highest number delivered, filters entries older than sixty seconds, delivers every remaining unseen entry, and only then advances the mark to the highest number actually delivered.
The independent monitor checks the reporting claim's own mark as well as every other claim's mark and each sink call, field by field.
An empty list with cumulative count 99 still delivers none and advances no mark.

The model keeps one current-launch mark per claim, rather than past-launch marks that generation fencing makes unreadable.
A restart drops those in-memory marks and the hold's report history.
A new report can therefore deliver every still-recent listed entry once in that new memory epoch, with each entry's own date.
An all-stale report after restart delivers none.
This is not the old behavior of replaying an entire cumulative count at its last refusal's time.

At each newly delivered refusal, the hold considers every sixty-second span of recorded dates that contains it.
Three entries from at least two claims meet the trip.
The applicable end is two minutes after the newest date in such a span; the greatest applicable end wins and cannot shorten an existing lease.
This is v50's replacement for the older p8 item 3 reading of R5 as two minutes after a qualifying report's receipt.
The closed minute includes an entry exactly sixty seconds old.

The hold retains delivered dates for two minutes, not only the last receipt-relative minute.
A new listed date is at least `receipt - 60s`; a qualifying span containing it can need an earlier stored date as old as `receipt - 120s`.
The seven-event delayed-refusal regression demonstrates this case.
No future entry on a monotonic clock can need a stored date older than that.
The payload bound of eight is exercised by nine same-claim refusals plus the other claim's refusal; the retained eight still decide the trip, and the omitted number is never fabricated.

### Reservations, clock movement and timers

The limiter keeps interval, normalized burst and theoretical arrival time.
Its arithmetic matches `wakepace.Limiter.Reserve`: idle/refilled releases have no jitter, and a paced release pushes its charged arrival by its jitter.
The spacing monitor remembers whether the earlier reservation was itself paced.
It requires paced-to-paced spacing only in that case; an immediate release after partial burst refill may correctly be followed by a paced release less than one interval later.
The separate reservation-budget monitor preserves the burst bound.
Both histories begin a new epoch when an unused pre-hold reservation is discarded at the hold's end, and at restart.
No limiter transition was changed to satisfy a false monitor.

`tick` advances one tick and services timers on time; `late` advances four ticks and services them late.
`elapse` advances four ticks **without** servicing timers, exposing the expired-but-unapplied window.
`service` runs timers already due at the current clock.
A Join, new-work pass, entry decision or report in that window settles the expired lease before its own decision.
That preparation has its own before/after monitor pass and reservation epoch, then the caller is checked independently; their observable effects are combined for the trace.
A discarded pending timer remains observable but cannot release the new epoch's token.
Estimates in the expired window project from the lease's end and the current clock, rather than reusing the old pending turn or assuming a refilled burst.

Every changed lease end leaves its original end timer armed.
An old timer removes only itself and cannot end an extended lease.
A timer service drains the already-armed end and stale callbacks plus enough pacing turns for both places; it does not replace an arbitrarily long timer queue with a single slot.
The hold end leaves one token at its end, preserving time accrued **after** the end when a callback is late.
The reproduced late-end example releases first at six and reserves the next at seven, not two at six.
New-work effects have their own time, kind and count, so a promotion during a clock move cannot hide behind an end that occurs later in the same move.

### Gate, handoff and restart boundaries

`gate` states the branch order of `supervise.reserveWake`: project pause first, then exempt/controller/pacing-off return, then place allocation.
Its output records an invocation of the caller's `run` callback, not a process id.
An ordinary `worker` launch allocates a place and waits in a capacity hold while controller and person-facing requests proceed without a place.
A person's exemption does not overrule a project pause; the controller's existing exception remains separate.
The raw `first` and `second` events are Pacer API calls, also used by callers that reserve before binding; they are not a claim that a paused launch bypasses its supervise gate.

A release whose callback has not been consumed is kept in `owedReleases` across restart and rejoined by the abstract boot boundary.
The old callback and timers are dropped, but the obligation is not.
A later callback observation or a synchronous Bind returning its Let transfers responsibility to the claim protocol.
That handoff does **not** prove the process has started.
After the handoff, m-claim's durable owed-work/start state owns recovery; before it, this model checks that restart retains the obligation.
The bounded boot order is First before Second and preserves each represented waiting queue; the store's full cross-issue rank/timestamp selection remains a daemon boot integration boundary.
The permanent p8 replay and c-pace-live must cover the crash windows on both sides of the claim/store handoff, with m-claim's restart checks.

## Source and admission-route map

| Decision | Source and scope |
| --- | --- |
| `fresh`, `clampBurst`, `reserve` | `wakepace.New`, `Interval`, `Reserve`, including nonpositive rate, burst normalization, idle refill, jitter and its clamp, arrival push and reservation-time charge (`wakepace.go:60-123`). |
| `join`, `enqueue`, `letOut` | `Pacer.Join`, `wait`, `letOut`: immediate release, busy queues, existing pending turn, new timer and joined turns. |
| `turn`, `share`, `order`, `ahead` | `Pacer.turn`, `share`, `head`, `ahead`: empty turns, First-only runs, Second-only queue, the 3-in-4 share, late timers and one turn per token. |
| `bind`, `callback`, `leave`, `mark` | Every branch of `Place.Bind`, `remove`, `Leave`, `Mark`: nil/replacement, already released/gone, callbacks outside the lock, persistent pending token and back-of-First marking. |
| `estimate`, `before` | `Estimate`, `Before`, `Queue`, `Let`, plus p8's capacity-aware estimate and the expired-timer window. |
| `report`, `returnBatch`, `addRefusal` | Approved v50 `CapacityReports` and `Hold` target decisions; these APIs do not exist at the historical baseline. |
| `gate` | `supervise.reserveWake` (`wake.go:306-335`), `gatePaces` (`341-342`) and `exemptWake` (`1052-1062`). |

The following are **four different admission routes**, not four equivalent pause checks:

| Route | Capacity classification and model fragment | Required p8 test-table cases |
| --- | --- | --- |
| `promoteHolds` (`admit.go:2844` onward) | New waiting issues and newly owed first phases are held. `admission` models the new-work permission and `min(waiting, free)` count, not the rest of rank/lifecycle/repair. | `TestACapacityHoldAdmitsNothingAndCountsWhatItHolds`: waiting issue; owed first-phase candidate; held count below free slots; cap below waiting count. `TestTheEndOfAHoldRunsAnAdmissionPass`: both candidate classes revisited once. |
| `SettleFact` (`491-510`) and `restoreOwedSlots` (`2740` onward) | Engine settlement and accounting for a live approval are not automatically new admission. Restoration can grant outside the cap and clear an owed mark for already admitted work. `settle-existing` checks that capacity alone does not block that accounting; any genuinely new first-entry permission still takes the new-work gate. | The same p8 admission table: existing-approval restoration permitted; a new first entry remains held. Database grants, approval bindings and settlement transactions must be driven through this real route. |
| `OwesEntryWork` (`4377` onward) | A query, not a start. The shared selection can find both a new first entry and continuing work; a capacity-held first entry alone must not request a hot polling loop. Existing continuation remains discoverable. `query-entry` states these alternatives. | Admission table: only held new work returns no runnable work; existing continuation remains owed; mixed selection still requests the useful continuation. |
| `convergeEntries` (`4912` onward), `resumeSlottedWorkers` (`4850`), `owedEntryRoles` (`4486`) | Convergence promotes no issue. It can raise/resend an architect start or send an owed phase entry. New first-entry work is held, but continuing an already-started entry and controller stall notices are not blanket-paused by capacity. `converge-new` and `converge-existing` distinguish those classes. Process relaunches still take the pacer independently. | Admission table: first architect entry held; first worker entry held; architect resend/worker continuation permitted for already-started work; controller notice permitted. End table: held first entries revisited. |

These are required integration cases within the approved p8 tests, not tests already run against Go by this model part.
The model does not claim to implement those entire database functions: candidate classification, slot ownership, phase records, lifecycle/rank, transaction failures, grants outside the cap, notices and selection/query plumbing remain the real p8 admission/daemon tests' boundary.
A capacity hold is not copied blindly to every project-pause return.
A project pause retains its own broader rule, including holding continuing entry work.

## Requirement map

| Requirement | Property or explicit boundary |
| --- | --- |
| R5: each 429/529, including a host retry, reported promptly | Host/stream parsing remains outside Go; c-pace (1), pi-legion's fixtures and `TestTheBridgeReportsEachCapacityRetryOnce`, p8. The model takes the v50 payload, not a simulated parser. |
| v50: each listed recent numbered refusal reaches the hold once with its own date; no omitted increment invented | `eachRefusalReachesTheHoldOnce`; complete own/other high-water frame, actual delayed/reordered payloads, launch fencing and pre-batch comparison. |
| v50: bounded newest-first list with monotonic ages | `theReportListKeepsItsBoundAndNumbers`; nine-entry overflow and count-with-empty-list cases. |
| R5/v50: three refusals from two claims in any qualifying dated minute | `threeFromTwoStartsAHold`, `oneClaimStartsNoHold`; both constructed histories and all six orders at Hold's entry. |
| R5/v50: latest applicable end, two minutes after the newest date | `theHoldEndsTwoMinutesAfterItsLastTripMinute`; newest-span selection, older-last arrival, two-window history, delayed/current/stale timers and lazy settlement. |
| R5 / INFRA-5802 R3: no paced launch, plugin-refresh or catch-up reserved/released during the hold | `noPacedWakeInAHold`; all lanes meet the same whole Pacer protocol. |
| R5 / INFRA-5802 R3: no new issue or first phase, including clock-driven work | `noAdmissionInAHold`, `entryWorkDistinguishesCapacityFromPause`; timestamped issue/first-entry effects and the four-route classification above. |
| R5: controller and person remain exempt | `theControllerIsNotHeld`; actual run-callback decision versus ordinary place allocation, with pause checked separately. |
| R5: a running role keeps its process and turn | Physical frame condition is m-claim v4/m-pod and c-pace-live. This model proves only `aReleasedPlaceKeepsItsLet`; a release, pending callback or handoff is not called a running process. |
| R5: end is no burst | `noBurstAtTheEnd`; count includes every post-end wake, and its witness counts only places tagged while actually held. |
| R5: no reports preserves existing pacing; rate zero starts no hold | `limiterKeepsItsBurstAndIdleRules`, `rateZeroStartsNoHold`, whole Pacer rules and the historical real-code replay. The rate-zero witness includes capacity reports. |
| R5: restart clears only memory; fresh reports can trip again | `restartEndsTheInMemoryHold`; listed recent dates re-enter once, all-stale reports add nothing, and unconsumed release obligations survive. |
| R5 / p8: exactly one admission pass at end | `theEndRunsOneAdmissionPass`; end event, not the persistent ended flag, binds the admission witness. Owed first entry is revisited too. |
| R5 / INFRA-5802 R4 as replaced: one start and end line; state cause and held counts | `oneLineAtItsStartAndOneAtItsEnd`, `stateGivesTheHoldItsCauseAndCounts`. JSON/CLI grammar and contract bands belong to p8's named API/daemon tests. A process restart emits no graceful end line. |
| INFRA-5802 v2 R1/R2 and gateway-only R4 text | Replaced by R5 and v50: no gateway poll, wildcard team, gateway `open` event or poll-failure run exists in this input. |
| R9 | Each property has a named witness and rule faults; independent counterexamples are preserved as named tests. Exhaustive proof and the completed different-family acceptance remain integration checks. |

## Properties, witnesses and faults

A model patch changes `FAULT`, never a monitor or a witness.
All faults retain CI and deep selection; no simulate-only binding hides a fault from exhaustive checking.

| Hold | Named witness | Faults |
| --- | --- | --- |
| `threeFromTwoStartsAHold` | `aThirdReportFromASecondClaimTrips` | `two-reports-trip`, `arrival-order-window`, `drop-older-span` |
| `noPacedWakeInAHold` | `aPendingTurnIsHeld` | `release-in-hold` |
| `noAdmissionInAHold` | `anIssueWaitsInTheHold` | `admit-in-hold`, `move-admits-in-hold` |
| `theHoldEndsTwoMinutesAfterItsLastTripMinute` | `aLaterTripMovesTheEnd` | `do-not-extend`, `receipt-time-lease`, `earliest-span-wins`, `stale-end-ends-lease`, `lazy-end-ignored` |
| `noBurstAtTheEnd` | `twoHeldWakesLeaveAtThePace` | `refill-at-end` |
| `oneClaimStartsNoHold` | `threeOfOneClaimDoNotTrip` | `one-claim-trips` |
| `rateZeroStartsNoHold` | `pacingOffLetsAWakeOut` | `hold-at-rate-zero` |
| `theControllerIsNotHeld` | `aControllerAndAPersonPassTheHold` | `hold-exempt` |
| `eachRefusalReachesTheHoldOnce` | `aRepeatedCountAddsNothing` | `redeliver-count`, `older-lowers-seen`, `seen-not-advanced`, `sequential-batch-mark` |
| `aReleasedPlaceKeepsItsLet` | `aReleasedPlaceSurvivesTheTrip` | `recall-released-place` |
| `eachTurnTakesItsShare` | `secondTakesTheFourthTurn` | `strict-priority` |
| `aWaitingPlaceHasNoToken` | `aLeftTurnGoesToANewJoin` | `join-draws-a-token` |
| `leaveGivesUpOnlyAWaitingPlace` | `aGonePlaceRefusesBind` | `leave-keeps-place` |
| `bindAndReleaseKeepTheirContract` | `theReplacementCallbackRuns` | `callback-twice` |
| `markMovesToTheBackAndKeepsItsWait` | `aMarkKeepsItsJoinedTurn` | `mark-to-front` |
| `theLimiterChargesItsJitter` | `aJitteredReservationPushesTheNext` | `jitter-not-charged` |
| `estimatesAndBeforeCountTheHold` | `aWaitingEstimateIncludesTheHold` | `estimate-ignores-hold` |
| `restartEndsTheInMemoryHold` | `reportsTripAgainAfterARestart` | `restart-keeps-hold`, `restart-loses-release` |
| `oneLineAtItsStartAndOneAtItsEnd` | `theHoldLogsItsEndOnce` | `log-every-trip` |
| `stateGivesTheHoldItsCauseAndCounts` | `theHeldAdmissionCountIsBoundedByTheLine` | `count-free-not-waiting`, `state-hides-hold` |
| `theEndRunsOneAdmissionPass` | `theEndAdmitsTheWaitingIssue` | `end-no-pass` |
| `limiterKeepsItsBurstAndIdleRules` | `aClampedBurstPacesTheSecondJoin` | `bad-burst`, `uncharged-reserve` |
| `entryWorkDistinguishesCapacityFromPause` | `anExistingEntryContinuesDuringAHold`, `anOwedFirstEntryWaitsDuringAHold` | `converge-in-hold`, `hold-continuing-entry` |
| `theReportListKeepsItsBoundAndNumbers` | `anOverflowingHistoryKeepsEightRecentEntries` | `unbounded-report-list` |

## Smallest sizes

Counts exclude init and distinguish a property's nontrivial case from its witness predicate.
A time move is one input; a late move can skip four ticks but does not cut out the on-time interleavings.
Direct payload/Hold function tables also test complete boundary inputs without pretending the TypeScript host was modelled.

| Case | Property case | Named witness | Bounds needed |
| --- | --- | --- | --- |
| Three from two trips; one claim alone does not | 3 | 3; 3 | Two claims, one launch, A numbers 1/2. |
| Real reserved turn fires held with two waiting places | 4 for a held Join | 8 | Two places, positive rate; pending timer existed. |
| New admission held | 4 | 5 for `anIssueWaitsInTheHold`; 4 for held-count witness | One waiting candidate, two free slots; explicit pass adds an event. |
| Later qualifying span extends; nonqualifying one does not | 5; 7 | 5 | One clock tick; second claim number 2. |
| Idle hold does not refill burst | 6 | 7 with a late second turn; 8 on time | Two places tagged while waiting in the hold, burst 2. |
| Pacing off despite a trip's reports | 3 | 4 | Rate zero, two claims and three delivered entries before the wake. |
| Controller/person gate versus an ordinary held launch | 4 per exemption | 6 combined | One ordinary waiting place, both exempt decisions. |
| Repeated count and high-water frame | 2; 3 for a batch jump | 3 | Count 2; old-generation case adds a second launch. |
| A released record survives a hold | 4 | 4 | One prior release; no process claim. |
| Fourth share goes to Second while First waits | 9 | 9 | Two slots, burst 2, three prior First releases. |
| Busy Join draws no token; Leave preserves pending | 3 | 6 for new Join taking the left turn | Two places, one reserved turn. |
| Leave/gone refusal; Bind after release | 3; 2 | 4; 7 for replacement callback | Two callback identities; two on-time ticks. |
| Mark goes behind First and keeps joined turns | 4 | 4 | Both waiting slots occupied. |
| Jitter pushes the next charged arrival | 7 | 7 | Burst 2, jitter 1 then 0, two consecutive paced reservations. |
| Partial refill monitor; discarded pre-hold reservation | 4; 6 late or 9 on time | Named regressions | Burst 2 for refill; burst 1/jitter 1 for discarded token. |
| Hold-aware estimate; expired-before-timer Join | 4; 6 | 4 for estimate | `elapse` exposes the expiry window; later `service` proves no repeat. |
| Stale end timer after extension | 8 | Named regression | Two outstanding lease ends, old 5 and current 6. |
| Restart clears hold; reports trip again | 4 | 6 | Two claims, recent listed dates, fresh memory marks. |
| Pending callback retained at restart; handoff | 6; 7 | Named regressions | One bound waiting place, released but not consumed. |
| Start/end log and single end pass | 4 | 4 for log; 5 for waiting admission | An end line in this event, not just an ended state. |
| Burst normalization | 0 for constructor | 2 | Raw burst 0 or negative retained in ghost state. |
| New first entry versus existing continuation | 5 | 5 for either class | One corresponding durable owed flag. Query/accounting/mixed route table fits ten events. |
| Nine-refusal list overflow remains decisive | 9 for list bound | 11 | Other claim first, nine silent same-claim refusals, one report retaining numbers 9 through 2. |
| v50 constructed histories and six Hold arrival orders | Three dated sink inputs; three whole-payload events including clock positioning | Named tables | Two claims, A numbers 1/2, dates 90s/120s versus 0s/120s. |
| Maximum dated span; two-window cache | 8; 7 | Named regressions | Dates at three adjacent ticks; an older arriving date completes the span. |

Thus CI keeps eleven events and generated refusal numbers through nine; overflow's decisive witness sets those bounds.
Deep keeps every property and expands to twenty-four events.
There is no scripts-only exhaustive search, fairness shortcut or dropped fault.
The constructor, bad-jitter clamp, same-place/other-pacer Before, no-op mutations and empty timers also have named tests.
The full CI job's exhaustive time has not been measured in this pod; plan rule 12 keeps R9's smallest bounds if they exceed five minutes and requires the off-pod measurement.

## Findings at 5dd96109

Baseline: `5dd96109c02aa298ac93eeeeada36be58cadc953`.
The draft drives the production `Limiter` and `Pacer` on `pacer_test.go`'s `paceClock` and compares real arrival time, queues, pending turn, run/turn counters, places, estimates, order queries and observed callbacks after each event.
It implements no actual-side limiter or hold counters.
The repaired draft also rejects a model's broken monitor before comparing Go, adds the four-event partial-refill case, and samples unrestricted no-hold Pacer API traces.
The late/expired/stale **hold** tests cannot run against an invented baseline API; they run as Quint regressions until p8 supplies that API.

Historical evidence from the first version remains in `m-hold-evidence` beside the batch briefs.
It passed eleven Pacer and six direct-Limiter controls and caught the real-code strict-priority fault, but that did **not** establish correctness of its hold monitors.
The independent reading found the false monitors described below, and their passing fixed-seed sample is not treated as acceptance.
The repaired draft, commands and new outputs are under `m-hold-evidence/v2`.
The final script uses a fresh archive, its own `GOWORK`, `go test -trimpath -count=1`, the exact replay name and the real-code negative control.
No repaired Go replay result is claimed before that script runs.

The baseline has no `wakepace.Hold`, v50 `capacityRefusals` sink, `CapacityHoldEnded` fact, admission capacity reader, hold state view or hold log hooks.
These are interface gaps owned by p8, not compile failures counted as behavioral findings and not replay passes.
The permanent `TestCapacityHoldModelAgreesWithTheCode` belongs to p8.
Its other named tests are `TestTheHoldsStateTable`, `TestEachNewCapacityRefusalOfAClaimReachesTheHoldOnce`, `TestACapacityHoldAdmitsNothingAndCountsWhatItHolds`, `TestTheEndOfAHoldRunsAnAdmissionPass`, `TestTheStateGivesTheHoldItsCauseAndItsCounts`, `TestAHoldLogsOneLineAtItsStartAndOneAtItsEnd`, and c-pace-live's `TestACapacityHoldStopsLaunchesAndAdmissionsAndEndsWithNoBurst`.
No unexpected production-limiter defect is established by the false-monitor counterexamples.
`faults/code-strict-priority.patch` remains the real-code negative control, bound to p8's permanent replay rather than a nonexistent Go manifest property in this model part.

Evidence branch: `legion/INFRA-6266-at-5dd96109-m-hold`.
Publication and its actual commit are recorded by the integration owner before publication; an absent commit is not a model pass.

## Second reader

Anthropic Claude reviewed the OpenAI-written first version and returned blockers.
The session reported Claude Opus 5.5 and then Sonnet 5.5 after fallback.
The integration owner reproduced the original late-end failure, the partial-refill failure and the discarded-token failure in Quint; these are observations, not unconfirmed hand calculations.
The parent supplied two immutable files with four tests, which the repaired protocol passes without changing either test file.

| Finding | Repair and source evidence |
| --- | --- |
| P1.1: false paced spacing after partial burst refill | `previousPaced` gates the paced-to-paced bound; independent burst budget remains. Production `Reserve` arithmetic (`wakepace.go:85-122`) is unchanged. `partialBurstRefillTest` and both immutable files. |
| P1.2: ghost charged a discarded pre-hold token | Reset spacing and budget history at the actual end epoch and restart, including lazy preparation. `discardedPreHoldTokenLateTest`, `discardedPreHoldTokenOnTimeTest`, late/on-time end controls. |
| P2.3: current-state reports, identity old report and unchecked own mark | Actual saved `Packet` inputs, current-generation fence, independent own/other mark expectation and exact dated sink calls. `older-lowers-seen`, `seen-not-advanced`, `sequential-batch-mark`; reordered-count and generation regressions. |
| P2.4: exemption was just a flag | Whole gate decision order and run-callback/place-allocation effects, with an ordinary waiting launch in the combined witness. `hold-exempt` now faults the capacity check before exemptions. |
| P2.5: physical-process overclaim | Renamed property/witness/selectors to released-place records, removed the old names, and assigned physical frame to m-claim v4/m-pod/c-pace-live. |
| P2.6: witnesses did not read their named cases | Raw burst retained; actual held-place tags counted; reports required at rate zero; one-claim witness requires positive pacing and no other claim; end admission requires this event's end line. Property/witness minimum rows split. |
| P2.7: count/last-time information loss and restart over-count | Approved v50 packet/list/dating/span contract replaces it. Both constructed histories, all six orders, stale-after-restart, omitted increments and eight-entry overflow are tested. No timestamp is guessed. |
| P2.8: four admission routes were conflated | Four-route table above separates new work, continuation, accounting and queries, states exact exclusions and names p8's required real-route cases. New entry permission property and two faults. |
| P3: time-move admission missed | Every new-work effect is dated and checked, including effects before a later end in the same clock move. `move-admits-in-hold`. |
| P3: expired-but-unapplied window absent | Separate `elapse`/`service`, projected estimates, independently monitored lazy end before Join/new work/report. `lazy-end-ignored`; expiry regressions. |
| P3: stale extension timer absent | All outstanding end deadlines retained; old callback cannot end the new lease. `stale-end-ends-lease`. |
| P3: pending callback called already running and lost at restart | Explicit owed release boundary and recovery, plus callback/Bind transfer to the claim protocol. `restart-loses-release`; both handoff-side regressions. |
| P3: end reading and publication | v50's dated-span replacement is cited explicitly. Historical evidence and missing future interfaces remain honest; the integration owner records the eventual commit and reader disposition. |
| Duplicate named runs | Removed CI forwarding aliases; original 28 bodies and the CI import remain, as do action/invariant/observation exports. |

These are implementation dispositions, not an invented second-reader approval of the repair.
The integration owner records the actual next review and evidence commit.

## Other scope boundaries and local checks

Plugin stream parsing, five-second reporting cadence and monotonic-clock plumbing remain p8's plugin/bridge tests.
Project pause stop deadlines, claim lifecycle, carried-place grace, stale-plugin intent and physical starts remain their owning claim/pod protocols and Go rigs.
Operating-system timer goroutine independence and lock release remain `TestALateTurnReleasesEachPlaceOnATimerOfItsOwn` and `TestAReleaseMayJoinAndLeave`; the model represents separate callback observations and reentrant decisions.
Wall-clock rollback, arbitrary-rate nanosecond rounding, API/CLI formatting, contract-band compatibility, transaction failures and full database candidate selection are explicit integration boundaries, not additional simulated protocols.

m-claim owns lifecycle, durable owed work and physical process/turn frames; m-pod owns process-stop permission; m-delivery owns delivery/catch-up obligations; m-fold owns workflow facts that create admission candidates.
The lock fixture and Cipher airlock in the batch-base manifest share no capacity state.
INFRA-6366's role-epoch and ingest-fold rigs extend those owning protocols rather than copying the hold.

Repair development used the pinned Quint/Rust tools only: protocol typecheck passed; the four immutable parent tests passed unchanged; all original core traces and all 37 review regressions passed in one-sample named runs.
The core run was before duplicate forwarding aliases were removed and therefore printed 56 passes for 28 originals.
A short 100-sample development run found no broken monitor; it missed three witnesses, so it is not reported as the full witness/fault check.
No Go compile, Go replay, full final batch, Java/TLC, race build, Python port, state enumeration or session-store access was run for this repair without a grant.
The complete final reproduction script is `m-hold-evidence/v2/run-final.sh`; its output and before/after changed-input hashes are integration evidence, not results presumed here.

The original Quint implementation and this repair were authored by OpenAI GPT-6.1; initial source research also used Anthropic Claude Opus 5.5 before fallback.
