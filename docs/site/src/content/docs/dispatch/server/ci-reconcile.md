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
<<<<<<< base
  NATS can apply a write after Dispatch stopped waiting for it, so a late write can land on a former head after Dispatch released the lock on the pull request's head.

- **A pull request whose head Dispatch does not know.**
  The reconcile pass takes up only the heads that Dispatch stores, and GitHub sent the App no event when a pull request opened before the App was installed.
  So such a pull request, or one whose `opened`, `synchronize` or `reopened` delivery was lost past the redelivery window, can stay unread until a later `pull_request` event of it.

- **A read request whose pull request row names another head.**
  The row can be the older one, as when the `synchronize` delivery of the requested head was lost.
  So a different head in the row is no reason by itself to drop the request.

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
  The stamp of a read that no request asked for does not show that the facts of the head's suites were recorded.

- GitHub counts no `304` against the primary rate limit, so a repeated read sends the `ETag` of the last answer that the client kept, unless it is `githubapp.Unconditional`.
  The client keeps no answer over `responseLimit`, so an unchanged page over that size costs a full request each time.
  The `Link` header of a kept page can be stale, so after a full page that GitHub answered `304`, some listings also ask for the next page.
  A head's own listings need no such request, because growth changes the page's `total_count` or its newest-first body.
  The read of a pull request that a verify stop rests on is never conditional (`githubapp.Unconditional`), so each is GitHub's whole answer of that moment.

- The pass takes a listener for one that writes no webhook marks once the newest mark is an hour old (`cireconcile.MarkWindow`) and, once the process has read the marks in the last hour or has served every period of the last hour, reads in turn the open heads that it has not given up, but for one whose record overflowed, about 70 minutes for 2,700 heads at two requests a head.
  An hour in which no webhook wrote a mark looks the same, so a quiet hour also starts such a round.
  The pass's log line then reads `listener_marks=false`, which says nothing of the listener where the line also reads `marks_read=false`, and its `heads_waiting` also counts heads whose record carries the answer; no `ci reconcile reads a head again later` line names them.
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

- A binary rollback can leave `ci_head_version`, `ci_read_version`, and the trigger of migration `20261223141033` installed.
  Run that migration's down SQL only after every Dispatch instance runs a build that does not use the columns, with [the command for every down file](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#migration-guardrails).
  The migration's version remains recorded, so if you ran the down SQL, run the up SQL before you upgrade again.
  An existing verify stop outlives a rollback: it ends at its retry time, where it has one, or sooner when a new observation changes the snapshot, a guarded clear succeeds or the record expires.

- With `ENVOY_CI_VERIFY=on`, deploy Dispatch before the listener and roll the listener back first: beside a Dispatch that drops claim IDs, the listener settles no head that needs a verify read.

- The `records` count on the `ci reconcile pass` line includes writes that are not repairs.

- `read_requests_read` and `read_request_requests` on the `ci reconcile pass` line count one process's reads alone, and a process that answers read requests and runs no pass writes no such line.

- A pass that records itself in `ci_reconcile_passes` writes its start and its end on contexts of their own, because the pass's context can have expired when the pass ends, and a write on it would record nothing.
  A start write that a shutdown cancelled could also lose the id of a row that Postgres had already committed.
  The outcome `cancelled` keeps a later reader from taking a pass that a shutdown cut short for a finished one.
  No one signal shows that a pass with no end still runs: a killed process counts as live for a while, a session that the database has not closed still holds the lease, and neither shows that a later pass has started.
||||||| f6f9f244
  No pass and no verify read asks GitHub about a former head of an open pull request, a head a `synchronize` push of its current open lifetime replaced (`pull_request_former_heads`, [migration `20261206090015`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261206090015_pull_request_former_heads.up.sql)): a later head's run never counts at it, and its record keeps what it held when the pull request moved on.
  This is the check states design's own rule, not a gap: a result missed at a former head stays missed.
  The pass and the verify loop judge a head by the one row of its pull request that wins across the case spellings of its repository, the first in the order of the repository, as `check_states_owe_pull_request` reads it (`authoritativeHead`), so a request in another letter case does not answer for the pull request.
  The pass checks that the head is still current right before its first request of the head, and again under the lock every write of the pull request's head row takes (`delivery.LockPullRequestHead`) before it writes what GitHub answered (`writeUnderHeadLock`), so a push that moves the pull request while GitHub answers leaves the former head's record as it was; no GitHub request is made while the lock is held.
  A write the pass gave up on that still lands on the NATS server after it returned is the one write the lock does not order, and it lands on the former head as a late webhook does.
  The verify loop deletes a read request of a former head unread.
  A verify request of one it never answers: it ends the episode as the listener's protocol has Dispatch end one it will not answer, with a guarded stop on the record (`cistore.Writer.RetireVerify`), and deletes the request only once the stop commits or the episode is found ended (`verifyFormer`), so the waiting listener drops its claim with no give-up ERROR.
  The verify loop confirms that the head is still former under the pull request head lock and holds the lock through the stop.
  The issues that hold the pull request are marked once, so the settler publishes what the record holds there: for a stop the loop commits, by the CI record watch, which marks a stopped episode's record as it marks the listener's own give-up; for every other outcome, by the loop itself.
  Only a stop the loop commits logs the INFO `ci verify ended the episode of a former head`, with `stop_revision`; an episode it finds ended, as a second handling of the request finds it, writes no stop and logs `ci verify found the episode of a former head already ended`, without `stop_revision`.
  A stop or a mark that fails leaves the request for the next pass; an episode no retirement may end, a request that names no claim among them, keeps its request with its listener and is marked again at most once each 30 minutes.
  Every other verify request it reads and answers, a head whose pull request's row says closed, merged or moved on included: such a row can lag GitHub, the listener holds the head's claim until Dispatch answers, and only a fresh read of the request's own pull request stops that episode instead (retiring an obsolete episode, below).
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

- **A head the listener holds on a run whose end may be lost.**
  The listener's summary loop names a record held with no event for 10 minutes (`checks held`, the held line).
  Where that record waits on a check run that has not finished or a suite that holds it (`waitsOnAnEnd`, `packages/envoy/internal/cistore/cached.go`), and a webhook marked it (`cistore.State.Webhook`), it also writes a read request, the key `read.<the record's key>` of the CI bucket, naming the head (`packages/envoy/internal/cistore/read_requests.go`).
  It asks again for the same snapshot only after a wait that doubles at each ask, from 20 minutes up to 6 hours (`readAskAfter`, `readAskMax`), so a head GitHub keeps running for days costs a read at 10, 30, 70, 150, 310 and 630 minutes after its last event and then one each 6 hours; an observation that changes the snapshot starts the count again.
  A request is written only where none is pending, so two listener replicas write one.
  A record held for another reason — one that holds no check, overflowed, or holds finished checks with no run id — asks no read, since a read of GitHub mends none of those.
  Nor does a head-gated listener's leftover the loop holds back (`verdictHeld`, `legacy` on the held line), which only a change to the record settles.
  A record without the webhook mark asks no read either, a fork head's waiting for approval among them: Dispatch's pass reads its head on its own wait (above).
  The verify loop (below) lists the read requests beside the verify requests and answers each: where Dispatch's own row of the pull request says it closed or merged, names the head one of its former heads (A former head, above), or holds another head it learned after the listener wrote the request (`event_at` after the request's own time), it deletes the request unread; otherwise it reads the head whole, writes what it read by the record's own rules, and deletes the request at the revision it listed (`cistore.Writer.DoneReading`).
  A row that holds another head it learned before the request may be the older one, as when that head's `synchronize` delivery was lost, so that head is read.
  A run GitHub finished then reaches the record and the head settles; one GitHub still runs leaves the record as it was, and the listener asks again after its wait.
  A read that fails is read again after the verify loop's own backoff; one no later read mends deletes the request and logs `ci verify gave up a read request`.
  The caller attribution and per-answer log fields of a read request are documented on `cireconcile.Reconciler.Verify` in `packages/envoy/internal/dispatch/cireconcile/verify.go`.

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
  Dispatch continues to read an unapproved fork head on the same wait while its pull request stays open at that commit.
  Dispatch writes such a suite with the status `waiting` (`approvalWaitStatus`, `recordSuite`), its conclusion `action_required` and its `no_pull_request` kept, so it holds by the first rule; a listener's webhook writes it so too.
  A listener of the release before #6376 keeps a suite's status and holds GitHub Actions' suite that has not completed, so it holds such a head as well, where with `no_pull_request` alone, which it drops at its next write, it settled the head green; so Dispatch may deploy before the listener.
  The write replaces the same suite that a writer of the release before wrote `completed` at the same `updated_at`, since a suite is ordered by the status GitHub reported for it (`reportedStatus`), and GitHub's approved suite, at a newer `updated_at`, replaces it.
  A record that a listener of the release before writes again loses the suite's `no_pull_request` and the record's `webhook` mark, and Dispatch's next read writes the suite's back; that write moves neither the settlement nor the quiet period (`recordSuite`), so it voids no claim of that listener and starts no read loop.
  A record that lost the mark is read by the pass as a head the pass reads again (above), which costs reads and loses no CI.

- A read of one head is every page of its check runs (`filter=all`) and its check suites, and of its commit statuses where the App's token holds Commit statuses (below), one request after another with `cireconcile.RequestPace` (500ms) between two of them.
  Before it, the App client looks the repository's installation up where its cache lacks it, and mints a token where it holds no live one for that installation, first reading the installation's grant where that has left its cache (`githubapp.Client.RepositoryTokenWithStatuses`); it keeps an installation and a grant `installationsCacheTTL` (10 minutes) and a token until shortly before it expires.
  Each read is still made, but where the client kept the page's last answer, it makes the request conditional on that answer's `ETag` (`githubapp.ConditionalReads`), so an unchanged page is answered `304`, which GitHub charges nothing for, and the read answers the page as GitHub last gave it.
  The client keeps no answer over 1 MiB, even when the reader accepts a larger body, so such a page costs a full, charged request each time.
  A `304` whose own `ETag` selects that cached answer under RFC 9111 §4.3.4 updates the stored headers and validator for later reads, within the same byte bound; an unmatched or late validation leaves the cache unchanged and cannot overwrite an answer replaced or evicted while it was in flight.
  The comment, close-event, commit, file, commit-pull, suite-check-run, annotation and App-installation listings check the page after a full replayed page even when its kept Link is stale.
  A head's own readers, including its workflow-run listing, need no extra probe: growth changes the page's `total_count` or its newest-first body, so GitHub answers with the new page rather than a `304`.
  Where the record lacks the facts of a GitHub Actions suite of the head's runs, it also lists the head's workflow runs (`/repos/{owner}/{repo}/actions/runs?head_sha=`, at most 10 pages, `readWorkflowRuns`) and writes each suite's workflow file, event, run id and attempt before the runs.

