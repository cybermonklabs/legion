---
title: Legacy CI reconcile
---

In legacy serving, Dispatch uses its first leased pass to check known pull request heads at startup.
Once a pass lists the heads successfully, Dispatch checks again on PostgreSQL reconnects, head changes, record expiry, and retry deadlines.
The verify loop answers the webhook listener's requests for CI evidence.
With `ENVOY_CI_VERIFY` off, a head that other webhooks recorded can settle without a run that GitHub never delivered.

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

- **A re-run of only the failed jobs.**
  GitHub gives each job that such a re-run keeps a new id in the new attempt and sends no webhook of it.
  So the record stays short of the runs that GitHub counts in the suite, and the head stays held until Dispatch reads it.
  A check run does not say which attempt it belongs to, so that read also lists the jobs of the workflow run's latest attempt.

  Where that list keeps failing, Dispatch logs a WARN `ci reconcile did not read the jobs of a head's re-run`, and the head stays held until a later read finds the jobs.
  The listener asks for no such read later than 6 hours after the record's last event (`rerunAskFor`), so that its restart does not ask for every old re-run.
  A head that is still held then needs a new event of its commit: re-run all jobs of the workflow.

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

- The end of a whole read must not clear a request that was made while it ran, also one for the same commit: GitHub can list a check run after the read asked for the runs.
  So the end compares `pull_request_heads.ci_read_whole_asks` with the count that it took before the read.

- GitHub counts no `304` against the primary rate limit, so a repeated read sends the `ETag` of the last answer that the client kept, unless it is `githubapp.Unconditional`.
  The client keeps no answer over `responseLimit`, so an unchanged page over that size costs a full request each time.
  The `Link` header of a kept page can be stale, so after a full page that GitHub answered `304`, some listings also ask for the next page.
  A head's own listings need no such request, because growth changes the page's `total_count` or its newest-first body.
  The read of a pull request that a verify stop rests on is never conditional (`githubapp.Unconditional`), so each is GitHub's whole answer of that moment.

- A stale or unavailable listener mark leaves stamped heads alone until a new read is requested or their records are due.
  The pass still reads known heads that have no current stamp.
  A failed GitHub head read or a failed workflow listing for a requested whole read records a retry deadline for that head version in PostgreSQL, so a successor waits for the same deadline.
  A new head version clears that retry state.
  CI record expiry is handled at the record's deadline.
  If the NATS stream leader cannot read some records, the pass logs a warning and sets `marks_read` to `false`.
  It still uses the marks it read.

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
  At its pace the loop answers an estimated 625 heads in ten minutes, at four requests a head, so a larger burst can put it behind with no fault.
  Look first for a WARN `checks verify stream not read` or `checks verify request not read` beside it, because the listener then could not see what Dispatch did with the request.

- GitHub answers an installation-token request that names no permission with every permission that the installation holds, so Dispatch must name the permissions in each request.
  GitHub refuses a request for a permission that the installation has lost.

- An existing verify stop ends at its retry time, where it has one, or sooner when a new observation changes the snapshot, a guarded clear succeeds or the record expires.

- With `ENVOY_CI_VERIFY=on`, deploy Dispatch before the listener: beside a Dispatch that drops claim IDs, the listener settles no head that needs a verify read.

- The `records` count on the `ci reconcile pass` line includes writes that are not repairs.

- `read_requests_read` and `read_request_requests` on the `ci reconcile pass` line count one process's reads since its previous report.

- A pass that records itself in `ci_reconcile_passes` writes its start and its end on contexts of their own, because the pass's context can have expired when the pass ends, and a write on it would record nothing.
  A start write that a shutdown cancelled could also lose the id of a row that Postgres had already committed.
  The outcome `cancelled` keeps a later reader from taking a pass that a shutdown cut short for a finished one.
  No one signal shows that a pass with no end still runs: a killed process counts as live for a while, a session that the database has not closed still holds the lease, and neither shows that a later pass has started.
  An idle schedule observation records a completed row only while it holds the same lease in its write transaction.

- A pass also records in that row what it owed before it read any head: the event time of the oldest pull request head that still needed a CI read, and the number of such heads with no event time.
  That read has no limit, so the pass's bounded selection cannot hide the oldest head.
  `owed_read_at` stays null where a rate limit, an unbound CI record writer or a failed read prevented the measurement, so that such a pass never reads as one that owed nothing.
  The pass log includes the owed-head read window and the number of heads enumerated.
  It reports `owed_status=UNKNOWN` when the scan enumerates zero heads or could not read them.
  While the legacy readers answer, `envoy_dispatch_ci_oldest_unread_head_seconds` and `envoy_dispatch_ci_unread_undated_heads` come from the newest row that has it.
  [Missing and stale samples](/legion/dispatch/server/metrics/#missing-and-stale-samples) says when each has no sample.
