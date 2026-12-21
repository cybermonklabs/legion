# The progress line on main's Lean copy (INFRA-6532)

The modules of the progress proof's line (`infra-6532/progress`), relocated under `Cores/ProgressLine/Workflow`
in the namespace `ProgressLine.Workflow` and refitted to main's copy of the workflow core (`Cores/Workflow`). Main's
copy and its four top definitions (`ProgressStated.lean`) are unchanged; every link between the line and main's
definitions is a proved lemma.

## Known stalls and cases outside a statement

| Case | Status | Where it is named |
|---|---|---|
| Headless pass (a pass recording no head) | Known stall. Rule 16b, which refused such a pass, is withdrawn; the line's 16b cases are cut from `ProgressHeads`, `Proofs` and `ProofsBase`, each cut statement's doc naming the case it no longer covers. | `headsUnrecorded_stalls`, `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path` (2f9899fb); it comes over with that branch's port. |
