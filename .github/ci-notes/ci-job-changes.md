# Notes for the changes job's steps

The derivations of the `changes` job of `.github/workflows/ci-job-ci-filters.yaml` that a `# why:` line of that job names.
`.github/workflows/ci.yaml` calls it as `changes`.
The rest of the router's notes are in `.github/ci-notes/ci.md`.
A value's own arithmetic stays beside the value.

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

- a pull request, an approval's call and a merge group, which run every step: 44 (a merge group
  runs the merge base too, since it measures its change from main's commit under it,
  .github/ci-notes/ci.md#the-commit-a-change-is-measured-against);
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

## How the dispatch inputs reach the scope step

`ci.yaml` passes `job: changes` to select this job of the shared file.
That selector is not the dispatch's `job`, which names the work the dispatch requests.
The caller therefore passes the dispatch's value as `dispatch-job`, and the scope step reads `inputs.dispatch-job` for `JOB`.
The table lists every dispatch input the scope step reads, by its scope variable, and only `JOB` changes its input name:

| Scope variable | Input read in ci.yaml | The caller's with | Input read in the called job |
| --- | --- | --- | --- |
| `JOB` | `${{ inputs.job }}` | `dispatch-job: ${{ inputs.job }}` | `${{ inputs.dispatch-job }}` |
| `PULL_REQUEST` | `${{ inputs.pull-request }}` | `pull-request: ${{ inputs.pull-request }}` | `${{ inputs.pull-request }}` |
| `HEAD_SHA` | `${{ inputs.head-sha }}` | `head-sha: ${{ inputs.head-sha }}` | `${{ inputs.head-sha }}` |
| `ISSUE` | `${{ inputs.issue }}` | `issue: ${{ inputs.issue }}` | `${{ inputs.issue }}` |
| `CHECK` | `${{ inputs.check }}` | `check: ${{ inputs.check }}` | `${{ inputs.check }}` |
| `TWO_BUILDS_PREVIOUS` | `${{ inputs.two-builds-previous }}` | `two-builds-previous: ${{ inputs.two-builds-previous }}` | `${{ inputs.two-builds-previous }}` |
| `FORMAL_MODELS_DEEP` | `${{ inputs.formal-models-deep }}` | `formal-models-deep: ${{ inputs.formal-models-deep == true }}` | `${{ inputs.formal-models-deep }}` |

Each `with:` expression is evaluated in `ci.yaml`'s context, and the called job reads the `workflow_call` inputs it receives.
`formal-models-deep` is a boolean input of both files, and the called file's default is `false`.
The caller passes `inputs.formal-models-deep == true`, so the called file receives a boolean even when no dispatch input exists.
For this boolean input, the comparison preserves `true` and `false` and gives `false` when the input is absent.
On an event other than a schedule or a dispatch, `.github/scripts/ci-scope.sh` exits before it reads any input.
It starts a deep run only on a dispatch whose `formal-models-deep` value is `true`.
No step of `changes` reads `migration-base`, `formal-models-models` or `round-trips`, so none of them is passed to this file.
The `formal-models` caller in `ci.yaml` reads `formal-models-models`.

The `copy_with` helper in `.github/scripts/ci-router-outputs.test.sh` copies the caller and its local workflows.
The `deep-main-base-runs` and `deep-main-filter-runs` controls remove a guard from `ci-job-ci-filters.yaml`, which holds those steps, rather than from the caller.

## The permissions come from the caller

The `changes` caller in `ci.yaml` grants `contents: read`, `actions: read`, `checks: write` and `pull-requests: read`.
The called `changes` job declares no `permissions:` and runs with that caller's grant.
Keeping the grant on the caller also leaves the other caller, `ci-filters`, with its own three scopes: `contents: read`, `actions: read` and `checks: write`.

## The outputs that ci.yaml reads

Each output of the called `changes` job has an output of the same name under `on.workflow_call.outputs`, whose value is exactly `${{ jobs.changes.outputs.<name> }}`.
`ci.yaml` still reads them as `needs.changes.outputs.<name>`.

To add a job's router output, add its expression under `jobs.changes.outputs` in `.github/workflows/ci-job-ci-filters.yaml#changes` and a same-name pass-through under that file's `on.workflow_call.outputs`.
Put both entries beside the same neighboring job's output, preserving the corresponding order in the two mappings.

