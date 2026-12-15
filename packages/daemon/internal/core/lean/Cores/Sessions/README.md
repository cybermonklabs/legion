# The sessions core's Lean copy

The sessions core (`internal/core/sessions`) is the daemon's pure step of agent sessions: which agents run, their starts, stops and relaunches, their pods and the park or replacement of a pod, and declared waits.
This directory holds its exact Lean copy, the copy's theorems, their planted faults, and the map from INFRA-6266's drafts to those theorems.
The Go is the truth: each Go function has a Lean function of the same name, and a difference the comparison finds is a copy bug unless the Go is wrong.

## Files

- `Types.lean`, `Codec.lean`, `RoundTrip.lean`: every struct and constant of `types.go`, `events.go` and `effects.go`, with fields in Go order and Go's zero values as defaults; their `Codec.Wire` and `Codec.Mark` instances; and the round trip the Go codec test runs.
  They follow the Go types field for field, as `leancopy/codec.go` does on the Go side.
- `Step.lean`: `step`, the copy of `sessions.Step`, one Lean function per Go function: expiry, the event's handler, the settle loop (operations, replacements, agent rules, the line, due waits), the facts, the alarm.
- `Link.lean`: the exports `cores_sessions_load`, `cores_sessions_step` and `cores_sessions_roundtrip`, which `internal/core/sessions/leancopy` links.
- `Properties.lean`: the statements, each over a step function, so the copy's proof and a planted fault's refutation state the same thing.
- `Proofs.lean` and `Proofs/`: the proofs over `step`, each ending in a `#guard_msgs in #print axioms` check that it rests only on `propext`, `Classical.choice` and `Quot.sound`.
- `Faults/`: one module per planted fault, each a step with a rule put back, a theorem `refutes : ¬ <statement>` proved by a concrete sequence with `decide +kernel`, and the unchanged step keeping the statement on the same sequence.
- `infra-6266-map.md`: INFRA-6532 R11's list, each property of INFRA-6266's claim, issue-pod and capacity-hold drafts and of its spec version 16 mapped to a theorem or the decision that removed it.

The Go side, in `internal/core/sessions`:

- `leancopy/`: the codec of every type (`codec.go`), random values (`values.go`), the event generator (`gen.go`), limits by seed (`limits.go`), `Compare`, which names the first event and field at which the Go step and the copy differ (`compare.go`), the link (`link.go`, tags `leancopy && cgo`) and the theorem tests (`lean_test.go`).
- `step_lean_test.go`: `TestStepAgreesWithLean` (40 fixed seeds of 400 events), `FuzzStepAgreesWithLean`, and `TestGeneratorReachesEveryInput`, which fails when the fixed seeds stop reaching an event kind, an effect kind, a process state, an operation phase, an operation that keeps a volume, or a `release_kept` that releases one.
- `cases_lean_test.go`: the fixed cases (the stall rows L7, L8 and L12, v-live-n3, and the kept-volume and other-volume cases of B9), compared with the copy, and the Go planted faults.
- `roundtrip_lean_test.go`: the round trip of every type through the copy, with a planted swap.
- `leancopy/speed_faults_lean_test.go`: checks both the short and ready-worker L7 and L12 refutations and their unchanged-step controls.
- The acceptance tests LEGION keeps beside its own tests: `late_admitted_lean_test.go`, `controller_want_lean_test.go`, `wait_subject_lean_test.go`, `other_volume_lean_test.go`, `older_manifest_lean_test.go`.

`entries/step-sessions.json` names the modules, the archive, the theorems with their tests and the faults that `ci-job-lean-cores` checks.

## Build and run it

