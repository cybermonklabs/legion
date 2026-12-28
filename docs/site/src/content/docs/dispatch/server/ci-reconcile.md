---
title: Legacy CI reconcile
---

A Dispatch process whose roles include `worker` runs the legacy CI reconcile and verify loops while it serves legacy CI evidence, with NATS and a GitHub App private key configured.
The loops stop after [`ci-lane serve`](/legion/dispatch/server/ci-lane/) switches the current generation to the event-fed record and start again after `ci-lane legacy`.
The [CI-results repair](/legion/dispatch/server/ci-results-repair/) runs separately, under delivery reconcile, in either mode.

The Envoy listener records a check run and a check suite from the webhook GitHub sends it, and the Legion daemon reads the settlement those records produce.
The [redelivery sweep](/legion/dispatch/server/webhook-redelivery/) sends again each delivery the listener failed, for the 72 hours GitHub keeps one.
Past that, a run whose end the listener missed holds the head for ever, and a head no webhook or read reached has no record and never settles.
A check run, completed check suite or workflow run that names no pull request can update records the listener already holds for its commit, including those for a fork or merged head.
It cannot create or restore a record after expiry.
A late run can settle a merged head again, and Dispatch keeps the new result when it reads that settlement.
Publishing a `status` copy does not by itself update the listener's CI record; [the listener's status rules](/legion/dispatch/envoy/) decide which deliveries also update that record.
Dispatch reads one head from GitHub where an event or the listener says that head may be behind; no pass lists a repository's open pull requests.
Two losses past the redelivery window are therefore not repaired.
A run GitHub never delivered whole, on a head other webhooks recorded, is absent from the record, and the head settles without it; with `ENVOY_CI_VERIFY=on` the verify read before the settlement brings it only where GitHub created it before that read.
A pull request whose `opened`, `synchronize` or `reopened` delivery was lost, or one opened before the App was installed, has no row or no head move, so no pass takes that head up until the pull request's next event.

- The loop writes through the listener's own CI bucket, `envoy_ci_state`, which every pass binds afresh and none creates.
  The operator's `envoy-infra buckets` program creates it with its 7-day TTL; the listener opens it without creating it and raises its copies to the deployment's.
  A pass that finds no bucket says so and reads GitHub nothing.

- **A head an event left unread.**
  Every 5 minutes ([`cireconcile.Interval`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/cireconcile/cireconcile.go)) one Dispatch process whose roles include `worker`, under the lease `ci-reconcile`, takes up open pull request heads that do not have a read stamp for their current commit and head version (`cireconcile.unreadHeadsQuery`).
  PostgreSQL advances the head version and clears its read stamp when the head changes or the pull request reopens.
  `delivery.upsertHeadQuery` is the only writer of `synchronize` deliveries with a `before` commit.
  It also advances the version and clears the stamp when it accepts such a delivery, even if Dispatch missed the push away and the stored commit does not change.
  The pass stamps only the version it read, even when multiple head changes have the same GitHub timestamp.
  A stamp from an older build has no matching version, so the pass takes up the head again within its normal limits.
  A head is taken up only once its event is `cireconcile.UnreadGrace` old, so its own check-run webhooks can reach the listener first.
  Of the heads no pass has read, the newest event is taken first beside either listener, at most `cireconcile.UnreadPerPass` per pass.
  It takes up too each open head whose whole-read request names it (`pull_request_heads.ci_read_whole_sha`), which the check states settler and a writer's results read set (`delivery.RequestCIWholeReads`), once the pull request's newest stored event is `cireconcile.UnreadGrace` (10 minutes) old: it reads that head whole even where the listener's webhooks carry its record, and clears the request once its writes landed, the bucket answered whether the head's records carry it after them, and its mark of the head's issues landed.
  A parent's pull request read through a fork (`pull_request_heads.read_via`) is keyed under the parent, which the App is installed on nowhere, so the pass gives its own head up (below), while the settler and the results read take its CI from the fork's record: a whole-read request of such a row is read in the fork, with the fork's installation token, whatever the row's give-up says (`takeUpWholeReadVia`).
  That read writes the fork's record under the parent's pull request number while it holds the parent row's lock and finds the row still at that head, marks the issues that hold the parent's pull request, clears the request and stamps nothing on the row; a read that fails leaves the request for the pass after the failure's retry, and one no later read mends, such as a fork the App is not installed on either, drops the request and logs `ci reconcile dropped a whole read through the repository its row was read through: no later read of it mends its failure` at WARN.
  Beside a listener of the release before, where the process knows which listener ran recently, stamped heads are also taken up in the order described below.

- **A head the pass takes up.**
  For each head it takes up, the pass asks the CI bucket whether the head's record carries it on by itself, which is no GitHub call (`cistore.Writer.CarriesHead`, which reads the head's record under every spelling of the repository's name that differs in case alone, within one `cistore.RecordWait`): a record that overflowed, which no read mends, or a record a webhook marked (`webhook`, `cistore.State.Webhook`) that holds a check run, finished or not, or a suite that holds the head, such as GitHub Actions' suite waiting for a person to approve its run (below).
  A record whose verify episode is stopped (`cistore.Carriage.Stopped`) carries nothing.
  Even where a record carries the head, the bucket answers that nothing carries it when no record of the head overflowed, the head's records, folded as the check states settler's reader folds them (`cistore.MergeStates`), hold a check run not finished or a suite that holds the head, and no record that is not stopped is a marked one that itself waits on such an end, the one kind the listener asks Dispatch to read (read requests, below): a marked record of a finished run beside an unmarked record of a newer run still running is such a head.
  Where it does, the pass stamps the row read at that commit: the record settles, or the listener holds it and asks Dispatch to read it (read requests, below).
  Where it does not -- no record, none that carries it as above, or records whose fold waits as above -- the pass reads the head from GitHub whole, records what it read, and asks the bucket again.
  Beside a listener that marks records, the pass takes a head the bucket answers carried as one it does not where the record under the spelling the pass asks is stopped, or waits on a check run not finished or a suite that holds the head and does not carry the head by itself (`cistore.Carriage.AskedWaits`): only a record under another spelling carries it, and the listener asks no read of this one.
  A read records every check run of the head, finished or not, as the whole listing of the head's runs.
  It lists the head's GitHub Actions workflow runs (`/repos/{owner}/{repo}/actions/runs?head_sha=`, at most 10 pages) only where the record lacks the facts of a GitHub Actions suite of the head's runs, and writes each suite's workflow file, event, run id and attempt before the runs; a listing GitHub refuses or fails writes nothing and is named at WARN (`ci reconcile read no workflow run of a head`).
  A whole read that a request asked for marks the issues that hold its pull request owed a settle of their check states, whether or not its writes changed the head's record, since an earlier pass may have written the record whole and stopped before its mark; a mark that fails leaves the request for the next pass.
  The mark and the clear of the request wait for the bucket's answer after the writes: where that answer fails, the request stays, the head loses its read stamp, and the pass takes the head up again once the failure's retry ends, also where a settle has cleared the request meanwhile.
  Beside a listener that marks records, the heads a pass takes up therefore cost GitHub at most a whole read of each head it finds not carried and of each carried head it reads whole all the same (one a process's first pass marks from its CI rollup, one whose whole-read request stands, and one past its record's deadline: `takeUpHead`), with the installation lookup and token mint before it where the App client's cache lacks them (a read of one head, below), and a named-pull read of each stopped head (A stopped head that is current again, below), and nothing for the rest; a process's first pass also makes the startup queries and reads described below.

