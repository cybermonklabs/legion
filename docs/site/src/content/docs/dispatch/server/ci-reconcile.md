---
title: Legacy CI reconcile
---

Past the webhook redelivery window, GitHub never sends a missed webhook again: without the reconcile pass and the verify reads, a missed completion would hold its head forever, and a head that received no webhook would never settle.

- **A stopped head that is current again.**
  Dispatch's stored pull request row does not prove that a commit is still the pull request's head, because the row can lag GitHub.
  A list of the pull requests that contain the commit does not prove it either.
  So Dispatch clears a verify stop only after a fresh read of the pull request by its own number.

  JetStream's conditional write checks the key's last revision and not which stream holds the key, and a bucket that is deleted and created again numbers its revisions from 1 again.
  Dispatch reads the stream's identity before it writes a verify answer or changes a verify stop, but a write that spans the deletion and re-creation of the bucket can still land on a new record that has the same revision.
  A stream field in the record would close that window only if every listener wrote it.

- **A push that Dispatch saw only in part.**
  An accepted `synchronize` delivery that names the commit before it clears the head's read stamp even when the stored commit does not change, because Dispatch can miss the push away from a commit and see only the push back to it.
  The pass stamps the head version that it read and not the event's time, because several head changes can carry one GitHub timestamp.

- **A former head.**
  The reconciler does not recover missed results on a former head or substitute a later head's results.
  NATS can apply a write after Dispatch stopped waiting for it, so a late write can land on a former head after Dispatch released the lock on the pull request's head.

- **A pull request whose head Dispatch does not know.**
  The reconcile pass takes up only the heads that Dispatch stores, and GitHub sent Dispatch no event when a pull request opened before the App was installed.
  So such a pull request, or one whose `opened`, `synchronize` or `reopened` delivery was lost past the redelivery window, can stay unread until its next event.

- **A read request whose pull request row names another head.**
  The row can be the older one, as when the `synchronize` delivery of the requested head was lost.
  So a different head in the row is no reason by itself to drop the request.

