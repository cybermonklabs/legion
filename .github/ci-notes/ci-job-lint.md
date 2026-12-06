# Notes for the lint job

This note holds the comment that stood on the `lint` job of `.github/workflows/ci.yaml`, in its
own words.

## When it runs

Reads the whole tree, so it runs on every non-draft run, also when `changes` failed; on a
dispatch only after `changes` succeeded, and on a request only when it names lint.

It does not run on a skip run, whose `changes` wrote `same_head_run`: another run of the pull
request at its head did or does its work, and this run's `ci-ok` takes that run's verdict
(.github/ci-notes/ci-job-changes.md#same_head_run). `!needs.changes.outputs.same_head_run` is the
term that holds it back, which rule 29 of `.github/scripts/check-ci-filters.sh` accepts on a job
that needs `changes`; ci-ok's classes count no test of that output, so lint still runs on every
change for ci-ok.

## The base on the merge queue's replacement run

The input `merge-group-base` carries the changes job's `merge_group_base`, the base the merge
queue's replacement run reads from its group's record, and is empty on every other run
(.github/ci-notes/ci-job-changes.md#a-replacement-run-and-the-merge-group-terms). The two steps
that compare the change with its base, the daemon API contract check (as
`DAEMON_API_CONTRACT_BASE`) and ShellCheck (as `BASE`, after a pull request's and a merge group's
own), run on a replacement too and read it there, as rule 30 of
`.github/scripts/check-ci-filters.sh` holds them.