- **A failed workflow-run listing.**
  If that listing fails during an explicitly requested whole read, the pass retains its check-run, suite and status writes but leaves the whole-read request pending and writes no listed-workflow mark.
  Both listener modes retry after 10 minutes, doubling the wait after each failed listing up to 6 hours.
  A workflow-listing failure alone, including a permission refusal or the page bound, never gives up the readable head.
  A stopped head still receives its guarded reactivation attempt before that wait; a refused clear instead keeps its existing next-pass retry.
  An unrequested read keeps the ordinary completion and stamping conditions; its read stamp does not show that the suite facts were recorded.

- **What a read of a head writes.**
  A read whose writes all succeed and create the head's CI record or change its settlement snapshot logs one INFO line, `ci reconcile repaired a head's CI record`, with `repository`, `pr` and `sha` (`noteRepair`).
  The pass judges that from the record under the one key its writes go to, which it reads before the writes and, where a write changed the record, after them (`cistore.Writer.ReadHead`).
  Metadata-only repairs, failed writes and unchanged snapshots log no repair line; the pass's `records` count includes writes that are not repairs.
  The pass keys every record by the name GitHub gives the repository, which each check suite of the read carries as its `full_name`, and remembers it for the row's later heads: a row can be stored lower-cased, since a read-through keys its rows by the repository a check's issue resolves to, which Dispatch stores lower-cased, while the listener keys a webhook's record by GitHub's own case.
  A head whose record now carries it is stamped, and its record carries it on from there, a restart of Dispatch included: a run GitHub has not finished is the listener's read requests' to read, as is a workflow run waiting for approval.
  The stamp is written only where the row still holds the head the pass read, so a head an event moved meanwhile stays unread.
  Migration `20261130021129` adds the column null on every row, so the first passes of this release take up every open head once, and each costs a read of 2 or 3 requests, 500ms apart, since no record written before this release carries the webhook mark: some 200 of them fill a pass, and those passes end on their bound.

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

- **A head stamped from its read.**
  Beside a listener that marks records, a whole GitHub read can stamp the head even if its record has no webhook mark.
  The read must have no pending commit status or verify stop.
  After the writes, the record on the bucket leader must wait on no end and hold no verify stop.
  Every returned run and suite must name this pull request in its base repository, or the whole read must be empty.
  If a run or suite lists no pull request, the listener uses the corresponding suite's `refs/pull/<number>/head` ref instead.
  A list naming only other pull requests does not qualify.
  A head with no record gets a deadline of the bucket's maximum age, or seven days for a bucket with no maximum age.
  The pass marks affected issues before it stores this deadline.
  The `ci reconcile stamped a head from its read` log names the deadline and `answer` (`names_pull_request` or `empty`).
  A restart keeps the stamp and does not cause another GitHub read.

- **A head the pass reads again.**
  A head with no webhook mark is stamped only if its record overflowed and holds no active verify stop, the pass gives the head up, or the answer meets the conditions above.
  Otherwise it waits.
  An attributed webhook write sets the mark and its time, `webhook_at` (`cistore.Store.Record`, `RecordSuite`).
  Dispatch's reads and the listener's writes from webhooks that name no pull request (`cistore.Store.RecordHeld`, `RecordSuiteEventHeld`) leave both unchanged.
  For a fork head with a record made by a read, a held write can add a run, a completed suite or the facts of a suite that a workflow run carries without marking the record.
  The listener asks no read of that unmarked record.
  When the pass reads such a head again depends on the listener it runs beside (The listener the pass runs beside, below).
  Beside a listener that marks records, the pass reads a waiting head again after a wait, 10 minutes doubled at each such read up to 6 hours (`cireconcile.UnrecordedRetry`, `UnrecordedRetryMax`), while its pull request remains open at that commit.
  The read can recover checks whose deliveries did not reach a record.
  A nonempty answer with no check run follows the same wait if it has an unmatched suite or only commit statuses.
  The same wait applies while a run is still in progress in an unmarked record.
  The listener can record the run's end as soon as its webhook arrives if the record is still held.
  Dispatch's read can recover the end if the webhook was missed or no record was held when it arrived.
  A wholly empty answer is stamped.
  If a later check sends no usable webhook, it may not appear until this stamp expires.
  Each waiting head costs a read at 10, 30, 70, 150, 310 and 630 minutes after its first, then one each 6 hours.
  A stamped head with no record costs one read at its deadline instead.
  A head whose read failed is read again after the verify loop's wait, 1 minute doubled at each failure up to 8 minutes (`verifyRetryAfter`).
  A read no later read mends (the App not installed, GitHub's 404, 410 or 403 with no rate limit behind it, a page past the response limit, a listing past 100 pages) is stamped and marked given up (`pull_request_heads.ci_gave_up_sha`).
  The pass logs `ci reconcile gave up a head: no later read of it mends its failure` at WARN.
  No pass takes the given-up head up again at that commit beside either listener.
  If it is still its open pull request's head, the issues that hold the pull request are marked (A head whose record expired, below).
  A head whose run write did not land gets no stamp and no other write, no suite and no status, and is read again after that same wait.
  A head the pass waits on is left out of its read of the heads, so it holds no place of the 500.
  Beside a listener that marks records the pass names each head it leaves to wait at INFO, `ci reconcile reads a head again later: its record carries nothing on by itself`, with `retry_in`.
  The waits are the process's own memory and each process the lease hands the pass to keeps its own;
  a restart forgets them, and the next pass reads each such head again in its startup order.

- **What a new process starts with.**
  Before taking up its first batch of heads, the process reads their records from KV alone (`readStart` in [`cireconcile/start.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/cireconcile/start.go)).
  It logs each missing head as `ci reconcile start: no record for head` with `repository`, `pr` and `sha`, then logs `ci reconcile start: records read` with inspected, missing and uncarried counts and completeness.
  The counts judge records one at a time and fold none: a head the start read counts carried can still be one whose fold the pass's look before a read answers uncarried (A head an event left unread, above), and that look, not the start read, decides whether the pass reads it.
  A batch with no head logs zero counts and `complete=true`; no later pass repeats these lines.
  KV metadata supplies every recorded spelling of a repository; the read tries matching spellings without case until it finds a carried record.
  A head is missing only when every matching read misses, and uncarried only when every record found carries nothing on by itself, each judged alone (`cistore.HeadRecord`'s `Carried`).
  Where the marks scan did not read every key, only a carried record found under the row's spelling is conclusive; every other head remains unjudged, is counted as neither missing nor uncarried, and leaves `complete=false`.
  A read failure likewise leaves the summary incomplete with its first error.

- **What a new process asks GitHub at its start.**
  The first pass then reads `statusCheckRollup` for uncarried or unjudged heads and for carried records waiting on an end (`readRollups`).
  Queries group heads by App installation and obey `rollupsPerQuery`, request pacing and the shared rate limits.
  A REST call's primary limit on the installation does not hold them, since GitHub counts REST requests apart from GraphQL points; a secondary limit holds them for its own wait (`ratelimit.Store.SharedInForce`).
  The read uses the preceding GitHub request's duration to pace the next query (`RollupGraphQLTimePerMinute`).
  It begins no token lookup or query at or after its `RollupShare` of the pass ends, and starts no pacing wait that would cross that share.
  A call already started can wait for the installation's bulk GraphQL slot and finish after the rollup share ends.
  The pass deadline still applies.
  With nothing to decide, no heads or one uncarried head, it sends and logs nothing; a lone carried head waiting on an end is still queried.
  `ci reconcile start: rollups read` reports queried heads, queries, concluded, pending, null and unread rollups and the first error.
  A whole-query failure, a rate limit or the pass's end stops the rollup read.
  An error attributable to one head leaves that head unread; a non-rate-limit token failure leaves that repository unread while others continue.
  A null field or missing commit is unread, not a null rollup.

- **The order a new process takes its heads up in.**
  Startup takes concluded rollups first, then pending, unread and finally null rollups.
  Within each class, missing records precede other records, newest first; among existing concluded records, those waiting on an end precede the rest.
  A carried record whose rollup concluded while it still waits on an end is read again; other carried records are stamped.
  If no rollup could be read, the fallback order is missing records first, newest first, then every other head newest first, dropping none.
  Later passes keep newest-first order, stamp carried heads and send no startup rollup query.

- **The listener the pass runs beside.**
  The pass tells it by what that listener writes, with no setting (`besideMarks`, `waits.go`): a listener of #6376's release or later sets the mark when it writes a webhook that names the pull request, and one of the release before neither writes it nor keeps it.
  A pass runs beside a listener that marks records while the newest mark the bucket's records hold is less than an hour old (`cireconcile.MarkWindow`), by the time a listener's webhook wrote it, which no read or write of Dispatch's moves.
  As each pass begins it reads the records the bucket changed since the last read of them that succeeded (`cistore.Writer.ReadMarks`): one STREAM.INFO and one watch of those records.
  The first pass of a process, and one whose last such read began more than an hour before, reads instead the metadata of every record and the records written in the last hour, so no read reaches further back than an hour, and a restart beside a listener that marks records begins beside it and reads no head an event left read.
  A pass whose read of the marks fails logs one WARN, `ci reconcile did not read the webhook marks of the CI bucket`, and goes on with what the process's reads before it found; its line reads `marks_read=false`, and the next pass reads again from where the last read that succeeded ended.
  Such a pass knows which listener ran in the last hour where the process's last read that succeeded began less than an hour before, or where the process has served every period of the last hour (`serve`, `knowsTheLastHour`): a period counts as served as its pass begins, one that a rate limit or a writer that did not bind ends before its read included, and a period another process served starts the count again.
  It then runs as those reads found, so an hour of failed reads beside a listener that marks records leaves that listener's mode an hour after the newest mark read, as an hour with no mark does.
  A process that does not know, one none of whose reads has succeeded or one back from a gap whose reads fail, takes up the unread heads by the release before's rule, reading each at the next pass, and reads no stamped head until a read succeeds or it has served a whole hour.
  What a process knows decides only which heads a pass reads, and no stamp, so a wrong answer costs reads and loses no CI.
  A mark that a listener rolled back below #6376 left in the bucket keeps the pass on #6376's waits for an hour after that listener's last webhook write and no longer, however often Dispatch writes the record.
  A mark that a listener of #6376's release before this field wrote has no `webhook_at`, and reads as the record's last event; the next read Dispatch writes into the record keeps that time as its `webhook_at`.

- **A head the pass reads again beside a listener of the release before.**
  Beside a listener of a release before #6376, no record carries the mark and that listener asks Dispatch for no read, so a held head whose end webhook was lost reaches its record only through the pass's own read, and only an overflowed record that holds no active verify stop carries its head, a marked one that listener left in place included (`carriesHead`).
  Dispatch of the release before, `legion-envoy-v35.68.1`, read every open head at each pass, so, where the process knows which listener ran in the last hour (above), the pass reads every open head again in its round, stamped or not (`cireconcile.openHeadsQuery`): first the heads it has not read, the newest event first, and then those it read longest ago.
  A head the pass stamps there, one whose overflowed record holds no active verify stop, it remembers as read then, so the round reads it again once and not first: such an overflowed record carries its head, which costs no GitHub call.
  A head it gave up is left out of the round (`ci_gave_up_sha`), where the release before read every open head from GitHub in each round.
  A head whose read failed waits the failed read's retry, 1 minute doubled at each failure up to 8 minutes, and then rejoins the round as read at its failed read, so it is read again after every head read before it, about one round later; the release before reached such a head in its next round too.
  No pass clears the stamps of other heads, so the round reaches the heads that passes stamped beside a listener that marks records after a rollback of the listener below #6376, after a restart of Dispatch and after the lease moved the pass to another process alike, and a restart, a move of the lease, a gap or a failed read of the marks changes only which heads a pass reads.
  A stamped head whose read leaves a record that carries nothing ends unread: the pass clears that one row's stamp, where the row still holds the head and the stamp the read found, so once the listener moves forward to a release that marks records again a pass reads the head on #6376's wait.
  That round is bound by the pass's own bound and `cireconcile.RequestPace`, some 200 heads a pass, about what the release before spent: some 2,700 open heads in about 70 minutes.
  Such a head is counted in `heads_waiting` and named by no line of its own, and the pass line reads `listener_marks=false`.
  The pass goes back beside a listener that marks records at the first pass after a webhook writes a mark, and each head its marked record carries is stamped again with no GitHub read.
  A pass whose bucket holds no mark written in the last hour goes back to the release before: after a rollback of the listener below #6376, an hour after that listener's last webhook write, and after an hour in which no webhook wrote a mark, at the round's cost.
  The pass remembers a head it read beside the release before for at least 6 hours after its read (`UnrecordedRetryMax`), longer than a round takes, so the round's order outlives a round of more than an hour.
  A requested whole read whose workflow listing failed also keeps that history through its retry deadline and the following hour (`verifyForget`).

- **A head whose record expired.**
  The CI bucket keeps a record for its `MaxAge` after the record's latest put, and a state the check states settler computed from a record that has gone no longer stands ([Background loops](/legion/dispatch/server/background-loops/)).
  Each open row keeps when the record of its current head leaves the bucket, `pull_request_heads.ci_record_expires_at` ([migration `20261206090013`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261206090013_pull_request_heads_ci_record_expires_at.up.sql)): the record's latest put plus the bucket's `MaxAge`, `infinity` where the bucket keeps records for ever.
  For a head stamped from its read with no record in the bucket, this column is the next read deadline, not a record expiry.
  The deadline only moves later: the pass moves it when it stamps or reads a head (`stampRead`, `keepExpiry`), the check states settler when it reads a record (`recordCIExpiry`), and the delivery intake's CI record watch at each put of a record ([Background loops](/legion/dispatch/server/background-loops/)); an update that moves the row's head to another commit clears it, through the trigger `pull_request_heads_ci_record_expiry`, whichever build writes the head.
  A deadline that has passed stays passed for every writer but a whole read of the pass whose writes landed (A record still there past its deadline, below).
  Before it takes up any head, each pass reads at most 500 open heads whose deadline has passed, or that are stamped with no deadline, the deadline longest passed first (`dueHeadsQuery`, through the partial index `pull_request_heads_ci_expiry`), and asks the bucket of each, with no GitHub call, whether the record is still there (`checkExpired`); it leaves out a row the pass left unread at `-infinity` (below).
  A row whose deadline has not passed is never read, so a record the listener keeps writing is never looked at, and a head given up (`ci_gave_up_sha`) never comes back.
  A record still there clears the head's stamp and keeps its deadline (`leaveExpired`), and the pass reads the head whole (A record still there past its deadline, below).
  A record that has gone clears the head's stamp, and the pass reads the head from GitHub as it reads any unread head; the record that read writes marks the issues that hold the pull request through the record's own writes (the settlement intake and the CI record watch, [Background loops](/legion/dispatch/server/background-loops/)).

- **A head the pass leaves unstamped.**
  A head the pass takes up and leaves unstamped -- its read failed or a rate limit stopped it, its write did not land, its record carries nothing after the read, or a rate limit ended the pass before it reached a head whose record had gone -- asks the bucket whether it holds a record of the head at all (`leftUnstamped`).
  Where it does, the row's deadline moves to that record's expiry, a passed one only after a read whose writes landed; where it does not and the head is still its open pull request's head, the pass marks the issues that hold the pull request (`markHead`, `check_states_owe_pull_request`), and only once that mark is made clears the row's stamp, so the settler withdraws a state computed from a record that has gone.
  With the stamp it clears a deadline that had not passed, and leaves one that had passed for good, at `-infinity` (`clearExpiry`).
  No check of the due heads reads a row at `-infinity` with no stamp (`dueHeadsQuery`, `markDueWithoutBucket`), so a later pass marks nothing more until a record lands again, and the pass reads the head as it reads any unread head, after its read's wait, and whole, since its deadline has passed (`unreadHead.expired`).
  A webhook can make the record again before that read: the CI record watch and the settler leave `-infinity` as they leave any passed deadline (next item), where they would set a cleared deadline to the new record's expiry and the pass would stamp the head with no read.
  A pass that its own bound (`PassTimeout`) has ended asks the bucket nothing, so a head whose record had gone that the bound stopped it short of keeps the cleared stamp and the passed deadline the pass left it (`leaveExpired`), and the next pass finds it due again (`dueHeadsQuery`).
  A probe of the bucket that fails moves the deadline one interval on, and where the deadline had passed marks the issues too.
  A pass that a limit on the App ends at its start, or one that binds no CI record writer, still checks the due heads, with no GitHub call: under the limit it marks each head whose record has gone, and with no bucket each head whose deadline has passed, but not one at `-infinity` with no stamp (`markDueWithoutBucket`).
  Migration `20261206090013` adds the column null on every row, so the first passes of this release find every stamped open head due once, each costing one read of the bucket, at most 500 a pass: a stamp kept with no deadline whose record is still there takes the record's expiry as its deadline, with no GitHub read, since no deadline passed.

- **A record still there past its deadline.**
  A webhook can make a record again after the bucket dropped the one before: the new record starts whole (`cistore.State.RunsWhole`) and holds only the runs written since.
  A head's first put sets the row's deadline, and a put before the deadline moves it later, but the CI record watch leaves the deadline as it is for a put at or after it (`delivery.recordWatchWrite`).
  The check states settler, which reads when the record's newest key expires but not when it was put, leaves any deadline that has passed as it is (`recordCIExpiry`).
  So the pass finds the deadline passed with the record still there (`checkExpired`): it clears the head's stamp, keeps the deadline (`leaveExpired`), forgets the head's wait, and reads the head from GitHub whole even where the record carries it (`unreadHead.expired`, `takeUpHead`).
  It cannot tell such a record from one that puts the CI record watch never saw kept alive, so each costs one whole read.
  Only that read, once its writes landed, moves the passed deadline on to the record's new expiry (`stampRead`, `keepExpiry`); a stamp with no read, a read that fails, a rate limit or a write that does not land leaves it passed, so the next pass reads the head whole again.
  A pass that a limit on the App ends at its start reads nothing and leaves the row as it is, for a pass that reads.

- **A former head.**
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
  The verify loop (below) lists the read requests beside the verify requests and answers each: where Dispatch's own row of the pull request says it closed or merged, names the head one of its former heads (A former head, above), or holds another head it learned after the listener wrote the request (`event_at` after the request's own time), it deletes the request unread; otherwise it reads the head whole, writes what it read by the record's own rules, and deletes the request only where the leader still holds that head, revision and write time (`cistore.Writer.DoneReading`).
  A row that holds another head it learned before the request may be the older one, as when that head's `synchronize` delivery was lost, so that head is read.
  A run GitHub finished then reaches the record and the head settles; one GitHub still runs leaves the record as it was, and the listener asks again after its wait.
  A read that fails is read again after the verify loop's own backoff; one no later read mends deletes the request and logs `ci verify gave up a read request`.
  Read cleanup compares the request's server-created timestamp as well as its head and revision before the revision-CAS delete; replacement between that comparison and the write remains a check-then-write window.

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