- Each run and each completed suite is recorded through the mapping a webhook's own body goes through, so a read over a run the listener already recorded changes no record, with three exceptions: it restores the `app_id` and `started_at` an earlier writer dropped; where a check keeps no concluded run while its own run is skipped or unfinished, as a record written before that field or rewritten by an earlier release holds none, it records the older concluded run it reads as that check's concluded run (`cistore.Check.Concluded`); and on a check of ci-ok's whose own run began at or after `contracts.CIOKEvidenceEnd`, it keeps the newest completed run of that name that began before then (`cistore.Check.BeforeCIOKEnd`, `foldBeforeCIOKEnd`).
  Restoring only `app_id` and `started_at` writes the record without re-arming the head or changing its quiet period; a concluded run moves the snapshot, and a run of ci-ok's kept from before the end changes what the check states settler reads, so either re-arms the head and clears `settled_hash` (`cistore.Store.applyCheckRun`).
  None of these cases publishes a settlement.
  A run GitHub has not finished (queued, in progress, waiting) is recorded too, as its own webhook would have been: a read that recorded a head's finished runs alone would leave the CI store a record of finished checks, and the store would announce `checks settled` for a head whose CI GitHub was still running.
  The record's ordering keeps such a write from taking the head back: a queued or running run never replaces the same run finished, nor a newer run of its name.
  A head's runs are one write of its record, one compare-and-swap (`cistore.Writer.RecordHeadRuns`), so they land together or not at all.
  The same listing then goes into the head's record under each other case spelling of the repository's name that the bucket holds, so none of them holds less than the others.
  A write that fails is named at WARN, `ci reconcile did not land every write of a head's check runs`, with `record_changed`, whether the head's own record changed; the pass counts that record and reads the head again after the wait.
  A write that would take the record past its bound is refused whole: the store writes the record as it was, marked Overflowed, so the head never settles.
  Only a completed suite is recorded: a suite that is not completed can hold the head as a queued run does (`suiteHolds`, `packages/envoy/internal/cistore/cistore.go`), so one left queued with no run of its own would hold it for ever.
  Only the App named by `DISPATCH_VERDICT_APP_ID` can contribute `tester` and `architect` check runs.
  If that setting is unset or blank, Dispatch reads the former name `DISPATCH_REVIEWER_APP_ID`.
  Only a suite whose App can hold a head is recorded, GitHub Actions' (App 15368) or one naming no App (`contracts.GithubSuiteCanHold`), as the listener records only those: another App's suite is no CI result, and written into a settled record it would re-arm it, so the head would be published a second time once the App's run completes its suite, as the merge window's App completes its own when it posts `merge-window`.
  The App is the suite object's own `app.id` as GitHub answers it; every check run is still recorded, whatever its App.
  Like the listener, Dispatch excludes the verdict App's check suites and excludes `legion-verdict` check runs from every App.
  If neither setting names an App, the pass records no `tester` or `architect` runs and leaves out no App's suites by name.
  Set Dispatch and the listener to the same verdict App so both accept `tester` and `architect` check runs from the same App.

- **CI record fields across releases.**
  Each check keeps optional `app_id`, `started_at`, `concluded`, `before_ci_ok_end`, `merge_window` and `merge_bot` fields, a settlement claim keeps an optional `id`, and the record keeps optional `settled_hash`, the last published settlement's snapshot.
  The writer takes a check's App from its observation and keeps its `merge_window` and `merge_bot` marks only while `check_run_id` is unchanged.
  A claim keeps its `id` while it stands.
  A CI change that re-arms the head clears `settled_hash`, as does a change to an existing record's snapshot, with two exceptions: a `merge-window` run the listener marks as the merge window's own, in place of no run or of an earlier marked run, is left out of the snapshot (`State.snapshot`), and on a settled head it re-arms the record but keeps the verified `settled_hash`; a `merge-bot` run the listener marks as the merge bot's own, in place of no run or of an earlier marked run, is left out of the snapshot too, and re-arms nothing, a settled head included.
  Either marked run in place of an unmarked run of its name re-arms the record and clears `settled_hash` (`cistore.Store.applyCheckRun`).
  Restoring `app_id` and `started_at` alone writes them without changing the generation, claim, quiet period or settled hash.
  Only the listener marks a run (`ENVOY_MERGE_WINDOW_APP_ID`, `ENVOY_MERGE_BOT_APP_ID`); Dispatch's writer keeps a stored mark and sets none.
  The listener gives a verify claim a random `id` when it takes the claim (`ClaimSettlement`), and sets `settled_hash` only when it publishes a verified settlement, or settles a verified snapshot again (`MarkSettled`).

- With `ENVOY_CI_VERIFY=on` on the listener, a head's settlement is published only after a GitHub read that began after the listener asked for one (`packages/envoy/internal/cistore/verify.go`, `cireconcile.Reconciler.Verify`).
  A record cannot tell "no more checks" from "their webhooks never reached me": on 2026-11-22 the listener answered GitHub 503 for about a minute while NATS moved, a pass then wrote the runs that had finished in that minute, and the store announced `checks settled` on heads whose CI GitHub was still running.
  When a head is ready to settle and the listener holds its claim, the listener publishes nothing yet: it writes a verify request, the key `verify.<the record's key>` of the CI bucket, naming the claim's random ID as `claim_id` and its generation as `generation`, and keeps the KV revision that write got.

- The verify loop (`cireconcile.Reconciler.Verify`) runs every 5 seconds (`cireconcile.VerifyInterval`) in each Dispatch process whose roles include `worker`: it lists the verify requests, each at the revision the bucket holds it at and with the identity of the stream it was read in, and at most once a minute the read requests (below), with no lease; a pass that lists none takes no lease and logs nothing.
  It lists the verify requests from the process's one watch of the verify keys (`cistore.VerifyWatch`), which the first pass makes and which follows every put and delete of the bucket for the process's life: a new watch of the bucket's last message on each key starts at the stream's first sequence, and every answered request leaves a delete marker for the bucket's 7-day TTL, so the server serves each new watch by walking the stream from its oldest verify message.
  Six events make a new watch, a walk of the bucket whole: the bucket deleted and created again; the watcher ended (its connection closed, or nats.go met a failure it does not retry while it made its ordered consumer again); a read whose scan delivers nothing for 8 seconds; a read whose completion check cannot read the bucket's stream; reads of the stream failing without a break for 30 minutes; and a read of the stream answered "stream not found" for the stream the watch reads.
  The watcher's own re-reads wait a backoff of 5 seconds, doubled at each up to 2 minutes and from 5 seconds again once a read completes (`kvwatch.WithRereadBackoff`, which also sets the 8-second scan idle timeout, `kvwatch.BackoffScanIdleTimeout`), and the watcher stops the read it is to re-read when it arms one, which deletes that read's consumer, so no consumer of the watch is left to nats.go in the wait; a listing makes the watcher again when it ended, when its connection closed while a re-read waited, or when a read of the stream was answered "stream not found", by the same backoff: at once, then after 5 seconds, doubled at each up to 2 minutes, and at once again after a listing has found the watch following.
  So a hub that stalls costs each process at most one walk of the bucket whole every 2 minutes once the backoff has reached its cap, starting from 5 seconds again after each read that completes.
  After a NATS reconnect, and at each check of the consumer's idle heartbeats, every 10 seconds, that heard nothing since the check before, nats.go makes the watch's consumer again from the record after the last verify record it delivered, and the server walks every block written since that record, the bucket whole for a watch that has delivered no record yet; a read whose scan delivers nothing for 8 seconds is stopped then, before nats.go's first check, 10 seconds after the consumer's create, and the shutdown deletes the consumer.
  A listing waits up to 4 seconds until the watch follows the bucket, its first read or the read a repair or a re-read began, and answers an error if it does not by then; it forgets a request the bucket stored longer ago than the bucket's MaxAge, which the bucket expires with no delete marker.
  The watch follows the bucket a moment behind its writes, so a request written as a pass lists may be listed only by the next pass.
  The read requests are listed by a watch of the `read.*.*.*.*` keys of its own, made for the listing and ended once it has delivered them (`cistore.Writer.ReadRequests`), which walks the stream from the oldest read message as a new watch of the verify keys does; so the loop lists them at most once a minute (`cireconcile.ReadRequestInterval`), one walk a minute in each process, and a second under the lease (below) only where the first found some, where a listing every 5 seconds would cost twelve.
  A read request waits 10 minutes before the listener writes it and is no answer a listener holds a settlement on, so the minute costs nothing a person sees.

- A verify pass that lists some requests takes the lease `ci-verify`, its own reservation of the lease pool and apart from the pass's own, and lists the verify requests again under it, and the read requests again where it listed some, one more walk in a minute with read requests to answer.
  Another process's pass may have answered and deleted some of the first listing's requests before this pass took the lease, so the pass answers only what it lists under the lease.
  The watch follows the bucket a moment behind its writes, so a request deleted just before the lease can still be listed.
  A second handling of it writes no second stop or answer and deletes no newer request, since those writes are guarded, but it can read the head from GitHub again or, for a former head, mark the pull request's issues again.

- Under the lease, the pass answers the verify requests first, and reads each head from GitHub whole:
  every page of its check runs and check suites, and of its commit statuses where the token holds Commit statuses, sending the ETag of the last kept answer for a repeated GET.
  Where the record lacks the facts of a GitHub Actions suite of the head's runs, it lists the head's workflow runs too, as the pass does (`readWorkflowRuns`), with the same conditional-read behavior.
  Each write the pass makes to the CI bucket under that lease waits at most `cistore.RecordWait` (4 s) for the bucket's answer, as the CI writer's other writes do:
  the delete of a request it answered or read (`DoneVerifying`, `DoneReading`) and each compare-and-swap of a record outside the batched writes (`MarkHeld`, `RetireVerify`).
  The listings under the lease each wait at most `cistore.RecordWait` (4 s), before the pass's 30 seconds start.
  Once 30 seconds have passed under the lease after them, the loop starts no more requests.
  A request already in progress can finish within its own 25-second budget.
  A request that exhausts that budget stays queued and backs off like other transient failures, so later heads can be read.
  A request the pass did not start does not back off.
  A head whose full read still takes more than 25 seconds keeps retrying on that schedule; no partial read counts as an answer.
  The lock can therefore cover up to 55 seconds of work after the listings, plus separately bounded cleanup such as rolling back a head transaction and unlocking the lease.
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

