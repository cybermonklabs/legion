---
title: CI reconcile
---
## CI reconcile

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
  No pass and no verify read asks GitHub about a former head of an open pull request, a head a `synchronize` push of its current open lifetime replaced (`pull_request_former_heads`, [migration `20261206090015`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261206090015_pull_request_former_heads.up.sql)): a later head's run never counts at it, and its record keeps what it held when the pull request moved on.
  This is the check states design's own rule, not a gap: a result missed at a former head stays missed.
  The pass and the verify loop judge a head by the one row of its pull request that wins across the case spellings of its repository, the first in the order of the repository, as `check_states_owe_pull_request` reads it (`authoritativeHead`), so a request in another letter case does not answer for the pull request.
  The pass checks that the head is still current right before its first request of the head, and again under the lock every write of the pull request's head row takes (`delivery.LockPullRequestHead`) before it writes what GitHub answered (`writeUnderHeadLock`), so a push that moves the pull request while GitHub answers leaves the former head's record as it was; no GitHub request is made while the lock is held.
  A write of what GitHub answered that the pass gave up on, but that still lands on the NATS server after the pass returned, is the one such write the lock does not order, and it lands on the former head as a late webhook does.
  The pass clears a verify stop (A stopped head that is current again, above) only after it lets the lock go, so the lock does not order that clear either.
  The verify loop deletes a read request of a former head unread.
  A verify request of one it never answers: it ends the episode as the listener's protocol has Dispatch end one it will not answer, with a guarded stop on the record (`cistore.Writer.RetireVerify`), and deletes the request only once the stop commits or the episode is found ended (`verifyFormer`), so the waiting listener drops its claim with no give-up ERROR.
  The verify loop confirms that the head is still former under the pull request head lock and holds the lock through the stop.
  The issues that hold the pull request are marked once, so the settler publishes what the record holds there: for a stop the loop commits, by the CI record watch, which marks a stopped episode's record as it marks the listener's own give-up; for every other outcome, by the loop itself.
  A stop or a mark that fails leaves the request for the next pass.
  An episode no retirement may end, a request that names no claim among them, keeps its request with its listener; the loop marks the issues again no sooner than 30 minutes later while the request keeps the revision it read, and at once after the listener writes the request again.
  Every other verify request it reads and answers, a head whose pull request's row says closed, merged or moved on included: such a row can lag GitHub, the listener holds the head's claim until Dispatch answers, and only a fresh read of the request's own pull request stops that episode instead.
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
  A suite that holds its head is GitHub Actions' or one whose record names no App (`contracts.GithubSuiteCanHold`), and either has not completed, or has completed with the conclusion `action_required` while GitHub lists no pull request on it: a workflow run waiting for a person to approve it, as GitHub holds the runs of a fork's pull request from a first-time contributor and lists no pull request on a fork's suite (`suiteHolds`, `packages/envoy/internal/cistore/cistore.go`; the record keeps that fact as the suite's `no_pull_request`, from the `pull_requests` list of the webhook body or of Dispatch's read).
  Such a suite has no check run yet, and the workflows that need no approval run beside it.
  The head does not settle while the suite holds it.
  The same suite listing its pull request holds nothing: on a head in the pull request's own repository GitHub waits for approval of a run a bot started -- a workflow that runs on every review, say, when an App's review starts a run nobody approves -- and holding on it would leave the head unsettled for good.
  Another App's suite concludes `action_required` only through a run of its own that concluded so, which the record holds and counts as failing, so such a head settles red rather than waiting.
  Two waits still hold that should not.
  GitHub lists only open pull requests on a suite, so a same-repository head read after its pull request closed -- a verify read when CI ends after the close, say -- finds a bot's review wait listing no pull request, and that closed head is held; a reopen mends it, since the read requests run again for an open head (`openHead`).
  And a fork's head where a bot's review starts a wait after its CI ran holds too.
  Once the suite is approved, the listener writes its approved CI to an existing held record as the webhooks arrive.
  If a webhook was missed or there was no held record when it arrived, the next reconcile read can recover the approved CI.
  Dispatch continues to read an unapproved fork head while its pull request stays open at that commit.
  Dispatch writes such a suite with the status `waiting` (`approvalWaitStatus`, `recordSuite`), its conclusion `action_required` and its `no_pull_request` kept, so it holds by the first rule; a listener's webhook writes it so too.

