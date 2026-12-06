# Notes for the changes job's steps

The derivations of the `changes` job of `.github/workflows/ci-job-ci-filters.yaml` that a `# why:` line names.
`.github/workflows/ci.yaml` calls it as `changes`; every `needs.changes` read remains there.
The rest of the router's notes are in `.github/ci-notes/ci.md`.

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
decided each slow suite, the base capture and the record of the outputs (`./.github/actions/changes-outputs`). The
steps that can run on each event sum to:

- a merge group, which runs every step, the cancel act, base capture and output record among them: 49;
- an approval's call, which runs every step but the cancel act: 46;
- a pull request, which runs neither the cancel act nor the record: 45;
- the merge queue's replacement run of `changes` (`job=changes`), which runs the cancel act,
  skips the merge base and reads the recorded base through `filter-base` instead: 45;
- the release comparison, which skips the paths filter and the statement, but captures its base: 43;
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

The output-record call has a 1-minute limit and `continue-on-error`, so a slow write or upload
cannot consume the whole job. ci.yaml declares `replaces-run`, `job` and `attempt`; WK1 refuses
a tree missing any of them (.github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states).
The captured merge-group job 144766717418 ran for 53 seconds, with 2 seconds each for Go and
Bun setup, 6 for dependency installation and 30 for filter generation. That one run is not
evidence for shortening setup recovery: the Go installer alone allows about 45 seconds for
its listing fetch and 105 for its archive fetch before unpacking.
A queue dispatch that names `attempt` without `replaces-run` skips the cancel step; the router's
harness holds that guard with a copy that removes its `replaces-run` term.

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

The real INFRA-7845 writer records this provenance from the successful outputs or the published
base capture. The separately labelled synthetic component cases exercise selector policy. The
producer-to-selector cases hand the selector, unchanged, the records that INFRA-7845's producer
rows (`.github/scripts/ci-ok-replace-capture-cases.sh`) write: loss while the base step runs and
before publication (`none`), after the capture (`changes-base`), and recorded run 47647512949's
published base.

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

## How the dispatch inputs reach the scope step

`ci.yaml` passes `job: changes` to select this job of the shared file.
That selector is not the dispatch's `job`, which names the work the dispatch requests.
The caller passes the dispatch's value as `dispatch-job`, and the scope step reads `inputs.dispatch-job` for `JOB`.
The other five scope environment inputs keep their names:

| Scope variable | Input read in ci.yaml | The caller's with | Input read in the called job |
| --- | --- | --- | --- |
| `JOB` | `${{ inputs.job }}` | `dispatch-job: ${{ inputs.job }}` | `${{ inputs.dispatch-job }}` |
| `PULL_REQUEST` | `${{ inputs.pull-request }}` | `pull-request: ${{ inputs.pull-request }}` | `${{ inputs.pull-request }}` |
| `HEAD_SHA` | `${{ inputs.head-sha }}` | `head-sha: ${{ inputs.head-sha }}` | `${{ inputs.head-sha }}` |
| `ISSUE` | `${{ inputs.issue }}` | `issue: ${{ inputs.issue }}` | `${{ inputs.issue }}` |
| `CHECK` | `${{ inputs.check }}` | `check: ${{ inputs.check }}` | `${{ inputs.check }}` |
| `TWO_BUILDS_PREVIOUS` | `${{ inputs.two-builds-previous }}` | `two-builds-previous: ${{ inputs.two-builds-previous }}` | `${{ inputs.two-builds-previous }}` |

Each `with:` is evaluated in `ci.yaml`'s context; the called job reads its received inputs.
`replaces-run` and `attempt` are forwarded so the queue cancel action can read them.
The scope script reads replacement inputs from the original event payload.
No step of `changes` reads `migration-base` or `round-trips`, so neither is passed as a called input.

## The permissions come from the caller

The `changes` caller grants `contents: read`, `actions: read`, `checks: write` and `pull-requests: read`.
The called job declares no `permissions:` and inherits that grant.
The other caller, `ci-filters`, keeps its three scopes: `contents: read`, `actions: read` and `checks: write`.

## The outputs that ci.yaml reads

Each called-job output has a same-name `on.workflow_call.outputs` entry with value `${{ jobs.changes.outputs.<name> }}`.
Add both entries beside the same neighbor and keep their order; `ci.yaml` still reads `needs.changes.outputs.<name>`.
`workflow_paths.router` follows the local `uses:` and refuses a dropped, swapped or differently named output.
Rule 19 reports these refusals.

