# Acceptance defects of the entries step-workflow and step-daemon

Each module here proves that a faulted step, which differs from the copy on a named input, still satisfies a theorem an entry registers, or, for `DateFormat.lean`, answers as the copy on every input the comparison draws.
So nothing the entry checks rejects the fault.

Each module builds today: that is the defect.
Once the statement it names is strengthened, or the comparison draws the input, the module's `*satisfies*` theorem stops building or the comparison fails, and its fault belongs in that core's `Faults/`.

No entry names these modules, so `ci-job-lean-cores` builds none of them.
`lake build Cores.Acceptance.<Module>` builds one.

| Module | Statement it satisfies | What the faulted step does |
| --- | --- | --- |
| `AttestingPass.lean` | `Workflow.valid_report_advances` and the five C5 theorems | takes a valid passing report on an attesting plan and drops it: no move, no wait for attestation, no effect |
| `StuckReview.lean` | `Workflow.valid_report_advances` | (no fault needed) a valid report at a stuck review round on a plan that does not attest is constrained by no clause |
| `RefusalWrites.lean` | `Workflow.valid_report_advances` | a refused report writes a merger receipt, so the same report sent again is taken as a receipt's repeat; a taken report resets the effect allocator, so a later effect reuses a live identity |
| `OpenOnceSilent.lean` | the five C5 theorems | emits nothing for any event: never owes a task, never opens an obligation |
| `RestartMoot.lean` | `Workflow.valid_report_advances` and the five C5 theorems | a restart drops an owed task and withdraws its obligation, justified by an invented `join` |
| `RouteDropsOpen.lean` | `Daemon.workflow_obligation_created`, `workflow_obligation_kept`, `workflow_owner_told_at_check`, `workflow_keeps_inv` | the routed step keeps one issue's Highest and drops its new obligation, while every shipped coverage case is answered unchanged |
| `RouteSkipsOutage.lean` | the three routed theorems | the routed step ignores outage point events, so an open obligation joins no outage item by its deadline |
| `DateFormat.lean` | `TestStepAgreesWithLean` at every depth (no theorem states the date text) | the copy's `rfc3339Milli` with one constant changed answers as the copy on every 1970-01-01 time the generator draws, and prints a wrong day in 2025 |