- While another App's check suite of the head has not completed and has a positive `latest_check_runs_count`, the loop writes what it read and no answer.
  A GitHub Actions suite that has not completed and has a positive `latest_check_runs_count` holds the answer while one of its runs on the head is unfinished, while its newest change is inside `actionsSuiteQuiet`, or while one of those times is missing.
  The newest change is the latest of the suite's `updated_at` and its runs' `completed_at`.
  Once quiet, a whole read can answer when no run of the suite is unfinished and, where this process has a prior set of its run ids, none was added since that read.
  The loop logs `ci verify answered past an open GitHub Actions suite whose runs all completed` with the suite and its newest change.
  [`judgeSuites`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/cireconcile/verify.go) defines the hold reasons and the next read's wait.
  A held head is read again at that wait, unless the loop retires its episode as obsolete (below).
  The INFO line `ci verify held its answer: GitHub still runs a check suite of the head` names the suite, the reason and the wait.
  Each process whose roles include `worker` keeps a head's last-read run ids with its other verify state until it answers the head or retires its episode, or until `verifyForget` after its last held or failed read.
  The `ci-verify` lease goes to whichever process wins it at each pass, so a read compares against its own process's ids.
  After a restart, after answering the head or retiring its episode, or before that process has read the head, it has no prior set.
  A set older than another process's holds the answer at least as often, since the run listing keeps every attempt (`filter=all`), and the times still hold the head whatever the set holds.
  For a failed whole read, the loop gives an episode up only for a failure no later read mends, at once: the App not installed on the repository, GitHub's 404, 410 or 403 with no rate limit behind it, a page past the response limit, a listing past 100 pages, or the answer's own write past the record's bound.
  It logs one ERROR, `ci verify gave up an episode: no later read of the head mends its failure`, marks the issues that hold the head's pull request where the head is still that pull request's open head (`check_states_owe_pull_request`), so the check states settler publishes the state the record holds, which the listener will not settle, then deletes the request at its revision, and deletes every later request of that episode unread.
  A mark that fails is logged, and the request stays for the next pass.
  A write of what GitHub answered past the record's bound is no failure: the store writes the record marked Overflowed, which never settles, and the listener lets its claim go when it sees that.
  The loop deletes an answered request only where the key still holds it at that revision (`cistore.Writer.DoneVerifying`), so a request written meanwhile stays for its next read; a request it deleted, or found gone, leaves the watch at once, so one removed with no delete marker, by a purge of its key, is not listed again.

- **A running-suite request whose head is no longer current.**
  This path requires a running-suite hold; Dispatch also retires requests for recorded former heads without reading GitHub.
  The request must name a nonempty claim ID, and Dispatch must have a readable `pull_request_heads` row for its own repository and number.
  Neither the row's state or SHA nor a list of pull requests at the SHA proves currentness.
  Dispatch makes one unconditional `GET /repos/{owner}/{repo}/pulls/{number}` of that request's own pull request, with the whole verify read's installation token, client and counter (`readNamedPull`, under `githubapp.Unconditional`): the conditional-read cache keeps none of its answers, so each such read is GitHub's whole answer of that moment.
  Each process whose roles include `worker` makes at most one such attempt each 30 minutes for the exact owner, repository, number, SHA, request revision, episode and stream, failed attempts included (`verifyCurrentnessInterval`).
  It remembers attempts only while their requests remain listed.
  After a restart or a lease handover, the new process can make one more read of each held request at its first pass, and then keeps the same 30-minute bound.
  The held request's whole verify reads still run as the suite hold above times them.
  The read sends nothing under an App or installation budget limit or after its context is cancelled, and the pass's reactivation read (above) follows the pass's pacing and request count.
  Only HTTP 200, the same decoded number, a present `state` and `head.sha`, and either `state` `closed` or `state` `open` at another SHA prove the request obsolete.
  Every other answer keeps the hold: a current head, also one moved away and back, a wrong number, missing fields, malformed JSON, a timeout, 404, 403, 429 or 5xx, or a missing or unreadable row.
  A request with no claim ID keeps its existing hold without a named-pull read.
  Before it stops the episode, Dispatch takes the pull request head lock and confirms that the stored head and its version still match what it read before asking GitHub.
  On obsolete evidence, `cistore.Writer.RetireVerify` checks the stream and compares and swaps the record, checking its guard again on every retry.
  The guard requires an unsettled, unanswered verify claim at the request's generation and with its claim ID, so a record deleted and created again cannot be stopped by its predecessor's request.
  Refresh and takeover keep the ID and do not prevent the stop.
  Dispatch uses the claim's stored hash rather than rehashing a record that another listener build may hash differently.
  The stop clears the claim, moves the generation, sets `verify_stopped`, counts `verify_stops`, and sets `verify_retry_at` to zero.
  Dispatch deletes the request at its revision only after the stop committed or the guard found the episode already ended; an answered or refused request, or any error, is not deleted.
  This path never calls `MarkVerified` and authorizes no settlement.
  Each retirement logs one INFO, `ci verify retired an obsolete episode`, with `repository`, `pr`, `sha`, `request`, `episode`, `stream`, `pull_read_at`, `pull_status`, `pull_number`, `pull_state`, `pull_head_sha` and `stop_revision`.
  Where the guard finds the episode already ended, the stop writes nothing, and the INFO is `ci verify found an obsolete episode already ended`, with the same fields but `stop_revision`.
  A failed delete retries that exact request with no GitHub read, going back through `cistore.Writer.RetireVerify` so the bucket's stream and the record's guard are checked again before `DoneVerifying` runs.

