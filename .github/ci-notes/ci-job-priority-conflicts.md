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

The job reads nothing of the tree but priority-conflicts.sh, the gh-read.sh it sources, the
merge-group-entries.sh it runs on a merge group for the group's pull requests, with the
edited-migrations-base.sh that one runs for main's commit under the group and its fetch
helper (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), and the
ci-ok-report action, so the .github cone is the whole checkout it needs.

## The merge queue's replacement run

`MERGE_GROUP_BASE` carries the changes job's `merge_group_event_base`, the event base the merge
queue's replacement run reads from its group's record, and is empty on every other run. Where it
is set, `priority-conflicts.sh` judges the run as that merge group: its queue branch is
`GITHUB_REF` and its base that value, so the replacement checks the group's own entry as the
group's run did (.github/ci-notes/ci-job-changes.md#a-replacement-run-and-the-merge-group-terms).
