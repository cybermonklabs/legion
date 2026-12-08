---
title: Admission and workflow
parent: daemon
paths: [packages/daemon/internal/admit, packages/daemon/internal/intake, packages/daemon/internal/workflow, packages/daemon/internal/classify, packages/daemon/internal/dispatch, packages/daemon/internal/notify, packages/daemon/internal/phase, packages/daemon/internal/signals]
---

## Tasks and stored runs

The workflow accepts a plan with several tasks through the normal registration route.
Independent tasks run concurrently in separate working copies within one issue pod.
A dependent task joins its inputs before its first step starts.
An input's own final-step pass permits that start but does not attest the input's merge.
Tester and reviewer attestations record the input commits they actually read.
A failed attestation returns only its named inputs and rejoins their corrected work.

Task effects use the store's `record.TaskID`.
Run effects use `record.StepRef` from an insert or a store read.
The run retains its claim, immutable role, entry, task text, attempt and pull request.
Late reports retain their original reference.
No reader infers a worker from the number of tasks or the role's latest report.
A promoted task uses the same logical-agent and actual-claim busy checks as any other start.

## Declared waits

A phase worker can declare a wait on its own current stored run.
The declaration contains a daemon-generated id, text, wake time, session and taken-work stamps.
The bounds are one minute through 24 hours after the daemon records the declaration.
The wait suppresses ordinary phase reminders, silence repair and backstop wakes.
It survives a same-session restart, release and pod update.

New work, session news, the wake time, a fresh session or the run's end ends the declaration.
Each delayed end compares the declaration id, so it cannot end a replacement.
The lifecycle outbox delivers the time wake under both Kubernetes and tmux.
Session plugins persist unsent news reports and send them after a relaunch.
A failed report does not keep ordinary reminders quiet.
WAITING-line recognition and quiet handling of the worker's own background work remain.
Text-shaped tool calls still receive their special correction during a declared wait.
Their architect notice identifies that cause rather than an unanswered completion.
