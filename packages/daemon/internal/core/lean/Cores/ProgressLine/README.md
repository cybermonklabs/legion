# The progress line on main's Lean copy (INFRA-6532)

The modules of the progress proof's line (`infra-6532/progress`), relocated under `Cores/ProgressLine/Workflow`
in the namespace `ProgressLine.Workflow` and refitted to main's copy of the workflow core (`Cores/Workflow`). Main's
copy and its four top definitions (`ProgressStated.lean`) are unchanged; every link between the line and main's
definitions is a proved lemma.

## State at the checkpoint of 2026-12-22 (paused)

Paused at 03:29Z on 2026-12-22 for INFRA-3570's design change (issues and tasks, no steps), until LEGION's amended spec says what the progress theorem becomes. This branch holds main b57518e8 merged in with its mirror byte-identical, and the line's 132 modules relocated under `Cores/ProgressLine/Workflow`. Built for real (before main moved): CaseRules, AttestRules, PullRequestMergeWitness, Witnesses.MergedGate, Rows.Return, Rows.Inputs, plus the modules that came over unchanged. At 54a38d6d all 132 statements elaborated against stubbed proofs. After main b57518e8, one ambiguity (main's new `Workflow.stepRow`) blocked 66 stubbed modules; it is fixed by name, and the stubbed tree at this head has not been re-measured. Not proved: the class-(ii) modules need unmerged PRs (#11316, #11136, #11182, g1-se, g1-pm/rhb, merger-no-pull-refused, join-waiting-refusal); the pull-request restatement (lane pm, unlanded) awaits PMRestateReader; nine statements false on main's model await LEGION; main's #11141 close-whole (releaseVerifying) is not ported. The lane branches (`infra-6532/progress-on-main-lane-*`, local) hold unlanded work and are kept. The map, the decisions and the tools are in the integrator's lane plan and `lanes/`.

Open statement requests, undecided under the hold (lane, statement, the change asked; "main" means main b57518e8):

- q1, `SettleWaits.rejoin_task` (:273): add the waitVerifying case, main's SettleWaits.lean:275-282 verbatim.
- q1, `SettleRepeat` passes/`PassQuiet`: iterate `settlePass` (main's `settleRounds`, testing `verifyingWaits`) instead of the line's `settlePassDone`.
- q1, `ProofsReturn.lackingStep` (:907): main's nested `if aTaskVerifies … then waitVerifying …` before `returnMoved` (main ProofsReturn.lean:896-900); `returnLacking_eq` is false without it (C5Settle uses it).
- q1, `ProofsSettle.rejoin_frame` (:872-876) and `rejoin_leaf`: main's three-case statement with the waitVerifying update (main ProofsSettle.lean:920-930) and the clearRejoinedRound leaf (895-904).
- q1, `ProofsSettle.Moved` (:1101-1109): add the waitVerifying alternative (main 1018-1020); `rejoin_step` gains main's verifying-case premise (1084-1088).
- q2, C5 `SameOwed`: new def and `SameBut` → `SameOwed` in `StaleEntryAhead.same`, `StaleEntryBehind.same`, `Judged.same`, `RefusedLater.same` (main C5:4582-4596); main's `StaleEntryBehind.owe` proof needs EntryZeroRuns and SupersedingRules imported.
- q2, C5 `MergeBaseCause`, `EnteredAgain`: the event's scalar pull request → the task's own `pullState`/`pullMergedIntoIssueBase` (main C5:155-160, 218-224).
- q2, fixtures: `FirstJoinRules.xRow` gains `completed := 1` (main Step.lean:584 skips uncompleted rows); C5 `mergedWithOwed` gains `pullState := PullRequestMerged` (main C5:4882-4885).
- q2, C5Frames: `WaitingAttestationPlaceCandidate` admits `WaitVerifying` with `settleOK_released` (main C5Frames:164-167); `PullRequestPlaceCandidate` gains main's endHold alternative (155-160). `WaitingAttestationAgainCandidate` is the line's (reenterReview) and waits for its PR.
- q2, ProofsBase: restore `appliedOf` as a theorem-only read (main ProofsBase.lean:70-77) for C5:4137's approved premise; add `OtherPlace`, `StalePlace`, `report_stalePlace` (main's reportPlaced refusal, Step.lean:829), and C5.report_cases' tail gains `StalePlace s r ∨`.
- q2, C5 removed cases: drop `refused_again_opens_nothing_coverage`'s WriteKeyReused conjunct (main drops it); remove `RestartChangesNothing`, `restart_changes_nothing(_coverage)` and their two axiom guards (EventRestart/NewRestart are gone).
- q2, `ProofsReturn.returnAttested_input_trace` (:928): gains `(hv : aTaskVerifies st.s.tasks = false)`, with main's `returnAttested_held_trace` and `holdInputs_inv` for the verifying case.
- q2, awaitAgent guard premises (Takes, `AwaitAgentOwesFreeStart`'s conjunct, `AwaitAgentHoldsStart`): held out until the guard (75c9d62b, INFRA-7217 branches) reaches main.
- q5, `ProgressAttestPass` (:174, :206): `hPass` over `settlePass` instead of `settlePassDone` (main's `settleRounds`).
- q5, `ProgressJoinedHead.headlessRead` (:526-532): drop `write := WriteWritten`.
- cv, `ProgressCloseSettle.attestSettled_of_rel` (:876-877): main adds `hVS : VerifyingStands S` and has no `hPNM : PassedNoMerge S`, which the line has; the port conflicts.
- cv, `ProgressClose.AttestSettled` (:258-265) and `Progress.NextMove`: port main's `HeldByVerifying`, `VerifyingStands` and verifying case (main ProgressClose.lean:281-305) and `NextMove.heldByVerifying` (main Progress.lean:275).
- c16 (a check, not a request): `ProgressEvents.awaitAgent_keeps_of` may be false for an owed start, WaitAgent and no held waiter on main's awaitAgent; not yet kernel-checked.

## Known stalls and cases outside a statement

| Case | Status | Where it is named |
|---|---|---|
| Headless pass (a pass recording no head) | Known stall. Rule 16b, which refused such a pass, is withdrawn; the line's 16b cases are cut from `ProgressHeads`, `Proofs` and `ProofsBase`, each cut statement's doc naming the case it no longer covers. | `headsUnrecorded_stalls`, `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path` (2f9899fb); it comes over with that branch's port. |
| Pull-request holds of the close, a run's pinned pull request, and the stacked-merge notice | Outside this core model. The workflow core state does not record boot readiness, which linked pull requests hold the close, whether each hold was already told, or the pull request pinned to a task's latest run. `tell_close_holds` asks the engine to inspect holds; it does not itself prove a notice was sent. Boot-only and already-told holds send no notice, while an untold holding link produces `pr-holds-close`. The record and engine select a run's pull request, but that selection and evidence for a stacked-merge notice are outside this core model, so this proof does not establish progress through those cases. | `Progress.NoticeOwed` and the counterexamples beside the statements they break (`Progress.lean`, `ProgressRelease2.lean`, `ProgressClose.lean`). |
