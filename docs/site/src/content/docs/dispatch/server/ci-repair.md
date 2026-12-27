---
title: CI repair
---

Dispatch reads from GitHub the CI objects whose copies left the hub before Dispatch applied them, where a retained receipt names them.

## What proves a loss

A sequence names a copy only within one incarnation of the stream, so a receipt from before the stream was replaced authorizes no GitHub read.

## Logs

- The `dispatch-ci-intake-gap` alarm with the reason `receipt_window_incomplete` means that Dispatch cannot prove that the receipts cover the lost range, so the repair may not name every object that was lost.

- An empty `dispatch ci loss recovery: scan` does not prove that every lost sequence held a recoverable receipt.

- After a request for a lost object may have reached GitHub, the repair does not ask again for that loss, whatever GitHub answered.
  So after `dispatch ci loss recovery: receipt remains unread`, expect a new read only where the request was never sent.

## Rolling back past the stub rows

Before you move Dispatch's image back past migration `20261223055212`, delete the rows whose `stub` is true from `ci_check_runs`, `ci_check_suites` and `ci_workflow_runs`.
An older build cannot read a stub's nulls, so it parks each later delivery of that object.
A stub holds only the facts of a read, so the deletion loses no CI result.
