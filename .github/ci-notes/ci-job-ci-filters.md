# Notes for the ci-filters workflow and job

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations of `.github/workflows/ci-job-ci-filters.yaml`, which holds the `changes` and `ci-filters` jobs that `ci.yaml` calls separately.
The router's own notes are in [ci-job-changes.md](ci-job-changes.md); this note holds the shared file's shape and the `ci-filters` job's environment.

## Why changes and ci-filters share one file

`ci.yaml` already calls `ci-job-ci-filters.yaml` for the job that checks the filters, so it can call the same file for the job that computes them without adding another reusable workflow to its tree.
`.github/scripts/check-workflow-files.sh` limits each tree to 46 unique reusable workflows, including indirect calls.
`large-pr-lanes.yaml` calls `ci.yaml` and counts that file too, so `ci.yaml`'s tree of 45 leaves no slot for another file under that limit.
Both jobs run on `ubuntu-24.04-arm`, and this file holds the filter computation beside its checks rather than putting the router in an unrelated job's file.

Each caller passes its own id as `job`, and each job here has exactly `if: inputs.job == '<its id>'`.
The selected job runs while the other is skipped.
The callers in `ci.yaml` keep the conditions that decide whether they run, and the `ci-filters` caller keeps `needs: changes`.
These conditions are not replaced by the selector in the called file.
`.github/scripts/ci_filter_coverage.py#check_called_jobs` holds the two callers to passing their own ids and the called jobs to those exact selectors, so a job cannot run under another caller whose filter does not cover its reads.
This is the shape in [Two jobs that call one file](ci.md#two-jobs-that-call-one-file), with the router's two exceptions recorded in [its own note](ci-job-changes.md#where-changes-differs-from-the-other-jobs-of-a-shared-file).

## The inputs and the ci-ok-changes default

Every input is a string.
Only `job` is required; the optional strings have no explicit default and default to `''` when omitted.

| Input | Caller and use |
| --- | --- |
| `job` | Both callers pass their own ids, `changes` or `ci-filters`, to select the corresponding job. |
| `ci-ok-changes` | The `ci-filters` caller passes `${{ toJSON(needs.changes) }}` for its final ci-ok-report step. |
| `dispatch-job` | The `changes` caller passes `${{ inputs.job }}` for the scope step's `JOB`, distinct from the shared file's selector. |
| `pull-request` | The `changes` caller passes `${{ inputs.pull-request }}` for the scope step's `PULL_REQUEST`. |
| `head-sha` | The `changes` caller passes `${{ inputs.head-sha }}` for the scope step's `HEAD_SHA`. |
| `issue` | The `changes` caller passes `${{ inputs.issue }}` for the scope step's `ISSUE`. |
| `check` | The `changes` caller passes `${{ inputs.check }}` for the scope step's `CHECK`. |
| `two-builds-previous` | The `changes` caller passes `${{ inputs.two-builds-previous }}` for the scope step's `TWO_BUILDS_PREVIOUS`. |

`ci-ok-changes` is optional because `changes` has no ci-ok-report step and cannot pass its own `needs.changes` while computing that result.
Its call omits the input, leaving the empty-string default, while the `ci-filters` job that reads the input is skipped under that call.
The default does not let the `ci-filters` caller omit it: `.github/scripts/ci_filter_coverage.py#check_ci_ok` still requires that caller to pass exactly `${{ toJSON(needs.changes) }}`.
The final report step uses `job: ci-filters`, `changes: ${{ inputs.ci-ok-changes }}` and `job-status: ${{ job.status }}`.
The report script can post a failing ci-ok for a decided merge-group run before the verdict job has waited for every job.
The report script also checks whether the group is at the front of the queue and whether a failure was a runner shutdown before making that early post; its header gives those conditions.
The `changes` job's [dispatch-input table](ci-job-changes.md#how-the-dispatch-inputs-reach-the-scope-step) records each caller expression beside the called job's read.

## Why GOPROXY belongs to ci-filters

`GOPROXY: https://proxy.golang.org|direct` is in `jobs.ci-filters.env`, not the workflow's `env`.
Before this file held `changes`, its workflow-level value applied to `ci-filters` alone.
Keeping it on that job preserves its environment without setting a new job-level variable on the router, whose job environment declares only `JOB_TIMEOUT_MINUTES`.

A `|` between proxy entries makes a Go command try the next source after any error; a `,` does so only after a 404 or a 410 (Go's module reference, [GOPROXY protocol](https://go.dev/ref/mod#goproxy-protocol)).
The recorded failure in [sjawhar/legion#2512](https://github.com/sjawhar/legion/issues/2512) was a reset from proxy.golang.org during a module download whose hash `go.sum` already held.
With `|direct`, the command can fetch the same bytes from their source and still check them against `go.sum`.
It adds a download path, not an exception to the hash check.

## ci_filters: The directory rather than the workflows the check names one by one

The directory rather than the workflows the check names one by one in
ci_job_reads.py's reads for this gate: its rules read every
workflow of it - ci_workflow_rules.check_one_merge_group_workflow refuses any but
this one that runs on merge_group, check_cache_round_trip holds every workflow's
restore of a family a fill workflow fills (ci-caches.yaml, ci-caches-changes.yaml) to
the fill's key, ci_only_documents reads them all to find the files only this one
calls, and ci_report_rule.check_report_steps holds a job of any of them that runs
the results action to its list of go test lines - and a rule that reads a
workflow has to run on the change that adds or edits one, which a list of the
names already there cannot select.

## What the ci-filters job holds every filter and every workflow file to

Holds the table every filter is computed from to ci.yaml - every gate a filter the changes job
hands on to a real job, every go command a job runs claimed, every pin and citation still found -
and computes every filter the way the changes job does, recomputing each Go job's closure with go
list (.github/scripts/check-ci-filters.sh). When the changes job's computation fell open for a
cause of the engine's own (a go command, a gate file, a //ci: line), every filter selects this job
and it fails for the same cause; a fall-open from the Bun install or the TypeScript listing, which
this job does not run, leaves it green, and the lint job's readers are what turn the run red. go
list runs with GOPROXY=off over an empty module cache, so that check needs Go but downloads no
module. The tag sets of the darwin vet steps come from .github/scripts/go_build_tags.py, whose go
list runs with GOPROXY=off too, over the job's own module cache. A run fails naming each file of
the tree it changes, a checksum a go command writes into a committed go.work.sum among them, but
those its mode writes: each workflow ci_job_reads.py's PUSH_WORKFLOWS names for `write`, and the
filters and the .inputs file beside them for `generate`. The job's next step,
.github/scripts/testcontainers_links.py, lists the commands and self-starting test binaries of the
daemon and envoy modules with their third-party packages, so it downloads the modules they need
into the runner's empty cache: 236 modules, 368 MB of zips and 17 s on a devbox. The job restores
no cache. It also holds every workflow file to 64,000 bytes and to what GitHub's own parser reads
(.github/scripts/check-workflow-files.sh), which .github/workflows/workflow-files.yaml runs a second
time, in a file small enough to start when this one is too large to.

It also holds every step a filter gates that names a declared script to a Run that cites it: rule
4's script half in .github/scripts/check-ci-filters.sh's header says how a step names a script.

