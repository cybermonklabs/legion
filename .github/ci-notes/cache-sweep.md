# Notes for the cache sweep's workflow

The derivations of `.github/workflows/cache-sweep.yaml`, which points into this file. Each `# why:`
line of that workflow names the section below that holds what its trigger, its concurrency, its job
or its step rests on. In the text here, "the sweep" is that workflow's one job, "the program" is
`bazel-sweep` (`tools/bazelci/cmd/bazel-sweep/sweep.go`), and "the upload" is
`.github/workflows/cache-upload.yaml`, whose notes are `.github/ci-notes/cache-upload.md`.

## When the sweep runs

The sweep brings to the bucket each upload of a ci.yaml run that did not succeed, while GitHub keeps
that run's artifacts, so a failure record an outage of the bucket held back reaches it with no act
of a person (dispatch://INFRA-7803, R20). It runs on a schedule every 10 minutes, R20's period, and
by hand with `workflow_dispatch`, from main. GitHub runs a schedule at most every 5 minutes and can
start one late or drop one; the program prints the time it started, so the delay is measured, and a
dropped run moves the recovery to the next. The concurrency group `cache-sweep` keeps one sweep
running and cancels none that runs, so two sweeps never dispatch the same upload. Its
`timeout-minutes` of 30 is the upload's 20 and a runner's wait for it, and R20's bound is the sweep
run's start plus those 30 minutes; the program's own `--limit` of 27 minutes, from its start, holds
its listings and its waits, and leaves the job its checkout and its build. No ruleset requires it,
so no merge waits on it.

## What the sweep holds and reads

The job's token is its `GITHUB_TOKEN` with `actions: write`, which starts the upload with
`workflow_dispatch` and reads the runs and their artifacts, and `contents: read` for the checkout.
It holds no identity of the bucket and reads no secret: each upload it starts signs in as the
upload's one writer, so the bucket's trust condition admits no second workflow. Its checkout is
main's head, sparse to `tools/` and the root's files, and it builds `bazel-sweep` from it: a
program of GitHub's REST API alone, which imports no client of the bucket, so the job builds none
every ten minutes.

## What the sweep brings, and what it leaves

The program lists the upload's runs on main of the last 90 days that ended `failure`, `cancelled`,
`timed_out` or `startup_failure`, and reads each one's ci.yaml run and attempt from its title, the
upload's `run-name`. It leaves a run and attempt an upload of which succeeded after its latest
failure, or is queued or running. It brings one while that attempt keeps an unexpired
`bazel-results-*` artifact, since the upload writes the failure records from the results alone; it
prints the state of the attempt's `bazel-cache-*` artifacts beside it, and that state decides
nothing, so a missing or expired cache payload never keeps a failure record from the bucket. Both
artifacts are kept 30 days, which bounds how long a source can be brought; the sweep abandons no
source while its results last, and a source whose results have expired is printed and left.

GitHub lists at most 1,000 runs for one query that filters by status, event, branch or creation
time, and says nothing of the rest. The program reads every list in windows of creation time, and
halves a window that holds 1,000 runs or more, so no failure and no success falls past the cap. The
lookback stays 90 days, as the plan's "The sweep" gives it: with the windows, a failure older than
the artifacts' 30 days costs one read of its artifacts a sweep and prints that they expired. It
looks for a later success among the upload's `workflow_dispatch` runs alone: the run `workflow_run`
starts is each attempt's first upload, so a success after a failure of the same attempt is always a
dispatched one, by the sweep or by a person. Listing every success of 90 days would take about 300
requests a sweep, at roughly a ci.yaml attempt an upload, against the job token's 1,000 an hour;
the dispatched successes are a few.

For each source it starts a new run of the upload on main with only the run's id and the attempt
as inputs (no re-run of the failed upload run, which GitHub stops at 30 days and 50 attempts), finds
that run by its title, and reads the upload's dispatched runs once a poll until each ends or the
limit comes, so a poll costs one list however many uploads it waits for. It prints each dispatch
and each dispatched run's start and end, and fails, naming each upload that did not succeed within
the limit, so a persistent upload error keeps the sweep red and names the run.