- The listener publishes once the record's `verified_rev` is at or past the revision of its episode's request and below the record's own revision, its `verified_stream` is the bucket's stream now, the record is still ready to settle on what the read merged in, and the record still carries the exact claim ID, generation and snapshot it asked under, as the listener last wrote it (the claim's `claimed_at`), with more than 30 seconds of the claim's life left; that check reads the record fresh, and it is the authorization point (`cistore.Store.ClaimStillHeld`).
  An authorization read that fails keeps the wait and looks again a second later.
  An ordinary CI run the read found unfinished re-arms the record, which moves its generation and takes the claim away, so nothing is published and the head waits for that run; an answer for a claim that has gone authorizes nothing, and the record's next claim writes a request of its own, which no earlier answer reaches.
  Within a surviving claim ID, the claim's generation, not its snapshot, records changes: a record whose runs or statuses change and come back to what they were no longer carries it, though it hashes as it did.
  A deleted or expired record can be recreated with the same generation, snapshot and clock, but its next verify claim has a fresh ID, so an earlier incarnation's request and holder authorize nothing.

- Only the listener marks a run as the merge window's own; Dispatch's writer marks no run.
  The run must be named `merge-window`, and its App must match the listener's `ENVOY_MERGE_WINDOW_APP_ID`.
  A marked run is left out of the snapshot.
  While a head's claim waits on its verify answer, a marked run that replaces no run or an earlier marked run moves no generation and writes no request; one that replaces an unmarked run of its name re-arms the record as an ordinary run does (`cistore.Store.applyCheckRun`).
  The settlement published on the answer names the window's newest run.
  On a settled head a marked run re-arms the record.
  If that snapshot was verified, the listener settles again without a verify request because the CI runs have not changed.
  A settlement published with verify off establishes no verified snapshot (`cistore.State.SettledHash`), so it cannot authorize a later no-request settlement.
  Every settlement still requires a ready record: `cistore.Store.ClaimStillHeld` refuses overflowed records and unfinished runs, including the window's.
  With `ENVOY_MERGE_WINDOW_APP_ID` unset, the listener marks no run.
  A record's newest run of the name keeps the mark it holds at every write of the same `CheckRunID`, including an absent mark (`cistore.Store.applyCheckRun`).
  A window run first found by Dispatch after a lost webhook is ordinary while it is the newest run of its name, and can re-arm the head once.
  An otherwise unchanged observation of that run from a later webhook preserves the absent mark and does not re-arm the record merely to restore it.
  Changes to its timestamp, status, conclusion or URL still re-arm the record as ordinary observations.
  An older run the record keeps beside the newest (`cistore.State.Runs`) takes the mark from any copy that carries one (`cistore.State.keepRun`).
  Dispatch's writer keeps the runs of the merge window's App (`DISPATCH_APP_ID`) out of the record's runs by App (`checks_by_app`), marked or not, as the listener keeps its own App's (`cistore.WithWriterMergeApps`).

- Only the listener marks a run as the merge bot's own, as it marks the window's.
  The run must be named `merge-bot`, and its App must match the listener's `ENVOY_MERGE_BOT_APP_ID`; the listener logs `merge bot run marked` with the head and the run id.
  The run passes on a head only after the head's group passed, and a group takes only approved heads, so no settlement waits on it: a marked run in place of no run or of an earlier marked run is left out of the snapshot, takes no claim away, writes no request, and settles no settled head again; in place of an unmarked run of its name it re-arms the record and clears `settled_hash` (`cistore.Store.applyCheckRun`).
  A settlement published for another change still names it.
  With `ENVOY_MERGE_BOT_APP_ID` unset, the listener marks no such run; the newest run of the name keeps its stored mark and an older run takes the mark from any copy, as for the window's.
  Dispatch's writer keeps the `merge-bot` runs of App 5341240, the App it posts them from, out of the record's runs by App, as it keeps the window's.
  A listener or Dispatch replica of an earlier release drops `merge_bot` at its next write of the record, after which the run counts as ordinary while it is the newest run of its name: it re-arms a settled head, which is published again naming the run.
  So set `ENVOY_MERGE_BOT_APP_ID` in an apply of its own, after every listener and Dispatch replica runs this release, and unset it before rolling Dispatch or the listener below this release.
  A Verification check cannot take a run named `merge-bot` or `merge-window` as its CI proof: Dispatch refuses such a `ci_check` with `400 INVALID_CI_CHECK` on every API write, and settlement removes it from a browser's write and from a stored document with a `block.invalid` event (`docs.CICheckRule`, `contracts.SelfDependentCheck`); until then the check is an ordinary one, never proved by that run.

- The listener writes one request for each verify claim's ID and generation and never writes it again, so Dispatch's answer counts however long it takes without the listener adding GitHub reads by rewriting a waiting request.
  A claim that runs out keeps its request only while its ID survives: refresh and takeover preserve that ID, and a restarted listener adopts a stored request only with the same nonempty ID and generation.
  After a stall longer than the claim's life, the listener takes its claim again and waits on the same request; a restarted listener, or another one, takes the claim over with a compare-and-swap of its `claimed_at`, keeping its ID and generation (`cistore.Store.TakeOverClaim`).
  The earlier holder can no longer authorize a publication, refresh, give up, release or mark that claim.
  A publication already authorized can still finish after the takeover, but its delayed release or mark cannot change the successor's claim.
  A matching request is also adopted when its Put succeeded but the reply was lost.
  A legacy claim, or one whose ID an older writer dropped, must first be reclaimed.
  Reclaim moves the record's generation, so an earlier generation-only holder can no longer authorize, refresh, give up, release or mark it.
  A later pass claims the moved record with a fresh ID and request, never an authorization fallback.
  All ownership checks keep strict ID equality.
  With an older Dispatch that drops claim IDs, a listener of this build settles no head with verify on.
  Dispatch keeps its own retries after failures and while check suites run.

- Deploy Dispatch before this listener release.
  Follow the merge and deployment gates in [CI listener rollout](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/deploy/README.md#ci-listener-rollout), including the `/healthz` commit check and the listener-first rollback below the record-writer release.
  A first-release replica can still hold a claim during a rolling listener update.
  After a newer replica writes a marked run, that holder can wait up to `verifyClaimWindow` (4 minutes).

- While the request waits unanswered the listener keeps its claim: every 2 minutes it refreshes the claim, which lives twice the debounce or `verifyClaimWindow` (4 minutes) with verify on, whichever is longer, logs `checks verify request unanswered; the head is not announced until Dispatch answers` at WARN, and reads whether the bucket still holds the request.
  At each 5 of those 2-minute looks in a row, 10 minutes, it also logs one ERROR, `checks verify still unanswered; the listener keeps the head's claim until Dispatch answers`, naming the head and how long it has waited.

- Each time Dispatch's verify loop holds its answer because GitHub still runs a check suite of the head, it writes the request's revision as the record's `verify_held_rev`, the bucket's stream identity as `verify_held_stream` and Dispatch's time as `verify_held_at` (`cistore.Writer.MarkHeld`).
  Within one stream a hold never moves back to an earlier request; a hold of another stream, as one written across the bucket's deletion and re-creation, is replaced whatever its revision, as `verified_rev` is.
  A hold that fails logs `ci verify did not write its held answer` at WARN, and one that changes no record logs `ci verify wrote no hold of its held answer: the bucket holds no record of the head, or a hold of a later request` at WARN.
  A listener look that finds a hold of its request newer than the last one it counted logs `checks verify request held; Dispatch read that GitHub still runs a check suite of the head` at INFO in place of the WARN, and starts its count of looks towards the ERROR again.
  The listener counts only a hold of the stream its request is of, which it reads just before it writes or finds the request: a hold of an earlier bucket's request that lands after the bucket was created again counts for nothing.
  A stream it cannot read logs `checks verify stream not read` at WARN; the wait still gets its request, counts no hold, and reads the stream again at its next look, so until a read succeeds its ERROR comes as for a request Dispatch never answered.
  So a head whose suite GitHub still runs logs no ERROR however long the suite runs, and the ERROR means 10 minutes in which Dispatch neither answered nor held the request: its loop is down or behind, or cannot read the head.

- When the bucket no longer holds the request, the listener reads the record fresh, since Dispatch writes its answer before it deletes the request it answered.
  If Dispatch already retired the episode with a guarded stop (A running-suite request whose head is no longer current, above), the claim is gone: the listener drops its wait without publication or an ERROR.
  Even if the listener reads the deleted request before its cache sees the stop, its own guarded give-up finds the claim gone and writes and logs nothing.
  A cache still behind the stop at the episode's 10-minute look can still log the unanswered ERROR above, and so can a request Dispatch has not reached within 10 minutes.
  With no answer and no retirement stop, Dispatch deleted the request when it gave its read up, and the listener gives the episode up: one ERROR, `checks verify gave up; the head is not announced until Dispatch answers a later episode`, the claim released and the record marked (`verify_stopped`, `verify_stops`, `verify_retry_at`).
  After a retirement, the listener does not start another episode for the stopped snapshot on a timer.
  After the listener's own give-up, it waits 5 minutes after the first stop of a snapshot, twice as long after each further stop, up to 30 minutes; then a new episode asks.
  A new observation that changes the snapshot, or Dispatch's guarded clear after a whole read and fresh currentness evidence (A stopped head that is current again, above), ends the stop at once; the next episode starts as any other does, once the head is ready and quiet for the debounce.
  A head whose last observation is the bucket's TTL (7 days) old is given up for good at the request's next 2-minute look, so its record expires unless Dispatch takes it up and proves it current.
  With Dispatch down nothing is published, except where a marked run re-arms a settled head whose snapshot was verified, which settles again with no verify request (above); each waiting head is published once Dispatch answers, with no new observation of it.
  A wait the listener drops deletes its own request only where no claim can adopt it any more: the record is gone, carries another claim ID or generation, is settled, or is no longer ready.

- Verify retirement and reactivation need no change to the listener and no rollout order of their own.
  A listener that mints no claim ID keeps the running-suite hold for all its requests; a listener that mints IDs gets retirement.
  A writer that drops the three stop fields only makes a head ask again sooner.
  Rolling Dispatch back leaves existing stops in place:
  a stop with a retry time waits for it, and a stop with no retry time stays until a new observation changes the snapshot, a guarded clear succeeds, or the record expires.
  A binary rollback can leave `ci_head_version`, `ci_read_version`, and the trigger installed.
  Run the down SQL only after every Dispatch instance runs a build that does not use the columns.
  The version remains recorded; reapply the up SQL before upgrading again.
  The record-field rollout gates above (Deploy Dispatch before this listener release) still apply to the listener's claim-ID and verified-snapshot behavior.

- A read takes the commit statuses of a head only where the App's token for that repository holds Commit statuses at read (`githubapp.Client.RepositoryTokenWithStatuses`).
  An installation-token mint asks only for the reads that installation grants at read or write, within actions, checks, contents, issues, metadata, pull requests and statuses.
  A missing read is omitted from the token request, so it does not stop the installation's other reads.
  An installation that grants none of those seven reads gets no token and the error names them: Dispatch never sends a mint request without permissions, because GitHub answers one with every permission the installation holds.
  The client reuses grants read less than ten minutes ago by a repository or installation-list lookup; a mint without a fresh grant first reads `GET /app/installations/{id}` under the App JWT, and caches that answer for the same ten minutes.
  A mint with a fresh cached grant makes no extra GitHub lookup.
  A mint GitHub refuses, such as a `422` for a read removed from the grant since the client read it, drops the cached grant, so the next mint reads the grant again.
  Dispatch refuses a token response that grants more than that mint asked for, before the token can be handed out, cached or registered with the rate counter.
  A read decides Commit statuses from the token's own `permissions` in the mint response (`POST /app/installations/{id}/access_tokens`), not from the installation's separately cached grant.
  It lists them after the head's check runs and check suites, before it records any of the three: `GET /repos/{owner}/{repo}/commits/{sha}/status`, at `per_page=100`, page by page (`readWhole` and `record`, `packages/envoy/internal/dispatch/cireconcile/heads.go`).
  A status in `success`, `failure` or `error` is recorded through `contracts.NormalizeStatusObservation` (which the CI reconcile reaches through `githubRepoStatusObservation`), and a `pending` one is not; the record keeps the newest status of each context (`recordStatus`, `packages/envoy/internal/cistore/cistore.go`).
  A failed status read costs the head its statuses alone, named at WARN, `ci reconcile read no commit status of a head`, and a rate limit stops the read, as at any request.
  With `ENVOY_CI_VERIFY=on`, the verify read before each announcement is what takes a settled head's statuses: a required status that lands before the head's last check run completes, as a GitHub Actions `ci` status can land seconds before the job's last check run, is written by that read, which moves the record's snapshot, so the listener asks again and the settlement it publishes names the status.
  With `ENVOY_CI_VERIFY` off, the listener's default, a head that settles from its webhooks gets no extra GitHub read.
  Dispatch reads commit statuses when the reconcile pass reads an unread head or the verify loop answers the listener's request.
  Keep `ENVOY_CI_VERIFY=on` wherever legacy settlement needs that verification until the guarded listener is ready for the [CI lane switch](/legion/dispatch/server/ci-lane/#recovery).

- The shared GitHub rate limits in `github_rate_limits` are read before the pass and before each head it reads from GitHub.
  The first limit in force ends the pass, leaving unreached heads for the next pass.
  Reads are held under the App's scope and the installation's.
  The pass records no limit of its own beyond that: the App client records GitHub's own answer, as every process's App call does.

- A deployment bounds each pass at its loop's interval.
  A pass its bound ends logs its line and leaves unreached heads for the next pass.
  A test process can replace the bound without changing the loop's period.

- A pass logs one INFO `msg="ci reconcile pass"` line: `heads_unread`, `heads_recorded`, `heads`, `records`, `rate_limited`, with `rate_limit_scope` and `rate_limit_until` when it stopped at one, and then `requests`, `heads_failed`, `heads_waiting`, `heads_answered`, `heads_held`, `heads_given_up`, `listener_marks`, `marks_read`, `first_head`, `last_head`, `deadline_reached`, `duration`, `read_requests_read` and `read_request_requests`.
  A pass whose CI record writer does not bind logs `ci reconcile pass bound no CI record writer` at INFO instead, with the error, and takes up nothing (`Reconciler.Pass`, `packages/envoy/internal/dispatch/cireconcile/pass.go`).
  `heads_unread` is the heads the pass took up: the open heads an event left unread for CI, and beside a listener of the release before, where the process knows which listener ran in the last hour, every open head it took up, stamped or not; `heads_recorded` is those of them whose record carried them already, which cost no GitHub call, and `heads` those it read from GitHub whole; `first_head` and `last_head` name the first and the last of those, each `owner/repo#number`.
  `requests` is the GitHub requests the pass sent for those heads, and `records` the records it changed, one for each head whose record a write of the pass changed: a head's runs, its suites and its statuses all write the one record of that head (`cistore.Key`).
  `heads_failed` counts the heads whose read failed, `heads_waiting` those whose record carries nothing after their read (no webhook has marked it, it holds no check run, or it still holds a verify stop the pass did not clear), both left to read again, `heads_held` the heads the pass left out because they wait still, and `heads_given_up` those stamped for a failure no later read mends.
  `heads_answered` counts heads whose own read supplied a stamp; `heads_waiting` excludes them.
  `listener_marks` says whether the pass ran beside a listener that marks records (`true`) or beside one of the release before (`false`), as it stood once its read of the marks ended, which decides whether a head whose record carries nothing waits or is read at the next pass (A head the pass reads again, above); `marks_read` says whether that read succeeded.

  `read_requests_read` is the number of requests this process's verify loop answered with a whole read since the line before, and `read_request_requests` counts the GitHub requests those reads sent, answered or not (`cireconcile.Reconciler.read`).
  A process that answers read requests and runs no pass writes no pass line, so each answer's requests are also on its own line, `ci verify read a held head from GitHub`, and the hourly App check's requests are counted only in the rate reading, under `ci_reconcile`.
  The [configuration reference](/legion/dispatch/reference/configuration/) describes `DISPATCH_TEST_CI_RECONCILE_INTERVAL` and the independent `DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE`.
  Only a test process takes the deadline override, never a real deployment; its setting row owns the accepted forms, and a build's `settings` subcommand prints the settings that build takes.
  A test waiting for a complete pass uses its own give-up moment rather than letting a short loop period interrupt that pass.

- Every pass also records itself in `ci_reconcile_passes`, which is that line in a table anyone can read a day later, and one thing the line does not carry: how the pass ended.
  The pass writes its row when it starts, with its process's `server_processes` instance id and the moment it started, and fills the rest in when it ends: the end time, four counts its line carries (`rest_requests`, the line's `requests`; `records`; `heads`; and `heads_known`, the line's `heads_unread`) and how it ended (`complete`, `deadline`, `rate_limit` or `cancelled`, which are the whole set the column's check allows).
  `heads_known` keeps its name and now counts the heads a pass took up, the line's `heads_unread`, where the release before counted the open heads its listing knew.
  The columns the release before this one also filled — the GraphQL queries and points, the REST reads answered `304`, the heads read over REST and the cursor — belong to the open pull request listing that release walked, and this release leaves them null: the release before still writes them while the two serve side by side, and no answer reads them.
  The start and end writes both run on a bounded context of their own, never the pass's, exactly as a lease's own statements do (`duty.LeaseCall`): the pass's context is the thing that has just expired for the pass this record matters most for, a write made on it would land nowhere, and a shutdown that cancelled the start write's read of the row's id would part the pass from a row Postgres had already committed.
  A pass whose process is not registered yet writes no row at all, which is the first pass or two of a process: the loops start before `processes.Register` returns, since registration waits out a live peer whose signing keys do not match.
  A pass whose start write gets no connection from the shared pool within `duty.LeaseCall`'s 5 seconds writes no row either and logs `ci reconcile pass recorded no start`.
  A pass its process's shutdown cancelled records `cancelled`, which its own line does not say (`deadline_reached` names the pass's own bound and nothing else): the row is read a day later, and a reader of it must not take an interrupted pass for a finished one.
  The pass that ends deletes every row older than 48 hours, so one pass every five minutes leaves about 576 rows and the prune needs no loop of its own.
  `GET /api/v1/ci-reconcile/passes` answers the last 24 hours of them, newest first (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
  A row with no end time reads as `running` only while its process is live by the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), the `ci-reconcile` lease is held, and it is the newest row; otherwise it reads as `ended_without_completing`, which is a process killed between a pass's start and its end.
  No one of those three decides it alone: a killed process counts as live for up to a live window, a lease is held by any session the database has not reaped, and neither notices a row a later pass has overtaken.
=======
  No pass and no verify read asks GitHub about a former head of an open pull request, a head a `synchronize` push of its current open lifetime replaced (`pull_request_former_heads`, [migration `20261206090015`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261206090015_pull_request_former_heads.up.sql)): a later head's run never counts at it, and its record keeps what it held when the pull request moved on.
  This is the check states design's own rule, not a gap: a result missed at a former head stays missed.
  The pass and the verify loop judge a head by the one row of its pull request that wins across the case spellings of its repository, the first in the order of the repository, as `check_states_owe_pull_request` reads it (`authoritativeHead`), so a request in another letter case does not answer for the pull request.
  The pass checks that the head is still current right before its first request of the head, and again under the lock every write of the pull request's head row takes (`delivery.LockPullRequestHead`) before it writes what GitHub answered (`writeUnderHeadLock`), so a push that moves the pull request while GitHub answers leaves the former head's record as it was; no GitHub request is made while the lock is held.
  A write the pass gave up on that still lands on the NATS server after it returned is the one write the lock does not order, and it lands on the former head as a late webhook does.
  The verify loop deletes a read request of a former head unread.
  A verify request of one it never answers: it ends the episode as the listener's protocol has Dispatch end one it will not answer, with a guarded stop on the record (`cistore.Writer.RetireVerify`), and deletes the request only once the stop commits or the episode is found ended (`verifyFormer`), so the waiting listener drops its claim with no give-up ERROR.
  The verify loop confirms that the head is still former under the pull request head lock and holds the lock through the stop.
  The issues that hold the pull request are marked once, so the settler publishes what the record holds there: for a stop the loop commits, by the CI record watch, which marks a stopped episode's record as it marks the listener's own give-up; for every other outcome, by the loop itself.
  Only a stop the loop commits logs the INFO `ci verify ended the episode of a former head`, with `stop_revision`; an episode it finds ended, as a second handling of the request finds it, writes no stop and logs `ci verify found the episode of a former head already ended`, without `stop_revision`.
  A stop or a mark that fails leaves the request for the next pass; an episode no retirement may end, a request that names no claim among them, keeps its request with its listener and is marked again at most once each 30 minutes.
  Every other verify request it reads and answers, a head whose pull request's row says closed, merged or moved on included: such a row can lag GitHub, the listener holds the head's claim until Dispatch answers, and only a fresh read of the request's own pull request stops that episode instead (retiring an obsolete episode, below).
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

- **A head the listener holds on a run whose end may be lost.**
  The listener's summary loop names a record held with no event for 10 minutes (`checks held`, the held line).
  Where that record waits on a check run that has not finished or a suite that holds it (`waitsOnAnEnd`, `packages/envoy/internal/cistore/cached.go`), and a webhook marked it (`cistore.State.Webhook`), it also writes a read request, the key `read.<the record's key>` of the CI bucket, naming the head (`packages/envoy/internal/cistore/read_requests.go`).
  It asks again for the same snapshot only after a wait that doubles at each ask, from 20 minutes up to 6 hours (`readAskAfter`, `readAskMax`), so a head GitHub keeps running for days costs a read at 10, 30, 70, 150, 310 and 630 minutes after its last event and then one each 6 hours; an observation that changes the snapshot starts the count again.
  A request is written only where none is pending, so two listener replicas write one.
  A record held for another reason — one that holds no check, overflowed, or holds finished checks with no run id — asks no read, since a read of GitHub mends none of those.
  Nor does a head-gated listener's leftover the loop holds back (`verdictHeld`, `legacy` on the held line), which only a change to the record settles.
  A record without the webhook mark asks no read either, a fork head's waiting for approval among them: Dispatch's pass reads its head on its own wait (above).
  The verify loop (below) lists the read requests beside the verify requests and answers each: where Dispatch's own row of the pull request says it closed or merged, names the head one of its former heads (A former head, above), or holds another head it learned after the listener wrote the request (`event_at` after the request's own time), it deletes the request unread; otherwise it reads the head whole, writes what it read by the record's own rules, and deletes the request at the revision it listed (`cistore.Writer.DoneReading`).
  A row that holds another head it learned before the request may be the older one, as when that head's `synchronize` delivery was lost, so that head is read.
  A run GitHub finished then reaches the record and the head settles; one GitHub still runs leaves the record as it was, and the listener asks again after its wait.
  A read that fails is read again after the verify loop's own backoff; one no later read mends deletes the request and logs `ci verify gave up a read request`.
  The caller attribution and per-answer log fields of a read request are documented on `cireconcile.Reconciler.Verify` in `packages/envoy/internal/dispatch/cireconcile/verify.go`.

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
  Dispatch continues to read an unapproved fork head on the same wait while its pull request stays open at that commit.
  Dispatch writes such a suite with the status `waiting` (`approvalWaitStatus`, `recordSuite`), its conclusion `action_required` and its `no_pull_request` kept, so it holds by the first rule; a listener's webhook writes it so too.
  A listener of the release before #6376 keeps a suite's status and holds GitHub Actions' suite that has not completed, so it holds such a head as well, where with `no_pull_request` alone, which it drops at its next write, it settled the head green; so Dispatch may deploy before the listener.
  The write replaces the same suite that a writer of the release before wrote `completed` at the same `updated_at`, since a suite is ordered by the status GitHub reported for it (`reportedStatus`), and GitHub's approved suite, at a newer `updated_at`, replaces it.
  A record that a listener of the release before writes again loses the suite's `no_pull_request` and the record's `webhook` mark, and Dispatch's next read writes the suite's back; that write moves neither the settlement nor the quiet period (`recordSuite`), so it voids no claim of that listener and starts no read loop.
  A record that lost the mark is read by the pass as a head the pass reads again (above), which costs reads and loses no CI.