- **A workflow run waiting for approval.**
  GitHub can require a maintainer to [approve a fork's workflow run](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/approve-runs-from-forks) before it runs.
  The workflows that already completed on the head do not prove that the held workflow ran.
  Inspect the run on GitHub and, after reviewing its changes, use **Approve workflows to run** if approval is appropriate.
  The Checks API returns an empty `pull_requests` array for pushes to a fork's branch ([GitHub's check-suite API](https://docs.github.com/en/rest/checks/suites)).
  An `action_required` suite that lists its pull request holds nothing: GitHub also waits for approval of a run that a bot started, and a hold on a run that nobody approves would never end.

  Two false holds are known.
  GitHub lists only open pull requests on a suite, so a head of the repository's own branch that is read after its pull request closed can be held by a bot's wait.
  Reopen the pull request at that head to permit another read.
  A fork's head is also held when a bot's review starts a wait after the fork's CI ran.

- A read must record the runs that GitHub has not finished.
  With the finished runs alone, the listener can announce `checks settled` while GitHub still runs CI.

- The merge window's and the merge bot's own checks depend on the head's other checks or staging runs.
  The listener marks each such run that it records first, to keep it out of the head's settled CI snapshot, since it would otherwise make the result that it judges stale.
  A run that a read of Dispatch's recorded first keeps no mark.

- Dispatch stops a verify episode with the hash that the listener's claim holds and does not hash the record again, because another listener build can hash the same record differently.

- The `ci-verify` lease can move between processes, so a process can compare a suite's runs with an older set of run ids than another process holds.
  That is safe because the run listing keeps every attempt (`filter=all`): an older set can only make the process hold its answer more often.

- GitHub can leave a GitHub Actions suite in progress after its last run completed, so an open suite alone must not hold the head for good.
  `actionsSuiteQuiet` covers the moment between a job's end and GitHub's creation of the jobs that depend on it.

- When Dispatch finds that the CI record of an open pull request's head has expired and no read brings it back, it marks the issues that hold the pull request.
  The bucket sends no event when it expires a record, so the check states that Dispatch computed from the record would otherwise stand.
  A webhook can make the record again later, and the new record then holds only the runs written since.
  The pass cannot tell such a record from one that later writes kept alive, so once a head's deadline has passed it reads the head whole even where a record is there.
  It leaves the passed deadline of a head whose record is gone at `-infinity` and does not clear it: a cleared deadline would take the expiry of a record that a webhook makes again, and the pass would stamp the head without a read.

- A whole read that a request asked for marks the issues that hold the pull request even where its writes change nothing, because an earlier pass can have written the record and stopped before its mark.
  The stamp of a read that no request asked for does not show that the facts of the head's suites were recorded.

- Where Dispatch reads a parent's pull request through a fork, the App is not installed on the parent, so a requested whole read of that pull request uses the fork's installation token.

- GitHub charges nothing for a `304`, so a repeated read sends the `ETag` of the last answer that the client kept.
  The client keeps no answer over `responseLimit`, so an unchanged page over that size costs a full request each time.
  The `Link` header of a kept page can be stale, so after a full page that GitHub answered `304`, some listings also ask for the next page.
  The other listings, a head's own reads among them, need no such request, because growth changes the page's `total_count` or its newest-first body.
  The read of a pull request that a verify stop rests on is never conditional (`githubapp.Unconditional`), so each is GitHub's whole answer of that moment.

- Beside a listener that writes no webhook marks, the pass remembers when it read each open head and reads the others first.
  An hour in which no webhook wrote a mark looks the same, so a quiet hour also starts such a round, which takes about 70 minutes for 2,700 open heads.
  The pass's log line then reads `listener_marks=false`, and `heads_waiting` counts every head that the pass read whose record has not overflowed; no `ci reconcile reads a head again later` line names them.
  It reads the stamped heads again too, because such a listener asks for no read of a head that it holds, so only the pass's own read brings a result whose webhook was lost.
  Where a read leaves a record that carries nothing, the pass clears the head's stamp, so that a pass reads the head again once a listener that writes marks serves.
  `cireconcile.UnrecordedRetryMax` also ends that memory, so it must stay longer than one round over the open heads, or the heads that the round read first come first again.

- `kvwatch.BackoffScanIdleTimeout` must stay shorter than nats.go's first heartbeat check of an ordered consumer, 10 seconds after the create.
  Otherwise nats.go can create the consumer of a stalled read again before the watcher retires it, and a consumer that delivered nothing starts again at the stream's first sequence.
  The watcher backs off its rereads so it limits fresh scans while a NATS hub stalls.
  The CI bucket expires or purges an old request with no delete marker, so the watch drops a finished verify request immediately and forgets any request older than the bucket's `MaxAge`.

- Keep `ENVOY_CI_VERIFY=on` on the listener wherever legacy settlement must see required commit statuses, until the guarded listener is ready for the [CI lane switch](/legion/dispatch/server/ci-lane/#recovery).
  A record cannot tell "no more checks" from "their webhooks never reached me".
  A commit status that a GitHub Actions job posts can land seconds before the job's last check run completes.
  The verify read brings a run that GitHub never delivered only where GitHub had created the run before that read.
  A failed read of the commit statuses does not stop the answer unless GitHub rate-limits it, the request's own time limit (`verifyRequestTimeout`) ends or the pass is cancelled, so a verified settlement can still lack a required status.
  A later check whose webhook is missing or unusable may not appear until the head's stamp expires.

- Dispatch writes its answer before it deletes the verify request that it answered.
  So a listener that finds its request gone must read the record again before it gives the episode up.
  An ERROR `checks verify still unanswered` means Dispatch's verify loop is down, behind, or unable to read the head or write its answer, unless a WARN `checks verify stream not read` stands beside it: a listener that cannot read the bucket's stream counts no hold, so it logs the ERROR for a request that Dispatch holds.

- GitHub answers an installation-token request that names no permission with every permission that the installation holds, so Dispatch must name the permissions in each request.
  GitHub refuses a request for a permission that the installation has lost.

- A binary rollback can leave `ci_head_version`, `ci_read_version`, and the trigger of migration `20261223141033` installed.
  Run that migration's down SQL only after every Dispatch instance runs a build that does not use the columns.
  The migration's version remains recorded; reapply its up SQL before upgrading again.

- The `ci_results_*` counts on the `ci reconcile pass` line are always 0 in a deployment, which does not mean that no CI-results run was read.
  Read the [CI-results repair](/legion/dispatch/server/ci-results-repair/)'s own line, `dispatch: CI-results repair pass`.

- `read_requests_read` and `read_request_requests` on the `ci reconcile pass` line count one process's reads alone, and a process that answers read requests and runs no pass writes no such line.
  So an answered read request also logs its GitHub requests on a line of its own.

- A pass writes its start and its end in `ci_reconcile_passes` on contexts of their own, because the pass's context can have expired when the pass ends, and a write on it would record nothing.
  A start write that a shutdown cancelled could also lose the id of a row that Postgres had already committed.
  The outcome `cancelled` keeps a later reader from taking a pass that a shutdown cut short for a finished one.
  No one signal shows that a pass with no end still runs: a killed process counts as live for a while, a session that the database has not closed still holds the lease, and neither shows that a later pass has started.
