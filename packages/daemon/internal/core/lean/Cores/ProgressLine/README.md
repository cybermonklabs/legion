# The progress line on main's Lean copy (INFRA-6532)

The modules of the progress proof's line (`infra-6532/progress`), relocated under `Cores/ProgressLine/Workflow`
in the namespace `ProgressLine.Workflow` and refitted to main's copy of the workflow core (`Cores/Workflow`). Main's
copy and its four top definitions (`ProgressStated.lean`) are unchanged; every link between the line and main's
definitions is a proved lemma.

## State at the checkpoint of 2026-12-22 (paused)

Paused at 03:29Z on 2026-12-22 for INFRA-3570's design change (issues and tasks, no steps), until LEGION's amended spec says what the progress theorem becomes. This branch holds main b57518e8 merged in with its mirror byte-identical, and the line's 132 modules relocated under `Cores/ProgressLine/Workflow`. Built for real (before main moved): CaseRules, AttestRules, PullRequestMergeWitness, Witnesses.MergedGate, Rows.Return, Rows.Inputs, plus the modules that came over unchanged. At 54a38d6d all 132 statements elaborated against stubbed proofs. After main b57518e8, one ambiguity (main's new `Workflow.stepRow`) blocked 66 stubbed modules; it is fixed by name, and the stubbed tree at this head has not been re-measured. Not proved: the class-(ii) modules need unmerged PRs (#11316, #11136, #11182, g1-se, g1-pm/rhb, merger-no-pull-refused, join-waiting-refusal); the pull-request restatement (lane pm, unlanded) awaits PMRestateReader; nine statements false on main's model await LEGION; main's #11141 close-whole (releaseVerifying) is not ported. The lane branches (`infra-6532/progress-on-main-lane-*`, local) hold unlanded work and are kept. The map, the decisions and the tools are in the integrator's lane plan and `lanes/`.

## Known stalls and cases outside a statement

| Case | Status | Where it is named |
|---|---|---|
| Headless pass (a pass recording no head) | Known stall. Rule 16b, which refused such a pass, is withdrawn; the line's 16b cases are cut from `ProgressHeads`, `Proofs` and `ProofsBase`, each cut statement's doc naming the case it no longer covers. | `headsUnrecorded_stalls`, `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path` (2f9899fb); it comes over with that branch's port. |
| Pull-request holds of the close, a run's pinned pull request, and the stacked-merge notice | Outside this core model. The workflow core state does not record boot readiness, which linked pull requests hold the close, whether each hold was already told, or the pull request pinned to a task's latest run. `tell_close_holds` asks the engine to inspect holds; it does not itself prove a notice was sent. Boot-only and already-told holds send no notice, while an untold holding link produces `pr-holds-close`. The record and engine select a run's pull request, but that selection and evidence for a stacked-merge notice are outside this core model, so this proof does not establish progress through those cases. | `Progress.NoticeOwed` and the counterexamples beside the statements they break (`Progress.lean`, `ProgressRelease2.lean`, `ProgressClose.lean`). |
