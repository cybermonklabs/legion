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
where most of these comments first stood.
Text moved here from .github/workflows/ci-job-models.yaml names that file, and the job, step or key it is about.

## How the changes job selects jobs and targets with Bazel

No path filter or generated filter table is consulted for selection.
Modelled tests, checks, builds and harnesses have Bazel targets beside their code.
Complete native fallbacks remain for `test`, `envoy-go`'s five unit legs, `envoy-go-race-docs`,
the pull-request lane's `ask-card`, and the browser and pgvector-textsearch image jobs.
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
  - `workflow`: a merge group changing any file under `.github/workflows/` (in its own entry or
    in one ahead of it), or a pull-request-like run changing `.github/workflows/ci.yaml`: runs
    every job whole with no Bazel step.
  - `query`: the one mode that sets Bazel up, and runs `bazel/affected.sh <base> <head>`, which
    uses bazel-diff to hash both the base and the head commits in the first job (storing nothing
    between runs) and prints the reached test targets. On a pull-request-like run, a job whose own
    called workflow changed also runs whole. The step that sets Bazel up and the one that runs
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
A different output can still suppress a native call when a full lane replaces it.
Graph checks retain the native callers' prepared step-input declarations, while the coverage tool inventories their actual native commands.
Native status does not apply to modelled siblings in the same reusable workflow.
The native ask-card inventory retains its pull-request-only eligibility; it is not merge-group execution.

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
The jobs only a pull request runs (`dispatch-browser-pr` and `changelog-fragments`) never run in the merge queue (#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue), and `worker-image` runs there alone (.github/ci-notes/ci-job-worker-image.md#why-the-job-runs-on-merge-groups-only).
`ci-ok` fails when `changes` failed or reported `selector_failed=true`, or when a job `changes` selected did not succeed.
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
of it end (.github/scripts/ci-ok-report.sh's header says what that costs), and the ci-ok job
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
The ci-filters job's `.github/scripts/check-workflow-files.sh` (rules 12 to 17 in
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

Caches: no pull request or merge queue job saves an Actions cache entry.
On dispatch or on a scheduled run, setup-bun, architecture-check and spec-check can save one.
dispatch-two-builds restores the two
earlier Dispatch builds it runs (ci-job-dispatch-two-builds.yaml) and builds one on a miss;
ci-caches.yaml's dispatch-builds job fills both on main (the two-build section below says why).
setup-go caches nothing here (`cache: false` on every step, the two check actions'
included). The jobs that cache Go restore, in steps of their own, one of the families below with
actions/cache/restore: go-daemon (typecheck, daemon-go, plugin-pack — which compiles internal/daemon's
test binary with no race detector — step-models-chain, which compiles that
package's test binary under the `e2e` tag, and pi-legion; the test job restored
it while it ran the daemon's Go suite and does not now), go-docs (docs, and the build job
of docs-pages.yaml, which saves it), go-envoy (envoy-e2e-local, envoy-session-stall and
envoy-refill, which build the same listener and natsd, listener-server-change and
envoy-go-build, which build the listener, and envoy-go-checks, whose script tests run under the
setup they had in envoy-go-build's job), go-envoy-test (envoy-go, whose Bazel tests start host go
builds, the multiprocess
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
job that restores it downloaded the growth) and from the module cache every zip, which no build
reads (.github/ci-notes/ci-caches.md#why-the-fills-delete-the-module-zips), and saves the result under the job's key followed by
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
ci-caches.yaml's browsers job, the only writer of that entry, is gone with the restores
(dispatch://INFRA-1443). setup-bun reads and writes its cache only on main
(.github/actions/setup-bun), and
not in the tool-fallback and tool-fallback-arm jobs at all: that action reads the id of the
job that called it and passes no-cache for those two on every ref, so a restored Bun cannot
stand in for the install each of their cases is a reading of. Two more families are the composite
actions' own: `architecture-check-<os>-<arch>-go<version>-<hash>` is
.github/actions/architecture-check's, and
`spec-check-<os>-<arch>-go<version>-<hash>` is .github/actions/spec-check's; envoy-go-build runs
both. Each action restores its family and saves it itself, from $RUNNER_TEMP/architecture-check
or $RUNNER_TEMP/spec-check and not from the Go caches above, keyed on the Go version its own
setup-go installed and on the SHA-256 of packages/envoy/go.sum (a miss restores the newest entry
of that Go version), and the ci-caches.yaml job of the action's name fills it on main. Each
action saves only in a push, schedule or workflow_dispatch run, so within this workflow, which
runs on no push, only a dispatched or a scheduled run can save it (the bypass check dispatches
one at main), only on a miss of the exact key, and into the scope of the ref it ran on.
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
    (ci-images), mise and jj (pi-shared) and elan (model-airlock) are;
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
    own pair (ci-job-envoy-go-build.yaml says what the arm64 runner built instead);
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
selects every job there.
A dispatch of any other branch selects what `bazel/affected.sh` reaches from that branch's merge
base with main, as a merge group does, unless `every-job` is set
(.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job),
and it reports under names of its own
(.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own).
release-envoy-listener.yaml's release_publish dispatches it at each legion-envoy-v* tag it pushes,
naming the release before that one, and that run selects the two-build job alone
(.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).
`schedule` starts two runs at main's tip: one daily run (`37 16 * * *`) that selects every job a
merge group can run with no Bazel selection (the audit of Bazel selection) plus daily deep models,
and one weekly run (`7 0 * * 1`) that runs only the router and plan-workflow's deep compile,
equality and shard parts
(.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
workflow_call is .github/workflows/large-pr-lanes.yaml's: it calls this file on an approval's
pull_request_review event, which the called run keeps as its own event, so `changes` selects as
on a merge group (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).
It passes no input. The `migration-base`, `every-job`, `two-builds-previous`, `formal-models-deep`,
`formal-models-shards`, `formal-models-models` and `round-trips` inputs belong to a dispatch.

## The daily run: every job a merge group can run, at main's tip

The `schedule` trigger starts two runs on main: the daily run (`37 16 * * *`) and the weekly run of
plan-workflow's shards (`7 0 * * 1`, Monday 00:07 UTC). GitHub starts a scheduled run on the
latest commit of the default branch, main, with main's copy of this file: a schedule starts from
the default branch alone (GitHub's "Events that trigger workflows", `schedule`), so a change to
the trigger, or to what a scheduled run selects, takes effect once it is on main, and no pull
request's run shows it. The trigger is this file's, and no workflow of its own calls this one: the
deployment reads the scheduled runs by workflow file and event.

What the daily run runs, and why. A merge group runs only the jobs and targets Bazel reaches from the queue's
base, so a test with a missing Bazel dependency or `data` entry passes a merge group that changed
that input, and fails later in a group that did not. The daily run selects every job a merge
group can run, whole and with no Bazel selection, so any test selection missed still runs at main's
tip within a day: it is the audit of Bazel selection, and a job it fails that the merge groups
before it skipped points at a missing dependency or `data` input in that target's `BUILD.bazel`.
What it does not run: cancel-started, which cancels the runs of the groups the queue replaced,
while a scheduled run replaces none, and worker-image, which runs on a merge group's first attempt
alone (.github/ci-notes/ci-job-worker-image.md#why-the-job-runs-on-merge-groups-only).

What it runs that no merge group runs: formal-models-deep, with `deep-scope: daily`: the fixture's
and the airlock's deep parts, and plan-workflow's two compiles and its 82 daily parts, with no shard
part and no equality part. No verdict waits for it (#what-formal-models-deep-runs).

What the weekly run runs: the changes job and formal-models-deep alone, with `models: plan-workflow`
and `deep-scope: weekly`, which is plan-workflow's family compile, its two logical equality parts
in four equality jobs, and its 512 shard parts, at most 32 at once (#what-formal-models-deep-runs). The family's shards take
hours of runner time that the daily run cannot give them, so they run once a week, in the hour the
repository's runners are least used. The changes job's scope step reads the cron of the run
(`github.event.schedule`) and writes `formal_models_deep=true` with no `every_job` for that cron,
as for a deep dispatch, so the run has no base step, no Bazel query and no slow-suite statement.
Every other job of this file carries `github.event.schedule != '7 0 * * 1'` in its `if:`: lint and
priority-conflicts, which no output selects; each fail-open job, which would start where the
changes job fails; each job an output selects, since the answer step writes every output true where
it cannot answer; and pr-title, private-names and ci-ok. So the weekly run starts no other job
whatever the changes job answers, and posts no verdict on main's tip: a run that tests one model
says nothing about the commit, and a job the run skips posts its name expression's text, never a
required check's name. Its failed run is its alert, as a failed part of the daily run is. GitHub
compares the null `github.event.schedule` of every other event with the cron as numbers, 0 and
NaN, so the term is true on a pull request, a merge group and a dispatch, and the daily run's cron
is another string. Rule 16 of check-workflow-files.sh holds the term on pr-title, private-names and
ci-ok (`.github/scripts/workflow_paths.py#NOT_WEEKLY_DEEP_SCHEDULE`), and
ci-router-outputs.test.sh holds which jobs each of the two schedules starts, where the answer step
answers false, answers true and fails, and where the changes job fails.

The daily run's hour, 16:37 UTC, and the reading it rests on: 2,564 merge-group runs of ci.yaml were created in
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

The weekly run's hour, Monday 00:07 UTC, and the reading it rests on: the runs of this repository
that were queued or in progress in each hour of the week, over the three weeks from 2026-11-16
(`gh api repos/cybermonklabs/legion/actions/runs?created=…`, each run counted in every hour it was
open in). The hour from Monday 00:00 UTC had the fewest, a mean of 36.4 at once and at most 95,
and the six hours from Monday 00:00 are the six lowest of the week; the busiest hour, from Sunday
18:00, had a mean of 242.5 and at most 476. Minute 7 is off the hour, as minute 37 is.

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

The daily run's verdict, on main's tip. The changes job's ref step reads refs/heads/main on a scheduled run,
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

private-names (#the-private-names-job-on-a-merge-group) runs on the daily run too, over main's
tip, and is named `private-names (schedule)` there, which no ruleset reads: the plain name, a
check main's ruleset requires, stays off every run a merge group did not start, as pr-title's
`(schedule)` name keeps the plain pr-title off the daily run. What the job runs on that run is
main's own: a schedule runs main's copy of this file over main's tip, so no pull request changes
it, and the job holds no list (PRIVATE_NAME_PUBLIC_ONLY=yes) and `contents: read` alone.
check-workflow-files.sh rule 16 holds its name and its `if:`
(`.github/scripts/workflow_paths.py#merge_group_check_name` and
`.github/scripts/workflow_paths.py#merge_group_check_job_if`).

What a scheduled run ran is the list `bazel/coverage-list.py --compare` holds the Bazel targets to:
`bazel/coverage-list.py` lists every test a run ran, every test the head's targets hold, and each
test of the first that none of them holds. On a scheduled run whose jobs uploaded go-test-events,
bun-test-reports or harness-times artifacts, run `--from-run` from the root of a checkout at the
head, with Bazel on PATH (its header says what each shape maps to).
Every job's log is read too: some tests are in no artifact, only in a step's log (a `go test`
without `-json`, a harness a step runs by its path, a Bun file with no test case, a Lake library).
The reader takes a log a line at a time, so no log is held whole in memory.
`--from-graph` also requires the Go toolchain and an installed Bun workspace with Playwright for native fallback inventories.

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
run uploads `bazel-bep-<job>-<unit>-<leg>`: `gh run download "$run" -p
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

The `round-trips` choice sets how a selected envoy-go job [measures its Postgres round trips](#the-round-trips-of-each-envoy-go-jobs-postgres) and defaults to `default`.
It does not select jobs; use `every-job` when the branch's diff reaches no envoy-go target.

The changes job's step "Read whether this run selects every job" decides the scope, and writes
`every_job=true` on a `workflow_dispatch` run whose ref step read exactly `refs/heads/main`, whose
`every-job` input is true, or whose ref is no branch, and on every scheduled run
(#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), and on no other event. It never
does so on a dispatch that names `two-builds-previous`, which selects the two-build job alone
(#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone), or on one that sets
`formal-models-deep`, which runs only the deep model job
(#a-dispatch-can-run-the-formal-models-at-deep-depth): the scope step writes `two_builds_alone` or
`formal_models_deep` instead.
On every other run it writes each of them empty, which an expression reads as false; it never writes
`false`, a non-empty string an expression reads as true. Every output that selects a job or a step opens with
`steps.scope.outputs.every_job && 'true' ||`, and every Bazel step is skipped when `every_job`,
`two_builds_alone` or `formal_models_deep` is set. `.github/scripts/ci-router-outputs.test.sh` evaluates ci.yaml's own
steps and outputs (`.github/scripts/ci_router_outputs.py`) and holds them to this: a dispatch of
main selects every job; a dispatch of a branch selects what a merge group with the same answer
selects; a tag dispatch, `every-job` and a scheduled run select every job with no Bazel step.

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
after the every-job term. `lint`, `priority-conflicts`, `pr-title (dispatch)` and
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

`gh workflow run ci.yaml --ref <branch> -f formal-models-deep=true` runs every model's deep parts
(excluding the 512 plan-workflow shards, `deep-scope: dispatch`) on that branch's head; adding
`-f formal-models-shards=true` sets `deep-scope: all` to include the 512 shards as well, and
`-f formal-models-models='<id> ...'` limits them to the models it names (every model when empty):
the formal-models-deep job (#what-formal-models-deep-runs). So a branch's own deep parts run before
it merges, through the copy of the workflow on that branch. The scope step writes
`steps.scope.outputs.formal_models_deep` for such a dispatch of a branch, refuses
`formal-models-shards=true` unless `formal-models-deep=true` (`formal-models-shards requires
formal-models-deep`), and refuses tags and combinations with `every-job` or `two-builds-previous`;
a refusal fails the changes job, which formal-models-deep needs, so no part runs then.
A deep dispatch skips the base step, the Bazel query and the slow-suite statement, and no output
of the changes job reads `steps.scope.outputs.formal_models_deep`, so it runs no job a change
selects, including every model's fast check (#what-model-fixture-runs,
#what-model-airlock-runs and #what-model-plan-workflow-runs): formal-models-deep runs on the input itself.
The router's always-run jobs and final checks still run, and none of them waits for the deep job.
On main, this limited run reports `ci-ok (dispatch)` and does not change other `ci-ok` checks.
Each deep router dispatch has its own workflow-level group, keyed on its run id
(#what-a-newer-push-cancels-and-what-is-never-cancelled).
`bazel/bazel-select.test.sh` holds the plan and the answer of such a dispatch.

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
diffs from the same commit, runs every job whole when any entry changed a file under
.github/workflows/.
The cost: a group of several entries runs the union of its entries' jobs and checks, more than its
own entry selects; with the setting on, every group must pass anyway, so that union buys nothing
there. Once the group ahead has merged, main's tip is that group's head, and the base moves up to
it.

Every step that checks a merge group's change reads this one commit, which
edited-migrations-base.sh finds: the changes job's plan, and through it the workflow rule,
bazel/affected.sh's diff and the answer,
envoy-go-build's edited-migrations check and the pmdoc differential that takes its base,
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
measures from main's commit, the target the entry ahead reached runs, and a workflow file the
entry ahead changed runs every job whole.

The lint job's Gazelle check compares the full checked-out tree with Gazelle's output on both
pull requests and merge groups, without reading a changed-package list
(.github/ci-notes/ci-job-lint.md#the-full-tree-gazelle-check).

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
No leg of formal-models-deep has a concurrency group of its own. Other dispatches of a ref
other than main key on that ref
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
ci-images (the ghcr.io push its copy makes), worker-image (the image
push and its attestation's scopes) and the Go test jobs and the model jobs (`id-token: write`
beside the three scopes, for the results step's token: the next section). docs-pages.yaml
publishes the site to GitHub Pages.

The workflow's top-level block is anchored as `ci_job_permissions`, which calling jobs that need
the same three scopes name as `*ci_job_permissions` rather than repeating them.

## Why each Go test job ends by reporting the results of its spec checks

Each Go test job with a results step runs .github/actions/dispatch-results as the step just before
its ci-ok report, which rule 16 of check-workflow-files.sh holds last.
The step writes to Dispatch the result of each check of .dispatch/spec whose test part names the job its check run maps to, from the job's go test -json files, with the job's own GitHub Actions token.
A job reports what it ran itself, and Dispatch takes such a result only for the job the token's check run maps to and the commit that check run names, its head_sha.
On every leg that runs Go test targets, .github/actions/bazel-test converts each target's test.log into `$RUNNER_TEMP/go-test-events/`, one `*.jsonl` per target, with the host go the job sets up.
Native Go test steps keep their events there too.
Where a job uploads the events, its results step runs after the upload.
Its `if:` is `!cancelled()`, so a job whose tests failed still writes its failures and its passes.
model-fixture, model-airlock, model-plan-workflow and formal-models-deep (.github/workflows/ci-job-models.yaml) upload no go test events, and end with the same step, given `outcomes` in place of `report`: the lines that the step before it, .github/scripts/model-outcomes.sh, writes from the job's steps context.
Each check step's id is `check-<check id>`, the id of a check of .dispatch/spec (models.yaml for the fixture and the airlock, plan-workflow.yaml and plan-workflow-setups.yaml for the plan workflow) whose selector is `<model id> <check id>`; where a leg passes `--suffix`, the step's id leaves the suffix out, and its line is `<check id>=<outcome>`, its outcome as GitHub gives it.
No other step of those jobs has an id that begins `check-`, since the script takes every step whose id does for a check step.
The results step gives success a pass, failure a fail, and any other outcome, skipped and cancelled among them, could_not_run.
The script fails the job, after it writes the lines, where a check step that ran has no check or a check of the job has no step.
Each fixture or airlock leg of formal-models-deep runs it with `--leg <part>`, so it takes the leg's one check step, `check-<part>`, and none of the other legs', which the leg skips and whose lines would write could_not_run over the results of the legs that ran them; a skipped step of no check of the leg is passed over.
A plan-workflow part passes its leg and the suffix that its read step writes (OUTCOMES_LEG, OUTCOMES_SUFFIX), selecting its one or more checker steps, and takes none of the other legs' in the same way.
The plan-workflow fast check is five jobs under its one caller (#what-model-plan-workflow-runs): each declaration's test.job names the job that holds its step, so each job's outcomes step lists that job's checks alone; the checks-test, approved and gen legs of the job of the caller's id pass `--leg plan-workflow-<leg>`, the legs of model-plan-workflow-tests and model-plan-workflow-composition-tests pass the prefix of their one test module's check, each leg of the fixture job passes `--leg plan-workflow-fixtures`, or `--leg plan-workflow-fixtures-<part>` in a leg of one part, and its fixture as `--suffix`, with `-seed-0x6543` after it in a leg at seed 0x6543, and each leg of the witness job passes its group's check ids as `--checks`, as each of the two typecheck legs of the caller's job passes its own.
The step hands the script the steps context in its env, as STEPS.
envoy-go-race-forced-order has no results step: its targets are harnesses that run go test themselves and so are no Go test targets.
Neither has step-models-chain, whose test runs with `-test.v` (its target's args), under which a test can print a line that reads as its own pass.

It is `continue-on-error: true`: a write Dispatch refuses or a secret that is not set shows as a
red step on the run, and never fails the job or blocks a merge, since the job's verdict is its
tests'. The Tailscale join is best effort: if it fails, the action prints a notice and still
reports to the configured URL. The calling jobs of ci.yaml grant `id-token: write`
for the token and pass the secret DISPATCH_RESULTS, the action's config, never `secrets:
inherit`. Their scopes and the secret are one YAML anchor each, `go_test_permissions` and
`dispatch_results_secret` on daemon-go, the first of them, which the others name as aliases: 20
blocks written out would take ci.yaml over check-workflow-files.sh's 64,000 bytes.

A pull request review's run of large-pr-lanes.yaml, which runs a large pull request's slow jobs
of ci.yaml at its approval, reports too. Its job approval passes ci.yaml DISPATCH_RESULTS by
name, and no other secret, since a called workflow gets a secret only from its direct caller;
ci.yaml declares it for workflow_call, not required, and hands it on as its own runs do. The pull
request's own pull_request run gets that secret already, and runs the same ci.yaml, so its
approval run gives the pull request's code nothing new, and a fork's review run gets no secret
from GitHub. Its check runs are named `approval / <ci.yaml's job> / <called file's job>`: the
action reads large-pr-lanes.yaml through git at the token's workflow_sha and hands it to
spec-check and ci-report as `--caller-workflow`, which take the name after `approval / ` as the
name of a run of ci.yaml. Its token names no base_ref (run 47834167184), so the action reads the
pull request's base from the event's payload, and Dispatch from the first parent of the merge
commit the run tested, which must be a commit of the default branch; that merge commit must have
two parents, the second of them the check run's head_sha, since a stale refs/pull/<n>/merge could
run an older head while the run's check runs name the newer one. Each run that reads its token
prints one notice that names the run the token names, its event, refs, commits and check run, and
never the token.

A job no check names pays the token request, one read of its check run from GitHub's API, and a
`go build` of spec-check, which took 24 s in a pod of two CPUs with an empty build cache and the
module cache warm, and then stops with a notice: it installs no Bun, joins no tailnet and
builds no ci-report. On a pull request's run it also pays, before spec-check's build, a fetch of
the pull request's head, one commit deep, since the checkout holds only the merge commit. A run of
another event, and a fork's pull request, stop before any of that. So does a pull request into
another branch than the repository's default branch, the base the event's payload names on
either pull request event (`.pull_request.base.ref`), since GitHub sets GITHUB_BASE_REF on
pull_request and pull_request_target alone, with a notice that names both, since its run tests
its head merged into code the default branch does not hold and Dispatch takes none of its
results.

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
The native `browser-image` and `pgvector-textsearch-image` jobs have no Bazel execution unit.
Their policy-only outputs, `browser_image` and `pgvector_textsearch_image`, admit both jobs on non-draft runs except `two-builds-previous` and `formal-models-deep` dispatches.
ci-ok maps the callers to those outputs in `selected_by`, not `always_run`, and accepts those dispatch skips.
Both callers remain in ci-ok's `needs:`, and an admitted caller must succeed.
A cancelled run or a merge-group re-run attempt does not start either caller; a failed `changes` job does not suppress them.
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
`private-names` runs on a merge group's first attempt, for the check of that name: its result is
the group's `private-names` check run, so it carries no report step, and the verdict waits for
nothing of it (the next section says why the job exists). On the daily run it runs as
`private-names (schedule)`, and a failure of it shows in the run's conclusion.
`formal-models-deep` runs model deep parts on the daily and weekly schedules and on a deep dispatch.
It runs on no pull request or merge group, and no gate, approval or merge waits for it.
The jobs, dependencies and limits of plan-workflow's 596 logical parts are described in #what-formal-models-deep-runs.
The verdict's `needs:` would wait for those parts, so it waits for none of them.
The job carries no ci-ok-report step and receives no `ci-ok-changes`.
A failed part fails its leg and the run, whose failed conclusion is the alert (#what-formal-models-deep-runs).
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

changes, pr-title, cancel-started and ci-ok run on arm64: each runs JavaScript actions and
shell scripts over the image's own gh, jq, yq, git and coreutils, and builds or fetches no binary,
so the architecture reaches nothing they compute; at busy hours the x64 pool queues a job for
about 15 minutes where the arm64 pool starts one in seconds (INFRA-4222). priority-conflicts
runs there for the same reason: git, jq and gh are all it runs.

## Why a change that conflicts with a priority pull request fails

A pull request labelled `priority` merges first. No other change may land ahead of it a conflict
with it, which would leave the priority pull request, once approved or queued, to resolve a
conflict it did not make. The priority-conflicts job runs .github/scripts/priority-conflicts.sh on
every pull request that is not a draft and on every merge group, and no output of changes gates it, so
ci-ok fails with it and the check is required without a change to main's ruleset. A person
asked for exactly that: a blocking check that holds every other change to the priority pull
requests all the time. The script's header says what it reads, what counts as a change's
conflict, and why a read it could not make fails the check rather than pass it.

The label is read live on every run, through GraphQL, a page of 100 at a time, and the check makes
no Dispatch call: whoever keeps the label in step with the priorities moves it on the pull
requests, and the next run reads it. Only a priority pull request that is approved or in the merge
queue is held against other changes: one still in review may change much before it lands, and
holding every other pull request to a head that may not merge would block work for nothing. A
change whose every pull request is labelled `priority` is not held to the others; a priority pull
request in a merge group with other pull requests is judged with them. In a merge group the change
is every squash commit from main's commit under the group to its head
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
is a standard runner of a public repository and bills nothing. Its timeout is 10 minutes; it
fetches only when a priority pull request other than the event's own is approved or queued, and
the script's header counts the git merge-tree runs it makes for each.

## Priority checkout

The job reads nothing of the tree but priority-conflicts.sh, the gh-read.sh it sources, the merge-group-entries.sh it runs on a merge group for the group's pull requests, with the edited-migrations-base.sh that one runs for main's commit under the group and its fetch helper (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), and the ci-ok-report action, so the .github cone is the whole checkout it needs.

## Priority fetch

`.github/scripts/merge-group-entries.sh#base_seconds` bounds the priority check's base fetch, as the changes job's base step is bounded.

## What the priority-conflicts job's scopes are for

`pull-requests: read` is the script's one read: the open pull requests labelled priority,
through GitHub's GraphQL API. `contents: read`, `actions: read` and `checks: write` are the
ci-ok-report step's, the step every job ci-ok judges ends with. The script's fetch needs no
token: this repository is public, and the script fetches it anonymously, as the ci-ok job's hold
step reads the queue's refs.

## The priority-conflicts job's checkout, and its fetch's bound

The priority-conflicts job reads nothing of the tree but priority-conflicts.sh, the gh-read.sh it
sources, the merge-group-entries.sh it runs on a merge group for the group's pull requests, with
the edited-migrations-base.sh that one runs for main's commit under the group and its fetch helper
(#the-commit-a-change-is-measured-against), and the ci-ok-report action, so the .github cone is
the whole checkout it needs.

On a merge group, `.github/scripts/merge-group-entries.sh#base_seconds` bounds the base script's
fetch as the changes job's base step is bounded, so the step's other reads keep the rest of the
job's timeout-minutes of 10.

## What the changes job selects, and the two terms every job carries

Selects the jobs that read what this change touched. Skipped on a draft pull request, so no
test job runs; marking it ready for review starts a run that selects by the same diff.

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

## The changes job's time limit

The changes job's timeout-minutes, 40, is above the sum of its steps' own timeouts, 39 minutes:
the filter generation's 9 (ci-filters-generate.sh stops this tree's run at 300 s and kills it 15 s
later, and bounds the base's fetch at 65 s and its install at 125 s, so it ends within 505 s), 3
each for the two cache restores, the checkout, the Go install, Bun's setup and install, the merge
base, the upload and the paths filter, and 1 each for the ref, the scope and the statement of what
decided each slow suite.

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

## Why the daemon's Go suite has an output of its own

The daemon's Go suite, a job of its own since dispatch://INFRA-1413: the test job used
to carry it behind the `test` output, so a change to a shell script ran it too. It is a slow
suite (.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request): 43.1 minutes at
the 90th percentile of a pull request's run on 2026-11-22.

## Why the plugin pack has an output of its own

The one test of that suite that packs the two plugin releases, in a job of its own: its
pack reads bun.lock, so with it in daemon-go a lockfile change ran the daemon's whole Go
suite (dispatch://INFRA-1413, A4).

## Why the step-models chain is a job of its own

The chain drives both real harnesses behind the real shim and the real daemon, in a job of its
own. It is the one job of ci.yaml that runs the daemon's `e2e` build tag. Its two tests need Oh My
Pi, Claude Code, a Postgres service and a NATS image, which no other daemon lane needs together.
It is a slow suite (.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request): the
merge queue runs it on the tree the change lands as. Its steps are in
.github/workflows/ci-job-plugin-pack.yaml, which it shares with plugin-pack. ci.yaml may call no
more reusable workflows, and that file is the nearest one. Both jobs run named tests of
internal/daemon on the real Oh My Pi, off the go-daemon cache family
(.github/ci-notes/ci.md#two-jobs-that-call-one-file).

Its step joins `-tags e2e` with `-run`, so it runs those two tests and none of internal/daemon's
untagged tests. Its untagged companion is `daemon-go-race-legs`. The one run of the package untagged
is that matrix's step "Test internal/daemon under the race detector", whose legs ci-ok reads
through ci.yaml's daemon-go ([below](#a-job-split-into-legs-is-judged-through-its-caller)).
Both `step-models-chain` and `daemon-go` run Bazel targets on `//packages/daemon/internal/daemon`,
so Bazel selects each when its inputs change; `ci.yaml`'s own label terms turn each output on. So a
pull
request that needs this job's result at its head carries `lane:step_models_chain` and
`lane:daemon_go_tests` together. `lane:step_models_chain` alone runs the tagged
job while its companion stays off. Such a run is not the paired result
(.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).

## Why the private-name port harness has an output of its own

The private-name port harness, in a job of its own: it builds the `legion` binary of
this head, so as a step of the test job it put that build's whole closure on the test
filter (dispatch://INFRA-1413).

## Why the session message-wait suite has an output of its own

The session message-wait suite, in a job of its own: it is the one test of the test job
that needs a database, and a Postgres service there would start one for every change
that selects any of that job's harness steps.

## Why the browser image's build carries no label term

The browser image's build has no label or graph-selection gate.
Its policy-only `browser_image` output admits the whole native image workflow on every non-draft run except a `two-builds-previous` or `formal-models-deep` dispatch.
The image is what the shard and alone jobs of .github/workflows/dispatch-browser.yaml pin,
so gating its build behind a label would leave a pull request that edits the Dockerfile
writing a row whose digest the package does not hold, which the ci-images job then refuses.

## The browser suite's two outputs, one per lane

Two outputs, one for each caller of `.github/workflows/dispatch-browser.yaml` that `ci-ok` needs.
Each modelled lane's targets declare the inputs its Playwright projects read, and its shard
targets name the same `:e2e_data`.
`dispatch_browser_pr` admits `dispatch-browser-pr` independently of its own graph reach, because
that call also owns the native ask-card job.
Its modelled shard and embedder jobs still read their own unit selection.
When the same pull-request run selects the full lane, its output is false: the full lane runs
every one of those rows and the same embedder check, so a second invocation adds no coverage.
The condition checks `steps.select.outputs.dispatch_browser == 'true'` as well as
`lane:dispatch_browser`. With no full-lane selection, the pull-request lane still runs. `ci-ok`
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
(below), so a slow test runs once, in the queue, and main stays green. The rule that sorts a job,
read off its
pull-request runs (attempt 1, every leg of the job that ran succeeded, a job's time from its first
leg's start to its last leg's end; the numbers below are one day's):

- A job whose pull-request run takes 10 minutes or less at the 90th percentile runs on a pull
  request wherever Bazel reaches one of its targets.
- A build, vet, format, typecheck or lint check runs on a pull request whatever its job's time,
  so a change that does not build or is not formatted fails while its author still has it.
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
- on the pull request: envoy-go-build 6.8 and the halves split off the jobs above -
  tooling-checks 1.0, pi-legion-build 0.8 and envoy-infra-build 3.0 - dispatch-browser-pr 14.2,
  and every other job, each at 9.8 or less.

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
  neither held nor refused. That is the stated limit of this rule, and the test shows it.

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

No file outside .github is read for its citations. The check runs in the lint job, which every
pull request and merge group runs, since a rename can be in any file of the repository, after the
job's setup-go and its bun install, which its scanners need, and its test,
.github/scripts/ci-citations.test.sh, runs just before it. The TypeScript scanner's bun run
resolves typescript from this repository, where the scanner stands: in CI from the node_modules
that the lint job's bun install --frozen-lockfile fills from bun.lock. A local run with no
node_modules does not fail on that: Bun installs typescript itself into its own cache, at the
version the root package.json and bun.lock give.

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
to run held-back suites.
On 2026-11-30 the sixteen suites took 82,746 of the 172,422 pull-request runner-minutes, 31,803
of them under `full-ci` on heads a later push replaced, and 57 open pull requests carried the
label (dispatch://INFRA-6366).
A label that names no such output - a misspelling, a job id such as `lane:envoy-go` where the
output is `lane:envoy_go`, or an output that is not held back - turns on nothing and fails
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
naming no such output, `full-ci` among them, turns on nothing.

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
  (`packages/daemon/internal/workflow/review.go#changesOnlySkippedRuns`, dispatch://INFRA-6293).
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
  `packages/daemon/internal/workflow/wake.go#wakeOnSettlement`, dispatch://INFRA-6293). Since
  `lead` and the hold post under those texts, a later review never leaves a skipped `lead` or
  `ci-ok` over an approval-time run's at the same head: a skipped run replacing a run of another
  word, which the daemon tells its roles of and wakes a pod for.
  - `lead` decides whether this approval runs the suites or follows the approval-time run
    already at this head: the earliest older run of this workflow at the same head whose ci-ok is
    still open or passed (`.github/scripts/large-pr-lanes.sh lead`). So one approval-time run at
    a time tests a head, unless GitHub refuses `lead`'s read, and later approvals of it, a third
    as much as a second, conclude as that run does. Two runs at once would meet in ci.yaml's
    concurrency group, which on this event is the merge commit (`ci-<sha>`), and in
    ci-image-build.yaml's workflow-level group for each image, keyed the same way: GitHub keeps one running
    and one pending run per group, and a third arrival cancels the pending one, whatever
    cancel-in-progress says, which would leave a failed ci-ok with nothing failed. A second call
    that does start, after a refused read, lists no job while it waits in that group, so its own
    ci-ok fails 300 s after its `lead` ended. The group keeps that call waiting rather than
    cancelling it (`cancel-in-progress` is false; only a third call would cancel it), so it starts
    once the first run ends and runs every suite again (#5347's run 45411425611: its `approval / changes` started 5 s after the
    first run's `approval / ci-ok` ended). Its failed ci-ok stays until that run has ended and its
    failed jobs are re-run (`gh run rerun <run> --failed`, which GitHub refuses with HTTP 403 while
    the run is still running); the new attempt concludes as the suites that ran did. Its `lead`'s
    warning and its hold's error say so. Keying those two groups per run on this event instead was
    weighed and not taken: ci-image-build.yaml is part of every built image's build recipe
    (ci_images.py's recipe_sha256), so any edit of it rebuilds those images and moves their rows, and
    following does the same work with no second run of the suites at all.
  - `approval` calls this file, through its `workflow_call` trigger, when `lead` says to run. A
    called workflow runs under its caller's event, and on pull_request_review the lane term
    of every held-back output (`!steps.event.outputs.pull_request || …`) is true, so each takes its
    selector's verdict (its unit in `bazel_units`), as on a merge group. ci-router-outputs.test.sh holds a review run's
    outputs equal to a merge group's for the same selection. This file's own ci-ok judges
    that run as `approval / ci-ok`, a name no ruleset reads.
  - `ci-ok` is the check main's ruleset reads. GitHub creates the check run of a job with no
    needs when it creates the run, and that of a job with needs only once they have ended: on
    run 45314504563, read at 2026-11-24T02:45:31Z, the `changes` and `pr-title` check runs were
    there from 02:43:54Z while 23 jobs ran, and no ci-ok check run was. So `approval / ci-ok`
    appears only at the run's end, and this job, which needs nothing, holds a pending ci-ok on
    the head from the run's first seconds, then concludes as `approval / ci-ok` concluded, or as
    the ci-ok of the run it follows (`.github/scripts/large-pr-lanes.sh hold`). A run that ends
    with no verdict fails it, and so does a caller that never starts, five minutes after `lead`
    ended, so a broken or cancelled run never holds the head pending until the job's timeout.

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
header records a review's run that waited for a runner holding the required pr-title pending
until the queue took the pull request (dispatch://INFRA-1825). This mechanism's case differs from
both: the head holds the push run's ci-ok, passed, under the `pull_request` event, beside this
workflow's ci-ok, pending, under `pull_request_review`. Whether GitHub refuses
`enqueuePullRequest` then is UNKNOWN: no large pull request has been approved on main with this
workflow there. The first such approval answers it, and until it does, whoever enqueues a pull
request labelled `large-pr` waits for its review-event ci-ok to conclude first, and enqueues
only on success. Legion's merger enqueues with `enqueuePullRequest` and waits for a required
check still running (packages/daemon/internal/prompts/roles/merger.md, steps 4 and 6), but
Legion's own readers do not read checks as GitHub does: cistore keeps one check run per name and
GitHubLink.tsx the newest per name, workflow and event, where GitHub's rollup reads every one of
them, so either can show a head green that GitHub holds (dispatch://INFRA-5728). The seconds
between the approval and GitHub creating the run, before the ci-ok check run exists, are open in
any case: on test pull request #5347 the ci-ok job was created 4 to 7 s after the review's
submission (reviews 6038732981, 6039778587, 6040743425 and 6040755108), and the rollup read
PENDING 9 s after it. Over the 384 queue entries of the 228 pull requests merged from 2026-11-23
to 2026-11-24 12:00Z, the shortest time from an approval to the next entry was 7 s, and 2 entries
came within 10 s of theirs, both enqueued by the coordinator.

Why a run that tests nothing leaves no passing ci-ok. A skipped job's check run is a passing
required check, so a skipped job named ci-ok on a head whose own ci-ok is red would read as
green to any reader that takes one check run per name. Both jobs here are skipped on every
review but a large pull request's approval, and GitHub evaluates a skipped job's name not at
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

## Why envoy-go's build and checks come back on every push

envoy-go's build and checks (envoy-go-build: the format and generated-code checks, the vets,
the migration check and the build and pack of the envoy commands), split out so they come back
on every push: no lane term, only the every-job one,
`steps.scope.outputs.every_job && 'true'`.
The format, generated-code, OpenAPI, pmdoc and migration steps run under `envoy-go-build / envoy-go-build-share` when Bazel reaches their targets, without a lane label.
The retired `envoy-go-build / envoy-go-build` name supplies no current proof.
A `ci_check` that needs those steps waits for the matching stable aggregate in the completion pull request; it must not migrate to this change-dependent physical share.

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

## Why dispatch-ui carries no label term

The dashboard's and the proof editor's fast checks (dispatch-ui): no label term, only the
every-job one, so they come back on every push.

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
(.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request). The same lines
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

Three fallback lines class a file by its directory: a file in a `bin/` directory or under
packages/daemon/docker/ is `shell`, and a file under packages/dispatch/e2e/ is `text`. Every line
of a file kind comes after them, so a file whose kind a line names takes that kind's class. A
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
tool's row is FAILED, naming the job's limit. The job's start is the `started_at` of the record
the queue read reads; when that read fails, the report looks for a Runner.Worker process among its
parents in /proc, as `.github/scripts/gh-read.sh#_gh_read_deadline` does
(`tools/quality/internal/busy/busy.go#WorkerStart`), which finds none once the queuing step has
ended and the pooled process is no longer a child of that step's shell. With neither, nothing
keeps the report inside the job's limit, so it sheds the whole-tree tools, as the busy limit below
does, and says why. The token the step passes reaches the queue read alone: the report takes
`GH_TOKEN` out of its environment before it starts a tool, git or docker. On a runner
(`GITHUB_ACTIONS=true`) the report removes none of its worktrees or files, since GitHub throws the
runner away, so no cleanup runs between the summary and its 15-minute bound. The report's verdict
is the check run
`quality-report`, posted complete through .github/scripts/post-check-run.sh, which no ruleset
requires. It is failure when a tool could not read its input, ran past its deadline or was not at
its pin (a FAILED row), or when a path has no class or one the table does not hold. A failed
check is read by Legion's daemon, which wakes the pull request's roles on "`<head>` failed
quality-report", so a role sees a tool that could not read the change as it sees any failed
check. It is neutral when a row is PARTIAL and none is FAILED: the tool ran, and the change holds
files it did not read (a TypeScript or JavaScript file in no tsc program, a Go file that the
default build tags leave out); the row keeps the counts of what it read, and the summary names
each file it did not, so the row is neither clean nor failed. GitHub and the daemon count neutral
as passed. Otherwise it is success. A new finding never fails it. The report writes the
conclusion into `conclusion` beside summary.md, and the post step (after the quality pool's wait)
posts failure when the file is missing, as it is when the 15-minute bound ended the report. A
fork's read-only token cannot post a check run, so the post step skips a fork's pull request; its
job summary still holds the report.

The quality report reads the guide checker and its tests through
`scripts/tsconfig.guide-layout.json`.
The guide layout step in `tooling-checks` still runs the tests with Bun.

The tools module's unit tests run in the text-checks job and block like any test; the ones that
need a real linter skip there (no step sets QUALITY_REQUIRE_TOOLS), since the report's own run on
every pull request reads the real tools.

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

The step reads golangci-lint's version from `tools/quality/internal/tools/golangci.go#GolangciVersion`, the pin the quality report installs, so the repository keeps one pin, and fails with an `::error` on that file when it finds no such line.
`go install` of a package at a version builds it with the Go `setup-go` installed, in module mode outside the workspace, so it reads no file of this repository.
It installs into `$RUNNER_TEMP/quality-cache/golangci-lint-<version>`, the directory the quality report later in the same job runs that version from, under its cache (`tools/quality/internal/run/env.go#DefaultCache`), and the report installs it only where no binary is there (`tools/quality/internal/tools/golangci.go#golangciInstall`), so a pull-request run builds golangci-lint once.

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

Copies every row .github/ci-images.yaml names into ghcr.io/cybermonklabs/legion/ci, then reads the
package to check that it holds every row. The order is the point: the read fails a row the
package does not hold, so the copy for this change runs first. Bazel selects this job when a change
reaches its unit's targets, whose step files (`//.github/ci/jobs:ci-images_steps`) hold the files
that decide what its steps do: the rows, the scripts, the module every reader of an image row goes
through and the actions; a change to its workflow file runs it whole. The gate's
other half reads the whole tree, and is a step of lint, which runs on every change: a file
that names a third-party registry again can be any file, and this job's targets hold few of them.
This job is the one copy path: it runs on a pull request and on a merge group, which is every
event that can bring a new row in, and a failed copy is re-run with `gh run rerun`.
The copy of every tool asset is filled here too, in the step after the image half
(.github/scripts/mirror-ci-tools.sh): it is the same package, under the same login, and the
tool-fallback and tool-fallback-arm jobs read what this step filled, so that copy must
land before them.

The tree-mode image check accepts `${{ matrix.model.postgres && '<pinned image>' || '' }}`
in a workflow service. An empty image starts no service. The checker accepts only this
matrix-flag form and checks its literal against the same pins as an unconditional image.

## Why the ci-images job holds packages write

packages: write is the ghcr.io push, which is `crane copy` for an image row and the
registry API call .github/scripts/mirror-ci-tools.sh makes for a tool row; actions: read
and checks: write are the ci-ok-report step's.

## The tool fallback proof: what it drives, what it only reasons about, and how to read it when it is red

The live proof of the second source every tool install of this repository now has: it faults
the host the first source is on, installs all ten tools through the source
.github/ci-tools.yaml names for each, and then serves twenty corrupted payloads and reads
the refusal of every one of them.
It is permanent rather than a scaffold. A second source nothing exercises rots — a copy
nothing fills, a seam a refactor dropped, a digest nobody reads — and the hour of 504s this
work answers is the hour nobody wants to learn that in (dispatch://INFRA-1873). This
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
A job whose log GitHub answers `HTTP 404` with `<Code>BlobNotFound</Code>` for did not hang
and was not cancelled: it lost its runner. The log is written when the runner finalises it,
and a runner the service stops hearing from never finalises, while a job that was cancelled
keeps its log. What outlives the log is the check run's annotation, which the service
writes:
  gh api `repos/<owner>/<repo>/check-runs/<job id>/annotations`
On 2026-11-10 that answered, for this job: "The hosted runner lost communication with the
server. Anything in your workflow that terminates the runner process, starves it for
CPU/Memory, or blocks its network access can cause this error."
Read the job record beside it: a lost runner leaves one step `in_progress` and every step
after it `pending`, and the job ends before its own `timeout-minutes` would have fired.
Three wrong causes were offered for that one job before anyone ran that command
(dispatch://INFRA-2605). `docs/testing/a-ci-job-that-failed-with-no-log-at-all.md` says the same for any job of this repository.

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
needs the same treatment or none at all (dispatch://INFRA-2605).

## Why the tool-fallback job needs no packages scope

contents: read is the two checkouts'; actions: read and checks: write are the
ci-ok-report step's. Every read of the package here is the anonymous one an install makes,
so this job needs no packages scope at all.

## The arm64 half of the tool fallback proof

The same two halves of the Bun install, proved again on an arm64 runner.
.github/actions/setup-bun's third step selects a row from `uname -m` — `bun-linux-aarch64`
here — and reads .github/ci-tools.yaml through .github/scripts/ci-tools.sh, which needs
python3 with PyYAML. Every job of this file that runs on ubuntu-24.04-arm and installs Bun
makes that same read, so a runner image without PyYAML fails all of them; what this job adds is
the second half, the install from npm when the release asset serves nothing, which no other
arm64 job drives and which the arm64 leg of .github/workflows/release-envoy-listener.yaml would
otherwise meet first, on a push to main and so only after a merge.
It proves both halves: the healthy path, where the release asset serves Bun and the action's
fourth step holds it to the aarch64 row, and the npm path, under the fault the tool-fallback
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

Rule 5 of `.github/scripts/check-workflow-files.sh` limits each workflow to 46 unique reusable workflows, including indirect calls, below GitHub's limit of 50.
`large-pr-lanes.yaml` calls `ci.yaml` and counts one more workflow than it does, so `ci.yaml` can call at most 45.
`ci.yaml` already calls 45, so a new job must use a workflow `ci.yaml` already calls or put its steps in `ci.yaml`.
test and tooling-checks call ci-job-test.yaml,
pi-legion and pi-legion-build call ci-job-pi-legion.yaml, envoy-infra-go and envoy-infra-build
call ci-job-envoy-infra-go.yaml,
envoy-e2e-local and envoy-refill, which build the same listener and natsd, call
ci-job-envoy-e2e-local.yaml, plugin-pack and step-models-chain call ci-job-plugin-pack.yaml, and
model-fixture, model-airlock, model-plan-workflow and formal-models-deep call ci-job-models.yaml,
which holds the checks of the formal models.
Such a file holds one job per caller and takes a `job` input. Each of its jobs carries exactly
`if: inputs.job == '<its id>'`, and each caller passes `job: <its own id>`. Each caller keeps
`needs: changes` and the whole `if:` that decides whether its job runs, so the `if:` each job of
the file carries only picks the jobs that run for that caller. Each job ends with the
ci-ok-report step under its own id, unless ci-ok's accounting leaves it out, as it leaves out
formal-models-deep (#the-jobs-outside-ci-oks-accounting). A call runs the one job named for its
caller, and the others read `skipped` under it. model-plan-workflow's checks take more than one job's five
minutes, so four more jobs of ci-job-models.yaml run for that caller
(#what-model-plan-workflow-runs): each has an id of its own, carries
`if: inputs.job == 'model-plan-workflow'` and ends with the ci-ok-report step under the caller's id.

ci-job-models.yaml declares its `workflow_call` inputs and secret with no descriptions, so that the file stays within its 64,000 bytes; they are these.
`job` is the id of ci.yaml's job that calls the file, `model-fixture`, `model-airlock`, `model-plan-workflow` or `formal-models-deep`: the file's jobs for that caller run, and the others are skipped.
`ci-ok-changes` is `.github/workflows/ci.yaml#toJSON(needs.changes)`, with which a fast job ends with ci-ok's report (.github/actions/ci-ok-report), as every job of ci.yaml ends; formal-models-deep passes none.
`models`, for formal-models-deep, holds the space-separated IDs of the models whose deep parts run, or names every model when empty.
`deep-scope`, for formal-models-deep, is `daily`, `weekly`, `dispatch` or `all` (#what-formal-models-deep-runs).
`ref-is-main`, for formal-models-deep, is `.github/workflows/ci.yaml#ref_is_main`, 'true' on a run of exactly refs/heads/main, the one run whose fuzz part saves its corpus.
The secret `dispatch_results` is ci.yaml's DISPATCH_RESULTS, the config of .github/actions/dispatch-results (its README.md), which reports each job's results of its spec checks to Dispatch.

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

## Why GOPROXY falls through to direct

The workflow-level env of .github/workflows/ci-job-models.yaml sets GOPROXY, which every job of that file reads, to `https://proxy.golang.org|direct`.
A `|` between proxy entries makes a go command fall through to the next source after ANY error, where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
A download from proxy.golang.org can fail mid-stream for a module whose hash go.sum already holds; with `|direct` the command then fetches the same bytes straight from the source and checks them against go.sum, so this is a second path, not a weaker check.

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
Postgres, the tools and the cache they need. It left the test job in dispatch://INFRA-1413,
where one filter had to cover both: a change to a shell script, to packages/claude-envoy or
to bun.lock ran 1,083 s (median) of Go tests that could not see it. Fail-open with typecheck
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
(.github/scripts/check-private-names-port.test.sh). It left the test job in
dispatch://INFRA-1413: the harness builds ./cmd/legion, so that job's filter had to name the
whole closure of that build, and a change to any package of the daemon ran thirty-odd shell
harnesses and the Bun suites of scripts/ that could not see it. Fail-open with typecheck,
test, daemon-go and plugin-pack, for the reason #the-fail-open-jobs-and-what-they-buy-while-changes-is-broken gives, and as this step
ran while it was one of the test job's.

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
refuses without one. It was a step of the test job until dispatch://INFRA-1413: the one step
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
engines (dispatch://INFRA-1443), and the two-process job installs Chromium whatever the lane.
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

Budget. The shard job's 56 minutes hold both lanes: the full lane's browser step carries 34, and
the pull-request lane's carries 14 in its own step, since the lane's own rows took 155 s at most
over the 18 legs named above, with 3 more for the reference rows' step, the 92 s step's hang guard
(.github/ci-notes/dispatch-browser.md#bazel-budgets has the sum).
`merge-references` carries `timeout-minutes: 5`.

Permissions. dispatch-browser-pr's own block holds them: `contents: read` is every job's checkout,
`actions: read` the merge jobs' read of this run's jobs, and `checks: write` the lane's ci-ok report,
which `merge-references` does not post.

## envoy-go-build: envoy's Go build, vet, format, generated-code and migration checks

envoy's Go build, vet, format, generated-code and migration checks: the Go format check, the
generated-code checks, the pmdoc fixture check and differential, the vet of the module as darwin
compiles it, the check that no migration a database may have run is edited, and the build and pack
of the envoy commands. It also runs the tests of internal/dispatch/architecture/notes,
internal/runnerlog, internal/dispatch/specgraph, cmd/architecture-check, cmd/spec-check and
cmd/ci-report, whose one run this is (envoy-go's unit step leaves them out), the architecture-note
check over this repository's own .dispatch/architecture through the composite action
.github/actions/architecture-check, and the spec-file check over its .dispatch/spec through the
composite action .github/actions/spec-check,
both of which other repositories can call. These come back on every push; the slow half, the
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

Two of the job's Bazel targets hold pmdoc's generator:
`//packages/envoy/internal/dispatch/pmdoc/gen:check` runs gen.ts --check over the fixtures it
writes, `testdata/engine-answers.json` among them, and
`//packages/envoy/internal/dispatch/pmdoc/gen:typecheck` typechecks every script under
`packages/envoy/internal/dispatch/pmdoc/gen` against the proof editor's committed upstream
declarations.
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
is a target of the model-fixture unit, not of envoy-go's, and runs in model-fixture
(#what-model-fixture-runs), which installs its own tools.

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
  slowest reading (forty-five tests in twelve packages, read over paired runs);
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
The reader, `.github/scripts/go_cpu_record.py roundtrips`, matches each CPU row to an invocation: a Bazel unit's events file (`.github/actions/bazel-test` writes one per target) holds the CPU rows its window was taken from, and any other events file holds a row of its package whose start is in its time window.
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

Each Go job of `.github/workflows/ci-job-envoy-go.yaml` records, for each test binary its go tests
run, the package, the wall seconds and the user and system CPU seconds, so that a job's time can be
split by package and compared across the runners of one label, whose CPUs differ.

Under Bazel each job's tests run under `bazel test`, not `go test`, so `GOFLAGS=-exec=...` reaches
no test binary of theirs.
Each `.github/actions/bazel-test` step of the five jobs names `.github/scripts/go-cpu-exec.py` in
its `go-cpu-exec` input, and Bazel runs every test of that step under it
(`--run_under=<wrapper> --bazel`).
In that form the wrapper writes a row for each `rules_go` test executable alone, naming the
package of the target Bazel runs as its cwd and `go test`'s name for that package's binary, so the
readers below read a Bazel run's rows as they read `go test`'s; a harness or a Bun test runs with
no row.
The rows go to `$RUNNER_TEMP/go-test-events/cpu/` through `GO_CPU_DIR`, which a
sandboxed test may write (`--sandbox_writable_path`), and "Upload the go test events" carries
them.
The same action reads each Go test target's `test.log`, written under `-test.v=test2json`, with `go tool test2json`.
It writes one `*.jsonl` per target under `$RUNNER_TEMP/go-test-events/`, whether or not `go-cpu-exec` is set.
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
from failing the job or its tests, since no test result may depend on the record. Each job's
`timeout-minutes` and `JOB_TIMEOUT_MINUTES` include those 3. envoy-go-checks, which runs no go
test, runs the same two steps, its report printing the usage line alone (`rows: "false"`, with no
Postgres and no upload).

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
envoy-infra-build checks the module's format, vets it, the files behind the live-test tags
(pulumilive, natslive) included, as linux and as darwin compile them, and runs its unit tests
under the race detector: builds, vets and fast tests, which a pull request runs (3.0 minutes).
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
envoy-go because -race runs these packages several times slower, and each job carries a
package deadline of its own, since go test's ten-minute default is a whole package's.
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

Of this lane's jobs, envoy-go-race-api installs Bun before its tests: the API's TestAReadingIsAChildNodeOfTheDecisionItReads and TestTheResultsActionWritesTheChecksOfItsCheckRunsJob both run this tree's dispatch command under it.
The other jobs install it only if their results step has checks to report.
The pmdoc Go tests read committed fixtures without Bun; the fixture check and the differential that uses the
browser editor run in envoy-go-build. The delivery, bus, natscred and auth service tests run NATS
in the test process (internal/testnats), so no job here needs a container runtime of its own.

Delivery, the Dispatch store, the bus, the listener, the registry store, the session cache,
kvwatch, natscred, the NATS auth service, the sign-in code flow and the test NATS servers share
this runner. The
Dispatch store's tests take their databases from
`packages/envoy/internal/dispatch/store/store_test.go#testDatabaseURL` and delivery's from storetest.Open
(`packages/envoy/internal/dispatch/store/storetest/storetest.go#Open`), each of which reads
DISPATCH_TEST_DATABASE_URL and skips without it, and
`packages/envoy/cmd/listener/dispatch_resolution_test.go#migratedDispatchDatabase` gets its database through internal/testpg, so the
job carries the lane's Postgres service; the registry store itself is the NATS KV view, and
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
Its own filter is the closure of this one package, not packages/envoy/**, so a change
elsewhere in the module does not start this job. No Bun: no test file here runs it. It runs
under -race because a read that walks a live document without its lock races the room's
peers, which no ordinary run shows
(`packages/envoy/internal/dispatch/docs/live_read_race_test.go#TestReadsOfALiveDocumentRunBesideItsPeers`,
LEGION-499).

The same run is the package's run under Go's cleanup detector: GODEBUG=checkfinalizers=1 makes
the runtime report a cleanup or a finalizer whose closure or argument reaches the object it is
attached to, a cycle that keeps that object alive for the life of the process, and that is the
defect that held this package's memory (dispatch://INFRA-1085). This is the only package of the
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
judges, in envoy-go-alone's step "Test the xid window rows, the API's issue-list
bound and the auth service's storm, alone", on a runner nothing else loads.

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
that (dispatch://INFRA-7847). The two are two units rather than two legs of one unit: a unit's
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
entries of each build and every entry of it on any other ref. The job saved them itself before,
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
build's server. The two runs are two targets the browser unit runs at once, so each writes under
a directory of its own beneath e2e/test-results, which a run empties when it starts
(packages/dispatch/BUILD.bazel). Playwright installs as it does for dispatch-browser-multiprocess,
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
go commands of the job, and they download and compile the set from nothing. In the 10 green
merge groups after 2026-11-24T08:40Z, the ceiling step (then called the sizing step, which
also restarted the service) took 27 s, against 2 s before, when
the previous build's compile had filled the caches first. In the dispatch-two-builds job of run
45360231949, the two steps printed 16 and 67 `go: downloading` lines. Each push to main fills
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
(their own tests are Bazel runs, whose test binaries Bazel's caches hold). The restore costs the
entry's download: 17 to 21 s in envoy-go on an arm64 runner for 676 MiB, the module zips
included, which the fill deletes.
ci-job-dispatch-memory.yaml's second job, dispatch-memory-cistore, which has no database, restores
none: it runs no ceiling step.
Bazel's caches hold the CI store's memory-test binary, built under `--config=memory`.
The job installs host Go for `go tool test2json`, not for its test build.
The results step also uses host Go to build spec-check and ci-report.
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

## What model-fixture runs

model-fixture runs the fast check of the fixture Quint model, tests/models/fixture, as the job of
the same id in .github/workflows/ci-job-models.yaml (#two-jobs-that-call-one-file), which carries
no `name:`, so its check run is `model-fixture / model-fixture`. Each step is one check, with an
id of its own, and the same line tests/models/fixture/README.md gives: the typecheck, the model's
tests, the hold property mutex in the simulator, the witness bothEntered as the run of its
negation, the planted fault acquire-without-guard applied alone and reverted, mutex in TLC, and
the replay test of packages/envoy/modelreplay/fixturelock. Each Quint step is one call of
.github/scripts/quint-check.sh from the model's directory, the script every Quint model's steps
call, whose header says what each kind runs and passes on. Quint exits 1 for a violation and for an error
alike, so the script reads the `status` of Quint's `--out` JSON with jq: a hold step passes only
on `ok`, and a step that needs a trace only on `violation` with a trace in `--out-itf` of at least
one state whose status is `violation`. Quint also reports `violation` with no trace where the
module's init admits no state, which fails either step with no TLC run, and with a trace of the
status `ok` where a later sample's init gives no state, which a step that needs a trace takes as
`ok` and a hold step as a failure. Where the simulator gives `ok` to a step that needs a trace,
the script says the simulator gave no verdict and, with
`--tlc-fallback`, runs TLC itself, as its `tlc` kind does, on the module transpiled with the same
invariant, which Quint writes as `q_inv`: only TLC's exit 12, an invariant broken, passes it, and
the script keeps TLC's trace of it. It does not go through `quint verify --backend=tlc`, whose
`--out` reads `violation` for each of TLC's exits 10 to 14, so an assumption or an assertion that
breaks would pass a step that must find a violation of the invariant. The simulator runs take the
seed 0x51a7, 10000 samples, 12 steps and one thread, so two runs at one commit give the same
verdicts.
model-fixture's step check-fixture-go-lock-agrees-with-the-model replays the traces the pinned Quint writes against packages/envoy/modelreplay/fixturelock, and go test's `-v` prints the PASS row and each trace the test read.
Each check step's id is `check-<check id>`, the id of a check of .dispatch/spec/models.yaml whose
test.job names this job's check run, and the job ends with the outcomes step, which writes one line
for each, and the results step, before its ci-ok report
(#why-each-go-test-job-ends-by-reporting-the-results-of-its-spec-checks).

check-fixture-mutex-holds-in-tlc is the script's `tlc` kind, TLC's own command on the module Quint
transpiles, which formal-models-deep's fixture-tlc part runs too, and not
`quint verify --backend=tlc --invariants`. Both pass only where TLC exits 0, and the `tlc` kind
only where TLC counts at least one distinct state too; it also prints TLC's output and keeps TLC's
trace of a violation, where Quint's TLC path prints nothing
under `--out` and deletes its output. And a change to the script selects this job, which a merge
waits for, so a change that breaks the `tlc` kind fails its own pull request rather than the next
deep run.

Each of the script's TLC runs passes on one exit status of TLC, the one for the kind of property
it checks: 0 for a run that must hold, and then only where TLC's output counts at least one
distinct state, since TLC exits 0 too where the module's init admits no state, and a hold over no
state checks nothing; 12, VIOLATION_SAFETY, for one that must break an
invariant, the `tlc` kind's `violation` and violate's fallback; and 13, VIOLATION_LIVENESS, for one
that must break a temporal property, `tlc violation --temporal`. Any other status fails the step,
13 for an invariant's run and 12 for a temporal property's among them, and the script names it.
With `--temporal` the config holds one `PROPERTY` line for each property and no `INVARIANT` line, so
a broken invariant cannot stand for the temporal property, which tests/models/README.md says a
model with one checks in a step of its own. The fixture has no temporal property, so no step of
this job passes `--temporal`.

.github/actions/install-model-tools installs Quint, its evaluator, the JRE and Apalache from their
pinned rows, and puts Quint and the JRE's bin directory on PATH, since Apalache's server runs as the
`java` PATH finds. model-fixture's step before the checks, "Start the pinned Apalache server", runs .github/scripts/start-apalache-server.sh, which starts the
pinned `apalache-mc server` on localhost:8822, where Quint looks for one before it starts its own,
so every transpile of the job shares it; each job and part that runs TLC starts it the same way.
Each TLC run takes one worker and a 2 GB heap, `--heap 2G --workers 1`, which the script
hands to TLC.

The job runs in no legs. Its checks other than TLC took 7.3 s in a pod, where TLC does not run,
since no pod holds a JDK, so they end in under a minute there.
model-fixture's timeout-minutes is 10, room for the install of the pinned tools, the Apalache server's start, the TLC runs and the Go test's build.

A new model adds its job to ci-job-models.yaml under a ci.yaml job of its own, with Bazel units and
its own steps target, in the same form, and its deep parts as legs of formal-models-deep
(#what-formal-models-deep-runs); tests/models/README.md says what the job and the model's README
hold.

## What model-airlock runs

model-airlock runs the fast check of the Lean model of the airlock,
packages/envoy/internal/cipher/proxyrules/lean, as the job of the same id in ci-job-models.yaml,
which carries no `name:`, so its check run is `model-airlock / model-airlock`.
Each step is one check, with an id of its own, and the same command line the model's README gives:
lake build; packages/envoy/scripts/airlock-lean-axioms.sh; the comparison of the Go airlock with
the model's program; the fuzz run of FuzzAirlock
(#the-lean-model-of-the-airlock-and-why-its-fuzz-run-is-two-minutes); and the 30 mutants of
packages/envoy/internal/cipher/proxyrules/testdata/mutants, each applied alone with git apply and
reverted, in two steps, the Go mutants' and the Lean mutants'. Each patch's `# caught-by:` line
names what must catch it. `lake build Airlock.<theorem>`: the build must fail, and each error it
names must be inside a theorem of Airlock/Proofs.lean, the named one among them, so a mutant that
does not build, or breaks the build elsewhere, catches nothing. `comparison`: a test of the
comparison must fail, not the build. Each mutant prints its name, what caught it and its time.
The Go mutants' step, check-airlock-comparison-catches-each-go-mutant, applies each mutant whose line names the comparison, which must then fail on a test of its own, not on a build that failed.
The Lean mutants' step, check-airlock-proofs-catch-each-lean-mutant, applies each mutant whose line names a theorem, and is model-airlock's last check step, since the model it leaves built is the last mutant's.
AIRLOCK_MODEL names the program lake build writes, and each step that runs the comparison refuses
an AIRLOCK_MODEL that names none, since a test that finds no model skips. model-airlock's two cache restore steps restore the
elan home (ci-caches.md#the-elan-home) and the fuzz corpus formal-models-deep's fuzz part keeps
(ci-caches.md#the-fuzz-corpus-family), and the job saves nothing; its fuzz step starts from the committed
seeds and that corpus.
Each check step's id is `check-<check id>`, the id of a check of .dispatch/spec/models.yaml whose
test.job names this job's check run, and the job ends with the outcomes step, which writes one line
for each, and the results step, before its ci-ok report
(#why-each-go-test-job-ends-by-reporting-the-results-of-its-spec-checks).

The job runs in no legs: its checks took 3 min 37 s in a pod, 2 min 20 s of it the fuzz step, within
the five minutes a model's fast check has on the CI runner. model-airlock's timeout-minutes is 10, room for the
checkout, the restores of the fuzz corpus and the elan home, and the Go builds.

## What model-plan-workflow runs

model-plan-workflow runs the fast check of the plan-workflow Quint model, tests/models/plan-workflow, on the approved plan-workflow text, which states root spec version 50.
Five jobs of .github/workflows/ci-job-models.yaml run for it in parallel, each carrying `if: inputs.job == 'model-plan-workflow'`, and each runs in legs.
The job of the caller's own id has five legs, `checks-typecheck`, `checks-typecheck-facades`, `checks-test`, `approved` and `gen`.
`model-plan-workflow-tests` has four legs, `workflow`, `rules`, `faults` and `setup-groups`, and `model-plan-workflow-composition-tests` three, `workflow`, `continuation` and `faults`, one for each test module, since R4 runs each test module in one `quint test` call.
`model-plan-workflow-witnesses` has one leg for each of eleven groups of witnesses, `1` to `11`, and `model-plan-workflow-fixtures` one leg for each of eleven fixtures, two for composition-interruption-scope, one at each seed, two for each of composition-needs and composition-cycle, one for each part, `typecheck` and `hold`, and three for composition-missing, one for its part `typecheck` and two for its part `hold`, one at each seed.
None of the five carries a `name:`, so GitHub names their check runs `model-plan-workflow / <job id> (<leg>)`.
Each check step is one check, with the command line tests/models/plan-workflow/README.md gives.
A check step runs after a failed check too, and only once its job's tools are installed: one that could not run reads skipped.
The checks-typecheck leg typechecks plan_workflow.qnt, deep.qnt, sim_deep.qnt and family_data.qnt, and the checks-typecheck-facades leg the family module and the three corpus modules of the deep run, family_1232_approved.qnt, corpus_INFRA_4681_normal_approved.qnt, corpus_INFRA_3193_normal_approved.qnt and corpus_INFRA_3585_normal_approved.qnt: the two legs typecheck every main module but the fixtures' own.
The checks-test leg tests faults_deep_test.qnt and corpus/INFRA-1232-normal.qnt.
model-plan-workflow-tests tests workflow_test.qnt in its workflow leg, workflow_rules_test.qnt in its rules leg, faults_test.qnt in its faults leg and setup_groups_test.qnt in its setup-groups leg, each at seed 0x6542 and one sample.
setup_groups_test.qnt holds the groups of the deep run's setups legs (#what-formal-models-deep-runs) to the population that deep.qnt admits, with a control for a missing, repeated, refused or empty group.
workflow_test.qnt and workflow_rules_test.qnt were one module, workflow_test.qnt, whose one `quint test` call took 261 s in run 48364514902: 59 s before its first test and 201 s for its 114 tests.
workflow_test.qnt keeps the first 65 of the module's tests, in their order, 52 of them `run` tests: the plan form, the witnesses, the findings of version 37 and the approved text's rules by the acts of those findings.
workflow_rules_test.qnt holds the other 48, in their order, 45 of them `run` tests, and the shape test of INFRA-57 normal that its corpus import brings, 49 in all: the rules of version 40 where the model's variant4 departed from it, the owner's acts after a CI notice, the controls of dropped rules and the later versions of a plan.
Each imports the instances its own tests use, and both hold the unreduced instance `w` and the acts report, passedGroup and independentLast, which tests of both use.
Each module pays its own typecheck and load, so neither took half of 261 s: run 48396934736 measured them at 133 s and 90 s.
model-plan-workflow-composition-tests tests v44_test.qnt in its workflow leg, v44_continuation_test.qnt in its continuation leg and faults_v44_test.qnt in its faults leg, the fixed-action tests and the planted faults of the rules of root spec version 44, each at seed 0x6542 and one sample.
The catalog has 135 rules, seven refusal faults and four action faults, 146 planted faults in all.
Of these, 130 name a breaking property and 16 explain why none breaks; three of the latter have fixed-action behavior tests in faults_v44_test.qnt for pending-check notices, post-close retro recipients and refusal completeness, with approved controls in v44_continuation_test.qnt.
v44_test.qnt and v44_continuation_test.qnt were one module, v44_test.qnt, whose one `quint test` call took 192 s in run 48364514902 and 264 s in run 48396934736: there 68 s before its first test and 197 s for its 144 tests.
v44_test.qnt keeps the first 76 of the module's tests, in their order, 72 of them `run` tests: the dispositions and compositions, the handovers and claims, the lost sessions, the CI fixes and the production looks.
v44_continuation_test.qnt holds the other 68, in their order, all `run` tests: the requests for new work, the defects and retros, the reparents and legacy replacements, the continuations of an issue, the closes of roots and children, the run-bound references, the external interruptions and the owner's repairs.
The boundary is where the production looks' tests end, four tests past half.
Each module keeps the instances used only by its own tests.
Both modules import plan_form, examples and `named`, and both hold the same instance `session` of session-loss because tests of both use it.
A count-based estimate adds the unsplit module's 68 s of load to a proportional share of its 197 s of tests, giving about 172 s and 161 s.
Neither module has a hosted time yet.
The approved leg holds all 34 properties, lastStepPass, noLostWork, externalInterruption and defectNotice among them, in one simulator run of plan_workflow.qnt at seed 0x6542, 2,000 samples and 30 steps.
No fast step expects an R2 property of the approved text to break.
The leg reports the grouped property-list result, names every property checked and keeps counterexample traces.
A successful conjunction shows only that none of the call's seeded runs breaks a listed property: it is a sample, not an exhaustive check, and a change that reorders the model's nondeterministic choices draws other runs at the same seed.
A failed group does not certify the other properties.
The approved leg uploads its traces as `trace-plan-workflow-approved-<attempt>`, the trace of a hold run that broke a property.
The eleven legs of the witness job keep all 43 witness checks, three or four to a leg, grouped so that the slowest measured times of each group's checker steps sum to at most 240 s (the table below).
Every witness check runs 2,000 samples of 30 steps at seed 0x6542, except didOwnDefectRecovery's 50 steps, its step's `WITNESS_STEPS`, since a run that reaches that witness takes more than 30 steps.
The existing didMerge call also witnesses lastStepPass: workflow_test.qnt's independentMerged path reaches Done after a successful declared final-step report, as didMergeTest checks.
No additional witness call or job is needed.
Each witness check first runs in the simulator, then uses TLC fallback on the same invariant if the simulator gives `ok`.
The fallback uses a 2G heap and one worker.
Simulator `violation` with a trace of at least one state whose status is `violation`, or TLC exit 12, passes that check; a simulator `violation` with no trace, which Quint gives where the module's init admits no state, fails it with no TLC run, and so do simulator errors and every other TLC exit; a simulator `violation` with a trace of the status `ok`, which Quint gives where a later sample's init gives no state, is no verdict, as `ok` is, so TLC decides.
Only the witness legs install pinned Java and Apalache and start the shared server.
model-plan-workflow's setup-go step, the anchor `fast-go`, installs the Go that packages/envoy/go.mod names, since the outcomes and results steps at a job's end build their commands with it; the other four jobs alias it.
The gen leg runs the generator tests under .github/scripts/bun_test_run.py, keeps their reports, and typechecks tests/models/plan-workflow/tsconfig.json.
For each measured leg, sizing sums each checker step's slowest time across run 48364514902 at `792064e1` and run 48396934736 at `ee3d927f`.
That sum must be at most 240 s: 20% under the 5 minutes within which R4 has a fast leg's checker steps end, which leaves room for a slower runner.
Each leg's timeout-minutes is the larger of its earlier limit and twice its checker steps' slowest measured seconds plus its largest measured setup, rounded up to a minute, as the table below gives it; a new leg whose checker steps have no measured time keeps the limit of the leg it came from.
The fixture legs' earlier limit is 6.
model-plan-workflow's timeout-minutes gives each of its five legs its limit by that rule, and no leg of that job installs Java; model-plan-workflow-tests's timeout-minutes gives each of its four legs its own by the same rule, and the setup-groups leg, which has no measured time yet, the 10 minutes of the job's other test-module legs.
model-plan-workflow-fixtures's timeout-minutes gives each leg its fixture's limit by the rule of the other legs, but 6 to a leg that only typechecks and 7 to composition-interruption-scope's leg at 0x6543.

Each leg of model-plan-workflow-fixtures samples one disposition or composition fixture of examples.qnt alone: disposition-cancel, disposition-invalid, disposition-check, composition-needs, composition-cycle, composition-missing, composition-handover, composition-subset, composition-views, composition-default-child, composition-readiness, composition-legacy, composition-interruption, composition-interruption-scope or composition-labelled-handover.
plan_workflow.qnt's init draws one setup of all of them, so the approved leg's run is no sample of each such fixture.
gen/texts.ts writes each fixture's main module, `fixture_<fixture>_approved.qnt` with each `-` of the name an `_`, by its `write` command, and gen/texts.test.ts fails where a committed module differs from its output.
Each module binds the one workflow to that one setup of FIXTURES, with its own bounds, proposals and reduction flag, REDUCE_ALL, the witness flags, no plan and no fault: REDUCE_ALL reduces the setup where it reduces, and every move interleaves where it does not.
Its init starts from `onlyElement(wf::setups)`, so a run ends with Quint's status error, never a pass, where Legion admits no setup of that name or more than one; a name that FIXTURES lacks and a setup that Legion refuses both leave none.
A leg typechecks its module, then holds all 34 properties there at seed 0x6542, 2,000 samples and 30 steps, and uploads the trace of a hold run that broke a property as `trace-plan-workflow-fixtures-<fixture>-<attempt>`.
composition-needs, composition-cycle and composition-missing instead typecheck in one leg, the part `typecheck`, and hold in another, the part `hold`, which uploads the trace: in one leg their two steps took 250 s, 261 s and 290 s in run 48364514902, and each hold alone took at most 238 s.
The three are only in the matrix's `include`, since GitHub merges an entry of `include` that keeps a listed fixture into that fixture's leg rather than adding a leg.
Each of their legs names its part, so each step's `if:` and the outcomes step's `--leg` read it; a leg that kept the typecheck with no part would have the hold step's `if:` name the three fixtures.
composition-interruption-scope instead holds in two legs, the two entries of the matrix's `include` that name it, at seed 0x6542 and at seed 0x6543, 1,000 samples and 30 steps each, uploads each leg's traces as `trace-plan-workflow-fixtures-composition-interruption-scope-<seed>-<attempt>`, and runs no typecheck in its leg at 0x6543; each leg's hold is a check of its own, plan-workflow-fixtures-hold-composition-interruption-scope and plan-workflow-fixtures-hold-composition-interruption-scope-seed-0x6543, so the fixture holds only where both legs pass and both ran.
composition-missing's part `hold` is two legs in the same way, at seed 0x6542 and at seed 0x6543, 1,000 samples and 30 steps each, since its one hold at seed 0x6542 and 2,000 samples took 238 s, 232 s and 244 s in runs 48364514902, 48396934736 and 48420153892, the last over 240 s; neither of the two legs has a time yet.
Each of the two legs uploads its traces as `trace-plan-workflow-fixtures-composition-missing-<seed>-<attempt>`, and each one's hold is a check of its own, plan-workflow-fixtures-hold-composition-missing and plan-workflow-fixtures-hold-composition-missing-seed-0x6543, so the fixture holds only where both legs pass and both ran; neither leg typechecks, as the leg of the part `typecheck` does that.
Dispatch keeps each result of a check of the spec files as a row of its own and lists a commit's rows newest first (`packages/envoy/internal/dispatch/specresults/specresults.go#Results`), combining none into one verdict, so one check written by both legs would let the later leg's result stand above the earlier one's.
Its two checker steps have the fixed ids `check-plan-workflow-fixtures-typecheck` and `check-plan-workflow-fixtures-hold`, and its outcomes step passes `--leg plan-workflow-fixtures --suffix -<fixture>`, `-<fixture>-seed-0x6543` for a leg at 0x6543, as a deep part passes its suffix, so each leg reports its own of the job's 32 declarations and none of another leg's.
A leg of one part passes `--leg plan-workflow-fixtures-<part>` with its fixture's suffix, so it takes its part's check of the fixture alone: the leg that typechecks writes no result of a hold, which a leg of the part `hold` writes, and composition-missing's leg at 0x6543 takes plan-workflow-fixtures-hold-composition-missing-seed-0x6543 alone.
`--leg` and `--suffix` together take one check of the pair, so .github/scripts/model-outcomes.sh needed no new option for these legs.
After the merge, the setups holds of formal-models-deep check each of these fixtures exhaustively in deep.qnt at its own bounds, each in its group's leg, and no check before the merge waits for that result.
The family, its shards and the corpus modules have no composition input and no later version, so no composition or disposition result rests on them.

A leg's outcomes step takes the checks of its job whose ids begin with the leg's prefix (#why-each-go-test-job-ends-by-reporting-the-results-of-its-spec-checks), so two legs of one job whose ids share a prefix would each take both legs' checks, and each would write the other's skipped steps as could_not_run over the results of the leg that ran them.
So each leg takes its checks in one of three ways: by a prefix that no other leg of its job has, `--leg`, as the checks-test, approved and gen legs of the caller's job and the legs of model-plan-workflow-tests and of model-plan-workflow-composition-tests do; by a suffix that sets its declarations apart, `--suffix`, as each fixture leg does, beside `--leg plan-workflow-fixtures` or, in a leg of one part, `--leg plan-workflow-fixtures-<part>`; or by the list of its check ids, `--checks`, as each witness leg and each typecheck leg of the caller's job does, since the 43 witness ids share the one prefix `plan-workflow-witnesses-` and the eight typecheck ids the one prefix `plan-workflow-checks-typecheck-`.
With `--checks`, .github/scripts/model-outcomes.sh takes the listed steps and declarations alone and passes over each other check step of the job that the leg skipped, so that no leg writes another leg's result; it fails the job, after it writes the listed lines, where a check step outside the list ran, and it refuses a listed id that no step or no declaration of the job has.
Each witness step of model-plan-workflow-witnesses names its group in its `if:`, and that job's outcomes step's CHECKS lists the ids of that group's steps, which `--checks` takes alone, so a step that its group's list omits runs and fails its leg rather than losing its result.
The two are not one list because each step's `if:` would then spell its own id, which takes .github/workflows/ci-job-models.yaml past its 64,000-byte limit.
Each typecheck step names its leg in its `if:`, as a witness step names its group, and the outcomes step of model-plan-workflow, the caller's job, lists in its CHECKS the ids of each typecheck leg's steps, since the two legs' ids share one prefix; that step passes `--checks` in those two legs and `--leg plan-workflow-<leg>` in the other three.
faults_test.qnt is a leg of model-plan-workflow-tests and not of the caller's job because its check id, plan-workflow-checks-test-faults, is a prefix of plan-workflow-checks-test-faults-deep, so no `--leg` of one job sets the two apart.
Each declaration's test.job is its job's check-run name with no leg, as `packages/envoy/internal/dispatch/checkrunjob/checkrunjob.go#JobOf` maps the check run of a leg, so each job lists its own checks and its legs share them out.

The legs follow each checker step's slowest time over two runs on ubuntu-24.04-arm, run 48364514902 at `792064e1` and run 48396934736 at `ee3d927f`, since neither run is the slower on every step: didNoticeFailed, didMergeRefused, didSubstitute and didSessionReplacement took 33 s to 34 s in the first and 55 s to 58 s in the second, and v44_test.qnt 192 s and 264 s, while group 6's four witnesses took 233 s in the first and 153 s in the second.
In run 48364514902 seven legs' checker steps took more than 240 s: checks-typecheck 342 s, the fixture legs composition-missing 290 s, composition-cycle 261 s and composition-needs 250 s, witness group 11 264 s and group 9 245 s, and model-plan-workflow-tests's workflow leg 261 s.
checks-typecheck ran all seven typechecks there: plan_workflow.qnt 51 s, deep.qnt 52 s, sim_deep.qnt 66 s, family_1232_approved.qnt 45 s, corpus_INFRA_4681_normal_approved.qnt 41 s, corpus_INFRA_3193_normal_approved.qnt 45 s and corpus_INFRA_3585_normal_approved.qnt 42 s; it is two legs since, of 169 s and 173 s.
After that run each of the three fixtures took a leg for its typecheck and one for its hold, didHandover moved from group 9 to group 4 and didManualClose from group 11 to group 7, and workflow_test.qnt became two modules, each in a leg of its own.
In run 48396934736, of that layout, two legs' checker steps took more than 240 s: witness group 7, whose five witnesses took 283 s, and model-plan-workflow-composition-tests's workflow leg, v44_test.qnt, 264 s.
So didManualClose moved on from group 7 to group 9, didLegacyScoped from group 11 to group 9 and didCompositionRefused from group 9 to group 11, and v44_test.qnt became two modules, each in a leg of its own.
At their slowest the 43 witnesses take 2,528 s in all, more than ten times 240 s, so eleven groups is the fewest that fit.
No five witnesses fit in one group, since the five fastest take 261 s, and didSubsetClaim's 96 s fits beside two others only, so ten groups hold four and its group three.
Three moves are the fewest that fit: group 7 gives up its fifth witness, and group 9, which must take a fourth, has room for none beside didCompositionRefused's 79 s, so that witness goes to didSubsetClaim's group, which gives group 9 one of its own.
disposition-cancel, composition-handover, composition-interruption and composition-labelled-handover took longer in run 48396934736, so by the rule their limits rose from 6, 7, 6 and 8 minutes to 7, 8, 9 and 9.
Each step's time in a run is that of the leg where it ran; a leg that a layout added takes its steps' times and its setup from the leg it came from, and no time of a module before its split counts for the legs of its parts.
Setup is the largest, over the two runs, of each job's measured steps besides its checker steps, and the witness legs take the largest setup of any witness job.
The last column gives the sum of the same checker steps' times in each of the two runs:

| Check run | Checker steps | Slowest seconds | Setup seconds | timeout-minutes | Seconds in 48364514902; in 48396934736 |
| --- | --- | --- | --- | --- | --- |
| `model-plan-workflow (checks-typecheck)` | plan_workflow.qnt, deep.qnt, sim_deep.qnt and family_data.qnt | 51 + 52 + 66 + 45 = 214 | 31 | 8 | 169; 165, without family_data.qnt, which took 45 s in run 48637447414 at `24592322` |
| `model-plan-workflow (checks-typecheck-facades)` | family_1232_approved.qnt and the three corpus modules | 45 + 44 + 45 + 43 = 177 | 30 | 8 | 173, in the leg checks-typecheck; 174 |
| `model-plan-workflow (checks-test)` | faults_deep_test.qnt and corpus/INFRA-1232-normal.qnt | 103 + 3 = 106 | 33 | 6 | 72; 106 |
| `model-plan-workflow (approved)` | the hold run | 161 | 36 | 6 | 161; 155 |
| `model-plan-workflow (gen)` | the generator tests and typecheck | 9 + 2 = 11 | 40 | 5 | 10; 10 |
| `model-plan-workflow-tests (workflow)` | workflow_test.qnt | 133 | 51 | 10 | 261 of the module before its split; 133 |
| `model-plan-workflow-tests (rules)` | workflow_rules_test.qnt | 90 | 23 | 10 | no leg; 90 |
| `model-plan-workflow-tests (faults)` | faults_test.qnt | 191 | 34 | 7 | 191; 188 |
| `model-plan-workflow-tests (setup-groups)` | setup_groups_test.qnt | not measured | not measured | 10 | no leg in either |
| `model-plan-workflow-composition-tests (workflow)` | v44_test.qnt, 81 tests: the first 76 of the module of 144 it was split from, and five added since | 152 | 41 | 10 | 192 and 264 of the module before its split |
| `model-plan-workflow-composition-tests (continuation)` | v44_continuation_test.qnt, 72 tests: the other 68 of that module, and four added since | 148 | 41 | 10 | no leg in either |
| `model-plan-workflow-composition-tests (faults)` | faults_v44_test.qnt | 148 | 33 | 6 | 148; 147 |
| `model-plan-workflow-witnesses (1)` | didMerge, didAddPart, didStopNoReturn, didConfirm | 52 + 60 + 56 + 56 = 224 | 67 | 10 | 223; 220 |
| `model-plan-workflow-witnesses (2)` | didReturnAfterAttestation, didFix, didSubReport, didRetro | 55 + 66 + 54 + 55 = 230 | 67 | 10 | 225; 230 |
| `model-plan-workflow-witnesses (3)` | didFixNoCommit, didClose, didAgentWait, didJoinedReturn | 56 + 54 + 54 + 55 = 219 | 67 | 10 | 219; 138 |
| `model-plan-workflow-witnesses (4)` | didStalePass, didCancellation, didQualifiedNeed, didHandover | 56 + 67 + 58 + 58 = 239 | 67 | 10 | 229; 239 |
| `model-plan-workflow-witnesses (5)` | didStopAndRestart, didRestartedDone, didChildBoundary, didReadyBeforeVerification | 55 + 56 + 55 + 67 = 233 | 67 | 10 | 233; 231 |
| `model-plan-workflow-witnesses (6)` | didVersion, didNextChange, didCanonicalPart, didCanonicalize | 56 + 52 + 51 + 74 = 233 | 67 | 10 | 233; 153 |
| `model-plan-workflow-witnesses (7)` | didNoticeFailed, didMergeRefused, didSubstitute, didSessionReplacement | 55 + 56 + 57 + 58 = 226 | 67 | 10 | 134; 226 |
| `model-plan-workflow-witnesses (8)` | didTakeHead, didEarlyStart, didOwnerOnly, didInterruptionRecovery | 55 + 55 + 69 + 56 = 235 | 67 | 10 | 232; 231 |
| `model-plan-workflow-witnesses (9)` | didDefect, didCanonicalAdmission, didLegacyScoped, didManualClose | 56 + 57 + 59 + 57 = 229 | 67 | 10 | 224; 220 |
| `model-plan-workflow-witnesses (10)` | didLateDefect, didDispositionRefused, didTransfer, didOwnDefectRecovery | 52 + 54 + 61 + 61 = 228 | 67 | 10 | 225; 216 |
| `model-plan-workflow-witnesses (11)` | didSubsetClaim, didCompositionRefused, didDefectNotice | 96 + 79 + 57 = 232 | 67 | 10 | 232; 223 |
| `model-plan-workflow-fixtures (disposition-cancel)` | the typecheck and the hold | 50 + 129 = 179 | 32 | 7 | 109; 179 |
| `model-plan-workflow-fixtures (disposition-invalid)` | the typecheck and the hold | 51 + 131 = 182 | 34 | 7 | 178; 181 |
| `model-plan-workflow-fixtures (disposition-check)` | the typecheck and the hold | 51 + 72 = 123 | 47 | 6 | 77; 123 |
| `model-plan-workflow-fixtures (composition-needs, typecheck)` | the typecheck | 52 | 50 | 6 | 52; 52 |
| `model-plan-workflow-fixtures (composition-needs, hold)` | the hold | 198 | 37 | 8 | 198; 193 |
| `model-plan-workflow-fixtures (composition-cycle, typecheck)` | the typecheck | 50 | 37 | 6 | 49; 50 |
| `model-plan-workflow-fixtures (composition-cycle, hold)` | the hold | 213 | 31 | 8 | 212; 213 |
| `model-plan-workflow-fixtures (composition-missing, typecheck)` | the typecheck | 52 | 30 | 6 | 52; 47 |
| `model-plan-workflow-fixtures (composition-missing, hold, 0x6542)` | the hold at 0x6542, 1,000 samples | 148 | 33 | 9 | 238 and 232 of the hold at 2,000 samples |
| `model-plan-workflow-fixtures (composition-missing, hold, 0x6543)` | the hold at 0x6543, 1,000 samples | 139 | 33 | 9 | no leg in either |
| `model-plan-workflow-fixtures (composition-handover)` | the typecheck and the hold | 53 + 146 = 199 | 64 | 8 | 192; 199 |
| `model-plan-workflow-fixtures (composition-subset)` | the typecheck and the hold | 51 + 132 = 183 | 46 | 7 | 183; 114 |
| `model-plan-workflow-fixtures (composition-views)` | the typecheck and the hold | 31 + 53 = 84 | 44 | 6 | 84; 84 |
| `model-plan-workflow-fixtures (composition-default-child)` | the typecheck and the hold | 49 + 133 = 182 | 46 | 7 | 182; 113 |
| `model-plan-workflow-fixtures (composition-readiness)` | the typecheck and the hold | 50 + 102 = 152 | 34 | 6 | 152; 145 |
| `model-plan-workflow-fixtures (composition-legacy)` | the typecheck and the hold | 53 + 131 = 184 | 36 | 7 | 177; 184 |
| `model-plan-workflow-fixtures (composition-interruption)` | the typecheck and the hold | 53 + 177 = 230 | 32 | 9 | 134; 230 |
| `model-plan-workflow-fixtures (composition-labelled-handover)` | the typecheck and the hold | 51 + 166 = 217 | 47 | 9 | 211; 217 |
| `model-plan-workflow-fixtures (composition-interruption-scope, 0x6542)` | the typecheck and the hold at 0x6542 | 51 + 178 = 229 | 50 | 9 | 229; 219 |
| `model-plan-workflow-fixtures (composition-interruption-scope, 0x6543)` | the hold at 0x6543 | 173 | 43 | 7 | 170; 173 |

The four legs that neither of those runs had took these times after them: the composition test job's workflow and continuation legs 152 s and 145 s in run 48420153892 at `592a603c` and 148 s each in run 48436404052 at `dccc402f`, and composition-missing's two hold legs 148 s at seed 0x6542 and 139 s at seed 0x6543 in run 48436404052, where the fixture's one hold at seed 0x6542 and 2,000 samples had taken 244 s in run 48420153892.
Twice each of those, with the leg's setup, is under the limit the leg kept.

Before run 48364514902, the layout followed run 48338379992 at `379df9f8`, also on ubuntu-24.04-arm, where five check runs of the earlier nine jobs reached their limits.
There the checks leg was cancelled 134 s into faults_test.qnt after its seven typechecks, model-plan-workflow-composition-tests 84 s into faults_v44_test.qnt after v44_test.qnt, the first two witness jobs after ten of their twelve calls each, and the fixture leg composition-interruption-scope during its hold.
The typecheck steps took 27 s to 52 s, the typechecks of the fifteen fixtures' main modules 31 s to 52 s.
Its rows, and those of the typecheck split at `792064e1`, which took that leg's setup of 15 s, gave that layout's limits:

| Check run | Checker steps | Measured seconds | Setup seconds | timeout-minutes |
| --- | --- | --- | --- | --- |
| `model-plan-workflow (checks-typecheck)` at `379df9f8`, before the split | the seven typechecks | 32 + 31 + 39 + 28 + 27 + 27 + 28 = 212 | 15 | 8 |
| `model-plan-workflow (checks-typecheck)` | plan_workflow.qnt, deep.qnt and sim_deep.qnt, at `792064e1` | 51 + 52 + 66 = 169 | 15 | 8 |
| `model-plan-workflow (checks-typecheck-facades)` | family_1232_approved.qnt and the three corpus modules, at `792064e1` | 45 + 41 + 45 + 42 = 173 | 15 | 8 |
| `model-plan-workflow (checks-test)` | faults_deep_test.qnt and corpus/INFRA-1232-normal.qnt | not measured | 15 | 6 |
| `model-plan-workflow (approved)` | the hold run | 160 | 29 | 6 |
| `model-plan-workflow (gen)` | the generator tests and typecheck | 7 + 2 = 9 | 67 | 5 |
| `model-plan-workflow-tests (workflow)` | workflow_test.qnt | 261 | 30 | 10 |
| `model-plan-workflow-tests (faults)` | faults_test.qnt | not measured, cancelled after 134 | 30 | 6 |
| `model-plan-workflow-composition-tests (workflow)` | v44_test.qnt | 272 | 16 | 10 |
| `model-plan-workflow-composition-tests (faults)` | faults_v44_test.qnt | not measured, cancelled after 84 | 16 | 6 |
| `model-plan-workflow-witnesses (1)` | didMerge, didAddPart, didStopNoReturn, didConfirm | 56 + 60 + 55 = 171; didConfirm not measured | 57 | 10 |
| `model-plan-workflow-witnesses (2)` | didReturnAfterAttestation, didFix, didSubReport, didRetro | 52 + 65 + 56 + 54 = 227 | 57 | 10 |
| `model-plan-workflow-witnesses (3)` | didFixNoCommit, didClose, didAgentWait, didJoinedReturn | 57 + 55 + 57 = 169; didClose not measured | 57 | 10 |
| `model-plan-workflow-witnesses (4)` | didStalePass, didCancellation, didQualifiedNeed | 56 + 64 + 55 = 175 | 57 | 10 |
| `model-plan-workflow-witnesses (5)` | didStopAndRestart, didRestartedDone, didChildBoundary, didReadyBeforeVerification | 56 + 52 + 54 + 67 = 229 | 57 | 10 |
| `model-plan-workflow-witnesses (6)` | didVersion, didNextChange, didCanonicalPart, didCanonicalize | 56 + 52 + 54 + 68 = 230 | 57 | 10 |
| `model-plan-workflow-witnesses (7)` | didNoticeFailed, didMergeRefused, didSubstitute, didSessionReplacement | 55 + 57 + 58 = 170; didNoticeFailed not measured | 57 | 10 |
| `model-plan-workflow-witnesses (8)` | didTakeHead, didEarlyStart, didOwnerOnly, didInterruptionRecovery | 51 + 56 + 69 + 54 = 230 | 57 | 10 |
| `model-plan-workflow-witnesses (9)` | didDefect, didCompositionRefused, didHandover, didCanonicalAdmission | 51 + 78 + 56 + 53 = 238 | 57 | 10 |
| `model-plan-workflow-witnesses (10)` | didLateDefect, didDispositionRefused, didTransfer, didOwnDefectRecovery | 55 + 57 + 59 = 171; didLateDefect not measured | 57 | 10 |
| `model-plan-workflow-witnesses (11)` | didSubsetClaim, didLegacyScoped, didManualClose, didDefectNotice | 87 + 51 + 56 + 53 = 247 | 57 | 10 |

In that run four witnesses had no time, so each was in a group of three measured ones.
A leg holds one test module at most, the finest split R4 allows, so a test module whose leg does not fit becomes two modules.
A run at the final head measures each leg, v44_test.qnt's and v44_continuation_test.qnt's among them.

Bazel selects the five jobs as one, through the unit `model-plan-workflow/model-plan-workflow`.
Each of the five writes that unit and its targets the same way in its env, model-plan-workflow's anchor `fast-unit`, which the other four alias, so the selector reads one unit that every leg of the five runs, and it refuses a unit that two sub-jobs write differently.
Its targets are `//tests/models:bun_test_plan_workflow_gen`, `//tests/models:typecheck_plan_workflow_gen` and `//.github/ci/jobs:model-plan-workflow_steps`.
The Bun targets declare the whole model directory, including the README, corpus source and shape table, committed plans and generator fixtures.
The steps target holds that directory, the committed fixture modules among them, the model tools and Bun setup, Bun install inputs, report wrapper and upload action, ci-ok reporting and the shared model result-reporting sources.
The selector reads the called jobs' BAZEL_UNIT and BAZEL_TARGETS; there is no separate model path gate.
A change that reaches a target of the unit runs all five jobs, and no unit selects one of them alone.
The ci-filters job checks workflow structure, not a plan-workflow path filter.

The deep run's schedules, compiles, 596 approved-only parts and reporting are described in #what-formal-models-deep-runs.
Its setups are examples.qnt's FIXTURES, WITNESSES and REFUSED_EXAMPLES at their own bounds, filtered by the model's existing admission rules.
Each setups hold binds an empty fault and a focus of its group's names; the groups together are the population that an empty focus selects, so refused examples add no initial states.
The refusal checks below bind one refused setup and only its approved refusal bypass.
The approved, fixture, setups, family, corpus and simulator holds share one YAML anchor for HOLDS, the 29 hold properties, including lastStepPass, noLostWork, externalInterruption and defectNotice, and add the same five formerly violate properties.
The family, shards and corpus plans have no composition input or later version, so no composition or disposition result rests on them.
The ordinary holds expect no violation.
Each refusal probe checks every property that the family data module declares, with the named-result requirements described in #what-formal-models-deep-runs.
No expected family-plan violation step is configured.
Historical variant results do not establish the current lists or limits.

Version 37 runs only in the fixed-action tests of findings 1 to 7.
The four variants have no production legs, parts or declarations; the model's README preserves their measured results, plans, traces and commits as historical evidence.
Each checker step has one declaration in .dispatch/spec/plan-workflow.yaml, or in plan-workflow-setups.yaml for the setups job, under the check-run name of the job that holds it, with no matrix leg, and each checker step of a fixture leg has one for each fixture.
The model has 95 fast checks and 596 deep checker steps, 691 declarations in total: thirteen checker steps in the legs of the job of the caller's id, one in each leg of model-plan-workflow-tests and of model-plan-workflow-composition-tests, 43 in the legs of model-plan-workflow-witnesses, three or four to a leg, and two in each fixture leg but the leg of composition-interruption-scope at 0x6543 and each leg of one part, which hold one.
The jobs still run the ordinary Bun commands and .github/scripts/quint-check.sh, not a separate model runner.

## The Lean model of the airlock, and why its fuzz run is two minutes

The Lean model of the airlock and the Go code it covers: the model is built, the axioms the
theorems Axioms.lean names rest on are printed and held to the three Lean's own kernel admits, and
FuzzAirlock drives Validate, Decide and Rewrite against the model's program, so a change made
on one side and not on the other fails here rather than in production.

The fast check fuzzes for two minutes because that time counts against the model's five minutes
(#what-model-airlock-runs). The model's deep fuzz time is 1,800 seconds, formal-models-deep's
airlock-fuzz part (#what-formal-models-deep-runs). The fast check's fuzz run starts from the
committed seeds of testdata/fuzz/FuzzAirlock and the corpus that part keeps, and saves none.

## What formal-models-deep runs

formal-models-deep runs every model's deep parts in .github/workflows/ci-job-models.yaml.
The legs of the job of the same id are the fixture's `fixture-simulate` and
`fixture-tlc` (tests/models/fixture/README.md) and the airlock's `airlock-fuzz`
(packages/envoy/internal/cipher/proxyrules/lean/README.md).
Plan-workflow has 596 logical parts: 82 daily parts, five legs of plan-workflow-tlc and 77 of plan-workflow-setups, 512 shards and two equality parts.
The matrix jobs plan-workflow-tlc, plan-workflow-shards-0 and plan-workflow-shards-256 need plan-workflow-compile, and the matrix job plan-workflow-setups needs plan-workflow-deep-compile alone.
Shard 0's equality part stays one matrix leg; INFRA-1232 normal uses two route jobs and a comparison job
(#what-model-plan-workflow-runs and tests/models/plan-workflow/README.md, "The deep run's parts").
Each model's README names its parts and gives each checker step's commands line for line, at the deep bounds.
formal-models-deep carries no
`name:`, so each of its legs' check run is `formal-models-deep / formal-models-deep (<part>)`. ci.yaml's
formal-models-deep runs these jobs in four ways, which the called file's `models` and `deep-scope` inputs select.
Every matrix of these jobs sets `fail-fast: false`, so one part's failure leaves the others running and each gives its own result:

- The daily schedule (`37 16 * * *`; `models` empty, `deep-scope: daily`), on main's tip (#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip): the fixture's and the airlock's parts, plan-workflow-compile and plan-workflow-deep-compile, plan-workflow-tlc with its five daily parts, which are the family part, the three corpus parts and the simulator part, and plan-workflow-setups with its 65 holds and twelve refusal probes. It runs no shard part and no equality job.
- The weekly schedule (`7 0 * * 1`; `models: plan-workflow`, `deep-scope: weekly`), on main's tip: the family compile, 512 shard parts at most 32 at once, and four equality jobs for two logical equality parts. The TLC matrix has only shard 0's equality leg; the other three equality jobs check INFRA-1232 normal. It runs no other part.
- A deep dispatch of a branch (#a-dispatch-can-run-the-formal-models-at-deep-depth; `deep-scope: dispatch`), where `formal-models-models` selects the models: both compiles, the 82 daily plan-workflow parts and four equality jobs, plus the other selected models' parts, and no shard part.
- A deep dispatch with `formal-models-shards=true` (`deep-scope: all`): those parts and both shard jobs.

The called file's `models` input excludes the legs of every model it does not name, and skips a job none of whose models it names, so that no matrix is left with no leg; an ID that is no model's runs no part. No pull request or merge group runs them, and no verdict, gate or merge waits for them (#the-jobs-outside-ci-oks-accounting).

- `fixture-simulate`: the hold properties in Quint's simulator, 200000 samples of 30 steps on one
  thread, through the `hold` kind of .github/scripts/quint-check.sh with no `--seed`: the script
  draws a seed from /dev/urandom, prints it and hands it to `--seed`. Quint 0.35.0 prints the seed
  of a run only where the run finds a violation, so without `--seed` a passing run's log would
  name no seed; with one thread the seed alone replays the run. On a violation the script prints
  the states of the run's trace and keeps it at
  `$RUNNER_TEMP/traces/fixture-hold-mutex-<seed>.itf.json`, named by its one property, and it
  writes the seed and that path to the outputs (GITHUB_OUTPUT) of formal-models-deep's step check-fixture-simulate, which the upload reads.
- `fixture-tlc`: the hold properties through TLC's own command, 2 workers and a 4 GB heap, the
  script's `tlc` kind. It transpiles the model with `quint compile --target=tlaplus --main fixture
  --invariant true`, against the pinned Apalache server a step before it starts, writes a wrapper
  module and its config (`INIT q_init`, `NEXT q_step`, `INVARIANT mutex`), and runs `tlc2.TLC`
  from Apalache's jar with the JVM stack and `-deadlock` that Quint's TLC path passes, and
  `-dumpTrace json`, which writes TLC's trace of a violation to
  `$RUNNER_TEMP/traces/fixture-hold-tlc.json`: Quint's TLC path keeps no trace and deletes its
  output. It passes only on TLC's exit 0 with at least one distinct state counted, and names any
  other exit status.
  formal-models-deep's step check-fixture-tlc runs after the leg's step "Start the pinned Apalache server", which starts that server on localhost:8822, where Quint looks for one before it starts its own, so every transpile of the leg shares it.
  The job's install step gives both fixture legs Quint and its evaluator on PATH, and fixture-tlc the JRE and Apalache too, each from its pinned row.
- `airlock-fuzz`: FuzzAirlock with `go test -fuzz` for 1,800 seconds, from the committed seeds and
  the corpus of `formal-models-fuzz-<os>-<arch>-airlock:` that the leg restores, and saves on main
  after a run that passed (ci-caches.md#the-fuzz-corpus-family). Go writes an input that fails to
  testdata/fuzz/FuzzAirlock under its hash, and the leg keeps it as the artifact
  `airlock-FuzzAirlock-<hash>`.
  formal-models-deep's step check-airlock-fuzz refuses an AIRLOCK_MODEL that names no built model, since a test that finds no model skips.
  Its step "Save the fuzz corpus on main" runs on main alone, after a run that passed: main's cache scope is the one every later run reads, and the key carries the run's id and attempt, so no two saves take one key.
- plan-workflow-compile: one compile of tests/models/plan-workflow/family_data.qnt in each run that has the job, through the `compile` kind of .github/scripts/quint-check.sh.
  The facade is generated by gen/texts.ts from the canonical family bounds and property lists; its committed-output drift test refuses an omitted property or changed bound.
  It binds `workflow` at the family's bounds with its plans the TLA+ constant FAMILY_PLANS.
  Its install sets install-model-tools' `patched-compile`, since stock Quint 0.35.0 cannot compile the model (.github/actions/install-model-tools/install.sh says why).
  The installer refuses compiler patch bytes whose SHA-256 differs from its expected digest before accepting an existing install or fetching any tool.
  The compile writes the module's SHA-256 beside it, in sha256sum's form, and gives it as the job's output `sha256`; it fails where the transpile writes no module.
  It keeps the module and sidecar as the run's artifact `plan-workflow-compiled`, replacing that artifact on a compile-job rerun.
  Its name has no attempt, so a failed-part-only rerun reads the original artifact.
  The compile took 3,812 s in a build Job of 4 CPUs, and a compile with 1, 8 or 1,024 plans in the module as long or longer, so the deep run compiles once and each TLC part reads its plans as data.
  On GitHub's runner, `ubuntu-24.04-arm`, the compile step took 8,438 s and the job 8,484 s in run 48592901212, so the job's limit is 283 minutes, twice the job's 141.4 minutes.
- plan-workflow-deep-compile: one compile of tests/models/plan-workflow/deep.qnt in each run that has the job, beside plan-workflow-compile and with its steps, which the two jobs share through the anchor `compile-steps` and the env MODULE and ARTIFACT; it keeps the module and sidecar as the run's artifact `plan-workflow-deep-compiled` and gives the SHA-256 as its output `sha256`.
  It runs on the daily schedule and a deep dispatch, never on the weekly one, and has no needs.
  Its limit is a provisional 360 minutes: the compile took 7,742 s in a build Job of 4 CPUs at `a558b2f5`, about twice the family compile's 3,812 s there, so the family compile's 8,438 s on GitHub scales to about 17,100 s for it, an estimate over the family compile's 283 minutes; a GitHub run measures it.
- Each TLC part that uses the compiled family module, a leg of plan-workflow-tlc or of a shard job, needs the family compile and runs where it failed too (`!cancelled()` in its job's `if:`): it downloads the artifact, writes its data module with gen/families.ts, and runs the `tlc-data` kind on the downloaded module with the SHA-256 the compile job gave.
  That kind refuses a missing module and one of another SHA-256, so a part whose download or check fails fails and never passes.
  It writes the wrapper and its config with `CONSTANT FAMILY_PLANS <- PlansData`, and runs the tlc kind's TLC command with no Quint, no transpile and no Apalache server.
- plan-workflow-tlc's legs, each a part named in its matrix (selected by `inputs.deep-scope`: five daily parts on `daily`, shard 0 equality alone on `weekly`, all six on `dispatch` or `all`), 360 minutes each:
  - `plan-workflow-family-approved`: the family hold of INFRA-1232 normal at the family's bounds, on the compiled family module, its one check `plan-workflow-setups-family-hold-approved`; its outcomes take the leg `plan-workflow-setups-family-hold` and the suffix `-approved`.
  - `plan-workflow-corpus-INFRA-4681-normal-approved`, `plan-workflow-corpus-INFRA-3193-normal-approved` and
    `plan-workflow-corpus-INFRA-3585-normal-approved`: one TLC check per corpus plan alone, on the compiled module with the plan as data.
  - `plan-workflow-simulator-approved`: one check of sim_deep.qnt at seed 0x6542, 2,000 samples and 60 steps, which holds all 34 properties; it installs no Java and reads no compiled module.
  - `plan-workflow-equal-shard-approved-0`: .github/scripts/plan-workflow-equality.sh holds every property that the family data module declares on shard 0 of the 512 twice: on the patched compile of shards/approved_0.qnt and on the compiled family module with the same plans as data.
    Its `run` mode attempts both routes even after the first fails, then compares their logs.
- plan-workflow-setups' legs, each a focus named in its matrix, the 65 holds and the twelve refusal probes, 360 minutes each and at most 16 at once, on the daily schedule and a deep dispatch, never weekly:
    plan-workflow-deep-compile compiles deep.qnt once with the patched compiler after starting Apalache; each leg downloads that module and writes the compile job's SHA-256 beside it, so no leg compiles it.
    The holds and every refusal probe use that same module through the shared checker's data-binding mode.
    Each hold binds DROP to the empty string and FOCUS to its group's names and checks every property that the family data module declares from each setup it selects, at that setup's own bounds.
    A nonempty FOCUS selects each admitted own setup whose name it holds and each admitted plan setup whose Plan.name it holds; the corpus plan of deep.qnt is named INFRA-1232-normal, and an unknown name selects nothing.
    A successful refusal probe is not a pass of any hold; the current compiled module still needs each group's completed hold.
    The family hold remains on the separate compiled family module, with INFRA-1232 normal as data at the family's bounds.
    The helper .github/scripts/plan-workflow-refusal.sh takes PROBE, generates both bindings through the family generator's probe command, and reads the deep compile's SHA-256 sidecar.
    It checks every property family_data.qnt declares, in order, with DROP=ProbeDrop (a string) and FOCUS=ProbeFocus (a set of names).
    With PROBE=hold, FOCUS_NAMES supplies a space-separated list of setup or plan names; unset or empty selects the whole population, and HOLD_NAME names that hold's data/log/trace files, defaulting to deep-hold-approved.
    Both optional inputs are refused with any other PROBE, even when empty; every refusal probe keeps its singleton focus and expected result.
    The shared checker refuses a missing compiled module or a different digest before TLC starts.
    Each focus has its own step under `check-plan-workflow-setups-refusal-<focus>` and its own declaration/result with the existing `-approved` suffix, and its own leg, named for it, whose outcomes take the leg `plan-workflow-setups-refusal-<focus>` and the suffix `-approved`, since `-merge-cycle-approved` ends the check ID of early-merge-cycle too.
    All twelve probes require exit 12 and a named break of a listed invariant.
    The steps-and-owner check requires the new lastStepPass break: the sub-owner branch bypasses step entry, and the declared tester remains Idle with no successful own report at Done.
    The unchanged setup and execution are workflow_test.qnt's ignoredDeclaredTesterTest; only its admission refusal is bypassed.
    The README preserves the historical all-33 hold at scratch head 88c4da75, 43 states generated, 16 distinct, depth 8, before this audit existed.
    That old hold establishes neither safe execution of both declarations nor that the refusal is unnecessary; no exhaustive 34-property result is inferred.
    Each of the three keyed probes keeps own-pass enabled and disables only the keyed refusal and substitution.
    It passes only on its prescribed Completion break: completionOnFixtures for both-author, completion for ineligible and review-by-implementer, never noOwnPass or another listed invariant.
    Beside its probe, the same check runs the same all-property violation command with substitution enabled.
    This control must fail with checker exit 1 after a completed no-error TLC search, TLC exit 0, a positive distinct total and an empty queue, with no invariant break.
    An arbitrary tool failure, killed checker, empty search or truncated output cannot pass the control.
    A failed primary probe still fails the check after a valid control.
    Both logs and any violation traces stay under the existing trace artifact, with distinct probe and substitution-control prefixes.
    The focused helper test uses the real generator/checker and only a bounded external TLC fake, so it establishes no model verdict.
    It accepts each prescribed Completion break and rejects a different listed invariant or the other Completion name, even after a good substitution control.
    Completion is the approved keyed-refusal interpretation; noOwnPass held in the historical probes, and the separate c-properties two-protection-off control still must break noOwnPass.
    These probes run in daily/dispatch setups only, never in weekly compile/shards/equality runs.
    The holds: each group of tests/models/plan-workflow/setup_groups.qnt is a leg, `group01` to `group64`, and the leg `plan` holds the corpus plan INFRA-1232 normal alone, each one check `plan-workflow-setups-deep-hold-<focus>-approved`; together they replace the earlier single hold `plan-workflow-setups-deep-hold-approved`.
    The leg's read step, .github/scripts/plan-workflow-deep-part.sh, takes the group's one line and writes its names to the job's environment as GROUP; the hold step alone hands them to the helper as FOCUS_NAMES, with HOLD_NAME `deep-hold-<focus>-approved`, since the helper refuses either beside a probe, even empty.
    The read step refuses a group with no one line of nonempty names, since an empty focus selects every setup.
    setup_groups_test.qnt holds the groups to the admitted population (#what-model-plan-workflow-runs), and .github/scripts/plan-workflow-deep-part.test.sh, in the test job, holds the job's matrix to the groups, each name once.
    Each hold's outcomes take the leg `plan-workflow-setups-deep-hold` and the suffix `-<focus>-approved`.
    The groups and their limits are provisional; tests/models/plan-workflow/README.md, "The deep run's parts", gives the packing and the times it rests on, and a GitHub run of each group sets its limit at twice its time.
    The job runs at most 16 legs at once, as each shard job does, which leaves pull-request CI the runners it holds at busy hours.
- INFRA-1232 normal is the other logical equality part, in three jobs with unchanged properties and bounds:
  - plan-workflow-equal-1232-compile has no dependencies, so it starts alongside the family compile.
    It installs the patched compile, starts Apalache and holds every property that the family data module declares on family_1232_approved.qnt through the shared equality script's `compile` mode, with a 360-minute limit.
  - plan-workflow-equal-1232-data needs only plan-workflow-compile, not the other equality route.
    It downloads the compiled module and SHA-256, writes INFRA-1232 normal's data module with the family generator and holds every declared property through the script's `data` mode, with a 240-minute limit.
    It transpiles nothing and starts no Apalache server.
  - plan-workflow-equal-1232 needs both routes and uses the script's `compare` mode.
    Its job and comparison step use `always()`, retaining the model and scope gates, so a route's failure or cancellation cannot skip the declared check.
    A failed artifact download cannot skip comparison either.
    The check requires both upstream jobs to have succeeded, even if a cancelled route left a complete log.
    Its initial 15-minute limit includes Go setup and the outcomes/results steps and needs measurement before merge.
  Each route keeps its log and violation traces as the artifact named for its job, `plan-workflow-equal-1232-compile` or `plan-workflow-equal-1232-data`, overwritten on a rerun, and comparison downloads both into one directory.
  The first line of each route log names the route and its properties, and the last gives quint-check.sh's exit status, so a route that did not end leaves a log with no last line.
  Both equality parts pass only where the two logs name the same properties, give the exit status 0, hold a TLC search that ended with no error, at least one distinct state and none left on queue, and agree in states generated, distinct states and depth.
  Route jobs have no check step or declaration; only comparison reports INFRA-1232 equality.
  The split's reason and the run that measured it are in tests/models/plan-workflow/README.md, "The deep run's parts".
- `plan-workflow-shard-approved-0` through `plan-workflow-shard-approved-511`: one TLC check per shard of the family's 16,377 plans, 32 plans to shard 504 and 31 from 505.
  Each part first writes its shard with `bun tests/models/plan-workflow/gen/families.ts shards ci_shape_1232 512 <shard>`, then holds every property family_data.qnt declares.
  GitHub runs at most 256 legs of one matrix, so the shards are two jobs with distinct check-run names, plan-workflow-shards-0 for shards 0..255 and plan-workflow-shards-256 for 256..511; a leg is (first, x, y), the shard first + x + y.
  Both shard jobs run only when `inputs.job == 'formal-models-deep'`, `models` is empty or names `plan-workflow`, and `inputs.deep-scope` is `weekly` or `all` (keeping `!cancelled()` so a failed compile still fails them on the missing artifact).
  Each job's max-parallel is 16, 32 in all, which leaves pull-request CI the runners it holds at busy hours.
  The values that differ between runner routes are each in one place in the file: the runner label, the anchor `tlc-runner` at plan-workflow-compile; the shard jobs' matrix layout; and their max-parallel, the anchor `shard-parallel`.
  A part that passes 4 hours is a finding that splits the family further.
- The family, shards and standalone corpus plans have no later versions and no composition input, and hold every property that the family data module declares, so no composition or disposition result rests on them.
  The jobs' per-scope classification changes no generator catalogue or export.
  New whole-module results and timings remain unmeasured.

Each check step prints the model, the commit (`git rev-parse HEAD`), its bounds and, for the
simulator, the seed before the checker runs, and the result after it. A leg that fails uploads its
trace as an artifact of the run: `fixture-mutex-<seed>`, named by the model, the property and the
seed; `fixture-hold-tlc`; or `airlock-FuzzAirlock-<hash>`, named by the model, the fuzz test and
the hash of the input it failed on. Plan-workflow matrix parts keep `$RUNNER_TEMP/traces/` as `trace-<part>-<attempt>`; the two separate equality routes use the stable artifact names above.
TLC searches every state, so its trace is named by the checker rather than a seed.
A failed leg fails the job and so the run, and that
failed run is the alert: the Envoy listener publishes each completed workflow run of the default
branch on a topic of its own
(`packages/envoy/internal/contracts/normalize.go#githubDefaultBranchWorkflowCopy`), so a failed
scheduled run reaches Envoy as an event. The run has no Slack step, and its one secret is
DISPATCH_RESULTS, the config of its results step.
Each fixture or airlock part's one check step is `check-<part>`.
A plan-workflow part runs one or more checker steps with the prefix `check-plan-workflow-`, except that INFRA-1232's two route jobs only supply evidence to its comparison check.
Its check ids add the part's text, shard or plan as a suffix (tests/models/plan-workflow/README.md).
A fixture or airlock part declares its check in .dispatch/spec/models.yaml, with the part's name as its id.
Plan-workflow declares its checks in .dispatch/spec/plan-workflow.yaml, and the setups job's in .dispatch/spec/plan-workflow-setups.yaml, since spec-check refuses a file over 1 MiB; every reader takes the whole directory.
Each declaration's test.job is its job's check-run name with no leg: `formal-models-deep / formal-models-deep` for the fixture and the airlock, `formal-models-deep / plan-workflow-equal-1232` for INFRA-1232 equality, `formal-models-deep / plan-workflow-setups` for the setups holds and the refusal probes, `formal-models-deep / plan-workflow-tlc` for plan-workflow's other non-shard parts, `formal-models-deep / plan-workflow-shards-0` for shards 0..255, and `formal-models-deep / plan-workflow-shards-256` for shards 256..511.
Each declared-check job ends with the outcomes step and the results step
(#why-each-go-test-job-ends-by-reporting-the-results-of-its-spec-checks).
The outcomes step runs .github/scripts/formal-models-deep-outcomes.sh, which runs model-outcomes.sh with the part's model id and selects a fixture or airlock part's one check step through `--leg <part>`.
It selects a plan-workflow part's checker steps through OUTCOMES_LEG and OUTCOMES_SUFFIX, passed as `--leg` and `--suffix`, and its declarations through OUTCOMES_JOB, the check-run name of the part's job.
The script holds what the step's expression held, the model id of each fixture and airlock part among it, so that ci-job-models.yaml stays within 64,000 bytes.
Every job that reports checks installs the Go that packages/envoy/go.mod names through setup-go,
since both reporting steps build commands of it; the airlock-fuzz leg runs go test with it too.
A matrix plan-workflow part's step after its install, .github/scripts/plan-workflow-deep-part.sh, reads the part's kind, text, shard and plan off its leg's matrix.
It writes them to the job's environment with PART, OUTCOMES_MODEL, OUTCOMES_JOB, OUTCOMES_LEG and OUTCOMES_SUFFIX, HOLDS, the fast run's HOLDS anchor, the paths of the compiled module and the data module and the generator's arguments for a part on the compiled module, and, for a part that is no shard, the keep lists of its text.
The script holds the keep lists FAMILY_KEEPS, CORPUS_KEEPS and SIM_KEEPS, which the step's env held.
Each is a JSON object of the formerly violate properties a text keeps, by text.
Keeping the lists in the script leaves ci-job-models.yaml within 64,000 bytes.
It writes an empty kind where the install failed, so no checker step of the part runs, while the outcomes step still reads the part's leg and suffix.
INFRA-1232 comparison sets OUTCOMES_MODEL to plan-workflow, OUTCOMES_JOB to plan-workflow-equal-1232, OUTCOMES_LEG to plan-workflow-equal and OUTCOMES_SUFFIX to -corpus-infra1232-normal-approved directly.
Its check step keeps the id check-plan-workflow-equal and its declaration keeps the selector plan-workflow-equal-corpus-infra1232-normal-approved.

Each leg's timeout-minutes in the job formal-models-deep is its own, read off the part by name, since a matrix value beside the
part would join the part in the check run's name: 15 for `fixture-simulate`, whose 200000 samples
took 40 s on one thread in a pod; 30 for `fixture-tlc`, whose search of the fixture takes seconds
after the installs of the JRE and Apalache and the server's start, which model-fixture's 10
minutes hold; and 60 for `airlock-fuzz`, its 30 minutes of fuzzing after the restores and the
builds of the model and of the comparison, which model-airlock's 10 minutes hold.
Plan-workflow's matrix parts keep provisional 360-minute limits, and the family compile has 283, twice its job's time on GitHub's runner (above).
The separate INFRA-1232 routes have 360 minutes for compile and 240 for data; comparison starts with 15 minutes to measure before merge.
The split's wall time remains unmeasured.
A part that reaches its limit is cancelled and gives no pass; INFRA-1232 comparison explicitly fails a cancelled route.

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

The session state rig (dispatch://INFRA-392) runs on the same stack and needs no agent: it
SIGSTOPs a child process carrying envoy-client's own registration and heartbeat and holds the
listener to `unresponsive` — the role claim kept, the send stored — until the gone horizon.
Its longest property waits out that horizon and one reaper pass: the role claim reaper runs
at ENVOY_ROLE_CLAIM_REAP_INTERVAL, which the rig sets to two seconds, so the suite costs the
horizon rather than the five minutes that reaper's own default would cost it.
The live Dispatch-stack suite rides this job too (dispatch://INFRA-1727). It builds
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
(`.github/workflows/ci-job-ci-filters.yaml`):

- `.github/scripts/check-workflow-files.sh` (rules 1 to 17, including `.github/scripts/ci_workflow_rules.py`),
  holding every workflow file to 64,000 bytes, valid YAML, and the router, cache, merge-group,
  `ci-ok` and browser-binaries rules; `.github/workflows/workflow-files.yaml` runs it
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

GitHub refuses a run whose calling job grants less than the called workflow's jobs declare,
whatever their `if:`
(.github/ci-notes/release.md#why-the-worker-image-call-declares-every-scope-worker-imageyaml-names
says the same): its workflow-level block
(the build's packages: write, and the actions: read and checks: write of its ci-ok-report
step) and its `attest` job's id-token and attestations: write. A merge-group run skips `attest`,
whose `if:` requires `github.event_name != 'merge_group'`
(.github/ci-notes/ci-job-worker-image.md#why-a-merge-group-pushes-and-attests-nothing), and,
passing no `attest_digest`, leaves it empty, so the build job runs.

## Why the browser image's build runs on a merge group too

The browser-image caller runs the complete native ci-image-build.yaml workflow on every admitted non-draft run, including every merge group, without a path filter or Bazel reached-target gate.
The `browser_image` output reads only scope policy: it is false on specialized two-build-only and deep-model-only dispatches and true otherwise.
A cancelled run and a merge-group re-run attempt do not start it.
A failed `changes` job does not suppress it.
ci-ok reads the caller's policy output through the shared selected-job classification, so an admitted caller must succeed and an alone-dispatch skip is accepted.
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

## Why the pgvector-textsearch image build runs on every change

This caller, like browser-image, runs the complete native image workflow on every admitted non-draft run, including every merge group.
Neither changed paths nor Bazel reach selects it, and it has no Bazel unit.
Its policy-only `pgvector_textsearch_image` output excludes specialized two-build-only and deep-model-only dispatches.
The caller still runs if `changes` fails.
ci-ok reads that policy output through the shared selected-job classification, so a skipped, cancelled or absent admitted caller cannot pass the verdict, while an alone-dispatch skip can.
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
and the head's files with the deployment's own list, and reports `private-names` on each pull
request's head (.github/ci-notes/private-names.md).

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
check-pr-text.sh it runs, the gh-read.sh both of those source, the check-private-names.sh that
check-pr-text.sh runs, and, on a merge group, the merge-group-entries.sh that find-pr-payload.sh
runs, with the edited-migrations-base.sh that one runs and its fetch helper, so the .github cone
is the whole checkout it needs.

## What the pr-title check step maps, and how it runs its scripts

On a merge group, `pr-title-check.sh` checks the entries ahead of the group's own entry too, and the step fails when any entry fails.

The step maps no secret: a merge group and a pull request's own events run that pull request's
workflow files, which could print one. PRIVATE_NAME_PUBLIC_ONLY=yes runs check-private-names.sh's
rules that the script spells, on every event, and refuses a term list it is handed (that script's
header). The deployment's own list is checked on each pull request's head and text by
.github/workflows/private-names.yaml, from main's copy of both scripts, under the check name
`private-names` (.github/ci-notes/private-names.md). The step runs pr-title-check.sh by the
checkout's own path, which runs the other two from its own directory, and check-pr-text.sh runs
check-private-names.sh from its own directory.

pr-title-check.sh checks the text of every pull request the run lands: on a merge group the
entries ahead of the group's own among them, which merge-group-entries.sh lists with the base
script's fetch bounded by `.github/scripts/merge-group-entries.sh#base_seconds`, as the changes
job's base step is bounded. The step fails when any fails.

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
another on it, which built 41 groups in 28 minutes behind one broken entry on 2026-11-22
(.github/scripts/ci-ok-report.sh's header). Its run's ci-ok job reaches its verdict at the end of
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

The act reads its run list through .github/scripts/gh-read.sh's gh_read, three attempts, so a
refusal GitHub lifts by itself is read again: merge-group run 45467602844 (pull request #5331's
second group) went red whole when that list answered HTTP 500 once, in job 138706588845. A list
still refused after the three attempts fails the job as before. That is the whole of the
protection, on purpose: from 2026-11-24T22:00Z to 2026-11-27, 1,212 merge-group runs ran, 90
failed, and cancel-started succeeded in all 90, so the act's refusals are not told apart by
status. The removal act of .github/workflows/merge-group-removed.yaml reads through the same
ladder, and a read still refused there ends its job red with nothing cancelled.

## What the cancel-started job checks out

The job reads nothing of the tree but .github/scripts/cancel-started-act.sh and the
merge-group-cancels.sh it runs, so the .github cone is the whole checkout it needs.

## The verdict, one of the checks main's ruleset requires of this router

The verdict, one of the checks main's ruleset requires of this router. It needs every
job of this file but the jobs outside its accounting
(.github/ci-notes/ci.md#the-jobs-outside-ci-oks-accounting), runs under `always()` so that a failed,
skipped or cancelled job still reaches a verdict, and fails when .github/scripts/ci-ok.sh's
verdict over `toJSON(needs)` is failure. ci-ok is therefore this job's own check run, which
GitHub puts in this run's own check suite, where a check run created with POST
/repos/.../check-runs under GITHUB_TOKEN joins the Actions App's first suite at that commit
instead, which is another workflow's as often as not (.github/scripts/post-check-run.sh's header
holds that measurement).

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

This job's `if:` is `always()` and nothing else. On a draft, `changes` and the jobs that use its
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
ci-ok-hold.sh, ci-ok-reconcile.sh, ci.yaml (whose jobs' `if:`s the classes are read off), and
the gh-read.sh and runner-shutdown.sh they source, so the .github cone is the whole checkout
it needs.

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
verdict over it is failure whatever the jobs of the run did. Every other job of the file
is held back on such an attempt by a term of its own `if:`, so what this job would read
there is a run of skips; this step refuses it before the verdict step reads them.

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

## Why a failing verdict of a group behind the front waits for the front

On attempt 1 of a merge-group run whose verdict step failed, this step, right after the
verdict, keeps the job open until the group is the front of the queue: until the queue's
branch is at `github.event.merge_group.base_sha`, the group's parent commit. The job's own check
run is the ci-ok the queue reads, and it stays in progress while the step waits, so the queue
still counts the group as building. A failing ci-ok on a group behind the front decides nothing
sooner — the queue takes a failed entry out only once every group in front of it has ended —
and makes the queue build the next entry at once, on top of the failed one, a group the rebuild
then throws away. .github/scripts/ci-ok-hold.sh's header holds the measurement and says when the
step stops sooner: once the queue no longer holds the group (its gh-readonly-queue branch is
gone or moved), on a read GitHub refuses, which prefers the failing verdict as every refusal of
the ci-ok steps does, and when the group is CI_OK_HOLD_AGE_SECONDS, 170 minutes, old, counted
from its run's creation, so the job concludes inside the queue's own 180-minute check timeout.
It reads both refs with `git ls-remote` every 30 seconds, which spends none of the
installation's REST API budget; its one REST read, the run's creation time, waits for no
budget reset.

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
every ci-ok a report step posts already is. Its own timeout-minutes, 175, lets a run created
moments before it hold for nearly the whole age, 170 minutes, and for its last pause and read, whose
ladder is 30 s, then three attempts and their pauses, two minutes; the verdict and reconcile steps
carry 10 each, the whole job's limit before this step, so their wait for a spent API budget is
as long as it was.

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
dispatch on main report ci-ok. Only the first two report pr-title: they are the runs the ruleset
and queue read. Runs on main post their verdict on main's tip, which is no pull request's head.
No job reads whether another run exists to decide these names. Rule 16 of check-workflow-files.sh
holds the jobs to their names (`.github/scripts/ci_workflow_rules.py#dispatch_name`) and the
reconcile step to its condition (`.github/scripts/ci_workflow_rules.py#reconcile_condition`). It
also holds the changes job to its output and exact step
(`.github/scripts/ci_workflow_rules.py#REF_OUTPUT`,
`.github/scripts/ci_workflow_rules.py#REF_STEP_RUN`). Other jobs cannot use either required check
name.

## A cache restore comes before every step that can write a path it names

The embedder and ask-card jobs restore `go-envoy` and save no Go cache.
`run-server.sh` builds the Dispatch server, which that family's saving jobs do not.

In a job that restores a cache entry (actions/cache/restore, or the restore half of actions/cache),
the restore runs before every step that can write a path the restore names. For the Go module
cache, `~/go/pkg/mod`, that is every step that can run a go command: a `go` line of the step's own,
a script that runs one, or a test that starts one. A lookup (`lookup-only: true`) extracts nothing
and is not held to it. The step that broke this was a test: lint's "Check every NATS server a
script starts or installs is one the floor takes" runs `bun test scripts/e2e/lib/nats-image.test.ts`,
and that file runs `go build ./natsversion/cmd/natsfloor` when it loads.

Each restore step carries a `# why:` line naming this section: those of ci.yaml's job workflows,
ci-caches.yaml, codeql.yaml, dispatch-browser.yaml, docs-site.yaml, dispatch-browser-nightly.yaml
and release.yaml, and those of the architecture-note and spec-file actions. The restores of
release-envoy-infra.yaml and release-envoy-listener.yaml (one restore step and three setup-go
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
run, found one other step that writes a path its restore names, in the envoy fill below. Two
earlier go commands write elsewhere: envoy-go-build runs the architecture-note and spec-file
actions before its restore of the module cache, and their builds keep module and build caches of
their own under `$RUNNER_TEMP` (.github/scripts/build-envoy-command.sh). No job restores
`~/.bun/install/cache` or `node_modules`, and no manifest of the workspace has an install script,
so a `bun install` writes no restored path.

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

## Changelog base

A dispatch that names `migration-base` checks the fragments added since that commit.
That is the base the changes job measured the dispatch against, and the script reads the input only from `MIGRATION_BASE`.
