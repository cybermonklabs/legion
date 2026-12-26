---
title: Legacy CI reconcile
---

- **A stopped head that is current again.**
  Before the pass reads the head whole, `cistore.Writer.CarriesHead` reports the stop of the record under the key the pass asks: the record's generation, its three `verify_*` fields, its exact KV revision and the bucket's stream identity.
  It reads the stream identity first and then the record from the stream's leader, so a bucket made again between the two reads leaves the stop with an older stream, which the clear refuses.
  After the whole read, the pass makes one fresh, unconditional `GET /repos/{owner}/{repo}/pulls/{number}` through the same installation client.
  Only HTTP 200 with the same number, `state` `open` and the same `head.sha` permits a guarded clear of that stop (`cistore.Writer.ClearVerifyStop`).
  The stored row only selects the head to read; it establishes no currentness.
  The clear compares the stream, the generation, all three stop fields and that exact KV revision, with no claim and no settlement, and clears only `verify_stopped`, `verify_stops` and `verify_retry_at`.
  It writes one revision-checked `UpdateWithin`, with no retry onto a newer revision.
  A changed bucket stream, a record deleted and created again, or any other write to the record since `CarriesHead` read it refuses the clear.
  After a refused clear, a head whose record still carries nothing is read again at the next pass, with none of the unrecorded heads' waits.
  Any other clear error, such as a NATS timeout, keeps the existing unrecorded-head wait.
  A clear keeps the snapshot, the generation and every other field unchanged, so a later stop always defeats an older clear, even when its three stop fields repeat.
  The listener must then claim, ask and pass `ClaimStillHeld` before it publishes; a clear grants no publication.
  One take-up can therefore restore an unchanged head with no webhook or snapshot change.
  A stop with no retry time does not restart on a timer.
  One window stays open: `ClearVerifyStop` writes one revision-checked `UpdateWithin`, `RetireVerify` writes through `casRecord`, and `MarkVerified` through `Store.update`, and each checks the stream before a compare-and-swap on the revision alone, since JetStream's write checks only the key's last revision and not the stream's incarnation.
  A bucket deleted and made again inside one such write, with the key in the new bucket at the old record's revision, takes that write; a KV revision is the stream's sequence, so the new bucket must already hold that many messages within that write.
  No test holds that this window is closed; only a stream field that every listener writes would close it.
  The pass logs each successful clear at INFO, `ci reconcile reactivated a stopped head`, with `repository`, `pr`, `sha`, `generation`, `stream`, `pull_read_at`, `pull_status`, `pull_number`, `pull_state` and `pull_head_sha`.

- **A former head.**
  The pass and verify loop start no GitHub read for a head they already identify as a former head of an open pull request, a head a `synchronize` push of its current open lifetime replaced (`pull_request_former_heads`, [migration `20261206090015`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261206090015_pull_request_former_heads.up.sql)).
  This is the check-states design's rule: the reconciler does not recover missed results there or substitute a later head's results.
  The pass and the verify loop judge a head by the one row of its pull request that wins across the case spellings of its repository, the first in the order of the repository, as `check_states_owe_pull_request` reads it (`authoritativeHead`), so a request in another letter case does not answer for the pull request.
  The pass checks that the head is still current right before its first request of the head, and again under the lock every write of the pull request's head row takes (`delivery.LockPullRequestHead`) before it writes what GitHub answered (`writeUnderHeadLock`).
  A move found by either check prevents the pass from starting that write; no GitHub request is made while the lock is held.
  A write of what GitHub answered that the pass gave up on, but that still lands on the NATS server after the pass returned, is the one such write the lock does not order, and it lands on the former head as a late webhook does.
  The pass clears a verify stop (A stopped head that is current again, above) only after it lets the lock go, so the lock does not order that clear either.
  The verify loop deletes a read request of a former head unread.
  A verify request of one it never answers: it ends the episode as the listener's protocol has Dispatch end one it will not answer, with a guarded stop on the record (`cistore.Writer.RetireVerify`), and deletes the request only once the stop commits or the episode is found ended (`verifyFormer`), so the waiting listener drops its claim with no give-up ERROR.
  The verify loop confirms that the head is still former under the pull request head lock and holds the lock through the stop.
  The issues that hold the pull request are marked so the settler publishes what the record holds there: for a stop the loop commits, by the CI record watch, which marks a stopped episode's record as it marks the listener's own give-up; for every other outcome, by the loop itself.
  A retained request or one listed again can mark the issues again.
  A stop or a mark that fails leaves the request for the next pass.
  An episode no retirement may end, a request that names no claim among them, keeps its request with its listener; the loop marks the issues again no sooner than 30 minutes later while the request keeps the revision it read, and at once after the listener writes the request again.
  A verify request not identified as former remains eligible for a whole GitHub read even when its pull request's row says closed, merged or moved on, subject to the backoff and give-up rules below.
  The listener can still hold the head's claim, and that row can lag GitHub; while a suite holds the answer, retirement instead requires a fresh read of the request's own pull request.
  It writes what GitHub answered and the answer only where the rows, read again under the head's lock, classify the head as they did before the read: whether it may still be the pull request's head (`current`), and whether it is a former head (`former`).
  A head that became a former head meanwhile is handled as one; any other change writes nothing, and the next pass reads the head again.
  Where the rows were read before the read, a read under the lock that fails writes nothing, and the request is read again after the failure's backoff, as the pass's own check fails closed.
  Where they could not be read before the read, the writes are refused only where the rows under the lock say former, and are made under the lock where those cannot be read either.