- A read of one head is every page of its check runs (`filter=all`) and its check suites, and of its commit statuses where the App's token holds Commit statuses (below), one request after another with `cireconcile.RequestPace` (500ms) between two of them.
  Before it, the App client looks the repository's installation up where its cache lacks it, and mints a token where it holds no live one for that installation, first reading the installation's grant where that has left its cache (`githubapp.Client.RepositoryTokenWithStatuses`); it keeps an installation and a grant `installationsCacheTTL` (10 minutes) and a token until shortly before it expires.
  Each read is still made, but where the client kept the page's last answer, it makes the request conditional on that answer's `ETag` (`githubapp.ConditionalReads`), so an unchanged page is answered `304`, which GitHub charges nothing for, and the read answers the page as GitHub last gave it.
  The client keeps no answer over 1 MiB, even when the reader accepts a larger body, so such a page costs a full, charged request each time.
  A `304` whose own `ETag` selects that cached answer under RFC 9111 §4.3.4 updates the stored headers and validator for later reads, within the same byte bound; an unmatched or late validation leaves the cache unchanged and cannot overwrite an answer replaced or evicted while it was in flight.
  The comment, close-event, commit, file, commit-pull, suite-check-run, annotation and App-installation listings check the page after a full replayed page even when its kept Link is stale.
  A head's own readers, including its workflow-run listing, need no extra probe: growth changes the page's `total_count` or its newest-first body, so GitHub answers with the new page rather than a `304`.
  Where the record lacks the facts of a GitHub Actions suite of the head's runs, it also lists the head's workflow runs (`/repos/{owner}/{repo}/actions/runs?head_sha=`, at most 10 pages, `readWorkflowRuns`) and writes each suite's workflow file, event, run id and attempt before the runs.

- Each run and each completed suite is recorded through the mapping a webhook's own body goes through, so a read over a run the listener already recorded changes no record, with three exceptions: it restores the `app_id` and `started_at` an earlier writer dropped; where a check keeps no concluded run while its own run is skipped or unfinished, as a record written before that field or rewritten by an earlier release holds none, it records the older concluded run it reads as that check's concluded run (`cistore.Check.Concluded`); and on a check of ci-ok's whose own run began at or after `contracts.CIOKEvidenceEnd`, it keeps the newest completed run of that name that began before then (`cistore.Check.BeforeCIOKEnd`, `foldBeforeCIOKEnd`).
  Restoring only `app_id` and `started_at` writes the record without re-arming the head or changing its quiet period; a concluded run moves the snapshot, and a run of ci-ok's kept from before the end changes what the check states settler reads, so either re-arms the head and clears `settled_hash` (`cistore.Store.applyCheckRun`).
  None of these cases publishes a settlement.
  A run GitHub has not finished (queued, in progress, waiting) is recorded too, as its own webhook would have been: a read that recorded a head's finished runs alone would leave the CI store a record of finished checks, and the store would announce `checks settled` for a head whose CI GitHub was still running.
  The record's ordering keeps such a write from taking the head back: a queued or running run never replaces the same run finished, nor a newer run of its name.
  A head's runs are one write of its record, one compare-and-swap (`cistore.Writer.RecordHeadRuns`), so they land together or not at all.
  The same listing then goes into the head's record under each other case spelling of the repository's name that the bucket holds, so none of them holds less than the others.
  A write that fails is named at WARN, `ci reconcile did not land every write of a head's check runs`, with `record_changed`, whether the head's own record changed; the pass counts that record and reads the head again after the wait.
  A write that would take the record past its bound is refused whole: the store writes the record as it was, marked Overflowed, so the head never settles.
  Only a completed suite is recorded: a suite that is not completed can hold the head as a queued run does (`suiteHolds`, `packages/envoy/internal/cistore/cistore.go`), so one left queued with no run of its own would hold it for ever.
  Only the App named by `DISPATCH_VERDICT_APP_ID` can contribute `tester` and `architect` check runs.
  If that setting is unset or blank, Dispatch reads the former name `DISPATCH_REVIEWER_APP_ID`.
  Only a suite whose App can hold a head is recorded, GitHub Actions' (App 15368) or one naming no App (`contracts.GithubSuiteCanHold`), as the listener records only those: another App's suite is no CI result, and written into a settled record it would re-arm it, so the head would be published a second time once the App's run completes its suite, as the merge window's App completes its own when it posts `merge-window`.
  The App is the suite object's own `app.id` as GitHub answers it; every check run is still recorded, whatever its App.
  Like the listener, Dispatch excludes the verdict App's check suites and excludes `legion-verdict` check runs from every App.
  If neither setting names an App, the pass records no `tester` or `architect` runs and leaves out no App's suites by name.
  Set Dispatch and the listener to the same verdict App so both accept `tester` and `architect` check runs from the same App.