- **Where a listing of CI-results runs starts.**
  A listing of one workflow's runs of one repository starts at its watermark, and after each window it finished it moves the watermark on: to the creation time of the oldest run it saw and did not finish (one not completed, one whose read was pending or failed, one the cap of 100 reads left), so the next pass lists that run again; and where it finished every run it saw, to the start of that window, so the next pass lists the newest window again and a run GitHub lists late in it is not missed.
  A window the pass's bound or a rate limit cut short moves nothing, and the window in which the cap first left a run unread is the last the listing reads.
  A run whose latest attempt GitHub has held `queued` for more than a day (`cireconcile.CIResultsQueueLimit`) counts as finished where GitHub lists no job of that attempt, or answers 404 for its jobs, as it does for a run deleted since the listing: GitHub can leave such a run queued for good, and it would otherwise hold the watermark and every sweep's position at its creation.
  The day is a margin this code chooses before it asks: GitHub documents no time within which it gives a queued run its jobs, and no queue limit for a job on its hosted runners, which the CI-results workflows run on; the one queue limit it documents is 24 hours, for a job waiting for a self-hosted runner.
  The listing asks GitHub for that attempt's jobs once in the process's life when GitHub answers with the jobs or a 404 (a listing that fails otherwise is asked again at the next pass and holds the listing meanwhile), reads nothing else of the run, and logs it once at WARN, `ci reconcile skips a CI-results run GitHub left queued for more than a day`, with its `reason` (`no_job`, or `run_not_found` for the 404), `repository`, `run_id`, `attempt`, `created_at` and `queued_since`; a younger queued run, one GitHub lists a job of, and one in any other status that has not completed hold the listing as before.
  The watermark is never before 7 days ago (`cireconcile.CIResultsRetention`), the time each job of `ci-results.yaml` keeps its report artifact after it uploads it, past which a read of a run no attempt re-ran finds no report to record.
  Once a day (`cireconcile.CIResultsSweepInterval`) a listing sweeps: it starts at 72 days ago (`cireconcile.CIResultsSweepReach`) whatever its watermark.
  A run can hold a fresh report to record until 72 days after its creation: GitHub lets a run be re-run up to 30 days after its creation (`cireconcile.CIResultsRerunLimit`), cancels a run that reaches 35 days of run time without saying whether a re-run starts that count again, so an attempt may last 35 days (`cireconcile.CIResultsRunTimeLimit`), and the re-run's report is kept 7 days from its upload.
  The listing filters runs by their creation time, and a re-run keeps its run's, so a later attempt of a run created before the watermark, or more than 7 days ago, whose `workflow_run` event was lost, is listed only by such a sweep or, where the run was created in the window of a recent listing that did not finish, by that listing made again (`readRecentRuns`).
  A sweep keeps a resume position of its own, which it moves on after each window it finished as the watermark moves: to the oldest run it saw and did not finish, or, where it finished every run, to the end of that window; the position is never before 72 days ago, so a sweep that saw a re-run still running past its run's 30 days goes on listing it until it completes.
  A sweep that the pass's bound, a rate limit or the cap cut short, or that left a run pending or unread after a failed read, goes on in the next pass from that position, before the runs from the watermark; the sweep is done only once its position reaches the watermark, and the next sweep is due a day after that.
  A sweep keeps the pass's pace, its bound and its cap of 100 reads, and a run whose latest attempt has a read recorded costs no read.
  The watermark, the sweep's position and the time of the last sweep are the process's memory alone, so a process's first pass, a new holder's of the lease among them, sweeps the 72 days: a restart costs a listing of 72 days of runs, and no read of a run whose read is recorded.