- **A project's default repository the App is missing from.**
  At most once an hour (`cireconcile.AppCheckInterval`) a pass compares the repositories projects default to with the repositories the App's installations cover, reading the installation list and each installation's repositories from the client's cache where it is fresh, and names those the App is on nowhere in one WARN, `ci reconcile skipped a repository it holds no token for`, with `repositories_without_app` and `count` (`checkApp`).
  GitHub sends Dispatch no event of such a repository and mints no token for it, so no pull request of it becomes a row and nothing else says so; a person mends it by installing the App or changing the default.
  A repository only an issue names is left out: it is any `owner/name` a person or an agent wrote, and one the App is not on refuses that issue no work.
  A check that cannot read the installations says so at WARN and is made again at the next pass.
  The check skips suspended installations.
  It logs `ci reconcile skipped a repository whose App installation is suspended` at WARN with `account` and `defaults_unchecked` for each affected account.
  The pass notes the suspension in its GitHub health cause instead of listing those defaults as missing the App.
  If it cannot read a live installation's repositories, it logs `ci reconcile did not read the repositories of an App installation` at WARN with `installation`, `account` and `defaults_unchecked`.
  It continues with the other installations.

- **A fork's workflow run waiting for approval.**
  A suite that holds its head is GitHub Actions' or one whose record names no App (`contracts.GithubSuiteCanHold`), and either has not completed, or has completed with the conclusion `action_required` while its `pull_requests` list is empty.
  Dispatch treats the latter as an approval wait (`suiteHolds`, `packages/envoy/internal/cistore/cistore.go`).
  The record keeps an explicitly empty list from the webhook body or Dispatch's read as the suite's `no_pull_request`.
  An approval-wait suite can have no check run yet while other workflows on the same head have already run; the hold does not depend on a zero check-run count.
  The head does not settle while the suite holds it.
  A completed `action_required` suite that lists a pull request does not trigger this approval-wait hold.
  Missing suites or runs can still hold settlement (`suiteGaps`).
  Another App's suite does not trigger the approval-wait hold.
  A completed check run concluded `action_required` counts as failing; once the head is otherwise ready, that failure is included in its red settlement.
  The approval-wait predicate can also hold heads for which another read is needed to clear the condition.
  If GitHub returns an eligible `action_required` suite with an empty pull-request list after close, the record holds that head; read requests of a locally closed head are discarded.
  Reopening permits reads again (`openHead`), and a later observation that clears the approval-wait condition releases that hold.
  A fork head also holds if a bot's review starts a wait that meets the same condition after its CI ran.
  Once the suite is approved, the listener writes its approved CI to an existing held record as the webhooks arrive.
  If a webhook was missed or there was no held record when it arrived, the next reconcile read can recover the approved CI.
  Dispatch continues to read an unapproved fork head while its pull request stays open at that commit.
  Dispatch writes such a suite with the status `waiting` (`approvalWaitStatus`, `recordSuite`), its conclusion `action_required` and its `no_pull_request` kept, so it holds by the first rule; a listener's webhook writes it so too.

