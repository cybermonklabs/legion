# Notes for the private-names job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `private-names` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## The daily run: every job a merge group can run, at main's tip
private-names (#the-private-names-job-on-a-merge-group) runs on a scheduled run too, over main's
tip, and is named `private-names (schedule)` there, which no ruleset reads: the plain name, a
check main's ruleset requires, stays off every run a merge group did not start, as pr-title's
`(schedule)` name keeps the plain pr-title off a scheduled run. What the job runs on that run is
main's own: a schedule runs main's copy of this file over main's tip, so no pull request changes
it, and the job holds no list (PRIVATE_NAME_PUBLIC_ONLY=yes) and `contents: read` alone.
check-ci-filters.sh holds its name and its `if:` (workflow_paths.py's merge_group_check_name and
MERGE_GROUP_CHECK_JOB_IF).

## The jobs outside ci-ok's accounting
`private-names` runs on a merge group's first attempt, for the check of that name: its result is
the group's `private-names` check run, so it carries no report step, and the verdict waits for
nothing of it (the next section says why the job exists). On the daily run it runs as
`private-names (schedule)`, and a failure of it shows in the run's conclusion.

## The private-names job on a merge group

.github/workflows/private-names.yaml reports `private-names` on each same-repository pull
request's head, from a `pull_request_target` run that checks the head and its text with the
deployment's own list (.github/ci-notes/private-names.md). No `pull_request_target` run comes on
a merge group, so once main's ruleset requires `private-names`, the queue needs that check from
this job: it runs on the group's first attempt, holds no secret, since a pull request's own
workflow files run it, and runs the rules check-private-names.sh spells over the group's tree
(PRIVATE_NAME_PUBLIC_ONLY=yes). Its name is an expression that is `private-names` only where a
group's first attempt runs it. On the daily run the job runs as `private-names (schedule)`
(ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), and on every other run GitHub
skips it and its check run carries the expression's text, never `private-names`: a skipped job's
check run is a pass, and a pull request's head must get `private-names` from the list's run and
nothing else.