- **CI record fields across releases.**
  Each check keeps optional `app_id`, `started_at`, `concluded`, `before_ci_ok_end`, `merge_window` and `merge_bot` fields, a settlement claim keeps an optional `id`, and the record keeps optional `settled_hash`, the last published settlement's snapshot.
  The writer takes a check's App from its observation and keeps its `merge_window` and `merge_bot` marks only while `check_run_id` is unchanged.
  A claim keeps its `id` while it stands.
  A CI change that re-arms the head clears `settled_hash`, as does a change to an existing record's snapshot, with two exceptions: a `merge-window` run the listener marks as the merge window's own, in place of no run or of an earlier marked run, is left out of the snapshot (`State.snapshot`), and on a settled head it re-arms the record but keeps the verified `settled_hash`; a `merge-bot` run the listener marks as the merge bot's own, in place of no run or of an earlier marked run, is left out of the snapshot too, and re-arms nothing, a settled head included.
  Either marked run in place of an unmarked run of its name re-arms the record and clears `settled_hash` (`cistore.Store.applyCheckRun`).
  Restoring `app_id` and `started_at` alone writes them without changing the generation, claim, quiet period or settled hash.
  Only the listener marks a run (`ENVOY_MERGE_WINDOW_APP_ID`, `ENVOY_MERGE_BOT_APP_ID`); Dispatch's writer keeps a stored mark and sets none.
  The listener gives a verify claim a random `id` when it takes the claim (`ClaimSettlement`), and sets `settled_hash` only when it publishes a verified settlement, or settles a verified snapshot again (`MarkSettled`).

- With `ENVOY_CI_VERIFY=on` on the listener, a head's settlement is published only after a GitHub read that began after the listener asked for one (`packages/envoy/internal/cistore/verify.go`, `cireconcile.Reconciler.Verify`).
  A record cannot tell "no more checks" from "their webhooks never reached me": on 2026-11-22 the listener answered GitHub 503 for about a minute while NATS moved, a pass then wrote the runs that had finished in that minute, and the store announced `checks settled` on heads whose CI GitHub was still running.
  When a head is ready to settle and the listener holds its claim, the listener publishes nothing yet: it writes a verify request, the key `verify.<the record's key>` of the CI bucket, naming the claim's random ID as `claim_id` and its generation as `generation`, and keeps the KV revision that write got.

- The verify loop (`cireconcile.Reconciler.Verify`) runs every 5 seconds (`cireconcile.VerifyInterval`) in each Dispatch process whose roles include `worker`: it lists the verify requests, each at the revision the bucket holds it at and with the identity of the stream it was read in, and at most once a minute the read requests (below), with no lease; a pass that lists none takes no lease and logs nothing.
  It lists the verify requests from the process's one watch of the verify keys (`cistore.VerifyWatch`), which the first pass makes and which follows every put and delete of the bucket for the process's life: a new watch of the bucket's last message on each key starts at the stream's first sequence, and every answered request leaves a delete marker for the bucket's 7-day TTL, so the server serves each new watch by walking the stream from its oldest verify message.
  Six events make a new watch, a walk of the bucket whole: the bucket deleted and created again; the watcher ended (its connection closed, or nats.go met a failure it does not retry while it made its ordered consumer again); a read whose scan delivers nothing for 8 seconds; a read whose completion check cannot read the bucket's stream; reads of the stream failing without a break for 30 minutes; and a read of the stream answered "stream not found" for the stream the watch reads.
  The watcher's own re-reads wait a backoff of 5 seconds, doubled at each up to 2 minutes and from 5 seconds again once a read completes (`kvwatch.WithRereadBackoff`, which also sets the 8-second scan idle timeout, `kvwatch.BackoffScanIdleTimeout`), and the watcher stops the read it is to re-read when it arms one, which deletes that read's consumer, so no consumer of the watch is left to nats.go in the wait; a listing makes the watcher again when it ended, when its connection closed while a re-read waited, or when a read of the stream was answered "stream not found", by the same backoff: at once, then after 5 seconds, doubled at each up to 2 minutes, and at once again after a listing has found the watch following.
  So a hub that stalls costs each process at most one walk of the bucket whole every 2 minutes once the backoff has reached its cap, starting from 5 seconds again after each read that completes.
  After a NATS reconnect, and at each check of the consumer's idle heartbeats, every 10 seconds, that heard nothing since the check before, nats.go makes the watch's consumer again from the record after the last verify record it delivered, and the server walks every block written since that record, the bucket whole for a watch that has delivered no record yet; a read whose scan delivers nothing for 8 seconds is stopped then, before nats.go's first check, 10 seconds after the consumer's create, and the shutdown deletes the consumer.
  A listing waits up to 4 seconds until the watch follows the bucket, its first read or the read a repair or a re-read began, and answers an error if it does not by then; it forgets a request the bucket stored longer ago than the bucket's MaxAge, which the bucket expires with no delete marker.
  The watch follows the bucket a moment behind its writes, so a request written as a pass lists may be listed only by the next pass.
  The read requests are listed by a watch of the `read.*.*.*.*` keys of its own, made for the listing and ended once it has delivered them (`cistore.Writer.ReadRequests`), which walks the stream from the oldest read message as a new watch of the verify keys does; so the loop lists them at most once a minute (`cireconcile.ReadRequestInterval`), one walk a minute in each process, and a second under the lease (below) only where the first found some, where a listing every 5 seconds would cost twelve.
  A read request waits 10 minutes before the listener writes it and is no answer a listener holds a settlement on, so the minute costs nothing a person sees.

- A verify pass that lists some requests takes the lease `ci-verify`, its own reservation of the lease pool and apart from the pass's own, and lists the verify requests again under it, and the read requests again where it listed some, one more walk in a minute with read requests to answer.
  Another process's pass may have answered and deleted some of the first listing's requests before this pass took the lease, so the pass answers only what it lists under the lease.
  The watch follows the bucket a moment behind its writes, so a request deleted just before the lease can still be listed.
  A second handling of it writes no second stop or answer and deletes no newer request, since those writes are guarded, but it can read the head from GitHub again or, for a former head, mark the pull request's issues again.

- Under the lease, the pass answers the verify requests first, and reads each head from GitHub whole:
  every page of its check runs and check suites, and of its commit statuses where the token holds Commit statuses, sending the ETag of the last kept answer for a repeated GET.
  Where the record lacks the facts of a GitHub Actions suite of the head's runs, it lists the head's workflow runs too, as the pass does (`readWorkflowRuns`), with the same conditional-read behavior.
  Each write the pass makes to the CI bucket under that lease waits at most `cistore.RecordWait` (4 s) for the bucket's answer, as the CI writer's other writes do:
  the delete of a request it answered or read (`DoneVerifying`, `DoneReading`) and each compare-and-swap of a record outside the batched writes (`MarkHeld`, `RetireVerify`).
  The listings under the lease each wait at most `cistore.RecordWait` (4 s), before the pass's 30 seconds start.
  Once 30 seconds have passed under the lease after them, the loop starts no more requests.
  A request already in progress can finish within its own 25-second budget.
  A request that exhausts that budget stays queued and backs off like other transient failures, so later heads can be read.
  A request the pass did not start does not back off.
  A head whose full read still takes more than 25 seconds keeps retrying on that schedule; no partial read counts as an answer.
  The lock can therefore cover up to 55 seconds of work after the listings, plus separately bounded cleanup such as rolling back a head transaction and unlocking the lease.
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

- While another App's check suite of the head has not completed and has a positive `latest_check_runs_count`, the loop writes what it read and no answer.
  A GitHub Actions suite that has not completed and has a positive `latest_check_runs_count` holds the answer while one of its runs on the head is unfinished, while its newest change is inside `actionsSuiteQuiet`, or while one of those times is missing.
  The newest change is the latest of the suite's `updated_at` and its runs' `completed_at`.
  Once quiet, a whole read can answer when no run of the suite is unfinished and, where this process has a prior set of its run ids, none was added since that read.
  The loop logs `ci verify answered past an open GitHub Actions suite whose runs all completed` with the suite and its newest change.
  [`judgeSuites`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/cireconcile/verify.go) defines the hold reasons and the next read's wait.
  A held head is read again at that wait, unless the loop retires its episode as obsolete (below).
  The INFO line `ci verify held its answer: GitHub still runs a check suite of the head` names the suite, the reason and the wait.
  Each process whose roles include `worker` keeps a head's last-read run ids with its other verify state until it answers the head or retires its episode, or until `verifyForget` after its last held or failed read.
  The `ci-verify` lease goes to whichever process wins it at each pass, so a read compares against its own process's ids.
  After a restart, after answering the head or retiring its episode, or before that process has read the head, it has no prior set.
  A set older than another process's holds the answer at least as often, since the run listing keeps every attempt (`filter=all`), and the times still hold the head whatever the set holds.
  For a failed whole read, the loop gives an episode up only for a failure no later read mends, at once: the App not installed on the repository, GitHub's 404, 410 or 403 with no rate limit behind it, a page past the response limit, a listing past 100 pages, or the answer's own write past the record's bound.
  It logs one ERROR, `ci verify gave up an episode: no later read of the head mends its failure`, marks the issues that hold the head's pull request where the head is still that pull request's open head (`check_states_owe_pull_request`), so the check states settler publishes the state the record holds, which the listener will not settle, then deletes the request at its revision, and deletes every later request of that episode unread.
  A mark that fails is logged, and the request stays for the next pass.
  A write of what GitHub answered past the record's bound is no failure: the store writes the record marked Overflowed, which never settles, and the listener lets its claim go when it sees that.
  The loop deletes an answered request only where the key still holds it at that revision (`cistore.Writer.DoneVerifying`), so a request written meanwhile stays for its next read; a request it deleted, or found gone, leaves the watch at once, so one removed with no delete marker, by a purge of its key, is not listed again.