- **The GitHub App client's paged readers.**
  The comment, close-event, commit, file, commit-pull, annotation and App-installation listings check the page after a full replayed page even when its kept Link is stale.
  A suite's check-run listing needs no such check: every page carries the suite's `total_count`, so a run added past a full page changes each page, and GitHub answers none of them `304`.

- A read of one head is every page of its check runs (`filter=all`) and its check suites, and of its commit statuses where the App's token holds Commit statuses (below), one request after another with `cireconcile.RequestPace` (500ms) between two of them.
  Before it, the App client looks the repository's installation up where its cache lacks it, and mints a token where it holds no live one for that installation, first reading the installation's grant where that has left its cache (`githubapp.Client.RepositoryTokenWithStatuses`); it keeps an installation and a grant `installationsCacheTTL` (10 minutes) and a token until shortly before it expires.
  Each read is still made, but where the client kept the page's last answer, it makes the request conditional on that answer's `ETag` (`githubapp.ConditionalReads`), so an unchanged page is answered `304`, which GitHub charges nothing for, and the read answers the page as GitHub last gave it.
  The client keeps no answer over 1 MiB, even when the reader accepts a larger body, so such a page costs a full, charged request each time.
  A `304` whose own `ETag` selects that cached answer under RFC 9111 §4.3.4 updates the stored headers and validator for later reads, within the same byte bound; an unmatched or late validation leaves the cache unchanged and cannot overwrite an answer replaced or evicted while it was in flight.
  A head's own readers, including its workflow-run listing, need no extra probe: growth changes the page's `total_count` or its newest-first body, so GitHub answers with the new page rather than a `304`.
  Where the record lacks the facts of a GitHub Actions suite of the head's runs, it also lists the head's workflow runs (`/repos/{owner}/{repo}/actions/runs?head_sha=`, at most 10 pages, `readWorkflowRuns`) and writes each suite's workflow file, event, run id and attempt before the runs.

