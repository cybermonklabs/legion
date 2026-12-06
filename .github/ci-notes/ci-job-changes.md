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
upload and the paths filter; 2 for the queue's cancel act (`Cancel replaced runs`, with
`STEP_TIMEOUT_MINUTES: 2`); and 1 each for `ref`, `schedule`, `filter-base`, the statement of what
decided each slow suite and the record of the outputs (`./.github/actions/changes-outputs`). The
steps that can run on each event sum to:

- a merge group, which runs every step, the cancel act and the record among them: 48;
- an approval's call, which runs every step but the cancel act: 46;
- a pull request, which runs neither the cancel act nor the record: 45;
- the merge queue's replacement run of `changes` (`job=changes`), which runs the cancel act,
  skips the merge base and reads the recorded base through `filter-base` instead: 45;
- the release comparison, which skips the paths filter and the statement: 42;
- the merge queue's replacement run of another job (`job=<id>`), which skips the merge base, the
  paths filter and the statement and restores the recorded base's filters: 41;
- explicit-none recovery of lost `changes`, which resolves and records the new base within
  `scope`, skips the later base and paths-filter steps, and keeps the statement: 42;
- a scheduled run and a dispatch of `main`, which skip the merge base, the second cache restore
  and the paths filter: 37;
- a request and a refusal, which also skip the statement: 36.