The reusable-workflow probe, [run 47589088690](https://github.com/cybermonklabs/legion/actions/runs/47589088690), compared a call with plain jobs.
Both delivered `set=yes` written before later failure or timeout, with results `failure` and `cancelled`.
A failed-job rerun kept the successful call's outputs, as it kept the successful plain job's.
The call included declared empty/unwritten outputs as `""`, where the plain job omitted them.
Its skipped second job did not skip the three dependents.

## The names in the Jobs API

The probe listed `called-ok / one` successful and `called-ok / two` skipped.
The API names each called job `<caller> / <called job>`, including the unselected half.
Here the router is `changes / changes`; `changes / ci-filters` and `ci-filters / changes` are the unselected halves.
A caller skipped by `ci.yaml` has only its caller name, as `tooling-checks` did in [run 47581036144](https://github.com/cybermonklabs/legion/actions/runs/47581036144).
`large-pr-lanes.yaml` adds the prefix `approval / `.
The shared router reader keeps historical flat `changes` distinct from the actual leaf, never matching every `changes / ` name.

The report's `mine` and runner-shutdown reader accept a caller id or that id followed by ` / `.
The report receives `toJSON(needs.changes)`, not a result inferred from the API name.
`runner_shutdown_kills` reads each matching check's annotations until an ordinary failure ends the loop.
Thus a failed router caller can add one conditional GET for its skipped half.

## What a change to the host file selects

`.github/scripts/ci_job_reads.py#CI_SELF` gets the host path from `workflow_paths.router`.
Its gates and the three hand-maintained image gates read both files.
A host-file change matches every filter that a `ci.yaml` change matches, not every filter:
the hand-maintained `dispatch_references` filter names neither file.
The two jobs share file-level paths, so a ci-filters-only edit also matches those filters.
The callers' event conditions and slow-suite holds still apply.
`docs-pages.yaml` push paths name both files; `check_push_workflows` holds them equal to the generated docs filter.

## Where changes differs from the other jobs of a shared file

Unlike the ordinary shape in [Two jobs that call one file](ci.md#two-jobs-that-call-one-file), `changes` has no own filter or ci-ok-report step.
The caller's event/draft condition selects it, and it computes outputs for other jobs.
`check_ci_ok` passes over `changes` by id before checking the report or ci-ok-changes input.
The earlier checks of its `ref_is_main` output and `ref` step still read the called job.
The `ci-filters` half keeps its own report and caller-supplied `toJSON(needs.changes)`.

## The changes job's output base

The changes job hands its effective selection base on as output `base` for the record of a merge
group's work (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract).
It is no filter verdict and selects no job. Its exact expression is
`${{ steps.scope.outputs.merge_group_base || steps.base.outputs.sha }}`: a replacement keeps its
frozen selection base even when the later base step is skipped. The request and replacement
markers are also non-filter outputs.
The jobs lint, text-checks, priority-conflicts and pr-title run when the changes job failed too, so none of them can count on an output of changes, and each finds the commit for itself (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).

## Cancel replaced runs

The cancel step of `changes`, right after its checkout, runs the merge queue's cancel act (.github/ci-notes/ci.md#the-merge-queues-cancel-act-mains-queue-builds-each-group-on-top): it cancels the groups of the same pull request the queue has replaced, which test a tree that will not land.
It is a step of `changes` and no job of its own, so a group starts no job for it and the cancel waits for no runner beyond the one `changes` already needs.
It does not shorten the wait before `changes` starts.
A concurrency key cannot replace this act: the event names the pull request inside its queue ref, `gh-readonly-queue/<base>/pr-<n>-<parent sha>`, which GitHub's expressions cannot split.
The full head message can exceed GitHub's 400-character bound for a concurrency key.
The script .github/scripts/merge-group-cancels.sh decides from the ref and run list which runs to cancel.
It makes no GitHub call and prints one `cancel <run id>` line per run to force-cancel, in the order to act on them.
In the started mode only an unfinished older run of the same pull request is cancelled, and nothing is cancelled until the list holds the asking run.

The step follows these rules:

- The step requires a `refs/heads/gh-readonly-queue/` ref.
  On `workflow_dispatch` it also requires both a non-empty `attempt` and a non-empty `replaces-run`.
  Pull requests, reviews, schedules, ordinary branch dispatches and queue dispatches missing either replacement input skip it.
  The script chooses the started act on a merge group or the replacement's own check on a dispatch that names `replaces-run` (#the-cancel-step-on-a-replacement-run).

- The `changes` caller in ci.yaml declares `contents: read`, `actions: write`, `checks: write`
  and `pull-requests: read`, since a job's block replaces the workflow's.
  The changes job in `.github/workflows/ci-job-ci-filters.yaml` inherits that grant.
  `gh run list` and the force-cancel need `actions: write`; a scope granted `write` grants its read.
  The step passes `GH_TOKEN` from `github.token` in its own `env:`, never the job's.
  The checkout keeps no credential (`persist-credentials: false`).
  Each step of `changes` that names the token must be a SHA-pinned action or precede the first install step.
  This hygiene rule permits an unpinned token reference before installation even without a pull-request condition; the cancel step's own condition is checked separately.
  The cancel step also precedes the Go install, Bun setup and dependency install.
  Three pinned actions receive the token by their own defaults: checkout, setup-bun's pinned action and paths-filter.
  Dependency code can still read a token from runner memory, so the order alone does not remove that risk.
  The job holds `actions: write` with that risk, since the force-cancel needs it.
  The grant is accepted for a bounded time (dispatch://INFRA-7845/comment/fc93febf-9894-446b-901b-62fe8a18c2bd): `actions: write` leaves `changes` once the cancel from GitHub's `merge_group` webhook (dispatch://INFRA-7879) passes its production check.

- Its limit is 2 minutes, with `STEP_TIMEOUT_MINUTES: 2` for gh-read.sh: the act is a handful of API calls.
  The job's limit and true per-mode step sums are in #the-changes-jobs-timeout-below-the-sum-of-its-steps-own.
  `continue-on-error: true` keeps a refused list, a refused force-cancel or the step's limit from failing `changes`, so the cancel never fails the verdict.
  It runs the checkout's own scripts before installing dependencies.
  A merge-group run checks out the queued tree, so the script it runs is the queued change's copy, which that change's review has read.
  A successful force-cancel writes `cancelled <run id>` into the newer run's `changes` log.

## The cancel step on a replacement run

On a replacement run, a `workflow_dispatch` of a queue branch that names `attempt` and `replaces-run`, the cancel step runs the replacement's own check, `.github/scripts/cancel-started-act.sh#replacement_act`, in place of the started act.
GitHub can list a run some seconds after it accepted its dispatch, so a replacement dispatched just before the queue deleted its branch can be missing from every list the removal act reads (.github/ci-notes/merge-group-removed.md#what-the-job-does-and-what-it-holds).
At its start, the cancel step of its own `changes` reads its own run by id and the merge-group run its title names, then reads its queue branch once.
A replacement is force-cancelled only after the script verifies the bot actor, its replacement title and the named merge-group run at the same branch and head, then finds that branch gone or moved.
If that branch is gone or names another head, it force-cancels its own run, including its `always()` steps.
If the branch names its head, it runs on.
A refused read or force-cancel warns and exits 0, so that fault does not fail `changes` and the group (WK12c, .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states).

## Keep the base this run measures against

The step right after the `base` step of `changes` uploads that step's sha as the artifact `changes-base`, kept one day, on each merge group and each dispatch whose `base` step found a sha.
It runs on no pull-request run: neither on `pull_request` nor on `pull_request_review`, the event a large pull request's approval calls ci.yaml under.
The `base` step writes the sha to `changes-base.txt` under the runner's temporary directory, beside its output `sha`.
The upload comes before every step that selects on that base: the cache restore keyed on it, the filter generation and the filter step.
Publication commits the base: once the run's artifact list holds `changes-base`, a lost `changes` leaves that base for the record even without `changes-outputs`, whose upload is its last step (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract).
The step has a 1-minute timeout and `continue-on-error: true`: its conclusion or position alone proves no publication, and a later step can use the base even if the upload failed before publishing.
For `changes` that did not succeed, a complete artifact list with no `changes-base` gives the record `base_source` `none`; the failed upload never fails `changes`.

## The changes job's step that uses ./.github/actions/changes-outputs

The last step of `changes`, after the slow-suite statement, calls .github/actions/changes-outputs on every event but `pull_request`.
Its environment is a YAML alias of the job's output map, so GitHub evaluates the same expressions over the same preceding steps.
The action writes every output as a string, including empty strings, to `changes-outputs.json` and uploads it as `changes-outputs` for one day.
A verdict that dispatches a replacement run of a merge group's work reads the artifact into the record of that group, and a replacement run's own copy is what the verdict judges a replaced `changes` by (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract).
The calling step has a 1-minute timeout and `continue-on-error: true`; a missing artifact refuses replacement (WK4), rather than failing the router or pretending it selected nothing.
