---
title: CI-results reads
---

Dispatch records the results of a completed push run of `.github/workflows/ci-results-push.yaml`, and of a completed scheduled run of `.github/workflows/ci-results.yaml` on `main`, of a project's default repository (`delivery.CIResults.Read`);
`GET /api/v1/projects/{key}/results` answers each recorded read.
Each read is recorded once, with its outcome, in `spec_check_run_reads` ([migration `20261201131239`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261201131239_spec_check_run_reads.up.sql)).
Dispatch learns of these runs from GitHub's events alone, and lists no CI-results run on a timer: a read that fails is retried from the event Dispatch kept, and a run whose event never reached Dispatch is read by a catch-up of its range (below), which an operator requests, or Dispatch requests itself when it detects that events may be lost or that the event store holds a completed run no read is recorded of.
It reads no check run, check suite or commit status of a pull request's head.
See [CI intake](/legion/dispatch/server/ci-intake/) for records built from events and [CI repair](/legion/dispatch/server/ci-repair/) for recovery of an expired copy.

## From the event

- GitHub's `workflow_run` event names a completed run; the listener relays it whatever pull requests the run names (`contracts.GithubEnvelopes`), and the GitHub intake hands it to the reader ([Background loops](/legion/dispatch/server/background-loops/)).
  A run on the repository's default branch, which every recorded run is (a push to `main` or a schedule at `main`), comes in two copies: the default-branch copy, on a subject `…default_branch.workflow.<file>.completed.<event>`, and the plain one, `…workflow.<file>.completed`.
  The intake routes only the plain copy and acknowledges the default-branch copy unread, so a run is read, and a failed read handed back and owed, once.

- The read is for the first project by key that defaults to the run's repository; a run of a repository no project defaults to is not read.
  A read that records or refuses the run logs INFO `dispatch delivery: read a CI-results run` with `repo`, `run_id`, `attempt`, `project`, `outcome`, `results` and `code`.

- The intake's calls to GitHub count under the caller kind `webhook_intake` in the [GitHub rate reading](/legion/dispatch/running-dispatch/#github-rate-reading).

## A read that fails or is pending is owed

- A read that fails for a reason that can pass (a 5xx, a 403 that is no rate limit, a rate limit, a timeout, Postgres not answering) is retained in `delivery_owed_envelopes` at once, on its first delivery, with INFO `dispatch delivery: saved an envelope for reconcile`; the intake does not read it again.

- A read that finds the run's attempt not completed at GitHub (a pending read) is handed back to be delivered again 10 seconds later, logging WARN `dispatch delivery: a CI-results run is not completed at GitHub, so its read is pending; handing the envelope back`, for up to 30 deliveries, and is then retained the same way.

- These outcomes are final and owe nothing: GitHub answers 404 for the run, the App is not installed on the repository, the attempt is not the run's latest (the later attempt's own event reads that one), or the envelope's `run_id` or `run_attempt` is malformed.
  The intake logs WARN `dispatch delivery: process event` and acknowledges the envelope.

