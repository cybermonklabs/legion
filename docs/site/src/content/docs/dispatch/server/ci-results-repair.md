---
title: CI-results repair
---

Dispatch records the results of a completed push run of `.github/workflows/ci-results-push.yaml`, and of a completed scheduled run of `.github/workflows/ci-results.yaml` on `main`, of a project's default repository (`delivery.CIResults.Read`);
`GET /api/v1/projects/{key}/results` and `GET /api/v2/projects/{key}/spec-check-run-reads` answer each recorded read.
It hears of such a run from GitHub's `workflow_run` event, which the listener relays whatever pull requests the run names (`contracts.GithubEnvelopes`) and the GitHub intake hands to that reader ([Background loops](/legion/dispatch/server/background-loops/)).
The CI-results repair reads the runs no event brought: a run whose event was lost, and a run whose read the intake found pending or failed.
It reads no check run, check suite or commit status of a pull request's head.
See [CI intake](/legion/dispatch/server/ci-intake/) for records built from events and [CI repair](/legion/dispatch/server/ci-repair/) for recovery of an expired copy.

## When it runs

- Each pass of the delivery reconcile runs one pass of the repair, under the `delivery-reconcile` lease, after the pass refreshes the pull request heads and runs its close step, and before it reads the delivery settings, so it runs where no delivery is configured (`delivery.Reconcile.WithCIResults`).
  The delivery reconcile runs every 5 minutes in a `worker` process that holds the GitHub App's private key, with or without NATS.
  Where NATS is configured, the CI repair runs next in the same pass.

- The repair may spend one fifth of the delivery reconcile's interval from the pass's start (`delivery.CIResultsShare`), a minute: its pass's bound.
  At the end of that share the repair ends where it stands and leaves the runs it did not reach to the next pass.
  A test process replaces the share with the moment `DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE` names, which only [`dispatchd-test`](/legion/dispatch/server/dispatchd-test/) reads.

- A limit on the App's shared GitHub budget (`github_rate_limits`) that is in force when the pass starts ends it before its first request.
  A limit in force before a page of a listing or a read of a run, or one GitHub answers with, ends the pass at that listing or that run, and the runs it did not reach are the next pass's.

