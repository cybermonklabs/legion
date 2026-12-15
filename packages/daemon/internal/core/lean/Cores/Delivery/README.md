# `step-delivery`: the Lean copy of the delivery core

The exact copy of `packages/daemon/internal/core/delivery`: its types (`Types.lean`), their byte
encoding (`Codec.lean`), its step (`Step.lean`) and the exports the Go test binary links
(`Link.lean`). Its entry is `../../entries/step-delivery.json`; its owner issue is
dispatch://INFRA-6532.

`TestStepAgreesWithLean` in `internal/core/delivery` gives each event of a generated sequence to
`delivery.Step` and to the copy and compares the whole state and the whole effect list after each
event; `FuzzStepAgreesWithLean` runs the same comparison on the deep run's seeds.

## The mechanics of the core, and what holds each

| Mechanic | Where it lives |
| --- | --- |
| The turn bound of an accepted prompt | `Task.deadline` with `Limits.turnBound`, expiry order 6 |
| The result bound after a turn ended or a replayed start | `Task.deadline` with `Limits.resultBound`, expiry order 7 |
| The doubt a restart leaves on a task in flight | `Task.doubt` and its `deadline`, expiry order 8 |
| The stall bound of a turn that shows no step | `Session.lastStep` with `Limits.stallBounds` of the role, expiry order 10 |
| The controller's turn bound | `Session.turnAt` with `Limits.controllerTurnBound`, expiry order 11 |
| The provider-error retry ladder | `Task.providerErrors` and `Task.sendAt`, `ladder` over `Limits.providerRetryFirst` and `providerRetryMax` |
| The prompt budget before a replacement, and before the agent fails | `Session.promptFailures`, `Session.promptRetires`, `Limits.promptFailureLimit`, `promptRetireLimit` |
| The publish retry of a notice | `Notice.retryAt` with `Limits.publishRetry` |
| The probe interval after a refused prepare | `Task.sendAt` with `Limits.probeInterval` |
| The queue of a session's tasks | `State.tasks`, sorted by `(agent, seq)`; the send takes the lowest that is queued and due |
| The queue of notices to one route | `State.notices` in `seq` order; a waiting notice waits behind an earlier one of its route |
| The cache of what the sessions core told | `Session.known` and `Session.facts`; the core reads no other core's state |
| The cache of what the delivery core told the sessions core | `Session.told`, compared with `workOf` at the end of each step |
| The retry of an effect | the runner's lane; the core keeps `State.pending` with `begun` and `cancel` |
| The restart | the `restart` event: `activity`, `turnBy` and `seen` go, and a task in flight gains its doubt |
| The one timer of the core | `State.alarm` and the `alarm` effect; an obligation's own timer is the composed step's `work_point` |

## The properties of INFRA-6266's role-delivery draft

The draft is `tests/models/role-delivery/` on `legion/INFRA-6266-m-delivery` (`a011a7e9`). Each of
its holds maps to a theorem here, to another core's copy, or to the decision that replaced it.

| Draft hold | Where it goes now |
| --- | --- |
| `everyWaitingRowHasItsBoundAndAction` | The composed step's `obligation_created` (INFRA-6532 R7): a core opens, and the step holds the bound and the act. |
| `aBoundTellsOnce` | The composed step's notices (R14); a core tells no owner. |
| `aKeyedRowIsNotPolled` | `State.alarm`: the step asks for an event at its least deadline and polls nothing. |
| `pauseGateAndLineTimeIsNotCounted` | Replaced: a pause or a backlog moots the obligations of the issue, and the return opens new episodes (R7, C5). The design gate is gone. |
| `eachKindKeepsItsEnd` | The composed step's `obligation_kept`. |
| `hookPromptOnlyAfterItsPhaseStart` | Replaced with the sessions core's pod operations: no hook prompt exists. |
| `roleMessageWaitsForAWakeUnderWay` | Replaced: a notice to a recipient that is not reachable asks the sessions core for a session (`need`), and the notice waits in `State.notices`. |
| `onlyTheNewestGateMoveIsPublished`, `aGateMoveReachesItsReleasedHolder` | Removed with the design gate (the behaviour decided on 2026-12-12). |
| `aMessageWakesACheckRole` | The `need` effect and the sessions core's want of a session for a notice. |
| `aLeaveTellsOnlyARoleInATurn` | Removed with the linger; the tree core owns parent and child (L20). |
| `everyReviewReachesTheBranchHolderOrTheArchitect` | INFRA-6266's pull-request model owns review events; delivery routes the notice they make. |
| `aRefusalHoldsOnlyWhileItsHolderLives`, `aRefusedRoleSetSaysSo` | Envoy's own protocol: outside this core, which emits `publish` and reads its result. |
| `aFrameSettlesOnlyAfterItsStoreWrite` | The Oh My Pi plugin's protocol: outside this core. |
| `aStoreFailureIsToldOnceAfterAMinute`, `aBurstTellsTheControllerOnce` | The composed step's notices (R14). |
| `aHeldMessageReachesItsCurrentLaunch` | `Attempt.launch` and the void of an attempt whose launch ended (`downNotices`), with the fixed case of the comparison. |
| `aControllerNoticeReachesTheRegisteredController` | `route`: a notice to a blocked or unknown recipient goes to the controller. |
| `anUnseenEndKeepsItsDoublingRetry` | `ladder` and `Task.providerErrors`. |
| `aRetriedPublishIsStoredOnce` | `Attempt.n` and Envoy's dedupe key `<notice>#<attempt>`. |