- Each run and each completed suite is recorded through the mapping a webhook's own body goes through, so a read over a run the listener already recorded changes no record, with three exceptions: it restores the `app_id` and `started_at` an earlier writer dropped; where a check keeps no concluded run while its own run is skipped or unfinished, as a record written before that field or rewritten by an earlier release holds none, it records the older concluded run it reads as that check's concluded run (`cistore.Check.Concluded`); and on a check of ci-ok's whose own run began at or after `contracts.CIOKEvidenceEnd`, it keeps the newest completed run of that name that began before then (`cistore.Check.BeforeCIOKEnd`, `foldBeforeCIOKEnd`).
  Restoring only `app_id` and `started_at` writes the record without re-arming the head or changing its quiet period; a concluded run moves the snapshot, and a run of ci-ok's kept from before the end changes what the check states settler reads, so either re-arms the head and clears `settled_hash` (`cistore.Store.applyCheckRun`).
  None of these cases publishes a settlement.
  A run GitHub has not finished (queued, in progress, waiting) is recorded too, as its own webhook would have been: a read that recorded a head's finished runs alone would leave the CI store a record of finished checks, and the store would announce `checks settled` for a head whose CI GitHub was still running.
  The record's ordering keeps such a write from taking the head back: a queued or running run never replaces the same run finished, nor a newer run of its name.

