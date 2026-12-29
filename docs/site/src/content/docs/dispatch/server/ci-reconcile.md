---
title: Legacy CI reconcile
---

Past the webhook redelivery window, GitHub never sends a missed webhook again: without the reconcile pass and the verify reads, a head whose completion was missed would wait, or settle without it, and a head that received no webhook would never settle.
With `ENVOY_CI_VERIFY` off, the default, a head that other webhooks recorded can still settle without a run that GitHub never delivered.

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

- **A suite that counts more check runs than the record holds.**
  A completed GitHub Actions suite that counts more check runs than the record holds of it has lost a job's `check_run` deliveries, so the listener asks one read of the suite's newest attempt 2 minutes after that attempt's run ended (`suite_short`).
  A completion that arrives after the ask and moves that time asks no second read of the same attempt at that time, but a re-run is a new attempt and asks its own read, and a listener that starts again has forgotten its asks and can ask one more.
  GitHub can list a job's check run some time after the suite completed, so a read can leave a first attempt short.
  Dispatch then keeps the read request and reads the head again 1, 2 and 4 minutes later, with no webhook needed between.
  A head still short after those 3 reads more is logged with a WARN `ci verify read a head GitHub still lists short of a suite's runs; it leaves the head to the listener's asks`, and Dispatch deletes the request.
  Dispatch remembers those reads by head for 24 hours, so each later ask of the head costs one read; a restart of Dispatch forgets them.
  The listener then asks on the doubling wait, 20, 40, 80 and 160 minutes after its asks, until 6 hours after the record's last event (`rerunAskFor`), as it does for a re-run.
  So a job that GitHub counts and never lists costs at most 4 whole reads at the first due and 4 more asks of one read each, not a read every 6 hours for as long as the record lives.
  A record whose only holds are short suites, one of them at a later attempt, is a re-run and asks as the next item says.
  A short first attempt lists no jobs, since every run of a first attempt counts toward it.

- **A backlog of requests.**
  The verify loop lists requests on a 5-second interval and answers up to eight heads concurrently.
  Its REST calls share one permit every 200 ms per Dispatch process, including token lookups and each page of a re-run's job list.
  The permit limits starts to 300 per rolling minute per process. Response latency, other verify work and the shared GitHub budget can delay a queued read.
  The verify loop labels these calls `ci_verify`. GitHub charges installation lookup and token mint requests to the App's own budget.

- **A re-run of only the failed jobs.**
  GitHub gives each job that such a re-run keeps a new id in the new attempt and sends no webhook of it.
  So the record stays short of the runs that GitHub counts in the suite, and the head stays held until Dispatch reads it.
  A check run does not say which attempt it belongs to, so that read also lists the jobs of the workflow run's latest attempt.
  It lists them also where another suite holds the head, as one missing its completion, so that one read repairs both.

  Where that list keeps failing, Dispatch logs a WARN `ci reconcile did not read the jobs of a head's re-run`, and the head stays held until a later read finds the jobs.
  The listener asks for no such read later than 6 hours after the record's last event (`rerunAskFor`), so that its restart does not ask for every old re-run.
  A head that is still held then needs a new event of its commit: re-run all jobs of the workflow.

- **A read that serves a due.**
  A read serves a due only if Dispatch started it at or after the due, so a read request carries the listener's time of the pass that asked it (`asked_at`).
  A request still pending stands for a later ask only if it was asked at or after the latest due of the plan at that ask; the listener writes an older one again, and Dispatch's answer of the old revision leaves the new one for its next listing.
  A request that stands serves only the dues at or before its own `asked_at`, so a due that the listener learns later, at a time after that `asked_at`, is asked for again even where that time is before the listener's last ask.
  A write that fails serves no due, and the listener asks again a minute later.
  A doubling ask between dues is no deadline, so a pending request stands for it.
  Dispatch gives up a read request only at the revision that failed, so it reads a newer request of the same head.
  Dispatch does not give up a read request whose token GitHub refused before the head read started, as when the App is not installed on the repository: no read served its due, so the request waits out the backoff and is read once the App is back.
  Those refusals spend none of the tries of a re-run's job list: only a failed job list counts toward the three tries after which the list is passed over.
  While a refusal persists on the same request revision, the head retries its installation lookup after 1, 2 and 4 minutes, then every 8 minutes.
  That is at most 10 lookups in its first hour and 8 in each later hour of an uninterrupted refusal for that revision.
  Several held heads on the same repository can each incur that cost. Overlapping lookups can share an answer while it is in flight.
  A new revision or a restart can start the backoff again.
  A check run whose end GitHub never sent is due 2 minutes after its attempt ended: the `workflow_run` completion of the attempt shows that end, or else the `check_suite` completion of the same attempt.
  Each attempt that sends no end is due 2 hours after it started, and a read before that time does not serve it, so a head whose attempts started apart asks at each of those times.
  A read writes each suite's completion with GitHub's count of the suite's runs, so a suite whose completion was lost holds the head while the read finds fewer runs than GitHub counts.