- **A running-suite request whose head is no longer current.**
  This path requires a running-suite hold; Dispatch also retires requests for recorded former heads without reading GitHub.
  The request must name a nonempty claim ID, and Dispatch must have a readable `pull_request_heads` row for its own repository and number.
  Neither the row's state or SHA nor a list of pull requests at the SHA proves currentness.
  Dispatch makes one unconditional `GET /repos/{owner}/{repo}/pulls/{number}` of that request's own pull request, with the whole verify read's installation token, client and counter (`readNamedPull`, under `githubapp.Unconditional`): the conditional-read cache keeps none of its answers, so each such read is GitHub's whole answer of that moment.
  Each process whose roles include `worker` makes at most one such attempt each 30 minutes for the exact owner, repository, number, SHA, request revision, episode and stream, failed attempts included (`verifyCurrentnessInterval`).
  It remembers attempts only while their requests remain listed.
  After a restart or a lease handover, the new process can make one more read of each held request at its first pass, and then keeps the same 30-minute bound.
  The held request's whole verify reads still run as the suite hold above times them.
  The read sends nothing under an App or installation budget limit or after its context is cancelled, and the pass's reactivation read (above) follows the pass's pacing and request count.
  Only HTTP 200, the same decoded number, a present `state` and `head.sha`, and either `state` `closed` or `state` `open` at another SHA prove the request obsolete.
  Every other answer keeps the hold: a current head, also one moved away and back, a wrong number, missing fields, malformed JSON, a timeout, 404, 403, 429 or 5xx, or a missing or unreadable row.
  A request with no claim ID keeps its existing hold without a named-pull read.
  Before it stops the episode, Dispatch takes the pull request head lock and confirms that the stored head and its version still match what it read before asking GitHub.
  On obsolete evidence, `cistore.Writer.RetireVerify` checks the stream and compares and swaps the record, checking its guard again on every retry.
  The guard requires an unsettled, unanswered verify claim at the request's generation and with its claim ID, so a record deleted and created again cannot be stopped by its predecessor's request.
  Refresh and takeover keep the ID and do not prevent the stop.
  Dispatch uses the claim's stored hash rather than rehashing a record that another listener build may hash differently.
  The stop clears the claim, moves the generation, sets `verify_stopped`, counts `verify_stops`, and sets `verify_retry_at` to zero.
  Dispatch deletes the request at its revision only after the stop committed or the guard found the episode already ended; an answered or refused request, or any error, is not deleted.
  This path never calls `MarkVerified` and authorizes no settlement.
  Each retirement logs one INFO, `ci verify retired an obsolete episode`, with `repository`, `pr`, `sha`, `request`, `episode`, `stream`, `pull_read_at`, `pull_status`, `pull_number`, `pull_state`, `pull_head_sha` and `stop_revision`.
  Where the guard finds the episode already ended, the stop writes nothing, and the INFO is `ci verify found an obsolete episode already ended`, with the same fields but `stop_revision`.
  A failed delete retries that exact request with no GitHub read, going back through `cistore.Writer.RetireVerify` so the bucket's stream and the record's guard are checked again before `DoneVerifying` runs.

