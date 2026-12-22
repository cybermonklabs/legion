---
title: Merge-group cancel
---
## Merge-group cancel

`DISPATCH_MERGE_GROUP_CANCELS` is a comma-separated list of `owner/name/workflow file` entries, such as `acme/widgets/ci.yaml`, naming the workflows whose merge-group runs Dispatch force-cancels once the merge queue replaces or removes their group (`internal/dispatch/mergewindow/cancel`).
An empty list turns the cancel off: no cancel App client is built, the intake records no merge group event for it, and no worker runs.
A list without the primary App's private key leaves it off too, since the delivery intakes that record its events are then idle: no worker runs, the process logs `dispatch: merge group cancel off` with the reason in place of its start line, and startup goes on.
`loadAppCredentials` (`cmd/dispatch/startup_preflight.go`) selects the primary App.
With a nonempty `DISPATCH_APP_CLIENT_ID`, it reads the key from `DISPATCH_APP_PEM_B64` and does not read `app.json`.
Otherwise it reads the `pem` field of `app.json` in the configured data directory.
The cancel is independent of the merge window: either list runs without the other, and one repository can be in both.
The decision of which runs to cancel is the reference decision `.github/scripts/merge-group-cancels.sh`, written again in Go (`mergegroupcancel.DecideStarted` and `mergegroupcancel.DecideRemoval`), and both answer every case of `.github/merge-group-cancels.cases.json` alike.

The cancel calls GitHub as a second GitHub App with Actions write, apart from the `DISPATCH_APP_*` App: `DISPATCH_CANCEL_APP_CLIENT_ID`, `DISPATCH_CANCEL_APP_ID` and `DISPATCH_CANCEL_APP_PEM_B64` (`githubapp.NewCancelClient`).
A list with none of the three set refuses startup, as does a part of the three without the rest; all three with an empty list build nothing.
The App needs Actions read and write and Contents read on each listed repository, and its installation there.
Each token it mints names one repository and holds Actions read with Contents read, for the reads, or Actions write alone, for the force-cancel; no other part of Dispatch calls GitHub as this App.
Its calls under its JWT (the installation lookup, a grant read and each mint) are held and recorded under the App's own scope in the rate limits every process shares (`githubapp.AppIDScope`, `app:<ID>`), and its calls with a token under the installation's (`githubapp.InstallationScope`).
The installation lookup's answer carries the installation's grant, which the client keeps beside it for 10 minutes (`installationsCacheTTL`), so a mint reads no grant of its own.
An installation without Actions write mints no write token and is sent no force-cancel: its event is handed off, and the run is left to CI.

The events come from the listener's `merge_group` publications (`notifications.github.<owner>.<repo>.merge_group`), so the App whose webhooks the listener receives needs Merge queues read and the `merge_group` event ([Merge window](/legion/dispatch/server/merge-window/)).
The runs come from its `workflow_run` publications of each listed workflow (`notifications.github.<owner>.<repo>.workflow.<file>.<action>`), which name no pull request for a run on a queue branch, so that App also needs the `workflow_run` event.
The cancel needs the listener build that publishes `reason` on a `destroyed` payload (`docs/site/src/content/docs/dispatch/envoy.md`): a payload without it reads as reason `absent`, which the keep rules judge, so a merged group's event costs the removal's reads where `merged` costs none.

The intake records each merge group event of a listed repository in `merge_group_cancel_events`, once for each workflow the list names for it, before it acknowledges the envelope (`cancel.RecordEvent`).
It records only `checks_requested` and `destroyed` of a group whose `head_ref` is a `gh-readonly-queue/` branch, keyed by the envelope's dedupe key and the workflow, so a repeated delivery of one webhook adds no second event; a repeated delivery opens again an event decided `failed` or `handed_off`, and leaves any other as it stands.
A record that fails hands the envelope back 10 seconds on (`headWriteRedeliverAfter`), up to 30 deliveries (`headWriteMaxDeliveries`), after which the envelope is acknowledged with an error line and that group's runs are left to CI.
Each force-cancel is a row of `merge_group_cancel_calls`, one a repository and run.
Migration `20261206044103_merge_group_cancel` creates both tables.

