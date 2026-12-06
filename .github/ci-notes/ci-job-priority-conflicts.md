# Notes for the priority-conflicts job

This note holds the comments that stood on the `priority-conflicts` job of
`.github/workflows/ci.yaml`, each in its own words, in the order they stood there.

## When it runs

Runs on every non-draft run, also when `changes` failed, as lint does.

## The runner

arm64, as .github/ci-notes/ci.md#why-changes-pr-title-cancel-started-and-ci-ok-run-on-arm64 says.

## The checkout

The job reads nothing of the tree but priority-conflicts.sh, the gh-read.sh it sources, the
merge-group-entries.sh it runs on a merge group for the group's pull requests, with the
edited-migrations-base.sh that one runs for main's commit under the group and its fetch
helper (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), and the
ci-ok-report action, so the .github cone is the whole checkout it needs.

## The check step

On a merge group, `.github/scripts/merge-group-entries.sh#base_seconds` bounds the base
script's fetch as the changes job's base step is bounded, so the step's other reads keep the
rest of the job's 10.
