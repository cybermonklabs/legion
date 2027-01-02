---
title: Legacy CI reconcile
---

Past the webhook redelivery window, GitHub never sends a missed webhook again: without the reconcile pass and the verify reads, a head whose completion was missed would wait, or settle without it, and a head that received no webhook would never settle.
With `ENVOY_CI_VERIFY` off, the default, a head that other webhooks recorded can still settle without a run that GitHub never delivered, unless its record shows the gap.
The reconcile pass runs only in legacy serving ([CI lane controls](/legion/dispatch/server/ci-lane/)); the verify loop, which answers the listener's verify and read requests, runs in both serving modes.

- **A stopped head that is current again.**
  Dispatch's stored pull request row does not prove that a commit is still the pull request's head, because the row can lag GitHub.
  A list of the pull requests that contain the commit does not prove it either.
  So Dispatch clears a verify stop only after a fresh read of the pull request by its own number.

  JetStream's conditional write checks the key's last revision and not which stream holds the key, and a bucket that is deleted and created again numbers its revisions from 1 again.
  Dispatch reads the stream's identity before it writes a verify answer or changes a verify stop, but a write that spans the deletion and re-creation of the bucket can still land on a new record at the same revision.
  A stream field in the record would close that window only if every listener wrote it.

- **A push that Dispatch saw only in part.**
  An accepted `synchronize` delivery that names the commit before it clears the head's read stamp even when the stored commit does not change, because Dispatch can miss the push away from a commit and see only the push back to it.
  The pass stamps an answered head with the head version that it read and not the event's time, because several head changes can carry one GitHub timestamp.

- **A former head.**
  NATS can apply a write after Dispatch stopped waiting for it, so a late write can land on a former head after Dispatch released the lock on the pull request's head.

- **A pull request whose head Dispatch does not know.**
  The reconcile pass takes up only the heads that Dispatch stores, and GitHub sent the App no event when a pull request opened before the App was installed.
  So such a pull request, or one whose `opened`, `synchronize` or `reopened` delivery was lost past the redelivery window, can stay unread until a later `pull_request` event of it.

- **A read request whose pull request row names another head.**
  The row can be the older one, as when the `synchronize` delivery of the requested head was lost.
  So a different head in the row is no reason by itself to drop the request.

- **A head held for what a suite of it lacks.**
  A `check_suite` completion names no attempt, so the listener holds a rerun until the end of its own workflow run is on record, from the `workflow_run` webhook or from GitHub's list of workflow runs.
  GitHub can also leave a workflow queued with no job and no end, and its head then stays held while no run or commit status of it has failed and no run was cancelled.

- **A re-run of only the failed jobs.**
  GitHub gives each job that such a re-run keeps a new id in the new attempt and sends no webhook of it.
  So the record stays short of the runs that GitHub counts in the suite, and the head stays held until Dispatch reads it.
  A check run does not say which attempt it belongs to, so that read also lists the jobs of the workflow run's latest attempt.

  Where that list keeps failing, Dispatch logs a WARNING `ci reconcile did not read the jobs of a head's re-run`, and the head stays held until a later read finds the jobs.
  From 6 hours after the record's last event (`rerunAskFor`), the listener asks for such a head as for any other that lacks a run of a suite, on waits that double up to 6 hours, until the head settles.

