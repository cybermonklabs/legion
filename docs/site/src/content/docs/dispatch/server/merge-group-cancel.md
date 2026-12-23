---
title: Merge-group cancel
---
## Merge-group cancel

The merge group events the cancel acts on come from the listener's `merge_group` publications (`notifications.github.<owner>.<repo>.merge_group`), so the App whose webhooks the listener receives needs Merge queues read and the `merge_group` event ([Merge window](/legion/dispatch/server/merge-window/)).
The runs it judges come from the listener's `workflow_run` publications of each workflow `DISPATCH_MERGE_GROUP_CANCELS` lists (`notifications.github.<owner>.<repo>.workflow.<file>.<action>`), which name no pull request for a run on a queue branch, so that App also needs the `workflow_run` event.

A pass deletes, at most once an hour in each process (`purgeEvery`), each event last received more than 72 hours before (`cancel.Retention`, the span GitHub redelivers a webhook in) that no live claim holds and none of whose force-cancels is still `attempting`, each call row no longer `attempting` whose last attempt and answer are past the same span and that no remaining event names, and each run whose last delivery is past it (`cancel.Purge`).
Only a pass purges, so while `DISPATCH_MERGE_GROUP_CANCELS` is unset the rows stay.

The cancel's hourly call projections multiply 170 created groups an hour, ten times the busiest UTC hour of the replay window (17 groups at 2026-12-04T02:00Z, of the 149 merge-group runs of `ci.yaml` from 2026-12-03T17:00Z to 2026-12-04T17:00Z), by the costliest `checks_requested` event plus the costliest `destroyed` one.
They compare with the cancel App's installation's core limit, 15,000 an hour by its `x-ratelimit-limit` on 2026-12-06, and with the deployment's threshold, 80% of it, 12,000.
They are arithmetic on counted maxima, never observed totals, and the cancel's share alone: every other caller of that installation spends from the same budget, and destroyed events need not come in the hour their groups were created.

To turn the cancel on:

1. Install the cancel App on each repository `DISPATCH_MERGE_GROUP_CANCELS` will name, with Actions read and write and Contents read.

2. Set the three `DISPATCH_CANCEL_APP_*` settings and `DISPATCH_MERGE_GROUP_CANCELS`.

3. Read `dispatch: merge group cancel on` at each process's boot, then a `recorded` intake line and an outcome line for each event.

To turn it off, or roll it back, unset `DISPATCH_MERGE_GROUP_CANCELS`; the three App settings may stay.
An open event of an entry no longer listed is handed off with no request, and one past its deadline sends none when the cancel runs again.
The repository's CI runs no cancel act of its own: a run whose group the queue no longer holds starts no new test work, finishes the tests it is running, so their results reach the remote cache for the next group, and withholds its verdict (`.github/scripts/group-held.sh`, `.github/ci-notes/group-held.md`).
That rule is what an event handed off leaves a run to, and it is why `DISPATCH_MERGE_GROUP_CANCELS` is to be left unset: a force-cancel ends the tests a run is running and skips its drain, so their results are lost.
The decision this cancel makes is the one `.github/scripts/merge-group-cancels.sh` makes; the worker records a 409 for a run that has ended as accepted.

