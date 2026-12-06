# Notes for the changes job's steps

The derivations of the `changes` job of `.github/workflows/ci.yaml` that a `# why:` line of that
job names. The rest of the router's notes are in `.github/ci-notes/ci.md`. A value's own
arithmetic stays beside the value.
The sections after the timeout's hold the comments that stood on the job, each in its own words,
in the order they stood there.

## The changes job's timeout, below the sum of its steps' own

`changes` sets `timeout-minutes: 40` (and `JOB_TIMEOUT_MINUTES: 40` for `gh-read.sh`'s wait, held
equal by `check-workflow-files.sh`), the ceiling it has on `main`. The ceiling bounds the job, not
the sum of its steps' own timeouts, which is higher on some events. The steps' own timeouts: 9 for
`generate` (`ci-filters-generate.sh` stops this tree's run at 300 s and kills it 15 s later, and
bounds the base's fetch at 65 s and its install at 125 s, so it ends within 505 s); 5 for `scope`
(`.github/scripts/ci-scope.sh`, with `STEP_TIMEOUT_MINUTES: 5` for `gh-read.sh`); 3 each for the
two cache restores, the checkout, the Go install, Bun's setup and install, the merge base, the
upload and the paths filter; and 1 each for `ref`, `schedule` and the statement of what decided
each slow suite. The steps that can run on each event sum to:

- a pull request and an approval's call, which run every step: 44;
- a merge group, which skips the merge base: 41;
- the release comparison, which skips the paths filter and the statement: 40;
- a scheduled run and a dispatch of `main`, which skip the merge base, the second cache restore
  and the paths filter: 35;
- a request and a refusal, which also skip the statement: 34.

`.github/scripts/ci_router_outputs.py --step-limits` prints these steps for an event, each with its
limit, and their sum, and `.github/scripts/ci-router-outputs.test.sh` holds which steps each event
runs.

The job's own time is far below its ceiling. On 20 successful `changes` jobs of recent runs, the
job took a median of 47 s and at most 89 s; its slowest step, the filter computation, took at most
63 s, and `scope` took at most 7 s on a request. A step that reaches its own timeout fails the job
at once; the ceiling stops only a job whose steps each stay within their own limits and together
run past 40 minutes, as in a sustained outage.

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
