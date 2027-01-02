---
title: Merge-group cancel
---
## Merge-group cancel

The App whose webhooks the listener receives needs Merge queues read and the `merge_group` event.
It also needs the `workflow_run` event: GitHub names no pull request for a run on a queue branch, so no pull-request event tells Dispatch of it.
The worker lists runs from GitHub only where no recorded run of the new group reads back from GitHub or, for a removed group, no run of the removed head is recorded, so another run whose deliveries were lost can be left running.

In the log lines, "CI's own act" means that no cancel follows from that pass.
An outcome line that says `handed_off` is a decision on complete reads, on the event or on the settings: Dispatch acts on that event again only for a later envelope of its delivery, such as GitHub's redelivery of the webhook.
An outcome line that says `failed` is a pass that an error, a snapshot with no base, a refused force-cancel, a rate limit or a passed bound ended: Dispatch acts on that event again for a repeat of its delivery at the same or a later issuance, a NATS replay of the same envelope too.
No workflow of the Legion repository cancels a merge-group run.
A run that was not cancelled yet goes on to its end unless another event's pass, the repository's own workflow or a person cancels it.

GitHub answers a force-cancel of a run that has ended with 409, which counts as accepted.
A page of a hundred runs passes the client's 1 MiB answer limit, so `runsPageSize` is small.
The compare of a removed head with the base takes up to 16 MiB (`githubapp.PollResponseLimit`) instead: GitHub sends the head commit in it whole, with its signed text, which holds the commit's whole message.
That compare asks for its second page of one commit, which holds no changed file.
In a pass, the worker does not ask again after an answer over its read's limit or a missing read grant, because each attempt would fail the same way.

When the statement that records a force-cancel's attempt fails, the write may still have committed; when the one that records its answer fails, the row can stay `attempting`.
In both cases the pass lets its claim lapse instead of releasing the event.
After a release the next claim is no takeover, and only a takeover marks `unknown` a row that an earlier pass left `attempting`.
`RecordAttempt` locks the event's row and a claim skips a locked row, so the takeover's mark finds every attempt that committed.

`cancel.Retention` is the span in which GitHub.com can redeliver a webhook.
Only a worker's pass purges, so while `DISPATCH_MERGE_GROUP_CANCELS` is unset the rows stay.

The hourly projections of `TestCancelCallBudgetBoundaries` multiply 170 new groups an hour by the costliest `checks_requested` event plus the costliest `destroyed` one.
That is ten times the busiest hour of one measured day: 17 groups at 2026-12-04T02:00Z, of 149 runs from 2026-12-03T17:00Z to 2026-12-04T17:00Z.
The costliest cases of the shared table project to 3,400 requests an hour, below the deployment's threshold of 12,000, 80% of the cancel App's installation limit of 15,000 (its `x-ratelimit-limit` on 2026-12-06).
The costliest boundary cases project to 26,860, above that limit.
The `checks_requested` part rests on 1,004 queued runs, more than the 1,000 results that GitHub gives for one listing, and no recorded delivery in each group, and the `destroyed` part on two failed tries of every read.
These are arithmetic on counted maxima, not observed totals: every other caller of that installation spends the same budget, and a group can be destroyed in a later hour than it was created.
They are no upper bound either: each boundary case was counted alone, and an event that meets two of them can cost more.

To turn the cancel on:

1. Install the cancel App on each repository `DISPATCH_MERGE_GROUP_CANCELS` will name, with Actions read and write and Contents read.

2. Set the three `DISPATCH_CANCEL_APP_*` settings and `DISPATCH_MERGE_GROUP_CANCELS`.

3. Read `dispatch: merge group cancel on` at each `worker` process's boot, then a `recorded` intake line and an outcome line for each event.
   While a release rolls, an event that a process without the setting takes is not recorded, and its group's runs go on unless another event's pass, the repository's own workflow or a person cancels them.

A force-cancel ends the tests a run is running and skips the steps that would keep their results, so those results are lost.

To turn it off, or roll it back, unset `DISPATCH_MERGE_GROUP_CANCELS`; the three App settings may stay.
Force-cancels go on until the last process that started with the setting has stopped.
Legion's `ci` workflow has no `merge_group` trigger, so this integration finds none of its runs to cancel.

