# Notes for the priority-conflicts job

This note holds the comments that stood on the `priority-conflicts` job of
`.github/workflows/ci.yaml`, each in its own words, in the order they stood there.

## When it runs

Runs on every non-draft run, also when `changes` failed; on a dispatch only after `changes`
succeeded, and on a request only when it names priority-conflicts.

It does not run on a skip run, whose `changes` wrote `same_head_run`, through the term
`!needs.changes.outputs.same_head_run`, as lint does not
(.github/ci-notes/ci-job-lint.md#when-it-runs).

## The runner

arm64, as .github/ci-notes/ci.md#why-changes-pr-title-cancel-started-and-ci-ok-run-on-arm64 says.

## The checkout

The job reads nothing of the tree but priority-conflicts.sh, the gh-read.sh it sources and the
ci-ok-report action, so the .github cone is the whole checkout it needs.