- A head's runs are one write of its record, one compare-and-swap (`cistore.Writer.RecordHeadRuns`), so they land together or not at all.
  The same listing then goes into the head's record under each other case spelling of the repository's name that the bucket holds, so none of them holds less than the others.
  A write that fails is named at WARN, `ci reconcile did not land every write of a head's check runs`, with `record_changed`, whether the head's own record changed; the pass counts that record and reads the head again after the wait.
  A write that would take the record past its bound is refused whole: the store writes the record as it was, marked Overflowed, so the head never settles.
  The head's completed suites and final commit statuses use one separate compare-and-swap after the check runs, with each observation's ordering and repository identity preserved.
  If that group exceeds the record's size bound, it writes nothing, including no overflow mark or removed status; the suites and then statuses fall back to their individual writes, in listing order, so one refused item loses no peer's evidence.
  Other storage errors leave the group unrecorded without individual retries.
  A suite naming another commit is written to that commit's own record, outside the group.
  Only a completed suite is recorded: a suite that is not completed can hold the head as a queued run does (`suiteHolds`, `packages/envoy/internal/cistore/cistore.go`), so one left queued with no run of its own would hold it for ever.

- Only the App named by `DISPATCH_VERDICT_APP_ID` can contribute `tester` and `architect` check runs.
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