- **A listener that starts again past a due.**
  The listener keeps no memory of its asks, and the delete marker that Dispatch's answer leaves does not show when the read it answered started.
  So a new process writes one catch-up request at once for each covered record whose first due has passed, unless a request still pending was asked at or after the record's latest due.
  After that request, the record's asks go on as usual: a retry a minute after a failed write, the doubling wait, and each later due.
  Each start can thus cost one more whole read of each such record, also where a read before the start already served the due.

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
  That write must move neither the settlement nor the quiet period (`recordSuite`), or it would void that listener's claim and start a read loop.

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
  Where the pass leaves a head whose record is gone unstamped, it does not clear the passed deadline until it gives the head up: a cleared deadline would take the expiry of a record that a webhook makes again, and the pass would stamp the head without a read.

- A whole read that `pull_request_heads.ci_read_whole_sha` asked for must not leave out its mark because its writes change nothing: an earlier pass can have written the record and stopped before its mark.
  Where GitHub refused the list of workflow runs, the pass keeps the request.
  A pass that lost the lease `ci-reconcile` to another process must not clear the request or give the head up (`duty.BeginFenced`), because the other process's pass can have read the head since.
  The stamp of a read that no request asked for does not show that the facts of the head's suites were recorded.

- GitHub counts no `304` against the primary rate limit, so a repeated read sends the `ETag` of the last answer that the client kept, unless it is `githubapp.Unconditional`.
  The client keeps no answer over `responseLimit`, so an unchanged page over that size costs a full request each time.
  The `Link` header of a kept page can be stale, so after a full page that GitHub answered `304`, some listings also ask for the next page.
  A head's own listings need no such request, because growth changes the page's `total_count` or its newest-first body.
  The read of a pull request that a verify stop rests on is never conditional (`githubapp.Unconditional`), so each is GitHub's whole answer of that moment.

- The pass takes a listener for one that writes no webhook marks once the newest mark is an hour old (`cireconcile.MarkWindow`) and, once the process has read the marks in the last hour or has served every period of the last hour, reads in turn the open heads that it has not given up, but for one whose record overflowed, about 70 minutes for 2,700 heads at two requests a head.
  An hour in which no webhook wrote a mark looks the same, so a quiet hour also starts such a round.
  In the pass's log line `listener_marks` is then `false`, which says nothing of the listener where `marks_read` is `false` too, and its `heads_waiting` also counts heads whose record carries the answer; no `ci reconcile reads a head again later` line names them.
  Such a listener asks for no read of a head that it holds, so, past the redelivery window, only the pass's own read brings such a head a result whose webhook was lost.
  Where the pass finishes a read through the head's own repository and leaves a record that did not overflow, it clears the head's stamp, so that it takes the head up again once a listener that writes marks serves.
  `cireconcile.UnrecordedRetryMax` ends the pass's memory of when it read a head, so it must stay longer than one round over the open heads, or the heads that the round read first come first again.

- `kvwatch.BackoffScanIdleTimeout` must stay shorter than nats.go's first heartbeat check of an ordered consumer, 10 seconds after the create.
  Otherwise nats.go can create the consumer of a stalled read again before the watcher retires it, and a consumer that delivered nothing starts again at the stream's first sequence.
  The watcher backs off its rereads so it limits fresh scans while a NATS hub stalls.
  The CI bucket expires an old request with no delete marker, so the watch forgets any request older than the bucket's `MaxAge`.

- Keep `ENVOY_CI_VERIFY=on` on the listener wherever legacy settlement must see required commit statuses, and set it on again after a return from the [CI lane](/legion/dispatch/server/ci-lane/#recovery) to legacy.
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
  Look first for a WARN `checks verify stream not read` or `checks verify request not read` beside it, because the listener then could not see what Dispatch did with the request.

- GitHub answers an installation-token request that names no permission with every permission that the installation holds, so Dispatch must name the permissions in each request.
  GitHub refuses a request for a permission that the installation has lost.

- An existing verify stop ends at its retry time, where it has one, or sooner when a new observation changes the snapshot, a guarded clear succeeds or the record expires.

- With `ENVOY_CI_VERIFY=on`, deploy Dispatch before the listener: beside a Dispatch that drops claim IDs, the listener settles no head that needs a verify read.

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