- Each pass of the delivery reconcile replays the owed envelopes that are due.
  It reads an owed CI-results envelope's run in the pass's first replay, before the pass reads the delivery settings, so it does where no delivery is configured, and reads it once in the pass through the same reader (`delivery.Reconcile.replayOwedDeliveries`).
  The replay picks such an envelope by the subject the listener published it on, which ends `.workflow.ci-results_yaml.completed` or `.workflow.ci-results-push_yaml.completed`.
  An owed envelope whose run no read can record (its attempt is no longer the run's latest, its `run_id` or `run_attempt` is malformed, or no project defaults to its repository now) is dropped with one WARN, `dispatch delivery: dropped an owed envelope GitHub has no answer for`.
  A read that records or refuses the run (INFO `dispatch delivery: read an owed CI-results run`), finds its read recorded already, or meets one of the final outcomes above ends the debt and deletes the row.
  A failed or pending read keeps it: its next try waits two pass intervals, doubling with each failed try up to an hour, and a rate limit waits two intervals without counting as a try.
  The replay takes first the due CI-results envelopes whose run started six to seven days ago, whose reports expire soonest (below), then the others by when they fell due.
  An envelope's run time is its payload's `run_started_at`, else its `updated_at`, else the envelope's receipt, so a delivery GitHub sent again days later is aged by its run and not by its arrival.
  A replay reads at most 100 envelopes, stops after a minute, and stops at a rate limit.

- The replay's calls count under the pass's caller kind, `delivery_reconcile`.

- An envelope is lost in four ways, and Dispatch counts each in `envoy_dispatch_delivery_envelopes_lost_total`, by `reason` and `kind` (`ci_results` for a completed run of a CI-results workflow, `pr`, `workflow` or `other`); every series reads 0 from the process's start:

  - `reason="unsaved"`: the owed table refuses the envelope (a data or integrity error), or stays unreachable for twice the 30 deliveries, so the intake acknowledges it with ERROR `dispatch delivery: could not retain the owed envelope; acknowledging it, and the facts it carries are lost`.

  - `reason="expired"`: the delivery reconcile deletes an envelope owed for 28 days with ERROR `dispatch delivery: owed envelope expired with its work still owed`.

  - `reason="missing"`, `kind="ci_results"`: the delivery reconcile finds in the event store a CI-results run completed an hour ago or more that no read is recorded of (below).

  - `reason="artifact_expired"`, `kind="ci_results"`: a read recorded in the last 7 days refused its run as `ARTIFACT_EXPIRED`, its report gone before the read (below).

  A lost CI-results envelope of a repository a project defaults to requests a catch-up of that repository (`reason` `owed_unsaved` or `owed_expired`) from 72 hours before the envelope's receipt to the request (`delivery.CIResultsDeliveryReach`, GitHub's 3 days to redeliver a webhook), logged at WARN `dispatch delivery: requested a CI-results catch-up for …`.
  An expiry requests it in the transaction that deletes the envelopes, from the earliest receipt among them.

- A job of `ci-results.yaml` keeps its report 7 days (`delivery.CIResultsRetention`), and an owed envelope lasts 28, so debt can outlive the report it would record.
  Each pass of the delivery reconcile, before its catch-up, counts the CI-results debt at risk by the run's own time, not by when Dispatch received it: owed CI-results envelopes whose run started 6 days ago or earlier (the run time above), and open catch-up gaps whose run's latest attempt started 6 days ago or earlier (`delivery.CIResultsRetention` less `delivery.CIResultsRetentionMargin`, a day).
  Where it finds any, it logs one ERROR line, `dispatch delivery: CI-results runs still owed are near or past their reports' retention; they are read first`, with `owed`, `gaps` and `oldest`.
  The replay and the catch-up read the debt whose report has not yet expired first, so a day of passes reads it before the report goes.

- Each pass of the delivery reconcile also counts each read recorded in the last 7 days, whatever its run's age, that refused its run as `ARTIFACT_EXPIRED`: such a read is a loss, usually a read that landed after day 7 (an owed replay on day 8, a catch-up of an old range, the day-28 catch-up of an expired envelope).
  For each such attempt, once (`ci_results_missing_runs`, `reason` `artifact_expired`), it counts `envoy_dispatch_delivery_envelopes_lost_total{reason="artifact_expired",kind="ci_results"}` and logs ERROR `dispatch delivery: a CI-results run's read found its report expired; its results are lost` with `repo`, `run_id`, `attempt` and `read_at`.
  It requests no catch-up: the refusal is recorded, and no read can find the report again.
  It reads Postgres alone, with or without an event store.

## A catch-up of runs no event brought

A restart, a lost webhook or a listener outage can leave a run whose `workflow_run` event never reached Dispatch.
A catch-up request is one row of `ci_results_catchups` ([migration `20261225034239`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261225034239_ci_results_catchups.up.sql)), keyed by `repo` and `requested_at`.

- An operator who knows the range inserts one; its `reason` is null:

  ```sql
  insert into ci_results_catchups (repo, since, until)
  values ('<owner/name>', '<RFC3339>', '<RFC3339>');
  ```