- A run GitHub has not finished (queued, in progress, waiting) is recorded too, as its own webhook would have been: a read that recorded a head's finished runs alone would leave the CI store a record of finished checks, and the store would announce `checks settled` for a head whose CI GitHub was still running.
  The record's ordering keeps such a write from taking the head back: a queued or running run never replaces the same run finished, nor a newer run of its name.
  A head's runs are one write of its record, one compare-and-swap (`cistore.Writer.RecordRuns`), so they land together or not at all; a failed write is named at WARN, `ci reconcile did not record the check runs of a head`.
  A write that would take the record past its bound first drops the commit statuses the record holds, where the runs then fit, with one WARN line, `ci record dropped its commit statuses to keep a check within its bound`; otherwise it is refused whole: the store writes the record as it was, marked Overflowed, so the head never settles.
  Only a completed suite is recorded: a suite that is not completed can hold the head as a queued run does (`suiteHolds`, `packages/envoy/internal/cistore/cistore.go`), so one left queued with no run of its own would hold it for ever.
  The pass records a `tester` or `architect` check run only from the verdict App, which `DISPATCH_VERDICT_APP_ID` names, or `DISPATCH_REVIEWER_APP_ID` where that is unset or blank.
  Only a suite whose App can hold a head (`contracts.GithubSuiteCanHold`, A fork's workflow run waiting for approval, above) is recorded, as the listener records only those: another App's suite is no CI result, and written into a settled record it would re-arm it, so the head would be published a second time once the App's run completes its suite, as the merge window's App completes its own when it posts `merge-window`.
  The App is the suite object's own `app.id` as GitHub answers it; the suite rule leaves out no check run, so a check run is recorded whatever its App but for the verdict runs the verdict App rules here leave out (`contracts.ReviewerVerdictDecision`).
  Like the listener, Dispatch excludes the verdict App's check suites and excludes `legion-verdict` check runs from every App.
  If neither setting names an App, the pass records no `tester` or `architect` runs and leaves out no App's suites by name.
  Set Dispatch and the listener to the same verdict App so both accept `tester` and `architect` check runs from the same App.

- **CI record fields across releases.**
  A record's optional fields are the ones that `cistore.State` and the types it holds tag `omitempty` or `omitzero` (`packages/envoy/internal/cistore/cistore.go`), and a writer of an earlier release drops each one it does not know at its next write of the record.
  `settled_hash` is the snapshot of a published settlement that Dispatch verified (`cistore.State.SettledHash`).
  The writer takes a check's App from its observation and keeps its `merge_window` and `merge_bot` marks only while `check_run_id` is unchanged.
  A claim keeps its `id` while it stands.
  A CI change that re-arms the head clears `settled_hash`, as does a change to an existing record's snapshot, with two exceptions: a `merge-window` run the listener marks as the merge window's own, in place of no run or of an earlier marked run, is left out of the snapshot (`State.snapshot`), and on a settled head it re-arms the record but keeps the verified `settled_hash`; a `merge-bot` run the listener marks as the merge bot's own, in place of no run or of an earlier marked run, is left out of the snapshot too, and re-arms nothing, a settled head included.
  Either marked run in place of an unmarked run of its name re-arms the record and clears `settled_hash` (`cistore.Store.applyCheckRun`).
  Only the listener marks a run (`ENVOY_MERGE_WINDOW_APP_ID`, `ENVOY_MERGE_BOT_APP_ID`); Dispatch's writer keeps a stored mark and sets none.
  The listener gives a verify claim a random `id` when it takes the claim (`ClaimSettlement`), and sets `settled_hash` only when it publishes a verified settlement, or settles a verified snapshot again (`MarkSettled`).

- `ENVOY_CI_VERIFY=on` on the listener turns on the verify read, since a record cannot tell "no more checks" from "their webhooks never reached me".

- The verify loop (`cireconcile.Reconciler.Verify`) runs every 5 seconds (`cireconcile.VerifyInterval`) in each Dispatch process: it lists the verify requests, each at the revision the bucket holds it at and with the identity of the stream it was read in, and at most once a minute the read requests (below), with no lease; a pass that lists none takes no lease and logs nothing.
  It lists the verify requests from the process's one watch of the verify keys (`cistore.VerifyWatch`), which the first pass makes and which follows every put and delete of the bucket for the process's life: a new watch of the bucket's last message on each key starts at the stream's first sequence, and every answered request leaves a delete marker for the bucket's 7-day TTL, so the server serves each new watch by walking the stream from its oldest verify message.
  Six events make a new watch, a walk of the bucket whole: the bucket deleted and created again; the watcher ended (its connection closed, or nats.go met a failure it does not retry while it made its ordered consumer again); a read whose scan delivers nothing for 8 seconds; a read whose completion check cannot read the bucket's stream; reads of the stream failing without a break for 30 minutes; and a read of the stream answered "stream not found" for the stream the watch reads.
  The watcher's own re-reads wait a backoff of 5 seconds, doubled at each up to 2 minutes and from 5 seconds again once a read completes (`kvwatch.WithRereadBackoff`, which also sets the 8-second scan idle timeout, `kvwatch.BackoffScanIdleTimeout`), and the watcher stops the read it is to re-read when it arms one, which deletes that read's consumer, so no consumer of the watch is left to nats.go in the wait; a listing makes the watcher again when it ended, when its connection closed while a re-read waited, or when a read of the stream was answered "stream not found", by the same backoff: at once, then after 5 seconds, doubled at each up to 2 minutes, and at once again after a listing has found the watch following.
  So a hub that stalls costs each process at most one walk of the bucket whole every 2 minutes once the backoff has reached its cap, starting from 5 seconds again after each read that completes.
  After a NATS reconnect, and at each check of the consumer's idle heartbeats, every 10 seconds, that heard nothing since the check before, nats.go makes the watch's consumer again from the record after the last verify record it delivered, and the server walks every block written since that record, the bucket whole for a watch that has delivered no record yet; a read whose scan delivers nothing for 8 seconds is stopped then, before nats.go's first check, 10 seconds after the consumer's create, and the shutdown deletes the consumer.
  A listing waits up to 4 seconds until the watch follows the bucket, its first read or the read a repair or a re-read began, and answers an error if it does not by then; it forgets a request the bucket stored longer ago than the bucket's MaxAge, which the bucket expires with no delete marker.
  The watch follows the bucket a moment behind its writes, so a request written as a pass lists may be listed only by the next pass.
  The read requests are listed by a watch of the `read.*.*.*.*` keys of its own, made for the listing and ended once it has delivered them (`cistore.Writer.ReadRequests`), which walks the stream from the oldest read message as a new watch of the verify keys does; so the loop lists them at most once a minute (`cireconcile.ReadRequestInterval`), one walk a minute in each process, where a listing every 5 seconds would cost twelve.
  A read request waits 10 minutes before the listener writes it and is no answer a listener holds a settlement on, so the minute costs nothing a person sees.

- A verify pass that lists some requests answers them under the lease `ci-verify`, its own reservation of the lease pool and apart from the pass's own, the verify requests first, and reads each head from GitHub whole:
  every page of its check runs and check suites, and of its commit statuses where the token holds Commit statuses, with no ETag.
  Each write the pass makes to the CI bucket under that lease waits at most `cistore.RecordWait` (4 s) for the bucket's answer, as the CI writer's other writes do:
  the delete of a request it answered or read (`DoneVerifying`, `DoneReading`) and each compare-and-swap of a record outside the batched writes (`MarkHeld`, `RetireVerify`).
  Once 30 seconds have passed under the lease, the loop starts no more requests.
  A request already in progress can finish within its own 25-second budget.
  A request that exhausts that budget stays queued and backs off like other transient failures, so later heads can be read.
  A request the pass did not start does not back off.
  A head whose full read still takes more than 25 seconds keeps retrying on that schedule; no partial read counts as an answer.
  The lock can therefore cover up to 55 seconds of work, plus separately bounded cleanup such as rolling back a head transaction and unlocking the lease.
  When the pass reaches 30 seconds, the holder waits five seconds after releasing the lease before polling again.
  If verify was disabled for a rollout, re-enable `ENVOY_CI_VERIFY` after Dispatch runs the new release.
  With pending requests, check that `ci verify reached its pass deadline` reports `elapsed` through cleanup, another pass takes the lease, and waiting requests receive answers.
  It answers the verify requests in two groups, each oldest first:
  first every request of a head that is the current head of an open pull request by Dispatch's own row of it (`pull_request_heads`), then every request of a head that row says merged, closed or moved on to another head commit, since a listener that restarts asks about every head of every record it holds, most of them heads no one waits on (`cireconcile.Reconciler.answerVerify`).
  A head Dispatch holds no row of, or whose row it cannot read, counts as open, and every request of either group still gets its whole GitHub read.
  Before each read of the second group, where the pass has read GitHub since it last listed, the pass lists the requests again and answers first the requests of open heads written since, so a head asked about during a long pass waits for the read under way and not for the backlog.
  It writes what it read by the pass's own rules, the runs in one compare-and-swap, and then writes the request's revision and the stream identity as the record's `verified_rev` and `verified_stream` (`cistore.Writer.MarkVerified`):
  the revision it read before the GitHub read, kept through every retry of that write and never read again after the GitHub read.
  `MarkVerified` refuses an answer read in a stream the bucket is no longer held in, since a bucket deleted and created again numbers its revisions from 1 again.
  A read that fails, a listing that does not end, and a write that does not land write no `verified_rev`; an answer read whole counts even when it is empty.
  The loop reads a head it failed on again 1 minute later, and after each further failure of the episode waits twice as long, up to 8 minutes (`verifyRetryAfter`); a new episode is read at once.
  A status listing GitHub refuses costs the answer the head's statuses alone;
  a rate limit counts as no failure, and only a limit on the App's budget ends the loop's pass.

- A binary rollback can leave `ci_head_version`, `ci_read_version`, and the trigger of migration `20261223141033` installed.
  Run that migration's down SQL only after every Dispatch instance runs a build that does not use the columns.
  The migration's version remains recorded; reapply its up SQL before upgrading again.

- With `ENVOY_CI_VERIFY=on`, the verify read before each announcement is what takes a settled head's statuses: a required status that lands before the head's last check run completes, as a GitHub Actions `ci` status can land seconds before the job's last check run, is written by that read, which moves the record's snapshot, so the listener asks again and the settlement it publishes names the status.
  Use `ENVOY_CI_VERIFY=on` wherever the daemon or merge window must see required commit statuses before settlement.