`.github/scripts/workflow_paths.py#router` follows the `changes` caller's local `uses:` and returns the path of the file it calls, its `changes` job and those outputs.
It refuses a workflow output that maps to anything but the job output of the same name, or a job output with no workflow output.
Rule 19 of `.github/scripts/check-ci-filters.sh` reports those refusals, so a dropped or swapped output cannot pass the check.

The reusable-workflow probe, [run 47589088690](https://github.com/cybermonklabs/legion/actions/runs/47589088690), measured the call beside plain jobs.
Both delivered `set=yes` written before a later failure or timeout, and their results were `failure` and `cancelled`, respectively.
A re-run of the failed jobs kept the successful call's outputs, as it kept the successful plain job's.
The call included each declared but empty or unwritten output with value `""`, where the plain job omitted those keys.
`.github/scripts/ci-ok.jq#selection` therefore reads an empty output as it reads an absent or null one.
Its diagnostic says that the output is `unset`, as for a plain job.
All three give the same selection, gated state and verdict.
The call's skipped second job did not skip its three dependents.

## The names in the Jobs API

The same probe listed `called-ok / one` as successful and `called-ok / two` as skipped: the API names each called job as `<caller> / <called job>`, including the unselected half of a call.
With this file's job ids and no job `name:`, the router's nested name is `changes / changes`, and the unselected halves are `changes / ci-filters` and `ci-filters / changes`.
A caller skipped by `ci.yaml`'s own `if:` has only its caller name, `changes`, rather than a nested job name, as the skipped `tooling-checks` caller in [run 47581036144](https://github.com/cybermonklabs/legion/actions/runs/47581036144) did.
`large-pr-lanes.yaml` calls `ci.yaml` as `approval`, adding that prefix to the router's name: `approval / changes / changes`.

The `mine` function in `.github/scripts/ci-ok-report.sh` accepts a job name equal to the caller's id or starting with that id followed by ` / `.
`.github/scripts/runner-shutdown.sh` uses the same test for this run's check runs.
Both therefore include the nested names without matching the called job's id alone.
The report script takes `changes`' result and outputs from the caller's `toJSON(needs.changes)`, not from its Jobs API name.

`.github/scripts/runner-shutdown.sh#runner_shutdown_kills` reads annotations for each matching check run until a failure that is not a runner shutdown ends the loop.
A lookup for a failed `changes` or `ci-filters` caller can therefore add one annotations GET for its skipped half.
That read is conditional: an ordinary failure can stop the loop before it reaches the skipped half.

## What a change to the shared file selects

`.github/scripts/ci_job_reads.py#CI_SELF` names both `ci.yaml` and the file that holds `changes`' steps.
It takes the latter path from `workflow_paths.router`, not a second literal path.
The gates that use `CI_SELF` therefore read the router's steps beside their callers' conditions, and the three image gates kept by hand name both files too.

A change to `ci-job-ci-filters.yaml` matches every filter that a change to `ci.yaml` alone matches.
That is not every filter: `dispatch_references`, kept by hand in `.github/ci-gates/dispatch-references.py`, names neither file.
Path filters cannot distinguish the two jobs' lines, so an edit of only the `ci-filters` job also matches those filters.
The outputs' slow-suite holds and the callers' event conditions still apply; matching the same filters does not make every job run on every event.

The push paths in `.github/workflows/docs-pages.yaml#paths` name `ci-job-ci-filters.yaml` beside `ci.yaml`, so a push to `main` that changes either selects the docs publish.
`.github/scripts/ci_filter_coverage.py#check_push_workflows` holds those paths equal to the generated docs filter.

## Where changes differs from the other jobs of a shared file

The shape in [Two jobs that call one file](ci.md#two-jobs-that-call-one-file) describes jobs that each end with ci-ok-report and each have a filter of their own.
`changes` does neither.
It computes the outputs other jobs' conditions read; its caller is selected by the event and draft conditions in `ci.yaml`, not an output of its own.
It has no filter of its own.

It also has no ci-ok-report step.
`.github/scripts/ci_filter_coverage.py#check_ci_ok` passes over `changes` by job id before checking for a report step or a `ci-ok-changes` input.
That is separate from its earlier checks of the router's `ref_is_main` output and `ref` step, which still read the called job.
The `ci-filters` half still reports under its own id and gets `toJSON(needs.changes)` from its caller.