The intake also records each `workflow_run` envelope of a listed workflow whose head branch is a `gh-readonly-queue/` branch as its run's row of `merge_group_cancel_runs`, one a repository, workflow and run, under the entry's repository and workflow (`cancel.RecordRun`): the run's attempt, event, head branch and head, status and GitHub's `updated_at`, the newest state of the run winning whatever order the envelopes arrive in.
A row only chooses which runs the worker reads from GitHub by their IDs, and the worker decides on those reads alone, so a record that fails, or a payload it cannot read, is logged at WARN and the envelope is acknowledged as it would be: a run with no row costs the worker at most its cancel of that run, and that run is left to CI.
Migration `20261216092429_merge_group_cancel_runs` creates the table.

A pass deletes, at most once an hour in each process (`purgeEvery`), each event last received more than 72 hours before (`cancel.Retention`, the span GitHub redelivers a webhook in) that no live claim holds and none of whose force-cancels is still `attempting`, each call row no longer `attempting` whose last attempt and answer are past the same span and that no remaining event names, and each run whose last delivery is past it (`cancel.Purge`).
Only a pass purges, so while the list is unset the rows stay.

The worker (`cancel.Worker`) is a woken loop with no lease: a pass at start, then one on each notification of `dispatch_merge_group_cancel` (`cancel.Channel`, which `cancel.RecordEvent` notifies when it records a merge group event or opens one again, and each release notifies) and at each due time a pass persisted, passes at least a second apart.
A pass claims one due event at a time (`cancel.Claim`), with a claim and a request deadline 60 seconds on, which it renews every 20 seconds beside its work (`defaultClaimSpan`, `defaultRenewEvery`).
It claims under a fresh owner token, except an event its own worker left waiting (below), which it takes back under the token that event waits under.
Each later write of the pass names that token, and each but one is refused (`cancel.ErrNotOwner`) and changes nothing once another pass has replaced that token.
That one is the record of a force-cancel's answer (`cancel.RecordAnswer`), which matches the token against the run's row, not the event: it writes over the row the pass attempted while that row stands `attempting`, or `unknown` as a pass that took the event over marked it, and changes nothing where another pass has attempted the run since.
Each GitHub request ends by the earlier of the request deadline as last confirmed and the event's deadline, 5 minutes after its receipt (`eventBudget`), and a pass whose renewal another pass refused, or that came after its claim expired, starts no further request.
A pass that defers its event (a look for the asking run or a read of the removed branch again, the second snapshot 10 seconds on, a store statement tried again, a rate limit's end) keeps it: one statement persists the next due time and the snapshots and leaves the event waiting under the pass's token for its worker, the claim and its request deadline lasting 60 seconds past that due time (`cancel.Wait`).
Each worker has an identity of its own for its life, one a process, and that worker's next pass takes the event back at its due time under the same token, with no takeover, while every other worker's pass claims nothing of it and reads the end of that hold as the event's next due time (`cancel.NextDue`).
No connection is held across the wait, and the event's 5-minute deadline still holds.
Another worker takes the event over only once both the claim and its request deadline have passed, so the last request of a pass that lost its claim has ended before another pass sends one, and a worker whose process stopped with no release, or stalled, loses its waiting events to another once their hold has passed; the pass that takes it first marks `unknown` each force-cancel the earlier one left `attempting` (`cancel.MarkUnknown`).
A process that stops releases the event it works, due at once and with the snapshots it took, and, once its worker's last pass has returned, every event its worker left waiting, each due at its own next due time (`cancel.ReleaseWaiting`); its shutdown waits for the worker to stop before it closes the database pool, and each release's notification wakes another process to take the event at its due time.
A pass that cannot settle a force-cancel row left `attempting`, because the record of its answer, or the takeover's mark, failed, neither releases, decides nor leaves waiting the event: its claim lapses, no worker, its own included, takes the event before the claim and its request deadline have passed, and the pass that takes it over then marks that row `unknown`.
A record of an attempt (`cancel.RecordAttempt`) that fails other than by `cancel.ErrNotOwner` may still have committed, with only its answer lost.
The pass then sends no POST for that run and leaves its claim to lapse in the same way, also while its process stops.
A release would let the next claim take the event with no takeover, so no pass would mark such a row `unknown`.
Where the record committed, the pass that takes the event over marks the row `unknown`, reads the run by its ID, and asks again only while the run is unfinished.
Each record of an attempt locks the event's row until the record ends, and a claim skips a locked row, so no pass takes the event over while a record may still commit.
The takeover's mark therefore finds every committed attempt, including one that waited on its run's row.
A record using the previous owner's token after takeover writes nothing.

A `checks_requested` event looks for the group's own run, the asking run, among the recorded runs of its branch and head, and reads each such run by its ID: at receipt, then 15 seconds after the start of each look that did not find it, at most 13 looks through three minutes (`askingEvery`, `askingBound`).
Two looks also list the asking run from GitHub, for a run none of whose deliveries reached Dispatch: the first look that starts 30 seconds or more after the receipt (`askingListAfter`), however late its pass starts, and the last look.
That first one follows a look that started less than 30 seconds after the receipt, so it is due less than 45 seconds after the receipt (the event's first look is due at the receipt itself).
A pass that starts up to a second past the bound (`passGap`), as the pass due at it may, still makes the last look, and with no asking run by then the event is handed off and the runs are left to CI.
Found by its ID, the pass reads by its ID each run recorded unfinished on a queue branch of the asking group's pull request, the only runs the decision may cancel; reads by ID each run a replacement's title names that those leave out; and hands them to `mergegroupcancel.DecideStarted`.
Found by a listing, the pass lists the workflow's unfinished `merge_group` runs and its unfinished `workflow_dispatch` runs on queue branches instead, one listing for each of the five unfinished statuses, every page of ten runs (`runsPageSize`: a page of a hundred passes the client's 1 MiB answer limit), splitting a creation window whose first page counts more than GitHub's 1,000 results (`resultCap`).
A `destroyed` event of reason `merged` is kept with no request.
Any other `destroyed` event that names no base ref is handed off with no read.
One that names a base ref reads the removed branch alone every 5 seconds while it still names the destroyed head (`refEvery`).
It keeps the runs at a read that still names that head where the next read would come more than 60 seconds after the receipt (`refBound`).
The first read whose branch no longer names that head, with the base read right after it, is the first snapshot, and the second, the branch and its base again, follows 10 seconds after it (`snapshotGap`).
It then reads by its ID each run recorded unfinished of the destroyed head on the branch, or, where no run of that head and branch is recorded, lists them from GitHub, both events and every page; reads the named runs, compares each distinct unfinished head with the base once, and hands them to `mergegroupcancel.DecideRemoval`; a snapshot that read no base decides nothing, and the event is handed off.
The decision judges every run as GitHub's read of it answers, so a recorded state that is stale or wrong only chooses which runs are read.
A stale or wrong record cannot have a run cancelled that GitHub's read shows completed or on a branch the decision keeps: for a `destroyed` event, any branch but the destroyed one, and for a `checks_requested` event, any branch but a queue branch of the asking group's pull request.
A run read by its ID whose read names another workflow file than the event's is left out of the decision, whether its record or a replacement's title named it.
The outcome line names where the pass read the runs (`runs_read_from`: `store` or `listing`).

A read GitHub answers with a 408 or a 5xx, or that gets no answer, is sent again, three attempts in all (`readAttempts`); an answer past the 1 MiB limit and a grant that cannot read are the same at every attempt and are not.
A rate limit, held by the shared limits or answered by GitHub, delays the event to the limit's end, or hands it off where that end is past the event's deadline.
Any other failed read hands the event off, deciding nothing on what was read, and leaves the runs to CI.
Each force-cancel is recorded `attempting` before its POST (`cancel.RecordAttempt`) and its answer after it (`cancel.RecordAnswer`).
The record is a compare-and-set on the run's row exactly as the pass read it, its state, delivery, attempt owner and times, or no row: a row another pass inserted, attempted, answered or marked `unknown` since is never overwritten into a new attempt on that read.
The pass then acts on the row as it stands: it asks nothing for one accepted, reads by its ID the run of one `unknown`, and leaves the event to look again 5 seconds on, still held, for one another pass is `attempting`, or once the row has changed under three records of one run (`attemptTries`).
A 202 or a 409 is accepted, and no pass of any event asks GitHub for that run again.
Any other answer but a rate limit's, which delays the event, decides it `failed`; a repeated delivery opens a failed event again, reads the runs afresh and asks only for those not accepted.
A POST whose answer was not read, because its process stopped or its pass lost the claim, is recorded `unknown`: the pass that works the event next, or one whose record found it `unknown` since its read, reads that run by its ID first, and asks again only while the run is unfinished, under a fresh compare-and-set.
An event ends `cancelled` (every force-cancel its decision gives accepted), `kept` (its decision cancels nothing), `handed_off` (it could not be decided safely, so its runs are left to CI) or `failed`.
The log lines and reasons below that say an event is handed to "CI's own act" name the same hand-off: CI runs no cancel act now, and its runs are left to CI's own rule (below).

Every worker line carries the event's `event_id`, `delivery_guid`, `action`, `repo`, `workflow`, `head_ref`, `head_sha`, `reason` (`absent` where the payload has none) and `received_at`, but the lines of a whole pass and of a whole worker.
A whole pass's lines are those of its claim, of its read of the next due time, of its purge, and of an event due again within the pass that it leaves waiting, whose line carries only `event_id` of the event's fields.
A whole worker's are those of the release of its waiting events as its process stops.
The lines:

| Line | Level | Fields beside the event's |
| --- | --- | --- |
| `dispatch: merge group cancel on` | INFO | at boot: `entries`, `app_id`, `commit`, `build` |
| `dispatch: merge group cancel off: the delivery intake that records its events needs the GitHub App private key` | INFO | at boot, with the list set and no primary App key: `entries` |
| `dispatch: build the merge-group cancel App client` | ERROR | `error`; the process exits |
| `dispatch delivery: recorded a merge group event for the merge-group cancel` | INFO | `record` (`inserted`, `reopened` or `unchanged`), `repo`, `workflow`, `action`, `head_ref`, `head_sha`, `reason`, `delivery_guid` |
| `dispatch delivery: the merge-group cancel ignores a merge group event of an action or a ref it does not act on` | INFO | `repo`, `action`, `head_ref`, `head_sha`, `delivery_guid` |
| `dispatch delivery: a merge group event was not recorded for the merge-group cancel; handing the envelope back` | WARN | `subject`, `delivery_guid`, `delivery`, `deliveries_allowed`, `redeliver_after`, `error` |
| `dispatch delivery: a merge group event could not be recorded for the merge-group cancel in the deliveries allowed; acknowledging the envelope, whose group the cancel does not act on` | ERROR | `subject`, `delivery_guid`, `deliveries`, `error` |
| `dispatch delivery: a workflow run was not recorded for the merge-group cancel` | WARN | `repo`, `workflow`, `run_id`, `status`, `error` |
| `dispatch delivery: a workflow run's payload names no run, attempt or update time the merge-group cancel can record` | WARN | `repo`, `workflow`, `run_id`, `run_attempt`, `updated_at`, `error` |
| `dispatch: merge group cancel request` | INFO | one a GitHub HTTP attempt: `app_id`, `installation`, `auth` (`app_jwt` or `installation_token`), `call` (`token`, `asking_lookup`, `run_list`, `stored_run_read` (a read by its ID of a run the intake recorded), `run_read` (any other read of a run by its ID), `branch_ref`, `base_ref`, `compare` or `force_cancel`), `method`, `template`, `answer`, `rate_resource`, `rate_limit`, `rate_remaining`, `rate_used`, `rate_reset`, each `unknown` where the attempt carried none; never a token, query or body |
| `dispatch: merge group cancel token scope` | INFO | once a token: `token_repository`, `permissions`, `expires_at` |
| `dispatch: merge group cancel decision` | INFO | one a judged run: `run_id`, `run_event`, `run_head_branch`, `run_head_sha`, `run_status`, `run_created_at`, `verdict` (`cancel` or `keep`), `why`, `unknown` |
| `dispatch: merge group cancel force-cancel` | INFO | `run_id`, `status`, `accepted`, `error` |
| `dispatch: merge group cancel outcome` | INFO | `outcome` (the four, or `stopped` for a pass that lost its claim), `why`, `answers`, `first_snapshot`, `second_snapshot`, `last_read` (each its `at`, `branch` (`gone`) and `base` (`unknown`), or `none`; a `last_read` is a read of the branch alone, so its `base` is `unknown`), `asking_run_id` and `asking_run_created_at` once the asking run is found, and `runs_read_from` (`store` or `listing`) once the pass has chosen where to read the runs the decision judges, whether or not that read succeeds |
| `dispatch: merge group cancel waits` | INFO | the event waits for its next due time, held under the pass's claim for its worker, or, where the process is stopping, released, due at once: `next_due_at`, `why`, `first_snapshot`, `second_snapshot`, `last_read` |
| `dispatch: merge group cancel: took the event over from a pass whose claim and request deadline had passed` | INFO | `previous_owner`, `unknown_attempts` |
| `dispatch: merge group cancel: the earlier force-cancel's result is unknown; the run is read before it is asked again` | WARN | `run_id`, `attempted_at`, `attempt_owner` |
| `dispatch: merge group cancel: the run's force-cancel is recorded as accepted already; no call is made` | INFO | `run_id`, `status`, `by_delivery_guid` |
| `dispatch: merge group cancel: the earlier force-cancel's result is unknown and the run has completed; no call is made` | INFO | `run_id`, `run_found`, `run_status`, `attempted_at` |
| `dispatch: merge group cancel: the earlier force-cancel's result is unknown and the run is unfinished; it is force-cancelled again` | INFO | `run_id`, `run_status`, `attempted_at` |
| `dispatch: merge group cancel: another delivery's pass is force-cancelling the run; this event looks again` | INFO | `run_id`, `by_delivery_guid` |
| `dispatch: merge group cancel: the run's force-cancel record changed again before this pass could record its attempt; this event looks again` | INFO | `run_id`, `state`, `attempt_owner`, `attempted_at` |
| `dispatch: merge group cancel: the cancel App's installation lacks actions: write, so no run is force-cancelled; the event is handed to CI's own act` | WARN | `installation`, `runs` |
| `dispatch: merge group cancel: no merge_group run of the group's branch and head was listed by the three-minute bound; the event is handed to CI's own act` | WARN | `branch`, `bound` |
| `dispatch: merge group cancel: a run read by its ID is a run of another workflow; it is left out of the decision` | WARN | `run_id`, `path`, `named_by` (`record` or `replacement`) |
| `dispatch: merge group cancel: a snapshot read no base, so no ref change is established and no run is cancelled; the event is handed to CI's own act` | WARN | none |
| `dispatch: merge group cancel: the base read failed, so this snapshot's base is unknown` | WARN | `base`, `error` |
| `dispatch: merge group cancel: a GitHub rate limit holds the cancel's requests past the event's deadline; the event is handed to CI's own act` | WARN | `scope`, `wait`, `deadline`, `error` |
| `dispatch: merge group cancel: the event could not be decided on complete reads; it is handed to CI's own act` | WARN | `error` |
| `dispatch: merge group cancel: the process is stopping; the event is released, due at once, for another process to resume` | INFO | `error` |
| `dispatch: merge group cancel: the process is stopping; the events this worker left waiting are released for another process to take at their due times` | INFO | a whole worker's, once its last pass has returned: `events` |
| `dispatch: merge group cancel: the claim is left to lapse, with the event neither released nor decided, so the pass that takes it over once the claim and its request deadline have passed marks the force-cancels left attempting unknown` | WARN | `why`, `claim_expires_at`, `answers` |
| `dispatch: merge group cancel: the claim was lost; the pass makes no further request` | WARN | `error` |
| `dispatch: merge group cancel: renew the claim` | WARN | `claim_expires_at`, `error` |
| `dispatch: merge group cancel: another pass attempted the run since; its row stands` | WARN | `run_id`, `status` |
| `dispatch: merge group cancel: purged the events and calls past their retention` | INFO | a whole pass's: `retention`, `events`, `calls`, `runs` |

A statement that fails logs at ERROR with its `error`, with these exceptions.
A renewal of the claim that fails logs `renew the claim` at WARN, and one refused because the pass's token no longer holds the event logs `the claim was lost` at WARN (both in the table above).
An event's write refused because the pass's token no longer holds the event (`ErrNotOwner`) logs no ERROR, but for the persist of the snapshots of an event whose claim is left to lapse.
A whole pass's claim, read of the next due time or purge that fails once the pass's context has ended logs nothing.
An event's read of its stored runs or of their force-cancel records that fails while the process is stopping logs the INFO line `the process is stopping; the event is released, due at once, for another process to resume` in place of its ERROR line `a store statement failed; the event is looked at again` (`storeFailed`).
An event's write that fails keeps its ERROR line while the process stops.
Each ERROR line's text after `dispatch: merge group cancel: ` follows.
A whole pass's: `claim a due event`, `leave an event due again waiting` (with `event_id`) and `read when the next event falls due`, each of which sets the next pass 5 seconds on (`storeRetry`), and `purge the events and calls past their retention` (with `retention`).
A whole worker's, as its process stops: `release the events this worker left waiting`, after which each lapses at the end of its hold.
An event's: `a store statement failed; the event is looked at again`, which sets the event due 5 seconds on; `mark the force-cancels a taken-over pass left attempting unknown`, `record the answer to a force-cancel; its row stays attempting until a pass taking the event over marks it unknown` (with `run_id` and `status`) and `record the attempt of a force-cancel; its row may stand attempting until a pass taking the event over marks it unknown` (with `run_id`), after each of which the claim lapses; `persist the snapshots of an event whose claim is left to lapse`; `release an event whose claim was lost`; `record the work of an event` (with `outcome` and `next_due_at`); and `the claim cannot be renewed beside the pass; it lasts its span` (with `claim_expires_at`).

An event's request lines, by its `delivery_guid`, are its calls.
`TestEverySharedCaseCountsCancelRequests` runs the worker through every case of the shared table, each with a worker of its own whose tokens are cold, counts every attempt from the request lines and from the stand-in GitHub's own record, which must agree, and prints one `cancel_case_calls` line a case; `TestCancelCallBudgetBoundaries` counts the boundaries the table holds no case of, one `cancel_boundary_calls` line each, and prints the hourly projections (`cancel_call_projection`).
Both count every attempt, retries, later pages and the token calls under the App's JWT among them, and a 304 apart from the attempts GitHub charges.
Each holds what it counts to constants written in it: every boundary's attempts, and, over the table, the costliest `checks_requested` and `destroyed` events and the most calls of each kind, so a change that adds a call to a boundary, to the costliest case of an event, or to the case with the most calls of a kind fails it.
The table's most for one event, which bounds no event the table holds no case of, with every run's delivery recorded:

| Event | Attempts | Charged to the installation's core budget | Under the App's JWT | Most of each kind over the table |
| --- | --- | --- | --- | --- |
| `checks_requested` | 8 | 5 | 3 | 1 installation lookup, 2 mints, 2 asking-run listings (the case whose asking run is not among its runs, at its first look 30 seconds or more after the receipt and at its last look), 3 reads of recorded runs, 1 run read, 2 force-cancels |
| `destroyed` | 12 | 9 | 3 | 1 installation lookup, 2 mints, 2 branch reads, 2 base reads, 2 reads of recorded runs, 1 run read, 1 compare, 2 force-cancels |

A `destroyed` event of reason `merged` makes no call.
The boundaries, each one event:

| Boundary | Event | Attempts | Charged to the installation's core budget | Answered 304 |
| --- | --- | --- | --- | --- |
| The asking run's delivery recorded by the 13th look, at three minutes, after the listing at 30 seconds found no asking run | `checks_requested` | 7 | 4 | 0 |
| The asking run never recorded, and absent from GitHub's listings at 30 seconds and at three minutes | `checks_requested` | 4 | 2 | 0 |
| With no delivery recorded, the asking run's listing at 30 seconds answered 304, which the worker, sending no `If-None-Match`, never asks for, and which hands the event off | `checks_requested` | 3 | 0 | 1 |
| With no delivery recorded, 24 queued runs, three pages of their listing | `checks_requested` | 17 | 14 | 0 |
| With no delivery recorded, 1,004 queued runs, their creation window split until GitHub serves each whole | `checks_requested` | 132 | 129 | 0 |
| With no delivery recorded, a page past the 1 MiB answer limit, asked once and handed off | `checks_requested` | 8 | 6 | 0 |
| Every read answered 502 twice before its third attempt | `checks_requested` | 13 | 10 | 0 |
| Every read answered 502 twice before its third attempt | `destroyed` | 26 | 23 | 0 |
| The branch at the destroyed head through 55 s and gone at 60 s, the last read the bound allows | `destroyed` | 22 | 19 | 0 |
| The branch at the destroyed head through 60 s, the runs kept | `destroyed` | 15 | 13 | 0 |
| A cold token: the installation lookup and both mints | `checks_requested` | 6 | 3 | 0 |
| A warm token from an earlier event | `checks_requested` | 3 | 3 | 0 |
| An expired token, with the installation still known | `checks_requested` | 5 | 3 | 0 |
| An installation without Actions write, handed off | `checks_requested` | 4 | 2 | 0 |
| An unknown force-cancel recovered: a pass that stopped after its POST, then the pass of another process that took the event over, read the run and asked again | `checks_requested` | 13 | 7 | 0 |

An expired token, one 55 minutes past its mint (GitHub's hour less the client's 5-minute slack, `tokenExpirySlack`), costs its mint, and the installation lookup too where no mint of the last 10 minutes has refreshed the client's record of the installation: no more than a cold one.
Each unfinished run recorded on a queue branch of the asking group's pull request adds a read to a `checks_requested` event; with no delivery recorded, each ten unfinished runs of the workflow of one event and status add a page to that listing instead; and each read retried adds up to two attempts; the boundaries are separate, and their counts do not add up to a bound.

The projections multiply 170 created groups an hour, ten times the busiest UTC hour of the replay window (17 groups at 2026-12-04T02:00Z, of the 149 merge-group runs of `ci.yaml` from 2026-12-03T17:00Z to 2026-12-04T17:00Z), by the costliest `checks_requested` event plus the costliest `destroyed` one.
They compare with the cancel App's installation's core limit, 15,000 an hour by its `x-ratelimit-limit` on 2026-12-06, and with the deployment's threshold, 80% of it, 12,000.
They are arithmetic on counted maxima, never observed totals, and the cancel's share alone: every other caller of that installation spends from the same budget, and destroyed events need not come in the hour their groups were created.

| Basis | Every attempt an hour | Charged to the installation's core budget an hour |
| --- | --- | --- |
| The shared table | 170 × (8 + 12) = 3,400, below 12,000 | 170 × (5 + 9) = 2,380, below 12,000 |
| The boundaries | 170 × (132 + 26) = 26,860, above 15,000 | 170 × (129 + 23) = 25,840, above 15,000 |

The boundaries' projection rests on the 1,004 queued runs of its costliest `checks_requested` event, with no delivery recorded, a queue of that many unfinished runs in each of 170 groups an hour.

To turn the cancel on:

1. Roll the listener build that publishes `reason`.

2. Install the second App on each repository the list will name, with Actions read and write and Contents read.

3. Set the three `DISPATCH_CANCEL_APP_*` settings and `DISPATCH_MERGE_GROUP_CANCELS` with, or after, the release that carries the cancel, whose boot applies migration `20261206044103`.
   While a release rolls, an envelope a process of the build before takes is acknowledged unrecorded, and that group's runs are left to CI.

4. Read `dispatch: merge group cancel on` at each process's boot, then a `recorded` intake line and an outcome line for each event.

To turn it off, or roll it back, unset `DISPATCH_MERGE_GROUP_CANCELS`; the three App settings may stay.
An open event of an entry no longer listed is handed off with no request, and one past its deadline sends none when the cancel runs again.
The repository's CI runs no cancel act of its own: a run whose group the queue no longer holds starts no new test work, finishes the tests it is running, so their results reach the remote cache for the next group, and withholds its verdict (`.github/scripts/group-held.sh`, `.github/ci-notes/group-held.md`).
That rule is what an event handed off leaves a run to, and it is why `DISPATCH_MERGE_GROUP_CANCELS` is to be left unset: a force-cancel ends the tests a run is running and skips its drain, so their results are lost.
The decision this cancel makes is the one `.github/scripts/merge-group-cancels.sh` makes; the worker records a 409 for a run that has ended as accepted.