- A run GitHub has not finished (queued, in progress, waiting) is recorded too, as its own webhook would have been: a read that recorded a head's finished runs alone would leave the CI store a record of finished checks, and the store would announce `checks settled` for a head whose CI GitHub was still running.
  An older run ID never replaces the newest run of its name.
  For the same run ID, an earlier valid observation time is refused, and at equal valid times a queued or running state cannot replace completed.
  A later valid observation time can replace it regardless of status, as can an observation when neither time parses.
  A valid incoming time also replaces an invalid stored time; an invalid incoming time cannot replace a valid stored time (`observationMayReplace`).
  A head's runs are one write of its record, one compare-and-swap (`cistore.Writer.RecordRuns`), so they land together or not at all; a failed write is named at WARN, `ci reconcile did not record the check runs of a head`.
  A write that would take the record past its bound first drops the commit statuses the record holds, where the runs then fit, with one WARN line, `ci record dropped its commit statuses to keep a check within its bound`; otherwise it is refused whole: the store writes the record as it was, marked Overflowed, so the head never settles.
  Only a completed suite is recorded: a suite that is not completed can hold the head as a queued run does (`suiteHolds`, `packages/envoy/internal/cistore/cistore.go`), so one left queued with no run of its own would hold it for ever.
  The pass records a `tester` or `architect` check run only from the App named by `DISPATCH_VERDICT_APP_ID`.
  Unset or blank, it records neither.
  `DISPATCH_REVIEWER_APP_ID` is ignored and warns when set.
  Only a suite whose App can hold a head (`contracts.GithubSuiteCanHold`, A fork's workflow run waiting for approval, above) is recorded, as the listener records only those: another App's suite is no CI result, and written into a settled record it would re-arm it, so the head would be published a second time once the App's run completes its suite, as the merge window's App completes its own when it posts `merge-window`.
  The App is the suite object's own `app.id` as GitHub answers it; the suite rule leaves out no check run, so a check run is recorded whatever its App but for the verdict runs the verdict App rules here leave out (`contracts.ReviewerVerdictDecision`).
  Like the listener, Dispatch excludes the verdict App's check suites and excludes `legion-verdict` check runs from every App.
  If `DISPATCH_VERDICT_APP_ID` is unset or blank, the pass records no `tester` or `architect` runs and leaves out no App's suites by name.
  Set Dispatch and the listener to the same verdict App so both accept `tester` and `architect` check runs from the same App.

- **CI record fields across releases.**
  A record's optional fields are the ones that `cistore.State` and the types it holds tag `omitempty` or `omitzero` (`packages/envoy/internal/cistore/cistore.go`), and a writer of an earlier release drops each one it does not know at its next write of the record.
  `settled_hash` is the snapshot of a published settlement that Dispatch verified (`cistore.State.SettledHash`).
  A claim keeps its `id` while it stands.
  A CI change that re-arms the head clears `settled_hash`, as does a change to an existing record's snapshot, with two exceptions: a `merge-window` run the listener marks as the merge window's own, in place of no run or of an earlier marked run, is left out of the snapshot (`State.snapshot`), and on a settled head it re-arms the record but keeps the verified `settled_hash`; a `merge-bot` run the listener marks as the merge bot's own, in place of no run or of an earlier marked run, is left out of the snapshot too, and re-arms nothing, a settled head included.
  Those exceptions apply when the update changes no other snapshot fact: if reconciling other Apps' stored entries changes the snapshot, the record re-arms and clears `settled_hash` as for any snapshot change.
  Either marked run in place of an unmarked run of its name re-arms the record and clears `settled_hash` (`cistore.Store.applyCheckRun`).
  Only the listener marks a run (`ENVOY_MERGE_WINDOW_APP_ID`, `ENVOY_MERGE_BOT_APP_ID`); Dispatch's writer keeps a stored mark and sets none.
  The listener gives a verify claim a random `id` when it takes the claim (`ClaimSettlement`), and sets `settled_hash` only when it publishes a verified settlement, or settles a verified snapshot again (`MarkSettled`).

- `ENVOY_CI_VERIFY=on` on the listener turns on the verify read, since a record cannot tell "no more checks" from "their webhooks never reached me".

- While legacy CI polling is active, the verify loop (`cireconcile.Reconciler.Verify`) runs every 5 seconds (`cireconcile.VerifyInterval`) in each Dispatch process: it lists the verify requests, each at the revision the bucket holds it at and with the identity of the stream it was read in, and at most once a minute the read requests (below), with no lease; a pass that lists none takes no lease and logs nothing.
  It lists the verify requests from one kept watch of the verify keys (`cistore.VerifyWatch`), which the first pass makes and which follows their puts and deletes until legacy polling stops.
  A CI serving-mode transition ends that watch (`cmd/dispatch/startup_ci_polling.go`).
  A new watch asks for the last message on each matching key, then follows updates; an answered request leaves a delete marker for the bucket's 7-day TTL.
  The pinned NATS server's selection of those messages depends on the stream configuration, rather than always starting at the stream's first sequence.
  A deleted and recreated bucket or an ended watcher requires a fresh read.
  The watcher also re-reads after a scan idle for 8 seconds, a completion check that cannot confirm the bucket's stream, or stream reads failing continuously for 30 minutes.
  Completion also requires reading the newest matching key revision and reaching it before the scan idle bound; failure of either starts a reread.
  A response of "stream not found" for the watched stream causes listing-driven repair.
  The watcher's own rereads wait a backoff of 5 seconds, doubled at each up to 2 minutes and from 5 seconds again once a read completes (`kvwatch.WithRereadBackoff`, which also sets the 8-second scan idle timeout, `kvwatch.BackoffScanIdleTimeout`).
  When it arms a reread, the watcher retires the old read and starts its stop asynchronously.
  A successful stop deletes the consumer; connection loss can leave it for the server to expire.
  A listing makes the watcher again when it ended, when its connection closed while a reread waited, or when a read of the stream was answered "stream not found", by the same backoff: at once, then after 5 seconds, doubled at each up to 2 minutes, and at once again after a listing has found the watch following.
  These backoffs limit the watcher's own fresh reads during a stall; they do not bound every consumer recreation in nats.go.
  A NATS reconnect re-sends the existing subscriptions.
  If a connected ordered consumer has no activity at its heartbeat check, normally every 10 seconds, nats.go may recreate it from after its last delivered record; buffer pressure can defer that reset.
  The watcher's 8-second scan idle bound starts asynchronous cleanup, not a guarantee that its consumer is deleted before the heartbeat check.
  A listing waits up to 4 seconds until the watch follows the bucket, its first read or the read a repair or a reread began, and answers an error if it does not by then; it forgets a request the bucket stored longer ago than the bucket's MaxAge, which the bucket expires with no delete marker.
  The watch follows the bucket a moment behind its writes, so a request written as a pass lists may be listed only by the next pass.
  The read requests are listed by a watch of the `read.*.*.*.*` keys of its own, made for the listing and ended once it has delivered them (`cistore.Writer.ReadRequests`).
  Outside the lease, the loop lists them at most once a minute (`cireconcile.ReadRequestInterval`), and a second time under the lease (below) only where the first listing found some, rather than making a fresh watch every 5 seconds.
  The listener first asks after ten minutes without an event.
  This is not a verify answer on which it holds a claimed settlement; listing once a minute can add up to a minute to recovery of a missing CI completion.

- A verify pass that lists some requests takes the lease `ci-verify`, its own reservation of the lease pool and apart from the pass's own, and lists the verify requests again under it, and the read requests again where it listed some, one more walk in a minute with read requests to answer.
  Another process's pass may have answered and deleted some of the first listing's requests before this pass took the lease, so the pass answers only what it lists under the lease.
  The watch follows the bucket a moment behind its writes, so a request deleted just before the lease can still be listed.
  A second handling of it writes no second stop or answer and deletes no newer request, since those writes are guarded, but it can read the head from GitHub again or, for a former head, mark the pull request's issues again.

- Under the lease, the pass answers the verify requests first, and reads each eligible head from GitHub whole:
  every page of its check runs and check suites, and of its commit statuses where the token holds Commit statuses, with no ETag.
  Each write the pass makes to the CI bucket under that lease waits at most `cistore.RecordWait` (4 s) for the bucket's answer, as the CI writer's other writes do:
  the delete of a request it answered or read (`DoneVerifying`, `DoneReading`) and each compare-and-swap of a record outside the batched writes (`MarkHeld`, `RetireVerify`).
  The initial listings under the lease each wait at most `cistore.RecordWait` (4 s), before the pass's 30 seconds start.
  Once 30 seconds have passed under the lease after them, the loop starts no more requests.
  A request already in progress can finish within its own 25-second budget.
  A request that exhausts that budget stays queued and backs off like other transient failures, so later heads can be read.
  A request the pass did not start does not back off.
  A head whose full read still takes more than 25 seconds keeps retrying on that schedule; no partial read counts as an answer.
  The lock can therefore cover up to 55 seconds of work after the listings, plus separately bounded cleanup such as rolling back a head transaction and unlocking the lease.
  When the pass reaches 30 seconds, the holder waits five seconds after releasing the lease before polling again.
  If verify was disabled for a rollout, re-enable `ENVOY_CI_VERIFY` after Dispatch runs the new release.
  With pending requests, check that `ci verify reached its pass deadline` reports `elapsed` through cleanup, another pass takes the lease, and waiting requests receive answers.

- The verify pass answers the verify requests in two groups, each oldest first:
  first every request of a head that is the current head of an open pull request by Dispatch's own row of it (`pull_request_heads`), then every request of a head that row says merged, closed or moved on to another head commit, since a listener that restarts asks about every head of every record it holds, most of them heads no one waits on (`cireconcile.Reconciler.answerVerify`).
  A head Dispatch holds no row of, or whose row it cannot read, counts as open.
  A known former head takes the guarded retirement path without a GitHub read; other requests are eligible for a whole read unless their episode waits out backoff or has been given up.
  Before each read of the second group, where the pass has read GitHub since it last listed, the pass lists the requests again and answers first the requests of open heads written since, so a head asked about during a long pass waits for the read under way and not for the backlog.
  It writes what it read by the pass's own rules, the runs in one compare-and-swap.
  Once no suite holds the answer (`judgeSuites`), it writes the request's revision and the stream identity as the record's `verified_rev` and `verified_stream` (`cistore.Writer.MarkVerified`):
  the revision it read before the GitHub read, kept through every retry of that write and never read again after the GitHub read.
  `MarkVerified` refuses an answer read in a stream the bucket is no longer held in, since a bucket deleted and created again numbers its revisions from 1 again.
  A read that fails, a listing that does not end, a write that does not land, or a suite holding the answer writes no `verified_rev`; an answer read whole can count even when it is empty.
  After a transient failed answer, the loop waits 1 minute, then doubles after each further transient failure of the episode up to 8 minutes (`verifyRetryAfter`); a new episode is read at once.
  A permanent failure is given up and its request deleted after the required issue mark, rather than retried.
  A status listing GitHub refuses costs the answer the head's statuses alone;
  a rate limit counts as no failure, and only a limit on the App's budget ends the loop's pass.

- A binary rollback can leave `ci_head_version`, `ci_read_version`, and the trigger of migration `20261223141033` installed.
  Run that migration's down SQL only after every Dispatch instance runs a build that does not use the columns.
  The migration's version remains recorded; reapply its up SQL before upgrading again.

- With `ENVOY_CI_VERIFY=on`, the verify read before each announcement also takes a settled head's statuses, beside the `status` deliveries of the listener's own App: a required status that lands before the head's last check run completes, as a GitHub Actions `ci` status can land seconds before the job's last check run, is written by that read, which moves the record's snapshot, so the listener asks again and the settlement it publishes names the status.
  Keep `ENVOY_CI_VERIFY=on` wherever legacy settlement must see required commit statuses before it settles, until the guarded listener is ready for the [CI lane switch](/legion/dispatch/server/ci-lane/#recovery).
