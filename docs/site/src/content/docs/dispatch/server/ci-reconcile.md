---
title: CI verify loop
---

Past the webhook redelivery window, GitHub never sends a missed webhook again.
Without the verify loop, a head whose completion was missed would wait, or settle without it.
With `ENVOY_CI_VERIFY` off, the default, a head that other webhooks recorded can still settle without a run that GitHub never delivered, unless its record shows the gap.

The loop answers the listener's verify and read requests, in both serving modes ([CI lane controls](/legion/dispatch/server/ci-lane/)).
It also completes the listener's record of a pull request that opens or reopens, because the listener keeps nothing of the CI that ran at the commit before.
It runs in a Dispatch process that has NATS, a GitHub App key and the `worker` role.
No Dispatch process reads the CI of every open head from GitHub on a timer.
The merge window's readiness sweep asks every 5 minutes for the checks of its merge candidates alone, and writes none of them to the listener's record.
So where no webhook, request, opening or [CI backfill](/legion/dispatch/server/ci-backfill/) brings a result, that record stays without it.
The record of a commit ends 7 days after its last write, and then only a new CI run at the commit brings one back.

- **A head that its pull request may have left.**
  Dispatch's stored pull request row does not prove that a commit is still the pull request's head, because the row can lag GitHub.
  A list of the pull requests that contain the commit does not prove it either.
  So while a check suite of the head still runs, Dispatch ends its verify episode only after a fresh read of the pull request by its own number.

  JetStream's conditional write checks the key's last revision and not which stream holds the key, and a bucket that is deleted and created again numbers its revisions from 1 again.
  Dispatch reads the stream's identity before it writes a verify answer or stops an episode, but a write that spans the deletion and re-creation of the bucket can still land on a new record at the same revision.
  A stream field in the record would close that window only if every listener wrote it.

- **A former head.**
  NATS can apply a write after Dispatch stopped waiting for it, so a late write can land on a former head after Dispatch released the lock on the pull request's head.

- **A pull request that opens after its CI began.**
  The result also holds the runs from before the opening.
  Dispatch takes them from its own CI record and asks GitHub nothing where that record is complete.
  Where CI runs at the opening or starts after it, the result comes when that CI ends.
  Where all CI had ended, the result comes about 2 minutes after the opening: until then, a run that the opening is about to replace would look like the whole result.

  Where Dispatch's record is not complete, or the commit can be older than the start of the CI lane, the loop reads GitHub once.
  Those reads take at most one pass of the [CI repair](/legion/dispatch/server/ci-repair/) every 15 minutes, for about 25 commits.
  Until its turn, a pull request whose CI had ended has no result.
  With `ENVOY_CI_VERIFY` off, one whose new CI ends first can show a result without the earlier runs, and the complete result replaces it after the read.

  A new CI run that the opening starts can cancel an older one.
  The cancelled run can be announced alone while the new run has no job yet, and the new run's result then replaces it.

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

  Where that list keeps failing, Dispatch logs a WARNING `ci verify did not read the jobs of a head's re-run`, and the head stays held until a later read finds the jobs.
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

- Dispatch writes back a suite's `no_pull_request` that an older listener dropped.
  That write must move neither the settlement nor the quiet period (`applySuite`), or it would void that listener's claim and start a read loop.

- Dispatch stops a verify episode with the hash that the listener's claim holds and does not hash the record again, because another listener build can hash the same record differently.

- The `ci-verify` lease can move between processes, so a process can compare a suite's runs with an older set of run ids than another process holds.
  That is safe because the run listing keeps every attempt (`filter=all`): an older set of a suite's runs can only make the process hold its answer more often.
  A process with no set, as after a restart, skips that comparison; the suite's times still hold the answer for the quiet time.

- The verify loop takes its verify requests and read requests from one queue, the longest waiting first, because a backlog can end every pass of the loop at its time limit: an order by kind, or by the state of the pull request, would then leave the last group waiting.