- The verify loop (`cireconcile.Reconciler.Verify`) runs every 5 seconds (`cireconcile.VerifyInterval`) in each Dispatch process whose roles include `worker`: it lists the verify requests, each at the revision the bucket holds it at and with the identity of the stream it was read in, with no lease.
  After that listing succeeds, every pass takes the lease to list the verify requests again and prepare the verify and read requests (below).
  It lists the verify requests from the process's one watch of the verify keys (`cistore.VerifyWatch`), which the loop's first pass makes and which follows every put and delete of the bucket while the loop runs: a new watch of the bucket's last message on each key starts at the stream's first sequence, and every answered request leaves a delete marker for the bucket's 7-day TTL, so the server serves each new watch by walking the stream from its oldest verify message.
  Six events make a new watch, a walk of the bucket whole: the bucket deleted and created again; the watcher ended (its connection closed, or nats.go met a failure it does not retry while it made its ordered consumer again); a read whose scan delivers nothing for 8 seconds; a read whose completion check cannot read the bucket's stream; reads of the stream failing without a break for 30 minutes; and a read of the stream answered "stream not found" for the stream the watch reads.
  The watcher's own re-reads wait a backoff of 5 seconds, doubled at each up to 2 minutes and from 5 seconds again once a read completes (`kvwatch.WithRereadBackoff`, which also sets the 8-second scan idle timeout, `kvwatch.BackoffScanIdleTimeout`), and the watcher stops the read it is to re-read when it arms one, which deletes that read's consumer, so no consumer of the watch is left to nats.go in the wait; a listing makes the watcher again when it ended, when its connection closed while a re-read waited, or when a read of the stream was answered "stream not found", by the same backoff: at once, then after 5 seconds, doubled at each up to 2 minutes, and at once again after a listing has found the watch following.
  So a hub that stalls costs each process at most one walk of the bucket whole every 2 minutes once the backoff has reached its cap, starting from 5 seconds again after each read that completes.
  After a NATS reconnect, and at each check of the consumer's idle heartbeats, every 10 seconds, that heard nothing since the check before, nats.go makes the watch's consumer again from the record after the last verify record it delivered, and the server walks every block written since that record, the bucket whole for a watch that has delivered no record yet; a read whose scan delivers nothing for 8 seconds is stopped then, before nats.go's first check, 10 seconds after the consumer's create, and the shutdown deletes the consumer.
  A listing waits up to 4 seconds until the watch follows the bucket, its first read or the read a repair or a re-read began, and answers an error if it does not by then; it forgets a request the bucket stored longer ago than the bucket's MaxAge, which the bucket expires with no delete marker.
  The watch follows the bucket a moment behind its writes, so a request written as a pass lists may be listed only by the next pass.

- A process that runs the verify loop keeps a second watch, of the `read.*.*.*.*` keys (`cistore.ReadWatch`), while the loop runs.
  The process's `VerifyWatch` creates this separate watch and ends both under the caller's shutdown deadline; pass-bound writers share it through that owner, while each watch keeps its own copy, repair and revision barrier.
  Its first listing, or a listing after the watch broke, reads the bucket's read requests once; between them it follows each put and delete.
  A listing captures its watch's storage incarnation, reads the newest revision of those keys from the stream's leader, and confirms the live storage incarnation against that watch.
  It then waits, within the same 4 seconds, until the watch has delivered that revision and returns no copy whose watch or applied position belongs to a replaced stream (`cistore.Writer.ReadRequests`).
  The copy covers the leader barrier, not later writes that precede the identity confirmation.
  These two remote reads include acknowledged writes and exclude acknowledged deletes without walking the bucket.
  Listings share one process-owned repair, bounded separately from their 4-second waits, so one caller's deadline does not abandon setup that a later caller needs.
  The repair's bound is five request allowances plus the 8-second scan-idle allowance, 58 seconds with the default request waits; shutdown cancels it and joins it within the caller's deadline.
  The loop lists them at every pass, so a read request written while the loop answers a backlog waits for no listing behind the work it already holds.
  The listing is made under the lease, as the pass that holds it begins (`cireconcile.Reconciler.listReads`): a listing holds only the requests the bucket still holds, so a pass does not read a request the other process answered before it took the lease.

