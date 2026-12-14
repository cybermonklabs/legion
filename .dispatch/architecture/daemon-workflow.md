---
title: Admission and workflow
parent: daemon
paths: [packages/daemon/internal/admit, packages/daemon/internal/intake, packages/daemon/internal/workflow, packages/daemon/internal/classify, packages/daemon/internal/dispatch, packages/daemon/internal/notify, packages/daemon/internal/phase, packages/daemon/internal/signals]
---

The workflow replay in `internal/workflow/stall_model_test.go` applies the conflict model's facts through `Engine` and compares durable state, queued messages and owed reads after each step.
Refusal probes run inside rolled-back PostgreSQL transactions so an action the model forbids cannot silently change the record.
A merge forward's checks-red notice to the architect carries the conflict it tells (`record.Notice.Conflict`), and `MergeConflictNoticeAt` says whether that conflict is still owed: the issue stands in the notice's phase at its generation, its pull request is open at the notice's head with a confirmed conflict, the merge forward of that head is owed there, and its tree does not linger.
