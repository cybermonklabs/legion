# Notes for the CI router

The derivations and the history of the CI router, `.github/workflows/ci.yaml`, and of how its
`changes` job selects jobs and targets with Bazel. Each `# why:` line of ci.yaml names the notes
section (in this file, or in .github/ci-notes/ci-caches.md) that holds the derivation or the
record its step, its job or its key rests on. In ci.yaml a
comment block of at most two lines stays where it is, beside the step or key it is about, until
ci.yaml stands at the byte limit `.github/scripts/check-workflow-files.sh#LIMIT`: then a
derivation of two lines moves here too, as that check's refusal says, and its place keeps a
`# why:` line. A value's own arithmetic stays, and so does a comment inside a `run:` body, which
is shell and stays with its command.
The router's inline `scope` body runs before checkout; [Scope before checkout](#scope-before-checkout) explains why it cannot call a repository script.
In the text moved here, "this file" and "this workflow" refer to `.github/workflows/ci.yaml`,
where every one of these comments first stood.

## Shared router conventions

The router's `with.job` inputs name each caller's own job id.
The reason shared workflows take that input, and the check that holds each caller to it, are in [Two jobs that call one file](#two-jobs-that-call-one-file).
That section applies to test, tooling-checks, plugin-pack, step-models-chain, pi-legion, pi-legion-build, envoy-go-build, envoy-go-checks, envoy-infra-go, envoy-infra-build, envoy-e2e-local and envoy-refill.

`JOB_TIMEOUT_MINUTES` repeats the job's `timeout-minutes`, and `STEP_TIMEOUT_MINUTES` repeats the step's.
`.github/scripts/gh-read.sh` uses those limits for its waits.
`.github/scripts/check-workflow-files.sh` holds each variable equal to the limit it represents.
The short `job limit` and `step limit` comments in the router refer to this convention; each value's arithmetic stays beside its `timeout-minutes`.

## Dispatch scope references

The changes job's step "Read whether this run selects every job" combines the cases these sections explain:

- [What a dispatched run of a branch selects, and when to ask for every job](#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job).
- [A dispatch that names a previous build runs the two-build job alone](#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).
- [A dispatch can run the formal models at deep depth](#a-dispatch-can-run-the-formal-models-at-deep-depth).
- [The daily run: every job a merge group can run, at main's tip](#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).

## How the changes job selects jobs and targets with Bazel

No path filter or generated filter table is consulted for selection.
Modelled tests, checks, builds and harnesses have Bazel targets beside their code.
Complete native fallbacks remain for `test`, `envoy-go`'s five unit legs, `envoy-go-race-docs`.
Their prepared graph declarations do not select or execute those native units.
Each modelled job declares its runner shape as one or
more Bazel *units* in the `env:` of the sub-job that runs it (in the workflow its ci.yaml job
calls, a `.github/workflows/ci-job-*.yaml` file, dispatch-browser.yaml, docs-site.yaml,
worker-image.yaml or ci-image-build.yaml, or in a workflow that one calls; an inline job of
`ci.yaml` may declare one too): `BAZEL_UNIT` is `<ci.yaml job id>/<unit>[<legs>]` (default 1 leg) and `BAZEL_TARGETS`
its whitespace-separated Bazel target patterns (a leading `-` subtracts); a sub-job running more
than one unit on the same runner declares `BAZEL_UNIT_<n>` / `BAZEL_TARGETS_<n>` for `<n>` from 2
to 9. A job's own workflow-step files are declared as `//.github/ci/jobs:<job>_steps`, and a unit
with step files of its own may also name a unit-level `//.github/ci/jobs:<name>_steps` target among
its patterns.

The `changes` job runs `bazel/bazel-select.sh` in order:

- `event-fields`: extracts the event fields the selector reads, says whether the run selects as a
  pull request (#a-dispatch-that-selects-as-a-pull-request), and uploads them as `event-fields`.
- `plan`: chooses the run's mode before any Bazel step starts, measuring the change from `BASE`,
  the commit the base step found (on a merge group, main's commit under the group, so the change
  holds every entry ahead of it: #the-commit-a-change-is-measured-against):
  - `two-builds`: `TWO_BUILDS_ALONE` is set (`workflow_dispatch` naming `two-builds-previous`):
    runs `dispatch-two-builds` alone, whole, with no Bazel step.
  - `every-job`: `EVERY_JOB` is set (`schedule`, a dispatch of `refs/heads/main`, `every-job`, or
    a dispatch of a non-branch ref): runs every job whole, with no Bazel step, so a broken
    `BUILD.bazel` on `main` cannot keep the daily full run from starting every job (`lint` still
    fails on it).
  - `no-workspace`: the base commit has no `MODULE.bazel`: runs every job whole with no Bazel step
    and no `selector_failed`.
  - `bazel-version`: the base's `.bazelversion` and the head's pin different Bazel versions: runs
    every job whole with no Bazel step and no `selector_failed`. bazel-diff would hash the base
    with the Bazel the base pins, which is not the one `.github/actions/setup-bazel` verified:
    setup-bazel puts the head's Bazel alone in bazelisk's cache and holds any other download to
    the head's digest (`BAZELISK_VERIFY_SHA256`), so bazelisk's download of the base's Bazel would
    fail that check, the query with it, and every Bazel upgrade would end in `selector_failed`.
  - `workflow`: a change to `.github/workflows/ci.yaml`, which every job reads (on a merge group,
    in its own entry or in one ahead of it): runs every job whole with no Bazel step.
  - `query`: the one mode that sets Bazel up, and runs `bazel/affected.sh <base> <head>`, which
    uses bazel-diff to hash both the base and the head commits in the first job (storing nothing
    between runs) and prints the reached test targets. A job whose own called workflow (the file
    it calls, or one that file calls) changed also runs whole; a changed workflow that no job runs
    makes no job whole. The step that sets Bazel up and the one that runs
    bazel-diff start in this mode alone: their `if:` reads the plan's `query` output, and the
    scope step's every-job and two-builds outputs too, so a run that selects every job or the
    two-build job alone never starts them, whatever the plan wrote. Each runs under
    `continue-on-error`, so its failure reaches `answer` as the step's outcome, and the job cannot
    answer (below).
- The graph checks are `lint`'s, not this job's: on every run `lint` runs,
  `bazel run //:gazelle -- -mode=diff` checks that every Go package's `BUILD.bazel` matches
  Gazelle, and `bazel/test-inventory.sh` checks that every tracked test file belongs to a Bazel
  test target (or its explicit exclusion list). A failure fails `lint`, which `ci-ok` requires.
  Every job but pr-title, private-names and cancel-started waits on this job, and the two checks
  would be most of its run time (100 to
  104 s of 113 to 119 s, cold); `lint` sets Bazel up with its caches for its other checks already,
  so there they cost only their own run time, and `lint` waits on this job too, so a run ends no
  later.
- `answer`: intersects the reached labels with each unit's patterns (marking a job whole when its
  `//.github/ci/jobs:<job>_steps` target was reached, and marking a single unit whole when one of
  its own `//.github/ci/jobs:<name>_steps` targets was reached, while the job's other units run
  their own reached targets), splits each unit's sorted reached labels across its `[<legs>]` runners in contiguous
  runs of equal count, writes one file per leg into the `bazel-reached` artifact
  (`<job>/<unit>.<leg>.txt`, or `whole` followed by the unit's patterns when run whole), writes each
  job's boolean output (the output ci-ok reads the job as selected by:
  .github/ci-notes/ci.md#ci-oks-classes-are-read-off-each-jobs-if) plus `bazel_units` and
  `selector_failed`, and writes `answer.json` for `.github/scripts/lane-verdicts.py`. On any
  selector failure (a failed plan step, a failed setup or query step in the query mode, an
  unreadable unit, or ci-ok's classes that cannot be read), `answer` fails open on selection
  (every job true, every unit whole) and sets `selector_failed=true`, which `ci-ok` fails.

A sub-job whose unit may be absent while its caller runs tests the unit's presence in
`bazel_units`, in its own `if:` or in its Bazel steps' (a workflow's only unit needs no such test:
its caller's `if:` decides), and most units of more than one leg use `bazel_units[<job>][<unit>]`
as their legs matrix (dispatch-browser.yaml's shard and alone legs use a fixed one).
Each unit's sub-job sets up Bazel through `.github/actions/setup-bazel`, downloads `bazel-reached`,
and runs `.github/actions/bazel-test` (`bazel test --config=ci <flags>` or `build`, expanding
`whole` files through `bazel/bazel-select.sh leg`), uploading `bazel-bep-<job>-<unit>-<leg>` with
the Build Event Protocol file and, for each target, its log (`test.log`), its JUnit report
(`test.xml`) and its undeclared test outputs.
When `changes` did not succeed (no artifact at all when it failed before its upload step), when no
`changes` was handed in and `bazel-reached` did not download, or `bazel-reached` holds no file for the leg
(a fixed legs matrix wider than the legs the answer gave the unit), `.github/actions/bazel-test`
runs the unit whole:
it writes the unit's patterns, as `bazel/bazel-select.sh units` reads them from the workflows, into
a `whole` file and takes the leg's share of them over the unit's `[<legs>]`, as for a unit the
answer runs whole. A leg handed a `changes` that succeeded, whose download of `bazel-reached`
failed, fails with an `::error` instead: the other legs run their own files, so its share of the
unit whole could leave out a target its file named, and the run would read green. Failing keeps the
leg's time bound, which running the whole unit on one leg would not.
Each bazel-test step passes the action `toJSON(needs.changes)` (`changes: ${{ inputs.ci-ok-changes }}`).

`bazel_units` is `{"<job>": {"<unit>": [<leg>, ...]}}`: every unit that runs, with the legs that
have targets. A unit with no reached target is absent, so a sub-job whose `if:` tests its unit's
presence there is skipped and has nothing to fail.
A unit's own flags (`--config=<x>`, `--test_filter`, `--test_timeout`, `--test_env`) are written
in the `.github/actions/bazel-test` step that runs it, beside the services its sub-job starts.
A unit that runs Go tests under a build tag's configuration in packages whose untagged tests
another unit runs (the memory, multiprocess, natslive, serverchange and twobuild steps) runs only
the tests that tag adds, not the untagged ones again: its step derives its `--test_filter` at run
time with `.github/scripts/go-tagged-tests.sh`, which reads the tests' own build constraints off
the source, not which files a change touched.

`ci_ok_classes.native_fallbacks` identifies policy-only native callers whose outputs do not read their own `steps.select.outputs.<output>` value.
Graph checks retain the native callers' prepared step-input declarations, while the coverage tool inventories their actual native commands.
Native status does not apply to modelled siblings in the same reusable workflow.

## Scope before checkout

The `changes` job reads its ref and scope before restoring the cached Git objects and checking out the run's commit.
No repository script is available at the scope step on a fresh runner, so its body stays inline.
Moving checkout ahead would change the step order and do work before the scope step can refuse incompatible inputs.
The body runs with GitHub's unnamed Bash shell, `bash -e {0}`, and no workflow or job default changes it.
The step applies the [branch dispatch rule](#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job), [two-build-only rule](#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone), [deep-model rule](#a-dispatch-can-run-the-formal-models-at-deep-depth) and [daily full-run rule](#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).

## Fast outputs

The dashboard's and the proof editor's fast checks have no lane-label term, only the every-job override and the selector's answer, so they come back on every push that reaches them.
The text-checks job likewise has no label term and no database; it is one of the router's cheapest jobs.

## Selector outputs

`bazel/bazel-select.sh` answers with each selected job's units and legs in `bazel_units`.
It also writes `selector_failed` when the first job could not answer, which makes `ci-ok` fail.

## Query cache

The changes job runs only `bazel query` and `bazel mod` through bazel-diff and `bazel/affected.sh`.
These execute no actions and never read the disk cache, so setup-bazel restores no disk cache for this job.


## Physical shares do not promise fixed membership

The Bazel selector splits each unit's reached targets among its physical shares.
Their display names distinguish those changing shares from the former fixed-membership legs:

| Former display | Current display |
| --- | --- |
| `daemon-go (leg N)` | `daemon-go (share N)` |
| `daemon-go-race (daemon N)` | `daemon-go-race (daemon share N)` |
| `envoy-go-race (listener N)` | `envoy-go-race (listener share N)` |
| `envoy-go-race (packages N)` | `envoy-go-race (packages share N)` |
| `envoy-go-race (store N)` | `envoy-go-race (store share N)` |
| `envoy-go-race-api (leg N)` | `envoy-go-race-api (share N)` |
| `shard (N)` | `shard-share (N)` |
| `alone (PROJECT)` | `alone-share (PROJECT)` |
| `broker-client / broker-client` | `broker-client / broker-client-share` |
| `ci-filters / ci-filters` | `ci-filters / ci-filters-share` |
| `claude-envoy / claude-envoy` | `claude-envoy / claude-envoy-share` |
| `conflicts-script / conflicts-script` | `conflicts-script / conflicts-script-share` |
| `contracts / contracts` | `contracts / contracts-share` |
| `daemon-go / daemon-go-race (rest and merge-order)` | `daemon-go / daemon-go-race (rest and merge-order share)` |
| `dispatch-two-builds / dispatch-two-builds` | `dispatch-two-builds / dispatch-two-builds-share` |
| `dispatch-ui / dispatch-ui` | `dispatch-ui / dispatch-ui-share` |
| `dispatch-ui / dispatch-ui-harness` | `dispatch-ui / dispatch-ui-harness-share` |
| `docs / build` | `docs / build-share` |
| `build / build` | `build / build-share` |
| `envoy-client / envoy-client` | `envoy-client / envoy-client-share` |
| `envoy-go-build / envoy-go-build` | `envoy-go-build / envoy-go-build-share` |
| `envoy-go-checks / envoy-go-checks` | `envoy-go-checks / envoy-go-checks-share` |
| `envoy-go-race / envoy-go-race (forced-order)` | `envoy-go-race / envoy-go-race (forced-order share)` |
| `envoy-infra-go / envoy-infra-build` | `envoy-infra-go / envoy-infra-build-share` |
| `envoy-infra-build / envoy-infra-build` | `envoy-infra-build / envoy-infra-build-share` |
| `envoy-infra-go / envoy-infra-go` | `envoy-infra-go / envoy-infra-go-share` |
| `envoy-infra-build / envoy-infra-go` | `envoy-infra-build / envoy-infra-go-share` |
| `envoy-session-stall / envoy-session-stall` | `envoy-session-stall / envoy-session-stall-share` |
| `envoy-smoke / envoy-smoke` | `envoy-smoke / envoy-smoke-share` |
| `pi-envoy / pi-envoy` | `pi-envoy / pi-envoy-share` |
| `pi-legion / pi-legion` | `pi-legion / pi-legion-share` |
| `pi-legion-build / pi-legion` | `pi-legion-build / pi-legion-share` |
| `pi-legion / pi-legion-build` | `pi-legion / pi-legion-build-share` |
| `pi-legion-build / pi-legion-build` | `pi-legion-build / pi-legion-build-share` |
| `pi-shared / pi-shared` | `pi-shared / pi-shared-share` |
| `text-checks / text-checks` | `text-checks / text-checks-share` |
| `typecheck / typecheck` | `typecheck / typecheck-share` |
| `envoy-go / envoy-go (alone)` | `envoy-go / envoy-go (alone share)` |
| `envoy-go / envoy-go (race-impossible)` | `envoy-go / envoy-go (race-impossible share)` |
| `envoy-go / envoy-go (skip counter)` | `envoy-go / envoy-go (skip counter share)` |
| `envoy-go / envoy-go (natslive)` | `envoy-go / envoy-go (natslive share)` |
| `test / tooling-checks` | `test / tooling-checks-share` |
| `tooling-checks / tooling-checks` | `tooling-checks / tooling-checks-share` |

Job IDs and artifact keys do not change.
The browser readers normalize `shard-share (1)` to `shard-1` and `alone-share (webkit-alone)` to `alone-webkit-alone`.
They match whole caller segments, including an outer approval caller, so sibling callers remain separate.
Standalone jobs whose membership is fixed keep their display names.
`envoy-go / envoy-go (leg N)` (N=1–5), `envoy-go-race-docs / envoy-go-race-docs (leg N)` (N=1–3), `test / test` and `dispatch-browser-pr / ask-card` keep their names as complete native fallbacks at the switch.


## The Claude Envoy job's 12-minute limit

The job has no Bun install step: Bazel's own Bun installs the packages inside the Bazel step (`.github/actions/bazel-test`).
Two runs of the job that restored neither Bazel cache (the repository cache and the disk cache both missed) fetched and built all its targets need.
They took 363 s and 373 s: the Bazel step 318 s and 348 s of that, nearly all of it the `bun_test` target's 301 s and 322 s, and every other step 19 s or less.
The 12-minute limit, 720 s, rests on those two runs alone: it holds the slower of them nearly twice over.

The sections from here on are `.github/workflows/ci.yaml`'s own, the router's, in the order
their comment blocks stood in it.

## The router: every check a pull request or the merge queue runs

The first job, `changes`, runs `bazel/affected.sh <base> <head>` (bazel-diff, hashing both commits in the job with no stored result) and `bazel/bazel-select.sh` to select the jobs and unit targets the change reaches; a job with an output runs when that output is true, and the lines below name the jobs that run in other cases too.
`lint` and `priority-conflicts` run on every change.
`typecheck`, `test`, `tooling-checks`, `daemon-go`, `plugin-pack`, `step-models-chain`, `private-names-port`, `sessions-script` and `text-checks` also run when `changes` fails.
A pull request runs the fast jobs Bazel reaches, and the merge queue runs each reached job against the queue's base.
The jobs only a pull request runs (`dispatch-browser-pr`, `changelog-fragments` and `bazel-disk-superseded`) never run in the merge queue (#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue), and `worker-image` runs there alone (.github/ci-notes/ci-job-worker-image.md#why-the-job-runs-on-merge-groups-only).
`ci-ok` fails when `changes` failed or reported `selector_failed=true`, or when a job `changes` selected did not succeed.
How every download of this workflow retries, and how every step budget and job ceiling of it was
derived, are the Retries note and the Budgets note of .github/ci-budgets.md.
Main's ruleset requires ci-ok and pr-title, and private-names once an administrator adds it after
.github/workflows/private-names.yaml reports it; this file posts private-names on a merge group
alone, and runs that job on the daily run under the name `private-names (schedule)`
(#the-private-names-job-on-a-merge-group). ci-ok is the `ci-ok` job
at the end of this file, which needs every job of it but itself and those CI_OK_EXEMPT names,
and fails when .github/scripts/ci-ok.sh's verdict over their results is failure, so the
verdict rides on that job's own check run — a job's check run is in its run's own check suite,
where a check run posted with POST /repos/.../check-runs joins the Actions App's first suite
at that commit, which is another workflow's as often as not (.github/scripts/post-check-run.sh's
header holds the measurement). Every job but `changes` and those CI_OK_EXEMPT names still
ends with the ci-ok-report step (.github/actions/ci-ok-report), which posts a failing ci-ok
at once when that job's own result decides a merge-group run of the queue's front group, so
the queue drops a doomed group at the first failure rather than at the end of the run; a group
behind the front posts nothing early, since the queue cannot drop it before the groups in front
of it end, and the ci-ok job
holds a failing verdict of such a group until the group is the front
(.github/scripts/ci-ok-hold.sh), so the queue builds nothing on a failed entry; on every other
run the ci-ok job's last step then
sets every ci-ok check run on the head that is not its own to its own conclusion, so one
verdict stands at the end of every attempt. pr-title, another check that ruleset requires, is
the `pr-title` job at the end of this file, in the same shape and for the same reason: it runs
check-pr-text.sh on a pull request that is not a draft and on the merge queue's group, the two
events this workflow runs that carry a pull request's text, and its own check run is the report,
so it posts nothing. pr-title.yaml carries that same check when the pull request is edited, the
event this workflow does not run on, as its own job's check run too; its header says why it runs
on nothing else.
The docs site's build on a push to main, and its GitHub Pages deploy, are docs-pages.yaml's, a
workflow of its own with no `on.push.paths` filter so the site builds on each push to main.

What a workflow file of this repository holds, and where its longer shell bodies and prose go
instead, is the rule .github/ci-notes/README.md writes down. Each `changes` output that hands on a
selection verdict reads `steps.select.outputs.<name>`, written by `bazel/bazel-select.sh`.

A new job joins the router in these places: Bazel targets in the `BUILD.bazel` beside the code
(plus `//.github/ci/jobs:<job>_steps` for its workflow-step files); `BAZEL_UNIT` and
`BAZEL_TARGETS` in the `env:` of each sub-job in its called workflow (`.github/workflows/ci-job-<id>.yaml`),
with `.github/actions/setup-bazel` and `.github/actions/bazel-test` running its reached targets;
an output of `changes` reading `steps.select.outputs.<name>`; the job's `needs: changes` and an
`if:` on that output carrying the term that skips it on a re-run attempt of a merge-group run
(.github/ci-notes/ci.md#what-the-changes-job-selects-and-the-two-terms-every-job-carries
says why every job needs its own); `ci-ok-changes: ${{ toJSON(needs.changes) }}` in its `with:`
under a `permissions:` block of its own (a calling job that declares none hands the called
workflow the default GITHUB_TOKEN permissions rather than this file's block, and the report step's
ci-ok needs `checks: write`); the ci-ok-report step as the job's last step; and the job's id in
the ci-ok job's `needs:`, without which the verdict is reached before that job ends and says
nothing about it. Its `if:` is also what puts it in ci-ok's classes: no list beside the jobs names
it (.github/ci-notes/ci.md#ci-oks-classes-are-read-off-each-jobs-if). Each of those lines of this
file but one is the job's own: the ci-ok job's `needs:` lists every job. Each pull request puts
its output, its block and its `needs:` line beside the job it belongs with, so two that each add a
job beside a different one edit no line in common, and two that add one beside the same job still
conflict there.
An output an event must force is written in `changes`' outputs, as every output's every-job case
is (.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job),
and so is one an event must hold back, as a slow suite's pull-request case is
(.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request).

Root-package inputs shared by step targets and harnesses are declared once in BUILD.bazel, with explicit visibility for the packages that read them.
The shared image-context filegroups keep their complete context globs so recipe hashes include every context file.

The ci-filters job's `.github/scripts/check-workflow-files.sh` (rules 12 to 19 in
`.github/scripts/ci_workflow_rules.py`) refuses a job whose `if:` leaves it in none of ci-ok's
classes, and holds the report step to every job, the ci-ok job's `needs:` to every job of the file
but the exempt ones, and the re-run term to every job but `ci-ok` and `pr-title`: each of those
two is named for a check main's ruleset requires, where a skip is a passing required check, so each
refuses such an attempt in a step of its own instead. `bazel/test-inventory.sh` holds every test
file to a Bazel test target, and `.github/scripts/ci-bazel-jobs.test.sh` every test target to a
unit the workflows declare.
A job split off another keeps its steps in that job's file instead: its caller passes
`job: <its id>` and its steps' job carries `if: inputs.job == '<its id>'`
(.github/ci-notes/ci.md#two-jobs-that-call-one-file).

Caches: no merge queue job saves an Actions cache entry, and a pull request's job saves only
setup-bazel's per-job Bazel disk cache, on a pull request from this repository, into that pull
request's scope (.github/ci-notes/ci-caches.md#the-bazel-caches). Beside that save, the one step
of the jobs this workflow calls that saves one is the formal-models legs' save of the Go fuzz
corpus, at the deep depth on main. dispatch-two-builds
restores the two builds it compares the tree against
(`.github/workflows/ci-job-dispatch-two-builds.yaml#Restore the previous build` and
`.github/workflows/ci-job-dispatch-two-builds.yaml#Restore the first-rollout build`) and builds
one on a miss; ci-caches.yaml's dispatch-builds job builds and saves both on main, since an entry
a pull request or a merge group saves lands in a scope no other run reads (dispatch://INFRA-1545,
R4; the two-build section below says why). Two other actions its jobs call, architecture-check
and spec-check, save nothing here: envoy-go-build passes each the binary it built, and an action
given a binary restores and saves no family (this paragraph's end); a third, setup-bun, saves
only where its caller passes `save: 'true'` on a push to main, which no job of this workflow does
and no run of it is.
setup-go caches nothing here (`cache: false` on every step, the two check actions'
included). The jobs that cache Go restore, in steps of their own, one of the families below with
actions/cache/restore: go-daemon (typecheck, daemon-go, plugin-pack — which compiles internal/daemon's
test binary with no race detector — step-models-chain, which compiles that
package's test binary under the `e2e` tag, and pi-legion; the test job restored
it while it ran the daemon's Go suite and does not now), go-docs (docs, and the build job
of docs-pages.yaml, which saves it), go-envoy (envoy-e2e-local, envoy-session-stall and
envoy-refill, which build the same listener and natsd, listener-server-change and
envoy-go-build, which builds the listener and the paired architecture-check and spec-check commands,
and envoy-go-checks, whose script tests run under the setup they had in envoy-go-build's job;
envoy-go-build's readme-guard job builds the Dispatch server twice), go-envoy-test (envoy-go,
whose Bazel tests start host go builds, the multiprocess
and visual jobs of dispatch-browser.yaml, which build the Dispatch server with cgo on out of
that same set, the two jobs of ci-job-dispatch-two-builds.yaml,
whose ceiling step and twobuild test step build out of it too, the dispatch-memory job of
ci-job-dispatch-memory.yaml (not its dispatch-memory-cistore, which restores no Go family), and
dispatch-multiprocess; .github/ci-notes/ci.md#why-the-envoy-lanes-with-a-database-restore-go-envoy-test),
go-browser-binaries (the binaries job of dispatch-browser.yaml, whose CGO_ENABLED=0 builds of
the Dispatch server and the real broker's commands share most of their cache keys with a cgo
build: net and os/user build other files without cgo, so they and every package above them have
other keys, and on a go-envoy-test entry 427 of the 1,034 packages they build were stale;
.github/ci-notes/ci-caches.md#the-go-browser-binaries-family), go-envoy-smoke
(envoy-smoke, whose smoke test, envoy-infra live tests and plugin build no other family holds
together; .github/ci-notes/ci-caches.md#the-envoy-smoke-family), go-envoy-race (every leg of
envoy-go-race, envoy-go-race-api and envoy-go-race-docs, the envoy race lane, whose race objects
no other family holds; .github/ci-notes/ci-caches.md#the-envoy-race-lanes-family), go-envoy-darwin-vet
(envoy-go-build's darwin vet, whose step's env gives it a build cache directory of its own,
so the standard library and the envoy module's dependencies compiled for darwin ride in
neither the go-envoy nor the
go-envoy-test entry, which the other envoy jobs download), go-envoy-infra (envoy-infra-build
and envoy-infra-go) and go-notices (lint's notices step). Every family but go-docs is filled by
.github/workflows/ci-caches.yaml, which builds those sets on a push to main and saves them;
go-docs stays with docs-pages.yaml, which saves it on that same push. Each family is kept per
runner architecture, keyed on the runner's architecture and on the Go version its job's
setup-go installed: a build cache holds the objects of the architecture that compiled them, so
an entry an x86_64 runner filled would give a job on ubuntu-24.04-arm its modules and none of
its objects, so each family is filled on every runner one of its jobs runs on.
go-notices puts the architecture before the OS in its key and the other families put it after:
its entry holds go-licenses, a program lint's notices step runs, and a run of a workflow file
older than the architecture in the key restores by go-notices-<os>-, which an <os>-<arch> key
starts with (ci-job-lint.yaml's restore step says what that did). go-daemon, go-notices,
go-envoy, go-envoy-test, go-envoy-smoke, go-envoy-race, go-envoy-darwin-vet and go-browser-binaries are filled on every push to main: the fill
restores the newest entry
of the family, runs on it the build the job runs, which compiles only what changed since, deletes
from the build cache every entry that build did not use (.github/scripts/go-cache-working-set.sh;
without it an entry grew with each fill, go-envoy-test from 690 MB to 2,039 MB in a day, and every
job that restores it downloaded the growth), keeps the zips of any module cache it saves
(.github/ci-notes/ci-caches.md#why-the-fills-keep-the-module-zips), and saves the result under the job's key followed by
the commit (`-${{ github.sha }}`). No entry
carries the job's key itself, so GitHub's matching gives each job the newest entry whose key
starts with it, the last fill's, and ci-caches.yaml's refill-superseded job then deletes every
other entry of the family, so each family keeps one entry per runner, as before. A job that is
downloading a deleted entry at that moment gets a cache miss: actions/cache/restore warns and the
job goes on, compiling what the entry would have given it, slower but not failed. The keys of
the first four named only the Go version before, and the fill saved only when that exact key was
missing, so an
entry was filled once per Go version: on 2026-11-22 every job restored go-daemon, go-envoy and
go-envoy-test entries saved on 2026-11-18, and at main's e7381b7d4c9 a job that restored them
compiled again 312 of the daemon module's 335 packages and 573 of the envoy module's 618, against
135 and 321 from an entry five merges old. The key still holds no go.sum hash: a go.sum change
downloads only the changed modules, and Go's build cache is content-addressed, so the next fill
compiles only what changed. go-envoy-infra keeps a key with the hash of its module files, filled
only when that key is missing, and ci-caches.yaml deletes the entry each such fill replaces (its
envoy-infra job says how); its save takes the key its lookup computed, since a hash of the module
files taken after the build drifted from the lookup's and made every push build it again (run
45088325195). What changed under it in eleven days had cost its linux vet 83 to 85%
of what the same vet for darwin took with nothing cached. Since no entry of the eight refilled
families carries a job's key itself, every restore of them takes the newest entry by prefix, on
main too: the key is a prefix of the fill's keys, so the dispatch-browser.yaml jobs that hold
their restore-keys off main still find the last fill's entry. Those restore-keys were held off
main so that the entry a run saved after a Go bump held nothing the older Go built, and no step
of this workflow saves a family any more (the two check actions below fall back only to an entry
of their own Go version, and a ci-caches.yaml fill's restore-keys hold its Go version; its key's
own prefix match can reach go1.27.30 for go1.27.3, whose objects Go keys on that other toolchain
and so never uses). There is no browser cache beside the Go
families any more: dispatch-browser.yaml's shard and alone jobs run in the image this
repository builds, which carries Chromium, WebKit and Firefox at /ms-playwright, so a
~/.cache/ms-playwright restore would carry nothing they do not already have, and
no job of ci-caches.yaml writes that entry. One more family, bun, holds ~/.bun/bin: .github/actions/setup-bun
restores it on every ref, keyed on the runner's architecture, the build variant and the version
.bun-version pins and with no restore-keys (a Bun binary of another version is one setup-bun
rejects after paying for the restore, where a near-miss Go entry is still most of a module
cache), and passes no-cache: true on every ref, so setup-bun takes the restored binary as an
existing installation and downloads the 51,794,595-byte release asset on a miss alone.
The action saves that family only where its caller passes `save:
'true'` and the run is a push to main, and one job passes it: ci-caches.yaml's bun job, which
runs on every push to main, as each Go family has one saving job there. The key names the
runner's architecture, so each architecture needs an entry and a saving job of its own, and the
bun job runs one leg on ubuntu-24.04 and one on ubuntu-24.04-arm; ci-caches.yaml's
bun-superseded job then deletes each leg's entries under any other version
(.github/ci-notes/ci-caches.md#what-bun-superseded-deletes). No job here passes the input,
and no run of this workflow is a push, so no job here writes a bun entry at all. The restore is
made in every job but tool-fallback and
tool-fallback-arm: that action reads the id of the job that called it and holds its restore
back for those two on every ref, so a restored Bun cannot stand in for the install each of their
cases is a reading of. Two more families belong to the standalone composite actions:
`architecture-check-<os>-<arch>-go<version>-<hash>` is .github/actions/architecture-check's, and
`spec-check-<os>-<arch>-go<version>-<hash>` is .github/actions/spec-check's.
Without a `binary` input, each action restores its family and saves it itself, from
$RUNNER_TEMP/architecture-check or $RUNNER_TEMP/spec-check and not from the Go caches above,
keyed on the Go version and the SHA-256 of packages/envoy/go.sum (a miss restores the newest
entry of that Go version).
Each standalone action saves only on a miss of the exact key in a push, schedule or
workflow_dispatch run, into the scope of the ref it ran on.
Other repositories that call these standalone actions fill their entries through those saves.
ci-caches.yaml fills neither standalone family.
envoy-go-build instead restores go-envoy before building both commands together and passes their
binaries to the actions, so those calls restore and save neither standalone family
(.github/ci-notes/ci-job-envoy-go-build.md#one-build-for-the-paired-dispatch-checks).
Rule 14 of check-workflow-files.sh (`.github/scripts/ci_workflow_rules.py#check_cache_round_trip`)
reads each restore of a composite action once for every call, with that call's inputs or the
action's defaults, and holds its key and paths to a fill workflow's save of its family.
Each action's own save writes its family, so for these two families the rule checks only that
a save writes each. This paragraph records when the two actions restore and save them.

Runners: a job of this workflow, or of a workflow it calls, runs on ubuntu-24.04-arm unless it
needs an x86_64 machine, and runs on ubuntu-24.04 then. The two pools queue apart, and both
queue. On 2026-11-16 a job of this repository waited 456 s for an ubuntu-24.04 runner at the
median and 678 s at the 90th percentile, and the jobs every run waits on twice (`changes` at
the start, and `ci-ok` after the last job ends) paid that x86_64 wait both times. On the run
that first moved jobs here (run 44069656523, 2026-11-17), the 24 arm64 jobs waited 217 s at the
median and 542 s at most, the 19 x86_64 ones 890 s and 1428 s: an arm64 job that starts with
twenty others still waits for its turn, but the gating jobs started in 7 to 23 s (`lint` 7 s,
`ci-ok` 14 s, `changes` 17 s, `pr-title` 23 s). What keeps a job on
ubuntu-24.04, each a reason of its own machine and not of the job's code:
  * a tool with no arm64 row in .github/ci-tools.yaml: the Pulumi CLI, its docker plugin and
    uv, which only x86_64 jobs install (envoy-smoke, daemon-go, tool-fallback). A tool that has
    one is installed from its `-aarch64` row there, as changie (test and tooling-checks), crane
    (ci-images), mise and jj (pi-shared) and elan (formal-models) are;
  * the pinned Oh My Pi build, which .omp-pin names and whose release ships linux-x64 alone:
    daemon-go, plugin-pack, step-models-chain, pi-envoy and pi-legion (pi-legion-build installs
    none, and runs on arm64);
  * a browser: dispatch-browser and dispatch-browser-pr (the container of
    their shard and alone legs is an image built for linux/amd64 alone), dispatch-two-builds and
    docs (Playwright's Chromium on the runner's own libraries);
  * an image of this repository built for linux/amd64: worker-image, browser-image, and
    envoy-smoke;
  * envoy-go-build, whose pack step builds the release's listener archives with no
    CGO_ENABLED, as release-envoy-listener.yaml does on ubuntu-24.04: Go's default turns cgo on
    for a native build and off for a cross build, so only an x86_64 runner builds the release's
    own pair (ci-job-envoy-go-checks.yaml's envoy-go-build job says what the arm64 runner built
    instead);
  * envoy-go-checks, whose script tests drive this image's own Compose plugin and its en_US.UTF-8
    locale, which the job generates only where the image lacks it, and have run on no other image;
  * tool-fallback, which is the x86_64 half of the tool proof; tool-fallback-arm is its arm64
    half.
Every Go cache family carries the runner's architecture in its key, as the paragraph above
says, so a job moved from one runner to the other reads a cold entry until
.github/workflows/ci-caches.yaml fills its family on the runner it moved to.

## Why the router runs on these events and no others

No `paths:`: every change starts this workflow, and `changes` selects what runs. No `branches:`
on pull_request: a pull request on any base is tested. No `edited`: a title or body edit starts
no run (pr-title.yaml checks those). `ready_for_review` starts the run a draft skipped. No
`closed`: tests-closed.yaml cancels a closed pull request's run
(.github/ci-notes/ci.md#what-a-newer-push-cancels-and-what-is-never-cancelled).
merge_group runs the router on the merge queue's commit of each queued group: `changes` selects
by what the group's tree changes from main's commit under it, the entries ahead of it included
(#the-commit-a-change-is-measured-against), and
ci-ok reports there, so the required checks pass on the merged tree before anything lands. No
`push`: the queue tests every change on the tree it lands as, so a run on a push to main would
only test that tree again, and .github/workflows/ci-caches.yaml fills the Go caches on that push
instead.
workflow_dispatch is the bypass check's (.github/workflows/main-bypass-check.yaml): it starts a
run at main's tip when a commit reached main without a passing merge-group ci-ok, and `changes`
selects every job there but the four fault-lane jobs.
A dispatch of any other branch, for the few results no run of a pull request or of a merge group gives,
selects what `bazel/affected.sh` reaches from that branch's merge base with main, as a merge group does, unless `every-job` is set
(.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job),
and it reports under names of its own
(.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own).
release-envoy-listener.yaml's release_publish dispatches it at each legion-envoy-v* tag it pushes,
naming the release before that one, and that run selects the two-build job alone
(.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).
A dispatch given `-f download-retry=true`, of any ref, starts the fault-lane jobs selected by
`download-retry-scope` (`all` by default); no other run starts them
(.github/ci-notes/ci.md#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run).
`schedule` starts one run a day at main's tip that selects every job a merge group can run,
with no Bazel selection: the audit of Bazel selection
(.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
workflow_call is .github/workflows/large-pr-lanes.yaml's: it calls this file on an approval's
pull_request_review event, which the called run keeps as its own event, so `changes` selects as
on a merge group (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).
It passes no input. The `migration-base`, `every-job`, `two-builds-previous`, `formal-models-deep`,
`formal-models-models` and `round-trips` inputs belong to a dispatch.

## The daily run: every job a merge group can run, at main's tip

The `schedule` trigger starts this workflow once a day. GitHub starts a scheduled run on the
latest commit of the default branch, main, with main's copy of this file: a schedule starts from
the default branch alone (GitHub's "Events that trigger workflows", `schedule`), so a change to
the trigger, or to what a scheduled run selects, takes effect once it is on main, and no pull
request's run shows it. The trigger is this file's, and no workflow of its own calls this one: the
deployment reads the scheduled runs by workflow file and event.

What it runs, and why. A merge group runs only the jobs and targets Bazel reaches from the queue's
base, so a test with a missing Bazel dependency or `data` entry passes a merge group that changed
that input, and fails later in a group that did not. The scheduled run selects every job a merge
group can run, whole and with no Bazel selection, so any test selection missed still runs at main's
tip within a day: it is the audit of Bazel selection, and a job it fails that the merge groups
before it skipped points at a missing dependency or `data` input in that target's `BUILD.bazel`.
What it does not run: cancel-started, which cancels the runs of the groups the queue replaced,
while a scheduled run replaces none, and worker-image, which runs on a merge group's first attempt
alone (.github/ci-notes/ci-job-worker-image.md#why-the-job-runs-on-merge-groups-only).

Its hour, 16:37 UTC, and the reading it rests on: 2,564 merge-group runs of ci.yaml were created in
one week before this trigger was added (`gh api
repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=merge_group&created=…`, one query
per half day, since the API returns at most 1,000 runs for a query). Per UTC hour of creation:
00 126, 01 76, 02 86, 03 60, 04 100, 05 124, 06 115, 07 140, 08 161, 09 162, 10 124, 11 136,
12 171, 13 111, 14 83, 15 68, 16 61, 17 102, 18 111, 19 78, 20 98, 21 105, 22 94, 23 72. Hour 03
has one run fewer, but lies between dispatch-browser-nightly.yaml's full lane and e2e.yaml's
nightly; hour 16 is clear of every other schedule of the repository. A dispatched every-job run on
main took 45 min (run 46386407029), 56 min (46239011106) and 117 min (44273912999), so a run
started at 16:37 ends well before any other schedule starts. Minute 37 is off the hour: GitHub's
documentation of `schedule` says "High load times include the start of every hour"
(https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#schedule).

Its group. The workflow's group of a scheduled run is `ci-schedule-<run id>`, and its
cancel-in-progress is false, so no run cancels it and it cancels none
(#what-a-newer-push-cancels-and-what-is-never-cancelled). Keyed on github.sha, a scheduled run
would be the group of the bypass check's dispatch of main at the same commit, and GitHub cancels a
pending run of a group when another is queued in it, whatever cancel-in-progress says (GitHub's
"Control the concurrency of workflows and jobs": "When a new job or workflow run is queued, any
existing pending job or workflow run in the same group is canceled"). It is keyed on the run id,
not the commit, because main can stay at one commit for a day and a re-run of an older scheduled
run keeps that run's id, so no two scheduled runs share a group either. No run of another event
can have such a group: a pull request keys on its number, a merge group and a dispatch of main on
a commit, and a dispatch of any other ref on that ref. ci-image-build.yaml's group keys a
scheduled run on its run id the same way (`ci-image-build-<Dockerfile>-schedule-<run id>`), since a called
workflow's `github` context is its caller's. ci-router-outputs.test.sh holds the group of a
scheduled run, two scheduled runs at one commit, and a copy of this file whose group has no
schedule arm, which keys a scheduled run on its commit.
A `formal-models-deep` dispatch is the exception to the dispatch rule above: of main or of another
branch, it uses `ci-formal-models-deep-<run id>`.

Its verdict, on main's tip. The changes job's ref step reads refs/heads/main on a scheduled run,
so ref_is_main is true, the ci-ok job is named `ci-ok`, and its step "Set every other ci-ok on this
head to this job's conclusion" runs, exactly as on the bypass check's dispatch of main
(#why-every-other-ci-ok-on-this-head-is-set-to-this-jobs-conclusion): the verdict stands on main's
tip, which is no pull request's head. pr-title checks nothing on a scheduled run, which carries no
pull request: find-pr-payload.sh, which reads one for a merge group alone, would hand
check-pr-text.sh the schedule's own payload, and that script would fail on it. So the job is named
`pr-title (schedule)`, which no ruleset reads: a pr-title that checks nothing never carries the
plain name (#why-a-dispatched-run-off-main-reports-under-names-of-its-own). Rule 16 of
check-workflow-files.sh (`.github/scripts/ci_workflow_rules.py#dispatch_name`) holds that name,
and ci-router-outputs.test.sh holds the scope step's schedule arm, with a copy of this file
without it, which selects no job on a scheduled run when `steps.select.outputs` are all false.

private-names (#the-private-names-job-on-a-merge-group) runs on a scheduled run too, over main's
tip, and is named `private-names (schedule)` there, which no ruleset reads: the plain name, a
check main's ruleset requires, stays off every run a merge group did not start, as pr-title's
`(schedule)` name keeps the plain pr-title off a scheduled run. What the job runs on that run is
main's own: a schedule runs main's copy of this file over main's tip, so no pull request changes
it, and the job holds no list (PRIVATE_NAME_PUBLIC_ONLY=yes) and `contents: read` alone.
check-workflow-files.sh rule 16 holds its name and its `if:`
(`.github/scripts/workflow_paths.py#merge_group_check_name` and
`.github/scripts/workflow_paths.py#MERGE_GROUP_CHECK_JOB_IF`).

What a scheduled run ran is the list `bazel/coverage-list.py --compare` holds the Bazel targets to:
`bazel/coverage-list.py` lists every test a run ran, every test the head's targets hold, and each
test of the first that none of them holds. On a scheduled run whose jobs uploaded go-test-events,
bun-test-reports or harness-times artifacts, run `--from-run` from the root of a checkout at the
head, with Bazel on PATH (its header says what each shape maps to).
Every job's log is read too: some tests are in no artifact, only in a step's log (a `go test`
without `-json`, a harness a step runs by its path, a Bun file with no test case, a Lake library).
The reader takes a log a line at a time, so no log is held whole in memory.
`--from-graph` also requires the Go toolchain and an installed Bun workspace with Playwright for native fallback inventories.
The native reader follows local workflow calls with typed literal inputs and `workflow_call` defaults, preserving known values through nested calls.
The unit and cache inventories use the same typed workflow-input reader; composite-action inputs remain text.
A condition proved false from those inputs excludes the called job; an unknown expression stays unknown and cannot exclude it.
Jobs with modelled Bazel units remain separate from native steps, and a recursive local call is not followed twice.
Scalar flags use their last assignment, in both `flag value` and `flag=value` form, preserving an empty value.
In particular, repeated `database-skips.sh --skip` options describe only the last skip pattern, as the script runs it.

```bash
# The scheduled run to read, by its id:
gh run list -R cybermonklabs/legion -w ci.yaml -e schedule --json databaseId,createdAt,status,conclusion
run=<its databaseId>
dir=$(mktemp -d)
gh api "repos/cybermonklabs/legion/actions/runs/$run/jobs?filter=latest&per_page=100" --paginate \
  > "$dir/jobs-steps.json"
gh run download "$run" -R cybermonklabs/legion -D "$dir" \
  -p 'go-test-events-*' -p 'bun-test-reports-*' -p 'harness-times-*'
# Every job's log; a skipped job has none.
for job in $(jq -r '.jobs[] | select(.conclusion != "skipped") | .id' "$dir/jobs-steps.json"); do
  gh run view "$run" -R cybermonklabs/legion --job "$job" --log > "$dir/job-$job.log"
done
bazel/coverage-list.py --from-run "$dir" > "$dir/run.list"
bazel/coverage-list.py --from-graph > "$dir/head.list"
bazel/coverage-list.py --compare "$dir/run.list" "$dir/head.list"
```

`--compare` prints each test of the run as `held` (with the unit and target that hold it, or the
job that runs in every merge group), `deleted` (the head has no such file, package or test, with
the reason) or `MISSING` (with the reason), and exits 1 on any `MISSING`: a test no target of a
unit holds is a test the merge groups stopped running. `--from-graph` also lists, as `target` lines
under `no-unit`, each test target no job's unit names, which therefore runs in no job. A scheduled
run uploads `bazel-bep-<job>-<unit>-<leg>`: `gh run download "$run" -R cybermonklabs/legion -D "$dir" -p
'bazel-bep-*'` and `bazel/coverage-list.py --from-bep "$dir"` list the tests its legs ran in the
head list's form, so `--compare` of an earlier run's list against it says which of those tests that
scheduled run ran.

## What a dispatched run of a branch selects, and when to ask for every job

A dispatched run of any branch other than `refs/heads/main` selects the jobs and targets
`bazel/affected.sh` (bazel-diff) reaches between the branch's merge base with main (or the commit
its `migration-base` input names) and the run's commit, as a merge group does, the slow suites
included, since their lane term holds a suite back on a pull request alone. A diff that changes
`.github/workflows/ci.yaml` runs every job whole. The
bypass check's dispatch on main still selects every job: its run answers for a push the queue never
tested, and the push's range, not one diff, is what it must cover.

The `every-job` input (default off) makes a dispatched run select every job whole, as a dispatch
of `refs/heads/main` or a scheduled run does. Do not start `ci.yaml` by hand on a branch to get
held-back suites before approval: add the `lane:<output>` label of the suite needed, and let the
merge queue run every other reached suite on the tree that lands.
A dispatch that names `as-pull-request-labels` selects as a pull request of the branch instead (#a-dispatch-that-selects-as-a-pull-request).

A dispatch of a branch is for a result that no run of the pull request or of the merge group gives:

- A measurement that sets an input only a dispatch takes, such as the `round-trips` choice below, or a full run of a branch to compare against main's.

- A check that a suite still passes on the branch's tree after a change outside that suite's declared reads, which no run of the change selects.
  The missing read in that suite's Bazel targets is a fix to make in the same change; once a target names the path, the change's own runs select the job.

- A run of the formal models at depth `deep`, started with `formal-models-deep=true`, which selects the `formal-models` job alone among the reached jobs (#a-dispatch-can-run-the-formal-models-at-deep-depth).
  A pull request and a merge group run that job at depth `ci` only.

- A run of the two-build job alone beside a previous build the dispatch names, started with `two-builds-previous` (#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).

- A run of the fault lanes that prove the retries, started with `download-retry=true` (#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run).

For the first two cases, `gh workflow run ci.yaml --ref <branch> -f every-job=true` sets `every-job`; the scope step refuses it beside `formal-models-deep` or `two-builds-previous`.
The bypass check's run at main and release_publish's run at a release's tag are dispatches their workflows start.
A person starts one of them by hand in place of a run its workflow could not give: release_publish's step names the command when its dispatch is refused (.github/ci-notes/release-envoy-listener.md#why-release_publish-dispatches-the-two-build-job-at-the-tag-it-pushed), and envoy-go-build's migration-base step says how to dispatch the bypass check's run again when the push's base cannot be fetched.

The `download-retry` input (`gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch>
-f download-retry=true`, default off) enables the fault lanes.
The optional `download-retry-scope` defaults to `all`, which runs all four child jobs;
`images` runs the three image jobs and not the sites job download-retry;
`images-main` runs only download-retry-images, including its setup and four builds.
Scope alone starts none: neither a branch's diff, a dispatch of main or of a tag, nor `every-job`
enables the proof (#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run).
Ordinary dispatch selection still admits the other jobs this section describes.

The `round-trips` choice sets how a selected envoy-go job [measures its Postgres round trips](#the-round-trips-of-each-envoy-go-jobs-postgres) and defaults to `default`.
It does not select jobs; use `every-job` when the branch's diff reaches no envoy-go target.

The changes job's step "Read whether this run selects every job" decides the scope, and writes
`every_job=true` on a `workflow_dispatch` run whose ref step read exactly `refs/heads/main`, whose
`every-job` input is true, or whose ref is no branch, and on every scheduled run
(#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), and on no other event. It never
does so on a dispatch that names `two-builds-previous`, which selects the two-build job alone
(#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone), or on one that sets
`formal-models-deep`, which selects the formal-models job alone
(#a-dispatch-can-run-the-formal-models-at-deep-depth): the scope step writes `two_builds_alone` or
`formal_models_deep` instead.
On every other run it writes each of them empty, which an expression reads as false; it never writes
`false`, a non-empty string an expression reads as true. Every output that selects a job or a step
but the three of the fault lanes opens with `steps.scope.outputs.every_job && 'true' ||`.
The three manual outputs also require `inputs.download-retry`; download_retry_sites additionally
requires the scope `all`. Every Bazel step is skipped when `every_job`, `two_builds_alone` or
`formal_models_deep` is set.
`.github/scripts/ci-router-outputs.test.sh` evaluates ci.yaml's own
steps and outputs (`.github/scripts/ci_router_outputs.py`) and holds them to this: a dispatch of
main selects every job but the fault lanes; a dispatch of a branch selects what a merge group with
the same answer selects; a tag dispatch, `every-job` and a scheduled run select every job but the
fault lanes with no Bazel step; and only a dispatch given `download-retry=true` turns on the fault
lanes.

The changes job's step "Find the commit this run's change is measured against" runs on a branch
dispatch, on a pull request, on an approval's `pull_request_review` and on a merge group
(#the-commit-a-change-is-measured-against), and on no run that selects every job or runs the
formal models at deep depth. It runs
`.github/scripts/edited-migrations-base.sh` with the dispatch's `migration-base` input as
`MIGRATION_BASE`, the one place the script reads it. A dispatch that names `migration-base` is
measured against that commit; one that names none against its merge base with main, which the
script fetches main into `refs/remotes/origin/main` to find; a pull request and an approval's run
against the first parent of the merge commit they checked out; a merge group against main's
commit under it, its merge base with main, which the script finds the same way.
`bazel/bazel-select.sh plan` takes that commit alone as `BASE` and passes it to
`bazel/affected.sh <base> <head>`.
The base step stays off a dispatch of main, where `edited-migrations-base.sh` exits 2 for want of
a `migration-base`, and comes before `plan` so `steps.base.outputs.sha` is already written.
`ci-router-outputs.test.sh` holds the base handed to `plan` on each event (its `--group-base` is a
merge group event's own base_sha, apart from the base step's commit), and the `migration-base`
handed to the base step, and these copies of ci.yaml fail it: one whose plan step reads no
`steps.base.outputs.sha`, one whose plan step reads the merge group event's own `base_sha` first,
one whose plan step reads the pull request event's own `base.sha` first, one whose base step runs
on no pull request, on no approval's run or on no merge group, one whose base step runs on a
dispatch of main, and one whose base step comes after the plan step.

## A dispatch that selects as a pull request

`gh workflow run ci.yaml --ref <branch> -f as-pull-request-labels='["lane:envoy_go"]'` runs that branch as a pull request of it carrying those labels would run.
It is for measuring what a pull request selects on a scratch branch that no pull request has: the run's jobs, their times and their cost are what that pull request's run would have.
The value is a JSON array of label names: `[]` is a pull request with no label, and an empty value, the default, leaves the dispatch selecting as any dispatch of a branch does (#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job).

One step reads the input: the changes job's step "Keep the event fields this job reads, and whether this run selects as a pull request" (`id: event`), which runs `bazel/bazel-select.sh event-fields` and keeps the fields of the event the answer reads as the artifact `event-fields`.
It records `selects_as_pull_request` in the artifact `event-fields`: true on a `pull_request` event and on such a dispatch, whose `pull_request` field then holds the labels with no number and no base, and false on every other event, an approval's `pull_request_review` among them.
It writes the step's outputs `pull_request` (true, or empty) and `labels` (the labels as JSON, `[]` off a pull request), and every gate that asks whether the run selects as a pull request reads those (the quality-report check's post step also reads the event's head repository).
The label terms of the slow suites' outputs and `dispatch_browser_pr` read `steps.event.outputs`, and every job after `changes` reads the job's output `pull_request`, as `needs.changes.outputs.pull_request`, or through `ci-ok-changes` in a called workflow.
Of the gates, the base step's `if:` alone tests `github.event_name == 'pull_request'` without the `pull_request` output.
Six conditions in lint and daemon-go test the event beside that output, so their pull-request work still runs when `changes` fails before writing it.
No gate reads the event's labels directly; the concurrency keys test the event's name too, and key a pull request's runs on its number.
Such a dispatch finds its base as any dispatch does (the commit `migration-base` names, else the merge base with main), and a dispatch of a branch has a concurrency group of its own, keyed on its ref.

So such a dispatch does what that pull request's run does:

- it holds back each slow suite whose `lane:<output>` label the list does not carry (#how-a-slow-suite-is-held-back-on-a-pull-request);

- it starts the jobs only a pull request runs exactly where that pull request would: `dispatch-browser-pr`, whose legs run the reference rows the answer lists, and `changelog-fragments`, which reads the fragments added since the base the changes job found; `worker-image`, which runs on a merge group's first attempt alone, starts on neither (.github/ci-notes/ci-job-worker-image.md#why-the-job-runs-on-merge-groups-only);

- it runs lint's pull-request steps against that base (the daemon API contract check, the ShellCheck of the changed shell files and the quality report), and daemon-go's pull-request fuzz and property counts;

- `ci-ok` judges it as a pull request, since the verdict step's `EVENT` is `pull_request` where `changes` says so, though it reports as `ci-ok (dispatch)` (#why-a-dispatched-run-off-main-reports-under-names-of-its-own).

Three things a pull request's run does need the pull request itself, so such a dispatch does them as any dispatch does.
`pr-title` reads the pull request's title, body, commits, comments and reviews, so it runs as `pr-title (dispatch)` with its checks skipped.
`priority-conflicts` reads the pull request's number, so its script says a dispatch lands nothing, and passes.
The step that posts the `quality-report` check reads the pull request's head repository, so it is skipped, while the report itself runs and is kept in the job summary and the artifact.

The limit: a value the event step accepts only holds slow suites back and adds the jobs only a pull request runs.
It never starts a slow suite its labels do not start, and a dispatch with it never runs a slow suite the same dispatch without it would not, since each label term only narrows the tool's answer, which the input does not move (#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).
The event step refuses the input beside `every-job` or `two-builds-previous`, on a dispatch of main, and on a ref that is no branch, each of which selects every job or the two-build job alone, which no pull request does.
It refuses a value that is no JSON array of label names too.
A refused value fails the run's first job, `changes`, so the fail-open jobs run whole (#the-fail-open-jobs-and-what-they-buy-while-changes-is-broken), `test`, `daemon-go` and `step-models-chain` among them, where the same dispatch without the input runs only what the tool reaches, and `ci-ok` fails the run.
Those jobs are a strict subset of what an `every-job` dispatch runs, so the input opens no new way to start a held-back suite by hand.

`.github/scripts/ci-router-outputs.test.sh` runs the event step over the payload each case's event carries and holds this: `["lane:envoy_go"]` runs envoy-go's lane alone of the slow suites, `[]` holds them all back, and an empty value selects what the same dispatch without the input selects.
Over four answers of the tool and seven label lists, no list makes the dispatch run a slow suite the plain dispatch would not, change any other output, or start a job but the two only a pull request runs, and each selection is that pull request's.
It also holds the refusals, the two jobs' starts, the base step's sole event-only condition, the six conditions that pair the event with the changes job's `pull_request` output, and the absence of direct event-label reads by gates.
`bazel/bazel-select.test.sh` holds the event fields and the refusals, and holds the plan and the answer of such a dispatch equal to a pull request's of the same change.
`.github/scripts/ci-ok.test.sh` holds its verdict equal to the pull request's.
`.github/scripts/ci_router_outputs.py#interpolate` reads step environments, concurrency keys and matrix values.
It joins multiple expressions with literal text.
A single whole expression keeps its native value, so a matrix array remains an array.
Quoted strings can contain `}}` and doubled single quotes without ending the expression.
Literal booleans and numbers keep their types too.

The unit and cache readers share the matrix resolver in `.github/scripts/ci_router_outputs.py`.
It expands the product, removes matching exclusions, then applies includes without replacing original axis values.
Later includes may replace keys added by earlier includes; includes that match no remaining product row become separate rows.
Each include or exclude compares its leaves, including leaves of nested mappings and arrays, with GitHub's loose expression equality.
Strings compare without regard to case; mismatched primitive types convert to numbers, with null, false and the empty string becoming zero, true becoming one, and invalid numeric strings becoming NaN.
An expression compares arrays and objects only by identity, rather than comparing their contents.
The leaf matching follows [`MatrixFilter` in the runner](https://github.com/actions/runner/blob/b5b7986cd65e33d3e15cc8c36ea1a72b0638ef0e/src/Sdk/WorkflowParser/Conversion/MatrixBuilder.cs).

A runtime-only matrix dimension remains unknown, not an empty axis.
An exclusion that depends on it cannot prove that a potential cache user disappears.
Other finite axes and known exclusions still apply, so an unrelated dynamic dimension cannot prevent checking a known cache family's paths.
An unknown runner, cache input or build configuration that the reader needs is refused by name; a malformed relevant matrix is refused too.
A restore whose family is wholly runtime-selected remains unread when no literal family or known matrix value identifies it.
The cache rules use expanded restores and saves for the family census, key comparison and path comparison alike, without evaluating event gates or changed-target selection.


## A dispatch that names a previous build runs the two-build job alone

`gh workflow run ci.yaml --ref <tag or branch> -f two-builds-previous=<commit or tag>` runs the
dispatch-two-builds job alone, with that commit as its previous build in place of the newest
legion-envoy-v* release in main's history. release-envoy-listener.yaml's release_publish
dispatches it at each legion-envoy-v* tag it pushes, naming the release before that one
(.github/ci-notes/release-envoy-listener.md#why-release_publish-dispatches-the-two-build-job-at-the-tag-it-pushed),
so every release commit carries a run that paired it with the release before it. The deployment
repository's move of Dispatch from one release to the next reads that run: a ci.yaml run at the
new release's commit that concluded success, whose job dispatch-two-builds passed and whose log
prints the earlier release's commit as PREVIOUS_COMMIT, the env of the step "Build the previous
build".

Without it no run held that proof for most releases. Of the 20 legion-envoy-v* releases from
v35.39.0 to v35.54.0, read 2026-11-28 23:19Z, the merge group's dispatch-two-builds job was skipped
by its filter at 9 release commits, and at 3 more it passed beside an older release than the one
before (its group's base predated that release's tag): legion-envoy-v35.50.0 beside v35.48.1,
v35.51.0 beside v35.49.0, v35.42.0 beside v35.41.0. A dispatch at a release's commit without the
input cannot pair it either: once the release is tagged it is the newest release in its own
history, so `--previous-release`, the resolve the job runs without the input, names the release itself
(workflow_dispatch run 46190613120 at legion-envoy-v35.53.0's commit 66566668d5 named 66566668d5),
and a tag dispatch selects every job, about 100 of them, any of which can fail the run.

The changes job's scope step writes `two_builds_alone=true` and `every_job` empty on a
`workflow_dispatch` that names the input. Every Bazel step and "Say what decided each slow suite on
this run" are skipped, `bazel/bazel-select.sh plan` chooses `two-builds`, and `answer` marks only
`dispatch-two-builds` whole so every output that selects a job reads false except `dispatch_two_builds` and
`dispatch_two_builds_go`, which read `steps.scope.outputs.two_builds_alone && 'true' ||` right
after the every-job term (and the fault lanes' three, which are `'true'` only where the dispatch
gives `download-retry=true`). `lint`, `priority-conflicts`, `pr-title (dispatch)` and
`ci-ok (dispatch)` run as on any dispatch off main. The step refuses the input on a dispatch of
main, whose `ci-ok` is the bypass check's and sets every other `ci-ok` on main's head, and beside
`every-job`, which asks for the opposite. `ci-router-outputs.test.sh` and `bazel/bazel-select.test.sh`
hold all of this.
ci.yaml hands the input to ci-job-dispatch-two-builds.yaml as `previous`, empty on every other
run. Its step "Resolve the previous build's commit" resolves it with `build-dispatch-build.sh
--commit <it> --resolve`, which refuses a commit outside the history of HEAD or older than
legion-envoy-v30.11.0, and prints the release tags at it. The previous build's cache entry is the
one ci-caches.yaml saved in main's scope when that release was tagged. The `if:` of
dispatch-two-builds-same admits no dispatch, so the run skips it.

## A dispatch can run the formal models at deep depth

Dispatch `ci.yaml` with `formal-models-deep=true` on a branch. Set `formal-models-models`
to space-separated model IDs, or leave it empty for every model; the input is read only with
`formal-models-deep`. The scope step refuses tags and combinations with `every-job` or
`two-builds-previous`, and `bazel/bazel-select.sh event-fields` refuses one with
`as-pull-request-labels`.
The scope step writes `formal_models_deep=true`, and the run selects the formal-models job alone,
whole, as `two-builds-previous` selects the two-build job: the base step, the Bazel setup and
bazel-diff and the slow-suite statement are skipped, `bazel/bazel-select.sh plan` answers in its
`formal-models` mode with no Bazel step, and the answer lists the job's one unit whole and writes
every other output false.
The `formal_models` output reads `formal_models_deep` right after its every-job term, so the job
starts even where the answer would leave it out, and the call passes `depth: deep` and the named
models, so the job's select step gives one leg to each named model alone.
The router's always-run jobs and final checks still run.
On main, this limited run reports `ci-ok (dispatch)` and does not change other `ci-ok` checks.
`bazel/bazel-select.test.sh` holds the plan and the answer of such a dispatch.

ci-results.yaml's scheduled run, at 03:23 UTC on main, runs at deep the models a program check
names ([its job formal-models](#why-the-ci-results-workflows-are-a-pair-and-why-their-jobs-hold-no-private-input));
any other model runs at deep only on such a dispatch.
Each deep router dispatch has its own workflow-level group. At deep depth each leg has a
concurrency group keyed by ref and the matrix entry's `id` (the model, or `<model>/<leg>` for a
leg of a depth's `legs`), with `cancel-in-progress: false`. A newer run can replace a pending run
of the same ref and entry, but never a running one.

## The commit a change is measured against

The changes job hands `bazel/bazel-select.sh plan` (and thus `bazel/affected.sh <base> <head>`)
the commit the run's change lands onto: on a merge group, main's commit under the group, the
merge base of the group's head with main; on a pull request, and on the
approval-time run of a large one, which runs under `pull_request_review` and checks out the same
merge commit (#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head), the first
parent of the merge commit the run checked out, which is main as GitHub merged the branch into it;
on a dispatch of a branch, its merge base with main, or the commit its `migration-base` input
names (#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job). The step "Find the
commit this run's change is measured against" finds all three with
`.github/scripts/edited-migrations-base.sh`, which picks the base of envoy-go-build's migration
check by the same rule.

The `pull_request` event's own `base.sha` is not that commit. It is the commit the branch was cut
from, older than the merge commit's first parent whenever main has moved since. Measured against
it, the diff to the merge
commit includes main's own commits since then, selecting jobs and targets the pull request never
touched.

A merge group's own `merge_group.base_sha` is not that commit either. The queue builds each group
on the head of the group ahead of it, so for every group behind the queue's front that base is the
group ahead's head, and a diff from it holds the group's own entry alone. With the queue's "Only
merge non-failing pull requests" setting off (`HEADGREEN` grouping), the queue merges the entries
ahead of a passing group although their own groups failed, so a check that read the group's own
entry alone would let an entry land on the pass of a group that never checked it. Measured from
main's commit under the group, a group runs the jobs and checks of every entry ahead of it too, so
a group that passes has checked every entry it lands.
A group of several entries thus selects the union of its entries' targets: bazel-diff from main's
commit under the group to the group's head reaches every test target that any entry's change
reaches, a job whose step files any entry changed runs whole, and the plan's workflow rule, which
diffs from the same commit, runs every job whole when any entry changed
.github/workflows/ci.yaml, and otherwise runs whole each job whose own workflow any entry changed.
The cost: a group of several entries runs the union of its entries' jobs and checks, more than its
own entry selects; with the setting on, every group must pass anyway, so that union buys nothing
there. Once the group ahead has merged, main's tip is that group's head, and the base moves up to
it.

Every step that checks a merge group's change reads this one commit, which
edited-migrations-base.sh finds: the changes job's plan, and through it the workflow rule,
bazel/affected.sh's diff and the answer,
envoy-go-build's edited-migrations check, and the pmdoc differential and the migration lint
that take its base, the README guard of its readme-guard job,
text-checks' step "Point origin/main at the commit this run's tree lands onto", the lint job's
daemon API contract check and its ShellCheck step, which both read the commit the job's step
"Find main's commit under this merge group" found once, the tool-fallback job's checkout of the
merge base for its negative control, the ratchet of dispatch-ui's clone gate
(packages/dispatch/web/scripts/clone-gate.ts), which reads the base's clone baseline,
priority-conflicts, which holds every pull request of the range to the approved and queued
priority pull requests (#why-a-change-that-conflicts-with-a-priority-pull-request-fails), and
pr-title, whose find-pr-payload.sh hands check-pr-text.sh every pull request of the range
(#the-pr-title-job-what-it-checks-and-why-it-posts-nothing); those two read the range through
.github/scripts/merge-group-entries.sh, its one reader. Each job finds it for itself: lint,
text-checks, priority-conflicts and pr-title run when the changes job failed too, and the changes
job's `base` output is then empty.
The ci-ok job's hold and ci-ok's report keep the event's `base_sha`: they are the queue's
mechanics, not checks of the change. The hold waits until the queue's branch is at the group's
parent, and the report (.github/actions/ci-ok-report) names the group's parent and the queue's
branch. The changes job's event-fields artifact records that `base_sha` as a field of the event,
and nothing selects by it.
`bazel/bazel-select.test.sh` runs the base step's script, the plan and the answer over a group
built on the head of the group ahead, whose payload names that head as its base_sha: the plan
measures from main's commit, the target the entry ahead reached runs, and the plan names the
workflow file the entry ahead changed, release.yaml, which no job runs, and so runs no job whole.

The lint job's Gazelle check compares the full checked-out tree with Gazelle's output on both
pull requests and merge groups, without reading a changed-package list
(.github/ci-notes/ci-job-lint.md#the-full-tree-gazelle-check).

The no-base fact, `CI_COMPARISON_KIND=none`, says that a run has no base to compare its change with, such as a contributor's run of a checker before a push.
A run with a base sets no `CI_COMPARISON_KIND`, and with the variable unset each checker below finds its base, or the event it reads its base from, as its own header says.
Each of them refuses `CI_COMPARISON_KIND` of any other value, the empty value and `NONE` among them, and names the value it refuses.
Each that takes an explicit base also refuses the fact beside it: the daemon API contract check beside a `DAEMON_API_CONTRACT_BASE` that names a base, and the edited-migrations check, the clone gate and the pmdoc differential beside a `--base`, even an empty one.
Under the fact no checker reads an event, a merge ref or a base, or fetches.
Each still runs what it can judge from the head alone, and says that it compared nothing with a base.
These checkers honour the fact, and each one's header says which of its rules run with no base:

- the daemon API contract check, `.github/scripts/check-daemon-api-contract.sh`;
- the edited-migrations check, `packages/envoy/internal/pgmigrate/cmd/edited-migrations/main.go`;
- the choice of `check` or `check --exact` for the lint job's step "Dispatch reaches Envoy through public packages", `.github/scripts/dispatch-modules-mode.sh`;
- dispatch-ui's clone gate, `packages/dispatch/web/scripts/clone-gate.ts`;
- the pmdoc differential, `packages/envoy/internal/dispatch/pmdoc/gen/differential.sh`;
- the moves registry test, `tools/moves/registry/registry_test.go#TestRegistryMoves`.

## The commit main pointed at before the push the bypass check read

The commit main pointed at before the push the bypass check read. It has two readers, and a
change to the input's name or to what the bypass check passes changes both.

- envoy-go-build and text-checks take it as an input ci.yaml passes their jobs, and
  .github/scripts/edited-migrations-base.sh: envoy-go-build compares every migration it holds,
  and text-checks the move registry (tools/moves/registry), with this run's tree, the range the
  push landed. A dispatch on main without it fails envoy-go-build's check, which cannot tell what
  the run lands. A dispatch on another branch without it compares with the branch's merge base
  with main.
- The clone gate of dispatch-ui (`packages/dispatch/web/scripts/clone-gate.ts#baseCommit`)
  reads `inputs.migration-base` from the event payload at GITHUB_EVENT_PATH, not as an input
  ci.yaml passes its job, and compares the head's clone baseline with that commit's, so a bypass
  push that grew the baseline fails. A dispatch without it, on main or on a branch, compares
  the head's baseline with itself and passes, printing that the head is its own base: a branch
  reaches main only through a pull request and the merge queue, where the gate reads the real
  base.

## What a newer push cancels, and what is never cancelled

A newer push to a pull request cancels its older run, waiting or running. On pull_request the key
is the pull request's number: tests-closed.yaml joins this same group when the pull request
closes, cancelling what still waits or runs, and a merged pull request's closed event carries
github.ref = the base branch, so the number is the only key that names the pull request on every
event. A reopen within about a minute of the close can race tests-closed.yaml's run:
tests-closed.yaml says what happens and what to do. A merge group is a group of its own per
commit (its head) and is never cancelled: the queue waits for its ci-ok. A `formal-models-deep`
dispatch uses its run ID in the workflow-level concurrency key, so that group cancels nothing.
See [the deep dispatch section](#a-dispatch-can-run-the-formal-models-at-deep-depth) for the
legs' own groups. Other dispatches of a ref other than main key on that ref
(`ci-refs/heads/<branch>`) and cancel the ref's older dispatched run, waiting or running:
the newer dispatch tests the ref's newer state, and the
older run's `ci-ok (dispatch)` is required by nothing
(.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own), so a
cancelled one blocks no merge. A re-run of an older dispatched run of the branch (`gh run rerun`)
joins that same group, so it cancels the branch's newer dispatched run, waiting or running, and
tests the older commit in its place: re-run only the newest dispatch of a branch, or dispatch
again. A dispatch that names two-builds-previous
(#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone) adds that input to the key
(`ci-refs/tags/<tag>-<previous>`; on main, which the scope step refuses, `ci-<commit>-<previous>`),
so release_publish's run at a release's tag, which names the release before it, and a run a
person or another workflow starts at that tag beside another release are two groups, and neither
cancels the other: the deployment repository's move of Dispatch can read a run of either kind.
Two dispatches of one ref that name the same previous build share a group, and the newer cancels
the older. Keyed on the ref alone, the second cancelled the first: on 2026-11-29, run 46273103161
at legion-envoy-v35.60.2, naming legion-envoy-v35.51.1's commit, cancelled that tag's
release_publish run 46271851086, which named legion-envoy-v35.60.1's. A dispatch of main
without `formal-models-deep` keys on its commit and is never cancelled: each bypass check's
run answers for its own push. That one comparison is GitHub's
`github.ref != 'refs/heads/main'`, which ignores case, so a dispatch of a branch spelled
refs/heads/Main keys on its commit and is never cancelled either; it errs toward running, and
the selection reads the ref step's exact shell test, not this. GitHub compares concurrency group
names without regard to case too, so two branches whose names differ only in case share one
group, and a dispatch of one cancels the other's.
A scheduled run is a group of its own, keyed on its run id (`ci-schedule-<run id>`), and is never
cancelled; it cancels nothing either, since no run of another event can have that group
(#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).

## Why the router's permissions block holds those two scopes

Read-only but for the two scopes the ci-ok steps use: `actions: read` reads the run's jobs,
which the ci-ok-report step names in the check it posts, and `checks: write` posts ci-ok (the
ci-ok job's reconcile step reads and PATCHes check runs with it too). The token also clones,
downloads pinned tools, and, in `changes`, reads the pull
request's file list, which this public repository serves without `pull-requests: read`. The
jobs whose scopes differ declare them in blocks of their own: pr-title (what check-pr-text.sh
and find-pr-payload.sh read, and neither of the two above, since it posts nothing),
priority-conflicts (its read of the priority pull requests beside the ci-ok-report step's two),
ci-images (the ghcr.io push its copy makes) and worker-image (the image
push and its attestation's scopes). docs-pages.yaml publishes the site to GitHub Pages.

## ci-ok's classes are read off each job's if

ci-ok judges each job by one of four classes, and no list beside the jobs names them: each
job's own `if:` says which (.github/scripts/ci-ok-classes.jq). A job CI_OK_EXEMPT does not
name is selected by the one output of `changes` its `if:` tests for 'true', only where the run
selects as a pull request when its `if:` also holds `needs.changes.outputs.pull_request == 'true'` (#a-dispatch-that-selects-as-a-pull-request); a job whose `if:` tests no
output runs on every change. A job whose `if:` also holds `github.event_name == 'merge_group'` is
selected on a merge group only, which no other run, a dispatch that selects as a pull request among
them, judges as one (.github/ci-notes/ci-job-worker-image.md#why-the-job-runs-on-merge-groups-only).
A test that an output is not 'true' counts as a test of that output:
it skips the job on a run that selects that output, where ci-ok, judging the job by one output,
would fail the skip, so a job carrying one is in no class and belongs in CI_OK_EXEMPT. ci-ok.sh and
ci-ok.jq say how a class decides a job's verdict.
The ci-ok job's "Read ci-ok's classes off each job's condition" step reads them out of this file
(.github/scripts/ci-ok-classes.sh) and hands them to its verdict; ci-ok-report.sh, which runs from
a composite action this file hands its job's own inputs alone, reads them the same way out of
this file at the commit the run checked out. `.github/scripts/ci_router_outputs.py#held_back`
reads them through the same program (.github/scripts/ci_ok_classes.py): a job ci-ok reads as pull
request only holds nothing back, though its output may read the labels, so the outputs of those
jobs are left out of the slow suites it lists. lane-verdicts.py, which prints a line for each of
those suites, reads the classes through it too, to name each one's job
(.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite).
`bazel/bazel-select.sh answer` reads them through it as well: a job's output is the one
`selected_by` maps the job to, true when a unit of that job runs, so the answer and ci-ok's verdict
hold a job to the same output.
No reader works a job's class out a second way: rule 16 of check-workflow-files.sh
(`.github/scripts/ci_workflow_rules.py#check_ci_ok`) refuses each job the program leaves in no
class (one whose `if:` tests two outputs or one for not 'true') and refuses an env that still
binds `CI_OK_SELECTED_BY`, `CI_OK_PULL_REQUEST_ONLY`, `CI_OK_MERGE_GROUP_ONLY` or `CI_OK_ALWAYS_RUN`, and
`ci-ok-report.test.sh` holds the program to each shape of `if:`.
## The jobs that run on every change

The jobs that run on every change: no `changes` output gates one, so ci-ok-classes.jq reads each
as always run, and ci-ok passes only when each of them succeeded — a skipped, cancelled or
absent one fails the verdict, since nothing else says the job ran. `changes` is here because
it selects the modelled jobs, `lint` because every change is linted, and `priority-conflicts`
because any change can conflict with a priority pull request
(.github/ci-notes/ci.md#why-a-change-that-conflicts-with-a-priority-pull-request-fails).
ci-ok.sh reads each job's class rather than knowing its name, and every job of ci.yaml but those CI_OK_EXEMPT names is in exactly one of the four classes.

## The jobs outside ci-ok's accounting

The jobs outside ci-ok's accounting, each for a reason of its own. `cancel-started` exists
only to stop a merge-group run the queue has already thrown away, so it runs only on
`merge_group`, holds `actions: write`, runs no dependency code, reports no result to ci-ok
and is no job any verdict waits for. `ci-ok` is the verdict: it reports nothing to itself,
and the jobs it judges are its `needs:`, which check-workflow-files.sh rule 16 holds to every job
of this file but the exempt jobs. `pr-title` is another check main's ruleset requires, carried by
that job's own check run: its result is nothing the verdict waits for, it carries no report step,
and the queue reads it as a check of its own, so a verdict that needed it would only make one
required check wait for the other. The reference rows are no job of this file: dispatch-browser-pr's
shard legs run them after the pull-request rows, and a merge job of that call reads them whose
failure ci-ok does not read, since the merge queue's full lane gates every row of them already and
a required check is the repository owner's to change
(.github/ci-notes/ci.md#the-reference-rows-run-on-the-pull-request-lanes-legs says the rest).
`changelog-fragments` gives pull request authors warnings and never gates a merge.
It checks out the pull request's merge commit and checks only fragments added relative to its first parent.
It needs `changes`, and runs where `changes` says the run selects as a pull request (#a-dispatch-that-selects-as-a-pull-request), and on a draft, where `changes` is skipped.
Use `--custom Issue=pr<number>` for the filename's issue part and the `Issue` field.
The checker finds deployment project prefixes in the repository's `legion/<KEY>-<number>` branches.
In other fields and the body, it warns only for keys with one of those prefixes, apart from `LEGION` and the placeholder `ACME`.
The step log lists every finding, including findings past GitHub's annotation limit.
`bazel-disk-superseded` needs `ci-ok`, so no verdict can wait for it: it deletes the pull request's Bazel disk entries that this run's saves superseded, holds `actions: write` for it, and runs no dependency code (.github/ci-notes/ci-caches.md#what-bazel-disk-superseded-deletes).
`private-names` runs on a merge group's first attempt, for the check of that name: its result is
the group's `private-names` check run, so it carries no report step, and the verdict waits for
nothing of it (the next section says why the job exists). On the daily run it runs as
`private-names (schedule)`, and a failure of it shows in the run's conclusion.
That check asks none of the ci-ok rules of a job named here, and refuses
one that carries the ci-ok-report step: ci-ok.sh fails a result for a job in none of its
classes. The list is a JSON array written over lines rather than one long one, and it is the one
list of ci-ok's this file keeps: a job outside the accounting is a decision, which no `if:` says.

## The private-names job on a merge group

.github/workflows/private-names.yaml reports `private-names` on each same-repository pull
request's head, from a `pull_request_target` run that checks the head and its text with the
deployment's own list (.github/ci-notes/private-names.md). No `pull_request_target` run comes on
a merge group, so once main's ruleset requires `private-names`, the queue needs that check from
this job: it runs on the group's first attempt, holds no secret, since a pull request's own
workflow files run it, and runs the rules check-private-names.sh spells over the group's tree
(PRIVATE_NAME_PUBLIC_ONLY=yes). Its name is an expression that is `private-names` only where a
group's first attempt runs it. On the daily run the job runs as `private-names (schedule)`
(#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), and on every other run GitHub
skips it and its check run carries the expression's text, never `private-names`: a skipped job's
check run is a pass, and a pull request's head must get `private-names` from the list's run and
nothing else.

## Why changes, pr-title, cancel-started and ci-ok run on arm64

`changes`, `pr-title`, `cancel-started` and `ci-ok` run on arm64. Their JavaScript actions,
shell scripts and tools, the image's own gh, jq, yq, git and coreutils and the Go and Bun setup
in `changes`, do not need an x64 runner. At busy hours the x64 pool queues a job for about 15
minutes where the arm64 pool starts one in seconds (INFRA-4222). The `# why:` link above the
`changes` runner applies to all four jobs. `priority-conflicts` runs there for the same reason:
git, jq and gh are all it runs.

## Why a change that conflicts with a priority pull request fails

A pull request labelled `priority` merges first. No other change may land ahead of it a conflict
with it, which would leave the priority pull request, once approved or queued, to resolve a
conflict it did not make. The priority-conflicts job runs .github/scripts/priority-conflicts.sh on
every pull request that is not a draft and on every merge group, and no output of changes gates it, so
ci-ok fails with it and the check is required without a change to main's ruleset. A person
asked for exactly that: a blocking check that holds every other change to the priority pull
requests all the time. The script's header says what it reads, what counts as a change's
conflict, and why a read it could not make fails the check rather than pass it.

The label is read live on every run, through GraphQL, a page of 100 at a time and two pages at
most, and the check makes no Dispatch call: whoever keeps the label in step with the priorities
moves it on the pull requests, and the next run reads it. Seven open pull requests carried the
label on 2026-11-26; more than 200 fail the check, since the check step's budget pays for two
reads. Only a priority pull request that is approved or in the merge queue is held against other
changes: one still in review may change much before it lands, and holding every other pull
request to a head that may not merge would block work for nothing. A change whose every pull
request is labelled `priority` is not held to the others; a priority pull request in a merge
group with other pull requests is judged with them. In a merge group the change is every squash
commit from main's commit under the group to its head
(#the-commit-a-change-is-measured-against), which .github/scripts/merge-group-entries.sh lists:
the group's own pull request and each entry ahead of it, which the queue lands with the group. So
a group behind an entry that conflicts with a priority pull request fails too, and a priority
pull request that is itself an entry of that range is passed over as one of the change's own,
since it lands with the group. Where the group conflicts with a priority pull request, the script
judges each commit of the range on the commit before it, and the failure names the pull requests
whose own commits add the conflict, each to merge main. A priority entry is never one of them:
priority pull requests are not held to each other, so a conflict that only a priority entry's
commit adds, such as an entry ahead that conflicts with another approved priority pull request,
fails neither that entry's group nor the groups behind it. Where no one commit adds the conflict
alone, the failure names every pull request of the group that is not labelled `priority`.

A priority pull request that has fallen behind main does not fail every other change in the
conflicts it already has with main. The plain merge of a change with such a head carries every one
of those conflicts, and on 2026-11-26 the one approved priority pull request, #4156, conflicted
with main in 304 files, so a check of the plain merge would have failed every pull request of the
repository. Where the plain merge conflicts, the script merges the change's base with the
priority pull request too and counts only the conflicts the change's merge adds to that one: a
new conflict anywhere, inside a file the priority pull request already conflicts on or not, fails
the check, and one the base's merge holds alike does not. The script's header says how it tells
them apart.

Both events, because they answer two questions. On a pull request the check tells the author at
once, at the push, and judges the change as the queue will land it, one squash commit on its
base, so a pull request a priority pull request is stacked on gets the verdict its merge group
will get. The merge group is the gate: a pull request that passed before a priority pull
request was approved is checked again when it is queued, against the priority pull requests
approved or queued then, and the ci-ok-report step posts the failing ci-ok as soon as the job
fails at the front of the queue. A failure names the priority pull request, its title and the
files, and the remedy: wait for it to merge, then merge main and resolve the conflict.

What it costs: one ubuntu-24.04-arm job on every pull request push and every merge group, which
is a standard runner of a public repository and bills nothing. Its timeout is `main`'s 10 minutes
and its check step's 9, cut from the step's own 26 minutes, its three retried reads, the base
script's bound on a merge group and its measured run (the budget section below). It
fetches only when a priority pull request other than the event's own is approved or queued, and
the script's header counts the git merge-tree runs it makes for each.

## Priority checkout

The priority-conflicts job reads only `.github`: `priority-conflicts.sh`, the scripts it runs and its report action.
Its sparse checkout therefore names only that directory.

## Priority fetch

`.github/scripts/merge-group-entries.sh#base_seconds` bounds the priority check's base fetch, as the changes job's base step is bounded.

## What the priority-conflicts job's scopes are for

`pull-requests: read` is the script's one read: the open pull requests labelled priority,
through GitHub's GraphQL API. `contents: read`, `actions: read` and `checks: write` are the
ci-ok-report step's, the step every job ci-ok judges ends with. The script's fetch needs no
token: this repository is public, and the script fetches it anonymously, as the ci-ok job's hold
step reads the queue's refs.

## What the priority-conflicts job checks out

The job reads nothing of the tree but priority-conflicts.sh, the ci-retry.sh and gh-read.sh it
sources, the ci-log-guard.sh those two source, the merge-group-entries.sh it runs on a merge group
for the group's pull requests, with the edited-migrations-base.sh that one runs for main's commit
under the group and its fetch helper (#the-commit-a-change-is-measured-against), and the
ci-ok-report action, so the .github cone is the whole checkout it needs.

## The priority-conflicts job's budget

The check step carries the script's whole arithmetic, since its `run:` is one call of it: its
three ladders, the label read's two pages (7 open pull requests carried the label on 2026-11-26,
and the script fails past 200) at 5 x (30 + 5) + 150 = 325 s each and the fetch's at 5 x (70 + 5) + 150 =
525 s; on a merge group, the base script's one attempt at its fetch of main, which
`.github/scripts/merge-group-entries.sh#base_seconds` bounds at 180 s and its kill 5 s after;
and its measured run, 149 s. The script took that from a development pod on 2026-11-26 with all
seven taken as approved, 6 s of it the fetch and the rest the merges; its 18 runs in CI took 8 s
at most (job 139937626624), each finding no priority pull request approved or queued.
2 x 325 + 525 + 185 + 149 = 1509 s -> 26 min.

`priority-conflicts` keeps `main`'s 10-minute limit (R7 of `dispatch://INFRA-4858/spec`;
`.github/ci-budgets.md#the-budgets-note`), above its 8 s longest measured run. Both retried steps
(the check step, 1509 s -> 26 min arithmetic, and the ci-ok report, 2635 s -> 45 min arithmetic)
are cut to 9 minutes, the most that fits inside 10 minutes less the job's other measured work.
On a merge group, `.github/scripts/merge-group-entries.sh#base_seconds` bounds the base script's
fetch as the changes job's base step is bounded, so the check step's other reads keep the rest of
the job's 10 minutes.

## What the changes job selects, and the two terms every job carries

Selects the jobs that read what this change touched. Skipped on a draft pull request, so no
test job runs; marking it ready for review starts a run that selects by the same diff.

Modelled job outputs read the outputs written by bazel/bazel-select.sh under `steps.select`
(#how-the-changes-job-selects-jobs-and-targets-with-bazel), while policy-only native callers
(including `download-retry`, `browser-image`, `pgvector-textsearch-image`, `test`, `envoy-go`,
`envoy-go-race-docs`, and `dispatch-browser-pr`'s `ask-card`) admit by event, input, or lane-label
policy without reading their own `steps.select` output. docs is selected like any other modelled
job now that no run of this workflow is a push
to main; docs-pages.yaml still builds and deploys main's site, on a push trigger of its own.
test-fixtures and broker-client test packages with no build: nothing imports the shared test
fixtures at run time, and the consumers of both, the secrets broker's TypeScript client being
what packages/envoy-client's broker credential imports, read their sources through the
workspace.

Also skipped on a re-run attempt of a merge-group run, by a term every job of this file but
the two named for a required check — `ci-ok` and `pr-title`, each of which refuses such an
attempt in a step instead — carries:
`(github.event_name != 'merge_group' || github.run_attempt == '1')` in
a job that runs on more than one event, and `github.run_attempt == '1'` in
`cancel-started`, which runs on merge_group alone, in `private-names`, beside its
`github.event_name == 'merge_group'`, and in `worker-image`, beside its own
(.github/ci-notes/ci-job-worker-image.md#why-the-job-runs-on-merge-groups-only). No job may lean on this one's skip
instead: `gh run rerun --failed` leaves out a `changes` that succeeded and hands the attempt
that job's outputs again, so an `if:` testing only `needs.changes.outputs.<x> == 'true'`
would run the job again in full, and its own report step would post a failing ci-ok on the
dead group's head the moment it failed. Rule 13 of `.github/scripts/check-workflow-files.sh`,
implemented in `.github/scripts/ci_workflow_rules.py`, holds every such job to its term. A group is
tested once: the queue tests a pull request it removed again when it is added again, and a
merge-group run `cancel-started` or
.github/workflows/merge-group-removed.yaml force-cancelled tests a group the queue has thrown away, so
a passing re-run of it would put a ci-ok on a head no queue entry waits for. A re-run must
therefore test nothing and post nothing; the jobs of it that do run are `ci-ok` and
`pr-title`, neither of which can be skipped without leaving a passing required check behind,
and each concludes the failure such an attempt must get in a step instead
(.github/ci-notes/ci.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step and
.github/ci-notes/ci.md#why-pr-title-refuses-a-re-run-attempt-in-a-step-of-its-own say why).

## Why the docs output is selected like any other

Selected like any other job now that no run of this workflow is a push to main.
docs-pages.yaml still builds and deploys main's site, on a push trigger of its own.

## The fast half of a split job comes back on every push

tooling_checks, pi_legion_build and envoy_infra_build select the halves of three jobs that a
pull request runs: the builds, lints, typechecks, vets and fast tests that shared a job with a
slow suite until that job was split in two
(.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue). No hold
term, only the every-job one, so they come back on every push, as envoy_go_build does
(.github/ci-notes/ci.md#why-envoy-gos-build-and-checks-come-back-on-every-push). The slow half
keeps the old job's id and output and takes the hold term: test, pi_legion and envoy_infra_go.
Each half runs all its steps wherever it runs, or its own output skips it, so no check of
either reads `success` for a step that did not run.
dispatch_ui, the dashboard's and the proof editor's fast checks, and text_checks, the checks whose
subject is text in a job with no database, carry no hold term either, only the every-job one, so
they come back on every push: text_checks because it is one of the cheapest jobs of the file.

## Why the daemon's Go suite has an output of its own

The daemon's Go suite, in a job of its own: behind the `test` output, which reads the event and
the lane label alone, a change to a shell script would run it too. It is a slow
suite (.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request): 43.1 minutes at
the 90th percentile of a pull request's run on 2026-11-22.

## Why the plugin pack has an output of its own

The one test of that suite that packs the two plugin releases, in a job of its own: its
pack reads bun.lock, so with it in daemon-go a lockfile change would run the daemon's whole Go
suite.

## Why the step-models chain is a job of its own

The chain drives both real harnesses behind the real shim and the real daemon, in a job of its
own. The same job runs the late-completion proof on real Claude Code panes
(TestLateCompletionsThroughTheRealClaudeLegionToolLive). It is the one job of ci.yaml that runs
the daemon's `e2e` build tag. Its tests need Oh My Pi, Claude Code, a Postgres service and a NATS
image, which no other daemon lane needs together.
It is a slow suite (.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request): the
merge queue runs it on the tree the change lands as. Its steps are in
.github/workflows/ci-job-plugin-pack.yaml, which it shares with plugin-pack. ci.yaml may call no
more reusable workflows, and that file is the nearest one. Both jobs run named tests of
internal/daemon on the real Oh My Pi, off the go-daemon cache family
(.github/ci-notes/ci.md#two-jobs-that-call-one-file).

Its step joins `-tags e2e` with `-run`, so it runs the tests that
packages/daemon/internal/daemon/test_groups.bzl's STEP_MODELS_CHAIN names and none of
internal/daemon's untagged tests. Its untagged companion is `daemon-go-race-legs`. The one run of
the package untagged is that matrix's step "Test internal/daemon under the race detector", whose
legs ci-ok reads through ci.yaml's daemon-go
([below](#a-job-split-into-legs-is-judged-through-its-caller)).
Both `step-models-chain` and `daemon-go` run Bazel targets on `//packages/daemon/internal/daemon`,
so Bazel selects each when its inputs change; `ci.yaml`'s own label terms turn each output on. So a
pull
request that needs this job's result at its head carries `lane:step_models_chain` and
`lane:daemon_go_tests` together. `lane:step_models_chain` alone runs the tagged
job while its companion stays off. Such a run is not the paired result
(.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).

## Why the private-name port harness has an output of its own

The private-name port harness, in a job of its own: it builds the `legion` binary of
this head, so a pull request that changes that build's sources runs it, where as a step of the
test job it would be held back behind `lane:test`.

## Why the session message-wait suite has an output of its own

The session message-wait suite, in a job of its own: it is the one test of the test job
that needs a database, and a Postgres service there would start one for every change
that selects any of that job's harness steps.

## Why the browser image's build carries no label term

The browser image's build has no label gate.
The image is what the shard and alone jobs of .github/workflows/dispatch-browser.yaml pin,
so gating its build behind a label would leave a pull request that edits the Dockerfile
writing a row whose digest the package does not hold, which the ci-images job then refuses.

## The browser suite's two outputs, one per lane

Two outputs, one for each caller of `.github/workflows/dispatch-browser.yaml` that `ci-ok` needs.
Each modelled lane's targets declare the inputs its Playwright projects read, and its shard
targets name the same `:e2e_data`.
Its modelled shard and embedder jobs still read their own unit selection.
When the same pull-request run selects the full lane, its output is false: the full lane runs
every one of those rows and the same embedder check, so a second invocation adds no coverage.
The condition checks `steps.select.outputs.dispatch_browser == 'true'` as well as
`lane:dispatch_browser`. `ci-ok`
requires the selected full lane to succeed and explains the subset's skip as coverage on this head,
not work deferred to the merge queue. If the selector runs every job whole, a labelled pull request
selects the full lane alone.
`dispatch_browser` selects `dispatch-browser`, which runs the full lane, a slow suite held back as
the others are, with its own label `lane:dispatch_browser`. The two lanes are two jobs of ci.yaml,
each with an output of its own, and their checks carry the caller's id: `dispatch-browser-pr / shard-share (1)`
on an ordinary pull request; `dispatch-browser / shard-share (1)` when the full lane is selected, on a
labelled pull request or in the merge queue.
.github/ci-notes/ci.md#what-the-lane-input-reads says what each lane runs. The reference rows are
the pull-request caller's second selection, run by its own shard legs and read by a merge job that
gates nothing (.github/ci-notes/ci.md#the-reference-rows-run-on-the-pull-request-lanes-legs).
If an issue names browser checks in its `ci_check` blocks, use only one browser lane.
For `@pr` rows, use `dispatch-browser-pr / <job>` unless another check of the issue already needs the full lane.
In that case, use `dispatch-browser / <job>` for those rows and keep `lane:dispatch_browser` on.

## Which lane a job runs in: the pull request or the merge queue

A pull request's run is a fast filter: the builds, the vets, the format, typecheck and lint
checks, and the fast tests. The merge queue runs each job Bazel reaches from the queue's base, on
the tree the change lands as, except dispatch-browser-pr, which runs on a pull request alone
(below), and the four fault-lane jobs, which run in a hand-started run alone (below), so a slow
test runs once, in the queue, and main stays green. The rule that sorts a job, read off its
pull-request runs (attempt 1, every leg of the job that ran succeeded, a job's time from its first
leg's start to its last leg's end; the numbers below are one day's):

- A job whose pull-request run takes 10 minutes or less at the 90th percentile runs on a pull
  request wherever Bazel reaches one of its targets.
- A build, vet, format, typecheck or lint check runs on a pull request whatever its job's time,
  so a change that does not build or is not formatted fails while its author still has it.
- The four fault-lane jobs, which prove the download retries against an injected fault for hours,
  run in a hand-started run alone: R3 of dispatch://INFRA-4858/spec bars a pull-request job of 45
  minutes or more, and no merge group or scheduled run runs them either
  (.github/ci-notes/ci.md#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run).
- Every other test is a slow suite: the merge queue runs it when Bazel reaches one of its targets
  against the queue's base, and a pull request runs it only under its `lane:<output>` label, for a
  need the pull request names
  (.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request says what the
  label is for, and that no label runs them all). A slow suite is held back through its job's
  `changes` output
  (.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request). No job runs in part:
  a job that held a slow suite beside steps a pull request runs is split in two, the slow half
  keeping the job's id and output and the other half a job of its own, so each runs all its
  steps wherever it runs
  (.github/ci-notes/ci.md#the-fast-half-of-a-split-job-comes-back-on-every-push).

What that gives, with each job's 90th percentile in minutes:

- held back: daemon-go 43.1, envoy-go 39.1, envoy-go-race-api 36.4, envoy-go-race-docs 33.7,
  dispatch-memory 32.5, envoy-go-race 29.8,
  envoy-go-claim-model 21.1, dispatch-multiprocess 18.7, envoy-go-checks (24.0 as the one job
  it was; its script tests 17.4), pi-legion (14.8 as one job), envoy-infra-go (14.0 as one
  job), test (12.3 as one job), dispatch-browser (the full lane), dispatch-two-builds 13.7,
  envoy-smoke 11.4 and step-models-chain (unmeasured when it joined; its step's own -timeout is
  40 minutes);
- in a hand-started run alone: download-retry 118.6 (both its lanes, over the 30 successful
  attempt-1 runs of dispatch://INFRA-1545's pull request to 2026-11-23, the 90th percentile run
  44624765546), whose four jobs no pull request, label, merge group or scheduled run starts
  (.github/ci-notes/ci.md#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run);
- on the pull request: envoy-go-build 6.8 and the halves split off the jobs above -
  tooling-checks 1.0, pi-legion-build 0.8 and envoy-infra-build 3.0 - dispatch-browser-pr 14.2,
  and every other job, each at 9.8 or less: among them dispatch-ui (the dashboard's and the
  proof editor's fast checks) and text-checks (one of the cheapest jobs of the file), and #2918's
  (dispatch://INFRA-1545) proof-sdk-offline 1.1, ci-filters 1.6 and browser-image 1.4 (a build,
  which runs on the pull request whatever its time), each over that pull request's own
  successful attempt-1 runs (90th percentile runs 44555553086, 44921906332 and 42608931558).

dispatch-browser-pr is the one exception the rule names: at 14.2 minutes it is above the line,
and it stays on the pull request, since its rows tagged `@pr` are the ones a change to the
dashboard is held to (.github/ci-notes/ci.md#the-browser-suites-two-outputs-one-per-lane).
A job whose numbers cross the line moves class by the same rule. dispatch-browser-pr, the one job
ci-ok reads as pull request only, runs on a pull request alone, and ci-ok accepts its skip in the
queue (.github/ci-notes/ci.md#ci-oks-classes-are-read-off-each-jobs-if). worker-image runs in the
queue alone (.github/ci-notes/ci-job-worker-image.md#why-the-job-runs-on-merge-groups-only). The reference rows run in
dispatch-browser-pr's legs and so on a pull request alone too, never in the queue, whose full lane
already runs every row of them
(.github/ci-notes/ci.md#the-reference-rows-run-on-the-pull-request-lanes-legs).

What this accepts: a slow test that would have failed the pull request now fails first in the
queue, where the failure takes the entry out and the queue rebuilds the groups behind it. Every
build, vet, format, typecheck and lint failure, and every failure of a fast test, still comes
back on the pull request. A large pull request, where a slow failure in the queue is likeliest
and costs most, runs its slow suites once more before the queue, at the head a reviewer
approves (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).

Why a slow suite runs in the queue and not on every pull request that reaches it: over two days of
merge groups (1,085 runs; 289 pull requests merged) and 420 pull-request runs, a merged pull
request had 10.98 pull-request runs and 3.75 merge-group runs, rebuilds included. So every
slow suite cost fewer runner-minutes in the queue, counting the queue runs a failure threw away,
than it would on the pull request: per merged pull request, envoy-go 80 in the queue against 265,
envoy-go-race 82 against 119, dispatch-browser 101 against 567. A pull-request run that ran one
of envoy's five unit suites reached its ci-ok in 33 minutes at the median (54 at the 90th
percentile), and a run of the fast jobs alone in 11 (22). On a model of the queue's slot-hours,
moving those five suites out of it would
have raised its ceiling by about 4% once their flaky tests are fixed (17 of the 27 queue failures
they caused in those two days were of a pull request that later merged with no new commit), at
that cost in runner-minutes and verdict time, and without the queue's run of them on the combined
tree.

## How a slow suite is held back on a pull request

A slow suite (.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue)
is held back through its job's `changes` output. The merge queue runs it when Bazel reaches one of
its targets against the queue's base, and that is where its result normally comes from; a pull
request runs it only when it carries its `lane:<output>` label
(.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request). Each such output
is false on a pull-request run without the label, so the skip is one `changes` chose: ci-ok reads
it as it reads any other output, and no job's `if:` knows about the label. The run says so where a
reader looks: the changes job's log names each suite it held back and why
(.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite), and ci-ok's notice on
the pull request's checks names them again
(.github/ci-notes/ci.md#the-selectors-own-verdict-for-every-output-before-the-label-term). The
label is read from the pull request the run's own event carries, so it takes effect at the next
push, reopen or ready-for-review, not when it is added: this workflow takes no `labeled` trigger,
which would start a run that joins this workflow's concurrency group and cancels the pull
request's run in progress. Take the label off once the run it was added for passes, since every
later push would run the slow suites again, unless a `ci_check` of the issue names one of them:
then that job's own `lane:<output>` stays on, since without it that job's own check run (`test`)
concludes `skipped`, no job of the file it calls starts, and the run the check names
(`test / test`) is absent.
The [lane-label section](#a-lane-label-turns-on-one-slow-suite-on-a-pull-request) lists the labels and when to remove them.

## The changes job's timeout

The changes job's `timeout-minutes` of 40 is above its steps' timeouts, 32 minutes:
the query's 10 (bazel-diff's bound), 3 each for the cache restore, checkout, base and answer,
2 for Bazel setup, and 1 for each other step.

## The changes job says what decided each slow suite

`bazel/bazel-select.sh answer` supplies graph reach for modelled outputs.
Native fallback outputs instead retain the event and lane-label policy without requiring graph reach.
The step "Say what decided each slow suite on this run" (`.github/scripts/lane-verdicts.py`) prints,
for each output `.github/scripts/ci_router_outputs.py#held_back` lists, its actual reason:
graph reach and any whole-job reason from `answer.json`, or complete native execution, and the PR's lane label.
The three outputs of the fault lanes read no label, so the step prints no line for them
(#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run).
For a held-back native suite, it says that the merge queue runs the complete suite.
For a modelled suite, it says the merge queue runs reached targets from its own base.
Whether a line says its suite runs is the output's own expression, evaluated by `ci_router_outputs.py`'s
evaluator over what the step is handed. `ci-router-outputs.test.sh` hands the script the env
`ci.yaml`'s step evaluates to on pull requests with and without a label, a merge group, and
dispatches of main and of a branch, checks that its `SELECT` is `steps.select.outputs` and its
`ANSWER_FILE` is `answer.json`, and holds each suite's line to its output. The step writes no
notice, since `ci-ok`'s notice names the suites a run held back; it writes one `::error::` for an
output it cannot evaluate, for a line that would contradict the output, or for an unreadable
`answer.json`. A failure of the step is its own red mark and fails no job (`continue-on-error`):
it only reads.

## A citation names a symbol, never a line

A line number names whatever line a later edit moves there, and nothing reads a citation of a
file the citing change does not touch, so a line-number citation in the CI's own files drifts
with the next merge that edits the cited file. A citation under .github
is therefore one exact token on one line: a backtick, the path of a tracked file from the
repository root as git ls-files prints it, a hash, a name, a backtick, as in
`.github/workflows/ci.yaml#browser-image`. Several names are several tokens, each with its path.

.github/scripts/ci_citations.py reads every tracked text file under .github as plain text, and
claims this much and no more:
- a token whose path is no tracked file fails, and so does a token whose name its file's code
  does not hold. The code is the cited file as its language's own scanner reads it: Python's
  tokenize, the typescript package's parser for TypeScript and JavaScript (one bun run of
  .github/scripts/ci_citations_code.ts), go/scanner for Go (one go run of
  .github/scripts/ci_citations_code.go), and for shell, YAML and the other hash-comment kinds a
  pass that removes a hash comment outside quotes. So a rename fails the change that makes it
  even when a comment keeps the old name. In Python, TypeScript, JavaScript and Go an identifier
  must be one of the file's identifier tokens, so a string or a Python docstring that keeps the
  old name holds nothing either. Any other name, such as a quoted test title, must be text of
  the code whose ends run into no longer word: a letter, a digit, an underscore or a hyphen
  right beside an end that is one of those means a longer word, so setup-go is held by neither
  setup-golang nor setup-go-x;
- a code span that starts with a path word and goes on with a hash, a colon or two colons and a
  name, and is no token, fails: a citation in that span is either a token, which is held, or
  refused, never skipped. A code span is read as CommonMark pairs one, from its backticks to the
  next run of as many, over every line of its paragraph, so a span over three lines is read as
  one over two is. A token wrapped onto another line is refused rather than joined, for a token
  is one line so that a search for it finds every citation of its name, and where a wrap fell,
  at a space or inside a word, and what comment marker it added, is a guess. In a span's line
  break a comment marker is one only where a space or the line's end follows it, so a token
  wrapped just before its hash is refused too. A path word followed by a space alone is a
  command, such as `.github/scripts/release-push.sh release`, and is read as prose;
- a path word followed right away by a hash and a name, outside a token, fails: a token with its
  backticks left off, or one inside a code span that other text starts. A Markdown file's path,
  a hash and a heading's anchor, as this note's links are written, is a link and passes. Inside
  a code span that the path does not start, a colon after it is a command's or an annotation's,
  such as ::error file=ci.yaml::x, and is read as prose, as a space before a hash is;
- a line number written beside a path word fails, in each spelling its docstring lists, a line
  that wraps between the path and the number included. A spelling it does not list passes: a
  colon and a space before the number, an @ before it, "ln" or "around line" are none of them.
  The rule is the listed spellings, not every way to write a line;
- a backticked text that is no token fails only where it stands beside a path word: right after
  it (after nothing, a possessive, a comma, a colon or an opening parenthesis, on the path's line
  or wrapped onto the next), or followed by in, of or from and the path word, because either is
  the shape of a name written beside its path, which no check could hold. A citation is
  rewritten as a token, and a text that is no citation is reworded so that it does not stand
  beside the path. Any other backticked text is read as prose and is not checked, so a citation
  written further from its path, as in "ci.yaml holds, among others, the `x` output", is
  neither held nor refused.
  That is the stated limit of this rule.

A path word is the path of a tracked file, the end of one that holds a slash or a dot, or a
capitalised file name such as CODEOWNERS. A backticked text with a hash in it that is no citation
reads as a token whose path names no file, so it is written without the backticks or reworded.
A name is chosen so that the rename of what the citation means fails it, and so is text the
cited code holds once: a word every such file holds, such as a YAML key like if: or a shell
case's command word, is no such name, and nor is text that another part of the same file holds
too, which the rename of the part the citation means leaves standing. The release command of
release-push.sh is cited by its case arm, `.github/scripts/release-push.sh#release)`: that file
holds the arm's text once, so the rename of the arm alone fails the citation, which a citation
of its usage line would not.

No file outside .github is read for its citations.
The check runs in the lint job, which every pull request and merge group runs, since a rename can be in any file of the repository, after the job's setup-go and its bun install, which its scanners need.
The TypeScript scanner's bun run resolves typescript from this repository, where the scanner stands: in CI from the node_modules that the lint job's bun install --frozen-lockfile fills from bun.lock.
A local run with no node_modules does not fail on that: Bun installs typescript itself into its own cache, at the version the root package.json and bun.lock give.

## A lane label turns on one slow suite on a pull request

A pull request label `lane:<output>` turns on that one slow suite. `<output>` is one of the
sixteen outputs the lane terms gate.
A modelled output also requires the selector to reach its job; native fallback outputs do not.
The sixteen are `daemon_go_tests`, `dispatch_browser`,
`dispatch_memory`, `dispatch_multiprocess`, `dispatch_two_builds`, `envoy_go`,
`envoy_go_checks`, `envoy_go_claim_model`, `envoy_go_race`, `envoy_go_race_api`,
`envoy_go_race_docs`, `envoy_infra_go`, `envoy_smoke`, `pi_legion`, `step_models_chain` and
`test`. The label is for a pull request that needs one slow suite's result at its head, without
running the others. The result it needs is that of a test that only that suite runs, or of a
`ci_check` naming that job; the pull request's body names that need. Each term names its own
label, so the label that turns a job on is written beside it and nowhere else.
Only modelled suites retain the graph-reach conjunct.

No label runs every slow suite. No output carries a `full-ci` term any more, so that label turns
on nothing on a pull request. A pull request that needs a held-back suite before approval (for
example, a change to the Dispatch store's migrations) adds the `lane:<output>` label of each suite
the changes job's log says the run held back
(.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite), and the merge queue
runs every other reached suite on the tree that lands. Do not start `ci.yaml` by hand on a branch
to run held-back suites (only `-f download-retry=true` starts the four fault-lane jobs).
On 2026-11-30 the sixteen suites took 82,746 of the 172,422 pull-request runner-minutes, 31,803
of them under `full-ci` on heads a later push replaced, and 57 open pull requests carried the
label.
A label that names no such output - a misspelling, a job id such as `lane:envoy-go` instead of
`lane:envoy_go`, an output that is not held back, or `lane:download_retry`, since the
four fault-lane jobs run in a hand-started run alone
(#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run) - turns on nothing and fails
nothing. The label decides only what runs, never the verdict, and ci-ok's report names each job
a pull request held back with the label that would run it, so a misspelt label shows as its
job not run. Failing the run on such a label would fail every check of it for a typo and need a
step of its own that reads the labels. GitHub compares the label without regard to case.

A lane label is read from the pull request the run's own event carries: it
takes effect at the next push, reopen or ready-for-review, not when it is added, since this
workflow takes no `labeled` trigger. On a head with no new commit to push, close the pull
request and reopen it. For when to remove the label, see
[How a slow suite is held back on a pull request](#how-a-slow-suite-is-held-back-on-a-pull-request).
A dispatch that selects as a pull request reads its labels from `as-pull-request-labels` instead (#a-dispatch-that-selects-as-a-pull-request).
.github/scripts/ci-router-outputs.test.sh evaluates ci.yaml's own outputs
(.github/scripts/ci_router_outputs.py) and holds them to what follows. Each lane label turns on
its own output, and every other output stays as an unlabelled pull request has it, but for
dispatch_browser_pr: `lane:dispatch_browser` turns it off when Bazel selects the full lane,
since the full lane covers that subset. Bazel's selection still holds under a label. A label
naming no such output, `full-ci` and `lane:download_retry` among them, turns on nothing.

## A large pull request runs its slow suites once, at the approved head

A pull request of 100 changed files or more, or of 10,000 changed lines (additions and
deletions) or more, runs every slow suite Bazel's selection reaches once before it can enter the merge
queue: at the head a trusted reviewer approves. Its pushes run what every pull request's pushes
run, the fast lane and any lane label's suite. A push after an approval runs it again only once
the new head is approved. A smaller pull request is not changed, and its approval starts no job.

Why: a pull request's run holds the slow suites back for the queue
(.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue), so a
defect only a slow suite finds fails first in the queue, which takes the entry out and rebuilds
every group behind it. Of the 23 queue removals in the first hours after that rule (2026-11-23
22:13Z to 2026-11-24 02:35Z), 3 were failed checks, and one of them failed in a job its pull
request's run had skipped: #3125, 769 files and 70,803 lines, in envoy-go-docs-finalizers, about
1,140 runner-minutes and 5 rebuilt groups. A large change is the likeliest to carry such a
defect and the costliest to rebuild behind. The two lines are from the 360 pull requests merged
from 2026-11-21: changed files p95 98 and p99 340, changed lines p95 8,702, so about 7 pull
requests a day cross one of them.

Two workflows make it:

- .github/workflows/large-pr-label.yaml runs `.github/scripts/large-pr-lanes.sh label` at every
  push of a pull request that may be large, and also when GitHub retargets one to another base
  (an `edited` event whose base changed), which can change its size with no push: its job's `if:`
  admits 100 changed files or more, 5,000 additions or 5,000 deletions or more (a sum of 10,000
  has one of the two at 5,000), or the label already on, and skips every other push before a
  runner starts. The job of any other edit (its title or body) skips too, and cancels nothing,
  since the concurrency group is on the job, not the run: a group on the run would let such an
  edit cancel a push's label run and then write no label. The job is named `label` only where
  its `if:` holds, so such an edit's skipped run posts its name expression's text, a check name
  other than `label`, and never replaces the push's `label`. The edit also starts a newer
  `pr-title` run in the same settlement of the head. The Legion daemon tells no role and wakes no
  pod of a settlement whose only change is skipped runs beside newer runs that stay success, so
  an edit whose `pr-title` run stays success is told nobody; a newer run of a check that failed
  or was cancelled is a change, whatever skipped runs stand beside it
  (`packages/daemon/internal/workflow/review.go#changesOnlySkippedRuns`).
  The script reads the size from the
  event's payload and puts the label `large-pr` on a large pull request, or takes it off
  one that shrank. Its `GITHUB_TOKEN` holds `pull-requests: write`, which a pull request's labels
  need (`issues: write` alone is refused: HTTP 403 "Resource not accessible by integration" at
  every attempt, test pull request #5347's run 45353759536), in a job that checks out `.github`
  alone and runs this repository's own script, no dependency's code. An event that token makes
  starts no workflow run, and none is wanted: the label is read later, by the approval's run. A
  fork's pull request is passed over, since its token cannot write a label.
- .github/workflows/large-pr-lanes.yaml runs on every submitted review. The review is made with
  the reviewer's own token, an App's or a person's, so its event starts a run; nothing this
  mechanism writes has to start one. Its jobs run only on an approval of a pull request that is
  not a draft and carries `large-pr`, by a reviewer this repository trusts: author_association
  OWNER, MEMBER or COLLABORATOR, which is the repository's owner, an organization member or an
  invited collaborator (a member's role on this repository, and a collaborator's, may be Read or
  Triage: such an account spends runner time here, and reaches no secret with code of its own,
  since a branch of this repository needs write access), or a GitHub App
  (`github.event.review.user.type == 'Bot'`), which can review here only where it is installed on
  this repository. The repository is public, and any signed-in account may approve one of its
  pull requests, so without that term any account could start these runs, a three-hour hold and
  every slow suite with this repository's secrets, as often as it liked. An App's approvals carry
  author_association CONTRIBUTOR, as does any account with one merged commit, so the association
  alone cannot admit the reviewer Legion uses (167 approvals by legion-reviewer[bot] on pull
  requests merged from 2026-11-23 read CONTRIBUTOR, the 2 by a person MEMBER, and review
  6042186091 on #5346 reads CONTRIBUTOR too; the hold step prints the type and association of the
  approval it runs for).
  Every other review's run is decided by the `if:`s, from the event alone, before any runner
  starts, and leaves three skipped check runs: `approval`, and `lead` and the hold, both posted
  under their name expressions' text, so none named `lead` or ci-ok. They are names new to the
  head at its first review, and newer runs of the same names at each later review and each reply
  to a review thread, so the head settles again each time. The Legion daemon tells no role and
  wakes no pod of a settlement whose only change is such skipped runs
  (`packages/daemon/internal/workflow/review.go#tellChecks`,
  `packages/daemon/internal/workflow/wake.go#wakeOnSettlement`). Since
  `lead` and the hold post under those texts, a later review never leaves a skipped `lead` or
  `ci-ok` over an approval-time run's at the same head: a skipped run replacing a run of another
  word, which the daemon tells its roles of and wakes a pod for.
  - `lead` decides whether this approval runs the suites or follows the approval-time run
    already at this head: the earliest older run of this workflow at the same head whose ci-ok is
    still open or passed (`.github/scripts/large-pr-lanes.sh lead`). So one approval-time run at
    a time tests a head, unless transient refusals exhaust `lead`'s read ladder, and later
    approvals of it, a third as much as a second, conclude as that run does. A known permanent
    refusal fails `lead` without writing either decision or making a diagnostic re-read.
    Two runs at once would meet in ci.yaml's
    concurrency group, which on this event is the merge commit (`ci-<sha>`), and in
    ci-image-build.yaml's workflow-level group for each image, keyed the same way: GitHub keeps one running
    and one pending run per group, and a third arrival cancels the pending one, whatever
    cancel-in-progress says, which would leave a failed ci-ok with nothing failed.
    A second call that starts after a refused read lists no job while it waits in that group.
    Its own `ci-ok` fails on a readable unresolved response once the metadata-wait clock below
    reaches its limit, 300 seconds by default.
    The group keeps that call waiting rather than
    cancelling it (`cancel-in-progress` is false; only a third call would cancel it), so it starts
    once the first run ends and runs every suite again. Its failed ci-ok stays until that run
    has ended and its failed jobs are re-run (`gh run rerun <run> --failed`, which GitHub refuses with HTTP 403 while
    the run is still running); the new attempt concludes as the suites that ran did. Its `lead`'s
    warning and its hold's error say so. Keying those two groups per run on this event instead was
    weighed and not taken: ci-image-build.yaml is part of every built image's build recipe
    (ci_images.py's recipe_sha256), so any edit of it rebuilds those images and moves their rows, and
    following does the same work with no second run of the suites at all.
    Both `lead` and a following `ci-ok` validate the entire filtered run list before selecting earlier runs of this workflow.
    Every page must give the same nonnegative integer `total_count`, below GitHub's filtered-list cap of 1,000, and the distinct run IDs must account for that count without any duplicate IDs.
    A missing or disagreeing count, a duplicate ID, a short list, or a count at the cap fails with its cause: `lead` writes no decision, and the follower neither retries that list nor concludes that an omitted run failed.
    On a transport refusal, `lead` warns and runs the suites, while a genuine follower waits for a readable list.
    A completed unsuccessful `lead` of the current attempt makes the hold fail immediately, naming that job and its URL; a skipped caller is not evidence of a follow decision.
    The hold waits while `lead` is pending, ignoring older caller work and skips.
    A successful current lead admits only current-attempt caller work or a current skip.
    An older successful `lead` admits caller work or a skip from its own attempt or later.
    A hold-only rerun can therefore retain that proven decision.
    The caller's verdict wait keeps that attempt floor on every later jobs read, including when borrowing an older verdict because no caller work re-ran in the current attempt.
    Without a listed lead, only current-attempt called work proves a run decision.
    Otherwise, the hold uses its invocation-local metadata-wait clock.
    An older unsuccessful lead also waits for current metadata under that clock.
    An unresolved readable response at the limit fails with the relevant missing-decision or lead-conclusion message.
  - `approval` calls this file, through its `workflow_call` trigger, when `lead` says to run. A
    called workflow runs under its caller's event, and on pull_request_review the lane term
    of every held-back output (`!steps.event.outputs.pull_request || …`) is true, so each takes its
    selector's verdict (its unit in `bazel_units`), as on a merge group; the three outputs of the
    fault lanes are `'false'` on both
    (.github/ci-notes/ci.md#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run).
    ci-router-outputs.test.sh holds a review run's outputs equal to a merge group's for the same
    selection. This file's own ci-ok judges that run as `approval / ci-ok`, a name no ruleset reads.
  - `ci-ok` is the check main's ruleset reads. GitHub creates the check run of a job with no
    needs when it creates the run, and that of a job with needs only once they have ended.
    So `approval / ci-ok` appears only at the run's end, and this job, which needs nothing, holds a pending ci-ok on
    the head from the run's first seconds, then concludes as `approval / ci-ok` concluded, or as
    the ci-ok of the run it follows (`.github/scripts/large-pr-lanes.sh hold`).
    A completed unsuccessful `lead` of the current attempt fails the hold immediately.
    Without eligible decision or caller metadata, the default five-minute metadata-wait
    limit applies.
    The clock starts at the first readable unresolved response.
    A pending `lead` clears it.

    Once caller work is selected, an eligible completed verdict decides first.
    Otherwise, closed caller work without a current-attempt verdict reaches the configured
    ended-read limit and fails the hold.
    A listed pending verdict of this attempt instead waits until completion or the hold's deadline
    (.github/ci-notes/ci.md#the-limits-of-the-large-pull-requests-label-lead-and-hold-steps).
    The follower keeps its separate source-verdict wait.
    Every hold retry boundary consumes the composed form's status 77 before another request or
    pause. The initial jobs read, caller refresh, earlier-run selection and followed-job polling
    fail with the non-reading `remedy -`. Exhausted transient reads retain their existing outer
    observation, and successful unfinished results retain normal polling.

What an approval's run runs beside a merge group's. The jobs and steps of ci.yaml's tree that
test the event, read at this head: dispatch-two-builds-same runs on both
(ci-job-dispatch-two-builds.yaml); `pr-title` runs on an approval's run too, since #5231 left
its `if:` the draft term alone, and it gates nothing (CI_OK_EXEMPT); the daemon API contract
step of lint runs on a pull request and on a merge group (ci-job-lint.yaml), and
dispatch-browser-pr, whose legs run the reference rows, on a pull request, so an approval's run
skips both, and each ran at the same head on that head's push run; worker-image runs on a
merge group alone, so an approval's run skips it where a merge group runs it
(.github/ci-notes/ci-job-worker-image.md#why-the-job-runs-on-merge-groups-only); ci-ok's step "Refuse a
draft pull request" runs on a draft's run alone, and an approval's run is of a pull request that
is no draft, so it skips that step as a merge group does; cancel-started, ci-ok's steps "Refuse a
re-run attempt of a merge-group run" and "Hold a failing verdict until this group is the front of
the queue", and every ci-ok-report post are merge-group mechanics; ci-ok's step "Set every other
ci-ok on this head to this job's conclusion" runs on an approval's run, as on a pull request's;
and two payload reads take the pull request's values on an approval's run, where a merge group's
take the group's: ci-image-build.yaml's BUILT_SHA
(`github.event.pull_request.head.sha || github.sha`) builds the pull request's head, and
ci-job-tool-fallback.yaml's checkout of the base checks out the pull request's `base.sha`. The
tree an approval's run tests is the head merged with its base as GitHub last merged it, not with
the entries ahead of it in the queue.

What keeps the pull request out of the queue while the run is going, and what is not known. A
required check of the pull request's own event that exists and is pending makes GitHub refuse
`enqueuePullRequest`: at 2026-11-24T16:11:03Z the coordinator tried it on #5380 (approved, base
main) while its required `pr-title` was queued after an edit, and GitHub answered
UNPROCESSABLE, "Pull request Required status check \"pr-title\" is queued." pr-title.yaml's
header says a review's run waiting for a runner holds the required pr-title pending, and the
queue takes the pull request only once that run passes. This mechanism's case differs from
both: the head holds the push run's ci-ok, passed, under the `pull_request` event, beside this
workflow's ci-ok, pending, under `pull_request_review`. Whether GitHub refuses
`enqueuePullRequest` then is UNKNOWN: no large pull request has been approved on main with this
workflow there. The first such approval answers it, and until it does, whoever enqueues a pull
request labelled `large-pr` waits for its review-event ci-ok to conclude first, and enqueues
only on success. Legion's merger enqueues with `enqueuePullRequest` and waits for a required
check still running (packages/daemon/internal/prompts/roles/merger.md, steps 4 and 6), but
Legion's own readers do not read checks as GitHub does: cistore keeps one check run per name and
GitHubLink.tsx the newest per name, workflow and event, where GitHub's rollup reads every one of
them, so either can show a head green that GitHub holds. The seconds
between the approval and GitHub creating the run, before the ci-ok check run exists, are open in
any case: on test pull request #5347 the ci-ok job was created 4 to 7 s after the review's
submission (reviews 6038732981, 6039778587, 6040743425 and 6040755108), and the rollup read
PENDING 9 s after it. Over the 384 queue entries of the 228 pull requests merged from 2026-11-23
to 2026-11-24 12:00Z, the shortest time from an approval to the next entry was 7 s, and 2 entries
came within 10 s of theirs, both enqueued by the coordinator.

Why a run that tests nothing leaves no passing ci-ok. A skipped job's check run is a passing
required check, so a skipped job named ci-ok on a head whose own ci-ok is red would read as
green to any reader that takes one check run per name. The `ci-ok` and `lead` jobs skip every
review but a trusted approval of a non-draft `large-pr`; `approval` also skips when `lead`
follows an existing run. GitHub evaluates a skipped job's name not at
all (.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own): the
check run carries the expression's text. The name repeats the job's whole condition besides, so
it reads `ci-ok` only where the job runs even if it were evaluated.

No approval-time run is cancelled: the workflow holds no concurrency group, on a job or on the
run. A ci-ok an older approval's run left at a head, cancelled or failed, stays beside the newer
run's, and GitHub's rollup reads FAILURE with both there. Test pull request #5347 showed it both
ways: at 3a30f85f12a a run-level group cancelled the older run (ci-ok check runs 138437935113
cancelled, 138438707923 success), and at 9749b52fcd2 a group on the `approval` job cancelled its
suites (138468630340 failure, 138469054547 success); both heads read FAILURE. A run-level group
also held the newer run with no job, so with no pending ci-ok, for 39 s while the older run
cancelled (run 45392143357, created 12:17:56Z, its ci-ok job 12:18:35Z). A later approval of a
head follows the run already testing it, as `lead` says above; an approval of a newer head leaves
the older head's run to finish. To run an approval-time run again after a failure that was not
the change's, re-run its failed jobs (`gh run rerun <run> --failed`): a later attempt of a job
replaces its own check run (the k28 probe of INFRA-1066, ci-ok-reconcile.sh's header). A run
that follows it does **not** take that new verdict: a follower concludes on the first poll that
sees the followed run's ci-ok completed, whatever its conclusion, and the polls are 60 s apart,
so by the time anyone re-runs the lead run its followers have already failed their own ci-ok,
and each failed ci-ok keeps the head red. Re-run the lead run's failed jobs first, then each
follower's: a follower's new attempt chooses a run to follow again and follows the lead run's
new attempt. Another approval would run the suites anew beside the failed verdict, which stays
on the head.

What it leaves as it was:

- Main's ruleset keeps an approval across a push (`dismiss_stale_reviews_on_push` is false), so a
  head pushed after the approval and not approved again reaches the queue with its fast lane
  alone, as before this rule. Approve each new head again: that approval runs the slow suites at
  the new head. Legion's review step does so, since it approves each head it reviews.
- An approval sent before the `Large PR label` run has put `large-pr` on a head that has just
  become large runs nothing, because the review's event carries no size, so its run reads no
  label (#5944: review 6095318330 at 03:02:51Z, Large PR lanes run 46100963090 skipped every
  job, and run 46100958913 put the label on at 03:05:48Z). That head reaches the queue with its
  fast lane alone, as before this rule, and the queue runs its slow suites. Approve a head that
  has just become large only after its `Large PR label` run has concluded, and where an
  approval came first, approve it again once the label is on.
- ci.yaml's ci-ok reads a runner shutdown off check runs named for its own jobs
  (.github/scripts/runner-shutdown.sh), and under this caller each is named `approval / <job>`,
  so a job the platform killed in an approval-time run reads as a failure, not as cancelled.
  Re-run that run's failed jobs, and then each run that followed it.
- The lane labels decide nothing here: the approval's run selects by paths alone,
  as the queue does.

## The limits of the large pull request's label, lead and hold steps

Every gh call of .github/scripts/large-pr-lanes.sh is one ladder of .github/scripts/ci-retry.sh
at 30 s an attempt, run through gh-read.sh's gh_wait_reset: 5 x (30 + 5) + 150 = 325 s a call at most
(dispatch://INFRA-1545, R1 and R2). Main's #5935 wrote those calls through a loop of three
attempts in gh-read.sh, with no bound on an attempt; gh-read.sh holds no such loop, since R2
leaves one file holding the attempts of all of CI. Each step that runs the script carries a
limit of its own and passes it as STEP_TIMEOUT_MINUTES. Each job keeps main's limit, and each
step's limit follows the Budgets note of .github/ci-budgets.md.

On a paginated read the 30 s bound every page together. The four pages of a run of 115 jobs, 30
jobs to a page, read in 4.7 to 5.9 s over nine reads (runs 46244050636, 46235315624 and
46232854393), and the runs at the head that holds the most, 33, in 1.2 s over three reads, each
on 2026-11-29 from a Legion pod, not from a runner. The bound is five times the slowest.

The label step makes two calls at most: the pull request's size, read only where the event's
payload leaves it out, and one write, the label put on or taken off. 2 x 325 = 650 s, so the
step's retry arithmetic is the next whole minute strictly above, 11. The job keeps the 10
minutes main's #5935 gave it, 600 s, and its other measured work, 9 s in run 46939949553,
leaves floor((600 - 9) / 60) = 9 whole minutes, so the step is cut to the most that fits, 9.
Over the job's 42 successful runs of 2026-11-29, created from 09:37Z to 10:53Z, the job took 4
to 7 s and the steps before the label step 3 s at most.

The lead step makes one call for the runs at the head and one for each earlier run of the
workflow there (`.github/scripts/large-pr-lanes.sh#earlier_runs`), and stops at the first call
GitHub refuses at every attempt. Every submitted review of the pull request at that head started
such a run, an approval or not and whoever sent it, so nothing outside the script bounds their
count. The script bounds it at 32 (`.github/scripts/large-pr-lanes.sh#EARLIER_LIMIT`), the most
measured: over the 68 `lead` jobs that ran from 2026-11-24 to 2026-11-29 the heads held 0 to 32
earlier runs, 1 at the median and 8 at the most but one, and of the 660 heads of the workflow's
2,943 runs in those days none held more than 33 runs, so none more than 32 before its last. A
head that holds more fails the step after the read of the runs and before any job list, with an
`::error::` that names the count, the bound and this reason, and says to approve a new head:
each review adds a run at the head and a re-run counts the same runs again, while a push starts
a head that holds none (dispatch://INFRA-1545, round 83). The hold of that approval reads the
same runs and fails with the same line. So the step makes 33 calls at most: 325 + 32 x 325 =
10725 s, so its retry arithmetic is the next whole minute strictly above, 179 minutes. The `lead` that read
32 (run 46203717517) took 12 s in the step, and the job took 5 to 18 s over the 68. The job
keeps the 10 minutes main's #5935 gave it, 600 s, and its other measured work, 5 s in run
47450933848, leaves floor((600 - 5) / 60) = 9 whole minutes, so the step is cut to the most
that fits, 9. A `lead` that fails, at the bound or at its limit, makes GitHub skip
`approval`, and the hold then follows a run that is open or passed, or fails.

The hold step is a wait with a deadline, 10800 s after the wait began, the 180 minutes main's
#5935 gave the job (`.github/scripts/large-pr-lanes.sh#HOLD_WAIT`, which
LARGE_PR_HOLD_WAIT_SECONDS sets). The script reads its clock before each read and each sleep of
the wait, and before each read of the earlier runs; past the deadline it starts neither, and
fails the step with an `::error::` that names what it waited for and the deadline
(dispatch://INFRA-1545, round 83). So the last read starts before the deadline and ends within
its ladder, 325 s, and the last sleep within its 60 s: 10800 + 325 = 11125 s,
so the step's retry arithmetic is 186 minutes. A failing verdict reads the earlier runs
once more, for the remedy, each read checked the same way; past the deadline the remedy reads
nothing and names none of them. Over the 75 hold jobs that concluded in those days, one that
passed took 15 to 5,203 s and one that failed 7 to 5,908 s. Three were cancelled, one of them by
the job's 180 minutes: attempt 3 of run 46186952855, whose annotations hold "The job has exceeded
the maximum execution time of 3h0m0s" and warnings of reads of its jobs refused at every
attempt. The job keeps those 180 minutes, 10800 s, and its other measured work, 7 s in run
47450933848, leaves floor((10800 - 7) / 60) = 179 whole minutes, so the step is cut to the most
that fits, 179. That limit, 10740 s, comes before the wait's 10800 s deadline, so a wait that
runs that long is ended by the runner at the step's limit rather than by the script's own
`::error::` at the deadline.

## Why envoy-go's build and checks come back on every push

envoy-go's build and checks (envoy-go-build: the format and generated-code checks, the vets,
the migration check and the build and pack of the envoy commands), split out so they come back
on every push: no lane term, only the every-job one,
`steps.scope.outputs.every_job && 'true'`.
The format, generated-code, OpenAPI, pmdoc and migration steps run under `envoy-go-build / envoy-go-build-share` when Bazel reaches their targets, without a lane label.
The retired `envoy-go-build / envoy-go-build` name supplies no current proof.
A `ci_check` that needs those steps waits for the matching stable aggregate in the completion pull request; it must not migrate to this change-dependent physical share.

## The stable proof names and what each one covers

A job named for a runner share (`<job>-share`) reads a result for whichever tests its change selected, so no check may name one as proof of a fixed set of tests.
Two native jobs give the OpenAPI comparison and the complete component-input tests a name that does not move.
Each job's display name is `unit <workflow>/<unit>`.
The canonical check name is `<ci.yaml caller> / unit <workflow>/<unit>`, without a `[n]` leg count.
Here `<workflow>/<unit>` names the proof subject, not necessarily a declared `BAZEL_UNIT`.

`.github/ci/stable-proofs.json` declares each named test proof with its check `name`, selector `unit`, and explicit Bazel `targets`, each mapped to the testcases it must report passed.
The optional `refuse_name_filters` and `refuse_test_env` fields declare its command-line policy.
`plan --proof <id>` and `evaluate --proof <id>` take the proof's check name and unit from that declaration.

OpenAPI has no Bazel unit.
The component subject consumes the declared unit `envoy-infra-build/envoy-infra-build`.
`.github/scripts/ci_unit_results.py` decides each result as a step of that job.
The component job runs it through `.github/actions/ci-unit-result`, and the OpenAPI job runs its `openapi` subcommand after it downloads the receipt artifact.
Neither posts a check run: the job's own check is the result, in the suite of its own run.

| Check | It passes only when | Source command or targets |
| --- | --- | --- |
| `envoy-go-build / unit envoy-go-build/openapi` | completed, exit-zero receipts from this run and attempt establish `dispatch openapi --check` execution over both API versions | the step "Check the OpenAPI document is generated from the route table" of the envoy-go-build job of `ci-job-envoy-go-checks.yaml`, which runs the `//packages/envoy/cmd/dispatch:dispatch` binary through `ci_unit_results.py record-openapi` |
| `envoy-infra-build / unit envoy-infra-build/component-inputs` | every planned leg of the unit `envoy-infra-build/envoy-infra-build` passed, and `//packages/envoy/infra/gcp:gcp_test` and `//packages/envoy/infra/provider:provider_test` each reported every case required of it in `.github/ci/stable-proofs.json` as passed | the unit `.github/workflows/ci-job-envoy-infra-go.yaml#envoy-infra-build/envoy-infra-build` |

The component proof reads assertion-bearing tests, not a substitute selector.
Both targets must already be in the selector's plan.
It requires exact subtests, so a parent-only result cannot stand in for the two credential forms or the other-secret mounts.

OpenAPI's `needs: envoy-go-build` waits until the producer can upload its receipt.
The producer's overall result is not native evidence.
A later, unrelated check can fail without invalidating a completed OpenAPI command.
Re-running only the OpenAPI consumer cannot use a receipt from an earlier attempt.
The producer must execute again in the consumer's attempt.
So when `unit envoy-go-build/openapi` fails while `envoy-go-build-share` passed, as when its download of `ci-unit-openapi` failed, "Re-run failed jobs" and `gh run rerun --failed` re-run only the consumer, which then refuses the earlier attempt's receipt.
To recover, re-run `envoy-go-build-share` together with the consumer, or the whole run.
`ci-ok` reads `needs.envoy-go-build.result`, the called workflow's combined result, so it stays red until then.
Both stable jobs skip cancelled workflows, but still evaluate evidence after a failed dependency.

A result has one of four states.
`proven`: the job succeeds.
`refused`: the job fails, naming why.

Evidence that is missing, unsuccessful or truncated is refused.
The result of the unit's producing job must be `success` whenever a leg is planned.
It is one value for the job's whole matrix, so a leg that failed, was cancelled or was skipped refuses the unit.
A selector that failed cannot prove a unit either.
A native receipt from another run or attempt is refused.
So are unfinished commands and receipts whose commands do not together check both API versions.

`absent`: the unit was not selected, or the selection omitted a required target of the proof.
The component job is skipped when its plan is absent.
A skipped check carries no pass, and it fails nothing.

A plan step reports `planned` or `absent` without judging execution, and succeeds for both.
A failed selector, unreadable plan or repeated leg returns `refused` and fails the producer job.

The planned legs come from the selector's answer (`bazel_units` and the files of `bazel-reached`), never from whichever legs finished.
Each leg's evidence is the `bazel-bep-<job>-<unit>-<leg>` artifact that `.github/actions/bazel-test` uploads: its `targets.txt`, `provenance.json`, the BEP file and each target's native report.
The evaluator reads each from a directory of that artifact's name, and refuses a planned leg that has none, so one artifact never proves two planned legs.
How the action downloads them, and why one planned leg downloads by name, is the comment above `.github/actions/ci-unit-result/action.yml#download-leg`.
`provenance.json` records the producing job, unit and leg, the GitHub head, run id and run attempt.
The evaluator compares that identity with the expected job, unit, leg, head, run and attempt, and refuses evidence from another head, run or attempt.
A leg's provenance names the attempt that produced it, so re-running only a unit proof's consumer refuses an earlier attempt's artifact.
For the component proof, re-run `envoy-infra-build-share` together with `unit envoy-infra-build/component-inputs`, or the whole run.
A successful whole-unit leg with an empty `targets.txt` and no BEP contributes no targets.
An empty non-whole leg, an empty leg with BEP, or a unit whose legs are all empty cannot prove a unit.
A target's result counts as the same pass whether Bazel executed it or reused it, and the result keeps which.

For each required target, the evaluator reads that target's own native report: rules_go's `test.xml` or Playwright's `test.outputs/playwright-report.json`.
Bazel writes a `test.xml` for every result, so the evaluator reads the Playwright report when both reports are listed.
A target with neither report is refused.
A Playwright case's name is the report's suite titles and the spec's title joined with ` > `, the same spelling `tools/bazelci/cmd/bazel-cache/playwright.go` uses.
A row counts as passed when it holds at least one test and every test/project has `expectedStatus` equal to `passed`, aggregate `status` of `expected` or `flaky`, and a nonempty `results` array whose final attempt has actual `status` equal to `passed`.
A failed attempt followed by a passing retry remains supported.
Every declared case must be reported passed, and a required target planned but omitted from execution is refused.

The component proof's guarantee is its case list in `.github/ci/stable-proofs.json`: every required case must pass, so a test-name filter can drop only tests outside the list.
Its command-line check closes only the filter spellings it names.
They are `--test_filter`, a `--test_arg` whose flag is `test.run` or `test.skip` after its leading dashes, and a `--test_env` of `TESTBRIDGE_TEST_ONLY` alone or with a nonempty value, which rules_go's wrapper turns into `-test.run`.
A go_test's `args` attribute, where `bazel/go/defs.bzl#go_test_part` passes `-test.run` or `-test.skip`, never reaches the command line, so that check cannot see it.
The component proof also refuses `PRODUCTION_RENDER_OUT` because that setting skips the golden comparison.

Further logical-unit aggregation uses the same evaluator's `plan --unit <caller>/<unit>` and `evaluate --unit <caller>/<unit>` interface.
The composite action exposes it through `unit: <caller>/<unit>`.
Provide the selector answer with `--changes` and `--reached`, and execution artifacts with `--evidence`.
Provide the result of the unit's producing job, `needs.<job>.result`, with `--result`, the action's `result` input.
Provide the expected GitHub head with `--head`; `--run-id` and `--run-attempt` name the run and attempt, defaulting to `GITHUB_RUN_ID` and `GITHUB_RUN_ATTEMPT`.
This interface evaluates every selected leg without adding the named proofs' command or assertion requirements.
The generic `--unit` aggregate reads no declarations, so a missing or invalid declarations file does not affect it.
It proves test units only: each nonempty leg must contain a successful Bazel `test` invocation, not a `build` invocation.
The action's `state` output reports the plan state in plan mode and the evaluation state in evaluate mode.
Evaluate mode succeeds only for `proven`.

What a result does not prove: a neighbouring unit, `ci-ok`, a physical share and a skipped check each prove neither name.
A new test of the component's packages is outside the proof until its name is added to the appropriate target of `.github/ci/stable-proofs.json#component-inputs`.
A listed test or subtest that is renamed or removed fails the proof, and so `ci-ok`, in each run that selects both targets, until its entry there is changed.
A change to the test files of only one of the two packages selects only that package's target, so the change's own run skips the proof and can pass, and the failure comes in the next run that selects both: a later pull request's or merge group's, or the daily scheduled run, which selects every job whole.
The refusal names the list and its file.

## The two-build job builds the previous release and runs both halves against

The two-build job builds the previous release and runs both halves against it (the Go
suite and the cross-build browser spec), which is the longest run of them all, so it is
gated like the other slow suites.

## The two-build job's Go step alone, behind a gate of its own

The two-build job's Go step alone, behind a gate of its own (ci-job-dispatch-two-builds.yaml
says why). The dispatch_two_builds output decides whether the job runs at all, the lane term with
it, so this one carries only the every-job term.

## Why the tool fallback proof carries no label term

The second source of every tool install, proved by driving it: no label term, so the
proof comes back on every change that selects it. It selects the arm64 half of that
proof too, which drives the same action over the same manifest through the same helper
and so reads the same files.

## The selector's own verdict for every output, before the label term

`bazel_units` is the selector's own answer before the label terms
(`(!steps.event.outputs.pull_request || contains(fromJSON(steps.event.outputs.labels), 'lane:<output>'))`)
rewrite the outputs the slow suites run behind. On a pull request without that label each of those
is `false` whether Bazel reached its targets or not, so a reader of the boolean outputs alone
cannot tell "Bazel did not reach it" from "the label is absent"; with `bazel_units` beside them
ci-ok's report tells the two apart and says which (`.github/scripts/ci-ok.jq#selection`). No gate
of ci.yaml reads it, but the called workflows' jobs and steps gate on their units in it, and it
needs no plumbing of its own: `toJSON(needs.changes)` carries every output of
`changes`, so the ci-ok job, `ci-ok-report.sh`, and every called workflow already have it.

A job a pull request held back did not run at this head, and ci-ok passes over its skip, so
ci-ok.sh names it once more after its verdict, pass or fail, on a line of its own, naming the
`lane:<output>` label that runs it on a pull request
(.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request). The download-retry
job gets no such line: its output is `'true'` only in a run started by hand with
`download-retry=true`, so no pull request holds it back, and its skip reads `only a run started by
hand with download-retry=true selects it` (`.github/scripts/ci-ok.jq#hand_run`). The same lines
go to the ci-ok job's summary, apart from the jobs that ran and passed, and all of them to one
notice annotation, which GitHub shows on the pull request's checks beside ci-ok, so a green ci-ok
on a pull request without the label is not read as those jobs passing, whether its reader opens
the run or only the pull request. The notice is written inside the verdict step, so a run
cancelled before that step ends carries none, as it carries no verdict. A run that held nothing
back writes no summary and no notice.

## What a dispatched run diffs

On a dispatched run of a branch other than `refs/heads/main`, the base step runs
`.github/scripts/edited-migrations-base.sh` with the dispatch's `migration-base` input as
`MIGRATION_BASE`. A dispatch that names `migration-base` compares with that commit; one that names
none compares with the branch's merge base with main, which the script finds.
`bazel/bazel-select.sh plan` hands that base and `github.sha` to `bazel/affected.sh <base> <head>`
(bazel-diff). Using the commit SHA rather than the branch name ensures a later push to the branch
does not change what this run selects. On a run that selects every job (`every-job`, main, tag,
schedule) or `two-builds-previous`, the Bazel query is skipped altogether.

## Why the lint job holds each of its scopes

The ci-ok-report step is the whole of this job's GitHub writing but one: it posts a failing ci-ok
with `checks: write` and names the run's jobs in it with `actions: read`. The quality report is
the one: its post step uses `checks: write` for the `quality-report` check run, and its report
step reads this job's own record with `actions: read`, for the queue wait its busy limit tests
(.github/ci-notes/ci.md#the-quality-report-in-the-lint-job). `contents: read` is the checkout's.
The daemon API contract check reads no pull request: on a pull request and on a dispatch that
selects as one the job's base-fetch step, and on a merge group its step "Find main's commit under
this merge group", fetch its base from origin with git, as the check's lazy blob reads do, with no
token. The pull request's text is the `pr-title` job's, which declares the scopes its own routes
read.

## The census of file classes and the ShellCheck error gate

The root .gitattributes gives every tracked path one value of the attribute `quality-class`: its
class. Git, not a program of this repository, decides a path's class: `git check-attr` and the
pathspec `:(attr:quality-class=NAME)` read the file, and the last line of it that matches a path
sets that path's value, so each path has exactly one. tools/quality/internal/census/classes.go
holds the table of classes: for each, the tools of the quality report that read its files, or the
reason no tool reads them.

Four fallback lines class a file by its directory: a file in a `bin/` directory or under
packages/daemon/docker/ is `shell`, a file under packages/dispatch/e2e/ is `text`, and one under
bazel/ is `config`. Every line of a file kind comes after them, so a file whose kind a line names takes that kind's class. A
file of a kind no line names, under one of those directories, keeps the fallback's class: under
packages/daemon/docker/ that is `shell`, which ShellCheck then reads. So a new kind of file there
needs its own line.

The lint job's step "Check every tracked path has a quality class" refuses a path with no class
value and names it: `git ls-files ':(attr:!quality-class)' ':(attr:-quality-class)'
':(attr:quality-class)'` lists each path whose attribute is unspecified, unset (a line
`x -quality-class`) or set with no value (a bare `quality-class`). The ShellCheck gate below reads
the `shell` class, and a shell file with no class is one it would never read. The step also
refuses a tracked .gitattributes outside the root: one could move files into or out of `shell`
where the gate's sweep trigger, which watches the root file alone, cannot see it. A value the
table does not hold passes that step, since the path has a value, and fails the quality report's
check instead (`tools/quality/internal/census/census.go#Check` counts it, `set` and `unset`
among them, as unknown). To add a class, add its line to .gitattributes and its row to
classes.go: the census package's tests TestRootGitattributesUsesOnlyKnownClassesAndEveryClass
and TestRootGitattributesSetsEveryClassByValue hold the two to each other.

The lint job's step "Check the daemon API contract: no numbered entry is added or renumbered, an
entry and its fixture stay, and no file commits a number; then every shell file the change adds or
edits with ShellCheck at error severity" runs the daemon API contract check when `JOB_STATUS` is
`success` and then runs ShellCheck 0.11.0, the one the actionlint image of .github/ci-images.yaml
carries, with `--norc --severity=error` over the `shell`-class files that a pull request or a
merge group adds or changes: `git diff --no-renames --diff-filter=d` from the base commit to the
checked-out commit, through the pathspec `:(attr:quality-class=shell)`. The ShellCheck half is
written inline, with Git and that image alone, so it adds no script, no harness and no gate file,
and it fetches nothing: on a pull request and on a dispatch that selects as one the synchronous
base-fetch step before the pool has already fetched `BASE` (together with the base commits the
contract check and the quality report read, in one depth-1 fetch), and on a merge group the job's
step "Find main's commit under this merge group" has found and fetched it, so no pooled command
fetches with a depth. When the change
edits .gitattributes or .github/workflows/ci-job-lint.yaml, it reads every `shell`-class file
instead, because a reclassified file or a new ShellCheck then reaches files the diff does not list.
`--norc` and no `-x` make the result for each file depend on that file alone, so once main holds
no error, the changed files are the whole set that can hold a new one. On a pull request the base
is `pull_request.base.sha`, which can be older than the merge ref's first parent: that only adds
files to the set, never removes one. On a merge group it is main's commit under the group, which
that step found with edited-migrations-base.sh for the daemon API contract check too, so both
checks measure the group from one commit and the group checks the files of every entry ahead of it
(#the-commit-a-change-is-measured-against). That step runs under `!cancelled()`, as this one does,
so an earlier failure does not skip it; where it found no commit it failed, and ShellCheck refuses
rather than fetch. On a dispatch that selects as a pull request the base is the commit the changes
job found. The census is a pooled command of its own and cannot stop ShellCheck;
ShellCheck runs after the contract check whatever its result; and `!cancelled()` lets the step
queue them after an earlier plain step failed (the bun.lock check, the base step or the base
fetch). The combined command exits 1 if either half failed. When the `shell` class lists no
tracked file, ShellCheck prints UNKNOWN and fails: an edit of .gitattributes that leaves the class
empty passes the census step, since every path still has a value, and would leave this check
nothing to read and a pass. A typo in one pattern that leaves the class non-empty is the quality
report's to show, as an unknown class value. A dispatched run of main skips this step, the base
step and the base-fetch step before it
(`.github/workflows/ci-job-lint.yaml#check-daemon-api-contract.sh`): the change has merged, and no
base is there to compare with.

Each container runs one ShellCheck process per file, with `--` before the file's name, and 1 CPU.
One ShellCheck process holds the memory of every file it read, so a process over many files grows
past what the runner holds and is killed with no finding printed. A process per file holds only
that file, but the largest shell files still need more than a share of the runner: each of the
two largest takes gigabytes alone, one of them more than 4 GiB. So a file of 400 KiB or more runs
alone, one after another, capped at the runner's available memory less 1 GiB (4 GiB at least),
and every other file runs 32 to a container, capped at 4 GiB with no swap, as many at once as the
available memory holds in 4 GiB parts, at least one and no more than the CPUs. The caps keep one
file that grows past them from taking the runner's memory: the kernel kills that file's
ShellCheck alone, and the loop prints an error naming the file and the status. A file with a
finding prints it in gcc form, and its status 1 needs no other line. A container that ends
non-zero makes xargs exit 123, as does a `docker run` that cannot start its container (status
125); xargs exits 125 when a run is killed and 127 when it cannot start docker at all; each fails
the step. With no changed `shell` file, xargs runs nothing and the step exits 0.

## The quality report in the lint job

The lint job also builds tools/quality/cmd/quality and runs `quality report`: for each
of eight standard linters (golangci-lint, tsc, dependency-cruiser, Knip, ShellCheck, sqruff, ryl
and markdownlint), the findings the change adds, removes and keeps, read on the merge commit's
first parent (the base) and on the merge commit (the head), with the head's tool versions and the
base's configuration files. A tool runs only when the change touches a file of a class it reads
(tools/quality/internal/census/classes.go), so with no such file the report installs nothing.
The job summary holds the table and the findings, the artifact `quality-report` holds
report.json for 30 days, and a step posts the check run `quality-report` on the pull request's
head.
The report writes summary.md, the job summary, within 1,000,000 bytes, and check-summary.md within 65,000 bytes: GitHub refuses a check run's summary longer than 65,535 characters.
Both come from `tools/quality/internal/report/report.go#Summaries`: one past its budget stops at a whole line, closes an open details block, and after a blank line, outside the table, says that it stops there and how many rows of the tool table and findings it left out; report.json keeps every row and finding.
.github/scripts/post-check-run.sh cuts any summary it posts at 65,000 characters, a cut that changes nothing for check-summary.md, which the report keeps within 65,000 bytes.
On a dispatch that selects as a pull request (#a-dispatch-that-selects-as-a-pull-request), whose head is no merge commit, the report reads the base the changes job found, and no check is posted, since that step reads the pull request's head.

The steps run in the lint job, which every pull-request run already starts, and not in a job of
their own: a job of its own would add one runner allocation and one queue wait to every non-draft
push, and the shared runner pool is full at its busiest hours; it would repeat the checkout and
setup this job has already done; and it would hold the daemon's read of the head's checks open
while it ran (`packages/daemon/internal/daemon/merge_state_query.go#headChecks` waits on every
running check run).

The build and report steps run on `pull_request` alone, never on a merge group or a dispatch, so
the merge queue runs none of it. The build step runs synchronously after the Go-using checks are
queued, while the job's pool works, and the report runs in a second harness pool of its own
(`$RUNNER_TEMP/harness-pool/quality`, bounded by `--minutes 15` beside the report's own deadline
of 14 minutes) with its own wait step after the job pool's wait; the build, worktree
(`quality-head`, .github/ci-notes/ci-job-lint.md#why-the-quality-report-reads-a-worktree-of-head),
queuing, quality-wait and cancelled-job steps each carry `continue-on-error`, so the report
overlaps the required checks while a finding, a tool that cannot read its input or a hang never
fails lint, and ci-ok never depends on the report. The deadline starts with the report, so it
covers the git reads, the base worktree's checkout (the base commit itself is already in the
checkout from the job's base-fetch step, and a partial clone fetches each base blob then) and the
queue read as well as the tools.
The report passes `--job-timeout` the job's own limit (`JOB_TIMEOUT_MINUTES`), and ends earlier
where that limit, counted from the job's start, leaves less than 3 minutes for the upload, the
check and the job's end; the summary names such a deadline, and with no time left each selected
tool's row is FAILED, naming the job's limit.
The narrowed deadline also cancels later uncached Git reads for classes and configuration files; already memoized answers need no Git process.
If a class read during selection or finding filtering, or a configuration read, fails after that context ends, its FAILED row names the report context's cause rather than Git's wrapper error.
Other failures of those reads keep their original error text.

On Linux, each context-bounded adapter, Git and artifact-reader command starts in its own session.
SIGINT and SIGTERM cancel the CLI's root context, run the same command cleanup and make the CLI exit non-zero; Unix also handles SIGHUP unless it was already ignored, preserving nohup behavior.
Plan 9 uses its native interrupt note instead of numbered signals.
SIGKILL cannot invoke graceful cleanup.
On Linux, cancellation reads `/proc` and sends SIGKILL to every live member of that command's session, including descendants in other process groups, without signalling sibling tool sessions.
It rescans at 10 ms intervals for up to 3 seconds, ending only after a scan finds no live member or the bound expires.
Zombies and dead tasks have already exited; their parents, not the quality command, own reaping them.
An unreadable session or a session not observed empty within the bound is a cleanup error, never successful complete output.
The command helper logs incomplete cleanup before returning, so a row that names the report context's cause does not discard that diagnostic.
Other Unix platforms start commands in isolated process groups and kill and check those groups instead; this fallback cannot reach a descendant in another group or distinguish unreaped zombies from live members.
Non-Unix platforms retain direct-child cancellation without session or process-group isolation; descendants are not cleaned up there.
Adapters keep regular-file stdout and stderr capture.
Git and artifact reads keep pipes, with a one-second `os/exec` pipe-copy limit so a descendant that left the session cannot hold the read open indefinitely.
The 3-second cleanup bound allows a large session to exit after SIGKILL; together with the pipe limit it stays below the tool runner's 10-second abandonment grace.
Each ShellCheck and sqruff container runs under a random name of its own, and after cancellation the adapter removes only that container and its anonymous volumes by that name with `docker rm -f -v`, since killing the Docker client alone cannot stop a daemon-owned container; a create the daemon handles after that request leaves a created container that never started.
Cancellation first joins the original Docker client's command cleanup; the removal request then uses the time remaining until five seconds after cancellation is observed, not a fresh five seconds after client cleanup.
The removal client's existing three-second session cleanup and one-second pipe wait bring the configured waits to nine seconds, below the ten-second abandonment grace; this accounting does not prove daemon completion, and an expired removal request remains an error.
Removal failures are joined with the original cancellation error and logged separately from the row's cancellation cause.

Outside CI, normal deferred Git worktree removals can finish beyond 3 seconds while the report's context remains live.
The report's 14-minute deadline, any earlier job deadline or root cancellation (including SIGINT, SIGTERM and non-ignored Unix SIGHUP) starts one shared 3-second removal grace; teardown that starts after cancellation gets that same grace.
At its end, an unfinished removal uses the existing 3-second session cleanup and one-second pipe-copy wait, for a 7-second external-cleanup budget counted from cancellation (or teardown's start if already cancelled).
Later removals reuse the same context rather than starting another grace.
Removal failures are logged and the remaining local cleanup continues.

The job's start is the `started_at` of the record the queue read reads; when that read fails, the report looks for a Runner.Worker process among its
parents in /proc, as `.github/scripts/gh-read.sh#_gh_read_deadline` does
(`tools/quality/internal/busy/busy.go#WorkerStart`), which finds none once the queuing step has
ended and the pooled process is no longer a child of that step's shell. With neither, nothing
keeps the report inside the job's limit, so it sheds the whole-tree tools, as the busy limit below
does, and says why. The token the step passes reaches the queue read alone: the report takes
`GH_TOKEN` out of its environment before it starts a tool, git or docker. On a runner
(`GITHUB_ACTIONS=true`) the report leaves its worktrees and files for GitHub to discard, except for
the tsc twins described below, which the adapter removes before returning.
No cleanup runs between the summary and its 15-minute bound. The report's verdict
is the check run
`quality-report`, posted complete through .github/scripts/post-check-run.sh, which no ruleset
requires. It is failure when a tool could not read its input, ran past its deadline or was not at
its pin (a FAILED row), or when a path has no class or one the table does not hold.
The FAILED row of a side that a deadline ended names the report's deadline once the report's deadline has passed, and the side's own (`did not end within 6m0s`) otherwise.
Where a deadline stopped a command, the row names that command and its directory (`tools/quality/internal/tools/exec.go#ended`) when the tool returns within the wait that follows the deadline: up to 75 s after a side's own deadline, and up to 10 s after the report's.
The row retains the last 20 lines available from standard error and, when non-empty, standard output.
A failed check is read by Legion's daemon, which wakes the pull request's roles on "`<head>` failed
quality-report", so a role sees a tool that could not read the change as it sees any failed
check. It is neutral when a row is PARTIAL and none is FAILED: the tool ran, and the change holds
files it did not read (a TypeScript or JavaScript file in no tsc program, a Go file that the
default build tags leave out); the row keeps the counts of what it read, and the summary names
each file it did not, so the row is neither clean nor failed. golangci-lint loads packages under
the default build tags, so the report first asks go list which packages of the change those tags
load (`tools/quality/internal/tools/golangci.go#golangciInventory`), and runs go list and the
linter alike with the caller's `GOFLAGS` cleared. The linter exits 7 on a package whose every Go
file a build constraint leaves out, so the report leaves such a package out of the linter's
packages and names its changed files with the rest, also where a changed go.mod, go.sum, go.work
or go.work.sum selects the whole module. A side left with no package to lint while it holds
changed files is FAILED, and so is one with a package or a dependency that go list cannot load, or
one the linter cannot type-check. GitHub and the daemon count neutral as passed. Otherwise it is
success. A new finding never fails it. The report writes the
conclusion into `conclusion` beside check-summary.md, and the post step (after the quality pool's
wait) posts failure when the file is missing, as it is when the 15-minute bound ended the report.
Before reading the change, the report writes "The report did not finish." into both summary files, so an early failure or unfinished report still supplies the check summary.
A fork's read-only token cannot post a check run, so the post step skips a fork's pull request; its job summary still holds the report.

The quality report reads the guide checker and its tests through
`scripts/tsconfig.guide-layout.json`.
The guide layout step in `tooling-checks` still runs the tests with Bun.

The tools module's unit tests run in the text-checks job and block like any test; the ones that
need a real linter skip there (no step sets QUALITY_REQUIRE_TOOLS), since the report's own run on
every pull request reads the real tools.

The TypeScript adapter (`tools/quality/internal/tools/tsc.go#Run`) checks each side again at a
fresh sibling root with the same head compiler.
The snapshot (`tools/quality/internal/tools/tsc_identity.go#tscSnapshot`) copies the prepared
filesystem, including dirty, untracked and generated inputs and relative workspace links, but
omits `.git` and `.jj` administration.
It reuses the installed dependencies without another install.
The copy is a POSIX `cp -R -P -p`, which copies each symbolic link as a link with its text and
keeps mode and times; it makes no hard link that compiler writes
could follow back into the original.
Both roots run the same clean, declaration build and checks within the side's six-minute bound,
without increasing its four-process limit.
Their final cleans and twin removal share one independent minute
(`tools/quality/internal/tools/tsc.go#tscCleanTimeout`).
The declaration clean deletes files and compiles nothing, which takes seconds, so one minute is
ample.
The checks report their reached files with `--listFiles`, and the row compares their paths and
SHA-256 digests before pairing diagnostics and deduplicating them.
Only a root that changes to the corresponding twin root in that same-side output becomes
relative; literal and property values that contain the original root stay verbatim.
The compiler's own string escaping supplies the candidate path forms, and `--noErrorTruncation`
prevents ordinary type-message shortening from depending on root length.
A snapshot failure, changed input or unexplained diagnostic difference fails the row with its
cause rather than dropping a diagnostic or guessing its identity.

The report sheds the four tools that read a whole tree (golangci-lint, tsc, dependency-cruiser and
Knip) when the lint job waited more than 5 minutes for its runner, which it reads from its own
job's record, and says so in their rows. The repository variable `QUALITY_REPORT=off` (Settings,
Secrets and variables, Actions, Variables) turns the build and the report off at once, without a
commit; deleting the variable turns them on again.

## Dispatch reaches Envoy through public packages

The lint job's step "Dispatch reaches Envoy through public packages" runs from `packages/envoy` with the configuration `packages/envoy/.golangci-boundaries.yml`.
Its fixed `dispatch-reaches-envoy-through-public-packages` depguard rule refuses an import of a package under `packages/envoy/internal` in Dispatch's server (`internal/dispatch` and `cmd/dispatch`, not `cmd/dispatch-seed`) that is neither Dispatch's own nor on the file's allow list.
Its `forbidigo` rule refuses a use of the bus client's raw NATS handles there: the methods `JS` and `Connection` and the field `Conn` of `bus.Client`, which return the connection or the JetStream context, and its methods `AddReconnectHook` and `ConfirmMarkedBy`, which hand the connection to the callback they take.
Generated `dispatch-module-order-*` depguard rules refuse imports that violate the module order declared by the notes under `.dispatch/architecture/`.
The configuration checks generated Go files too (`linters.exclusions.generated: disable`), because modules hold generated files such as `dispatchwire/events`.
No rule reads a test file.
The step has no `continue-on-error`, so a new denied import or raw handle fails the lint job, and with it `ci-ok`, on the pull request and in the merge group.
For the fixed Envoy-boundary rules, a file that still has a denied import or handle is excluded by its path and by a `text:` that names only the packages it imports or the handles it uses, one rule per linter, with a comment naming the issue that removes them: a new denied import or a new raw handle in that file still fails the step, and the pull request that removes one takes it out of that text and deletes the exclusion with the last one.
For the module-order rules, exclusions are generated from `cmd/dispatch-modules/baseline.txt`.
The root `.golangci.yml` stays the quality report's, which blocks nothing (`.github/ci-notes/ci.md#the-quality-report-in-the-lint-job`), so the boundary step changes none of the report's counts.

Each rule names its own files in the configuration, not through the step's package patterns alone, so a rule keeps to its files whatever the step loads.
`dispatch-reaches-envoy-through-public-packages` has a `files` list: the files under `internal/dispatch` and `cmd/dispatch`, less `$test`.
Each generated module-order rule names its module's claimed paths, less any more specific claim of another module, and less `$test`.
`forbidigo` has no list of files, so two exclusion rules, each matching that rule's own message, set its files: one drops its findings outside `internal/dispatch/` and `cmd/dispatch/` (`path-except`), and the other drops those in a `_test.go` file (`path`).
Another `forbidigo` rule, with a message of its own, keeps its own files.
The configuration sets `run.tests` to false, which keeps the step from loading and type-checking the test files while no rule reads them; a rule set that reads test files turns it on, and these rules leave the test files out by their own file lists either way.
While `run.tests` is false, the `path` scope rule matches no finding (and `path-except` matches none where no package outside Dispatch's server uses a forbidden handle), so golangci-lint's warning that such a scope rule is unused names no stale exclusion.

The step reads golangci-lint's release from `tools/quality/internal/tools/golangci.go#GolangciVersion`, the same pin the quality report installs, so the repository keeps one pin, and fails with an `::error` on that file when the pin is absent.
It reads `go env GOVERSION` in a private staging directory outside the repository, with `GOBIN` set there, `GOWORK=off` and `GOFLAGS=`.
An empty result reaches the explicit `::error` guard even when `go env` fails, before the step constructs a cache key or installs anything.
It uses `$RUNNER_TEMP/quality-cache/golangci-lint-<version>-<goversion>`, the report's release and Go toolchain key (`tools/quality/internal/tools/golangci.go#golangciInstall`).
It runs `go install` with the same staging directory and Go settings on every run of the step.
`go install` of a package at a version builds it with the Go `setup-go` installed, in module mode outside the workspace, so it reads no file of this repository.
The step removes the old directory at that key and renames the completed staging directory into place, so no partial binary appears there.
The report reuses this compatible binary through its default cache (`tools/quality/internal/run/env.go#DefaultCache`) and installs it only where no binary is there, without a release-only fallback, so a pull-request run builds golangci-lint once.

Next, the step runs `../../.github/scripts/dispatch-modules-mode.sh`, which prints the check it chooses and why, and then three commands from `packages/envoy`: `go run ./cmd/dispatch-modules check` or `check --exact`, `go run ./cmd/dispatch-modules prove --golangci-lint "$golangci"`, and the installed `golangci-lint` with `-c .golangci-boundaries.yml` over the patterns that `go run ./cmd/dispatch-modules patterns` prints.
It records each of those commands' statuses and fails at its end when any failed, so one run shows every failure; where `patterns` fails or prints nothing, the step prints an `::error` and does not run the lint.
A failure of the version read, the install or the mode script fails the step before those commands run.

Each Dispatch Go package belongs to one module note, `.dispatch/architecture/dispatch-<module>.md`: the most specific claim of the note's `paths`, or of a note under it, holds the package, and the note's `depends_on` names the modules that its packages may import, directly or through their own `depends_on`.
`go run ./cmd/dispatch-modules write` writes the module-order rules and an exclusion for each line of `cmd/dispatch-modules/baseline.txt` between the markers of `.golangci-boundaries.yml`, writes `internal/dispatch/tables/lint-packages.txt` whole, and rewrites the baseline with its lines sorted.
`check` writes nothing.
It fails on the notes' order problems, on a Go file that does not parse, on a Go file under `internal/dispatch`, a `cmd/dispatch*` or `dispatchwire` that no module holds, where the committed list and `write`'s cover different packages that the lint must load, where the committed sections decide a file otherwise than `write`'s rules and exclusions, and on a refused import that no line of the baseline holds.
It warns, and its status stays, on what a move leaves and the next `write` drops: a pattern of the list that covers no package that the lint must load, and a line of the baseline that no import needs.
`check --exact` also fails where a byte of a generated section, of the list or of the sorted baseline differs from `write`'s.
`prove` plants the proof's rows, each a fixture package of one import (an import for each ordered pair of modules, each nest of claims and each fixed rule among them), in two scratch trees copied from the notes and the tracked files of `packages/envoy`, makes each tree's rules with `write`'s code, checks with `go list` that each planted file loads, runs the given `golangci-lint` over the fixture packages, and fails where a reported refusal differs from the one its row expects.
It refuses a `golangci-lint` of another release than `GolangciVersion`, and takes both the stock version string and a custom-gcl build's, so the proof runs the linter that the lint runs.
The lint runs over the patterns of the list that cover a package: for a pattern whose directory a move left absent, `go list` gives an error package, which golangci-lint would report as a load error.

The mode script chooses the check by the event and by the diff from the first parent of the commit the run checked out, which on a pull request is GitHub's merge commit, whose first parent is the base:

| Event | The change | The check |
| --- | --- | --- |
| `pull_request` | a move: it adds a file `tools/moves/registry/<id>/manifest.json`, and the head holds `tools/moves/registry/registry_test.go` | `check` |
| `pull_request` | no move, and it changes `packages/envoy/.golangci-boundaries.yml` or `packages/envoy/internal/dispatch/tables/lint-packages.txt` | `check --exact` |
| `pull_request` | no move, and it changes neither | `check` |
| `merge_group` and every other event | any | `check` |

A move's map renames the generated entries and runs no `write`, so a move's head is held to the decisions, and a head that changes an output is held to the bytes.
A manifest's name alone makes no move: `tools/moves/registry/registry_test.go#TestRegistryMoves`, which the text-checks job runs, holds each registry directory that a head adds to its map applied to the merge base, and without that test an ordinary pull request could add a manifest to skip `check --exact`.
On a pull request the script fetches the first parent with `.github/scripts/fetch-depth-if-shallow.sh --depth=2`, as `.github/scripts/edited-migrations-base.sh` does, and fails with an `::error` when it cannot read that commit, rather than fall back to `check`.
`.github/scripts/dispatch-modules-mode.test.sh`, the test job's target `//.github/scripts:dispatch_modules_mode_test`, holds each row in fixture repositories cloned one commit deep, as `actions/checkout` leaves a run's tree.

To change a module note or the baseline, edit it, run `go run ./cmd/dispatch-modules write` from `packages/envoy`, and commit each file it changed, rather than edit the generated sections of `.golangci-boundaries.yml` or the list by hand.
A pull request that adds a Dispatch package or any `*test` package anywhere in `packages/envoy`, or renames one outside a move's map, runs `write` too, since `check` names the package, with `write` as the remedy, until it does: the test-support rule denies each package of test support in `packages/envoy`, whether a module holds it or not.
Where a change keeps an import that a rule refuses, it adds a line for the import to `cmd/dispatch-modules/baseline.txt` and runs `write`: the line is `<importing package> <imported package> <rule> <issue key>`, with the importing package as its path under `packages/envoy`, the imported package as its path under `packages/envoy` where it is a package of this Go module and as its import path where it is not (such as `github.com/jackc/pgx/v5`, which `lib`'s order rule refuses), and the key of the issue that removes the import.
The change that removes the import deletes its line and runs `write` again.

A move's pull request holds one move map and the tree that its carry makes from it (`tools/moves/README.md`), and runs no `write`.
A `file_rename` of a package's directory needs no preparation where its map lists the module notes and the three outputs in `non_go_targets` and the package's path under `packages/envoy` in `symbols` (`tools/moves/README.md`, "The map"): each entry of the outputs is one exact entry, which the rename substitutes with the package.
Where a claim of a directory above the package holds it and the destination is outside that directory, a preparation pull request, which is no move, first adds to the module's note a claim of the package's own path at the base and runs `write`, so the list holds the package's own pattern for the rename to substitute.
A `go_decl_extract` into a new package needs a preparation that makes the package, one file with its package clause under a path that its module claims, adds a baseline line for each import that the carry adds and a rule refuses, and runs `write`.
A move puts each package under a path that its own module claims, or that no module claims, and keeps the set of rules that apply to it; `check` names each rule that differs.
The one exception is a rename inside the claim of another module that already held the package's directory at the base, which carries the package's own claim.
Where a map left bytes other than `write`'s, the next pull request that changes an output runs `write` and commits each file it changed, the baseline among them, and a pull request that changes neither output runs `check` and passes.

It is a step of the lint job, not a job of its own.
A lint check runs on every pull request and in every merge group whatever its job's time (`.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue`), and the lint job already runs on both with Go set up, so the step adds no job, no runner allocation and no queue wait, and repeats no checkout or setup.
It runs under the notices step's condition: when the changes job's `go_notices` output is true, which the first job answers from the targets of lint's go-notices unit (below), or when `changes` did not succeed.
It runs after the go-notices restore, since its go commands write the module cache that restore names (`.github/ci-notes/ci.md#a-cache-restore-comes-before-every-step-that-can-write-a-path-it-names`), and so reads the modules that entry holds, those the release builds of this same module use among them, rather than downloading them.
The entry holds no golangci-lint: `ci-caches.yaml`'s notices job, which fills it, neither installs nor runs golangci-lint, so each run builds it.

Its reads are a target of their own, `//.github/ci/jobs:lint_boundary_steps`, one of the three targets of lint's go-notices unit (`.github/workflows/ci-job-lint.yaml#BAZEL_TARGETS`), so the first job answers `go_notices` true when Bazel reaches it.
The target's `data` is the one list of what the step reads: each input of the step's commands that can change a refusal or a check's result.
`check` reads every non-test Go file of the `packages/envoy` module, whatever its build constraint, so the target holds the `go_files` of the module's packages (`//packages/envoy:go_tree`, which `bazel/tree-aggregates.sh` writes), not the sources of its Go libraries: `bazel/go/defs.bzl` says why the two differ.
`bazel/tree-aggregates.sh` holds each aggregate to the packages under its directory, so a package added there fails the tree-aggregates-complete case of `.github/scripts/ci-bazel-jobs.test.sh` until the script writes it in, and then reaches the target: a package added anywhere in the module changes what `check` decides, since the test-support rule denies each package of test support there.
The target holds no move map: a map changes no refusal, the mode script reads one only to choose `check` over `check --exact` for a change to an output, which the target holds, and a move's Go files are in the target.
A change to any file the target holds selects the step, a change to a test file under Dispatch's server too, though `run.tests` false keeps the step from reading tests; the Go test jobs, whose targets hold the test files, check that a package with a changed test file still loads.
The cost of the shared output: such a change also runs the notices step and the release-path check, as a change to their targets runs the boundary step.

## Why every Biome step prints every warning and error

Every step that runs Biome over a tree links here, and each but lint's whole-tree check carries
`--diagnostic-level=warn --max-diagnostics=none`. Biome prints 20 diagnostics by default, and
infos count among the 20, so the error that fails a step can be one it does not print. #5195's
lint run
(https://github.com/cybermonklabs/legion/actions/runs/45179104499/job/137708378563) printed 20
infos, then `Diagnostics not shown: 17.` and `Found 1 error.`: the error, a formatting error in
packages/envoy/internal/dispatch/api/testdata/visual-shot-reads.json, was among the 17, and the
log did not name it.

`--max-diagnostics=none` removes the limit. `--diagnostic-level=warn` leaves out the infos, and
an info fails no step: of Biome's flags, only `--error-on-warnings` makes a diagnostic below an
error fail, and it makes warnings fail, not infos. The level must not go above `warn`. Biome
counts only the diagnostics the level keeps, so with `--diagnostic-level=error
--error-on-warnings` a tree whose one fault is a warning exits 0, where the step without the
level exits 1.

Lint's whole-tree check runs .github/scripts/check-biome-tree.sh, which passes
`--max-diagnostics=none` and no `--error-on-warnings`. Biome does not read a file of its
`files.maxSize` or more and says so in one diagnostic, a warning from Biome 2.4.12 (an info
before), while it exits 0; the script fails naming each such file from that diagnostic, whatever
its severity mark. `--files-max-size` would not stand in for it: it does not change the limit of a
nested biome.json that sets none (packages/claude-envoy's), which stays at Biome's default of
1 MiB. With the mark read as one exact letter, the pinned Biome's `!` made the script blind to
every skipped file: .github/scripts/check-biome-tree.test.sh's size cases are what failed.

## Why Biome is pinned

Every package.json that names `@biomejs/biome` names it as `2.5.15` exactly, so bun.lock holds one
Biome and no install moves it. These facts set the pin, and a move of it reads each again.

- 2.4.x has a race in the workspace's file sources (biomejs/biome#10268, fixed by #10774 in
  2.5.2). `insert_source` takes a file source's index from `boxcar::Vec::iter().position()`, which
  skips slots other threads are still writing and so counts a wrong index; the lookup that follows
  finds nothing. A scan that indexes the three biome.json files at once then fails with "The file
  …/biome.json does not exist in the workspace" and "the configuration resulted in errors": 1 of
  3,841 Biome steps in 1,000 CI runs (tooling-checks, run 45831764910), and 33 of 1,339,721 runs of
  that step's command on a tree of only the configs at 2.4.11, against 0 of 1,339,711 at 2.5.15.
  The same miss on any other file the scanner indexes is a warning the scanner drops unless
  `--verbose`, so that file leaves the module graph for the run, and `noImportCycles` and
  `noFloatingPromises` read less than the tree: two tsconfig.json files did so in one of 336,000
  runs with `--verbose`.
- 2.5.2 to 2.5.4 can deadlock when a type-aware rule is on (#10931, fixed in 2.5.5), and
  `noFloatingPromises` is one.
- From 2.5.14 Biome stops type inference at 200,000 types and says so in an internal warning.
  packages/contracts/src/dispatch-api.generated.ts, which `bun install`'s postinstall writes, is
  past it. The file is in .gitignore, but Biome still reads it as a module the checked files
  import, so biome.json leaves it out with `!!`; the whole tree's diagnostics are the same with
  and without it, less that warning.
- 2.5.15 panics ("path is expected to be under the root") on a file symlink that points outside
  the project while `vcs.useIgnoreFile` is on (biomejs/biome#12984, fixed in 2.6.9). No tracked
  file is such a link, so the panic is loud where it can happen: a change that adds one fails
  every Biome step until it goes or the pin moves to 2.6.9. For this reason
  .github/scripts/check-biome-tree.test.sh copies the script into its fixtures rather than linking
  it. 2.6.9 is not the pin yet: on this tree it checks 6,740 files in place of 3,155 and reports
  2,787 errors.
- 2.5.15's launcher, the `bin/biome` script that `bunx biome` runs and that starts the native
  binary, exits 0 when a signal kills that binary: it takes its exit code from the child's exit
  status, which is null then, so a crash reads as a pass (biomejs/biome#12233, fixed by #12251 in
  2.6.0, though Biome's changelog lists it under 2.6.2). The repository patches the launcher with
  that fix (`patches/@biomejs%2Fbiome@2.5.15.patch`) until the pin moves; a move to 2.6.0 or later
  deletes the patch.
- From 2.4.12 the diagnostic for a file over `files.maxSize` is a warning (`!`), not an info
  (`i`) (biomejs/biome#9980), which .github/scripts/check-biome-tree.sh reads
  (.github/ci-notes/ci.md#why-every-biome-step-prints-every-warning-and-error).

A change of the pin runs `biome migrate --write` and `biome format --write .` over the tree, and
names the open pull requests whose own lines the new formatter rewrites.

## What the ci-images job copies, and why the order is the point

Copies every row .github/ci-images.yaml names into ghcr.io/cybermonklabs/legion/ci in three parts
(.github/scripts/mirror-ci-images.sh), then reads the
package to check that it holds every row. The order is the point: the read fails a row the
package does not hold, so the copy for this change runs first. Bazel selects this job when a change
reaches its unit's targets, whose step files (`//.github/ci/jobs:ci-images_steps`) hold the files
that decide what its steps do: the rows, the scripts, the module every reader of an image row goes
through and the actions; a change to its workflow file runs it whole. The gate's
other half reads the whole tree, and is a step of lint, which runs on every change: a file
that names a third-party registry again can be any file, and this job's targets hold few of them.
This job is the one copy path: it runs on a pull request and on a merge group, which is every
event that can bring a new row in, and a failed copy is re-run with `gh run rerun`.
The copy of every tool asset is filled here too, in the six steps after the image half, three
parts per machine's ghcr-mirror rows (.github/scripts/mirror-ci-tools.sh): it is the same package,
under the same login, and the tool-fallback and tool-fallback-arm jobs read what those steps
filled, so that copy must land before them. Why both copies split into parts, and what each waits
for: .github/ci-budgets.md, "The ci-images job's ceiling and the tool copy".

The tree-mode image check accepts `${{ matrix.model.postgres && '<pinned image>' || '' }}`
in a workflow service. An empty image starts no service. The checker accepts only this
matrix-flag form and checks its literal against the same pins as an unconditional image.

## Why the ci-images job holds packages write

packages: write is the ghcr.io push, which is `crane copy` for an image row and the
registry API call .github/scripts/mirror-ci-tools.sh makes for a tool row; actions: read
and checks: write are the ci-ok-report step's.

## The tool fallback proof: what it drives, what it only reasons about, and how to read it when it is red

The live proof of the second source every tool install of this repository now has: it faults
the host the first source is on, installs the tools its workflow names through the sources
.github/ci-tools.yaml gives them, and then serves twenty corrupted payloads and reads
the refusal of every one of them.
It is permanent rather than a scaffold. A second source nothing exercises rots — a copy
nothing fills, a seam a refactor dropped, a digest nobody reads — and an hour of release-host 504s,
the hour a second source is for, is the hour nobody wants to learn that in. This
repository's own principle is that testing means booting and running it, so what says the
fallback works on the day the assets are down is a job that takes them down and installs
anyway.

Once the fault is up, no step of this job needs a GitHub release host to answer.
Every install that must succeed reads a source the fault does not hold — the ghcr copy, npm,
PyPI or get.pulumi.com — or, for the Pulumi CLI, whose primary is get.pulumi.com and whose
second source is the release asset, the origin serving that release's own staged bytes; the
bytes the corrupted cases serve were staged before the fault; and the one case about a
binary a third party installed seeds mise's install directory from that staged payload
rather than downloading one inside the fault.
That is what keeps ci-ok green during the very outage this job proves survivable: this job
is in ci-ok's `needs:`, and its steps target (`//.github/ci/jobs:tool-fallback_steps`) holds
.bun-version, the worker image's Dockerfile, the manifest and the helper beside it, and every
file under .github/actions, while a change to ci.yaml runs every job, so
a step of it that waited on a release host would turn every pull request touching one of
those files red on exactly the day the fallback is doing its work.
.github/scripts/ci-tools-proof.sh is the rig, which this job and tool-fallback-arm drive;
the test job runs its ladder-report verb as well, over logs of its own.
It needs ci-images for order, since that job fills the copy this proof reads, and carries
`!cancelled()` so a run that selected this job and not that one still runs: the targets that
start ci-images hold what that job reads and nothing more, so they are no superset of this
job's, and a skipped need would otherwise skip a job ci-ok has as selected. The file that
can bring a new row in, .github/ci-tools.yaml, is an input of both jobs' step targets, so the
fill runs before this proof on every change that adds one.

WHAT THIS JOB DRIVES, AND WHAT IT ONLY REASONS ABOUT.
Everything a case is read on is driven here: the fault, the origin that stands in for all
four sources, the corrupted payloads, and the removals each case makes before it.
One thing is not. oven-sh/setup-bun, which .github/actions/setup-bun's second step pins,
restores a cached Bun into ~/.bun/bin/bun inside a step of its own, and the Actions cache it
restores from is on hosts this job's fault does not hold.
.bun-version holds an exact version, so that action builds its key and its URL without
asking any host which version to take, and nothing the fault refuses stands in its way.
Taking a bun away before that step is therefore no answer to the cache, since the step would
put a restored one back.
What keeps every case here a reading of an install is the wrapper's own `no-cache`, true for
every job whose id starts with `tool-fallback` — `github.job` in a composite action is the
id of the job that called it — so no call of that action in this job can be served by the
Actions cache, on any event and any ref.
That is read from the wrapper's expression rather than from a run of this job: a run that
told the action not to read the cache cannot measure what the cache would have served.
The removals the cases do make are about this job's own state: a case that must read the
second source takes ~/.bun/bin/bun and the bunx beside it away before its install, so what
it reads is not the bun an earlier case left.

READING THIS JOB WHEN IT IS RED AND HAS NO LOG AT ALL.
A log request that answers `HTTP 404` with `<Code>BlobNotFound</Code>` does not by itself
identify the cause or rule out a hang or cancellation.
A runner the service stops hearing from may leave no finalised log.
Read the service-written check run annotation to see whether GitHub reported a lost runner:
```bash
gh api "repos/<owner>/<repo>/check-runs/<job id>/annotations"
```
On 2026-11-10 that answered, for this job: "The hosted runner lost communication with the
server. Anything in your workflow that terminates the runner process, starves it for
CPU/Memory, or blocks its network access can cause this error."
Read the job record beside the annotation: a lost runner can leave one step `in_progress` and
every step after it `pending`, with the job ending before its own `timeout-minutes`.
`docs/testing/a-ci-job-that-failed-with-no-log-at-all.md` says the same for any job of this repository.

BEFORE YOU PUT A BOUND ON A STEP OF THIS JOB: A BOUND BELONGS ONLY WHERE FIRING IT IS LOUD.
A step the runner ends at its `timeout-minutes` leaves the same `outcome` behind it as a
step that failed on its own, and GitHub gives a later step nothing that tells the two apart.
That is measured and not assumed: on this change's own run a step with `continue-on-error`
and `timeout-minutes: 1` whose action slept 180 s was ended after 72 s, and the step after
it read it as `outcome='failure' conclusion='success'`, so the failure is in the value an
assertion reads while the job's own result says nothing happened.
So on a step with no `continue-on-error` a bound is loud: it fails the job. This job's steps
are in .github/workflows/ci-job-tool-fallback.yaml, and on one of the twenty-nine installs
there whose control passes a step whose `outcome` is `failure`, a bound is silent: a hang
would satisfy that control and leave the job green, where the job's own ceiling would have
cancelled it and failed ci-ok. That is why each of those installs is timed as well as read -
the nine with nowhere to go by the control step "Check all nine installs with nowhere to go failed, and failed in their own time", the twenty corrupted cases by
`report` itself - and why a new bound on a step some later assertion accepts the failure of
needs the same treatment or none at all.

## Why the tool-fallback job needs no packages scope

contents: read is the two checkouts'; actions: read and checks: write are the
ci-ok-report step's. Every read of the package here is the anonymous one an install makes,
so this job needs no packages scope at all.

## The arm64 half of the tool fallback proof

The same two halves of the Bun install, proved again on an arm64 runner.
.github/actions/setup-bun's bun-second-source step selects a row from `uname -m` — `bun-linux-aarch64`
here — and reads .github/ci-tools.yaml through .github/scripts/ci-tools.sh, which needs
python3 with PyYAML. Every job of this file that runs on ubuntu-24.04-arm and installs Bun
makes that same read, so a runner image without PyYAML fails all of them; what this job adds is
the second half, the install from npm when the release asset serves nothing, which no other
arm64 job drives and which the arm64 leg of .github/workflows/release-envoy-listener.yaml would
otherwise meet first, on a push to main and so only after a merge.
It proves both halves: the healthy path, where the release asset serves Bun and the action's
setup-bun step holds it to the aarch64 row, and the npm path, under the fault the tool-fallback
job uses, where the release hosts answer nothing and the second source serves the same
binary. Each half ends in a reading of what this runner holds, printed for a person reading
the run: the machine, the version, the path, the row's own pins, and what ci_tools_verify
reads that binary as against the row.
The npm half says which source served it as well, because neither the version nor the
digest can: the release asset and the npm package are one binary by design, so a run where
the release host answered after all would read exactly as a run where npm served. What says
it is the fault proxy's own 504 for github.com after the probe, the refusal that sent the
install to its second source. The `ci-tools:` line the install wrote would say it too, and
no step can read it: a composite action writes that line to the job's log, which no later
step reads.
What .github/ci-notes/ci-job-tool-fallback.md#the-steps-of-ciyamls-tool-fallback-job-in-a-file-of-their-own
says of the Actions cache holds here too: the wrapper passes
no-cache for every job whose id starts with `tool-fallback`, so no call of it in this job
can be served by the cache either, on any event and any ref.
The npm half takes ~/.bun/bin away before its install all the same, so no Bun the healthy
half left behind satisfies it.
The `tool_fallback` output selects this job as it selects `tool-fallback`: both drive the same
actions over the same manifest through the same helper, and both declare their units under the
same output so neither can drift from the other.
After the Bun halves it proves the other arm64 rows the same way: crane-aarch64,
changie-aarch64, gotestsum-aarch64, mise-aarch64, jj-aarch64 and elan-aarch64, each installed once
from its release asset and once under the fault, where each must read its ghcr copy and each
install's own 504 is read after a probe of its own (the called file's comments say how). Those
faulted installs read the copies the ci-images job fills, so this job needs that job for order and
carries `!cancelled()`, as tool-fallback does and for the reason
#the-tool-fallback-proof-what-it-drives-what-it-only-reasons-about-and-how-to-read-it-when-it-is-red
gives.
`setup-bazel`'s arm64 rows are proved the same way by a second job of the called file,
`tool-fallback-arm-bazel`, which reports ci-ok under this job's name. They have a job of their own
because this job's `timeout-minutes` ceiling is 44 of the 45 minutes it may have (a job's ceiling
only goes down), and their fetches would add 12.4 minutes; the called file's comment on that job
adds up its 17.
## Why the tool-fallback-arm job needs no other scope

contents: read is the checkout's; actions: read and checks: write are the ci-ok-report
step's. Both sources serve this job's bytes without a credential, so it needs no other
scope.

## The fail-open jobs, and what they buy while changes is broken

`ci-ok` condenses the results of `lint`, `typecheck`, `test`, `tooling-checks`, `daemon-go`, `plugin-pack`, `step-models-chain`, `private-names-port`, `sessions-script` and `text-checks`; main's ruleset requires none of their names.
When `changes` fails, those jobs still run; `lint` runs on every change anyway.
`ci-ok` still fails, so the extra runs tell us whether anything else is broken.
Each runs every unit whole then: `.github/actions/bazel-test` reads a `changes` result other than
success, with or without a `bazel-reached` artifact, as `whole`
(#how-the-changes-job-selects-jobs-and-targets-with-bazel), and the sub-jobs and steps of
daemon-go and text-checks that test their unit in `bazel_units` carry the same term, a `changes`
whose result is not success, with daemon-go's legs matrices listing every leg then.
`typecheck` and `test` have always run when `changes` fails, and jobs that took work from `test` kept that behavior.
`step-models-chain` took no suite from `test`, but uses the same condition as `plugin-pack` with its own output; both jobs call the same workflow (#two-jobs-that-call-one-file).
If a re-run of only failed jobs leaves a newly selected job skipped, `ci-ok` fails rather than passing without testing it.
Re-run every job in that case.

## What the test job runs, and why it runs whole

The complete native script harnesses and Bun suites of `scripts/` run on every admitted call.
The caller retains the `lane:test` PR policy, but no path or graph result selects a subset.
The two clock-sensitive harnesses and the pool's own harness run first on the step's shell.
Every other native shell harness is queued through `harness-pool.sh`; the final wait judges all of them.
The cancellation harnesses retain their full current commands and case tables.
The native Bun and Python commands, report uploads, toolchains and user-namespace setup remain.
The replacement selector's own harnesses also run whole.
Tests of the retired selector are removed only with their deleted implementation.
Shared workflow, input-coverage, label and verdict behavior remains proved by the replacement checks.
The plugin build, changelog check, guides' layout, lints and typechecks remain in the modelled
`tooling-checks` job in the same file.

## Shared source packages

The shared test-fixtures package has no build: nothing imports it at run time, and its consumers read its sources through the workspace.
The secrets broker's TypeScript client likewise has no build because its consumers read its sources through the workspace.
`packages/envoy-client` imports that client's broker credential.


## Two jobs that call one file

`.github/scripts/check-workflow-files.sh` limits each workflow to 46 unique reusable workflows, including indirect calls, below GitHub's limit of 50.
`large-pr-lanes.yaml` calls `ci.yaml` and counts one more workflow than it does, so `ci.yaml` can call at most 45.
`ci.yaml` already calls 45, so a new job must use a workflow `ci.yaml` already calls or put its steps in `ci.yaml`.
test and tooling-checks call ci-job-test.yaml,
pi-legion and pi-legion-build call ci-job-pi-legion.yaml, envoy-infra-go and envoy-infra-build
call ci-job-envoy-infra-go.yaml, envoy-go-checks and envoy-go-build call
ci-job-envoy-go-checks.yaml (a file of envoy-go-build's own, as main's #5175 first gave it, would
spend a call under that limit), envoy-e2e-local and envoy-refill, which build the same listener
and natsd, call ci-job-envoy-e2e-local.yaml, and plugin-pack and step-models-chain call
ci-job-plugin-pack.yaml.
Such a file holds one job per caller and takes a `job` input. Each of its jobs carries exactly
`if: inputs.job == '<its id>'`, and each caller passes `job: <its own id>`. Each job ends with the
ci-ok-report step under its own id. A call runs the one job named for its caller, and the other
reads `skipped` under it.

`.github/scripts/ci-bazel-jobs.test.sh` and rule 16 of `.github/scripts/check-workflow-files.sh`
hold part of that shape: `bazel/bazel-select.sh units`, which ci-bazel-jobs.test.sh runs, holds
each `BAZEL_UNIT` to name a job of ci.yaml that calls its file, so `bazel/bazel-select.sh` maps
each unit to the right caller, and rule 16 holds each caller to a job of the shared file whose
last step reports ci-ok under the caller's id; no check reads the `if:`.
dispatch-browser.yaml has two callers in ci.yaml,
dispatch-browser and dispatch-browser-pr, and its jobs carry no `if: inputs.job == ...`: the
lane input and the caller's units in `bazel_units` decide which of them run, and the caller's id,
its `job` input, names its artifacts, its read of its own jobs and its report
(.github/ci-notes/ci.md#the-browser-suite-jobs-their-lanes-their-inputs-and-why-the-matrix-is-in-the-called-file).

## What the tooling-checks job runs

The steps a pull request runs: the Claude Code plugin's build, check and pack as the release
runs them, the check that the plugin's build-input list covers what the build reads, the render
check of every changelog fragment with the changie it installs, the guides' layout test
(`//scripts:bun_test_semantic_line_breaks_guides`), the typecheck of the guide checker and its tests
(`//scripts:typecheck_guide_layout`, using `scripts/tsconfig.guide-layout.json`), and the lints
and typechecks of `scripts/dispatch`, `scripts/github-apps`, `scripts/sessions` and
`scripts/approval-eval`, with the typecheck of `scripts/e2e/lib`'s scripts, fixtures and tests and
of the TypeScript drivers in `scripts/e2e` beside it.
Each is a Bazel target of the `tooling-checks/tooling-checks` unit.
They are builds, lints and typechecks, which a pull request runs whatever their time, and they
come to 1.0 minutes at the 90th percentile
(.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue).
The job shares `ci-job-test.yaml` with the test job
(.github/ci-notes/ci.md#two-jobs-that-call-one-file) and fails open as that job does
(.github/ci-notes/ci.md#the-fail-open-jobs-and-what-they-buy-while-changes-is-broken).

## The harness pool

.github/scripts/harness-pool.sh runs a job's independent commands beside each other. A job's steps
run one after another, and a check that mostly waits - on a fetch, a build, a container - keeps
the runner's other cores idle while it runs as a step of its own. Each command makes its own
temporary directory (mktemp); the pool gives it none. The lint and envoy-go-build jobs queue their
independent checks this way, and each job's note says which and why:
.github/ci-notes/ci-job-envoy-go-build.md#which-steps-run-in-the-pool-and-in-what-order and
.github/ci-notes/ci-job-lint.md#which-steps-run-in-the-pool-and-in-which-group. text-checks queues
none: its checks are targets of its one Bazel unit, which Bazel runs beside each other
(.github/ci-notes/ci-job-text-checks.md#why-no-step-of-the-job-runs-in-the-harness-pool), as it
runs the shell harnesses of the test, envoy-go-checks and envoy-session-stall jobs, each a Bazel
target (docs/testing/which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran).

Each pooled step keeps its name, its `if:` and its working directory, and runs
`harness-pool.sh start <name> <command>`, which queues the command and returns: the step's
result says only that its command was queued. The commands start in the order queued, no more
at once than the runner has processors (nproc), each in a session of its own with its standard
input from /dev/null, its output in a log of its own, SIGINT and SIGQUIT at their defaults (a
command started with `&` by a shell without job control starts with both ignored, which would
make a harness's own INT traps do nothing), and the runner's per-step files (GITHUB_STEP_SUMMARY,
GITHUB_OUTPUT, GITHUB_ENV, GITHUB_PATH, GITHUB_STATE) pointed at files of its own entry, since
the step that queued it has ended. The job's step "Wait for the script harnesses and judge
them" waits for the last of them and is their verdict: it prints each one's log in a group of
its own headed by its exit status, wall seconds, CPU seconds and seconds waiting for a slot,
fails with an `::error` naming each that failed, and writes the same table to the job summary.
It runs after a failed step too (`!cancelled()`), so a command queued before the failure is
still judged. A cancel or the job's timeout during the wait signals it: the step `exec`s it, and
the runner signals a running step only when its condition no longer holds (on a cancel or the
job's timeout), which with `always()` it would always hold; on its own shutdown and on a step's
own timeout, whatever its condition. The runner sends an INT first when it cancels a step, when
the step times out and when the runner itself shuts down (actions/runner's ProcessInvoker,
CancelAndKillProcessTree). An INT stops the wait: it names each command still running with its
log so far and exits 1. A TERM that reaches the wait while it still waits ends it at once, with
status 143 and no report, as a TERM ends the shell of a plain step; once the report has begun,
the wait ignores INT and TERM. The runner records no exit status for a step it stopped itself,
so .github/scripts/runner-shutdown.sh can read a shutdown, during the wait as during any step,
only where a TERM from outside the runner ended the step before the runner cancelled it. A wait
that trapped that TERM would report and exit 1, and the shutdown of a job whose checks the pool
runs would read as a failure of the change. A job cancelled before the wait began runs "Name the
script harnesses a cancelled job left" (`wait --now`, which exits 1) instead. A recorder killed
before its command ended is a failure, and the pool ends that command's session before its slot
goes to another. `start --minutes <n>` bounds one command as a step's timeout-minutes did and
hands it HARNESS_POOL_DEADLINE_MS. The runner ends a step's leftover processes only at the job's
end, so a command outlives the step that queued it and the job's timeout-minutes still bounds it.

A pooled step whose command is a script of more than one line holds that script as the body of a shell function, `pooled_<name>` with each `-` of the entry's name a `_`, which the step exports and queues as `bash -e -c pooled_<name>`.
ShellCheck reads a function body as code, where it reads a here-document's body as data, so actionlint's ShellCheck lints the script as it lints a step's own `run:`.
`export -f` hands the function to the pooled `bash` through the environment, which the pool's own processes pass on unchanged.
`bash -e` runs it as GitHub runs a step's own `run:` script.
The `pooled_` prefix keeps the function from shadowing a command it runs (`gofmt`) or a function of .github/scripts/harness-pool.sh.

A command belongs in the pool when nothing else in the job writes what it reads and it reads
nothing of its parents. One that needs an earlier step is queued after it, and a step that
writes GITHUB_OUTPUT for a later step, or runs Bazel, stays a plain step: the two jobs' notes name
them.

Each job that queues commands through the pool (lint and envoy-go-build) also keeps a record of
when each line of each command's log was written.
GitHub stamps a job's log by the line, and a pooled command's log reaches GitHub only when the
wait prints it at the end, so the job's log says when the wait printed each line and nothing
about when the command wrote it. The pool starts .github/scripts/harness_line_times.py beside
each command, on that command's log, and it writes `<epoch seconds with microseconds>\t<the
line's bytes>` per line to the entry's `.lines`. A line's time is after its write and normally
within one poll of it, 50 ms; the sleep between polls is a least time, not a most, so a loaded
runner can make it later. The command starts only once that stamper is reading, and a stamper
not reading two seconds after its command's slot is granted is killed, so no line carries the
time of a late first read. When the command ends the recorder gives up its slot
(`<entry>.ended`) before it drains the stamper, so a queued command never waits on the record.
The stamper then reads the log out, compares what it stamped with the log itself hash for hash,
and writes the bytes it read; the recorder writes the log's own size beside it, and the wait
drops that size where the log has grown since (a process the command left behind), so a reader
can tell a whole record from a part. The step "Upload the harness case times"
(.github/actions/harness-times-upload, `if: always()`) keeps those files, with each entry's name,
start, exact end (`.ended`), seconds, status and bound and the wait's count of what it judged, as
the artifact `harness-times-<the job's check run id>` for 90 days (a job with a second pool keeps
that pool's directory under `$RUNNER_TEMP/harness-pool/`, as lint's `harness-pool/quality`, whose
record the artifact holds under that directory's name), and .github/scripts/harness_case_times.py
reads one run's cases out of the top-level pool
(docs/testing/when-each-shell-harness-ran-its-cases.md#when-each-shell-harness-ran-its-cases). The
record decides nothing: the stamper reads the log and never the command, every file the record
needs is written so that a failure to write it cannot end the recorder, the command runs in a
subshell of its own whose `times` is the command's CPU alone (`?` where that cannot be read, never
0), and a stamper that fails leaves an incomplete record, which the reader reports as UNKNOWN, and
its error output in the entry's recorder log, which the wait prints in the command's group. The
upload step has `continue-on-error: true` in both jobs: an upload that fails is a red mark on that
step, the job and its ci-ok report keep the commands' verdict, and the reader's UNKNOWN for a job
with no artifact covers the lost record. The one thing the pool changes for a command is
PYTHONUNBUFFERED=1, so that a Python program's lines reach the log when it prints them rather than
when it ends and carry their own times.

.github/scripts/harness-pool.test.sh and harness_case_times.test.sh, Bazel targets of the test
job's unit (`//.github/scripts:harness_pool_test`, `//.github/scripts:harness_case_times_test`),
hold the pool and the reader to this.

## Why the daemon's Go suite is a job of its own

The Go daemon's own suite: the plain step, the race step and the Stage 1 proof, with the
Postgres, the tools and the cache they need. In the test job, which runs whole, a change to a
shell script, to packages/claude-envoy or to bun.lock would run 1,083 s (median) of Go tests
that cannot see it. Fail-open with typecheck
and test, for the reason #the-fail-open-jobs-and-what-they-buy-while-changes-is-broken gives.

It runs in legs of `.github/workflows/ci-job-daemon-go.yaml`, all at the same time: the race
unit's legs and the plain unit's, each running its share of reached Bazel targets
(ci-job-daemon-go.md#why-the-daemons-tests-run-in-legs). ci-ok reads every leg through ci.yaml's
daemon-go ([below](#a-job-split-into-legs-is-judged-through-its-caller)).

## Why the three plugin pack tests are a job of their own

The three tests of `packages/daemon/internal/daemon` in the `daemon_plugin_pack_test` target: the
one that packs the two plugin releases and loads them, and the two prompt probes of
`agentmodels_omp_test.go`. They are out of `daemon-go` because the pack reads
`bun.lock` and the two plugin packages, and the agent-model probe stages `skills/`, so they run on
their own Bazel target and `daemon-go`'s `daemon_test` skips them by name
(`.github/scripts/go_name_lists.py` rules 1, 2 and 4 hold the part and the skip in step).

## The private-names-port job, and the closure it took off the test filter

The harness that holds this repository's four private-name rules, as the `legion` binary of
this head runs them, to the frozen shell script's verdicts case for case
(.github/scripts/check-private-names-port.test.sh). The harness builds ./cmd/legion, so a
change to any package of the daemon needs it, and as a step of the test job, which runs whole,
it would run beside thirty-odd shell
harnesses and the Bun suites of scripts/ that cannot see that change. Fail-open with typecheck,
test, daemon-go and plugin-pack, for the reason #the-fail-open-jobs-and-what-they-buy-while-changes-is-broken gives.

## What the docs job builds, and why it declares no timeout-minutes

Builds the documentation site (docs/site) on every pull request and merge group that could
change it. No run of this workflow is a push to main: docs-pages.yaml builds and publishes
main's site to GitHub Pages, at the address .github/scripts/repo-paths.sh derives from the
repository it runs in (https://cybermonklabs.github.io/legion/ today), one push at a time in push
order. Both callers run the steps of docs-site.yaml, which holds them once. The site's
reference pages are generated from packages/ and skills/ at build time,
scripts/third-party-notices.ts writes the THIRD_PARTY_NOTICES.txt it publishes, and the built
site is checked with the private-name guard; the docs job's Bazel targets hold what those steps
read, so a change to any of it starts the job, and a change to docs-site.yaml, the workflow it
calls, runs the job whole.

No timeout-minutes: GitHub's keywords for a job that calls a reusable workflow leave it out.
docs-site.yaml's own job carries the limit.

## Why the docs job declares the scopes the called workflow needs

A calling job that declares no `permissions:` hands the called workflow the default
GITHUB_TOKEN permissions, not this file's block (GitHub's reusable-workflow reference,
"Supported keywords for jobs that call a reusable workflow"), so the scopes docs-site.yaml
needs are declared here. `contents: read` is its checkout's; `actions: read` and
`checks: write` are its last step's, the ci-ok report this call turns on.

## Why the session message-wait suite carries a database of its own

The session message-wait suite, which creates a session-store database of its own and
refuses without one. As a step of the test job it would be the one step
of that job that needs a database, which is why it has one here instead of a Postgres
service on a job whose other steps would start it for nothing.

## The pi-legion plugin's suite and its build

Two jobs over packages/pi-legion, both calling ci-job-pi-legion.yaml
(.github/ci-notes/ci.md#two-jobs-that-call-one-file). pi-legion runs
the plugin's test suite with what only it needs - jj, the pinned Oh My Pi, Go and the go-daemon
restore for daemon-pane's `go run`, and the NATS service controller-start-omp.test.ts's role
claim needs - on ubuntu-24.04, since the Oh My Pi release ships linux-x64 alone. It is a slow
suite (14.8 minutes at the 90th percentile as the one job it was), held back behind its
`pi_legion` output (.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request).
pi-legion-build builds contracts, typechecks the plugin, runs the skills' guard
(src/skills-guard.test.ts: every skill within its budget, every link resolving, and the Legion
guides' sentences on what counts a review round) and packs the plugin as the release does,
uploading the tarball as
`pi-legion-pr`: a build, a typecheck and a text check, which a pull request runs (0.8 minutes),
on ubuntu-24.04-arm, since it installs no Oh My Pi. The guard also runs in pi-legion's suite in
the merge queue, where it costs under a second.

## The dashboard's and the proof editor's lint, typecheck, unit tests, build and

The dashboard's and the proof editor's lint, typecheck, unit tests, build, asset checks and clone
gate.
They were split out of the browser suite (the dispatch-browser job), whose full lane - the one
the merge queue, the nightly and a pull request labelled `lane:dispatch_browser`
run - is a slow suite, while these checks must come back on every push.
No Postgres service and no Go, but contracts is built
before the suites: one case of the dashboard's harness lane spawns Playwright, whose own
resolution reads contracts' built dist/ (the comment on the step "Build contracts for the
suites that spawn Playwright" of .github/workflows/ci-job-dispatch-ui.yaml says what failed
without it). tsc and
bun read @legion/contracts through the workspace's "bun" export condition and the dashboard's
Vite build reads its sources through the "browser" one, so that spawn is the whole of what the
build is for.
The checks run in two jobs of that file, at once, each on a runner of its own
(.github/ci-notes/ci-job-dispatch-ui.md#why-the-checks-run-as-two-jobs says why and what each
holds).

## The browser suite jobs: their lanes, their inputs, and why the matrix is in the called file

Every browser row of the Dispatch suite, which .github/workflows/dispatch-browser.yaml
holds: the binaries job that builds the Go commands the lanes run, the dashboard job that
builds the SPA they serve, the shard legs, the three
`-alone` projects a machine each, the two-process job, the fake-embedder job that runs on the
pull-request and full lanes, the ask-card job that runs on the pull-request lane alone, the
containerised visual review, and the merge job that joins the shard and alone reports into one
and posts its caller's ci-ok report, and beside it the pull-request lane's merge job for the
reference rows. Two jobs of this file call it.

Two lanes, and which run pays for which. dispatch-browser-pr runs `pull-request` on an ordinary
pull request, over the `@pr` rows (.github/ci-notes/ci.md#what-the-lane-input-reads). Such a run
proves those rows and no more - it is not the run that proves the suite before main.
dispatch-browser runs `full` - every project, the three `-alone` ones, the two-process job and
the visual review - in the merge group, on a workflow_dispatch and on a pull request carrying
`lane:dispatch_browser`, replacing the subset. The merge group also runs the whole
suite before it lands, and the nightly
(.github/workflows/dispatch-browser-nightly.yaml, which calls the same file with the full
lane, from main, under the job id dispatch-browser) runs it again on main's tip. The reference rows,
a second selection the pull-request lane's legs run after their own, are a preview that gates nothing
(.github/ci-notes/ci.md#the-reference-rows-run-on-the-pull-request-lanes-legs).

Two inputs, each a literal of its caller's. `lane` decides the projects each job of the called
workflow runs, so nothing here chooses them a second time; it picks no browser to install any
more: the shard and alone jobs run in the image this repository builds, which carries all three
engines, and the two-process job installs Chromium whatever the lane.
`job` is the caller's own id. GitHub names each job of a called workflow `<caller> / <job>`, and
`<outer> / <caller> / <job>` where the caller is itself in a called workflow, as ci.yaml is under
`.github/workflows/large-pr-lanes.yaml#approval`. An ordinary pull request's browser checks are
`dispatch-browser-pr / shard-share (1)` and the like. Under `lane:dispatch_browser`, the
full lane supplies `dispatch-browser / shard-share (1)` instead. An approval-time run's checks are
`approval / dispatch-browser / shard-share (1)`. A `ci_check` naming `dispatch-browser / merge`
finds no run on a pull request without the label: the dispatch-browser job's own run concludes
`skipped`, and no job of
dispatch-browser.yaml starts under it. The merge job reads only the jobs named under its own
caller, every artifact name starts with the id so callers that share a run share none, and
the merge job's ci-ok report names it.

The matrix is in the called workflow and cannot be here. Every leg of a matrix shares one
job id, and .github/actions/ci-ok-report posts the failing ci-ok of a merge-group run from
the job whose own result decides that run, as that job's last step: legs written here would
each be `dispatch-browser`, so a decided group would take one such post per leg that failed,
each posting under a job id several legs answer to. A called workflow's legs are jobs of
that workflow, and one job of it - the merge job, which needs every other - posts the single
report its caller's id gets.

No timeout-minutes: GitHub's keywords for a job that calls a reusable workflow leave it out.
Each job of dispatch-browser.yaml carries its own limit.

## Why the dispatch-browser job declares the scopes the called workflow needs

The same rule as the docs job's: a caller that declares no `permissions:` hands the
called workflow the default GITHUB_TOKEN permissions rather than this file's block, so
dispatch-browser and dispatch-browser-pr each declare the same three.
`contents: read` is every job of dispatch-browser.yaml's checkout; `actions: read` is the
merge job's `gh api .../actions/runs/<id>/jobs` read of this run's jobs, and `checks: write`
that job's last step, the ci-ok report.

## What the lane input reads

`.github/workflows/dispatch-browser.yaml#lane`, which each of its two callers here passes as a
literal: dispatch-browser-pr `pull-request`, which runs chromium, iphone, stub and stub-phone over
the `@pr` rows and then, in the same legs, Chromium over the reference rows' spec files
(.github/ci-notes/ci.md#the-reference-rows-run-on-the-pull-request-lanes-legs); and
dispatch-browser `full`, which runs every project, the three `-alone` ones, the two-process job
and the visual review over every row.
Which lane a run gets is which caller runs: dispatch-browser-pr on a
pull request alone, and dispatch-browser wherever its `dispatch_browser` output is true, which
a pull request gets only under `lane:dispatch_browser`
(.github/ci-notes/ci.md#the-browser-suites-two-outputs-one-per-lane). On the pull-request lane
the alone, multiprocess and visual jobs of the called file are skipped by their own `if:`, as
jobs of a lane it does not run.
The ask-card job runs on the pull-request lane alone; the full lane's shards run its rows there.
No other job of this file passes a lane: a job runs all its steps wherever it runs, and a job
that held a slow suite beside steps a pull request runs is two jobs now
(.github/ci-notes/ci.md#the-fast-half-of-a-split-job-comes-back-on-every-push).

## The reference rows run on the pull-request lane's legs

What they run, where, and why they gate nothing.

The reference rows: every Chromium row of the eleven spec files the reference framework's
Verification document names and the nine of the reading list's walk, with main's parse-count walk
beside them (the `references)` arm of .github/scripts/dispatch-browser-shard-suite.sh). The
pull-request lane runs only the few of those rows that carry `@pr`, so without these rows a change
to the reference framework would get the rest only from a run by hand.

They run in the shard legs of dispatch-browser-pr, after that lane's own rows, on the same machine:
one binaries job, one dashboard job and six runners serve both selections. The second selection is a Playwright run of its
own, so its rows, its row lists and its blob report stay apart from the lane's. Its Bazel unit is
`dispatch-browser-pr/references`, whose leg `<n>` runs `e2e_references_shard_<n>` in a step that
follows the lane's own uploads, and the script clears what the lane's run left before it writes; its
artifacts carry `references` after the caller's id
(`dispatch-browser-pr-references-blob-shard-<n>-<attempt>` and the like), which the lane's merge job's
pattern `dispatch-browser-pr-blob-*` matches none of; and its stacks make their buckets under their
own prefix (`dispatch-e2e-files-references-worker-<n>`), since each stack PUTs its bucket
(packages/dispatch/e2e/harness-pool.ts) and the lane's four are in the store already. The run starts
its own four stacks, which took 13 to 17 s on a leg.

What it costs: as a step of the pull-request legs, 64 to 92 s a leg over 18 legs (p90 90 s; 502 s
in all in one run), with the merge job of their own below.

Outside ci-ok on purpose. A red reference row fails its step, which carries `continue-on-error`, so
the leg, the shard job and the lane's merge job read nothing of it. `merge-references`, a job of
dispatch-browser.yaml beside the lane's merge job, merges these rows' blob reports alone and reads
them as the lane's merge job reads its own (without the reading of the legs that did not succeed,
which are the lane's); it carries `continue-on-error` too, so GitHub shows its failure as that
job's own red check, `dispatch-browser-pr / merge-references`, and lets the run of the called
workflow pass: ci.yaml's dispatch-browser-pr job, and ci-ok through it, read no failure of it. What a
required check runs is the repository owner's decision, and the `@pr` budget the pull-request lane is
held to (packages/dispatch/e2e/__tests__/pull-request-lane.test.ts) stays as it is, so these rows add
rows to no check that gates. A red here does not block a merge: it is a reading for the author and
the reviewer of the pull request. What gates these rows is the merge queue: every merge group whose
change reaches them runs the dispatch-browser job on the full lane, whose shard targets read the
same `:e2e_data` and which holds every one of them, and ci-ok needs that job.

Which changes start them. The unit's targets read what the lane's own do: every lane's shard
targets name `:e2e_data` (packages/dispatch/BUILD.bazel), and `bazel query 'deps(//packages/dispatch:e2e_references_shard_1)
except deps(//packages/dispatch:e2e_pull_request_shard_1)'` names the target itself and nothing
else, as the same query the other way round does. So the first job reaches both units for the
same changes, and no change starts the reference rows without the pull-request lane: they have no
output in `changes`, no job in this file, no class of ci-ok's and no list of paths of their own,
which would be a selector the router does not have. A list of the files they read is their data,
which Bazel holds to the sources (`packages/dispatch/web/src/features/refs/surface-lists.test.ts`
holds each covered writing box's file to it, and the spec files the arm names to files that exist).

Pull requests alone, and not beside the full lane: dispatch-browser-pr runs on a pull request alone,
the merge queue's full lane holds these rows already, and a pull request that selects the full lane
(`lane:dispatch_browser`) runs it in place of the pull-request lane
(.github/ci-notes/ci.md#the-browser-suites-two-outputs-one-per-lane), whose `chromium` project
holds every one of them.

Budget. Both lanes share the shard job's 56-minute ceiling: the full lane's browser step carries 34, and
the pull-request lane's carries 14 in its own step, since the lane's own rows took 155 s at most
over the 18 legs named above, with 3 more for the reference rows' step, the 92 s step's hang guard
(.github/ci-notes/dispatch-browser.md#bazel-budgets has the sum).
The full lane's documented sum is 56 minutes 9 seconds, 9 seconds above that ceiling; the pull-request lane's sum is 39 minutes 26 seconds.
`merge-references` carries `timeout-minutes: 5`.

Permissions. dispatch-browser-pr's own block holds them: `contents: read` is every job's checkout,
`actions: read` the merge jobs' read of this run's jobs, and `checks: write` the lane's ci-ok report,
which `merge-references` does not post.

## envoy-go-build: envoy's Go build, vet, format, generated-code and migration checks

envoy's Go build, vet, format, generated-code and migration checks: the Go format check, the
generated-code checks, the pmdoc fixture check and differential, the vet of the module as darwin
compiles it, the check that no migration a database may have run is edited, and the build and pack
of the envoy commands. It also runs the tests of internal/dispatch/architecture/notes,
internal/runnerlog, internal/dispatch/specgraph, cmd/architecture-check, cmd/spec-check,
cmd/ci-report and cmd/dispatch-readme-guard, whose one run this is (envoy-go's native unit legs leave them out).
It runs the architecture-note check over this repository's own .dispatch/architecture through the composite action
.github/actions/architecture-check, and the spec-file check over its .dispatch/spec through the
composite action .github/actions/spec-check, passing each its binary from one shared multi-package
build (.github/ci-notes/ci-job-envoy-go-build.md#one-build-for-the-paired-dispatch-checks).
Both actions remain independently callable. These come back on every push; the slow half, the
envoy-go job (the module's unit tests, the container-backed NATS matrix and the integration
suite), and the script tests, envoy-go-checks, are slow suites
(.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue). No
Postgres service: nothing here opens a database. It restores go-envoy rather than
go-envoy-test, the family of the slow half (the test binary of every package of the envoy
module) and of dispatch-browser.yaml's Go-building jobs. It also runs the guard that no CI file
of this repository compares the spec files with the approved spec.

The build step, "Build envoy services" (unit `envoy-go-build/services`), builds the services,
cmd/dispatch and cmd/listener, and the four envoy packages whose listener calls listenerwire's
clients test type-checks: internal/cipher/wake, internal/dispatch/envoy, loadtest/listenerclient
and internal/testnats/cmd/refillrig.
The test reads their export data with the host `go list -deps -export`, and Bazel's build writes
none into the host Go build cache, so the test compiles what the restored go-envoy cache lacks
itself.

Three of the job's Bazel targets hold pmdoc's generator:
`//packages/envoy/internal/dispatch/pmdoc/gen:check` runs gen.ts --check over the fixtures it
writes, `testdata/engine-answers.json` among them,
`//packages/envoy/internal/dispatch/pmdoc/gen:typecheck` typechecks every script under
`packages/envoy/internal/dispatch/pmdoc/gen` against the proof editor's committed upstream
declarations, and `//packages/envoy/internal/dispatch/pmdoc/gen:differential_test` runs the
checkout's gen/differential.sh to its refusals of the no-base fact.
The job installs Bun and the workspace for the step "Compare pmdoc's reading with the browser
editor's" (gen/differential.sh).
The differential reads pmdoc's Markdown corpus at the base and the head with Go and the editor,
and compares the head's display reads with the editor's read-only engine.
Both it and the edited-migrations check take the migration-base step's base output.
Nine nonzero counts fail the job: regressions, misreads, engine-tree regressions, head panics,
head panics in the gate's re-read, documents newly refused by the writer, engine readings Go's
schema refuses, display readings unlike the read-only engine's, and version readings unlike the
editing engine's.
Churn, engine-tree churn, and lost fixed points are reported without failing the job.
The differential stays a step, not a Bazel target, because it builds pmdoc at a second revision
from git with the host go.
The job's targets reach every file it reads (pmdoc's sources and corpus, gen/, and the proof
editor's and the contracts' sources), so a change to any of them runs the job and the step.
The `envoy-go` job, not this job, runs `TestRendererVersionGoldenHoldsTheCorpus`.
The test fails when Go's rendering of a document in `testdata/corpus/*.md` changes, and its
message asks for a `RendererVersion` increase.
It hashes no other rendering: not Go's rendering of the engine's tree, and not
`testdata/corpus-display`.

### Why envoy-go-build checks operating limit declarations

An operating limit enters the reference only if `envoy-dispatch` imports the package that declares it, directly or through another package.
The build job compares Git's list of tracked `operating_limits.go` files with `go -C packages/envoy list -deps ./cmd/dispatch`.
It refuses a declaration outside that import list, so a package can add a limit without editing a central list.

`//.github/ci/jobs:envoy-go-build_steps` declares `//packages/envoy:tree`, not just Dispatch's import closure, so a new unlinked declaration selects the job too.
`//:go_work` holds the workspace and module files the host Go commands read.
The link script is an input through `//.github/scripts:all_files`.
The worker image reads `//packages/envoy:context_tree`, which holds each package's non-test context files, including `oplimit/oplimit.go`.
The docs build reads Dispatch through `//docs/site:commands_go_srcs` and every Envoy package through `//packages/envoy:go_tree`.
Gazelle and `bazel/tree-aggregates.sh` add new packages to these aggregates.
No selector or limit-owner list needs an edit.

### Why a job of its own guards the Dispatch server README

The Dispatch server README links to the generated settings and API references instead of copying their lists.
The guard refuses a README edit when the same change adds a setting, an API route, a test hook, or a path outside the route table.
Otherwise, README edits are allowed.

The guard runs on a runner of its own in `.github/workflows/ci-job-envoy-go-checks.yaml#readme-guard`, only for the envoy-go-build caller.
When the README changed it builds the base and the head servers with the host Go, on a runner of its own, so that the two builds take no cores from envoy-go-build's Bazel tests and darwin vet.
It is not a job of ci.yaml: it shares the workflow its caller already calls, so it adds no reusable-workflow call (#two-jobs-that-call-one-file).
It runs whenever envoy-go-build runs, and envoy-go-build's step target holds the whole envoy tree, so most envoy changes start it.
Its first steps check out the tree, write the base and read whether the change edits the README, the guard's own first test; where it does not, the job ends there, before setup-go and the cache restore.
A failure of the job fails the envoy-go-build job of ci.yaml, so ci-ok fails with it, and its last step reports ci-ok for envoy-go-build as the first job's does.

The guard uses the same base commit as the migration check (`.github/scripts/edited-migrations-base.sh`).
If the README is unchanged, the guard exits without building either server.
If the README changed, it builds the base and current servers and compares the identities their commands print, not their descriptions or source files.
The base is built in a separate Git worktree, not from the head's Bazel graph.
A build without `-trimpath` keys each package's cache entry on its directory, so the base's build compiles again each envoy package the server imports: 135 of its 137, after a head build the cache held whole (measured in an issue pod).
Building both sides with `-trimpath` would let the base reuse the head's packages, but the go-envoy entry the job restores holds builds without it, so the head's build would then compile the whole closure of the server, 982 packages; the builds stay without it.
If the base server has no `mounted-paths` command, the guard reports that it compared only settings and API routes.

The first job's unit runs `//packages/envoy/cmd/dispatch-readme-guard:dispatch-readme-guard_test`, which a change to the README reaches through its data.
`.github/go-legs.yaml` lists that package under `elsewhere: envoy-go-build`, so the native Envoy unit legs do not run it again.
Its data declares its own fixtures and `//packages/envoy/cmd/dispatch:README.md`.
The guard tests use `testcheckout` for Git access to the real checkout and run outside the sandbox, while their scratch repositories remain separate.

## envoy-go-checks: envoy's script tests, in the merge queue only

envoy's script tests: the bash harnesses of packages/envoy (scripts/, loadtest/, deploy/scripts/
and infra/scripts/), over fakes. They are a slow suite the merge queue runs, and envoy-go-build's
build and checks run on the pull request.
The job sets up what they read (Bun, the workspace install, Go and the go-envoy restore), so no
harness lacks a tool it reads. Each harness is a Bazel target of the job's one unit
(`envoy-go-checks/envoy-go-checks`), and its step "Run the reached envoy script harnesses with
Bazel" runs the reached ones beside each other and is their verdict. The minter check's harness
(packages/envoy/infra/scripts/operator-token-minters.test.sh) is one target in eight shards, each
of which runs its share of the row files the harness's own list names (`--parts`), one after
another. Each part runs under OPERATOR_MINTERS_TEST_SLOTS=1, one row file and one item at a time,
so it keeps about one core busy (rows (cy) and (cz) pin their overlapping review calls to one CPU).

## What the envoy-go job runs

The slow half: the unit tests of every package of the envoy module, the container-backed NATS
matrix and the integration suite, all against this job's Postgres. Its format, generated-code,
build and pack steps are envoy-go-build's, and its shell-script tests envoy-go-checks'. The unit
step runs in legs by area, beside a job of the other steps
([below](#why-envoys-go-tests-run-in-legs)).

No job of envoy-go installs Bun.
pmdoc's Go tests read the browser editor's answers from testdata/engine-answers.json, which
envoy-go-build's `//packages/envoy/internal/dispatch/pmdoc/gen:check` holds current.

## Why envoy-go leg 5 installs Quint

Leg 5 runs `modelreplay`, which checks that a Go counter agrees with traces from the pinned Quint and its Rust evaluator.
The install step runs only in leg 5 and does not install Java. The `modelreplay/fixturelock` test
is a target of the formal-models unit, not of envoy-go's, and runs in the formal-models fixture
leg, which installs its own tools.

## Why envoy's Go tests run in legs

A go test step lasts as long as its longest package, or as its packages' sum over the runner's
four cores when that is longer. envoy-go's unit step ran the module's 211 plain packages in one go
test: about 4,050 s of package time over four slots, 1,113 s at the median of ten green merge
groups on 2026-11-25 (14:00Z-17:15Z), after the job's other steps had spent about 8 minutes, so
envoy-go took 28.4-31.6 minutes there. In the eight green merge groups of 19:36Z-21:15Z that ran
it, envoy-go was 31.2-32.3 minutes and the slowest job of each, and those groups took 36.0-42.4
minutes where the four without it took 7.3-14.9, set by daemon-go-race's first leg. envoy-go-race
took 19.5-21.5 minutes, its one step ending with cmd/listener under the detector.

The modelled suites run reached targets in their declared Bazel units.
The five `envoy-go` unit legs are native instead: each static leg reads its complete package list
through `go_legs.py` and runs `database-skips.sh --count-table`, so skip accounting stays in the
same native process that runs the tests.
The document-service race job likewise retains its three static native legs.
The remaining runner shapes are:
- `envoy-go`'s other runner shapes beside the legs: `envoy-go-alone`, the rows that a load on the
  runner can fail; `envoy-go-race-impossible`, the plain runs the race build cannot make (the bus's
  allocation count, the API's two counts of the work of the walks of the list of terms, its
  1 MB bound on the read route's judgment and its three tests of the fill of priority_members'
  fields, and the documents package's memory bounds, render
  storms, upload past the decode cap and settlement past ygo's default queue, and the four
  `pg_stat_statements` priorities tests over its corpus of production's counts on a second
  Postgres started on port 5433);
  `envoy-go-skips`, the skip counter's own test, the store-form counts, dispatch-route-adopt's
  tests and the five tagged vets; and
  `envoy-go-natslive`, the container-backed matrix, the integration suite and the callout check;
- `envoy-go-race`'s four units: under `--config=race`, `envoy-go-race/listener[2]`, `cmd/listener`
  split into two groups (`packages/envoy/cmd/listener/test_groups.bzl`), the `go_test_part`
  `listener_group1_test` and the package's own `listener_test`, which skips that group,
  `envoy-go-race/packages[2]`, the job's other packages (the Dispatch store package itself is the
  store unit's), and `envoy-go-race/store[2]`, `internal/dispatch/store` split into two
  (`packages/envoy/internal/dispatch/store/test_groups.bzl`); and `envoy-go-race/forced-order` on
  one runner, the forced-order targets, whose forced-order.sh passes -race to the host go itself.

`envoy-go-alone` runs the rows whose assertion is a bound on how long something takes, on a runner
nothing else loads, since beside a leg's other packages such a row measures the load as much as the
product. Each of the twelve unit packages defines a `go_test_part` target with an anchored
`-test.run` for its alone rows while the package's own `go_test` skips them, held in step by
`.github/scripts/go_name_lists.py` (rules 1, 3 and 4); the race packages' alone parts name the xid
window rows by their prefix and the API's bound by name, the xid rig's part runs its whole
package, and the legs' `natscallout_test` runs the auth service's restart storm too:

- the unit packages' rows whose bound, measured from the test's own clock, is under twice its
  slowest reading (forty-three tests in twelve packages, read over paired runs);
- the rows of the plain run the race build cannot make that a load on the runner can fail (every
  xid window test, the xid rig's own tests, the API's 200 ms bound on the issue list, and the auth
  service's restart storm), with the documents package running under Go's cleanup detector.

It pulls no test image ([below](#why-envoy-go-alone-pulls-no-test-image)).

Measured with these legs on their own ubuntu-24.04-arm runners, each with its job's setup
(throwaway run 45676312472): the unit legs took 607, 532, 398, 413 and 233 s as jobs, setup 76-90 s
each; the race legs, with the listener whole in one, 1,057, 577, 671 and 362 s, before the
forced-order steps' minute in the last. cmd/listener ran 902 s alone, 226 serial tests summing
781 s and 698 parallel ones 824 s at its -parallel 8, so its tests are split in two groups,
modelled at 442 s each.

The Dispatch store and delivery then shared a leg, and the store set the job's time: in the 12
green merge groups of 2026-11-27 10:48Z-16:49Z that leg was the longest of the five every time,
639-715 s as a job, the store's package 583-654 s and delivery's 511-537 s beside it. Both
packages spend most of that in their serial tests, which wait rather than compute: in throwaway
run 46045787549 (main 45c293ad, vmstat every 2 s and each test process's CPU time) the store's
serial tests took 362 s of its 630 s with its process using 0.38 of a core, and delivery's 459 s
of its 530 s at 0.09 of a core; the listener's legs and the bus's are the same shape, their
serial tests at 0.03-0.11 of a core. Serial tests of one package cannot run beside each other, so
the store's are split in two groups, each a leg of its own, and delivery moves beside the NATS
auth service, whose leg was idle as well.

The rules the legs keep under Bazel are the daemon's
([ci-job-daemon-go.md](ci-job-daemon-go.md#why-the-daemons-tests-run-in-legs)): every target lands
in a unit, `bazel/test-inventory.sh` and `.github/scripts/ci-bazel-jobs.test.sh` hold every test
target to a unit, `.github/scripts/go_name_lists.py` holds every `-test.run` / `-test.skip` pair
and every `!race` / `raceEnabled` test to a plain unit, `bazel/bazel-select.sh` spreads reached
targets across legs with none dropped, and ci-ok reads the legs through ci.yaml's envoy-go and
envoy-go-race ([below](#a-job-split-into-legs-is-judged-through-its-caller)). Two more rules are
envoy's own:

- **The NATS auth service runs in both `envoy-go` and `envoy-go-race`.** Its hold rows read the
  broker's hold row from Postgres and skip without it, and `envoy-go` counts its database skips,
  so its native plain leg includes it beside its race run in `envoy-go-race`.
- **Every package of the skip counter's table is covered by the native unit legs.**
  Each leg counts skips through `database-skips.sh --count-table` over its complete package list.
  A leg with no table package prints `database_skips=NONE`.

What it costs: each leg repeats its setup, about 80 s for a unit leg and 65 s for a race leg, so
the legs use more runner minutes than one runner per suite would.
Standard runners on this public repository bill no money; the cost is runner concurrency.

## A job split into legs is judged through its caller

ci-ok needs the ci.yaml job that calls a legs file (daemon-go, envoy-go, envoy-go-race,
envoy-go-race-api, envoy-go-race-docs), and GitHub makes that caller's result out of every job of
the called file: a job that failed fails it, and a cancelled one fails it too. A job that its own
`if:` skipped fails nothing.
Native fallback legs have no unit-presence condition and always run their static matrices.
Modelled jobs read their own units' presence in `bazel_units`, with the existing fail-open term
where their workflow declares it.
ci-ok.sh fails a selected
caller that did not succeed, and `.github/scripts/runner-shutdown.sh` reads the legs' own check
runs, under the caller's name, for a runner the platform shut down.

No job of those files waits for the legs only to restate their result: no ruleset requires a
check-run name of the legs' callers (main's requires `ci-ok` and `pr-title`), and such a job
waits for a runner of its own on the run's critical path.
`envoy-go-race-api-database-skips` still waits for its modelled legs to count their combined
database skips, because the package's tests can fall in several selected legs.
The native `envoy-go` unit legs count their own complete packages directly.
`.github/scripts/ci-ok.test.sh` holds each caller to its combined verdict and permits only
the modelled unit-presence and existing fail-open conditions inside a split workflow.
It also hands ci-ok.sh
each caller's result as GitHub would make it: a failed caller fails ci-ok and names it, a failed
caller whose leg the platform killed reads as a runner shutdown, and a caller that succeeded
passes.

## The gorilla/websocket hold

The root go.work is the one list of Go modules (packages/daemon, packages/envoy,
packages/envoy/infra and tools), so every go command of the repository selects versions in one
resolution, and Bazel's go_deps reads the same go.work (its `go_deps.from_file` line in
MODULE.bazel): go and Bazel build with the same version of each module. One module is held below
what the requirements select. github.com/gorilla/websocket stays at
v1.5.4-0.20240701034025-d67f41855da4, the version the
pinned ygo fork requires (packages/envoy/go.mod, the comment above its ygo replace). The daemon's
k8s.io/client-go requires v1.5.4-0.20250319132907-e064f32e3674, which the version selection would
take, and with it ygo's closing handshake ends on a reset (the fork's RELEASE_NOTES.md).

`replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4`
holds it, written where each kind of build reads it:

- The root go.work, for every build in the workspace: CI's Go jobs, the issue pods' checks, the
  daemon's release builds, the release builds of envoy-listener and agent-secrets
  (.github/workflows/release-envoy-listener.yaml runs them in packages/envoy, under the root
  go.work), and the worker image's go and go-notices stages (packages/daemon/docker/worker.Dockerfile
  copies go.work). go_deps applies a go.work's replace after its version selection, so Bazel's
  targets build the held version too.
- packages/envoy/go.mod, for the builds with no workspace: the server image
  (packages/envoy/docker/Dockerfile copies packages/envoy and no go.work) and the GOWORK=off builds
  of .github/scripts/build-envoy-command.sh.
- packages/envoy/infra/go.mod, for the heldport wrapper image's build in module mode.
- packages/daemon/go.mod, for a build of the daemon with no workspace, though no shipped one runs so.

A requirement alone would not hold it: `go work sync` writes the version the workspace selects
into each module's go.mod, which a build with no workspace then selects. A replace is not synced.
In every one of those modes `go list -m github.com/gorilla/websocket` prints the held version
after its `=>`. The daemon itself links no package of gorilla/websocket (`go list -deps -test ./...`
in packages/daemon names none), so the hold moves what packages/envoy and packages/envoy/infra
link, not the daemon.

The hold ends with a fix of ygo's closing handshake for the newer gorilla, cut in
cybermonklabs/ygo: then the four replace lines go, and the selection takes the newer version again.
An envoy test that fails at the held version is fixed in envoy or in the fork, never by a second
resolution: a go.work of a module's own would give go a version selection that Bazel's one go_deps
cannot follow.

## What envoy-go-race-impossible runs in its plain run

The step "Test what the race build cannot run at all or at full size" of envoy-go-race-impossible
(.github/workflows/ci-job-envoy-go.yaml) runs the tests the race detector makes impossible that
hold no bound on the wall clock, which the race job of each of these packages therefore cannot
make, so envoy-go keeps a plain run of exactly them: internal/bus counts HoldsSeed's allocations,
which the race runtime's own allocations would be counted into; the API's priorities read's four
tests run over a corpus of production's counts (15,771 issues, 699,947 events), whose seed is heavy
work, and the bound's test prints read times, which the detector stretches; the API's read route
judges a document of 1 MB in bounded work
(TestTheReadRouteJudgesADocumentOfOneMebibyteInBoundedWork, spec_form_bound_plain_test.go), a ratio
of the judging thread's CPU time and of the process's heap allocation between a broken document and
a clean one, which the detector's shadow memory and instrumentation change; and the documents
package measures the heap a room keeps, which the detector's shadow memory and instrumentation
move, and holds three regressions at a size that cannot shrink: an upload past the decode cap of
1 << 20 items (TestAnUploadPastTheDecodeCapRebuildsTheDocument), which took 150.3 s and peaked at
1.6 GiB under the detector; the decisions step's write past that same cap
(TestTheDecisionsStepRebuildsASpecWhoseNextWritePassesTheDecodeCap); and a settlement
that stamps 150,000 blocks, more than ygo's default pending queue of 100,000
(TestASettlementStampsMoreBlocksThanYgosDefaultQueue), which grew the binary by about 2.7 GB under
it. None starts a goroutine of its own, and the parallel tests of
their shared code stay in the race build. Those are out of the race build altogether
(//go:build !race), and the two render-reuse storms run fewer seeds and fewer edits under it
(raceEnabled), so this is their full-size run. The API's two tests of the work of the walks of the
list of terms read raceEnabled too: the race build walks each of their sizes and holds what each
walk found, and the API's target in the step (`api_norace_test`) counts each walk's statements in a
build of the package's tests with coverage counters (spec_form_terms_counted_test.go), on the
service's Postgres, and runs the 1 MB bound. On the same Postgres it runs the API's three tests
of the fill of the fields priority_members stores (`//go:build !race`): the priorities read keeps
its answer while the fill runs, and answers as the walk over a row of an issue gone before it, on
the corpus of production's counts its binary builds (priority_read_fields_fill_test.go), and the
cost of an append beside the fill, which skips unless DISPATCH_APPEND_COST is 1
(priority_members_append_cost_test.go). The API's second target in the step
(`api_pg_stat_test`) runs the four on the Postgres the job's step "Start a Postgres that preloads
pg_stat_statements" starts (DISPATCH_PG_STAT_DATABASE_URL, which the target's env names as its
server's variable, storetest's DatabaseURLFromEnv): the bound's test reads each statement's
database time from pg_stat_statements, which a server loads only at its start, and the service
starts on the one command line every Postgres service is held to, which does not preload
pg_stat_statements. The four assert no time: the
bound's test holds the answers of the reads it times, their shape under each plan (the statements,
the round trips and the event probes) and each form's buffers on the generic plan against the plan
for its values, and prints their times, which c-both-forms' step, outside CI, holds to the bound,
and the other three hold answers, walks and buffer ratios on clones of the corpus the first of them
builds once per test binary (storetest.OpenFrom), so they run in its go test, on the same server. On
a four-CPU build pod (c4d-highmem-8, INFRA-5791), the bound's test
(TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan) took 93.7 s for the corpus's build and its
840 reads, TestThePrioritiesReadKeepsItsPlansWithAProjectNamed 3.2 s,
TestThePrioritiesReadWalksIssuesOnceOnTheCorpus 42.2 s and
TestThePrioritiesReadAnswersAsTheMergeBaseAnswers 12.3 s, 151.4 s for the package's run. The
documents package's target runs under Go's cleanup detector (`GODEBUG=checkfinalizers=1`), as
`envoy-go-race-docs`'s run of the rest of it does, since it is the one package that registers a
cleanup. The rows of that run that a load on the runner can fail (the xid window tests, the xid
rig, the API's issue-list bound and the auth service's restart storm) run alone in
`envoy-go-alone`.
The 1 MB bound stays here: its heap ratio reads only its own process's allocations, and its CPU
ratio measured 1.1 times the work against its bound of 3 with all four test binaries running at
once.
The test binary runs it, a serial test, before any parallel test of its package starts. The API's
mention sender claim model is out of the race build too, and runs in a job of its own,
`envoy-go-claim-model`; the API's source guards, and `one_expression_guard_test.go` beside them,
carry that tag as well and run in `text-checks`. `.github/scripts/go_name_lists.py` (rule 3)
checks that every `//go:build !race` test and every `raceEnabled` test of a package in a race unit
is covered by a plain unit, so a test added to either and missing from a plain target fails CI
naming it.

The step's one `bazel test` runs the unit's four targets (`bus_norace_test`, `api_norace_test`,
`api_pg_stat_test` and `docs_norace_test`) at the same time, as Bazel runs the test targets it is
given when no `exclusive` tag holds one apart.
That is safe because none of their tests holds a bound on the wall clock, and the rows that a load
on the runner can fail stay in envoy-go-alone, as above. Each moved row is still a serial test in
its own test process, so no other test runs in that process while the row reads its heap or its
thread's CPU time. Each target keeps its own test log and events file, `-test.run`, GODEBUG and
database URL, and runs under the step's 8-minute `--test_timeout`.
The test, step and job timeouts are derived in
[the workflow's timing note](ci-job-envoy-go.md#why-the-race-impossible-step-and-job-have-these-timeouts).
`bazel test` names each target that failed and fails the step if any did.
Running all four targets in one step lets the pg-stat target's 223 s run beside the others
rather than after them.

## Why envoy-go-race-impossible starts a second Postgres

The priorities read's four tests over its corpus of production's counts run on a Postgres that
preloads `pg_stat_statements` (`//packages/envoy/internal/dispatch/api:api_pg_stat_test`): the
bound's test reads each statement's database time from it, and INFRA-5791's checks run the four
on such a server. A server loads that module only at its start, and the job's Postgres service
starts on the one command line .github/scripts/postgres-service-settings.sh --command prints,
which check-workflow-files.sh's rule 7 holds every Postgres service to and which does not load
pg_stat_statements. So envoy-go-race-impossible's step "Start a Postgres that preloads
pg_stat_statements" (.github/workflows/ci-job-envoy-go.yaml) starts one more Postgres, from the
service's own image, which the runner already holds, on port 5433, with the settings those checks
name, and holds it to preloading the module before the step "Test what the race build cannot run at
all or at full size" runs the four on it. That image preloads pg_textsearch
(.github/pgvector-textsearch/pgvector-textsearch.Dockerfile), and the step's
-c shared_preload_libraries argument replaces the image's own preload, so the argument names both
modules and the step's guard checks that exact list. Its 3 minutes bound the seconds a server takes
to start.

## The round trips of each envoy-go job's Postgres

"Time round trips to the idle service and start the round-trip probe" builds the probe and measures each Postgres service before the tests start.
It measures the published `localhost` port the tests use and the direct container address, so their difference can show the cost of the published port's proxy.
It then starts one sampler per service, with a round trip on each path every 200 ms, or every 1 s in the `natslive` job because 200 ms sampling slowed `natslive` beyond its spread.
"Report the round trips" runs even if a test failed, stops the samplers, and prints their summaries and the file row counts.
The job uploads the measurements in `pg/roundtrips-<service>.tsv` in its go-test-events artifact.
`pg/services.tsv` maps invocations that use another server to its service name; the other invocations use `postgres`.
The `race-impossible` job is the only one with a second Postgres, `pg-stat-statements`.
The reader, `.github/scripts/go_cpu_record.py roundtrips`, matches each CPU row to an invocation: a Bazel unit's events file (`.github/actions/bazel-test` writes one per executed result of a target, `-<run>-<shard>-<attempt>` at the end of its name) holds the CPU rows its window was taken from, and any other events file holds a row of its package whose start is in its time window.
Where two such windows of one package overlap, the row goes to the file whose events ran at least one of the tests the row's `-test.run` names and no other top-level test.
A row still ambiguous or unmatched makes the reader exit 1.
`pg/mode.txt` records the mode because the run API does not return dispatch inputs.

The `round-trips` choice defaults to `default`, the mode used on pull requests, merge groups and the daily run.
`plain`, `delay-0.5ms`, `delay-1ms` and `sample-alone` add a mixed SQL and wall-time control to the idle measurements, except in `alone`.
The delay modes add 0.5 ms or 1 ms of delay after the first idle measurement and repeat it with the delay in place.
They put the delay on the host end of each Postgres container's virtual Ethernet link: both the published port and the direct address reach the container over that link, so the tests and the probe take the same delay without any URL changes.
The `alone` job normally takes only the idle measurements so the sampler does not compete with tests that measure time on an otherwise idle runner.
`sample-alone` starts the sampler in that job too, so a dispatched comparison can measure what adding it costs.

## The CPU time of each envoy-go test binary

Each Go job of `.github/workflows/ci-job-envoy-go.yaml` records, for each test binary it
runs, the package, the wall seconds and the user and system CPU seconds, so that a job's time can be
split by package and compared across the runners of one label, whose CPUs differ.

The unit legs run native `go test`, whose `GOFLAGS=-exec=...` sends each test binary through the wrapper.
The other four jobs run their tests under `bazel test`, so `GOFLAGS=-exec=...` reaches no test binary of those steps.
Each `.github/actions/bazel-test` step names `.github/scripts/go-cpu-exec.py` in
its `go-cpu-exec` input, and Bazel runs every test of that step under it
(`--run_under=<wrapper> --bazel`).
In that form the wrapper writes a row for each `rules_go` test executable alone, naming the
package of the target Bazel runs as its cwd and `go test`'s name for that package's binary, so the
readers below read a Bazel run's rows as they read `go test`'s; a harness or a Bun test runs with
no row.
The rows go to `$RUNNER_TEMP/go-test-events/cpu/` through `GO_CPU_DIR`, which a
sandboxed test may write (`--sandbox_writable_path`), and "Upload the go test events" carries
them.
The same action reads the `test.log` of each Go test result Bazel executed, written under `-test.v=test2json`, with `go tool test2json -t`.
It writes one `*.jsonl` per executed result under `$RUNNER_TEMP/go-test-events/`, whether or not `go-cpu-exec` is set, and none for a result it reused.
Each test's `Elapsed` comes from its own result line.
The package's terminal `Elapsed` is the BEP result's `testAttemptDurationMillis` divided by 1000.
The events carry no `Time`, so `go_cpu_record.py` still takes each Bazel invocation's window from the binary's CPU rows (`bazel_window`).
For that invocation, `InvocationRow.wall_s` is the BEP test time, not the converter's wall time.
These events feed "Upload the go test events", `go_cpu_record.py coverage` when CPU records are present, and any `.github/actions/dispatch-results` step whose `report:` names them.
Go-test callers install the pinned Go before bazel-test.
Non-Go callers need no Go toolchain.
A leg whose share of a unit holds no Go test target keeps no `*.jsonl`, and passes.
A Bazel test that runs `go test` itself gets no `GOFLAGS` from the job, so the binaries it runs
write no nested row. `.github/scripts/go-cpu.test.sh` holds the wrapper to passing arguments and
exit status unchanged.
Two steps around each job's tests print what the rows add up to:

- "Record the runner's facts and start its CPU sample" (`.github/actions/go-cpu-start`), right after
  the cache restore, runs `go-cpu-runner.py start`. It prints one `go-cpu runner:` line (the CPU
  parts and their counts, the CPUs the job may use, the memory, the kernel, a fixed SHA-256 probe on
  one CPU and on all of them, the Go build cache's entries, GOFLAGS and the CPU model) and the raw
  lscpu and /proc/cpuinfo in a collapsed group, keeps the same under
  `$RUNNER_TEMP/go-test-events/cpu/runner/` with /proc/stat as the job's start, and leaves a sampler
  appending /proc/stat's cpu line there every 2 s. envoy-go-alone starts no sampler
  (`sampler: "false"`): its rows measure time on a runner nothing else loads, and the sampler would
  be one more process there.
- "Report the CPU time of each test binary" (`.github/actions/go-cpu-report`), the step before the
  job's "Upload the go test events", runs `go-cpu-runner.py report`. It stops the sampler, keeps
  /proc/stat as the job's end, and prints the `go-cpu job:` line, the rows summed by class, and the
  `go-cpu usage:` line, the CPU the whole machine used between the two steps, with the build cache
  entries the job added and the CPU of the job's Postgres containers (the service, and
  pg-stat-statements in envoy-go-race-impossible). The upload then carries the rows and the
  runner's files in `cpu/` of the artifact `go-test-events-<job id>`, beside the `*.jsonl` events,
  so a reader of the events reads only `*.jsonl` and a reader of the record only `cpu/`.
  "Report the CPU time of each test binary" saves `cpu/runner/stat-end.txt` whether or not the start step ran, so `cpu/` holds a file in every job that reaches it, and the upload, which fails only on a directory with no file, passes a job that kept no `*.jsonl`.

The report only measures: it runs under `if: always()`, so a failed or cancelled job is measured
too, with `continue-on-error: true`, so it fails neither the job nor its ci-ok report, and with
`timeout-minutes: 2`. The start's `timeout-minutes: 1` bounds its probe, which hashes 256 MiB once
and once on each CPU, and its `continue-on-error: true` keeps a start that runs past that minute
from failing the job or its tests, since no test result may depend on the record. Each job keeps
`main`'s ceiling (`.github/ci-budgets.md#the-budgets-note`), which counts those 3 minutes: 45 for
`envoy-go-legs` and `envoy-go-skips`, 27 for `envoy-go-race-impossible`, 60 for
`envoy-go-natslive`, 195 for `envoy-go-alone`, and 33 for `envoy-go-checks` (which runs no
`go test`, its report printing the usage line alone with `rows: "false"`). Each retried step in
those jobs carries its own `timeout-minutes` fitted inside its job's limit less other measured
work.

## Why envoy-go-alone pulls no test image

envoy-go-alone runs no row that starts a container, so it has no "Pull test container images" step
and does not set `TESTCONTAINERS_RYUK_DISABLED` (no job of envoy-go installs Bun; see "No job of
envoy-go installs Bun" above). Its Bazel step passes no `--config` that sets a build tag, so the
NATS rig's container half, built only under `natslive`, is not compiled, and the starters of the
two rigs an untagged build can link, internal/testpg's `URL` and internal/tests3's `Start`, have
no caller in the rows' packages. At main the pull took 7 to 8 s of each run (jobs 140853846659 and
140850239615, of runs 46104362970 and 46103162044). A row that comes to need a test image brings
the step back.

## The envoy-infra module, its workspace and its live tests

The envoy-infra Pulumi plugin's module (packages/envoy/infra). The root go.work binds it with
packages/daemon, packages/envoy and tools, so every go command of ci-job-envoy-infra-go.yaml runs
at the one resolution of the repository, as Bazel does
(.github/ci-notes/ci.md#the-gorillawebsocket-hold). Two jobs call that file
(.github/ci-notes/ci.md#two-jobs-that-call-one-file).
envoy-infra-build checks the module's format and runs its unit tests under the race detector.
It vets the module, including the files behind the live-test tags (pulumilive, natslive), as linux and as darwin compile them.
Its quoted-path proof runs one head sample under each TMPDIR forcing (a space, a single quote and a question mark).
These builds, vets and fast tests run on a pull request (3.0 minutes).
The unit tests start no container. envoy-infra-go runs the natslive files against real
nats-server and Postgres, on testnats.Image, testnats.HubImage and testpg.Image, pulled first
for the reason .github/actions/pull-test-images gives: a slow suite (14.0 minutes at the 90th
percentile as the one job it was), held back behind its `envoy_infra_go` output
(.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request). That step runs only
the tests the tag adds, in one Bazel run of the three packages' targets: envoy-infra-build's "Vet and race-test envoy-infra" step
runs every untagged test of core, seed and gcp, so the `envoy-infra-go` unit derives its test
filter at run time with `.github/scripts/go-tagged-tests.sh` (reading the tests' own build tags,
not changed paths). Each `bazel test` target gets `--test_timeout=1500` (25 m), which
fires before the runner cancels this job at its 32-minute ceiling, so a hung test prints the dump
that names it. The gcp natslive tests pull no image: they install helm, nats-server, the config
reloader and the exporter with `go install`, at the versions the clustered hub runs, and render
the bundled chart from the path in the hub's registration. The per-target compile runs in the lint
job's notices step.

## The checks whose subject is text: each module's internal/textcheck package, the Dispatch

The checks whose subject is text: each module's `internal/textcheck` package, the Dispatch API's
static source checks, which read the module's own source, and the two pure pins of
`packages/daemon`'s supervise table. The job also runs each test whose data is the whole tree
(`//:tree`) and that lint does not run itself, in a target apart from its package's other tests,
so a change anywhere runs those tests and not the rest of their package. None of them opens a
database or starts a container, so the job carries no service and no `bun install`, and the
three Go lanes (`daemon-go`, `envoy-go` and `envoy-infra-build`) exclude those targets from their
units (`.github/scripts/go_name_lists.py` holds the split targets in step). Because those targets
depend on the trees they walk, Bazel selects this job whenever a checked text changes, and on
every change for the whole-tree tests, which is why the job is kept this cheap
(`.github/workflows/ci-job-text-checks.yaml`'s header).

## The race lane: what it runs, why it is three jobs, and what is not in it

The race lane: delivery (its intake handler reads the routing settings the poll loop
publishes, from NATS's delivery goroutine), the Dispatch store (the pool's one-connection
guard, and the hold mark of its own each concurrent read takes), the bus (two connects on one
SOCKS5 dialer record each dial's error in one record and read it back,
TestConnectsSharingADialerRecordItsLastError), the listener, where the role claim watcher, the
session and interest watchers and the request handlers meet, with the role claim view, its
lock and its epoch in the registry store and the watchers' completeness and rescans in kvwatch
(INFRA-141), the session cache, whose reads take its shared lock beside watcher writes and the
expiry timer's callback as kvwatch's resume point is read while a replaced watcher still
applies, natscred, whose service keeper probes with the connection's options while
internal/bus may be setting its handlers (natscred/probe_race_test.go, which only the race
build compiles, so this lane is its one run), the NATS auth service
(internal/cipher/natscallout), which starts a goroutine per request from nats.go's delivery
callback, counts those waiting for a decision slot and waits them out at Close, the sign-in
code flow (internal/oidc), whose sign-ins and refreshes use one shared x/oauth2 config at the
same time (TestCodeFlowGrantsUseTheDiscoveredConfigWithoutARace checks that use for a data
race), the Dispatch API and the document service - all under the race detector. A read
that walks a live document without its lock races the room's peers, which no ordinary run
shows: envoy-go's unit-test step runs without -race (LEGION-499). The lane sits beside
envoy-go because -race runs these packages several times slower, and each job bounds its test
binaries explicitly: `--test_timeout` for Bazel targets, `-timeout` for the native document-service legs.
`envoy-go` runs none of these packages plain except the NATS auth service,
whose skips its unit legs count, and the test NATS servers: its native package lists omit
every other package of the race lane, and `envoy-go-race-impossible` / `envoy-go-alone` run the
handful of `//go:build !race` and `raceEnabled` targets that the race detector makes impossible or
shrinks, held complete by `.github/scripts/go_name_lists.py` (rule 3).
The lane is three jobs: envoy-go-race (delivery, the Dispatch store, the bus, the listener,
the registry store, the session cache, kvwatch, natscred, the NATS auth service, the sign-in
code flow and the test NATS servers), envoy-go-race-api and envoy-go-race-docs, whose notes,
.github/ci-notes/ci.md#why-the-document-service-runs-alone-under-the-race-detector,
say why the document service runs alone.

api sits apart, on a runner of its own, because isolation is what made it fast: sharing a
runner, the race binaries contended for the four vCPUs, and alone api fell from 1099.487 s to
746.718 s. The packages left in envoy-go-race shared one runner until their sum, about 4,000 s
of package time over four slots, set that job's 20 minutes; they now run in six legs, a runner
each, the listener's tests split over two of them and the Dispatch store's over two more
([why](#why-envoys-go-tests-run-in-legs)). Running a heavy package apart also reads its seconds
as its own job's, and leaves the others' numbers standing when one is red.

envoy-go-race-api's tests drive the Dispatch store, so its job carries the lane's Postgres
service.

pmdoc is not in this lane: its tests run plain only, in envoy-go's unit-test step
(INFRA-1408). It sat here because LEGION-571's flakes - pmdoc's own under -race and load, not
a race in production code - cost three review rounds when nothing ran the package under -race
before a PR claimed it. Its product code is still race-instrumented wherever a race job
compiles it, since envoy-go-race-docs imports pmdoc; what went is the second, race-built run
of pmdoc's own tests.

Of this lane's jobs, envoy-go-race-api alone installs Bun: the API's
TestAReadingIsAChildNodeOfTheDecisionItReads runs this tree's dispatch command under it. pmdoc's
Go tests read committed fixtures without Bun; the fixture check and the differential that uses the
browser editor run in envoy-go-build. The delivery, bus, natscred and auth service tests run NATS
in the test process (internal/testnats), so no job here needs a container runtime of its own.

Delivery, the Dispatch store, the bus, the listener, the registry store, the session cache,
kvwatch, natscred, the NATS auth service, the sign-in code flow and the test NATS servers run
across envoy-go-race's listener, packages and store legs.
The Dispatch store's tests take their databases from
`packages/envoy/internal/dispatch/store/store_test.go#testDatabaseURL` and delivery's from storetest.Open
(`packages/envoy/internal/dispatch/store/storetest/storetest.go#Open`), each of which reads
DISPATCH_TEST_DATABASE_URL and skips without it, and
`packages/envoy/cmd/listener/dispatch_resolution_test.go#migratedDispatchDatabase` gets its database through internal/testpg, so the
legs carry the lane's Postgres service; the registry store itself is the NATS KV view, and
natscred's, the auth service's, the code flow's and the test NATS servers' tests open no store,
so they need none.

`packages/envoy/internal/dispatch/store/search_text_test.go#TestSearchTextKeepsEveryLexeme` reads
a fixed corpus, testdata/search-corpus, which the store's test target names in its data.
A change to Markdown elsewhere in packages/envoy does not reach the store's tests through it.

## The mention sender's claim model alone, on a runner of its own

The mention sender's claim model alone, on a runner of its own: its search takes every core
the runner has for as long as it runs, which beside envoy-go's other steps would put its
minutes on theirs and theirs on its deadline. Its rules' test opens the store, so the job
carries a Postgres service.

## Why the document service runs alone under the race detector

The document service alone, under the race detector, with a deadline of its own. It is by far
the slowest package of the race lane - 1773 s of the 1842 s the first step of envoy-go-race
spent on main at 14d907b6 (job 123461966609) - and sharing a 30-minute step with the other
five groups left it no headroom: that step died on go test's own deadline at job 123503246603.
The suite runs whole on every admitted call, in three native `go test -json -race` legs.
The event and lane-label policy decides admission, not a source-path filter.
No Bun: no test file here runs it. It runs under -race because a read that walks a live document without its lock races the room's
peers, which no ordinary run shows
(`packages/envoy/internal/dispatch/docs/live_read_race_test.go#TestReadsOfALiveDocumentRunBesideItsPeers`,
LEGION-499).

The same run is the package's run under Go's cleanup detector: GODEBUG=checkfinalizers=1 makes
the runtime report a cleanup or a finalizer whose closure or argument reaches the object it is
attached to, a cycle that keeps that object alive for the life of the process and so holds this
package's memory. This is the only package of the
repository that registers a cleanup, so no other job needs it. The detector is the runtime's own
bookkeeping and runs beside the race detector in one process, so no job runs the package again
for it: the job envoy-go-docs-finalizers that ran all of its tests a second time, plain, for this
detector alone (994.286 s, job 137289139624, against 1770.949 s for this run, job 137289139255)
is gone.
The package's TestMain count of the services its tests left alive, which that job ran with -v
to print, prints here too, since -json streams the binary's own output (`docs: 1286 services
built, 0 still alive` in job 137289139255), and fails the run as it did there. What the race
build cannot run or runs shrunk runs plain, under the cleanup detector too: the room-memory bounds,
the upload past the decode cap, the settlement that stamps more blocks than ygo's default queue
and the full-size render-reuse storms in envoy-go-race-impossible's step "Test what the race build
cannot run at all or at full size", and the xid window tests, whose gap bound only a plain build
judges, in envoy-go-alone's step "Test the timing-sensitive and xid-window rows, alone",
on a runner nothing else loads.

## The real-process memory tests, and why they are a job of their own

The real-process memory tests (packages/envoy/cmd/dispatch, LEGION-481) start Dispatch processes,
drive them over HTTP or the document websocket and measure resident memory from /proc or live
heap from the collector's trace. The suite once took envoy-go red at go test's default ten-minute
deadline (run 37116639565). The tests build only under the `memory` tag, which the step sets with
`--config=memory`, so envoy-go's unit run leaves them out and this job runs them with its own
deadline (`--test_timeout`). It runs only the tests the tag adds: the tagged
build of the package's test target holds its untagged tests too, which envoy-go's unit has run
already, so the step's `--test_filter` comes from .github/scripts/go-tagged-tests.sh, which reads
the names off the source at run time. The assignment is a line of its own: under bash -e it
carries the script's exit status, so an empty or refused list fails the step before Bazel runs.

The called file's second job, dispatch-memory-cistore, runs the CI store's memory test the same
way, under the same tag and with its `--test_filter` from the same script, as the job's second unit,
cistore, beside the first, dispatch-memory, which runs the server's. The test, in
packages/envoy/internal/cistore/heap_bound_test.go, fills a CI bucket of 53,232 and then 106,464
records of 116 check runs each, 3.3 GB on disk, on a NATS server it runs in a child process, and
reads the store's live heap and the test process's resident memory at each count. Its bucket
would hold up envoy-go's unit leg, which runs the package's untagged tests in about 25 s, for
minutes. Its fill fits ubuntu-24.04-arm, with 4 CPUs, 16 GB of memory and 14 GB of disk for a
public repository, so the job runs on that runner, as dispatch-memory does, with no Postgres
service, which the test does not use. It runs beside the server's memory tests rather than after
them: run one after the other in one job, the two steps took dispatch-memory to a median of 10.1
to 10.4 minutes in merge groups, over the 10-minute aim, and the CI store's step took 94 s of
that. The two are two units rather than two legs of one unit: a unit's
legs are one job's matrix, each with the same services and steps, and each takes a contiguous run
of the unit's reached targets in label order, so every leg would start the Postgres service only
the server's tests use, and run whichever of the two targets the reach put on it.

## The Dispatch server's two-process tests

The two-process tests (packages/envoy/cmd/dispatch/multiprocess_test.go, INFRA-66): each row
starts two real envoy-dispatch processes against one Postgres and one NATS - which is what
production runs - and drives them over HTTP, their own logs and NATS's own consumer and
stream reads. They build only under the `multiprocess` tag, so envoy-go's unit run leaves
them out, and they are a job of their own for the reason dispatch-memory is: envoy-go's unit
step runs under go test's default ten-minute package deadline, which the memory tests
already took red at 600 s (run 37116639565), and one row here waits out a durable hand-over
or a maintenance loop's tick, tens of seconds each. Each row's NATS runs in its own test
process (internal/testnats), so the job needs no container runtime of its own. It runs only
the tests the tag adds: `-tags multiprocess ./cmd/dispatch` would run the package's untagged
tests a second time, envoy-go's unit step having run them already, so the -run comes from
.github/scripts/go-tagged-tests.sh, which reads the names off the source at run time. The
assignment is a line of its own: under bash -e it carries the script's exit status, so an
empty or refused list fails the step instead of running -run "", which matches every test.
The rows run beside each other, up to the package's eight process slots at once
(cmd/dispatch/process_slots_test.go): run one after another they took 13 minutes, nearly all
of it waiting, with the runner's four cores 91% idle.

## The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts

The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts
an envoy-dispatch of an earlier build and one of this tree against one Postgres and one NATS,
which is what a rolling release runs, and drives each build's CLI, stored documents, document
socket and bus traffic against the other (cmd/dispatch/README.md, "Two builds at once"). They
build only under the `twobuild` tag and are a job of their own for the reason
dispatch-multiprocess is: a row waits out durable hand-overs and settings polls, tens of seconds
each, and the earlier builds are built here first. Most rows run the previous build, the newest
legion-envoy-v* release in the history of origin/main, or the commit a dispatch names
(#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone); build-dispatch-build.sh resolves it,
which needs main's history and the release tags, and builds it from `git archive`. The job checks
out its own commit alone and then fetches main and the release tags with their history but none
of their files (`--filter=blob:none`), which `git archive` fetches for a commit when it builds it:
the whole repository, 3,242 branches and 3,710 tags on 2026-11-23, took the checkout to its
2-minute budget in three merge groups that day (the workflow's comment has the numbers).
The first-rollout row runs the first-rollout build instead, the newest release before the first
that registers its schema numbers: the job pins it by its commit (FIRST_ROLLOUT_COMMIT), the
resolve step fails when its tag, legion-envoy-v30.20.2, names another commit, and the job builds
it the same way.
Each build is cached by its commit and the hash of the script that built it. The script removes
the archive it built in (src/) once it has copied the parts out, since the test reads only those
parts, so the entry holds the build alone. The `!<dir>/src` line the cache steps' path lists
carried before left nothing out: actions/cache resolves its list with @actions/glob and
`implicitDescendants: false`, so `<dir>` yields that one directory and tar archives it whole (a
round trip of a `!` line under a listed directory kept every file it named: run 45722872215, job
139585272669). The job restores each and
saves neither: .github/workflows/ci-caches.yaml's dispatch-builds job builds both on a push to
main, and again when release-envoy-listener.yaml has tagged a release (it dispatches
ci-caches.yaml with `only: dispatch-builds`), and saves them in main's scope, which every pull
request and merge group reads; its dispatch-builds-superseded job then deletes main's older
entries of each build and every entry of it on any other ref, three of each build a run at most,
as refill-superseded deletes. The job saved them itself before,
in the scope of its run's own ref, where a merge group's entry is read by no later run and a pull
request's by that pull request alone: on 2026-11-23 25 such entries held 12.2 GB of the
repository's 25 GB cache and main held none, and on 2026-11-22 308 of 351 successful jobs built
the previous release again (107 s at the median, against 11 s to restore it). A run that resolves
a release main holds no entry of (one tagged minutes ago, or an older one a pull request's merge
base still names) builds it. Each row's NATS runs in its own test process (internal/testnats), so the job
needs no container runtime of its own. Then the browser half
(packages/dispatch/e2e/cross-build.multiprocess.e2e.ts), which runs twice: the browser suite's
two-process mode with Dispatch B run from the previous build's envoy-dispatch and web dist, and
from the first-rollout build's, and each direction's page served by one build against the other
build's server. The browser unit runs its two targets sequentially with `--local_test_jobs=1`.
Each writes under a directory of its own beneath e2e/test-results: Playwright empties its output
directory when it starts, so a shared directory would let the second run delete the first run's
artifacts (packages/dispatch/BUILD.bazel). Playwright installs as it does for dispatch-browser-multiprocess,
and the rows get a database of their own, since they truncate it. The called file's
dispatch-two-builds-same job also runs the Go suite with this tree's own build as the previous
build, beside this job and not after it, on the runs its own `if:` admits (that job's comment
says why).

## Why the two-builds jobs restore go-envoy-test

Both jobs of ci-job-dispatch-two-builds.yaml restore go-envoy-test and save nothing, as
dispatch-browser.yaml's multiprocess job does. setup-go's own cache is off,
so without a restore their Go steps start on an empty module cache and an empty build cache.
When the two earlier builds come out of their own cache entries, the ceiling step's
`go run ./internal/dispatch/store/cmd/connections` and the twobuild test step are the first
go commands of the job to compile, and they compile the set from nothing; without a restore,
the job's retried `go mod download` before them (dispatch://INFRA-1545) fetches every module
of it as well. In the 10 green merge groups after 2026-11-24T08:40Z, the ceiling step (then
called the sizing step, which also restarted the service) took 27 s, against 2 s before, when
the previous build's compile had filled the caches first. In the dispatch-two-builds job of run
45360231949, a run before that download step, the two steps printed 16 and 67 `go: downloading`
lines. Each push to main fills
go-envoy-test with `go test -count=1 -run '^$' ./...` over the envoy module, which builds the
test binary of every package and runs no test, so it holds what both steps' host go builds (the
twobuild test step is a Bazel run, whose test binary Bazel's caches hold). The
restore is a read of an entry that already exists: it adds no bytes to the repository's cache.
dispatch-two-builds-same's "Build this tree as the previous build" reads the same caches: the
modules and the compiled dependencies match, while the tree's own packages, built from the
script's `git archive` directory, compile again, since without -trimpath Go keys a package
outside the module cache on its directory.

## Why the envoy lanes with a database restore go-envoy-test

dispatch-memory and dispatch-multiprocess restore go-envoy-test and save nothing, as the
two-builds jobs do; envoy-go-race and envoy-go-race-api restore go-envoy-race, which holds the
same modules, the ceiling program's objects and their race objects
(.github/ci-notes/ci-caches.md#the-envoy-race-lanes-family). Without an entry, a ceiling step's
`go run ./internal/dispatch/store/cmd/connections` downloads 17 modules and compiles the store
from nothing, 19 to 20 s of the step at the median against 1 s with go-envoy-test restored. Each
push to main fills go-envoy-test with the test binary of every package of the envoy module, so it
holds every module those jobs' host go downloads and the objects of every package it builds
(their own tests are Bazel runs, whose test binaries Bazel's caches hold). Each host-Go lane runs
its retried `go mod download` after its restore and before the ceiling step
(dispatch://INFRA-1545), so a module the entry lacks comes down there, retried, and not inside a
build or a test. The restore costs the entry's download: 17 to 21 s in envoy-go on an arm64 runner
for 676 MiB, the module zips included.
ci-job-dispatch-memory.yaml's second job, dispatch-memory-cistore, which has no database, restores
none: it runs no ceiling step.
Bazel's caches hold the CI store's memory-test binary, built under `--config=memory`.
The job installs host Go for `go tool test2json`, not for its test build.
envoy-session-stall restores go-envoy, 192 MiB in 1 to 4 s, after which its ceiling step
downloaded 9 modules and its tests 2 and none, fewer seconds than go-envoy-test's larger download
would add, so it keeps go-envoy; envoy-go-race-docs, which kept go-envoy for the same reason,
restores go-envoy-race now.

## The server-change soak

The server-change soak (packages/envoy/cmd/listener/server_change_test.go, INFRA-547): it
drives two real envoy-listener binaries over a three-server NATS cluster, with a session
stand-in moved between the servers by lame-duck shutdowns and forced kills and three senders
publishing through the listener, and holds every message to reaching its session or failing
its sender. It builds only under the `serverchange` tag, so no untagged run of the package
builds it, and it is a job of its own because it is slow and serial: it sends for at least a
minute and waits out each server's restart and the JetStream catch-up after it, which, beside
the listener's other tests, would hold up the job that runs them - envoy-go-race, which runs
cmd/listener under the race detector, where it would be slower still. It runs only the tests
the serverchange tag adds, since `envoy-go-race` runs the package's untagged tests already
(the native `envoy-go` legs omit `cmd/listener` so the race lane runs it under the detector): the
-run comes from .github/scripts/go-tagged-tests.sh, which reads the names off the source at
run time, so a second serverchange test added later runs here instead of being left out of a
hand-written list. The assignment is a line of its own: under bash -e it carries the script's
exit status, so an empty or refused list fails the step instead of running -run "", which
matches every test. The cluster runs in the test process (internal/testnats), so the job needs
no container runtime and no database.

## The secrets broker's two-process tests

The two-process tests of the secrets broker (packages/envoy/cmd/cipherd/multiprocess_test.go,
INFRA-236): each row starts real cmd/cipherd binaries against one Postgres - which is what the
broker's Deployment runs once it carries more than one replica - and drives them over real
HTTP and their own logs. They race one refresh token and one device code against both
processes, migrate one empty database with both at once, prove a retag read by one process is
enforced by the other through the reread fan-out, and signal a process to watch it fail
readiness while it serves a request out past the old shutdown budget.

They build only under the `multiprocess` tag, so envoy-go's unit run leaves them out, and
they could not run there in any case: that step runs under go test's default ten-minute
package deadline, which the memory tests already took red at 600 s (run 37116639565), and the
rows here wait out a migration race, a ten-second fan-out window and a twelve-second drain,
tens of seconds each. A job of their own rather than a step in dispatch-multiprocess, whose
Postgres service and shape this copies, so that each runs only on what it reads: the broker's
closure (broker_multiprocess) shares little with the Dispatch server's
(dispatch_multiprocess). They need no NATS and no test-container pull - the broker starts
nothing in a container - so neither step is here. The step runs only the tests the tag adds:
`-tags multiprocess ./cmd/cipherd` would run the package's untagged tests a second time,
envoy-go's unit step having run them already, so the -run comes from
.github/scripts/go-tagged-tests.sh, which reads the names off the source at run time. The
assignment is a line of its own: under bash -e it carries the script's exit status, so an
empty or refused list fails the step instead of running -run "", which matches every test.

## The formal models and the code they cover

The formal-models job runs where Bazel reaches a target of its one unit,
`formal-models/formal-models` (.github/workflows/ci-job-formal-models.yaml), and the job then
runs every model of the manifest, one leg each.
No step runs the unit with bazel test: its targets say what the models read, as
tests/models/manifest.json names it.
`//.github/ci/jobs:formal-models_steps` holds what the models command reads beside the files the
job's steps read; the comment above it in .github/ci/jobs/BUILD.bazel lists them file by file.
The unit's Go comparison targets, `//packages/envoy/modelreplay/fixturelock:fixturelock_test`,
`//packages/envoy/internal/cipher/proxyrules:proxyrules_airlock_test` and `proxyrules_fuzz_test`,
hold each package a comparison compiles and every package it imports, and
`//packages/envoy/internal/cipher/proxyrules:airlock_model` the Lean project.
A change to any of those starts the job; a change to none of them does not.
The select step passes the models command no `--changed-since`, so no run narrows the models to
those a change reaches:
Bazel decides whether the job runs, and one leg for each model keeps one model's cost from failing
another.
A pull request whose changes select it needs no label.

## What formal-models runs

The select job builds the Go command, validates the manifest, runs the fixed-seed fixture
simulation once with the pod's arguments, and prints the selected matrix. The tools module's
unit tests run in text-checks, not here. The select step gives every model of the manifest a leg
of its own at the run's depth, or the models a `formal-models-deep` dispatch names
(#a-dispatch-can-run-the-formal-models-at-deep-depth), as `models select --depth` writes them.
An empty matrix skips the legs. Like every job ci.yaml calls, the select job ends with its ci-ok
report.

Each entry of the selected matrix runs in a leg of its own.
A model has one entry, or, where its depth has `legs`, one entry for each leg, which runs with `--leg <name>`.
The `ci` legs use the bounds and seeds in the manifest and time out after 25 minutes with setup included.
Deep legs time out after 350 minutes;
the simulator draws and reports a fresh seed and deep input families use `GITHUB_RUN_NUMBER`
to choose a shard. One leg's failure does not stop the others.

The leg passes `--enforce-limit` at both depths. If a model reaches its limit for that
depth, the command stops its runs, reports the limit, and fails the leg. A run in a pod
or on a person's machine omits the flag, runs each check to its end, and reports each
model's time against its limit.

Quint legs run simulation and exhaustive TLC where the manifest calls for them. Only a
leg that needs Java installs the pinned JRE and Apalache. Lean legs restore elan and
check their proofs and axioms. The matrix starts PostgreSQL only for Go tests that need it
and installs Bun only for a generator that needs it. The command prints its summary to the
log and to the Actions step summary, and uploads the Go test events on failure as well as
on success.

All jobs run on the standard `ubuntu-24.04-arm` runner. The limit is 25 minutes for the
select job and 25 minutes per selected model's leg at `ci` or 350 minutes at `deep`.
Standard runners in this public repository cost $0 in runner charges.

## The Lean model of the airlock, and why its fuzz run is two minutes

The Lean model of the airlock and the Go code it covers: the model is built, the axioms the
theorems Axioms.lean names rest on are printed and held to the three Lean's own kernel admits, and
FuzzAirlock drives Validate, Decide and Rewrite against the model's program, so a change made
on one side and not on the other fails here rather than in production.

The `ci` depth fuzzes for two minutes because that time counts against the model's five-minute
limit, which the required CI leg enforces with `--enforce-limit`. The deep run fuzzes for 1,800 seconds.
The leg restores the Go fuzz corpus at both depths and saves it only at deep depth on main.
Nothing prunes older corpora:
[the two fuzz corpus families](ci-caches.md#the-two-fuzz-corpus-families) says how GitHub evicts them.

## Why the container smoke test is a job of its own

The container smoke test, the envoy-infra plugin's live tests, and the image both run. Its own
job, gated on envoy_smoke: the image is built from the Dispatch SPA and the Bun workspace as
well as the Go sources, so a Dispatch-only change changes the image and must smoke it, without
running envoy-go's whole Go suite. When the smoke lived in envoy-go, PR #1562 (packages/dispatch
only) skipped envoy-go and never smoked the image it changed (run 36494702052).
.github/scripts/check-image-trigger-paths.sh fails the build when envoy_smoke misses a file the
build reads.

## What the local end-to-end job runs

packages/envoy/scripts/e2e-local.sh: signed GitHub fixtures and a direct message through a real
listener and NATS, every frame rendered by both inbound renderers (renderInbound and Go's
Deliverer.Text) and checked against the acceptance contract.

## The session stall suites, the session state rig and the live Dispatch stack

The session stall suites (INFRA-548): each freezes a session's NATS path behind
envoy-client's stall proxy (test/stall-proxy.ts) on a real natsd and listener, which
test/envoy-stack.ts starts (this job links both once, below), and holds the client to a
reconnect within 60 s: envoy-client's shared connection options on their own, then the real
pi-envoy extension and the real claude-envoy channel server on consumer delivery, each
subscribing its relay subject again on the new connection, registering a new epoch, and showing
the message sent while it was cut off once. They run only with LEGION_E2E_ENVOY_STACK=1,
which only this job sets, so the envoy-client, pi-envoy and claude-envoy jobs, which set up no
Go, skip them.

The session state rig runs on the same stack and needs no agent: it
SIGSTOPs a child process carrying envoy-client's own registration and heartbeat and holds the
listener to `unresponsive` — the role claim kept, the send stored — until the gone horizon.
Its longest property waits out that horizon and one reaper pass: the role claim reaper runs
at ENVOY_ROLE_CLAIM_REAP_INTERVAL, which the rig sets to two seconds, so the suite costs the
horizon rather than the five minutes that reaper's own default would cost it.
The live Dispatch-stack suite rides this job too. It builds
packages/envoy's ./cmd/dispatch, makes a database of its own on DISPATCH_TEST_DATABASE_URL and
runs the real `dispatch` CLI against that server (packages/envoy-client/test/dispatch-stack.ts),
so it needs a PostgreSQL and a Go, which this job is the only envoy-client lane to have: the
envoy-client job sets up neither, so a suite gated on LEGION_E2E_DISPATCH_STACK would skip
there for ever. The suite's Bazel target declares what it builds and reads, so a change to any
of it starts this job.

Each of these suites, the role topics and CI-result suites and the role takeover smoke beside
them starts a stack of its own (test/envoy-stack.ts, test/dispatch-stack.ts,
test/ci-results-stack.ts, packages/pi-envoy/scripts/smoke-role-takeover.sh): its binaries built
into a scratch directory of its own that also keeps its servers' state (natsd and the listener
for the Envoy stacks and the role takeover smoke aside, below), its servers on ports the kernel
chose for them, and each Dispatch server and the CI-result stack's brokers on a database of
their own. They share the checkout, the Postgres service and the Go module and build caches.
Most of each suite's time is a real window or timer it is about (nats.js's ping and dial timers,
the listener's live window, gone horizon and reap interval): as one step after another the
thirteen were 628 s of the job's 673 s median (31 green merge-group jobs, runs 46065919629 to
46103162044, 2026-11-27 and 28), and over the ten of them that ran on 2026-11-27 the runner's
four cores were 9.6 to 10.5 % busy (vmstat every 5 s, four jobs of probe run 46024057392). So
each suite is a Bazel target of the job's one unit (`envoy-session-stall/envoy-session-stall`), and
its step "Run the reached session-stall suites with Bazel" runs the reached ones beside each other
and is their verdict.

The go-envoy entry holds no objects of ./cmd/dispatch, of the NATS auth service or of the four
commands the CI-result stack builds (./cmd/cipherd, ./cmd/dev-oidc-issuer, ./cmd/dev-proxy-stands
and ./cmd/cipher), and each suite that runs one builds its own, so the first build of each in a
run compiles it. One step after another, only the first suite that built each paid that compile:
22.6 s to the first Dispatch suite's first row against 5.9 s for the next (job 140522567454), and
49.5 s to the first CI-result suite's first row against 11.3 s for the second (job 140850240061).
Run beside each other with nothing built first, each Dispatch suite would compile ./cmd/dispatch
again, and a compile beside the suites shares the processors with rows that read
real clocks. So the job
compiles each command once, before any suite starts, ./cmd/ci-report and ./cmd/spec-check
among them, which the fixture CI job's suite builds beside the CI-result stack's four.

natsd and the listener are linked once as well: the step "Build natsd and the listener the
Envoy stacks start" links both into the directory LEGION_ENVOY_STACK_BIN names. The step "Run the
reached session-stall suites with Bazel" passes that directory to the targets of the four stall
suites, the newer-subject delivery suite and the role topics (test/envoy-stack.ts) and of the role
takeover smoke (`--test_env=LEGION_ENVOY_STACK_BIN`), so each starts the two binaries and builds
nothing. A link in each suite would share the processors with rows that read real clocks, as a
compile does.

## What the refill live proof shows

packages/envoy/scripts/e2e-refill.sh, the refill live proof (INFRA-261): on a real listener
and a NATS server of its own, the listener keeps its copy of a bucket while it reads the
bucket again, and refuses its two list routes, with no active-sessions sample, while it cannot
stand behind that copy. The job runs every scenario of the script: reread, interrupt (stop
and restart), recreate-live (both shapes) and refuse.

## The checks the ci-filters job runs

Runs three workflow and repository checks as Bazel targets of the `ci-filters/ci-filters` unit
(`.github/workflows/ci-job-ci-filters.yaml`), after downloading the workspace Go modules under
`retry_fetch`:

- `.github/scripts/check-workflow-files.sh` (rules 1 to 19, including `.github/scripts/ci_workflow_rules.py`),
  holding every workflow file to 64,000 bytes, valid YAML, and the router, cache, merge-group,
  `ci-ok`, browser-binaries and CI-results rules; `.github/workflows/workflow-files.yaml` runs it
  a second time in a file small enough to start when `ci.yaml` is too large to.
- `actionlint` 1.7.12 (with `.github/actionlint.yaml` and ShellCheck at warning severity).
- `.github/scripts/testcontainers_links.py`, listing the commands and self-starting test binaries
  of the daemon and envoy modules so none links `testcontainers-go`.

## What the proof editor's offline proof shows

The proof that no install of this repository fetches the proof editor's upstream sources over
the network: a frozen install runs behind a proxy that answers HTTP 504 for the hosts of the
old `github:sjawhar/proof-sdk` route, pinned to a commit, and the job fails when the proxy's log holds a
single refusal. The steps, and why those hosts, are in the called file.

## Why the worker-image job grants every scope the called workflow declares

The job is the worker image's pull-request build: worker-image.yaml builds the head and
publishes its sha- tag only. Main's image builds are release.yaml's call of the same workflow.

GitHub refuses a run whose calling job grants less than the called workflow's jobs declare,
whatever their `if:`
(.github/ci-notes/release.md#why-the-worker-image-call-declares-every-scope-worker-imageyaml-names
says the same): its workflow-level block, which applies to the build (packages: write, the
actions: read and checks: write of its ci-ok-report step, and attestations: read for its kept
step's read of the image's attestations), and the id-token and attestations: write of the block
its `attest` job declares for itself. A merge-group run skips `attest`,
whose `if:` requires `github.event_name != 'merge_group'`
(.github/ci-notes/ci-job-worker-image.md#why-a-merge-group-pushes-and-attests-nothing), and,
passing no `attest_digest`, leaves it empty, so the build job runs.

## Why the browser image's build runs on a merge group too

The browser-image caller runs the complete native ci-image-build.yaml workflow on every admitted non-draft run.
A cancelled run and a merge-group re-run attempt do not start it.
A failed `changes` job does not suppress it.
ci-ok reads the caller's output through the shared selected-job classification, so an admitted caller must succeed and an alone-dispatch skip is accepted.
The shared workflow builds .github/docker/browser.Dockerfile and pushes it when the recorded
digest does not carry this tree's recipe label.
When the label matches, the native workflow skips the build and reports the existing row.
This preserves the recipe check for the image pinned by the shard and alone jobs of
.github/workflows/dispatch-browser.yaml.

## Why the browser-image job grants every scope the called workflow declares

GitHub refuses a run whose calling job grants less than the called workflow declares,
even if a job that needs the scope would skip.
The browser-image and pgvector-textsearch-image callers grant `contents: read` for checkout
and `packages: write` for the build and publish jobs.
The `prepare`, `build` and `publish` jobs need `actions: read` and `checks: write` for the ci-ok
report step that ends each job.
The `attest` job needs `id-token: write` and `attestations: write`.
It runs after a successful publish even on a pull request, because a later push pins the digest
from that run in .github/ci-images.yaml.

## Why the pgvector-textsearch image build runs

This caller, like browser-image, runs the complete native image workflow on every admitted non-draft run.
Its `pgvector_textsearch_image` output excludes specialized two-build-only and deep-model-only dispatches.
The caller still runs if `changes` fails.
ci-ok reads that output through the shared selected-job classification, so a skipped, cancelled or absent admitted caller cannot pass the verdict, while an alone-dispatch skip can.
Its context is separate from .github/docker so its files do not change the browser image's recipe hash.
`.github/scripts/ci_images.py` supplies the registered platforms and the recipe hash every build leg writes as a label.
The `prepare` job reads the row once and compares the amd64 image config's label with that hash.
A matching row skips the native build; the publish job reports the existing row's digest.
A different or missing label runs the complete native build and publication sequence.
The ci-images job checks that the row's digest exists and that each registered platform
carries the correct recipe hash.

Both image jobs call the same workflow to stay inside the reusable-workflow limit.
Each call passes its own Dockerfile, context and job ID. The concurrency key includes
the Dockerfile so one call cannot cancel the other.

## Why the CI images build on native runners

Each pgvector-textsearch build leg uses a runner of its own architecture: `ubuntu-24.04` for
`linux/amd64` and `ubuntu-24.04-arm` for `linux/arm64`.
Each leg pushes its manifest by digest and uploads the digest as an artifact.
The publish job reads both artifacts and creates one index. It reads the index digest from
Buildx's metadata, not from the mutable staging tag. It gives that digest the row's tag and
reports it for the next push to record. The attestation covers that index digest.

The browser build still uses one amd64 runner. Its row keeps the manifest digest, with no
index. Jobs that run the browser image all use amd64 today, while some jobs that run the
pgvector-textsearch service use arm64.
Standard hosted runners are not billed for this public repository.

## The merge window worker's image is built on every change to what it builds from

The merge-window-image job builds packages/envoy/docker/merge-window.Dockerfile, the image of the
merge window's conflict worker, into the runner's Docker and pushes nothing; the release builds
and publishes the same file (release-envoy-listener.yaml). The build runs the image's git probe,
so a git without `merge-tree --merge-base` or `--strategy-option`, which the worker's conflict
method runs, fails the pull request rather than the release. The job runs on a pull request and
on a merge group, with no lane label, whenever a file the build reads changes: its Bazel target
declares those files, and `.github/scripts/check-image-trigger-paths.sh` proves it covers every
COPY of the Dockerfile. That check reads every COPY of a Dockerfile whatever stage a build stops
at, which is why the worker has a Dockerfile of its own: as a stage of packages/envoy/docker/Dockerfile, its build would owe
the Envoy image's whole input set, the web stage's among them. It runs on a standard runner,
which a public repository is not billed for.

## The pr-title job: what it checks, and why it posts nothing

pr-title, another check main's ruleset requires of this router, and with `ci-ok` and
`private-names` one of the jobs of this file named for a required check. A pull request's title, body and commit
messages reach main's squash commit, the generated release notes and GitHub's pages, and its
comments and reviews are public on its page, so this job checks them, and that the title is a
conventional commit subject, at every push to a pull request that is not a draft, when a
draft is marked ready, and on the merge queue's group. It holds no secret, so it checks the
rules check-private-names.sh spells; .github/workflows/private-names.yaml checks the same text
and the head's files with the deployment's own list, and reports `private-names` on each
same-repository pull request to main (.github/ci-notes/private-names.md).

It posts nothing: pr-title is this job's own check run, which GitHub puts in this run's own
check suite, where a check run created with POST /repos/.../check-runs under GITHUB_TOKEN
joins the Actions App's first suite at that commit instead, which has left a required check
green in another workflow's suite and the merge queue refusing to enqueue
(.github/scripts/post-check-run.sh's header holds those measurements). So no step here calls
that script, and the job holds no `checks: write`.

A merge group carries no pull request, only the queue branch it runs on, so find-pr-payload.sh
reads every pull request the group lands, the squash commits from main's commit under the group to
its head (#the-commit-a-change-is-measured-against), which .github/scripts/merge-group-entries.sh
lists: the one that branch names and each entry ahead of it, which the queue lands with the group.
It writes each in the shape check-pr-text.sh wants;
the check step's .github/scripts/pr-title-check.sh runs check-pr-text.sh over each, names each
whose text fails, and fails when any fails, so a group behind an entry whose title is no
conventional commit subject fails too. pr-title.yaml runs on an
edit alone, whose payload carries the pull
request, so a pull request that is opened, reopened or pushed to gets its
pr-title from this job, and a fork's head gets one too: a job's check run costs no token
scope, where a POST needs `checks: write`, which a fork's run's read-only GITHUB_TOKEN does
not carry. A dispatched run and a scheduled run carry
neither a pull request nor a group and have no text to check, so there the checkout and the check
are skipped and the job does nothing: it runs on them only so that GitHub evaluates its name,
`pr-title (dispatch)` or `pr-title (schedule)`, which no ruleset reads. Its `if:` is the draft
term alone, since the job runs on every event this workflow runs on. A job GitHub skips still posts
a check run, and a skipped one is a pass; GitHub does not evaluate the name of a job it skips,
so on a draft's run, which skips this one, the check run carries its `name:` expression's own
text and not `pr-title`
(.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own).

## What the pr-title job's scopes are for

What the two scripts this job runs, find-pr-payload.sh and check-pr-text.sh, read through gh, and nothing else, through
GitHub's GraphQL API, whose budget is apart from the REST one the rest of CI spends: the
pull request's commits, from GitHub's comparison of its base branch with its head, and the
commits of its base branch that touch .github/issue-key-cutoff (`contents: read`; the REST
compare route reads the commits instead when that comparison is short, as it is past 1000
commits), the pull request itself, its reviews and its review comments (`pull-requests: read`,
which find-pr-payload.sh's read of each pull request a merge group lands needs too), and its
issue comments (`issues: read`). The issue-key rule's releases and diffs are REST reads, made
only once that rule is active (`contents: read`, and `pull-requests: read` for the pull request's
files). No
`checks: write`, since this job posts no check run, and no `actions: read`, since it carries
no ci-ok-report step: CI_OK_EXEMPT holds it outside ci-ok's accounting (this file's env says
why).

## Why pr-title refuses a re-run attempt in a step of its own

A merge group is tested once: the queue builds a new group rather than re-running one, so
an attempt above the first checks a tree the queue is no longer waiting on. This job
therefore carries no `github.run_attempt == '1'` term, unlike every job of this file but
the verdict, and refuses such an attempt in a step instead. `ci-ok` carries that same step
for the same reason, and the two share the rule because they are the two jobs named for a
check main's ruleset requires: an `if:` can only take the job away, a skipped job's check
run is a passing required check, and a dead group must get a real failure rather than the
check concluded by nothing. It comes before the checkout because no step after it runs
once it has failed.

## What the pr-title job checks out

The job reads nothing of the tree but pr-title-check.sh, the find-pr-payload.sh and
check-pr-text.sh it runs, the ci-retry.sh, ci-log-guard.sh and gh-read.sh both of those source,
the check-private-names.sh that check-pr-text.sh runs, and, on a merge group, the
merge-group-entries.sh that find-pr-payload.sh runs, with the edited-migrations-base.sh that one
runs and its fetch helper, so the .github cone is the whole checkout it needs.

## What the pr-title check step maps, and how it runs its scripts

On a merge group, `pr-title-check.sh` checks the entries ahead of the group's own entry too, and the step fails when any entry fails.

The step maps no secret: a merge group and a pull request's own events run that pull request's
workflow files, which could print one. PRIVATE_NAME_PUBLIC_ONLY=yes runs check-private-names.sh's
rules that the script spells, on every event, and refuses a term list it is handed (that script's
header). The head and text of each same-repository pull request to main are checked with the deployment's own list by
.github/workflows/private-names.yaml, from main's copy of both scripts, under the check name
`private-names` (.github/ci-notes/private-names.md). The step runs pr-title-check.sh by the
checkout's own path, which runs the other two from its own directory, and check-pr-text.sh runs
check-private-names.sh from its own directory. pr-title-check.sh checks the text of every pull
request the run lands: on a merge group the entries ahead of the group's own among them, which
merge-group-entries.sh lists with the base script's fetch bounded by
`.github/scripts/merge-group-entries.sh#base_seconds`, as the changes job's base step is bounded.
The step fails when any fails.

The step's retry arithmetic (dispatch://INFRA-1545) prices each `gh api` read at
5 x (30 + 5) + 150 = 325 s. check-pr-text.sh reads, for one pull request: its GraphQL read (main's
#4956), which the rounds' `while :` calls once a round and the `while` over a review thread's
later comments once a page, at three of its ladders, its one round and two more,
3 x 325 = 975 s; the compare route, read when GitHub's GraphQL comparison comes back short, one;
and the issue-key rule's (main's #4256): the pull request's files, one, the releases' loop at
650 s, the two reads that script's own comment says a run makes, a release or two, 2 x 325 =
650 s, and the new commits' files loop at 7800 s, one read per commit at or after the cutoff that
is no merge, written for the 24 the common pull request holds (the 30 most recently merged pull
requests of cybermonklabs/legion on 2026-11-19 held 1 to 232 commits that are no merge, 23.5 at
the median), 24 x 325 = 7800 s. That is 975 + 325 + 325 + 650 + 7800 = 10075 s for each pull
request. On a pull request's own events find-pr-payload.sh reads nothing and check-pr-text.sh
runs once: 10075 s, so the arithmetic is the next whole minute strictly above
it, 168 minutes. On a merge group the step checks each pull request the group lands, after one
attempt of edited-migrations-base.sh, which merge-group-entries.sh runs, at its fetch of main,
bounded at 180 s and its kill 5 s after (`.github/scripts/merge-group-entries.sh#base_seconds`):
for each pull request, find-pr-payload.sh's GraphQL read of it, 325 s, and check-pr-text.sh's
10075 s. A group that lands n pull requests comes to 185 + n x 10400 s: 10585 s -> 177 minutes for
one, and 173 minutes 20 seconds more for each further pull request. Neither fits inside the job's 10
minutes, so the step is cut to fit (#the-pr-title-jobs-budget).

## The merge queue's cancel act. Main's queue builds each group on top

The merge queue's cancel act. Main's queue builds each group on top of the group below it,
so when a group fails, every group built on it can no longer merge: the queue takes that
pull request out and rebuilds the groups above it. That removal deletes the group's branch, so
.github/workflows/merge-group-removed.yaml force-cancels the removed group's own run, and the groups
built on the failed one keep their runners until the queue rebuilds them.

`cancel-started` runs at the start of every merge-group run, with no `needs:` so that it
starts at once, and it has one act: it cancels the groups of the same pull request the
queue has replaced, which test a tree that will not land. Its own queue branch names that
pull request (`gh-readonly-queue/<base>/pr-<n>-<parent sha>`), and
.github/scripts/merge-group-cancels.sh decides from it and the run list which runs those
are: the script makes no GitHub call and prints one `cancel <run id>` line per run to
force-cancel, in the order to act on them; its header says what it reads and why.

Each cancel is `POST /repos/{owner}/{repo}/actions/runs/{id}/force-cancel`, acted on in that
order. A force-cancel bypasses `if: always()` — the step of a running job is left skipped,
not run, measured on a probe run of this repository — so a force-cancelled run posts no
ci-ok, and its ci-ok job, which waits for every job of the run, is left unstarted or
cancelled rather than concluding one. That is what this act wants: a failing ci-ok on a
group the queue still holds could
take an innocent pull request out of the queue. The run of the front group, whose base is the
tip of main, posts that group's failing ci-ok from the job that failed, through the merge-group
branch of .github/scripts/ci-ok-report.sh, so the queue reads the verdict and rebuilds the
groups above it without waiting for the rest of that run. A group behind the front posts
nothing early: the queue takes its pull request out only once the groups in front of it have
ended, and a failing ci-ok makes the queue count the group as no longer building and build
another on it, which a rebuild then discards. Its run's ci-ok job reaches its verdict at the end of
the run and holds a failing one until the group is the front, for the same reason
(.github/scripts/ci-ok-hold.sh). The cost: when the group becomes the front before that run
ends, the entry leaves at the run's end, or when a later job of the run fails once the group is
the front, rather than the moment the groups in front end.

The job follows these rules:
  * it runs only on `merge_group` and only on attempt 1
    (.github/ci-notes/ci.md#what-the-changes-job-selects-and-the-two-terms-every-job-carries
    says why a re-run attempt does nothing);
  * `permissions:` is `actions: write` and nothing else. `gh run list` and the force-cancel
    need it (a scope granted `write` grants its read); the checkout needs no
    `contents: read`, because this repository is public and GitHub serves a public
    repository's git data to any valid token — measured here with `git ls-remote` over https
    against a public repository the token holds no grant on at all, which succeeded;
  * it carries no ci-ok-report step and reports nothing to ci-ok, so its id is in
    CI_OK_EXEMPT in this file's env, outside ci-ok's accounting;
  * it runs this repository's own .github/scripts/cancel-started-act.sh, and the
    merge-group-cancels.sh that script runs, out of the run's own checkout and nothing else:
    no bun, no go, no node, no installed dependency, no npm or
    bunx tool. A merge-group run checks out the queued tree, so the script it runs is the
    queued change's copy, which that change's review has read;
  * its step's token is ${{ github.token }}, and its time limit is short: the act is a
    handful of API calls.

A force-cancel that fails leaves a warning rather than a red job: the run it names may have
completed between the list and the call, and an act that reclaims nothing is no failure of
the run it runs in.

The act reads its run list through retry_fetch's ladder (.github/scripts/ci-retry.sh), five
attempts at 30 s each run through gh-read.sh's gh_wait_reset, so a refusal GitHub lifts by itself
is read again. An answer no retry changes ends the ladder at the attempt that got it, before a
rate probe or another attempt, and the act exits 77. A list still refused when the ladder stops
fails the job. That is the whole of the protection, on purpose: from 2026-11-24T22:00Z to
2026-11-27, 1,212 merge-group runs ran, 90 failed, and cancel-started succeeded in all 90, so the
act's refusals are not told apart by status. The removal act of
.github/workflows/merge-group-removed.yaml reads through the same ladder, and a read still refused
there ends its job red, UNKNOWN, with nothing cancelled.

In this form gh_wait_reset returns 0 for success, 77 when the call failed and its ladder ended on
an answer no retry changes, 75 for its own named rate-limit or deadline failure, and otherwise the
failed command's status, a command's own 77 returned as 1. Only a failed final run whose permanent
marker holds a word returns 77; outside this form the helper returns no 77 of its own. Caller
loops consume 77 at their retry or poll boundary, not by parsing HTTP text again. Terminal-only
callers keep their existing failing, warning or UNKNOWN outcomes.

The helper traces `gh api` and, inside a retry_fetch attempt, `gh run list`. Single-response
metadata and a validated final response from a failed multi-request trace can establish an
answer no retry changes: a 401, a 404 or a 410; a 403 whose headers and bytes name no rate limit
and which carries gh's own `(HTTP 403)` line with its message; or a GraphQL 200 whose errors are
all NOT_FOUND. The inline SDK parser needs Python 3.9 or later and runs only for a gh that failed.
Only a validated empty intermediate redirect can lead to another frame, and only for that word.
Outgoing headers and bodies are not response evidence, including under `--silent`. Traced
run-list calls keep the rate_limit probe for rate decisions, and paginated `gh api` traces are
read directly for them, page 1 and validated later pages alike. The word takes precedence before
any rate probe or wait, after a genuine rate-limit wait too. The marker is the file
CI_RETRY_PERMANENT_ANSWER names: gh-read.sh's _gh_read_run points it at a private file of the
call and empties it before each run, each gh empties it as it ends, and only a gh that failed
writes a word, so the last gh to end decides it. Run-list stderr is held until gh ends, then gh's
own lines are forwarded without the trace.

The multi-request parser, `.github/scripts/gh-read.sh#_gh_read_json_pages`, consumes prior successful
frames line by line and replaces current
page and header state. At the first non-2xx, nonredirect failure, `stream.read().splitlines()`
materializes the remaining completed trace tail. An offsets list and joined evidence add linear
storage. Memory is O(failed tail + current GraphQL page body + headers/longest line), with no
local constant byte bound and no fixed bound on one input line. A timeout bounds time, not bytes.
SDK per-body omission does not bound the total trace. The committed family's 16 members total
16,391 bytes, with a maximum member of 1,952 bytes. Those static sizes do not bound production
traces. No demonstrated exploit or measured parser-memory failure was established, and this
description adds no byte cap, defensive gate or instrumented telemetry. It claims no SDK-wide
cap or measured memory compliance.

Paginated API calls, and run-list calls inside a retry_fetch attempt, produce a temporary on-disk
trace and an awk scan even when the command succeeds. The Python multi-request parser runs only
for a gh that failed. No latency or heap measurement of this cost is
claimed, and no result cache skips it.

ci-ok.sh is the indirect shutdown consumer. One report action resets
`_RUNNER_SHUTDOWN_REFUSED_ROUTE`, stores only a shutdown reader's status 77 payload, and passes it only
to that report's ci-ok.sh child. The child suppresses only that exact request.
The report never treats a nonzero payload as killed-job names. Transient failures still get
the child's existing second observation. Successful shutdown evidence is not cached.
Reconciliation likewise remembers no ineligible row, successful PATCH or transient failure.
Its process-local refusal set prevents only a repeated qualifying PATCH after status 77.

## What the cancel-started job checks out

The job reads nothing of the tree but .github/scripts/cancel-started-act.sh, the
merge-group-cancels.sh it runs and the ci-retry.sh, ci-log-guard.sh and gh-read.sh it sources,
so the .github cone is the whole checkout it needs.

## The verdict, one of the checks main's ruleset requires of this router

The verdict, one of the checks main's ruleset requires of this router. It needs every
job of this file but the jobs outside its accounting
(.github/ci-notes/ci.md#the-jobs-outside-ci-oks-accounting), runs under `!cancelled()` so that a
failed or skipped job, and a job cancelled without cancelling the whole run, still reaches a
verdict, and fails when .github/scripts/ci-ok.sh's verdict over `toJSON(needs)` is failure.
ci-ok is therefore this job's own check run, which
GitHub puts in this run's own check suite, where a check run created with POST
/repos/.../check-runs under GITHUB_TOKEN joins the Actions App's first suite at that commit
instead, which is another workflow's as often as not (.github/scripts/post-check-run.sh's header
holds that measurement).

A whole-run cancellation differs from one job reaching its own limit: `!cancelled()` is false once the
whole run is cancelled, so the verdict does not start on a runner after it.
A verdict job that was created before the cancel and had not finished ends `cancelled`, whether it was queued or running.
A verdict that completed before the cancel keeps its conclusion.
A failed or skipped job, and a job cancelled by itself, still reach the verdict.
A job an `if:` holds back on a run that is not cancelled is `skipped`, and a skipped job's check run is a passing required check.

GitHub may also create terminal job and check records after the cancel, and a record is not an execution.
A record created that way can be `cancelled` or `skipped` with no runner and no executed step,
and a verdict that was queued before the cancel can end with zero or empty runner fields in place of null ones.
So a record's existence, its runner fields and its timestamps are read as separate facts, and a missing or ambiguous one proves nothing.
A record named exactly `ci-ok` that is `success` or `skipped` counts as a pass of the required check, so an unfinished verdict must leave none.
`always()` stays true on a cancelled run, so it can start the verdict on a runner after the cancel.

The cancellation rule in .github/scripts/ci_workflow_rules.py (rule 16) refuses a call of `always()` in the job-level `if:` of any job of ci.yaml that can carry ci-ok.
Such a job is one whose id is ci-ok and that has no `name:`, one whose plain `name:` is ci-ok,
and one whose `name:` expression holds ci-ok among its single-quoted literal arms, which `quoted_names` in that module reads as the names the expression can evaluate to.
It does not evaluate any other name expression.
It leaves step conditions alone, and it ignores a call that stands inside a quoted string.
It is a structural check of the workflow file, not a measurement of how GitHub ends a cancelled run.

A job of its own waits for a runner, and that wait is the cost of this shape: it is created
with the run but starts only once the last of its needs has ended, when the pool is busiest
with the next wave; the "Runners" paragraph of
.github/ci-notes/ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs holds the
readings of that wait. This job runs on ubuntu-24.04-arm because it needs nothing of an x86_64 machine, and
that pool queues apart from the x86_64 one and is idle by the time the last need ends: on the
run the "Runners" paragraph of .github/ci-notes/ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs measures, it started 14 s after it was created. The shape
is kept because a late verdict is right while one in another workflow's
suite blocks the head until a person re-runs it. What this job cannot do, and the
ci-ok-report step every other job ends with still does, is post the failing ci-ok of a
merge-group run one job's result has already decided: this job waits for every job of the
run, and a group that can no longer merge should leave the queue at the first failure rather
than at the last job's end. What this job does do, when its verdict fails on a merge-group run,
is hold that failure until the group is the front of the queue: a failing ci-ok on a group
behind the front makes the queue build on the failed entry, and decides nothing sooner (the
"Hold a failing verdict until this group is the front of the queue" step says why).

This job's `if:` is `!cancelled()` and nothing else. On a draft, `changes` and the jobs that use its
outputs skip, as do the jobs with their own draft condition. The advisory `changelog-fragments`
job runs independently of the verdict.
Every job but `pr-title` and this one is skipped on a re-run attempt of a merge-group run by
`github.run_attempt == '1'`
(.github/ci-notes/ci.md#what-the-changes-job-selects-and-the-two-terms-every-job-carries says
what both terms do for them); this
job carries neither. A job an `if:` holds back is skipped, and a skipped job's check run is a
passing required check, so either term would leave the head a ci-ok nothing judged: a merge
group would merge on it, and a draft would carry it as a pass. An `if:` can only take the job
away, while what both cases must get is a verdict, so the job runs on both and a step of it
concludes the failure: the two refusal steps, "Refuse a draft pull request" and "Refuse a re-run attempt of a merge-group run", one for a draft pull request and one for an
attempt above the first. `pr-title`, another job named for a check that ruleset requires,
holds no attempt term for the same reason and refuses such an attempt in a step of its own too;
`private-names` runs on a merge group's first attempt and on the daily run alone, under a name
that is `private-names` on that attempt alone, so a skipped run of it posts no check of that name
(#the-private-names-job-on-a-merge-group).

On a draft, the required test jobs skip. The draft-refusal step fails so the draft does not
carry a passing ci-ok. Marking the pull request ready for review starts a run that selects tests
by the same diff and gives a verdict.

`checks: write` and `actions: read`: the verdict step reads this run's check runs and their
annotations, to tell a job a runner shutdown killed from one the change broke (ci-ok.sh's
call of runner_shutdown_kills, runner-shutdown.sh), which `checks: read` covers and the
`checks: write` here carries, and
the reconcile step reads this head's ci-ok check runs and PATCHes them with that scope.
`actions: read` is the hold step's one read of this run's creation time. The checkout needs no
`contents: read`, as `cancel-started`'s does not — this repository is public, and GitHub serves
a public repository's git data to any valid token — and the hold step's `git ls-remote` of the
queue's refs needs no token at all.

## The job reads nothing of the tree but ci-ok.sh, ci-ok.jq, ci-ok-classes.sh and

The job reads nothing of the tree but ci-ok.sh, ci-ok.jq, ci-ok-classes.sh, ci-ok-classes.jq,
ci-ok-hold.sh, ci-ok-reconcile.sh, ci.yaml (whose jobs' `if:`s the classes are read off), the
ci-retry.sh, ci-log-guard.sh, gh-read.sh and runner-shutdown.sh they source, so the .github cone
is the whole checkout it needs.

## Why a draft pull request is refused in a step

A draft pull request skips the jobs `ci-ok` judges, through the draft term in `changes` or in
each job's own condition. The advisory `changelog-fragments` job still runs, but `ci-ok` does not
judge it. The refusal is a step and not a term of this job's
`if:`, as .github/ci-notes/ci.md#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router
says: the `if:` would skip the job, and a skipped
job's check run is a passing required check, so the draft would carry a green ci-ok
nothing judged.

It comes before the merge-group refusal, the order a change meets the two cases in, and
the order decides nothing anyway: no run meets both. A merge_group event carries no
`github.event.pull_request`, so this term is false on the queue's runs, and a draft
cannot be queued.

## Why a re-run attempt of a merge-group run is refused in a step

A merge group is tested once: the queue builds a new group rather than re-running one, so
an attempt above the first judges a tree the queue is no longer waiting on, and the
verdict over it is failure whatever the jobs of the run did. Every other job but pr-title
is held back on such an attempt by a term of its own `if:`; pr-title refuses the attempt in
a step of its own too. This step refuses it before the verdict step reads the jobs' results.

The refusal is a step and not a term of this job's `if:` because a job an `if:` holds
back is skipped, and a skipped job's check run is a passing required check: the group
would read a ci-ok nothing judged and merge on it. An `if:` can only take the job away,
and what a dead group must get is a verdict, so the job runs and a step of it fails.
It comes after the checkout because the reconciliation step, "Set every other ci-ok on this head to this job's conclusion", runs under `always()`
and reads ci-ok-reconcile.sh out of the tree.

## NEEDS is `toJSON(needs)`: `changes`' result and outputs with every other job's result

A run that selects as a pull request is judged as one because `changes` says so.
A real pull request whose `changes` step wrote nothing is still read from its event.

NEEDS is `toJSON(needs)`: `changes`' result and outputs with every other job's result,
which is the shape ci-ok.sh takes. A failure here fails the job, and the job's check run
is the verdict. GH_TOKEN and HEAD_SHA are what that script asks GitHub with: a job of
this run that ended `failure` is read against the check runs on this head, where the
runner's shutdown annotation tells a job the platform killed from one the change broke
(runner-shutdown.sh). That read is this job's `checks: write`, which carries the
`checks: read` it needs; the reconcile step, "Set every other ci-ok on this head to this job's conclusion", reads the same route with the same
token. GITHUB_REPOSITORY and GITHUB_RUN_ID, the rest of what it reads, are Actions' own.

The step's own budget is its retry arithmetic (dispatch://INFRA-1545), so an exhausted read fails
the step by name rather than being cut part way by the job: runner-shutdown.sh's check-run read,
5 x (30 + 5) + 150 = 325 s, and its annotations loop, its 180 s deadline plus one read's ladder, 505 s,
830 s together -> 14 min.

## Why a failing verdict of a group behind the front waits for the front

The age is 170 minutes from the run's creation (CI_OK_HOLD_AGE_SECONDS, 10200): main's
merge_queue rule assumes a check failed 180 minutes into the group, and the last pause, the last
read's ladder and the job's end fit in the 10 left. CI_OK_HOLD_RUN_SECONDS, 3330, is the longest
merge-group run of 2026-11-22, 55.5 minutes (44966798236): taken off the age when the run's
creation cannot be read and the hold counts from its own start.

On attempt 1 of a merge-group run whose verdict step failed, this step, right after the
verdict, keeps the job open until the group is the front of the queue: until the queue's
branch is at `github.event.merge_group.base_sha`, the group's parent commit. The job's own check
run is the ci-ok the queue reads, and it stays in progress while the step waits, so the queue
still counts the group as building. A failing ci-ok on a group behind the front decides nothing
sooner — the queue takes a failed entry out only once every group in front of it has ended —
and makes the queue build the next entry at once, on top of the failed one, a group the rebuild
then throws away. .github/scripts/ci-ok-hold.sh's header holds the measurement and says when the
step stops sooner: once the queue no longer holds the group (its gh-readonly-queue branch is
gone or moved), on a read GitHub refuses at every attempt of its retry_fetch ladder, which
prefers the failing verdict as every refusal of the ci-ok steps does, and when the group is
CI_OK_HOLD_AGE_SECONDS, 170 minutes, old, counted from its run's creation, so the job concludes
inside the queue's own 180-minute check timeout. It reads both refs with `git ls-remote` every
30 seconds, which spends none of the installation's REST API budget; its one REST read, the
run's creation time, waits for no budget reset.

The step's env carries that reasoning in two numbers, and this is where they are derived.
`CI_OK_HOLD_AGE_SECONDS` is 10,200 seconds, 170 minutes from the run's creation. The
merge_queue rule of main assumes a check failed 180 minutes into the group. The last pause, the
last read's ladder and the job's end fit in the 10 minutes left. `CI_OK_HOLD_RUN_SECONDS` is
3,330 seconds, the longest merge-group run of 2026-11-22, 55.5 minutes (run 44966798236). It is
taken off the age when the run's creation cannot be read and the hold counts from its own start.

It keys on the verdict step's own outcome (`steps.verdict.outcome`), not on `failure()`, so a
passing verdict never waits whatever a later step does; `!cancelled()` lets it run after that
failed step. The refusal of a re-run attempt is the verdict of a tree the queue no longer waits
on, so the step skips any attempt above the first. The reconcile step after it is skipped in
exactly the case it runs, so it is the job's last step there and the job's check run concludes
the moment it ends; that reconcile would only set a posted ci-ok of this head to failure, which
every ci-ok a report step posts already is.

The step's own budget is its retry arithmetic, with the wait it holds: a
run created moments before the step can hold for nearly the whole age, 10200 s, and the read
after the last pause, 30 s, can run its whole ladder, 5 x (30 + 5) + 150 = 325 s, 10555 s together ->
176 min, the whole minute above. The age leaves that pause, that ladder and the job's end, a
minute, inside the queue's 180 minutes: 10200 + 30 + 325 + 60 = 10615 s of 10800 s. The run's
creation read before the loop takes no time of its own past the age, which is counted from the
run's creation, before the step began; when GitHub refuses it at every attempt, the hold counts
from the step's own start less the longest run, 3330 s, which ends it sooner. The verdict and
reconcile steps keep their own budgets, 14 and 22 minutes, their own retry arithmetic.

## Why every other ci-ok on this head is set to this job's conclusion

A ci-ok the ci-ok-report step posted stays on the head as it was: no re-run updates a
check run a job created with POST, and it can sit in another workflow's check suite, so a
run that failed and was re-run green would stay blocked by it. This step sets every ci-ok
check run on the head but this job's own to what this job concluded, so one verdict stands
at the end of every attempt (ci-ok-reconcile.sh says what it passes over and why a refusal
only warns). `job.status` is this job's conclusion, and `always()` is what runs the step
after the verdict, the "Judge every job of this run" step, failed. On a dispatch of any ref but
exactly refs/heads/main the step is skipped: that run's verdict is not the head's ci-ok, so it
sets no ci-ok of the head either (the next section says why). On a merge group's first attempt
whose verdict failed it is skipped too: the hold step ends that job, and every ci-ok posted on
that head is failure already.

The step's own budget is its retry arithmetic (dispatch://INFRA-1545): ci-ok-reconcile.sh's
check-run read, 5 x (30 + 5) + 150 = 325 s, and its PATCH, which the loop there runs once for every
other ci-ok on the head that needs setting. The budget is written for three of them,
3 x 325 = 975 s, because a merge-group run posts one ci-ok per job whose own result decides the
group, so a run that fails in three jobs leaves three posts on this head. 325 + 975 = 1300 s,
so the budget is the next whole minute strictly
above it, 22 minutes. This budget matters more than most: ci-ok-reconcile.sh's own header says a
refused PATCH only warns, because failing that step would turn a passing verdict red, and a step
the runner cuts does exactly that, since a cut step fails this job and ci-ok is the check main's
ruleset requires. So that step's figure is written for the head it can meet rather than for the
one it usually meets. Both calls run through gh-read.sh's gh_wait_reset, so the step passes its
22 minutes as STEP_TIMEOUT_MINUTES, the limit a rate-limit wait is held to with one more ladder.

## Why a dispatched run off main reports under names of its own

A workflow_dispatch run of a ref other than main tests that ref's own tree, while a pull
request's run tests the merge of the branch with its base. Both put their check runs on the
same commit, the branch's head, which is the pull request's head, so under the plain names that
commit carried two ci-ok check runs with two verdicts over two trees, and a pr-title that the
dispatched run skips. Pull request #3513 at a368687e is the case, read on 2026-11-21: its
pull_request run 44860489650, over the merge with main, failed in dispatch-browser / binaries,
dispatch-ui and docs / build, and its ci-ok check run 136722779787 concluded failure at
03:58:53Z; workflow_dispatch run 44860519340 of the branch passed, and its ci-ok check run
136723497213 concluded success at 04:02:35Z; the same run posted pr-title check run
136712596880, skipped. GitHub's own reading of the pull request did not take the dispatched
run's: the commit's statusCheckRollup held 74 contexts, 73 check runs of pull_request runs and
one of CodeQL, and no check run of the dispatched run, ci-ok failure among them. That is
GitHub's documented rule (docs.github.com, "Troubleshooting
required status checks", "Checks from some workflow jobs are not evaluated": the checks of a
workflow_dispatch run's jobs do not appear in a pull request's checks and satisfy no required
check). A reader that takes the commit's check runs by name did:
`commits/<sha>/check-runs?check_name=ci-ok` lists both, the dispatched run's first, and a
record that keeps one check run per name and lets the higher id replace the lower, as
packages/envoy/internal/cistore's does (cistore.go's check-run update), would hold the
dispatched run's success as the head's ci-ok, and its skipped pr-title as the head's pr-title.

An off-main dispatch or a dispatch at deep depth names the `ci-ok` job `ci-ok (dispatch)`.
It skips "Set every other ci-ok on this head to this job's conclusion" so a limited verdict
cannot overwrite the pull request's or merge queue's checks.
GitHub evaluates a job's name only when the job runs. ci-ok runs on every event and is named
`ci-ok` on every other run; GitHub evaluates its name when the job is queued, after its needs:
on scratch run 44872165102 the queued check run 136750697832 was already named ci-ok. pr-title runs
on every run but a draft's. It is named `pr-title (dispatch)` on a dispatch, main's included,
`pr-title (schedule)` on a scheduled run (#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip),
and pr-title on every other run. A draft's run
skips it, leaves its name unevaluated, and its check run carries the text of the expression,
`github.event_name == 'workflow_dispatch' && … || 'pr-title'`, with the conclusion skipped:
check run 136755360755 of draft scratch run 44874260916, whose own ci-ok, 136755360774,
concluded failure (read 2026-11-21). A dispatch skipped it too until #5231 (check run
136745386648 of scratch dispatch run 44871030917, and the dispatch run of #5231's head 1bca361a),
and a check run named by an expression's literal text reads as a defect on the head, so the job's
`if:` admits workflow_dispatch and its steps check nothing there. Either way it is not named
pr-title, so a draft's head carries no pr-title from this file, and
marking the pull request ready starts the run that checks it. (pr-title.yaml, which runs on an
edit of a pull request, draft or not, still posts its own.) pr-title needs no job, so its name
can read nothing but the event, and what keeps a skipped pr-title from posting a pass named
pr-title is that its name is an expression at all. Rule 16 of check-workflow-files.sh holds the job
to that one `if:` (`.github/scripts/ci_workflow_rules.py#PR_TITLE_IF`).
Which dispatch is of main is read by a shell test, not by an expression. GitHub's expression
`==` and `!=` ignore case, so `github.ref != 'refs/heads/main'` is false for the branches
refs/heads/Main and refs/heads/MAIN, which git accepts (`git check-ref-format` passes both),
and `github.ref_name != 'main'` is false for those and for a tag named main too: a dispatch of
any of them would report ci-ok and run the reconcile step. The changes job's step "Read whether
this run's ref is exactly refs/heads/main" runs `[ "$GITHUB_REF" = refs/heads/main ]`, whose `=`
is case-sensitive, and writes is_main=true for exactly that ref and is_main=false for every
other. The job hands it on as `ref_is_main`. The name and the reconcile step share one condition:
`github.event_name == 'workflow_dispatch' && (inputs.formal-models-deep || needs.changes.outputs.ref_is_main != 'true')`.
The name uses the dispatch label when that condition is true. The reconcile step skips when
the condition is true or the hold step runs. The string comparisons are on fixed event names
and on the output of the shell step. A dispatch
whose changes job failed or was cancelled wrote no output, and reads as a dispatch of another
ref: it is named `ci-ok (dispatch)` and skips the reconcile step, main's included. Evaluated with
GitHub's expression library (@actions/expressions 0.3.61) and the step run by bash for each ref
(2026-11-21): the expression form read Main, MAIN and Main with changes failed as main, and the
shell form reads only exactly refs/heads/main as main.

The dispatched run still reaches its verdict and shows it on the head under its own name, so a
reader by name finds one ci-ok and one pr-title on a pull request's head, and they are the pull
request's own. A pull request's run, a merge group's run and the daily run or the bypass check's
dispatch on main report ci-ok. Pull-request and merge-group runs report pr-title, as do the
approval-time calls from large-pr-lanes.yaml (under `approval / pr-title`).
Runs on main post their verdict on main's tip, which is no pull request's head.
No job reads whether another run exists to decide these names. Rule 16 of check-workflow-files.sh
holds the jobs to their names (`.github/scripts/ci_workflow_rules.py#dispatch_name`) and the
reconcile step to its condition (`.github/scripts/ci_workflow_rules.py#reconcile_condition`). It
also holds the changes job to its output and exact step
(`.github/scripts/ci_workflow_rules.py#REF_OUTPUT`,
`.github/scripts/ci_workflow_rules.py#REF_STEP_RUN`). Other jobs cannot use either required check
name.

## download_retry_sites: The retry loop, the fault, the rig and the composite actions whose downloads it proves

The policy output for the `download-retry` job of `.github/workflows/ci-job-download-retry.yaml`:
it covers the retry loop (`.github/scripts/ci-retry.sh` and `.github/scripts/ci-log-guard.sh`),
the fault proxy and rig (`.github/scripts/ci-fault-proxy.py` and `.github/scripts/download-retry-proof.sh`,
which starts a proxy for one site, probes it and reads its log back), the lane's workflow steps,
and the composite actions whose downloads the lane proves (`install-changie`, `install-omp`,
`install-claude-code`, and `setup-bun` unfaulted beneath them). It selects nothing from Bazel
graph reach: the lane requires a hand-started run with download-retry=true and the scope all
(#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run).

## download_retry_images: The four Dockerfiles whose network RUN lines carry the inline retry

The policy output for the image fault lane of .github/workflows/ci-job-download-retry.yaml
(download-retry-images, download-retry-images-apk, and download-retry-images-worker):
it covers the four Dockerfiles whose network RUN lines carry the inline retry
(packages/daemon/docker/worker.Dockerfile, packages/envoy/docker/Dockerfile,
packages/envoy/infra/host/heldportwrapper/Dockerfile, and .github/docker/browser.Dockerfile),
the fault proxy and rig, and the lane's workflow steps. It is true only with download-retry=true.
The images-main scope keeps download-retry-images and skips the apk and worker jobs;
the default all scope and the images scope admit all three.
Like `download_retry_sites`, it selects nothing from Bazel graph reach.

## download_retry: Both lanes' policy outputs, on ci.yaml's one download-retry job

The download-retry caller in ci.yaml calls .github/workflows/ci-job-download-retry.yaml,
passing download_retry_sites, download_retry_images and download_retry_scope alongside ci-ok-changes.
download-retry is a policy-only native caller with no Bazel execution unit: its step-file
declaration lives in .github/ci/jobs/BUILD.bazel as target //.github/ci/jobs:download-retry_steps
(`job_steps_test`), covering all four child jobs' actions, scripts, Dockerfiles,
`packages/envoy/go.mod`, and `scripts/daemon-contract-order.sh`.
None of the three boolean outputs reads `steps.select` or any label.
Only a hand-started run given `download-retry=true` turns them on; images and images-main keep
the caller and images output true but make the sites output false.
The string output download_retry_scope is the dispatch's scope, and all on a run without one
(#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run).
Both lanes share one `ci.yaml` caller and one reusable workflow because `ci.yaml` already calls
close to as many unique reusable workflows as `.github/scripts/check-workflow-files.sh#CALL_LIMIT`
allows (.github/ci-notes/ci.md#two-jobs-that-call-one-file).

## The four jobs that prove the retries run only in a hand-started run

The four fault-lane jobs, download-retry, download-retry-images, download-retry-images-apk and
download-retry-images-worker, run only in a run of ci.yaml started by hand with its boolean
`download-retry` input. The optional `download-retry-scope` choice defaults to `all`, which
admits all four child jobs:

```sh
gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f download-retry=true
```

For the three image jobs, download-retry-images, download-retry-images-apk and
download-retry-images-worker, without the sites job download-retry, use:

```sh
gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f download-retry=true -f download-retry-scope=images
```

For the bounded download-retry-images job alone, including its existing setup, Envoy,
held-port, `browser` and `browser-apt` builds, use:

```sh
gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f download-retry=true -f download-retry-scope=images-main
```

`images` skips the sites proof job; `images-main` skips the sites, apk and worker proof jobs.
The scope input alone starts no proof lane, even with `every-job=true`.
It does not replace ordinary branch-dispatch selection, so these commands can run other jobs
in the workflow, not just the selected proof jobs.

No other run starts them: not a pull request, whatever its changed targets or labels
(`lane:download_retry` turns on nothing), an approval's run (`pull_request_review`), a merge
group or the daily scheduled run, nor a dispatch without that input, `every-job=true`, a dispatch
of main and one of a tag among them. Each job runs for hours, past the 45 minutes R3 of
dispatch://INFRA-4858/spec allows a job of a pull request; the Retries note of
.github/ci-budgets.md says what they prove.

The `changes` job's boolean outputs `download_retry` and `download_retry_images` are each
`${{ inputs.download-retry && 'true' || 'false' }}`:
`'true'` on a dispatch given `download-retry=true`, of a branch, of main or beside `every-job`, and
`'false'` on every other run, where that input is false or absent.
The sites output has the same enabling term but also requires
`inputs.download-retry-scope == 'all'`.
The string output download_retry_scope is `${{ inputs.download-retry-scope || 'all' }}`: the
dispatch's scope (`all`, `images` or `images-main`, the input's choices), and all on pull
requests, merge groups and scheduled runs, which have no inputs.
The three boolean outputs read neither `steps.select` nor any label, so
`.github/scripts/ci_ok_classes.py#native_fallbacks` classifies `download-retry` as a policy-only
native caller. The enabling test is in the outputs rather than only in the job's `if:` because
an `if:` that declines a run leaves the job selected and skipped, and `.github/scripts/ci-ok.sh`
fails a selected job whose result is not success; `'false'` makes the job one `changes` did not
select, whose skip `ci-ok` accepts, and `.github/scripts/ci-ok.jq#hand_run` keeps it off the list
of jobs a pull request held back. In a hand-started run with `download-retry=true`, `download_retry`
is `'true'`, so `ci-ok` requires the caller's selected child jobs to succeed.

.github/scripts/ci-router-outputs.test.sh evaluates the changes outputs of ci.yaml across events
and inputs, plus the called workflow's four child-job gates (including negative controls where
`every_job` alone, `steps.select`, a misspelt input, a missing sites-scope guard or one that
excludes only images-main alters admission).
.github/scripts/ci-ok.test.sh verifies `.github/scripts/ci-ok.jq#hand_run`
and download-retry's selected/unselected verdicts, and .github/ci/jobs/BUILD.bazel declares the
caller's step files in `download-retry_steps`.
ci-ok reads only the outputs mapped by selected_by, including download_retry; the scope string
is not a boolean job selection and does not enter its verdict.
The hand-started run uses ci.yaml and ci-job-download-retry.yaml as they stand at the ref it
names, not main's, and selects the other jobs as any dispatch of that ref does
(#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job). Off main its ci-ok
reports as `ci-ok (dispatch)` (#why-a-dispatched-run-off-main-reports-under-names-of-its-own),
which no ruleset requires, so its result is read off that check or the run itself. A newer
dispatch of the same branch cancels it. A hand-started run at a pull request's head is the run
that drives that head's checks #0946ed09, #23856666 and #55bc6685 (dispatch://INFRA-1545, T7).

## The download-retry job: the retries against the two faults they answer

ci.yaml's download-retry job calls .github/workflows/ci-job-download-retry.yaml, whose jobs are
the two lanes. The download-retry lane proves the retries against the two faults they answer,
a host that refuses and then serves and one that stalls; its rig is .github/ci-budgets.md, "The
download-retry job's rig". The download-retry-images lane puts the same recovering fault inside
the four Dockerfiles whose network RUN lines carry the inline retry, in three jobs that read its one
input: download-retry-images builds the Envoy and held-port images and the browser image in its
`browser` and `browser-apt` runs. The first browser arm faults github.com alone for the pinned
pg_textsearch git fetch in textsearch-build and no longer faults the signing-key curls separately.
The browser-apt arm keeps its apt-host faults and the observations that both apt RUNs recovered
on attempt 4 (job 148052058809).
Coverage counts RUN lines, not a fresh transient fault for every call inside an apt/key RUN.
With the scope all or images, download-retry-images-apk builds the Envoy and held-port images
on alpinelinux.org alone as the legs of one matrix (`envoy-apk` and `heldport-apk`), and
download-retry-images-worker builds the worker image once for each leg of its matrix, each leg a
runner job of its own, since the builds together would run past the
360 minutes a hosted runner gives a job; its rig is .github/ci-budgets.md, "The
download-retry-images job's rig". Each lane's
steps, and the budget they add up to, are in the called file.
Its inputs require download-retry=true and admit all four child jobs with scope all;
images admits the three image jobs, and images-main only download-retry-images (the
download_retry section says why one caller).

## Why a lane's sizing step comes after its retried module download

Each job that checks its PostgreSQL service's connection limit for the Dispatch processes it
starts does so in a step named "Check the service allows this lane's Dispatch processes", which
was "Size the service for this lane's Dispatch processes" until main's #5605 put max_connections
on the service's command line. At c7939327bc14 ten such steps stand
in ten jobs: dispatch-memory, dispatch-multiprocess, envoy-go, envoy-go-race, envoy-go-race-api,
envoy-go-race-docs, envoy-session-stall, daemon-go-race, dispatch-two-builds and
dispatch-two-builds-same. That step runs .github/scripts/pg-connection-ceiling.sh, whose `go run`
builds envoy's internal/dispatch/store/cmd/connections, so each puts it after the job's retried
`go mod download`, and after its module cache restore where the job has one: the build then reads
the modules those leave and fetches none unretried (dispatch://INFRA-1545). The step names this
section with a `# why:` line.

## The pr-title job's budget

`pr-title` keeps `main`'s 10-minute limit (R7 of `dispatch://INFRA-4858/spec`;
`.github/ci-budgets.md#the-budgets-note`). Its check step's own retry arithmetic is 10075 s ->
168 min on a pull request's events, and on a merge group 185 s plus 10400 s for each pull request
the group lands, 10585 s -> 177 min for one
(#what-the-pr-title-check-step-maps-and-how-it-runs-its-scripts). Inside 10 minutes less the
job's other measured work (7 s, run 47242151038), the step and its `STEP_TIMEOUT_MINUTES` are
cut to 9 minutes.

## The changes job's budget

`changes` keeps a 40-minute limit (`timeout-minutes: 40` in `.github/workflows/ci.yaml#changes`),
above the 32 minutes of step limits across its current Bazel selection steps
(`10 + 4 × 3 + 2 + 8 × 1`: `affected` at 10 min; `changes-git` restore, checkout, `base`, and
`select` at 3 min each; `setup-bazel` at 2 min; and `ref`, `scope`, `event`, `plan`, three
artifact uploads, and `lane-verdicts.py` at 1 min each).

## The cancel-started job's budget

`cancel-started` keeps `main`'s 10-minute limit (R7 of `dispatch://INFRA-4858/spec`;
`.github/ci-budgets.md#the-budgets-note`). Its step runs `.github/scripts/cancel-started-act.sh`,
whose run list (`5 x (30 + 5) + 150 = 325 s`) and force-cancel (`325 s`) plus up to 63 s of calls give
retry arithmetic of `713 s -> 12 min`. Because `cancel-started` runs on `merge_group` and has no
measured run in the sample, it is reported as unmeasured and its step and `STEP_TIMEOUT_MINUTES`
take 10 minutes (the job's room).

## The ci-ok job's budget

`ci-ok` keeps `main`'s 189-minute limit (R7 of `dispatch://INFRA-4858/spec`;
`.github/ci-budgets.md#the-budgets-note`), holding the verdict step's 14 minutes
(`325 + 505 = 830 s -> 14 min`), the hold step's 176 minutes (`10200 + 30 + 325 = 10555 s ->
176 min`, `#why-a-failing-verdict-of-a-group-behind-the-front-waits-for-the-front`), and the
reconcile step's 22 minutes (`325 + 3 x 325 = 1300 s -> 22 min`, which runs only when the hold
does not). All three fit inside 189 minutes less the job's other measured work (10 s).
## A cache restore comes before every step that can write a path it names

The embedder and ask-card jobs restore `go-envoy` and save no Go cache.
`run-server.sh` builds the Dispatch server, which that family's saving jobs do not.

In a job that restores a cache entry (actions/cache/restore, or the restore half of actions/cache),
the restore runs before every step that can write a path the restore names. For the Go module
cache, `~/go/pkg/mod`, that is every step that can run a go command: a `go` line of the step's own,
a script that runs one, or a test that starts one. A lookup (`lookup-only: true`) extracts nothing
and is not held to it.

Each restore step carries a `# why:` line naming this section: those of ci.yaml's job workflows,
ci-caches.yaml, codeql.yaml, dispatch-browser.yaml, docs-site.yaml, dispatch-browser-nightly.yaml
and release.yaml, and those of the architecture-note and spec-file actions. The restores of
release-envoy-infra.yaml and release-envoy-listener.yaml (one restore step and four setup-go
caches) follow the rule and carry no line, since each of those files names itself in its
`on.push.paths`, so an edit of either starts that release workflow on main.

Go leaves a module it extracts read-only: its files 0444, its directories 0555. The restore's tar
(`/usr/bin/tar -xf <entry> -P -C $GITHUB_WORKSPACE --use-compress-program unzstd`, GNU tar 1.35)
can neither replace nor add a file in such a directory. It logs `Cannot open: File exists` for each
file the earlier step left, extracts every other file of the entry, and exits 2, and
actions/cache/restore v6.1.0 then reports the whole restore as failed (`Failed to restore:
"/usr/bin/tar" failed with error: The process '/usr/bin/tar' failed with exit code 2`) and as a miss
(`Cache not found for input keys`). Lint's job 138186405808 (run 45317043698, a dispatch of
72001eaa368, with the restore after that test) logged 1,139 such lines, 744 of them as `##[error]`
lines, over the five modules the test's build had extracted: github.com/klauspost/compress@v1.20.1
471, golang.org/x/crypto@v0.58.0 388, github.com/nats-io/nats.go@v1.55.0 241, nkeys@v0.4.16 30 and
nuid@v1.0.1 9. The rest of the entry did land, so the notices step after it was not cold: 92 s
there, against 102 s on a clean restore with the restore first (job 138246432797, run
45335461923) and 105 s for the same script in ci-caches.yaml's notices job (job 138205905737).
What the order cost was a restore that read as a miss, a log of errors that were no fault, and the
earlier build, which compiled with no cache at all: the floor test took 12.02 s in the first job and
8.02 s in the second. `~/.cache/go-build` is writable, so tar replaces what an earlier step wrote
there without a line in the log: that order is a cost to the earlier step only, and nothing shows
it.

So the instrument is the restore's own log: a `Cannot open: File exists` line in a job's restore
means a step before it wrote the module cache. Read on 2026-11-24 over the 22 jobs with a restore of
run 45317043698 (ci.yaml dispatched, every job selected) and the jobs of ci-caches.yaml run
45323050174, lint's go-notices restore was the only one with such a line. A reading of every step
before every restore of every workflow file, and of the scripts, actions and test files those steps
run, found one other step that writes a path its restore names, in the envoy fill below.
envoy-go-build restores go-envoy before its paired architecture-note and spec-file build.
The helper (.github/scripts/build-envoy-command.sh) uses the restored module and build stores,
then passes the binaries to the actions; no second restore of those stores follows.
No job restores `~/.bun/install/cache` or `node_modules`.
The root `postinstall` runs `packages/contracts/scripts/gen-api.ts`, which assembles the two OpenAPI JSON documents under `packages/contracts/schemas/` and writes the two Dispatch API type modules under `packages/contracts/src/`, starting no Go command.
Those outputs are not restored cache paths, so this `bun install` writes no restored path.

No check of the workflow text holds this rule. The go command lint's restore met was inside a test
file a `bun test` step loads, which no reading of the step's `run:` sees. A rule that refuses a
`go` line before a restore of the module cache passes that case and refused the envoy fill below;
one that also refuses `bun install` and `bun test` steps refuses six steps that write no restored
path. A check at run time is exact: right before an extracting restore, fail when a path it names
already holds anything, and when it cannot read one. That is the next step if a job breaks this
rule again; until then the rule is this note and the line above each restore.

The envoy fill had the second instance: ci-caches.yaml's envoy job filled go-envoy and
go-envoy-test in one job, so the go-envoy-test restore unpacked over the go-envoy restore and
build, and a step before it made the module cache writable (`chmod -R u+w ~/go/pkg/mod`) so tar
could replace those files (no such line in job 138205905583, run 45323050174). go-envoy-test now
fills in a job of its own, envoy-test, which restores first and then builds the listener and
natsd as the envoy job does and the test binaries, so its entry still holds go-envoy's objects,
built on its own entry, and the chmod step is gone. A run-time check would pass both jobs.

## Why the CI results workflows are a pair, and why their jobs hold no private input

.github/workflows/ci-results.yaml runs the program checks of .dispatch/spec that name one of its
jobs, and each job uploads its report as one artifact of the run, named
spec-report--<job id>--${{ github.run_attempt }} and kept 7 days. GitHub lists a run's artifacts
for the run, not for an attempt, so naming the artifact for the attempt keeps a rerun that uploads
nothing from leaving an earlier attempt's report to be read for it. Dispatch reads the run and the
attempt's artifact by that name with its own GitHub App and writes each result itself: when the
run completes, and, for a run the event missed, in its reconcile pass within those 7 days. It
takes a run only of main's copy of the workflow: a push run of
.github/workflows/ci-results-push.yaml whose referenced workflows name ci-results.yaml at
refs/heads/main, or a scheduled run of ci-results.yaml on refs/heads/main. A branch's own copy is
a file anyone who can push the branch can edit, so a run of it gives no result. That is why a push
has a caller of its own: its one job calls
cybermonklabs/legion/.github/workflows/ci-results.yaml@main, so the steps that run the tests and
upload the report are main's, run on the pushed commit. A local path would run the branch's own
copy, and a call pinned to a commit SHA would name that SHA and not main. A pusher can still edit
the caller on the branch, so Dispatch reads the caller at the run's commit and takes the run only
where its one job has the permission `contents: read`, the call and at most
`with: {depth: ci | deep}`, with no `secrets:`, `name:`, `if:` or other key. Rule 19 (p) of
`.github/scripts/check-workflow-files.sh` (via `.github/scripts/ci_workflow_rules.py`) holds main's
own caller to that shape with no `with:`, so main's caller runs at the depth ci, and a branch's
caller can ask for the depth deep. ci-results.yaml has no push trigger of its own, since a push
run of it would run the branch's copy, and its schedule runs main's newest commit once a day.

ci-results.yaml's job formal-models runs the checks of model properties: the model each program
check that names it gives as the first word of its selector, run with the models command
(tools/models/cmd/models) and --enforce-limit at the run's depth, ci on a push and deep on the
daily schedule, so the schedule runs it at deep. It runs on ubuntu-24.04-arm, the runner
ci-caches.yaml fills the elan home for and the runner
[ci.yaml's formal-models job](#what-formal-models-runs) (ci-job-formal-models.yaml) runs the same
checks on, where each model's limit was measured. Its select step asks the models command for
the legs of those models before step checks, since rule 19 (j) puts no step between checks,
tests and upload, and the job installs what a leg needs from that answer: the elan home for a
Lean model, restored and then installed by .github/actions/install-elan, and Java, which the
models command installs with Apalache when MODELS_JAVA is 1. It refuses a model that needs
Postgres or Bun, naming it: the job holds no Postgres service, and .github/actions/setup-bun
saves Bun to the Actions cache on a run of main, while rule 19 (c) admits one save in the file,
the fuzz corpus. It refuses too a check that names it with a runner other than models, naming the
check and its runner, since such a check gives it no model to run. The job restores the newest
Go fuzz corpus of the family models-fuzz-corpus- at both depths, where a model fuzzes, and saves
it once, at the depth deep, after the report is uploaded: the schedule's save is main's, and a
branch's deep call saves to that branch's cache scope, which no run of main reads. No job deletes
an entry: each goes after 7 days unread, by GitHub's eviction. Each attempt of a deep run saves
at most one entry: the deep probe's run saved one entry of 53,399 bytes.
Its timeout is one number per depth, twice the time the job took on a probe run of the workflow's
own copy, rounded up to the next 10 minutes and at most 360 minutes, GitHub's cap: 70 minutes
at deep (32 min 21 s) and 10 at ci (4 min 5 s), the
runs named in the comment above it. The last line of its step summary names the minutes and
seconds the job had run, its timeout and the depth, so each run shows how near its limit it came.

No job of the pair holds a private input: with Dispatch reading the run, the private input stays on Dispatch's side, where no branch's code reaches, and the jobs need no secret, no ID token, no tailnet and no broker.
A push run runs the pushed branch's workflow files and code, and the log of a run of this public repository is public, so each stored secret lives in an Environment that admits main alone, which a push run of a branch cannot read.
Rule 19 (q) refuses in either file a read of the secrets context, a grant of id-token: write, and a step of the Tailscale action or of the results action.

What stays the same: a branch's test code still runs in the job that writes the report, and can
still print a false verdict, as it could when the job wrote its results through the broker. The
commit, the job and the check of each result are read from GitHub's record of the run and from
the files at its commit, never from the job.

## Changelog base

A dispatch that names `migration-base` checks the fragments added since that commit.
That is the base the changes job measured the dispatch against, and the script reads the input only from `MIGRATION_BASE`.