- **A workflow run waiting for approval.**
  GitHub can require a maintainer to [approve a fork's workflow run](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/approve-runs-from-forks) before it runs.
  The workflows that already completed on the head do not prove that the held workflow ran.
  Inspect the run on GitHub and, after reviewing its changes, use **Approve workflows to run** if approval is appropriate.
  The Checks API returns an empty `pull_requests` array for pushes to a fork's branch ([GitHub's check-suite API](https://docs.github.com/en/rest/checks/suites)).
  An `action_required` suite that lists its pull request holds nothing: GitHub also waits for approval of a run that a bot started, and a hold on a run that nobody approves would last until GitHub ends the wait.

  Two false holds are known.
  GitHub lists only open pull requests on a suite, so a head of the repository's own branch that is read after its pull request closed can be held by a bot's wait.
  If the pull request was not merged, reopen it at that head to permit another read.
  A fork's head is also held when a bot's review starts a wait after the fork's CI ran.

- A read must not leave out a run because GitHub has not finished it.
  With the finished runs alone, the listener can announce `checks settled` while GitHub still runs CI.

- The merge window's and the merge bot's own checks depend on the head's other checks or staging runs.
  With `ENVOY_MERGE_WINDOW_APP_ID` and `ENVOY_MERGE_BOT_APP_ID` set, the listener marks such a run that it records first, to keep it out of the head's settled CI snapshot, since it would otherwise make the result that it judges stale.

- Dispatch can store a pull request's row in lower case, while the listener keys a webhook's record by GitHub's own case, so the pass keys a record by the name that GitHub's check suites give the repository that it reads, once it has read one.

- Dispatch writes back a suite's `no_pull_request` that an older listener dropped.
  That write must move neither the settlement nor the quiet period (`applySuite`), or it would void that listener's claim and start a read loop.

- Dispatch stops a verify episode with the hash that the listener's claim holds and does not hash the record again, because another listener build can hash the same record differently.

- The `ci-verify` lease can move between processes, so a process can compare a suite's runs with an older set of run ids than another process holds.
  That is safe because the run listing keeps every attempt (`filter=all`): an older set of a suite's runs can only make the process hold its answer more often.
  A process with no set, as after a restart, skips that comparison; the suite's times still hold the answer for the quiet time.

- The verify loop takes its verify requests and read requests from one queue, the longest waiting first, because a backlog can end every pass at its time limit: an order by kind, or by the state of the pull request, would then leave the last group waiting.

- `verifyAnswerConcurrency` limits the answers that run at once and not the requests that they start, so the verify loop also paces its REST requests (`cireconcile.VerifyRequestPace`).
  Every caller under an installation shares the 900 points a minute of [GitHub's secondary rate limit](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits), and eight answers with no pace could start about 1,700 requests a minute.

- A GitHub read can hang until the request's time limit, and GitHub can end a slow one with a `502` after about 10 seconds.
  So while other requests wait, the requests whose last failed attempt held its place longer than `verifyLimitedAfter` share `verifyLimitedPlaces` places; the loop still retries them and does not give them up for being slow.

- GitHub can leave a GitHub Actions suite in progress after its last run completed, so an open GitHub Actions suite alone, with its times known, must not hold the verify answer for good.
  `actionsSuiteQuiet` covers the moment between a job's end and GitHub's creation of the jobs that depend on it.

- When Dispatch finds that the CI record of an open pull request's head has expired and no read brings it back, it marks the issues that hold the pull request.
  The bucket sends no event when it expires a record.
  A webhook can make the record again later, and the new record then holds only the runs written since.
  The pass cannot tell such a record from one kept alive by writes that Dispatch's watch of the records missed, so a record in the bucket does not spare a head whose deadline has passed the whole read.
  Where the check of such a head cannot read the bucket, the pass moves that deadline one interval on, and a later writer can then extend it without that read.
  A head that waits for its expiry read (below) is not checked again, so the pass does not move its deadline.
  Where the pass leaves a head whose record is gone unstamped, it does not clear the passed deadline until it gives the head up: a cleared deadline would take the expiry of a record that a webhook makes again, and the pass would stamp the head without a read.

- The pass reads the expired heads of one installation with at most 1,000 GitHub calls in any 60 minutes, pages and `304` answers included, the oldest deadline first (`expiryRead` in `pass.go`).
  Without that cap, the heads that one burst of reads stamped come due again together a week later: on 31 Dec 2026 the passes read 805 heads again between 09:16 and 10:36 UTC.
  Each pass spends at most 76 calls of each installation on them, and only where fewer than 13 other passes ended in the last hour or are still running (`ci_reconcile_passes`), so a restart or an extra pass in one period adds no share.
  A pass starts a head's read only where 8 of its calls remain, so a head whose read takes more than 8 calls can take the pass past its share by at most its calls beyond 8.
  In any 60 minutes the reads of one installation can therefore pass 1,000 calls by at most 13 times the calls of its largest head read beyond 8; the passes keep no count of calls between them.
  A head whose read fails before the pass counts any call of it, as where GitHub fails the token mint, takes 4 calls of the share, so failed mints do not take up every expired head in one pass.

- A head that a pass does not reach waits with its deadline kept, whether its record is gone or still in the bucket, and the pass marks the issues that hold its pull request where its record is gone.
  The pass leaves such a head with `ci_read_version` 0 beside `ci_read_sha` at its head (`ciReadLeftForLater`), a state that no other write makes, so later passes neither check its record again nor mark its issues again while it waits.
  Any read of the head ends the wait, one that stamps it and one that leaves it unread alike, as do a push and a reopen, which clear the stamp.
  A head whose pull request closes while it waits stays in the line and is read once in its turn, so its record holds what a read at the deadline, before the close, would have written; its read stamps it, or ends its wait where no webhook has marked the record it wrote.
  A read of such a closed head that fails, meets a rate limit or is cut short by the pass's bound ends its wait too, since no pass reads a closed pull request's head again.
  So does a close while GitHub answers the read of a waiting head: the pass writes nothing of that read, and no later pass reads the head.
  A webhook that makes its record again does not end the wait.
  A head whose deadline passed in any other state, such as an unstamped head whose deadline the check states settler set, or a head stamped with no deadline, is checked and marked as before.
  The pass reads each expired head within 4 hours of its deadline: where the passes left would not reach a head in time at 76 calls a pass, the pass raises that installation's share for this pass to what does at 4 calls a head, and it reads a head less than two pass intervals from its 4 hours whatever the share, within the pass's own request pace (`RequestPace`).
  Where a rate limit or the pass's bound ends passes early, the last reads come later than 4 hours.
  More than about 860 expired heads of one installation (about 3,400 calls at 4 calls a head) that come due together therefore exceed the cap.
  A pass takes up no more heads than `UnreadPerPass` (500), the unread and the expired heads together, so more than about 500 heads that come due near the bound at once are read over more passes, later than 4 hours.
  A whole read that `ci_read_whole_sha` asks for, as the check states settler and the results routes ask for a head whose record lacks runs, is not capped, and it takes the place of the head's expiry read.
  Each read gives its head the expiry of the record that it writes as its deadline, so the next week's deadlines come at the pace of the reads.
  A push to another commit clears the deadline (`pull_request_heads_ci_record_expiry`), so a head pushed after its deadline passed is read as any new head is, without the cap.
  A push event that names the same commit clears the stamp and keeps a passed deadline, so that head waits behind the cap again.
  A pass under a rate limit on the App leaves a head whose record it finds gone to the reads of a head left unread, which the cap does not count.
  So does a read of a capped head whose record is gone that fails or meets a rate limit: the pass marks the head and leaves it to those reads, as it leaves such a head on any read that fails.
  A head read again after the pass's wait because no webhook has marked the record its read wrote is not an expiry read, and the cap does not count that read.
  Each pass logs `ci reconcile took up expired heads under the hourly cap` for each installation with expired heads due, with `heads_due`, `heads_read`, `heads_left`, `requests`, `share` and `raised`.

- A whole read that `pull_request_heads.ci_read_whole_sha` asked for must not leave out its mark because its writes change nothing: an earlier pass can have written the record and stopped before its mark.
  Where GitHub refused the list of workflow runs, the pass keeps the request.
  A pass that lost the lease `ci-reconcile` to another process must not clear the request or give the head up (`duty.BeginFenced`), because the other process's pass can have read the head since.
  The stamp of a read that no request asked for does not show that the facts of the head's suites were recorded.

- A read of a head whose record is marked `overflowed` asks GitHub for neither its workflow runs nor the jobs of its re-runs.
  Such a record takes no further result, so each read would pay for these lists again and lose what they bring.

- The end of a whole read must not clear a request that was made while it ran, also one for the same commit: GitHub can list a check run after the read asked for the runs.
  So the end compares `pull_request_heads.ci_read_whole_asks` with the count that it took before the read.

- GitHub counts no `304` against the primary rate limit, so a repeated read sends an `ETag` of the last answer that the client kept, unless it is `githubapp.Unconditional`.
  GitHub's `ETag` is the SHA-256 of `<Accept>:<Authorization>:<body>`, with the body before compression, so GitHub never takes the one of an earlier token.
  The client computes it from the kept body and the headers of the request that it sends.
  GitHub does not document this formula, so the client checks it on each answer that it keeps, the only time at which it has both GitHub's `ETag` and the token that the `ETag` was made for.
  Where the answer does not follow it, the repeated read sends the `ETag` that GitHub sent, as if the client knew no formula.
  The log line `github conditional reads` counts the computed `ETag`s that GitHub took (`computed_etags_taken`) and those that it answered with a whole body (`computed_etags_not_taken`), because the answer had changed or the formula had.
  After a change of the formula the first count stands still.
  The client keeps no answer over `responseLimit`, so an unchanged page over that size costs a full request each time.
  The `Link` header of a kept page can be stale, so after a full page that GitHub answered `304`, some listings also ask for the next page.
  A head's own listings need no such request, because growth changes the page's `total_count` or its newest-first body.
  The read of a pull request that a verify stop rests on is never conditional (`githubapp.Unconditional`), so each is GitHub's whole answer of that moment.

- The pass takes a listener for one that writes no webhook marks once the newest mark is an hour old (`cireconcile.MarkWindow`) and, once the process has read the marks in the last hour or has served every period of the last hour, reads in turn the open heads that it has not given up, but for one whose record overflowed, about 70 minutes for 2,700 heads at two requests a head.
  An hour in which no webhook wrote a mark looks the same, so a quiet hour also starts such a round.
  A read of the marks that left out a record which the stream's leader cannot read counts as no such read for an hour, and only a process that has served every period of the last hour then starts the round.
  In the pass's log line `listener_marks` is then `false`, which says nothing of the listener where `marks_read` is `false` too, and its `heads_waiting` also counts heads whose record carries the answer; no `ci reconcile reads a head again later` line names them.
  `marks_read` can also be `false` because the stream's leader could not read some of the records: a WARN names their revisions, and the pass still takes the marks of the records that it did read.
  Such a listener asks for no read of a head that it holds, so, past the redelivery window, only the pass's own read brings such a head a result whose webhook was lost.
  Where the pass finishes a read through the head's own repository and leaves a record that did not overflow, it clears the head's stamp, so that it takes the head up again once a listener that writes marks serves.
  `cireconcile.UnrecordedRetryMax` ends the pass's memory of when it read a head, so it must stay longer than one round over the open heads, or the heads that the round read first come first again.

- `kvwatch.BackoffScanIdleTimeout` must stay shorter than nats.go's first heartbeat check of an ordered consumer, 10 seconds after the create.
  Otherwise nats.go can create the consumer of a stalled read again before the watcher retires it, and a consumer that delivered nothing starts again at the stream's first sequence.
  The watcher backs off its rereads so it limits fresh scans while a NATS hub stalls.
  The CI bucket expires an old request with no delete marker, so the watch forgets any request older than the bucket's `MaxAge`.

- Keep `ENVOY_CI_VERIFY=on` on the listener wherever its settlement must see required commit statuses, in both serving modes.
  The exception is a listener older than its Dispatch: [the release order](#release-order) says when to keep it off there.
  Except for a completed GitHub Actions suite whose run count the record still holds, a record cannot tell "no more checks" from "their webhooks never reached me".
  A commit status that a GitHub Actions job posts can land seconds before the job's last check run completes.
  The verify read brings a run that GitHub never delivered only where GitHub had created the run before that read.
  The verify read records no commit status that is still pending, and none at all where the installation does not grant Commit statuses.
  A failed read of the commit statuses does not stop the answer unless GitHub rate-limits it, the request's own time limit (`verifyRequestTimeout`) ends or the pass is cancelled, so a verified settlement can still lack a required status.
  A later check whose webhook is missing or unusable may not appear until the head's stamp expires.

- Dispatch writes an answer into the head's record before it deletes the verify request.
  It deletes the request with no answer where it gives the episode up (`ci verify gave up an episode`) or the head no longer needs one.
  So a listener that finds its request gone must read the record again before it gives the episode up.
  An ERROR `checks verify still unanswered` points to Dispatch's verify loop: it is down, behind, or unable to read the head or write its answer.
  At its pace the loop answers an estimated 625 heads in ten minutes, at four requests a head, so a larger burst can put it behind with no fault.
  Look first for a WARN `checks verify stream not read` or `checks verify request not read` beside it, because the listener then could not see what Dispatch did with the request.

- GitHub answers an installation-token request that names no permission with every permission that the installation holds, so Dispatch must name the permissions in each request.
  GitHub refuses a request for a permission that the installation has lost.

- An existing verify stop ends at its retry time, where it has one, or sooner when a new observation changes the snapshot, a guarded clear succeeds or the record expires.

- <a id="release-order"></a>Deploy Dispatch before the listener and roll the listener back first, with `ENVOY_CI_VERIFY` off while only Dispatch stores `ended_at`, as releases from 80.2.0 on do; where a release adds a later field of `listenerFirst` in `packages/envoy/internal/cistore/stored_fields_test.go`, deploy the listener first and roll Dispatch back first.
  With `ENVOY_CI_VERIFY=on`, beside a Dispatch that drops claim IDs, the listener settles no head that needs a verify read.
  Beside a Dispatch that writes a finished suite without GitHub's run count, a head whose record has no other count settles up to 6 hours late, once a newer Dispatch answers the listener's next request for a read.
  A listener drops each stored field that it does not know, and for a field of `listenerFirst`, Dispatch's write that puts it back can void the listener's claim again and again.
  So beside a listener that does not store the end of a workflow attempt (`ended_at`), a head with a second attempt can stay without a settlement while `ENVOY_CI_VERIFY` is on.
  Turn it off at the listener before you deploy a Dispatch that stores `ended_at` beside such a listener, and before you roll the listener back to such a release.
  While it is off, a head can settle without a run that GitHub never delivered or without a required commit status, so set it on again, wherever it was on, once the listener stores the field too, or Dispatch no longer does.

- The `records` count on the `ci reconcile pass` line includes writes that are not repairs.

- `read_requests_read` and `read_request_requests` on the `ci reconcile pass` line count one process's reads alone, and a process that answers read requests and runs no pass writes no such line.

- A pass that records itself in `ci_reconcile_passes` writes its start and its end on contexts of their own, because the pass's context can have expired when the pass ends, and a write on it would record nothing.
  A start write that a shutdown cancelled could also lose the id of a row that Postgres had already committed.
  The outcome `cancelled` keeps a later reader from taking a pass that a shutdown cut short for a finished one.
  No one signal shows that a pass with no end still runs: a killed process counts as live for a while, a session that the database has not closed still holds the lease, and neither shows that a later pass has started.

- A pass also records in that row what it owed before it read any head: the event time of the oldest pull request head that still needed a CI read, and the number of such heads with no event time.
  That read has no limit, so the pass's bounded selection cannot hide the oldest head.
  `owed_read_at` stays null where a rate limit, an unbound CI record writer or a failed read prevented the measurement, so that such a pass never reads as one that owed nothing.
  While the legacy readers answer, `envoy_dispatch_ci_oldest_unread_head_seconds` and `envoy_dispatch_ci_unread_undated_heads` come from the newest row that has it.
  [Missing and stale samples](/legion/dispatch/server/metrics/#missing-and-stale-samples) says when each has no sample.