- Its calls to GitHub count under the caller kind `ci_results_repair` in the [GitHub rate reading](/legion/dispatch/running-dispatch/#github-rate-reading).
  A listing or a read that fails, the hourly App check's findings (below) and a limit that ended the pass are noted on the delivery reconcile's attempt at reading GitHub, which a `worker` process's `/healthz` reports as `delivery_reconcile` ([GitHub reads](/legion/dispatch/running-dispatch/#github-reads)).

## What it reads

- For each repository a project defaults to, a pass lists the runs of the two workflows in creation-time windows, oldest first (`delivery.ListWorkflowRuns`).

- It reads each completed run whose latest attempt has no recorded read (`spec_check_run_reads`; [migration `20261201131239`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261201131239_spec_check_run_reads.up.sql)), for the first project by key that defaults to the repository; a run whose read is recorded costs no request.

- A read is several requests (the run, a push run's caller file, the spec files at the run's commit, the attempt's jobs, and each reporting job's artifacts, its zip and the workflow file it ran), so a pass reads at most 100 runs (`delivery.CIResultsReadsPerPass`), lists nothing more once it has, and leaves the runs past the cap to the next pass.

- A repository that holds no such workflow file (GitHub's 404 for the listing or for the read of the workflow's state below), whose owner the App is installed on no repository of, or whose workflow GitHub names deleted or disabled, lists nothing, and that is no failure.

- A listing or a read that fails otherwise is named at WARNING, `dispatch: CI-results repair listed no CI-results runs of a workflow` with `repository`, `path` and `error`, or `dispatch: CI-results repair did not read a CI-results run; the next pass reads it again` with `repository`, `run_id`, `attempt`, `project` and `error`, and the pass goes on with the next.

## A CI-results workflow that is not active

- Before a listing, a pass reads the workflow's state (`GET /repos/{owner}/{repo}/actions/workflows/{path}`) where this process has not read it in the last hour, one paced read of up to 3 requests under the shared rate limits.
  GitHub answers a workflow file the repository deleted, or a workflow a person or GitHub disabled, 200 with its `state` (`deleted`, `disabled_fork`, `disabled_inactivity` or `disabled_manually`), and still lists its runs a page at a time though no new run can come of it.
  A workflow whose state read found it not `active`, or was answered 404 or found no installation for it, is listed by no pass of the same process for the hour after that read (`delivery.CIResultsMissingWorkflowWait`).
  One that GitHub names not active is logged at INFO, `dispatch: CI-results repair lists no runs of a CI-results workflow GitHub names not active`, with `repository`, `path` and `state`; an answer that names no state counts as `active`.

- The read fails open: each read waits at most 5 seconds for GitHub (`delivery.CIResultsStateProbeTimeout`), and a pass spends at most 15 seconds on state reads in all (`delivery.CIResultsStateProbeBudget`).
  A read that does not finish in time, or that fails, lists the workflow as it would with no read of its state, under the pass's own bound, logs `dispatch: CI-results repair did not read the state of a CI-results workflow; it lists the workflow and the next pass reads the state again` at WARNING with `repository`, `path` and `error`, and is made again by the next pass; once the 15 seconds are spent, the pass lists the workflows it has not read the state of as before.
  A GitHub rate limit ends the pass as it does at a listing.

## Where a listing starts

- A process's first listing of each workflow of each repository reads its recent window before any repository's older sweep windows: the runs created from an hour and one loop period before the process's first repair pass (`delivery.CIResultsRecentReach`) to the start of the pass that first reaches the listing.
  That listing moves neither the watermark nor the sweep's position; it is made again at each later pass until it finishes, counts against the cap of 100 reads, and costs no read of an attempt already recorded.
  A failed recent listing logs `dispatch: CI-results repair listed no recent CI-results runs of a workflow`.

- A listing of one workflow's runs of one repository starts at its watermark, and after each window it finished it moves the watermark on: to the creation time of the oldest run it saw and did not finish (one not completed, one whose read was pending or failed, one the cap left), so the next pass lists that run again; and where it finished every run it saw, to the start of that window, so the next pass lists the newest window again and a run GitHub lists late in it is not missed.
  A window the pass's bound or a rate limit cut short moves nothing, and the window in which the cap first left a run unread is the last the listing reads.

- A run whose latest attempt GitHub has held `queued` for more than a day (`delivery.CIResultsQueueLimit`) counts as finished where GitHub lists no job of that attempt, or answers 404 for its jobs, as it does for a run deleted since the listing: GitHub can leave such a run queued for good, and it would otherwise hold the watermark and every sweep's position at its creation.
  The day is a margin this code chooses: GitHub documents no time within which it gives a queued run its jobs, and no queue limit for a job on its hosted runners, which the CI-results workflows run on; the one queue limit it documents is 24 hours, for a job waiting for a self-hosted runner.
  The listing asks GitHub for that attempt's jobs once in the process's life when GitHub answers with the jobs or a 404, reads nothing else of the run, and logs it once at WARNING, `dispatch: CI-results repair skips a CI-results run GitHub left queued for more than a day`, with its `reason` (`no_job`, or `run_not_found` for the 404), `repository`, `run_id`, `attempt`, `created_at` and `queued_since`.
  A listing of those jobs that fails otherwise logs `dispatch: CI-results repair did not list the jobs of a CI-results run GitHub holds queued; the next pass lists them again`, and the run holds the listing until a later pass lists its jobs.
  A younger queued run, one GitHub lists a job of, and one in any other status that has not completed hold the listing.

- The watermark is never before 7 days ago (`delivery.CIResultsRetention`), the time each job of `ci-results.yaml` keeps its report artifact after it uploads it, past which a read of a run no attempt re-ran finds no report to record.

- Once a day (`delivery.CIResultsSweepInterval`) a listing sweeps: it starts at 72 days ago (`delivery.CIResultsSweepReach`) whatever its watermark.
  A run can hold a fresh report to record until 72 days after its creation: GitHub lets a run be re-run up to 30 days after its creation (`delivery.CIResultsRerunLimit`), cancels a run that reaches 35 days of run time without saying whether a re-run starts that count again, so an attempt may last 35 days (`delivery.CIResultsRunTimeLimit`), and the re-run's report is kept 7 days from its upload.
  The listing filters runs by their creation time, and a re-run keeps its run's, so a later attempt of a run created before the watermark, or more than 7 days ago, whose `workflow_run` event was lost, is listed by such a sweep alone.

- A sweep keeps a resume position of its own, which it moves on after each window it finished as the watermark moves: to the oldest run it saw and did not finish, or, where it finished every run, to the end of that window; the position is never before 72 days ago, so a sweep that saw a re-run still running past its run's 30 days goes on listing it until it completes.
  A sweep that the pass's bound, a rate limit or the cap cut short, or that left a run pending or unread after a failed read, goes on in the next pass from that position, before the runs from the watermark; the sweep is done only once its position reaches the watermark, and the next sweep is due a day after that.
  A sweep's reads are spaced by `delivery.CIResultsRequestPace`, as the pass's are, and count in the pass's bound and its cap of 100 reads, and a run whose latest attempt has a read recorded costs no read.

- The watermark, the sweep's position and the time of the last sweep are the process's memory alone, so a process's first pass sweeps the 72 days, also where the `delivery-reconcile` lease has just come to that process: a restart costs a listing of 72 days of runs, and no read of a run whose read is recorded.

## A project's default repository the App is missing from

- At most once an hour (`delivery.AppCheckInterval`) a pass compares the repositories projects default to with the repositories the App's installations cover, reading the installation list and each installation's repositories from the client's cache where it is fresh.
  It names those the App is on nowhere in one WARNING, `dispatch: CI-results repair skipped a repository it holds no token for`, with `repositories_without_app` and `count`.

- GitHub mints no token for such a repository, so no CI-results run of it is read; a person mends it by installing the App or changing the default.

- A repository only an issue names is left out: it is any `owner/name` a person or an agent wrote, and one the App is not on refuses that issue no work.

- A check that cannot read the installations says so at WARNING, `dispatch: CI-results repair did not read the App's installations`, and is made again at the next pass.

- The check skips suspended installations and logs `dispatch: CI-results repair skipped a repository whose App installation is suspended` at WARNING, with `account` and `defaults_unchecked`, for each affected account.

- Where it cannot read a live installation's repositories, it logs `dispatch: CI-results repair did not read the repositories of an App installation` at WARNING, with `installation`, `account` and `defaults_unchecked`, and goes on with the other installations.

- A missing App and a suspended installation are noted together, as one failure, on the delivery reconcile's attempt.

## The pass line

- Each pass logs one INFO line, `dispatch: CI-results repair pass`: `rate_limited`, with `rate_limit_scope` and `rate_limit_until` when a limit ended it, `deadline_reached` (the pass's own bound ended it), `duration`, `ci_results_pages_capped`, `ci_results_run_pages`, `ci_results_runs_listed`, `ci_results_runs_read`, `ci_results_runs_recorded`, `ci_results_runs_refused`, `ci_results_runs_pending`, `ci_results_runs_failed`, `ci_results_runs_capped`, `ci_results_runs_abandoned` and `ci_results_runs_not_found`.

- `ci_results_run_pages` counts listing pages, `ci_results_runs_listed` counts completed runs listed, including a run once in its recent listing and again in the sweep, and `ci_results_runs_read` counts attempts not already recorded.
  A listing asks for windows and pages of up to 50 runs (`githubapp.MaxWorkflowRunsPage`), and a pass starts no listing window once it has asked for 20 listing pages (`delivery.CIResultsPagesPerPass`).
  The page cap ends a listing only between windows (a deadline or a GitHub rate limit can still end it inside one): the halvings and pages that lead to its next window all reach it, so a window of many runs created in one second is finished rather than asked for again each pass.
  The longest such way down is 22 halvings of the 72-day sweep and 20 pages of 50 runs, so a pass asks for at most 61 listing pages: 20, and the rest of the way down it was on.
  `ci_results_pages_capped` is true where that cap ended the pass, and the next pass goes on from the end of the last window a recent listing finished, the sweep's position or the watermark.
  A recent window in which the read cap left runs unread is listed again by the next pass, ahead of any sweep.
  The cap counts pages, not requests: a page GitHub answers 502 or 504, or does not answer in time, is asked up to 3 times.
  A pass the cap ended makes the next pass start at the repository the cap stopped at, which then has the whole cap, or at the one after it where it was already the first of its pass, so within as many capped passes as there are default repositories, each one is either listed whole or starts a pass.
  A listing GitHub answered 404, because the repository has no such workflow or the App is not installed on it, and a workflow whose state read found it not active, is not asked again by the same process for an hour (`delivery.CIResultsMissingWorkflowWait`).

- Of the runs read, `ci_results_runs_recorded` counts those whose read recorded the run's results, `ci_results_runs_refused` those whose read refused the run, and `ci_results_runs_pending` those whose attempt GitHub had not completed; a run another reader recorded in between is none of the three.

- `ci_results_runs_failed` counts the runs whose read failed, those whose record of a read the pass could not ask Postgres for, and those queued more than a day whose jobs the pass could not list from GitHub, and `ci_results_runs_capped` the runs no read was recorded of that the pass left unread once it had read 100; each waits for a later pass.

- `ci_results_runs_abandoned` counts the runs the pass moved past unread because GitHub left them queued for more than a day with no job, and `ci_results_runs_not_found` those it moved past because GitHub answered 404 for the jobs of such a run, each time a listing lists one.

- Each read that ends in results or a refusal is also recorded once, with its outcome, in `spec_check_run_reads`; a pending or failed read writes no row, so a later pass that still lists the run reads it again.
