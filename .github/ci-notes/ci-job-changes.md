# Notes for the changes job

This note holds the comments that stood on the `changes` job of `.github/workflows/ci.yaml`, each
in its own words, in the order they stood there.

## The job's timeout

The limits of the steps each event runs sum to 44 on a pull request and an approval's call, 41 on
a merge group, 40 on the release comparison, 35 on a schedule and a dispatch of main, and 34 on a
request or a refusal (.github/scripts/ci_router_outputs.py --step-limits).

## The outputs with a hold term

why, for each output below with a hold term:
.github/ci-notes/ci.md#requesting-a-held-back-slow-suite-on-a-pull-request

## `matched_filters`

The step gates of the test and tooling-checks jobs, all in one: the paths filter's own list of the
filters that matched, out of which each harness step and the guides' layout step read their own;
`all` on a run that selects every job, on a request and when the filters fell open, but never on a
refused request.

## `dispatch_ui`

The dashboard's and the proof editor's fast checks: no hold term, only their own scope flag, so
they come back on every push.

## `text_checks`

The checks whose subject is text, in a job with no database: no hold term, only its own scope
flag, since it is one of the cheapest jobs of the file.

## `airlock_lean`

The Lean model's own job, which is minutes rather than tens of them: no hold term, so it comes
back on every push that selects it, as the two suites above do.

## Main's objects

Main's objects, one commit deep, as a push to main left them: the checkout then fetches only what
this run's commit adds to them.

## The base's filters

The base's filters as the push of that commit to main computed them, which the generation reads
rather than generating the base tree again.

## `same_head_run`

On a `pull_request` run the scope step hands the run to `.github/scripts/ci-pull-request-runs.sh
same-head`, with the `actions: read` this job holds, before any install step. It prints the
concurrency group the run evaluated, `ci-<number>-<head sha>`, and lists the runs of the pull
request at its head. Where another one, not cancelled and created before this run, has a `changes`
job that has not completed, or a work job that did not end skipped (any job but `changes`,
`ci-ok`, `pr-title` and `changelog-fragments`), it writes that run's id to `same_head_run`, with a
notice naming it and why. A draft's run and a skip run start no work job, so neither counts; a run
created after this one waits behind it in the group, so it never counts either. The output is the
scope step's value alone, as rule 19 of `.github/scripts/check-ci-filters.sh` holds it.

With `same_head_run` set, the run is a skip run: the paths-filter step is skipped, so every flag
is empty or false and no job a flag gates starts; `lint` and `priority-conflicts` carry
`!needs.changes.outputs.same_head_run`; `pr-title`, which main's ruleset requires, and the
advisory `changelog-fragments` still run; and `ci-ok` takes the verdict of the run `same_head_run`
names (.github/ci-notes/ci-job-ci-ok.md#a-skip-runs-verdict). A read GitHub refuses at every
attempt writes no `same_head_run`, warns under the title `same-head read refused`, and fails
nothing, so the run does its work as a pull request's run did before.