- The listener publishes once the record's `verified_rev` is at or past the revision of its episode's request and below the record's own revision, its `verified_stream` is the bucket's stream now, the record is still ready to settle on what the read merged in, and the record still carries the exact claim ID, generation and snapshot it asked under, as the listener last wrote it (the claim's `claimed_at`), with more than 30 seconds of the claim's life left; that check reads the record fresh, and it is the authorization point (`cistore.Store.ClaimStillHeld`).
  An authorization read that fails keeps the wait and looks again a second later.
  An ordinary CI run the read found unfinished re-arms the record, which moves its generation and takes the claim away, so nothing is published and the head waits for that run; an answer for a claim that has gone authorizes nothing, and the record's next claim writes a request of its own, which no earlier answer reaches.
  Within a surviving claim ID, the claim's generation, not its snapshot, records changes: a record whose runs or statuses change and come back to what they were no longer carries it, though it hashes as it did.
  A deleted or expired record can be recreated with the same generation, snapshot and clock, but its next verify claim has a fresh ID, so an earlier incarnation's request and holder authorize nothing.

- Only the listener marks a run as the merge window's own; Dispatch's writer marks no run.
  The run must be named `merge-window`, and its App must match the listener's `ENVOY_MERGE_WINDOW_APP_ID`.
  A marked run is left out of the snapshot.
  While a head's claim waits on its verify answer, a marked run that replaces no run or an earlier marked run moves no generation and writes no request; one that replaces an unmarked run of its name re-arms the record as an ordinary run does (`cistore.Store.applyCheckRun`).
  The settlement published on the answer names the window's newest run.
  On a settled head a marked run re-arms the record.
  If that snapshot was verified, the listener settles again without a verify request because the CI runs have not changed.
  A settlement published with verify off establishes no verified snapshot (`cistore.State.SettledHash`), so it cannot authorize a later no-request settlement.
  Every settlement still requires a ready record: `cistore.Store.ClaimStillHeld` refuses overflowed records and unfinished runs, including the window's.
  With `ENVOY_MERGE_WINDOW_APP_ID` unset, the listener marks no run.
  A record's newest run of the name keeps the mark it holds at every write of the same `CheckRunID`, including an absent mark (`cistore.Store.applyCheckRun`).
  A window run first found by Dispatch after a lost webhook is ordinary while it is the newest run of its name, and can re-arm the head once.
  An otherwise unchanged observation of that run from a later webhook preserves the absent mark and does not re-arm the record merely to restore it.
  Changes to its timestamp, status, conclusion or URL still re-arm the record as ordinary observations.
  An older run the record keeps beside the newest (`cistore.State.Runs`) takes the mark from any copy that carries one (`cistore.State.keepRun`).
  Dispatch's writer keeps the runs of the merge window's App (`DISPATCH_APP_ID`) out of the record's runs by App (`checks_by_app`), marked or not, as the listener keeps its own App's (`cistore.WithWriterMergeApps`).

- Only the listener marks a run as the merge bot's own, as it marks the window's.
  The run must be named `merge-bot`, and its App must match the listener's `ENVOY_MERGE_BOT_APP_ID`; the listener logs `merge bot run marked` with the head and the run id.
  The run passes on a head only after the head's group passed, and a group takes only approved heads, so no settlement waits on it: a marked run in place of no run or of an earlier marked run is left out of the snapshot, takes no claim away, writes no request, and settles no settled head again; in place of an unmarked run of its name it re-arms the record and clears `settled_hash` (`cistore.Store.applyCheckRun`).
  A settlement published for another change still names it.
  With `ENVOY_MERGE_BOT_APP_ID` unset, the listener marks no such run; the newest run of the name keeps its stored mark and an older run takes the mark from any copy, as for the window's.
  Dispatch's writer keeps the `merge-bot` runs of App 5341240, the App it posts them from, out of the record's runs by App, as it keeps the window's.
  A listener or Dispatch replica of an earlier release drops `merge_bot` at its next write of the record, after which the run counts as ordinary while it is the newest run of its name: it re-arms a settled head, which is published again naming the run.
  So set `ENVOY_MERGE_BOT_APP_ID` in an apply of its own, after every listener and Dispatch replica runs this release, and unset it before rolling Dispatch or the listener below this release.
  A Verification check cannot take a run named `merge-bot` or `merge-window` as its CI proof: Dispatch refuses such a `ci_check` with `400 INVALID_CI_CHECK` on every API write, and settlement removes it from a browser's write and from a stored document with a `block.invalid` event (`docs.CICheckRule`, `contracts.SelfDependentCheck`); until then the check is an ordinary one, never proved by that run.

- The listener writes one request for each verify claim's ID and generation and never writes it again, so Dispatch's answer counts however long it takes without the listener adding GitHub reads by rewriting a waiting request.
  A claim that runs out keeps its request only while its ID survives: refresh and takeover preserve that ID, and a restarted listener adopts a stored request only with the same nonempty ID and generation.
  After a stall longer than the claim's life, the listener takes its claim again and waits on the same request; a restarted listener, or another one, takes the claim over with a compare-and-swap of its `claimed_at`, keeping its ID and generation (`cistore.Store.TakeOverClaim`).
  The earlier holder can no longer authorize a publication, refresh, give up, release or mark that claim.
  A publication already authorized can still finish after the takeover, but its delayed release or mark cannot change the successor's claim.
  A matching request is also adopted when its Put succeeded but the reply was lost.
  A legacy claim, or one whose ID an older writer dropped, must first be reclaimed.
  Reclaim moves the record's generation, so an earlier generation-only holder can no longer authorize, refresh, give up, release or mark it.
  A later pass claims the moved record with a fresh ID and request, never an authorization fallback.
  All ownership checks keep strict ID equality.
  With an older Dispatch that drops claim IDs, a listener of this build settles no head with verify on.
  Dispatch keeps its own retries after failures and while check suites run.

- Deploy Dispatch before this listener release.
  Follow the merge and deployment gates in [CI listener rollout](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/deploy/README.md#ci-listener-rollout), including the `/healthz` commit check and the listener-first rollback below the record-writer release.
  A first-release replica can still hold a claim during a rolling listener update.
  After a newer replica writes a marked run, that holder can wait up to `verifyClaimWindow` (4 minutes).

- While the request waits unanswered the listener keeps its claim: every 2 minutes it refreshes the claim, which lives twice the debounce or `verifyClaimWindow` (4 minutes) with verify on, whichever is longer, logs `checks verify request unanswered; the head is not announced until Dispatch answers` at WARN, and reads whether the bucket still holds the request.
  At each 5 of those 2-minute looks in a row, 10 minutes, it also logs one ERROR, `checks verify still unanswered; the listener keeps the head's claim until Dispatch answers`, naming the head and how long it has waited.

- Each time Dispatch's verify loop holds its answer because GitHub still runs a check suite of the head, it writes the request's revision as the record's `verify_held_rev`, the bucket's stream identity as `verify_held_stream` and Dispatch's time as `verify_held_at` (`cistore.Writer.MarkHeld`).
  Within one stream a hold never moves back to an earlier request; a hold of another stream, as one written across the bucket's deletion and re-creation, is replaced whatever its revision, as `verified_rev` is.
  A hold that fails logs `ci verify did not write its held answer` at WARN, and one that changes no record logs `ci verify wrote no hold of its held answer: the bucket holds no record of the head, or a hold of a later request` at WARN.
  A listener look that finds a hold of its request newer than the last one it counted logs `checks verify request held; Dispatch read that GitHub still runs a check suite of the head` at INFO in place of the WARN, and starts its count of looks towards the ERROR again.
  The listener counts only a hold of the stream its request is of, which it reads just before it writes or finds the request: a hold of an earlier bucket's request that lands after the bucket was created again counts for nothing.
  A stream it cannot read logs `checks verify stream not read` at WARN; the wait still gets its request, counts no hold, and reads the stream again at its next look, so until a read succeeds its ERROR comes as for a request Dispatch never answered.
  So a head whose suite GitHub still runs logs no ERROR however long the suite runs, and the ERROR means 10 minutes in which Dispatch neither answered nor held the request: its loop is down or behind, or cannot read the head.

- When the bucket no longer holds the request, the listener reads the record fresh, since Dispatch writes its answer before it deletes the request it answered.
  If Dispatch already retired the episode with a guarded stop (A running-suite request whose head is no longer current, above), the claim is gone: the listener drops its wait without publication or an ERROR.
  Even if the listener reads the deleted request before its cache sees the stop, its own guarded give-up finds the claim gone and writes and logs nothing.
  A cache still behind the stop at the episode's 10-minute look can still log the unanswered ERROR above, and so can a request Dispatch has not reached within 10 minutes.
  With no answer and no retirement stop, Dispatch deleted the request when it gave its read up, and the listener gives the episode up: one ERROR, `checks verify gave up; the head is not announced until Dispatch answers a later episode`, the claim released and the record marked (`verify_stopped`, `verify_stops`, `verify_retry_at`).
  After a retirement, the listener does not start another episode for the stopped snapshot on a timer.
  After the listener's own give-up, it waits 5 minutes after the first stop of a snapshot, twice as long after each further stop, up to 30 minutes; then a new episode asks.
  A new observation that changes the snapshot, or Dispatch's guarded clear after a whole read and fresh currentness evidence (A stopped head that is current again, above), ends the stop at once; the next episode starts as any other does, once the head is ready and quiet for the debounce.
  A head whose last observation is the bucket's TTL (7 days) old is given up for good at the request's next 2-minute look, so its record expires unless Dispatch takes it up and proves it current.
  With Dispatch down nothing is published, except where a marked run re-arms a settled head whose snapshot was verified, which settles again with no verify request (above); each waiting head is published once Dispatch answers, with no new observation of it.
  A wait the listener drops deletes its own request only where no claim can adopt it any more: the record is gone, carries another claim ID or generation, is settled, or is no longer ready.

- Verify retirement and reactivation need no change to the listener and no rollout order of their own.
  A listener that mints no claim ID keeps the running-suite hold for all its requests; a listener that mints IDs gets retirement.
  A writer that drops the three stop fields only makes a head ask again sooner.
  Rolling Dispatch back leaves existing stops in place:
  a stop with a retry time waits for it, and a stop with no retry time stays until a new observation changes the snapshot, a guarded clear succeeds, or the record expires.
  A binary rollback can leave `ci_head_version`, `ci_read_version`, and the trigger installed.
  Run the down SQL only after every Dispatch instance runs a build that does not use the columns.
  The version remains recorded; reapply the up SQL before upgrading again.
  The record-field rollout gates above (Deploy Dispatch before this listener release) still apply to the listener's claim-ID and verified-snapshot behavior.

- A read takes the commit statuses of a head only where the App's token for that repository holds Commit statuses at read (`githubapp.Client.RepositoryTokenWithStatuses`).
  An installation-token mint asks only for the reads that installation grants at read or write, within actions, checks, contents, issues, metadata, pull requests and statuses.
  A missing read is omitted from the token request, so it does not stop the installation's other reads.
  An installation that grants none of those seven reads gets no token and the error names them: Dispatch never sends a mint request without permissions, because GitHub answers one with every permission the installation holds.
  The client reuses grants read less than ten minutes ago by a repository or installation-list lookup; a mint without a fresh grant first reads `GET /app/installations/{id}` under the App JWT, and caches that answer for the same ten minutes.
  A mint with a fresh cached grant makes no extra GitHub lookup.
  A mint GitHub refuses, such as a `422` for a read removed from the grant since the client read it, drops the cached grant, so the next mint reads the grant again.
  Dispatch refuses a token response that grants more than that mint asked for, before the token can be handed out, cached or registered with the rate counter.
  A read decides Commit statuses from the token's own `permissions` in the mint response (`POST /app/installations/{id}/access_tokens`), not from the installation's separately cached grant.
  It lists them after the head's check runs and check suites, before it records any of the three: `GET /repos/{owner}/{repo}/commits/{sha}/status`, at `per_page=100`, page by page (`readWhole` and `record`, `packages/envoy/internal/dispatch/cireconcile/heads.go`).
  A status in `success`, `failure` or `error` is recorded through `contracts.NormalizeStatusObservation` (which the CI reconcile reaches through `githubRepoStatusObservation`), and a `pending` one is not; the record keeps the newest status of each context (`recordStatus`, `packages/envoy/internal/cistore/cistore.go`).
  A failed status read costs the head its statuses alone, named at WARN, `ci reconcile read no commit status of a head`, and a rate limit stops the read, as at any request.
  With `ENVOY_CI_VERIFY=on`, the verify read before each announcement is what takes a settled head's statuses: a required status that lands before the head's last check run completes, as a GitHub Actions `ci` status can land seconds before the job's last check run, is written by that read, which moves the record's snapshot, so the listener asks again and the settlement it publishes names the status.
  With `ENVOY_CI_VERIFY` off, the listener's default, a head that settles from its webhooks gets no extra GitHub read.
  Dispatch reads commit statuses when the reconcile pass reads an unread head or the verify loop answers the listener's request.
  Keep `ENVOY_CI_VERIFY=on` wherever legacy settlement needs that verification until the guarded listener is ready for the [CI lane switch](/legion/dispatch/server/ci-lane/#recovery).

- The shared GitHub rate limits in `github_rate_limits` are read before the pass and before each head it reads from GitHub.
  The first limit in force ends the pass, leaving unreached heads for the next pass.
  Reads are held under the App's scope and the installation's.
  The pass records no limit of its own beyond that: the App client records GitHub's own answer, as every process's App call does.

- A deployment bounds each pass at its loop's interval.
  A pass its bound ends logs its line and leaves unreached heads for the next pass.
  A test process can replace the bound without changing the loop's period.

- A pass logs one INFO `msg="ci reconcile pass"` line: `heads_unread`, `heads_recorded`, `heads`, `records`, `rate_limited`, with `rate_limit_scope` and `rate_limit_until` when it stopped at one, and then `requests`, `heads_failed`, `heads_waiting`, `heads_answered`, `heads_held`, `heads_given_up`, `listener_marks`, `marks_read`, `first_head`, `last_head`, `deadline_reached`, `duration`, `read_requests_read` and `read_request_requests`.
  A pass whose CI record writer does not bind logs `ci reconcile pass bound no CI record writer` at INFO instead, with the error, and takes up nothing (`Reconciler.Pass`, `packages/envoy/internal/dispatch/cireconcile/pass.go`).
  `heads_unread` is the heads the pass took up: the open heads an event left unread for CI, and beside a listener of the release before, where the process knows which listener ran in the last hour, every open head it took up, stamped or not; `heads_recorded` is those of them whose record carried them already, which cost no GitHub call, and `heads` those it read from GitHub whole; `first_head` and `last_head` name the first and the last of those, each `owner/repo#number`.
  `requests` is the GitHub requests the pass sent for those heads, and `records` the records it changed, one for each head whose record a write of the pass changed: a head's runs, its suites and its statuses all write the one record of that head (`cistore.Key`).
  `heads_failed` counts the heads whose read failed, `heads_waiting` those whose record carries nothing after their read (no webhook has marked it, it holds no check run, or it still holds a verify stop the pass did not clear), both left to read again, `heads_held` the heads the pass left out because they wait still, and `heads_given_up` those stamped for a failure no later read mends.
  `heads_answered` counts heads whose own read supplied a stamp; `heads_waiting` excludes them.
  `listener_marks` says whether the pass ran beside a listener that marks records (`true`) or beside one of the release before (`false`), as it stood once its read of the marks ended, which decides whether a head whose record carries nothing waits or is read at the next pass (A head the pass reads again, above); `marks_read` says whether that read succeeded.

  `read_requests_read` is the number of requests this process's verify loop answered with a whole read since the line before, and `read_request_requests` counts the GitHub requests those reads sent, answered or not (`cireconcile.Reconciler.read`).
  A process that answers read requests and runs no pass writes no pass line, so each answer's requests are also on its own line, `ci verify read a held head from GitHub`, and the hourly App check's requests are counted only in the rate reading, under `ci_reconcile`.
  The [configuration reference](/legion/dispatch/reference/configuration/) describes `DISPATCH_TEST_CI_RECONCILE_INTERVAL` and the independent `DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE`.
  Only a test process takes the deadline override, never a real deployment; its setting row owns the accepted forms, and a build's `settings` subcommand prints the settings that build takes.
  A test waiting for a complete pass uses its own give-up moment rather than letting a short loop period interrupt that pass.

- Every pass also records itself in `ci_reconcile_passes`, which is that line in a table anyone can read a day later, and one thing the line does not carry: how the pass ended.
  The pass writes its row when it starts, with its process's `server_processes` instance id and the moment it started, and fills the rest in when it ends: the end time, four counts its line carries (`rest_requests`, the line's `requests`; `records`; `heads`; and `heads_known`, the line's `heads_unread`) and how it ended (`complete`, `deadline`, `rate_limit` or `cancelled`, which are the whole set the column's check allows).
  `heads_known` keeps its name and now counts the heads a pass took up, the line's `heads_unread`, where the release before counted the open heads its listing knew.
  The columns the release before this one also filled — the GraphQL queries and points, the REST reads answered `304`, the heads read over REST and the cursor — belong to the open pull request listing that release walked, and this release leaves them null: the release before still writes them while the two serve side by side, and no answer reads them.
  The start and end writes both run on a bounded context of their own, never the pass's, exactly as a lease's own statements do (`duty.LeaseCall`): the pass's context is the thing that has just expired for the pass this record matters most for, a write made on it would land nowhere, and a shutdown that cancelled the start write's read of the row's id would part the pass from a row Postgres had already committed.
  A pass whose process is not registered yet writes no row at all, which is the first pass or two of a process: the loops start before `processes.Register` returns, since registration waits out a live peer whose signing keys do not match.
  A pass whose start write gets no connection from the system pool within `duty.LeaseCall`'s 5 seconds writes no row either and logs `ci reconcile pass recorded no start`.
  A pass its process's shutdown cancelled records `cancelled`, which its own line does not say (`deadline_reached` names the pass's own bound and nothing else): the row is read a day later, and a reader of it must not take an interrupted pass for a finished one.
  The pass that ends deletes every row older than 48 hours, so one pass every five minutes leaves about 576 rows and the prune needs no loop of its own.
  `GET /api/v1/ci-reconcile/passes` answers the last 24 hours of them, newest first (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
  A row with no end time reads as `running` only while its process is live by the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), the `ci-reconcile` lease is held, and it is the newest row; otherwise it reads as `ended_without_completing`, which is a process killed between a pass's start and its end.
  No one of those three decides it alone: a killed process counts as live for up to a live window, a lease is held by any session the database has not reaped, and neither notices a row a later pass has overtaken.
>>>>>>> source