- Dispatch inserts one for each repository a project defaults to when it detects that events may be lost, in the transaction that records the merge window's gap of the same loss where the merge window records one; its `reason` names the detection:

  - `stream_recreated`: the merge window's repair pass finds the notification stream created again (a new stream identity).

  - `durable_behind`: the repair pass finds the delivery durable not caught up for the stream's age limit, less an hour, so its oldest events may have expired unread.

    The repair pass runs only where the merge window holds a repository, so a Dispatch with no merge window detects neither of these two.
    It keeps no acknowledgement checkpoint of the stream: messages that expire before the durable reads them, after a restart or an outage longer than the stream's age limit, are found by the missing-run check below, which needs no merge window.

  - `durable_created_at_tip`: the intake creates the delivery durable at the stream's next message with no start of its own, so it skips what the stream held; only for a repository a CI-results read is recorded of, so a first start requests nothing.

  - `messages_lost`: the intake sees the durable skip messages its filters held (a purge, an expiry or a loss).

  Each runs from 72 hours before the durable's last `caught_up_at` (`merge_window_event_stream`), or from 72 days back where none is recorded, to the request.
  A loss longer than 72 days is requested in rows of 72 days, each with its `requested_at` at its own `until`, so the oldest is taken first.
  An operator who wants a longer range inserts such rows too: a transaction's `now()`, the default `requested_at`, is one value.
  A request Dispatch inserted whose listing has not started is folded into the next one for its repository, which starts at the earlier `since` of the two, so a burst of detections leaves one request.
  The detection's log line names the number of requests in `ci_results_catchups` (the merge window's ERROR `dispatch: merge window: events may have been lost …`, the intake's ERROR `dispatch delivery: the delivery durable lost messages before delivering them …`, or its WARN `dispatch delivery: the delivery durable is created at the stream's next message …`).

- Dispatch also inserts one when the event store holds a run GitHub completed that no read is recorded of; its `reason` is `run_missing`.
  This missing-run check runs each pass of the delivery reconcile, before its catch-up, and asks GitHub nothing.
  It reads the event store ([its reference](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/telemetry/REFERENCE.md)) as Dispatch's read login (`DISPATCH_CLICKHOUSE_URL` with `DISPATCH_CLICKHOUSE_READ_USER`, role `legion_dispatch_reader`), which reads the CI stream `ENVOY_CI_EVENTS`, a stream Dispatch's own intake does not read: `events.ci_runs` with each attempt's jobs from `events.ci_jobs`, and each completed `workflow_run` marker of `events.ci_markers` (a delivery too large for the hub) with a left join by its delivery to `events.github_deliveries`, which names the marker's run.
  It takes each run of `ci-results-push.yaml` on a push or `ci-results.yaml` on a schedule at `main` of a repository a project defaults to, at the latest attempt the store holds, and judges that attempt by one time:

  - an attempt GitHub reported completed, by its `updated_at` (else its `run_started_at`);

  - an attempt not reported completed whose jobs the store holds all completed, as when GitHub never sent the completed `workflow_run`, by its newest job's `completed_at`.

  The attempt is missing where that time is between 6 days ago (`delivery.CIResultsRetention` less `delivery.CIResultsRetentionMargin`) and an hour ago (L, `delivery.CIResultsMissingRunWait`), no read of the attempt or a later one is recorded, no owed envelope names the run, no open catch-up gap names the run, and no earlier pass took the attempt (`ci_results_missing_runs`, whose rows are deleted 7 days on).
  An earlier attempt of a re-run is not judged, and a run younger than L is not judged yet.
  For each missing attempt the pass counts `envoy_dispatch_delivery_envelopes_lost_total{reason="missing",kind="ci_results"}` once, logs ERROR `dispatch delivery: a CI-results run completed and no read of it is recorded; requested a CI-results catch-up of its repository` with `repo`, `run_id`, `attempt`, `path`, `event`, `github_completed`, `run_at`, `since` and `ci_results_catchups`, and requests one catch-up of the repository from a day before the attempt's start to the request.
  A pass takes at most 100 such attempts of a repository, oldest first.
  So a stalled or restarted intake, messages expired from the notification stream, an owed save that failed, a read that GitHub answered 404, and a catch-up that gave up each show within L as a completed run with no read.

- The missing-run check is UNKNOWN, never clean, where it cannot see.
  Each pass that cannot judge every default repository writes no marker for what it could not judge, sets the gauge `envoy_dispatch_ci_results_missing_check_unknown` to 1, and logs one ERROR line, `dispatch delivery: the CI-results missing-run check is UNKNOWN`, with `check` `ci_results_missing`, `unknown` naming each kind, `repos` naming the repositories of a kind that names one, and `error`; a pass that judges them all sets the gauge to 0.
  `not_configured` alone, which a running process cannot change, is logged at the process's first pass and again only after a pass that ended otherwise, so a Dispatch with no ClickHouse logs the line once and its gauge reads 1 every pass; each other kind is logged every pass it holds.
  The kinds:

  - `not_configured`: no ClickHouse URL or no read user, so no store to read.

  - `read_failed`: a read of the store or of Postgres failed, a read past `legion_dispatch_reader`'s limits (5 s, 200 MB, 100,000 rows) among them.

  - `store_stale`: the store is behind Dispatch: Dispatch received a CI delivery more than L after the store's newest write of the CI stream (`events.bus`), or more than L after a day ago where the store holds none in the last day.
    Dispatch's evidence is the newest GitHub delivery of a workflow run its CI record holds (`max(ci_workflow_runs.last_delivery_at)`, read through the index `ci_workflow_runs_last_delivery`, whether the record is fed from the CI copies or from the notification lane) and the newest owed CI-results envelope (`delivery_owed_envelopes.received_at`); a read Dispatch recorded, and a repair or backfill answer it published, are no evidence.
    A store and a Dispatch both quiet, as at night or over a weekend, are not behind, and the check runs.

  The store read is bounded by run id, so it does not grow with the store's history: GitHub's run ids grow with the runs' creation, and an attempt the 6-day window takes was created at most 32 days before the window starts (a re-run up to 30 days after creation, `delivery.CIResultsRerunLimit`, queued and run for up to two days more).
  The bound is the greatest run id Dispatch knows was created before then, of a read it recorded or of a catch-up gap's run started before then; with none known (a new deployment) the read takes the store's whole history.
  A re-run that changes later than that is not seen by this check.

  - `marker_unresolved`, for one repository: the store holds a completed `workflow_run` marker of the repository whose delivery `events.github_deliveries` does not hold, so the check cannot say whose run it completed.

  - `store_empty`, for one repository: the store holds no run of the pairs in the window while Dispatch recorded a read of the repository in it.

  The first three judge nothing; the last two leave out only their repositories.

- No check sees a run GitHub never sent any `workflow_run` of, or one whose deliveries the listener never published: the event store learns of runs from the same webhooks.
  Only an operator's request, which lists the runs from GitHub, reads such a run.

- A request covers each run of the two CI-results workflows that changed in its range: created before `until`, and created or updated (GitHub's `updated_at`) at or after `since`.
  A re-run keeps its run's creation time and moves `updated_at`, so an old run re-run in the range is read, at its latest attempt.
  `since` must be before `until`, the range at most 72 days (`delivery.CIResultsCatchUpRange`, the longest a run can hold a report to record after its creation), and `until` no later than `requested_at`, the insert's time (the check `ci_results_catchups_range` refuses any other range with SQLSTATE 23514).
  The pass lists each window once, so a range that ended in the future would miss the runs that changed after their window was listed; a run that has not completed when it is listed is still read once it completes (below).

- Each pass of the delivery reconcile, after its close step and before it reads the delivery settings, takes one request not finished (`enumerated_at` null, or `open` above 0).
  It takes first a request holding an open gap whose run's latest attempt started six to seven days ago, whose report expires within the day (`delivery.CIResultsRetentionMargin`); then a request not yet enumerated whose range reaches into those days; then the oldest request.
  A pass with no such request asks GitHub nothing for it.

- A request not yet enumerated is listed: for each CI-results workflow of the repository, the runs created from 65 days before `since` (a re-run starts up to 30 days after its run's creation, `delivery.CIResultsRerunLimit`, and lasts up to 35, `delivery.CIResultsRunTimeLimit`), but never more than 72 days before `until`, to `until`, oldest window first, in windows whose pages must list every run GitHub counts for them.
  Each whole window's runs in the range whose latest attempt has no recorded read become gaps, rows of `ci_results_catchup_gaps` with the time that attempt started (`run_started_at`, or the run's creation where GitHub names no start), whether or not the run has completed, and the window's end is noted in `listing_path` and `listed_through` in the same transaction, so a listing the pass's bounds cut short goes on from there in the next pass.
  A listing GitHub answers 404, because the repository holds no such workflow, lists no run and is no failure.
  A listing that fails, or that a window ends short of its count, adds one to the request's `listing_failures` and logs WARN `dispatch delivery: CI-results catch-up did not list the runs of a CI-results workflow; the next pass goes on from its last whole window`; a GitHub rate limit or the pass's bounds add nothing, and a window recorded sets the count back to 0.
  Once the listing has failed in 5 consecutive passes (`delivery.CIResultsCatchUpTries`), the request ends: `enumerated_at` is set, `gaps` stays null, `open` becomes 0 and `ended` is `listing_failed` (a give-up, below).
  Once both workflows are listed, `enumerated_at`, `gaps` and `open` are set.

- Each pass then reads at most 2 open gaps of the request (`delivery.CIResultsCatchUpReadsPerPass`), through the same reader, for the first project by key that defaults to the repository; the gaps it leaves are the next pass's.
  It reads first the gaps whose run's latest attempt started six to seven days ago, the oldest first, then the least recently tried (`tried_at`).
  A read that records or refuses the run, finds its read recorded already, or that GitHub answers 404 for, or whose attempt is no longer the run's latest, closes the gap: its row gets `closed_at` and `outcome` (`recorded`, `refused`, `read_before`, `run_not_found` or `attempt_not_latest`), and the request's `open` drops by one.
  A pending read, of a run not completed yet, keeps the gap open and counts no failure, so the run is read once it completes.
  Where the run's latest attempt is `queued` and started more than a day ago (`delivery.CIResultsQueueLimit`), the catch-up also lists that attempt's jobs: with no job, GitHub has left it queued, possibly for good, and the gap closes with `outcome` `abandoned` (a give-up, below); a 404 for the jobs closes it as `run_not_found`, and a listing that fails counts as a failed read.
  A read that neither finishes nor keeps a new answer (below), a 403 that is no rate limit included, adds one to the gap's `failures` and logs WARN `dispatch delivery: CI-results catch-up did not read a CI-results run and kept no new answer of it; a later pass reads it again`.
  A read that keeps a new answer sets the count back to 0, as does a pending read, and so does a read that fails after keeping one, which logs WARN `dispatch delivery: CI-results catch-up did not finish reading a CI-results run; a later pass goes on from the answers it kept`.
  Once 5 consecutive tries of a gap have made no progress the gap closes with `outcome` `failed` (a give-up, below).
  A GitHub rate limit ends the pass's reads there and counts no failure.
  So a request GitHub always refuses ends after 5 failed listings, or 5 failed reads of each gap, and a run GitHub leaves queued with no job closes at the first read of its gap after its first day queued; only a run still in progress keeps its request open, and so holds back the requests after it, until it completes, which GitHub forces by cancelling a run that reaches 35 days of run time.

- A request ends with no read, its open gaps closed with the same reason, `open` 0 and `ended` naming it, where its repository is one no project defaults to (`no_project`), one whose name GitHub does not allow (`not_a_repository`), or one the App is not installed on (`not_installed`, from the listing's or a read's installation lookup).

- Each give-up is a run whose results may be lost, so each counts one in `envoy_dispatch_ci_results_catchup_failed_total` by `reason` (`failed`, `abandoned`, `listing_failed`, `not_installed`, `no_project`, `not_a_repository`; every series reads 0 from the process's start) and logs one ERROR line.
  A gap closed `failed` or `abandoned` logs `dispatch delivery: CI-results catch-up gave up a run; its results are not read` with `repo`, `run_id`, `attempt`, `catchup_failed` and `why`; a request ended logs `dispatch delivery: CI-results catch-up gave up a request; the runs of its range it did not read are not read` with `repo`, `requested_at`, `catchup_failed` and `why`.

- To cancel a request, delete its row; its gaps go with it (`on delete cascade`):

  ```sql
  delete from ci_results_catchups where repo = '<owner/name>' and requested_at = '<requested_at>';
  ```

- The catch-up's calls to GitHub count under the caller kind `ci_results_catchup` and go through the App's client, which holds every call while a shared rate limit is in force.
  A listing or a read that fails is noted on the delivery reconcile's attempt at reading GitHub, which `/healthz` reports as `delivery_reconcile` ([GitHub reads](/legion/dispatch/running-dispatch/#github-reads)).

- The catch-up of one pass is bounded by its requests and by its time:

  - It sends at most 60 requests (`delivery.CIResultsCatchUpRequestsPerPass`), each try of each request counted: installation lookups, token mints, retries and redirects too.
    The 61st is refused before it is sent, and once the bound is spent the pass starts no page and no read.

  - It waits 500 ms on the reconcile's clock (`delivery.CIResultsCatchUpPace`) before each of those requests but the first.

  - It ends a fifth of the tick interval after it starts (`delivery.CIResultsCatchUpShare`): a minute of a 5-minute pass.

  - So the worst pass sends 60 requests, and the 12 passes of an hour at most 720, under a sixth of an installation's 5,000 an hour.

  - A listing these bounds cut short goes on from its last whole window in the next pass.

  - A read they cut short goes on in the next pass from the answers it got, in this process or after a restart.
    The reader keeps in Postgres (`ci_results_read_answers`, by repository, run id, attempt and answer), as it gets it, each answer of a read that does not change: the spec directory's listing at the run's commit, each spec file by its blob, a push run's caller file, the completed attempt's jobs, each reporting job's artifact and report, each check run and the workflow file the job ran.
    An answer is kept whole up to 8 MiB (`delivery.CIReadAnswerBytes`), and an attempt's answers up to 32 MiB in all (`delivery.CIReadAnswersBytes`); past either its size is kept and its bytes are not, and the next read asks GitHub for it again.
    So the next pass's read of the gap asks GitHub only for what the last one did not get, and a run whose read needs more than 60 requests (more than about 44 spec files with 4 reporting jobs) is read over several passes.
    A read that finishes (it records or refuses the run, finds it read before, finds a later attempt, or meets GitHub's 404) deletes its attempt's answers, and each pass deletes those kept 7 days ago or earlier.
    A read cut short counts as a stuck try where it began the pass's requests and kept no new answer, which no later pass can change.

  - A read of a run is about 4 + F + 3J requests, for F spec files at the run's commit and J reporting jobs: the run, a push run's caller file, the spec directory and one read for each spec file, the attempt's jobs, and for each reporting job its artifacts, its zip and the workflow file it ran.

  - A listing is one page for each 50 runs, and one more page for each window of more than 1,000 runs that it halves: a request's listing of 2,000 runs of each workflow is about 84 pages, two passes' bound.

- Each pass that takes a request logs one INFO line, `dispatch delivery: CI-results catch-up`, with `repo`, `requested_at`, `since`, `enumerated` (whether the request is enumerated after the pass), `gaps`, `open`, `reads` (the reads the pass made), `left` (the open gaps the pass did not read, which the next pass reads), `requests` (the requests it sent) and `ended`.

- The request's rows and its gaps are the evidence of what the catch-up did:

  ```sql
  select repo, requested_at, since, until, reason, listing_path, listed_through, enumerated_at, gaps, open, listing_failures, ended from ci_results_catchups order by requested_at;
  select run_id, attempt, run_started_at, tried_at, failures, closed_at, outcome from ci_results_catchup_gaps where repo = '<owner/name>' and requested_at = '<requested_at>';
  select repo, run_id, attempt, reason, detected_at from ci_results_missing_runs order by detected_at;
  select repo, run_id, attempt, count(*), sum(size), count(body) from ci_results_read_answers group by 1, 2, 3;
  ```
