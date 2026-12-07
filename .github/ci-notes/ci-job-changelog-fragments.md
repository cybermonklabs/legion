# Notes for the changelog-fragments job

Derivations of `.github/workflows/ci.yaml#changelog-fragments`.
A value's own arithmetic stays beside the value.

[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)
[Source context for “The commit a change is measured against” copied from ci.md](ci.md#the-commit-a-change-is-measured-against)
[Source context for “The jobs outside ci-ok's accounting” copied from ci.md](ci.md#the-jobs-outside-ci-oks-accounting)

## The router: every check a pull request or the merge queue runs

Job: `changelog-fragments`
Jobs started: 1, on a pull request
Runner: arm64
What it does: #the-jobs-outside-ci-oks-accounting

## The commit a change is measured against

`changelog-fragments` checks the fragments a pull request adds against its merge commit's first parent, which `.github/scripts/edited-migrations-base.sh` finds.

## The jobs outside ci-ok's accounting

`changelog-fragments` gives pull request authors warnings and never gates a merge.
It checks out the pull request's merge commit and checks only fragments added relative to its first parent.
It runs on a pull request's run, a draft's included, and needs no other job.
Use `--custom Issue=pr<number>` for the filename's issue part and the `Issue` field.
The checker finds deployment project prefixes in the repository's `legion/<KEY>-<number>` branches.
In other fields and the body, it warns only for keys with one of those prefixes, apart from `LEGION` and the placeholder `ACME`.
The step log lists every finding, including findings past GitHub's annotation limit.
