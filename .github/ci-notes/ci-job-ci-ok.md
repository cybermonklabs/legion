# Notes for the ci-ok job

This note holds the comments that stood on the `ci-ok` job of `.github/workflows/ci.yaml`, each in
its own words, in the order they stood there.

## The runner

arm64, as .github/ci-notes/ci.md#why-changes-pr-title-cancel-started-and-ci-ok-run-on-arm64 says.

## The job's timeout

The verdict step's 10 and the hold step's 175 (the reconcile step's 10 runs only when the hold
does not), with four over for the checkout, the two refusals and the classes' read.

## A skip run's verdict

A skip run (.github/ci-notes/ci-job-changes.md#same_head_run) starts no work job, so its own jobs
say nothing of the head: its verdict step (`.github/scripts/ci-ok.sh`) takes the verdict of the
run `same_head_run` names, read through the jobs API, that run's latest attempt. It passes only
when that run's `ci-ok` job completed `success`, and fails naming that run when it ended otherwise,
has not completed, or the read is refused at every attempt. So the head keeps one verdict, the
first run's: the reconcile step, "Set every other ci-ok on this head to this job's conclusion",
carries `!needs.changes.outputs.same_head_run` and does not run on a skip run, so a failure of the
skip run's own read never turns the first run's ci-ok red. The verdict's read needs the
`actions: read` this job holds.