A sum above 40 is no fault: the ceiling stays 40 on every event and mode, the owner's
(dispatch://INFRA-1310/ask/8be4b3c9-459a-4af9-96e8-6bb82a1e7114), and a job stops at it only in a
sustained outage.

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

## The base the filters are measured against

`filter-base` names, once, the base every reader of the filters' base takes:
`steps.scope.outputs.merge_group_base || steps.base.outputs.sha`, the recorded selection base on
an accepted replacement and the merge base the base step found on every other run that has one.
The restore of the base's filters keys on it, the generation reads it as `CI_FILTERS_BASE`, and
the paths filter diffs from it on a merge group and a replacement. `ci-caches-changes.yaml`'s fill
writes its entry under a step of the same id and the same output, so the two keys are equal word
for word, as rule 11 of `.github/scripts/check-ci-filters.sh` holds them. A replacement whose
record holds base B and event base H1 so restores and diffs from B, never from H1 and never from
a base computed again.

## `same_head_run`

On a `pull_request` run the scope step hands the run to `.github/scripts/ci-pull-request-runs.sh
same-head`, with the `actions: read` this job holds, before any install step. It prints the
concurrency group the run evaluated, `ci-<number>-<head sha>`, and lists the runs of the pull
request at its head. Where another one, not cancelled and created before this run, has a `changes`
job that has not completed (the router as `.github/scripts/workflow_paths.py` names it: the flat
`changes` of a run made before the move, or the leaf `changes / changes` of the file that holds its
steps, never the skipped `changes / ci-filters`), or a work job that did not end skipped (any job
but `changes`, `ci-ok`, `pr-title` and `changelog-fragments`), it writes that run's id to
`same_head_run`, with a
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

## A replacement run and the merge-group terms

A `workflow_dispatch` that names `replaces-run` or `attempt` is the merge queue's replacement run,
or one that claims to be: the scope step hands it to `.github/scripts/ci-replacement.sh` before
any other branch, a dispatch of `main` among them, and that script's header says what it accepts.
It accepts only what the queue's verdict dispatches: `github-actions[bot]`, on the group's
`refs/heads/gh-readonly-queue/` branch at the group's commit, naming the replaced `merge_group` run
of `ci.yaml`, whose one `merge-group-work` record it reads, and a job whose work that run lost to a
cancel from outside or a lost runner. A refusal writes `requested_jobs=[]` and `refusal`, as a
refused request does, so no work job starts.

An accepted one writes `merge_group_base`, the effective change base, and
`merge_group_event_base`, the original event's base. Since INFRA-6699, these differ: the group's
selection base is main's commit under the group, while the event base is the head of the group
ahead. Change-checking consumers use the former; entry-specific consumers use the latter.
The head must match the run and the checkout before either marker or any work flag is written.

Decision14 requires explicit provenance. A successful router uses `base_source: changes-outputs`
and a committed string SHA. A lost router uses `changes-base` and its committed string SHA, or
`none` and JSON null. Missing or unknown sources, wrong JSON types and inconsistent states are
refused. A committed base is never replaced by the event base or a new read of main.

Only lost `job=changes` with explicit `none` may choose a new base. The selector reuses
`edited-migrations-base.sh`: it fetches main once, pins that snapshot's SHA, and deepens against
that SHA. Before any marker or work output, it records the choice separately in
`$RUNNER_TEMP/ci-replacement-choice.json`, in the scope outputs `replacement_base` and
`replacement_main`, and in a notice naming both. Failed resolution or recording is a refusal.
The original manifest keeps its null; every change consumer receives the same frozen choice
even if main later advances. The event-base output remains the original event base.

The supplied INFRA-7845 writer has no provenance/capture implementation yet. Its unchanged real
records therefore fail the strict selector. The separately labelled synthetic component cases
exercise selector policy, not the required producer-to-selector capture/recovery proof.

- `job=changes` with a committed base: the two base markers. The later merge-base step is
  skipped; `filter-base` names the recorded base, so the paths filter, generation and base-cache
  restore use that range. The outputs and `matched_filters` equal the group's selection.
- `job=changes` with explicit `none`: every required merge-group job and step gate, including all
  test and tooling gates, with `matched_filters=all`. The paths filter is skipped; this is no
  smaller diff-selected subset. Request-only and pull-request-only work stays excluded, as does
  the runner-ending probe. The same shared base input carries the frozen new choice.
- `job=<id>`: `requested_jobs` is the job and its consumers (`.github/scripts/ci-job-graph.jq`,
  each job whose `needs:`, or entry of `.github/wait-in-place-producers.yaml`, names one of them,
  but `ci-ok`), each flag their `if:` tests and each step gate is written only where the record
  says `'true'`, and `matched_filters` is the recorded one. The paths filter does not run, so
  nothing is selected anew, and `ci-ok` judges the run as a request.

The merge-group terms. Each job and step that the group's run would run must run on its
replacement, with the base that run gives it: rule 30 of `.github/scripts/check-ci-filters.sh`
refuses a judged job or step that runs only on a positive `github.event_name == 'merge_group'`
test without `|| <term> != ''`, and a read of `github.event.merge_group.base_sha` with no fallback
to the recorded base. In `ci.yaml` the term is `needs.changes.outputs.merge_group_base` (in
`changes` itself, `steps.scope.outputs.merge_group_base`); a called workflow reads it from the
input `merge-group-base`, which `lint`, `dispatch-two-builds`, `tool-fallback`, `tool-fallback-arm`
and `dispatch-browser` pass, since rule 23 refuses a read of the `ci-ok-changes` payload. The two
request-only browser subsets, `dispatch-browser-pr` and `dispatch-references`, never run on a merge
group, so no record can owe their work, and they keep the input's empty default. Each wait step
of the three fallback and browser callers uses the input only for `WAIT_MERGE_GROUP_WORK`, the
nonempty eligibility marker; classify reads no base, head SHA or head ref.
`wait-in-place.test.sh replacement-callers` runs each reachable wait with the real classifier.
`envoy-go-build` and
`text-checks` pass it in `migration-base`, after a dispatch's own, for their migration checks. A
step that checks the change reads `merge_group_base`, the base the group's selector measured
against; a step about the group's own entry, `priority-conflicts`, reads `merge_group_event_base`
as `MERGE_GROUP_BASE`, and `merge_group_base` as `MERGE_GROUP_SELECTION_BASE`, main's commit under
the group that `merge-group-entries.sh` starts the group's range from, so the replacement finds
the range without computing the base again.