```sh
cd packages/daemon/internal/core/lean
lake build Cores.Sessions.Step Cores.Sessions.Link Cores.Sessions.Properties Cores.Sessions.Proofs \
  Cores.Sessions.Faults.L7 Cores.Sessions.Faults.L8 Cores.Sessions.Faults.L12 Cores.Sessions.Faults.LateAdmitted \
  Cores.Sessions.Faults.B9EarlyRelease Cores.Sessions.Faults.B9SlotTooSoon Cores.Sessions.Faults.B9OtherVolume \
  Cores.Sessions.Faults.WaitOutlivesIssue Cores.Sessions.Faults.BlockedDeclareOpens
lake build Cores.Sessions.Link:archive
# set CGO_ENABLED, CGO_CFLAGS and CGO_LDFLAGS for Cores.Sessions.Link.a as ../../README.md says
cd ../../.. && go test -tags leancopy ./internal/core/sessions/...
go test -tags leancopy -run '^$' -fuzz '^FuzzStepAgreesWithLean$' -fuzztime 60s ./internal/core/sessions/
```

Without the tags the comparison and the theorem tests skip, and `go test ./internal/core/sessions/...` runs the Go tests alone.

## The theorems

| Theorem | What it states | Test | Faults that refute it |
| --- | --- | --- | --- |
| `c5_waits : C5Waits step` | The sessions core's part of C5: an `Open` comes only from a `wait_declared` with `For > 0` of a known agent whose wait id holds no `/` (kind `wait`, subject `<agent key>/<wait id>`, owned by the issue's architect, `Until` the declared end, the next episode), exactly one when no backlog or pause holds the agent, or from the return to the workflow or the resume of a withdrawn wait; the step's Opens take consecutive episodes after `lastEpisode`, and the next state's counter is past them all; a `Close` comes only at a work outcome of a stored wait or one opened in the same step, and a `Moot` only at a withdrawing event, named `core.Backlog`, `core.ProjectPause` or `core.RunEnd` (the wait's run ended, or its issue moved to closed). | `TestLean_c5_waits` | Go: `wait-owner-is-the-agent` |
| `no_idle_pod_stop : NoIdlePodStop step` | A `release_pod` comes only from a park or a replacement, a park only from a move to backlog, and a replacement only from a person's or the controller's ask or a drift the limits name. | `TestLean_no_idle_pod_stop` | `Faults/L7` (the idle release) |
| `relaunch_only_desired : RelaunchOnlyDesired step` | Each `start_session` names an agent that a want of an eligible reason wants, and no agent that was waiting before the event and is ahead of the started one in the line's order stays waiting, unless another agent holds its pod or the start bucket let only an exempt start through. | `TestLean_relaunch_only_desired`, and `TestLean_relaunch_started_wanted` for its first clause | `Faults/L12`: `owed_refutes` (a relaunch that owes nothing), `queue_refutes` (the second queue) |
| `slot_holders_justified : SlotHoldersJustified step` | The sessions core's part: an issue in backlog holds no allocation of its own, the only one kept for it being its park's until the release gives it back or that of an operation in flight that ends in a park; an admission of an issue outside the workflow is given back in the same step; and no start names an issue in backlog. | `TestLean_slot_holders_justified`, `TestLean_late_admission_returned`, `TestLean_backlog_starts_nothing`; the witness run `TestLean_restoring_justified`, `TestLean_only_then_admits` | `Faults/L8` (a suspension that keeps the slot), `Faults/LateAdmitted` (a late admission taken) |
| `kept_volume_kept : KeptVolumeKept step` | A `release_pod` of a volume comes only after a good save of that volume, in the step of that save, or on `release_kept` for the issue; and an operation that keeps its issue's volume, no live pod holding it, with work no good save of it covers, gives back no allocation it holds, its park keeping the allocation it held unless the move to backlog replaced it. | `TestLean_kept_volume_kept` | `Faults/B9EarlyRelease`, `Faults/B9SlotTooSoon`, `Faults/B9OtherVolume`; Go: `kept-volume-released`, `other-volume-released` |
| `no_wait_outlives_its_issue : NoWaitOutlivesItsIssue step` | At a move of an issue to closed, each wait of one of its agents with an open obligation is mooted by `core.RunEnd` in that step, and after the step no agent of the issue holds a wait. | `TestLean_no_wait_outlives_its_issue` | `Faults/WaitOutlivesIssue` (5208007d's rule) |
| `blocked_declare_opens_nothing : BlockedDeclareOpensNothing step` | A `wait_declared` while a backlog or a pause holds its agent emits no `Open` and stores the wait with episode 0; and a step emits an `Open` only at a `wait_declared`, at a move of an issue from backlog to the workflow, or at the resume. | `TestLean_blocked_declare_opens_nothing` | `Faults/BlockedDeclareOpens` (the declaration that opens at once) |
| `state_decode_encode`, `event_decode_encode`, `effect_decode_encode`, `limits_decode_encode` | Decoding undoes encoding for each value the step reads or writes. | `TestLean_<name>` | Go: the planted swap of `TestCodecAgreesWithLean_PlantedFault` and the dropped field of `TestCodecRoundTrip_PlantedFault` |

The planted faults in Lean:

| Module | The rule it puts back | Refutes |
| --- | --- | --- |
| `Faults/L7` | `IdleRelease`: the pod of an admitted issue whose agents are all quiet is released, a pending wait's reminder dying with it. | `NoIdlePodStop` |
| `Faults/L8` | `SuspendSource.Holds`: an issue moved to backlog keeps its admission and opens no park. | `SlotHoldersJustified` |
| `Faults/L12` | `displaced`: every agent a pod loss ended is launched again; `WakeQueue`: the line orders a displacement before rank. | `RelaunchOnlyDesired` |
| `Faults/LateAdmitted` | `admitted` with no test of the issue's status, so an answer that came after the move to backlog ends the park and keeps the new allocation. | `SlotHoldersJustified` |
| `Faults/B9EarlyRelease` | `recapture` with no kept volume: a fenced result that finds only a volume releases it. | `KeptVolumeKept` |
| `Faults/B9SlotTooSoon` | `recapture` that gives the park's allocation back while it keeps the volume. | `KeptVolumeKept` |
| `Faults/B9OtherVolume` | `recapture` whose cover is any good save, so a release that finds another volume no save covered releases it. | `KeptVolumeKept` |
| `Faults/WaitOutlivesIssue` | LEGION's 5208007d rule: only a move from backlog to closed drops the issue's withdrawn waits, with nothing emitted, and a move from the workflow leaves an open wait open. | `NoWaitOutlivesItsIssue` |
| `Faults/BlockedDeclareOpens` | `waitDeclared` before a93ed74d: a declared wait opens its obligation whatever holds its agent. | `BlockedDeclareOpensNothing` |

The Go planted faults are subtests of `TestStepAgreesWithLean_PlantedFault`, each a faulted Go step that must first differ from the copy at the event and field it names: `wait-owner-is-the-agent` (the wait's obligation owed by the waiting agent), `now-not-advanced` (the step forgets the event's time), `kept-volume-released` and `other-volume-released` (the two B9 rules before LEGION's fixes).

## Timers, retries, queues, caches and restarts

Every one lives in `State`, so the comparison checks it after each event and a restart keeps it.

- Timers:
  - `Agent.Deadline`: a launch's deadline to register (`RegisterBound` at the grant) and then to be ready (`ReadyBound` after `registered`), and a stop's deadline (`StopBound` at the stop, `StopRetry` after a refused stop); expiry acts on it in the order of `(time, kind, key)`.
  - `Agent.RetryAt`: when a down or failed agent may join the line again: the charged backoff (`LaunchBackoff`, doubled up to `LaunchBackoffDoublings` times, at most `LaunchBackoffMax`), `ProbeInterval` after an uncharged refusal, or the controller's retry after its failure (`ControllerRetryFirst`, doubled by `Agent.Retries`, at most `ControllerRetryMax`).
  - `Agent.OwedSince`: when a wanted agent that was not ready became owed work; from `RateExemptAfter` after it, the agent is exempt from the start bucket.
  - `PodHold.Until`: the end of a pod hold's loading (`PodLoadBound` after `spawned`) and settling (`PodLoadSettle` after `registered`); a starting hold has no bound.
  - `Op.DrainBy`: the end of an operation's draining (`DrainBound` after it opens).
  - `Wait.Until`: a declared wait's end, its obligation's `Until`, again at a re-open; `Wait.Due` says it came while the agent was not wanted.
  - `Agent.Conversation.Born` and `Agent.Ends`: the controller's session age and ends, against `ControllerSessionMaxAge` and `ControllerSessionEnds`.
  - `State.Alarm`: the next due time the step asked the runner for.
- Retries:
  - Launches: `Agent.Failures`, the failed launches within `LaunchWindow`, and `Agent.Deaths`, the deaths of a ready agent that owed work; at `LaunchFailureLimit` the agent fails with `Agent.Failure` and `FailureText`, and its owner is told once.
  - Stops: a refused stop is sent again at `Agent.Deadline` (`StopRetry`).
  - Operations: `Op.Attempts` and `Op.RetryAt` (`OpRetryFirst`, doubled by attempts, at most `OpRetryMax`); the operation sends its phase's effect again when no effect is in flight (`Op.Effect` 0) and `RetryAt` passed.
- Queues:
  - The line: an agent in `Proc` waiting, its join order `Agent.Line` taken from `State.LastSeq`, and `Agent.Recover`; the line is ordered by (rank, `Recover`, no step, `Line`, key) and passes the pod holds (`State.Holds`, one agent launch per pod) and the start bucket `State.RateTAT` (`RatePerMinute`, `RateBurst`).
  - Replacement openings: the bucket `State.ReplaceTAT` (`ReplacePerMinute`) and `ReplaceMaxOpen`, the issues taken by (rank, key).
  - `State.Pending`: each effect whose result the step waits for, `Begun` once an executor claimed it, `Cancel` once withdrawn after that.
- Caches:
  - `Agent.Told`: the facts last sent to the delivery core; a `facts` effect goes only when they change.
  - `Agent.Work`: the delivery core's last word about the agent's work (`Busy`, `Owes`, `Queued`, `Quiet`).
  - `Issue.Drift`: the drift kinds of the current pod, cleared when its UID changes, at a release and at a restore.
  - `Op.Manifest`: the working copies of the operation's last good save, which a restore reads.
- Restarts: `restart` changes nothing, since no field lives only in memory; the step's expiry, settle loop and alarm run as at every event.
  `inventory` after the daemon's restart ends each agent whose process is gone and stops each live process no agent holds.

## INFRA-6266's drafts and spec v16

`infra-6266-map.md` maps each of the 107 properties of the three drafts (claim 44, issue pod 38, capacity hold 25), each row of their README maps, and each requirement of INFRA-6266 spec version 16 to a theorem and its core, to the decision that removed it, or to a named gap, with the file and line or requirement id of each.
Its witnesses and named runs map as the properties they exercise.

- The sessions core's theorems carry these rows: `no_idle_pod_stop` (the gate, idle release, launch-replace and hung rows; spec R6, R7 d), `relaunch_only_desired` (displaced relaunch, restart relaunch, hung recovery), `slot_holders_justified` (the backlog save that keeps the slot, stranded claims), and `kept_volume_kept` (a replacement or park keeps unpushed work: `roundsReadWorkAndKeepDirtyDisks`, the R6 view of unpushed work, the update round's kept work).
  `c5_waits` has no draft property behind it, since no draft models `Open`, `Close` or `Moot`.
- Other cores' theorems carry the rest that a theorem carries: `deadline_met`, `obligation_kept`, `obligation_created` and `outage_item_holds` of the composed step, `no_start_for_ineligible` of the delivery core, `valid_report_advances` of the workflow core, `no_closed_parent_with_open_child` of the tree core.
- Decisions D1 to D9 (quoted in the map) remove the pause holds and their bound (D1, D7), the suspended state, the refresh wakes and the stale-plugin lane (D2), the held-time exclusions (D3), the undo of a definitive end (D6), the running-work hold (D8), the pacer's places, queues and jitter (D9), and the Quint models (D5).
- The draft clause a theorem replaces: claim `heldOrDisplacedEndChargesNothing` wants a wake for every displaced claim, and `relaunch_only_desired` starts only a desired session after a pod loss (INFRA-6532 L12).

The gaps, by kind:

- **Dropped**, no rule and no decision (23 properties): INFRA-6266 v16 R7's two new-session causes (`twoLikeExitsStartNew`, `loadMemoryKillStartsNew`, `memoryRecoveryIsAttributed`, `memoryRecoveryKeepsWorkAndSiblings`), R2's six-failure project run notice (`controllerToldOnceAtTheSixthInARun`), all of R5's capacity hold (`threeFromTwoStartsAHold`, `oneClaimStartsNoHold`, `noPacedWakeInAHold`, `noAdmissionInAHold`, `theHoldEndsTwoMinutesAfterItsLastTripMinute`, `noBurstAtTheEnd`, `rateZeroStartsNoHold`, `eachRefusalReachesTheHoldOnce`, `restartEndsTheInMemoryHold`, `oneLineAtItsStartAndOneAtItsEnd`, `stateGivesTheHoldItsCauseAndCounts`, `theEndRunsOneAdmissionPass`, `entryWorkDistinguishesCapacityFromPause`), and INFRA-5296's room wait with the round it held (`noRoundOpensWhileAPodWaitsForRoom`, `aRoundAtItsEndIsWithdrawnWhileAPodWaits`, `theWaitForRoomEndsAtThreeHours`, `roomHoldsAreDurableUnchargedAndExcludePause`, `aWithdrawnRoundCannotAffectTheNext`).
  The reason: the sessions design (version 3) has no rule for them, a search of it for each found none, and its §10 item 3 says no ruling covers the round changes; INFRA-6266 v16 still requires them.
- **Copy-only, changed** (4 properties): the design's rule holds and the copy computes it, with no theorem: a refused stop is retried (`aFinalStopRefusalIsNotRetried`), a fresh-session request is never refused (`freshSessionRefusesUnsafeProcesses`), every registration deadline is charged (`aDeadlineChargesOnlyAConnectedAgent`), and an uncharged boundary retry waits a fixed `ProbeInterval` (`transientRetryBackoff`).
- **Copy-only** (23 properties): the design keeps the rule, the copy computes it and the comparison checks it after each event, but no theorem states it: the uncharged and charged failures (`infraFailureChargesNothing`, `agentFailureCharged`, `loadMemoryKillIsTheAgents`, `oneDeathChargesOnce`, `permanentStartFailsAtOnce`, `permanentInfrastructureFailsAtOnce`, `registration4xxStopsAtOnce`, `terminalBudgetFailureStopsAfterRecord`, `readyAndFailureClearTheirCauses`, `deadlineStopRespectsItsWait`), the session to resume (`aReopenResumesItsSession`, `aMissingSessionStartsFresh`, `sessionStoreFailureKeepsItsSession`, `freshSessionTakenBetweenFailedLaunches`, `hungRecoveryKeepsEachSession`), one live launch (`NoDuplicateLiveGeneration`), the pod's sibling wait and drift (`aLaunchWaitsUnchargedForItsSibling`, `contentDriftDrainsWithoutOpeningARound`, `aRoundEndsAtTheEndItsAskNamed`), the start bucket (`limiterKeepsItsBurstAndIdleRules`), and the delivery core's notes (`outOfMemoryNoteOnlyInItsPodsFirstTurn`, `relaunchSentenceOnlyInTheFirstTurn`, `aRefusedPromptIsChargedAsToday`).
- **Outside** (17 properties): the mechanism lives in no core: the executor's failure records and hang diagnostics, the plugin's registration retry and report list, the intake's give-up, the launcher's binding and test services, the stream adapter's hellos, the drift reader, the gate's logs, the runner's commit order, and a legacy round's migration.