## Theorems

| Theorem | Module | Fault that refutes it |
| --- | --- | --- |
| `send_not_held_by_other_claim` (L14) | `SendProofs.lean` | `Faults/L14.lean` (`refutes`, with `valid` on the unchanged copy) |
| `delivery_opens_shaped`: every Open is a deliver obligation under the deliver or start bound, or a notice obligation under the notice bound, with no `until`, and the Opens name the next episodes one after another | `C5Proofs.lean` | `Faults/OpenUnderNoticeBound.lean` |
| `delivery_close_at_outcome`: a Close only at a work outcome of an obligation the core held | `C5Proofs.lean` | `Faults/CloseAtWithdrawal.lean` |
| `delivery_moot_at_withdrawing`: a Moot only at a withdrawing event (`task_withdrawn`, `notice_withdrawn`, a block, an empty render), by its `core.Withdrawal` word, of an obligation the core held | `C5Proofs.lean` | `Faults/MootAtDown.lean` |
| `delivery_carried_only_at_show`: `notice_carried` only for a recipient's report that a turn showed the notice | `C5Proofs.lean` | `Faults/CarriedAtAcceptance.lean` (the L19 rule: Envoy's acceptance counted as told) |
| `delivery_work_point_keeps`: at a work point no Close and no Moot, and every obligation stays held | `C5Proofs.lean` | `Faults/CloseAtWorkPoint.lean` |
| `delivery_opens_at_trigger`: a qualifying `task_ready` opens its deliver obligation first, under the deliver bound when the agent's session is up and the start bound when not; a new non-telling `notice_ready` opens its notice obligation first; a telling or repeated `notice_ready` opens no notice obligation | `C5Triggers.lean` | `Faults/OpenNoTaskReady.lean` (a task owed only once sent) |
| `delivery_show_carries`: a show of the sent attempt by its recipient's launch emits `notice_carried`, whether or not Envoy has answered the publish | `C5Triggers.lean` | `Faults/ShowNeedsAcceptance.lean` (the rule before 4b10405e) |
| `delivery_carried_matches_attempt`: a carried notice was held and matches the shown attempt, recipient and launch | `C5Triggers.lean` | `Faults/ShownWrongAttempt.lean` |

The first five C5 theorems rest on one lemma, `step_ext`: the step from any state under any `Limits` only
appends effects, each allowed at its event given what the state held, the Opens naming the next
episodes, and every obligation the state held is kept by its key or ended by a Close, Moot or notice
carriage. Each function of the copy has its lemma, from the primitives up through every row of
`apply`, the expiry, the dispatch, `tellWork` and `updateAlarm`. Each fault module refutes its
theorem on a concrete case by `decide +kernel`, and its `valid` shows the unchanged copy keeping
the theorem at the same event, in the same build. The composed step's instance of these lemmas is
`Cores/Daemon/DeliveryC5.lean`.

What `send_not_held_by_other_claim` does not show: it constrains the state after each step (one of the agent's tasks is past the queue), not that the step emitted the send effect itself; a copy that marked a task sent without emitting its effect would pass it, and the comparison with the Go is what rules that out.

## The stalls of the spec's tables

| Row | Where it stands |
| --- | --- |
| L14, a task held behind another claim's turn or report | The rule is gone from the Go (`infra-3570/agents-w1`, `9b74e457`). `send_not_held_by_other_claim` (`SendProofs.lean`) holds for every state and `Limits`: after every step, an agent that may be sent to and holds a ready task has a send under way. Its rule fault `Faults/L14.lean` puts `adoptionHeld` back (a send held while another agent is in a turn or reports a background job) and refutes it on the witness sequence, while `valid` shows the unchanged copy sending there. The Go planted fault `TestStepAgreesWithLean_PlantedFault` still runs. |
| L19, a notice whose obligation leaves the state with no outcome | A matching `notice_shown` emits `notice_carried`; the carriage comparison tests the removed obligation and effect. |
| L32, a relaunched worker that stood ready with no task | Not reproduced: no record of the old Go reproducing it. |
| L33, a delivery sent again after its confirmation | Reproduced on the old Go: the two tests of `c76a5b369ee9` (`TestAResultThatConfirmsTheTaskWhileItsResendAdoptsLeavesThatPromptUnsent`, `TestAnEarlierPromptsResultWhileTheResendAdoptsLeavesThatPromptUnsent`) fail at `dcea789ac993`, the commit before the fix. |
| L34, a turn's end line that named a task a correction took back | Reproduced on the old Go: the three tests of `dcea789ac993` fail at `d5fbe6ea0b30`. |
| L35, a confirmed task never sent again after a restart | Not reproduced: no record of the old Go reproducing it. |
