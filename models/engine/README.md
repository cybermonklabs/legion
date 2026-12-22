# Legion engine model

This standalone Lean 4 project models the stepless engine. Run `cd models/engine && lake build`. The off-box equivalent is `KUBECONFIG=<build-manager-config> bash models/engine/build-job.sh HEAD` from the repository root. The launcher puts the exact committed tree in a build Job, outside Bazel and merge-group checks. It verifies the pinned Lean release archive and prints the revision and the axioms checked.

## Current design

`Engine.V6.Move` is the current composition. Dispatch owns the issue status and run epoch, committed rank, durable copies of reports, obligations, and the work record. Agents author reports, decisions, and wait declarations. The controller proposes rank. The daemon owns issue slots, attempts, start intents, accepted waits, clocks and notices. `everyWriteUsesFactOwner` checks the one authority map against every transition in that composition. For example, recording a report and opening its obligation changes Dispatch values in one transition; accepting an agent's wait writes the daemon's wait and clock. The agent's declaration does not write either fact.

An issue holds its slot from admission to `done` or a recorded stop. Accepting a wait does not release it. The daemon does not open a person ask. The current model does not consult commits, branches or continuous integration, and keeps no daemon issue tree. Dispatch supplies an opaque close basis from approved checks and delivery outcomes. The model does not prove that repository tools or the running daemon supply those facts correctly.

The progress claim has three parts: discharge the engine's own obligations; do not strand unresolved work between the engine and its agents; and terminate when the architect stops creating obligations and submits an authorized, eligible final close or stop. Completion of each individual obligation is not completion of the issue. The state may still depend on an agent's next decision. These are design claims; the authority theorem alone does not prove them.

## Historical controls

`Engine/Historical/` holds the superseded quiet escalation, person-ask outcome and extension counters. No current theorem imports them. `HistoricalControls` is a separate default build target so the earlier counterexamples still compile and cannot be mistaken for current transitions:

- V0: Dispatch publishes `in_progress`; the controller admits; the daemon starts an agent; the agent reports `testing`; the daemon requests `testing`; the request never receives an answer. The exact witness was checked at [`8eaf0121ae962677fc69fce03d959ae0b0d651a3`](https://github.com/cybermonklabs/legion/tree/8eaf0121ae962677fc69fce03d959ae0b0d651a3/models/engine), Job `engine-model-jqzn6`.
- V2: issue 0 starts in `backlog` with `legion`; Dispatch records and publishes `todo`; the daemon, controller, and architect read it; the daemon starts architect 0; the architect reports `stillWorking`; the daemon requests `in_progress`; Dispatch commits and publishes it; all three read it; the architect never requests another move. An eventual outgoing report and answers to all existing requests do not require a new request.
- The former watchdog can send one worker-stalled notice, get `keepRunning`, then see worker output and architect `stillWorking` reports forever. Repeated real work can also complete every request without ending the issue. Legal display changes can alternate `in_progress` and `testing` forever. A failed close check can elicit a refusal on every new request. None of these controls promises progress from agent choices alone.
- The earlier conditional ask theorem is tied to issue and admission epoch, and assumes only weak fairness of enabled timer and reply actions. It is deliberately not a v6 progress theorem.

## Inventory coverage and remaining boundaries

| Stall in the [protocol inventory](dispatch://INFRA-3570/artifact/protocol-inventory-md) | Model boundary |
| --- | --- |
| Admission waits for a fresh rank | Historical creation order can grant without a rank read. Current rank proposals and commits are separate; slot ordering needs its own control. |
| Reading current status hides an unread transition | Historical replay distinguishes the unread edge from a current-state read. It does not prove detection of every gap. |
| A live role misses a job | Current pending intents and runtime receipts are separate. Boot and delivery obligations need a recovery proof. |
| Project release keeps launches blocked until reboot | Not yet covered by the current composition. A stopped-plan control is a different historical case. |
| An open child holds its parent | V6 keeps the slot and represents a controller notice when all slots are held by issues waiting on unadmitted children. The notice does not itself admit a child. |

The scope is a protocol model, not an implementation refinement or an exact-commit merge proof. Open boundaries include delivery and recovery fairness, custody at receiving commits, and which fleet runs project to the issue progress model.