- Each pass takes the lease `ci-verify`, its own reservation of the lease pool and apart from the reconcile pass's, and lists the verify requests again under it before refreshing their placement.
  Another process's pass may have answered and deleted some of the first listing's requests before this pass took the lease, so the pass answers only verify requests from its under-lease listing.
  A failed re-list leaves the verify requests for a later pass, without falling back to the pre-lease listing; the pass still lists the read requests under the lease.
  The verify watch follows the bucket a moment behind its writes, so a request deleted just before the lease can still be listed.
  A second handling of it writes no second stop or answer and deletes no newer request, since those writes are guarded, but it can read the head from GitHub again or, for a former head, mark the pull request's issues again.
  The pass answers the requests it lists up to 8 at once (`verifyAnswerConcurrency`, the number delivery's reconcile reads pull requests with and the results read reads heads with), the read requests among them.
  It takes them up from one queue, oldest first, whatever their heads stand at (below), so no backlog, which can end every pass at its 30-second bound, holds an older request back.
  Each write the pass makes to the CI bucket under that lease waits at most `cistore.RecordWait` (4 s) for the bucket's answer, as the CI writer's other writes do: the delete of a request it answered or read (`DoneVerifying`, `DoneReading`) and each compare-and-swap of a record outside the batched writes (`MarkHeld`, `RetireVerify`).
  Once 30 seconds have passed after the joined read listing and placement refresh, the loop starts no more requests.
  A request already in progress can finish within its own 25-second budget, which starts at its first REST request (below), so its wait for its turn at the pace costs it nothing; until that request, the same 25 seconds from its take-up bound it.
  A request that exhausts that budget stays queued and backs off like other transient failures, so later heads can be read, and is limited (below).
  A request the pass did not start does not back off.
  A head whose full read still takes more than 25 seconds keeps retrying on that schedule; no partial read counts as an answer.
  Under the lock, the verify re-list waits at most `cistore.RecordWait`.
  After it returns, the read listing and the verify requests' placement refresh (below) run together, each bounded by `cistore.RecordWait`; both finish before the pass's 30 seconds start.
  The lock can cover up to 8 seconds of preparation, then up to 80 seconds of work (30 seconds of take-ups, up to 25 seconds from a take-up to the answer's first REST request and 25 seconds after it), plus separately bounded cleanup such as rolling back a head transaction and unlocking the lease.
  Pass starts are at least five seconds apart.
  After a pass with at least one failed attempt and at least as many failed attempts as written answers, the loop waits five seconds after releasing the lease, so a healthy process can take over from one whose GitHub or storage calls fail.
  A failed attempt ends in an error and leaves its request waiting, including a whole GitHub read whose storage write failed.
  A written answer or hold counts only after a whole GitHub read; cleanup without a GitHub read, a known rate-limit refusal and a permanent-error give-up count as neither.
  Every other pass keeps its start-time cadence, so a productive pass that reaches its admission deadline is due again as soon as it releases the lease.
  If verify was disabled for a rollout, re-enable `ENVOY_CI_VERIFY` after Dispatch runs the new release.
  With pending requests, check that `ci verify reached its pass deadline` reports `elapsed` through cleanup, another pass takes the lease, and waiting requests receive answers.

- The pass puts the verify requests and the read requests in one queue, each at the moment it last waited on a look: its write, or, for a verify request Dispatch held, its last held answer, the record's `verify_held_at` where its `verify_held_rev` and `verify_held_stream` are the request's revision and stream (below), whichever process wrote the hold (`cistore.Writer.VerifyPlaces`); of two at one moment, the one the bucket took first goes first.
  Each free place takes the first request in that order that is due and whose head has no answer running (`cireconcile.Reconciler.answer`), whether its head is open, merged, closed or moved on, except as the limit below orders it.
  A request is due unless this process's own memory of its head has it wait: a failed answer's backoff, or this process's retry of a request it held (below); a failed attempt that held its place 5 seconds or less moves no request back, and its backoff decides only when the request is due again.

- A request is limited when its last attempt in this process failed after holding its place more than 5 seconds (`verifyLimitedAfter`), whatever the error: a read that hangs until its budget ends, or one GitHub ends with a 502 after some 10 seconds.
  A read's failure state belongs to its head, request revision and storage write timestamp, so a later read request of the same head inherits no limit or backoff even when replaced storage repeats the revision.
  A pending request's state does not expire while the process lacks the lease; an absent request's state is forgotten an hour after its last failure, and a replacement read request drops its predecessor's state.
  A verify failure belongs to the head, episode, claim ID and stream; rewriting the same surviving claim at another revision keeps its failure state, while a new claim or stream starts afresh.
  While any other request is due, at most two places run limited requests (`verifyLimitedPlaces`), and while a limited request may still start in the pass those two are filled first, with the limited request this process tried longest ago; where no other is due, limited requests may take every free place.
  A limited request starts only where its whole 25-second budget ends inside the pass, so in its first 5 seconds, judged at its first REST request, where that budget starts: one whose turn at the pace comes later sends nothing and waits for a later pass, with no backoff, rather than hold this one open.
  A refusal also stops a shared installation lookup before its HTTP transport; another caller sharing that lookup retries under its own permit instead of inheriting the refusal.
  So heads whose reads hang hold at most two of the 8 places while other requests wait, and are still retried on their backoff, however late that makes them, and never given up for it.
  A request of a head whose answer is still running, a read request's included, is passed over and keeps its place, so one head's reads never run beside each other and no other request waits for that answer; where every request left waits on such an answer, the pass takes the next up once one ends, and nothing waits for a retry to come due: a request whose retry is not due is left to a later pass.
  A request written while a pass runs waits for the next pass's listing, which places it by its write.
  So a request waits past the listener's ten minutes only where more than ten minutes of older work stands ahead of it; past that, requests are still answered in the same order.
  As an estimate, ten minutes hold 2,500 GitHub requests, one started each 200 milliseconds (below), with the pauses between passes: about 830 heads at three requests a head, or about 625 at four, the cost of a head whose record lacks the workflow facts of its GitHub Actions suites.
  No number is promised at other timings, and fewer heads fit where reads that hang hold places.

- To learn the holds, the pass refreshes each current verify request's record from the stream leader under its exclusive lease, with one `cistore.RecordWait` for the entire batch.
  After the under-lease verify re-list, this batch runs beside the fenced read listing; the pass joins both before it builds the queue or starts the admission timer, even if one preparation fails or its context ends.
  It reads unknown placement first, then the least recently refreshed placement, using a process-local successful-refresh ordinal rather than elapsed time.
  Successful reads and this process's held answers advance that ordinal, including when clock values tie; failed, timed-out, malformed and unvisited reads do not.
  Refresh order does not change service order: the queue still sorts by the request's write or last held answer.
  A read that fails, or that the wait ends, stops the reads, and a record that does not decode is passed over.
  A request not read uses the process's remembered placement, or its write where none is known; that fallback is not permission to skip a healthy read on a later pass.
  A request the watch has replaced since the listing is placed as the replacement, with its own episode, stream, revision and write time, with no read of its record.
  A pass starts no further answer once its context has ended, a limit on the App's budget is in force, or an answer has met one; the answers already started finish.

- The 8 bound the requests in flight, not how many start, so the loop starts its REST requests (a head's check runs, check suites and statuses, its workflow runs where they are listed (below), the read of a held head's pull request by its number, and the installation lookup and token mint the client's cache lacks), those of every answer running at once and of the read requests, at most one each 200 milliseconds (`cireconcile.VerifyRequestPace`, which the process sets on `VerifyPace`): 300 a minute, nominally 100 heads a minute at three requests a head or 75 at four.
  Each request takes its turn just before it is sent, after its read of the shared rate limits in Postgres (`githubapp.WithRESTRequestPermit`), so reads of the limits that take different times bring no two sends closer; it waits for its own turn, and once it wakes starts only where 200 milliseconds have passed since the request that last started, or waits again, so two waits that end late together still send their requests 200 milliseconds apart.
  After its turn, the client checks in memory, not Postgres, for a hold of that scope which its look in the shared limits did not decide: one learned while the request waited, one the shared limits did not take, or any known one when that look failed.
  A refusal keeps the request queued without a failed attempt.
  At 281 milliseconds a request, the fastest of six production check-run reads through Dispatch's proxy with Dispatch's own time in it, 8 at once could start some 1,700 a minute, past the 900 points a minute GitHub's secondary rate limit allows REST requests, which every caller under the installation shares; the loop's 300 and a pass's 120 (`cireconcile.RequestPace`) come to 420.
  Just before an answer reads its head from GitHub, it looks the head's request up again in the watch, as the watch holds it then, with no wait and no NATS call (`cistore.Writer.VerifyRequest`): a request the watch no longer holds, answered by the other process or withdrawn by the listener, costs no read and no answer; one the listener has written again since it was placed goes back in the queue at its own write, never its predecessor's place, and is answered at its newer revision, under that request's episode, when a place takes it up there; and while the watch does not follow the bucket, the request is answered as listed.

- A verify answer reads the head from GitHub whole: every page of its check runs and check suites, and of its commit statuses where the token holds Commit statuses, sending the ETag of the last kept answer for a repeated GET.
  Where the record lacks the facts of a GitHub Actions suite of the head's runs, it lists the head's workflow runs too, as the pass does (`readWorkflowRuns`), with the same conditional-read behavior.
  It writes what it read by the pass's own rules, the runs in one compare-and-swap, and then writes the request's revision and the stream identity as the record's `verified_rev` and `verified_stream` (`cistore.Writer.MarkVerified`): the revision it looked up before the GitHub read, kept through every retry of that write and never read again after the GitHub read.
  `MarkVerified` refuses an answer read in a stream the bucket is no longer held in, since a bucket deleted and created again numbers its revisions from 1 again.
  A read that fails, a listing that does not end, and a write that does not land write no `verified_rev`; an answer read whole counts even when it is empty.
  The loop reads a head it failed on again 1 minute later, and after each further failure of the same claim and episode in the same stream waits twice as long, up to 8 minutes (`verifyRetryAfter`); a new episode, claim or stream is read at once.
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
  Each process whose roles include `worker` keeps a head's last-read run ids with its other verify state while its episode has a pending request, until it answers the head or retires its episode; once no request of that episode is listed, `verifyForget` after its last held or failed read can remove that state.
  The `ci-verify` lease goes to whichever process wins it at each pass, so a read compares against its own process's ids.
  After a restart, after answering the head or retiring its episode, or before that process has read the head, it has no prior set.
  A set older than another process's holds the answer at least as often, since the run listing keeps every attempt (`filter=all`), and the times still hold the head whatever the set holds.
  For a failed whole read, the loop gives an episode up only for a failure no later read mends, at once: the App not installed on the repository, GitHub's 404, 410 or 403 with no rate limit behind it, a page past the response limit, a listing past 100 pages, or the answer's own write past the record's bound.
  It logs one ERROR, `ci verify gave up an episode: no later read of the head mends its failure`, marks the issues that hold the head's pull request where the head is still that pull request's open head (`check_states_owe_pull_request`), so the check states settler publishes the state the record holds, which the listener will not settle, then deletes the request at its revision, and deletes later rewrites of that same claim and episode in that stream unread.
  A mark that fails is logged, and the request stays for the next pass.
  A write of what GitHub answered past the record's bound is no failure: the store writes the record marked Overflowed, which never settles, and the listener lets its claim go when it sees that.
  Before deleting an answered or given-up request, the loop checks its stream and compares the leader's head, revision, episode and claim ID (`cistore.Writer.DoneVerifying`), so a request written during the read or recreated at the same revision stays for its next read.
  KV delete itself guards only `LastRevision`, leaving the same check-then-write replacement window as `MarkVerified` and `RetireVerify`.
  A deleted or missing request leaves the watch only when the cached copy still holds that full request identity.
  So a request removed with no delete marker, by a purge of its key, is not listed again, and old cleanup does not evict a newer incarnation.

- **A running-suite request whose head is no longer current.**
  This path requires a running-suite hold; Dispatch also retires requests for recorded former heads without reading GitHub.
  The request must name a nonempty claim ID, and Dispatch must have a readable `pull_request_heads` row for its own repository and number.
  Neither the row's state or SHA nor a list of pull requests at the SHA proves currentness.
  Dispatch makes one unconditional `GET /repos/{owner}/{repo}/pulls/{number}` of that request's own pull request, with the whole verify read's installation token, client and counter (`readNamedPull`, under `githubapp.Unconditional`): the conditional-read cache keeps none of its answers, so each such read is GitHub's whole answer of that moment.
  Each process whose roles include `worker` makes at most one such attempt each 30 minutes for the exact owner, repository, number, SHA, request revision, episode and stream (`verifyCurrentnessInterval`).
  The interval starts once the attempt reaches the HTTP transport, even when the connection then fails; one that a hold or an ended budget stops before that starts none, so the next eligible pass can try again.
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
  Where the guard finds the episode already ended, the stop writes nothing, and the INFO is `ci verify found an obsolete episode already ended`, with the same fields but without `stop_revision`.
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

- A pass logs one INFO `msg="ci reconcile pass"` line: `heads_unread`, `heads_recorded`, `heads`, `records`, `rate_limited`, with `rate_limit_scope` and `rate_limit_until` when it stopped at one, and then `requests`, `heads_failed`, `heads_waiting`, `heads_answered`, `heads_held`, `heads_given_up`, `listener_marks`, `marks_read`, `first_head`, `last_head`, `deadline_reached`, `duration`, `ci_results_run_pages`, `ci_results_runs_listed`, `ci_results_runs_read`, `ci_results_runs_recorded`, `ci_results_runs_refused`, `ci_results_runs_pending`, `ci_results_runs_failed`, `ci_results_runs_capped`, `ci_results_runs_abandoned`, `ci_results_runs_not_found`, `read_requests_read` and `read_request_requests`.
  A pass whose CI record writer does not bind logs `ci reconcile pass bound no CI record writer` at INFO instead, with the error, and takes up nothing (`Reconciler.Pass`, `packages/envoy/internal/dispatch/cireconcile/pass.go`).
  `heads_unread` is the heads the pass took up: the open heads an event left unread for CI, and beside a listener of the release before, where the process knows which listener ran in the last hour, every open head it took up, stamped or not; `heads_recorded` is those of them whose record carried them already, which cost no GitHub call, and `heads` those it read from GitHub whole; `first_head` and `last_head` name the first and the last of those, each `owner/repo#number`.
  `requests` is the GitHub requests the pass sent for those heads, and `records` the records it changed, one for each head whose record a write of the pass changed: a head's runs, its suites and its statuses all write the one record of that head (`cistore.Key`).
  `heads_failed` counts the heads whose read failed, `heads_waiting` those whose record carries nothing after their read (no webhook has marked it, it holds no check run, or it still holds a verify stop the pass did not clear), both left to read again, `heads_held` the heads the pass left out because they wait still, and `heads_given_up` those stamped for a failure no later read mends.
  `heads_answered` counts heads whose own read supplied a stamp; `heads_waiting` excludes them.
  `listener_marks` says whether the pass ran beside a listener that marks records (`true`) or beside one of the release before (`false`), as it stood once its read of the marks ended, which decides whether a head whose record carries nothing waits or is read at the next pass (A head the pass reads again, above); `marks_read` says whether that read succeeded.

  The `ci_results_*` counters on that line are zero in this release: delivery reconcile runs the [CI-results repair](/legion/dispatch/server/ci-results-repair/) separately.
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