- `verifyAnswerConcurrency` limits the answers that run at once and not the requests that they start, so the verify loop also paces its REST requests (`cireconcile.VerifyRequestPace`).
  Every caller under an installation shares the 900 points a minute of [GitHub's secondary rate limit](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits), and eight answers with no pace could start about 1,700 requests a minute.

- A GitHub read can hang until the request's time limit, and GitHub can end a slow one with a `502` after about 10 seconds.
  So while other requests wait, the requests whose last failed attempt held its place longer than `verifyLimitedAfter` share `verifyLimitedPlaces` places; the loop still retries them and does not give them up for being slow.

- GitHub can leave a GitHub Actions suite in progress after its last run completed, so an open GitHub Actions suite alone, with its times known, must not hold the verify answer for good.
  `actionsSuiteQuiet` covers the moment between a job's end and GitHub's creation of the jobs that depend on it.

- A read of a head whose record is marked `overflowed` asks GitHub for neither its workflow runs nor the jobs of its re-runs.
  Such a record takes no further result, so each read would pay for these lists again and lose what they bring.

- GitHub counts no `304` against the primary rate limit, so a repeated read sends the `ETag` of the last answer that the client kept, unless it is `githubapp.Unconditional`.
  The client keeps no answer over `responseLimit`, so an unchanged page over that size costs a full request each time.
  The `Link` header of a kept page can be stale, so after a full page that GitHub answered `304`, some listings also ask for the next page.
  A head's own listings need no such request, because growth changes the page's `total_count` or its newest-first body.
  The read of a pull request that a verify stop rests on is never conditional (`githubapp.Unconditional`), so each is GitHub's whole answer of that moment.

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
  A failed read of the commit statuses does not stop the answer unless GitHub rate-limits it, the request's own time limit (`verifyRequestTimeout`) ends or the process stops, so a verified settlement can still lack a required status.
  A later check whose webhook is missing or unusable may not appear until a later request or a CI backfill has the head read.

- Dispatch writes an answer into the head's record before it deletes the verify request.
  It deletes the request with no answer where it gives the episode up (`ci verify gave up an episode`) or the head no longer needs one.
  So a listener that finds its request gone must read the record again before it gives the episode up.
  An ERROR `checks verify still unanswered` points to Dispatch's verify loop: it is down, behind, or unable to read the head or write its answer.
  At its pace the loop answers an estimated 625 heads in ten minutes, at four requests a head, so a larger burst can put it behind with no fault.
  Look first for a WARN `checks verify stream not read` or `checks verify request not read` beside it, because the listener then could not see what Dispatch did with the request.

- GitHub answers an installation-token request that names no permission with every permission that the installation holds, so Dispatch must name the permissions in each request.
  GitHub refuses a request for a permission that the installation has lost.

- An existing verify stop ends at its retry time, where it has one, or sooner when a new observation changes the snapshot or the record expires.

- <a id="release-order"></a>Deploy Dispatch before the listener and roll the listener back first, with `ENVOY_CI_VERIFY` off while only Dispatch stores `ended_at`, as releases from 80.2.0 on do; where a release adds a later field of `listenerFirst` in `packages/envoy/internal/cistore/stored_fields_test.go`, deploy the listener first and roll Dispatch back first.
  With `ENVOY_CI_VERIFY=on`, beside a Dispatch that drops claim IDs, the listener settles no head that needs a verify read.
  Beside a Dispatch that writes a finished suite without GitHub's run count, a head whose record has no other count settles up to 6 hours late, once a newer Dispatch answers the listener's next request for a read.
  A listener drops each stored field that it does not know, and for a field of `listenerFirst`, Dispatch's write that puts it back can void the listener's claim again and again.
  So beside a listener that does not store the end of a workflow attempt (`ended_at`), a head with a second attempt can stay without a settlement while `ENVOY_CI_VERIFY` is on.
  Turn it off at the listener before you deploy a Dispatch that stores `ended_at` beside such a listener, and before you roll the listener back to such a release.
  While it is off, a head can settle without a run that GitHub never delivered or without a required commit status, so set it on again, wherever it was on, once the listener stores the field too, or Dispatch no longer does.
