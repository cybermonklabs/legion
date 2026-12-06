# Notes for the CI router and its filters

The derivations and the history of the CI router, `.github/workflows/ci.yaml`, and of the
path filters its `changes` job selects jobs by. The filters were a file of the repository,
`.github/ci-filters.yaml`, until the changes job began to compute them when it runs (the next two
sections say how); the sections after them stood beside that file's filters, in the order its
comment blocks stood, and each says why a job reads what its gate in `.github/ci-gates` declares.
The router's sections follow them. Each `# why:` line of ci.yaml names the section that holds the
derivation or the record its step, its job or its key rests on. In ci.yaml a comment block of at
most two lines stays where it is, beside the pattern or the step it is about, until ci.yaml stands
at the byte limit `.github/scripts/check-workflow-files.sh#LIMIT`: then a derivation of two lines
moves here too, as that check's refusal says, and its place keeps a `# why:` line. A value's own
arithmetic stays, and so does a comment inside a `run:` body, which is shell and stays with its
command.
In the text moved here, "this file" and "this workflow" refer to `.github/workflows/ci.yaml`,
where every one of these comments first stood, the filters' comments among them, and a section
that names a pattern of `.github/ci-filters.yaml` names what the filter selected then.

## How a filter is computed

Each filter is every file its job reads: the package and what its tests, typecheck and build read
outside it; the composite actions the job installs its tools through; for Go, the closure of the
packages the job compiles (`go list -deps -test`), the targets of the go commands its tests start,
and the module files of the workspace the build runs in, whose go.mod files move the versions it
compiles; ci.yaml, since a job reads its own definition; and the job's own file of
`.github/ci-gates`, which its filter is computed from. A gate on a job's own `if:` reads what each
gate on one of that job's steps reads too, since the step runs only in a run the job's filter
selected: the test job's filter holds every harness its steps test.

The files become patterns in three forms (ci_filter_coverage.compressed): `<dir>/**` for a
directory whose every file but its Go test files is read, `<dir>/*` for such a directory's own
files, and the path itself otherwise. The directory forms select a file a change deletes there,
which a filter must: the change that deletes a source of a package a job compiles starts that
job. Then `!` patterns keep the filter off every Go test file those forms select and the job does
not compile - another module's, another package's, a tagged live one, a `//go:build race` one -
in two forms, `!<tree>/**/*_test.go` where no test file the job reads is under <tree> and
`!<path>` where one is. dorny/paths-filter v4.0.3's `some-with-excludes` quantifier matches a
change to a filter when one of its patterns without `!` matches and none of its `!` patterns does.
Each generated filter is checked against its own read set before it is written: what its patterns
select among the repository's files must be exactly those files.

Three kinds of file join a filter beside its job's reads. A PUSH_WORKFLOWS workflow joins the
filter rule 8 pairs it with, since a workflow that does not name itself never runs on a change to
itself (docs-pages.yaml in docs). Every file a TAG_RUNS tag step reads joins the filter of the job
that runs that package's untagged tests (rule 15). And a filter that ci_ts_programs.py's LISTED
names holds, in a block between a `# BEGIN listed` and a `# END listed` line, the files of its
tree that its sources' tsc programs compile or bundles load, which the changes job lists with Bun
(.github/scripts/ci_ts_listing.py).

worker_image and browser_image are the two filters kept by hand, each in its own file of
`.github/ci-gates` (`EXCLUDED = excluded(...)`): their judge is the image check,
.github/scripts/check-image-trigger-paths.sh, which proves each covers every file its image build
reads, and the worker image's context holds packages/daemon's test files while the .dockerignore
drops packages/envoy's. Their `!` patterns drop what the .dockerignore keeps out of the build
context.

A sentence below that says a filter "names" a path, or holds an anchor, describes the committed
file this computation replaced; what a job reads is its gate's, and the filter follows from it.

## ci_router: ci.yaml, which every gate filter but ci_filters names through

ci.yaml, which every gate filter but ci_filters names (ci_filters names it through `'.github/workflows/**'`): every job's `if:`
is in this file, so every job reads it - which is why ci_job_reads.py declares
CI_SELF on every gate. Each gate filter also names the `ci-job-<job id>.yaml` file
holding its own job's steps, and the gate's own file of `.github/ci-gates`, so a change to one of those files selects that job
alone. This entry stays beside them because a change to ci.yaml does reach every
job: dropping it would make each job's `if:` test a second output of changes, which
.github/scripts/ci_filter_coverage.py refuses (a job's `if:` tests exactly one), and
an output written as a disjunction instead would select exactly what this pattern
selects. The anchor is on the glob rather than on the list, since envoy_smoke and
worker_image name it too and the image check, .github/scripts/check-image-trigger-paths.sh, reads those two as flat lists.

## daemon_envoy_deps: The airlock's rules, its decision and its header swap

The airlock's rules, its decision and its header swap. Not the whole tree: lean/
holds the model, which airlock-lean alone reads, and testdata/ the fuzz seeds and
the mutant patches, which the proxyrules package's own tests read - the daemon
compiles that package without running them.

## daemon_envoy_deps: The daemon reads the Envoy session timings (heartbeat

The daemon reads the Envoy session timings (heartbeat, live window, claim
staleness and the listener call's attempts) through this one public package: it
is a module of its own, so Go's internal rule bars it from internal/contracts,
where the generated values are.

## legion_command: The broker's OAuth wire types: packages/envoy/internal/cipherclient

The broker's OAuth wire types: packages/envoy/internal/cipherclient (legion_command's `'packages/envoy/internal/cipherclient/*'`)
imports them, so `go list -deps ./cmd/legion` lists this package and the anchor
was one package short of its own definition until this line. Every other filter
naming this anchor already named the package through a second pattern of its
own (docs' own broker list, listener_command's, which go_notices takes), so the
line adds the package to no other filter's meaning.

## legion_command: packages/envoy/migrationid is the identifier rule the daemon's embedded

packages/envoy/migrationid is the identifier rule the daemon's embedded
migrations are held to, in the envoy module so both sets keep one rule.

## legion_command: The one public door onto the generated Envoy session

The one public door onto the generated Envoy session timings the daemon's
liveness and notice rules read: it sits in the envoy module because the
daemon, a module of its own, cannot reach internal/contracts, where they are.

The doors onto the readers of a message name's two forms and onto the
nats-server versions the daemon refuses, for the same reason.

## claude_envoy_build: What packages/claude-envoy/scripts/build.ts and scripts/verify-build.sh

What packages/claude-envoy/scripts/build.ts and scripts/verify-build.sh read, which
is every file the published plugin is built from: the claude-envoy job runs them,
and so do two steps of the tooling-checks job - its verify-build step, which runs the same
command (packages/claude-envoy/scripts/verify-build.sh), as release.yaml's
claude_envoy_build does, and its build-input-list step, which runs
packages/claude-envoy/tests/build-inputs.test.ts. What only the whole claude-envoy
job reads is in the claude_envoy filter rather than here: the tooling-checks job runs
that job's lint and typecheck in no step, and no other test of the package.

## claude_envoy_build: release.yaml's version arguments are held to the build inputs

packages/claude-envoy/tests/build-inputs.test.ts's test ".github/workflows/release.yaml's
$CLAUDE_ENVOY_VERSION_ARGS carries the build inputs" holds release.yaml's
$CLAUDE_ENVOY_VERSION_ARGS equal to scripts/build-inputs.txt, so a change to either
must run both jobs.

## claude_envoy_build: Its src/broker-credential.ts imports @legion/cipher-client

Its src/broker-credential.ts imports @legion/cipher-client (brokerTokenClient from its
/environment module, chooseSignIn from /signins and isFinalRefusal from /token-client), whose exports
map every entry to `./src/<module>.ts`, so a build compiles that package's seven
sources with envoy-client's. check-ci-filters.test.sh holds a hand-written list of
such pairs to this pattern, and ci_job_reads.py's envoy_client_dep is the one
place that declares the pair, which check-ci-filters.sh then holds to the filter.

## dispatch_api_types: The files the Dispatch API types are rendered from

packages/contracts/src/dispatch-api.generated.ts and dispatch-api-v2.generated.ts, the
Dispatch API's TypeScript types for /api/v1 and /api/v2, are in no commit: every
`bun install` renders each from its document, schemas/dispatch-openapi.json and
schemas/dispatch-openapi-v2.json, with scripts/gen-api.ts (the root package.json's
postinstall, which removes both when that render fails), and so does the
`typecheck` script of each package that compiles one, so two pull requests
that each add a route never edit one generated file; every CI typecheck runs after
the job's install. Only a type check reads them:
dispatch-api.ts and dispatch-api-v2.ts re-export them with `export type *` and every other
import of one is an `import type`, so Bun, `bun build`, Vite and Astro erase each of them.
A change to what a typecheck compiles there is a change to one of those files, so the gate
of every job whose tsc program holds the /api/v1 module declares them
(`.github/scripts/ci_job_reads.py#dispatch_api_types`), and the listing of a program gives
a module's document and the generator in the module's place
(`.github/scripts/ci_ts_listing.py#RENDERED`), so check-ts-filters.sh holds each
gate to them. The contracts package's own program holds the /api/v2 module, and the
contracts gate takes the whole package. The Go the documents are
emitted from is not named here: a change to it is judged by envoy-go-build's
`openapi --check`, whose gate declares that Go and both documents.

## pi_legion: The Dispatch e2e client that scripts/skill-scenarios/seed.ts imports

The Dispatch e2e client that scripts/skill-scenarios/seed.ts imports from
@legion/dispatch-e2e/api: the suite reaches it (rig-isolation.test.ts names
e2e/run-server.sh, and the seed.ts it names imports e2e/api.ts), and pi-legion-build's
typecheck compiles it, a program that holds six modules of this directory (api.ts,
harness-ports.ts, harness-broker.ts, harness-processes.ts, harness-real-broker.ts
and harness-signin.ts), so both filters name the directory rather than the two it
reached when this entry was written.

## dispatch_browser: The workflow that holds every browser step, which this job

The workflow that holds every browser step, which these jobs read as their own
definition - the place every other job of this file gives to its own
`ci-job-<id>.yaml`, so a change to it selects these two jobs and no other gate's: the
reference rows' preview, dispatch-references, which gates nothing, names it in a filter of its
own, whose patterns .github/ci-gates/dispatch-references.py keeps by hand. ci.yaml's
dispatch-browser-pr job runs its pull-request lane on an ordinary pull request
(.github/ci-notes/ci.md#what-the-lane-input-reads). Its dispatch-browser job runs the full lane, every
project and the two-process job, in the merge group, on a dispatched run and on a
pull request carrying `lane:dispatch_browser`, which is the lane the
nightly (.github/workflows/dispatch-browser-nightly.yaml) calls. So a worker who needs the
whole suite's result before the merge can put it on a pull request with
`lane:dispatch_browser`, and the group is where a change to that file meets it before main
anyway. The nightly itself is not in this list:
no step of this suite reads it, which rule 9's second direction refuses, since
the lane's shard machines and the merge job would start over a change no row sees. It
is a read of the ci_filters gate instead, so a change to it re-runs this check,
which holds this filter and that gate together.

## tool_fallback: ci.yaml's tool-fallback and tool-fallback-arm jobs, the

ci.yaml's tool-fallback and tool-fallback-arm jobs, the live proof of the second
source every tool install reads when the first source does not serve the bytes:
the manifest that names both sources of each row, the fetch helper every install
goes through, the filler and the gate beside it, the rig and the fault proxy it
drives, the ten actions it installs through, and the two files a row's version is
pinned in that the job itself reads (.bun-version for the bun rows and the
worker image's Dockerfile for mise, jj and uv).
packages/envoy/infra/internal/pulumitest/pulumitest.go, whose
`const DockerPluginVersion` the gate holds the pulumi-docker row's version to,
and packages/envoy/loadtest/cluster/render-nats.sh, whose `HELM=` line the gate
holds the helm row's version to, are not here and no step of either job reads
them: a raise of either pin must move its row, and .github/ci-tools.yaml is in
this list.
One filter for the two jobs, as `envoy_go_race_docs` is for its two: the arm64
job drives the same action over the same manifest through the same helper, so a
change that selects one of them must select both, and one list cannot drift from
another that does not exist. Each job carries a gate of its own in
.github/scripts/ci_job_reads.py for what it reads.
Each job holds its steps in a called file of its own, which this list names beside
ci.yaml, where both jobs keep their gate.

## The router: every check a pull request or the merge queue runs

`lint` and `priority-conflicts` run on every change.
Callers whose conditions contain `needs.changes.result != 'success' ||` also run when `changes` fails.
A pull request runs the fast jobs its paths select, and the merge queue runs the jobs its generator selects against the queue's base.
Pull-request-only jobs (`dispatch-browser-pr`, `dispatch-references` and `worker-image`) never run in the merge queue (#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue).
Main's ruleset requires ci-ok and pr-title, and private-names once an administrator adds it after
.github/workflows/private-names.yaml reports it; this file posts private-names on a merge group
alone, and runs that job on the daily run under the name `private-names (schedule)`
(ci-job-private-names.md#the-private-names-job-on-a-merge-group). ci-ok is the `ci-ok` job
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
verdict stands at the end of every attempt. What a workflow file of this repository holds, and where its filter data, its longer shell
bodies and its prose go instead, is the rule .github/ci-notes/README.md writes down. Each
`changes` output that hands on a filter's verdict reads `steps.filter.outputs.<name>`, and
rule 19 of `check-ci-filters.sh` holds `<name>` to a filter a file of `.github/ci-gates` declares.

A new job joins the router in these places: a gate in `.github/ci-gates/<job id>.py` that names
the go commands the job runs and every other file it reads, from which its filter is computed,
with every name only that gate uses (a step's name, a script, a list of tests, a `TAG_RUNS` entry
for a step its filter gates that runs a tag with -run) written in that file rather than in
.github/scripts/ci_job_reads.py, which keeps what two or more gates share; an output of
`changes` for that filter; the job's `needs: changes` and an `if:` on that
output carrying the term that skips it on a re-run attempt of a merge-group run
(.github/ci-notes/ci.md#what-the-changes-job-selects-and-the-two-terms-every-job-carries
says why every job needs its own); the job's steps in a reusable workflow of
its own, `.github/workflows/ci-job-<id>.yaml`, which the job here calls with `uses:` and hands
`ci-ok-changes: ${{ toJSON(needs.changes) }}` in its `with:`, under a `permissions:` block of
its own (a calling job that declares none hands the called workflow the default GITHUB_TOKEN
permissions rather than this file's block, and the report step's ci-ok needs `checks: write`);
the ci-ok-report step as the
job's last step (a job that calls a workflow passes `ci-ok-changes` to it, and that workflow's
job ends with the step, as docs-site.yaml's and worker-image.yaml's do); the job's id in the
ci-ok job's `needs:`, without which the verdict is reached before that job ends and says
nothing about it; and `//ci:` lines at the top of each test file the job compiles that reads a
file outside its package. Its `if:` is also what puts it in ci-ok's classes: no list beside the
jobs names it (.github/ci-notes/ci.md#ci-oks-classes-are-read-off-each-jobs-if). Each of those
lines of this file but one is the job's own: the ci-ok job's `needs:` lists every job. Each pull
request puts its output, its block and its `needs:` line beside the job it belongs with, so two
that each add a job beside a different one edit no line in common, and two that add one beside
the same job still conflict there.
An output an event must force is written in `changes`' outputs
rather than left to its filter, as every output's every-job case is
(.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job),
and so is one an event must hold back, as a slow suite's pull-request case is
(.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request).
The ci-filters job's .github/scripts/check-ci-filters.sh holds the filter to that gate, refuses a
job whose `if:` leaves it in none of ci-ok's classes, and holds the report step to every job, the
ci-ok job's `needs:` to every job of the file but the exempt ones, and the re-run term to every job but
`ci-ok` and `pr-title`: each of those two is named for a check main's ruleset requires, where a
skip is a passing required check, so each refuses such an attempt in a step of its own instead.
A job split off another keeps its steps in that job's file instead: its caller passes
`job: <its id>` and its steps' job carries `if: inputs.job == '<its id>'`
(.github/ci-notes/ci.md#two-jobs-that-call-one-file), and its gate finds them there through the
caller's `uses:`.
docs/solutions/github/join-a-job-to-the-ci-router.md walks through it.

Caches: no step of the jobs this workflow calls saves an Actions cache entry itself; three
actions its jobs call can save one, and only in a dispatched or a scheduled run (setup-bun, and
architecture-check and spec-check at this paragraph's end). setup-go caches nothing here (`cache: false` on every step, the two check actions'
included). The jobs that cache Go restore, in steps of their own, one of the families below with
actions/cache/restore: go-daemon (typecheck, daemon-go, plugin-pack — which compiles internal/daemon's
test binary with no race detector — step-models-chain, which compiles that
package's test binary under the `e2e` tag, and pi-legion; the test job restored
it while it ran the daemon's Go suite and does not now), go-docs (docs, and the build job
of docs-pages.yaml, which saves it), go-envoy (envoy-e2e-local, envoy-session-stall and
envoy-refill, which build the same listener and natsd, listener-server-change and
envoy-go-build, which build the listener, and envoy-go-checks, whose script tests run under the
setup they had in envoy-go-build's job), go-envoy-test (envoy-go, which
builds the test binary of every package of the envoy module, envoy-go-claim-model, which builds
the API's of that set, the multiprocess
and visual jobs of dispatch-browser.yaml, which build the Dispatch server with cgo on out of
that same set, the two jobs of ci-job-dispatch-two-builds.yaml,
whose ceiling step and twobuild test step build out of it too, and dispatch-memory and
dispatch-multiprocess; .github/ci-notes/ci.md#why-the-envoy-lanes-with-a-database-restore-go-envoy-test),
go-browser-binaries (the binaries job of dispatch-browser.yaml, whose CGO_ENABLED=0 builds of
the Dispatch server and the real broker's commands share most of their cache keys with a cgo
build: net and os/user build other files without cgo, so they and every package above them have
other keys, and on a go-envoy-test entry 427 of the 1,034 packages they build were stale;
.github/ci-notes/ci-caches.md#the-go-browser-binaries-family), go-envoy-smoke
(envoy-smoke, whose smoke test, envoy-infra live tests and plugin build no other family holds
together; .github/ci-notes/ci-job-envoy-smoke.md#the-envoy-smoke-family), go-envoy-race (every leg of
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
go-daemon, go-notices,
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
one at main), only on a miss of the exact key, and into the scope of the ref it ran
on. check-ci-filters.sh's cache-family rule reads a workflow's own actions/cache steps and not a
composite action's, so this paragraph is the one record of the two actions' restores and saves.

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
    (ci-images), mise and jj (pi-shared) and elan (airlock-lean) are;
  * the pinned Oh My Pi build, which .omp-pin names and whose release ships linux-x64 alone:
    daemon-go, plugin-pack, step-models-chain, pi-envoy and pi-legion (pi-legion-build installs
    none, and runs on arm64);
  * a browser: dispatch-browser, dispatch-browser-pr and dispatch-references (the container of
    their shard and alone legs is an image built for linux/amd64 alone), dispatch-two-builds and
    docs (Playwright's Chromium on the runner's own libraries);
  * an image of this repository built for linux/amd64: worker-image, browser-image, and
    envoy-smoke;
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
selects every job there. A dispatch of any other branch (`gh workflow run ci.yaml --ref <branch>`)
selects what that branch's diff with its merge base with main touches, through the same filters a
merge group reads, unless it asks for every job
(.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job),
and it reports under names of its own
(.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own).
release-envoy-listener.yaml's release_publish dispatches it at each legion-envoy-v* tag it pushes,
naming the release before that one, and that run selects the two-build job alone
(.github/ci-notes/ci-job-dispatch-two-builds.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).
`schedule` starts one run a day at main's tip that selects every job a merge group can run,
whatever the paths say: the audit of the path selection
(.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
workflow_call is .github/workflows/large-pr-lanes.yaml's: it calls this file on an approval's
pull_request_review event, which the called run keeps as its own event, so `changes` selects as
on a merge group (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).
It passes no input, and the three inputs this file reads, `migration-base`, `every-job` and
`two-builds-previous`, are a dispatch's.

## The daily run: every job a merge group can run, at main's tip

The `schedule` trigger starts this workflow once a day. GitHub starts a scheduled run on the
latest commit of the default branch, main, with main's copy of this file: a schedule starts from
the default branch alone (GitHub's "Events that trigger workflows", `schedule`), so a change to
the trigger, or to what a scheduled run selects, takes effect once it is on main, and no pull
request's run shows it. The trigger is this file's, and no workflow of its own calls this one: the
deployment reads the scheduled runs by workflow file and event.

What it runs, and why. A merge group runs only the jobs its own changes reach, through the filters
the changes job computes, so a test whose job's gate misses a file the test reads passes every
merge group that changes that file, and fails later in a group that did not. The scheduled run
selects every job a merge group can run, with no selection by paths, so a test no filter selects
for the change that broke it still runs, at main's tip, within a day: it is the audit of the path
selection, and a job it fails that the merge groups before it skipped points at a read missing
from that job's gate under .github/ci-gates.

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
a commit, and a dispatch of any other ref on that ref. browser-image.yaml's build job keys a
scheduled run on its run id the same way (`browser-image-schedule-<run id>`), since a called
workflow's `github` context is its caller's. ci-router-outputs.test.sh holds the group of a
scheduled run, two scheduled runs at one commit, and a copy of this file whose group has no
schedule arm, which keys a scheduled run on its commit.

Its verdict, on main's tip. The changes job's ref step reads refs/heads/main on a scheduled run,
so ref_is_main is true, the ci-ok job is named `ci-ok`, and its step "Set every other ci-ok on this
head to this job's conclusion" runs, exactly as on the bypass check's dispatch of main
(ci-job-ci-ok.md#why-every-other-ci-ok-on-this-head-is-set-to-this-jobs-conclusion): the verdict stands on main's
tip, which is no pull request's head. 

## What a dispatched run of a branch selects, and when to ask for every job

A dispatched run of any branch but exactly refs/heads/main selects the jobs its own commit's diff
with its merge base with main touches: the filter step runs paths-filter over that diff with
the filters and the predicate a merge group reads, and every output takes the filter's verdict
as a merge group's does, the slow suites' included, since their lane term holds a suite
back on a pull request alone. So a branch that touched only a shell script runs that script's
harness step, lint and ci-ok, and not the Go suites, as the merge queue would. A diff that
touches ci.yaml still selects every job, since every filter names it (`ci_router`), and so does a
branch so far from main that its diff reaches every filter; a diff that changes how the filters
are computed selects every job whose filter it moves, as a merge group's does (below). The bypass check's
dispatch on main still selects every job: its run answers for a push the queue never tested, and
the push's range, not one diff, is what it must cover.

The `every-job` input (`gh workflow run ci.yaml --ref <branch> -f every-job=true`, default off)
selects every job on a branch too, as a run of main does. Use it only when the result needed is
of a job the branch's diff does not reach: checking that a suite still passes on the branch's
tree after a change outside its filter (which is a missing read in that job's gate under
.github/ci-gates to fix as well), or a full run to compare against main's. A test of the branch's own change needs no
input: its diff selects every job that reads what it changed. A branch with an open pull request
gets its result from the pull request's run and the merge group, and needs no dispatch at all.

## The commit a change is measured against

The changes job hands the filter generation the commit the run's change lands onto
(`CI_FILTERS_BASE`), and the generation compares the base tree's filters with this tree's when the
change touches a file the filters are computed with: on a merge group, main's commit under the
group, the merge base of the group's head with main; on a pull
request, and on the approval-time run of a large one, which runs under pull_request_review and
checks out the same merge commit
(#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head), the first parent of the
merge commit the run checked out, which is main as GitHub merged the branch into it; on a
dispatch of a branch, its merge base with main
(#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job). The step "Find the
commit this run's change is measured against" finds all three with
.github/scripts/edited-migrations-base.sh, which picks the base of envoy-go-build's migration
check by the same rule.

The pull_request event's own `base.sha` is not that commit. It is the commit the branch is based
on, older than the merge commit's first parent whenever main has moved since: in 98 of the 149
pull-request runs created 2026-11-26 03:31-05:30 UTC. Measured against it, the diff to the merge
commit holds main's own commits since then, so the generation counted main's files as files the
change touches: 35 of those runs counted at least one, 21 of them none of the pull request's own,
and each of those 21 ran the base tree's generation (about 18 s) for main's files alone. Every
filter main's commits had moved since the branch's base was `'**'` in such a run, and selected its
job though no file of the pull request reaches it: 474 job-minutes (530 billed) in those 21 runs,
the browser suite's pull-request lane, dispatch-ui and envoy-infra-build among them. The
paths-filter step takes no base on a pull request: it reads GitHub's list of the pull request's
own files.

A merge group's own `merge_group.base_sha` is not that commit either. The queue builds each group
on the head of the group ahead of it, so for every group behind the queue's front that base is the
group ahead's head, and a diff from it holds the group's own entry alone. With the queue's "Only
merge non-failing pull requests" setting off (`HEADGREEN` grouping), the queue merges the entries
ahead of a passing group although their own groups failed, so a check that read the group's own
entry alone would let an entry land on the pass of a group that never checked it. Measured from
main's commit under the group, a group runs the jobs and checks of every entry ahead of it too, so
a group that passes has checked every entry it lands. The cost: a group of several entries runs
the union of its entries' jobs and checks, more than its own entry selects; with the setting on,
every group must pass anyway, so that union buys nothing there. Once the group ahead has merged,
main's tip is that group's head, and the base moves up to it.

Every step that checks a merge group's change reads this one commit, which
edited-migrations-base.sh finds: the filter generation and the paths-filter step's `base`,
envoy-go-build's edited-migrations check and the pmdoc differential that takes its base,
text-checks' step "Point origin/main at the commit this run's tree lands onto", the lint job's
daemon API contract check and its ShellCheck step, which both read the commit the job's step
"Find main's commit under this merge group" found once, the tool-fallback job's checkout of the
merge base for its negative control, the ratchet of dispatch-ui's clone gate
(packages/dispatch/web/scripts/clone-gate.ts), which reads the base's clone baseline,
priority-conflicts, which holds every pull request of the range to the approved and queued
priority pull requests (ci-job-priority-conflicts.md#why-a-change-that-conflicts-with-a-priority-pull-request-fails), and
pr-title, whose find-pr-payload.sh hands check-pr-text.sh every pull request of the range
(ci-job-pr-title.md#the-pr-title-job-what-it-checks-and-why-it-posts-nothing); those two read the range through
.github/scripts/merge-group-entries.sh, its one reader. Each job finds it for itself: lint,
text-checks, priority-conflicts and pr-title run when the changes job failed too, and a changes
output carries only filter verdicts and `ref_is_main` (`.github/scripts/check-ci-filters.sh`).
The ci-ok job's hold and ci-ok's report keep the event's `base_sha`: they are the queue's
mechanics, not checks of the change. The hold waits until the queue's branch is at the group's
parent, and the report (.github/actions/ci-ok-report) names the group's parent and the queue's
branch.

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
commit (its head) and is never cancelled: the queue waits for its ci-ok. A dispatched run of a
ref other than main keys on that ref (`ci-refs/heads/<branch>`) and cancels the ref's older
dispatched run, waiting or running: the newer dispatch tests the ref's newer state, and the
older run's `ci-ok (dispatch)` is required by nothing
(.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own), so a
cancelled one blocks no merge. A re-run of an older dispatched run of the branch (`gh run rerun`)
joins that same group, so it cancels the branch's newer dispatched run, waiting or running, and
tests the older commit in its place: re-run only the newest dispatch of a branch, or dispatch
again. A dispatch that names two-builds-previous
(ci-job-dispatch-two-builds.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone) adds that input to the key
(`ci-refs/tags/<tag>-<previous>`; on main, which the scope step refuses, `ci-<commit>-<previous>`),
so release_publish's run at a release's tag, which names the release before it, and a run a
person or another workflow starts at that tag beside another release are two groups, and neither
cancels the other: the deployment repository's move of Dispatch can read a run of either kind.
Two dispatches of one ref that name the same previous build share a group, and the newer cancels
the older. Keyed on the ref alone, the second cancelled the first: on 2026-11-29, run 46273103161
at legion-envoy-v35.60.2, naming legion-envoy-v35.51.1's commit, cancelled that tag's
release_publish run 46271851086, which named legion-envoy-v35.60.1's. A
dispatch of main keys on the commit it runs at and is never
cancelled: each bypass check's run answers for its own push. That one comparison is GitHub's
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

ci-ok judges each job by one of three classes, and no list beside the jobs names them: each
job's own `if:` says which (.github/scripts/ci-ok-classes.jq). A job CI_OK_EXEMPT does not
name is selected by the one output of `changes` its `if:` tests for 'true', on a pull request
only when its `if:` also holds `github.event_name == 'pull_request'`; a job whose `if:` tests no
output runs on every change. A test that an output is not 'true' counts as a test of that output:
it skips the job on a run that selects that output, where ci-ok, judging the job by one output,
would fail the skip, so a job carrying one is in no class and belongs in CI_OK_EXEMPT, as
dispatch-references does. The list of matched
filters gates steps, never a job. ci-ok.sh and
ci-ok.jq say how a class decides a job's verdict.
The ci-ok job's "Read ci-ok's classes off each job's condition" step reads them out of this file
(.github/scripts/ci-ok-classes.sh) and hands them to its verdict; ci-ok-report.sh, which runs from
a composite action this file hands its job's own inputs alone, reads them the same way out of
this file at the commit the run checked out. `.github/scripts/ci_router_outputs.py#held_back`
reads them through the same program (.github/scripts/ci_ok_classes.py): a job ci-ok reads as pull
request only holds nothing back, though its output may read the labels, so the outputs of those
jobs are left out of the slow suites it lists. lane-verdicts.py, which prints a line for each of
those suites, reads the classes through it too, to name each one's job
(.github/ci-notes/ci-job-changes.md#the-changes-job-says-what-decided-each-slow-suite).
No reader works a job's class out a second way: check-ci-filters.sh refuses each job the program
leaves in no class, one whose `if:` tests two outputs or one for not 'true', and
ci-ok-report.test.sh holds the program to each shape of `if:`. This file's env carries no list of
the classes: check-ci-filters.sh refuses an env that still binds CI_OK_SELECTED_BY,
CI_OK_PULL_REQUEST_ONLY or CI_OK_ALWAYS_RUN, the lists every pull request that added a job once
edited beside every other one, and .github/scripts/ci-router-carry takes them out of a branch
made before.

## The jobs that run on every change

The jobs that run on every change: no `changes` output gates one, so ci-ok-classes.jq reads each
as always run, and ci-ok passes only when each of them succeeded — a skipped, cancelled or
absent one fails the verdict, since nothing else says the job ran. `changes` is here because
it selects every other job, `lint` because every change is linted, and `priority-conflicts`
because any change can conflict with a priority pull request
(.github/ci-notes/ci-job-priority-conflicts.md#why-a-change-that-conflicts-with-a-priority-pull-request-fails). ci-ok.sh
reads this class rather than knowing those names, and every job of ci.yaml but those CI_OK_EXEMPT
names is in exactly one of the three classes.

## The jobs outside ci-ok's accounting

The jobs outside ci-ok's accounting, each for a reason of its own. [That check](../scripts/check-ci-filters.sh) asks none of the ci-ok rules of a job named here, and refuses
one that carries the ci-ok-report step: ci-ok.sh fails a result for a job in none of its
classes. The list is a JSON array written over lines rather than one long one, and it is the one
list of ci-ok's this file keeps: a job outside the accounting is a decision, which no `if:` says.

## Why changes, pr-title, cancel-started and ci-ok run on arm64

changes, pr-title, cancel-started and ci-ok run on arm64: each runs JavaScript actions and
shell scripts over the image's own gh, jq, yq, git and coreutils, and builds or fetches no binary,
so the architecture reaches nothing they compute; at busy hours the x64 pool queues a job for
about 15 minutes where the arm64 pool starts one in seconds (INFRA-4222). priority-conflicts
runs there for the same reason: git, jq and gh are all it runs.

## What the changes job selects, and the two terms every job carries

Selects the jobs that read what this change touched. Skipped on a draft pull request, so no
test job runs; marking it ready for review starts a run that selects by the same diff.

Also skipped on a re-run attempt of a merge-group run, by a term every job of this file but
the two named for a required check — `ci-ok` and `pr-title`, each of which refuses such an
attempt in a step instead — carries:
`(github.event_name != 'merge_group' || github.run_attempt == '1')` in
a job that runs on more than one event, and `github.run_attempt == '1'` in
`cancel-started`, which runs on merge_group alone, and in `private-names`, beside its
`github.event_name == 'merge_group'`. No job may lean on this one's skip
instead: `gh run rerun --failed` leaves out a `changes` that succeeded and hands the attempt
that job's outputs again, so an `if:` testing only `needs.changes.outputs.<x> == 'true'`
would run the job again in full, and its own report step would post a failing ci-ok on the
dead group's head the moment it failed. .github/scripts/check-ci-filters.sh holds every such
job to its term. A group is tested once: the queue tests a pull request it removed again
when it is added again, and a merge-group run `cancel-started` or
.github/workflows/merge-group-removed.yaml force-cancelled tests a group the queue has thrown away, so
a passing re-run of it would put a ci-ok on a head no queue entry waits for. A re-run must
therefore test nothing and post nothing; the jobs of it that do run are `ci-ok` and
`pr-title`, neither of which can be skipped without leaving a passing required check behind,
and each concludes the failure such an attempt must get in a step instead
(.github/ci-notes/ci-job-ci-ok.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step and
.github/ci-notes/ci-job-pr-title.md#why-pr-title-refuses-a-re-run-attempt-in-a-step-of-its-own say why).

## The fast half of a split job comes back on every push

tooling_checks, pi_legion_build and envoy_infra_build select the halves of three jobs that a
pull request runs: the builds, lints, typechecks, vets and fast tests that shared a job with a
slow suite until that job was split in two
(.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue). No hold
term, only the every-job one, so they come back on every push, as envoy_go_build does
(.github/ci-notes/ci-job-envoy-go-build.md#why-envoy-gos-build-and-checks-come-back-on-every-push). The slow half
keeps the old job's id and output and takes the hold term: test, pi_legion and envoy_infra_go.
Each half runs all its steps wherever it runs, or its own output skips it, so no check of
either reads `success` for a step that did not run.

## One list for the test job's step gates

Each `*.test.sh` step of the test job, and tooling-checks' guides layout step, has a filter of its
own naming that harness and the script it tests (the guides' step, the guides), so the step runs
when either changes and skips when neither does. Each job's own filter names every one of these
lists, since a step gate decides nothing in a job that was not selected.

The steps read those filters out of one output of the changes job, `matched_filters`: the
paths filter's own `changes` output, the JSON array of every filter that matched
(`["release_push_test","test"]`, written by JSON.stringify), or `all` on a run that selects every
job, whose filter step is skipped, and on a run whose filters fell open: the fallback file
(ci-job-changes.md#the-changes-job-computes-its-filters-when-it-runs) is named from the changes job's outputs and
holds none of these filters, and the generate step's `every_filter` output, which the script
writes `true` with that file, turns the list to `all`. Without that term every step gated on the
list would be skipped on exactly the run whose filters could not be computed, which is the run
the filter engine's own harnesses must run in. A dispatch of a branch runs its filter step over
its diff with its merge base with main, so its list is that step's and it runs the harnesses its
diff reaches, as its merge group would
(.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job):
the output opens with the every-job term, `steps.scope.outputs.every_job && 'all' ||`, as every
other output does, and a `github.event_name == 'workflow_dispatch'` term there would run every
harness on every dispatch of a branch. Each of ci-job-test.yaml's two callers hands it on as one
input, `matched-filters`, and the whole of each gated step's condition is
`inputs.changes-result != 'success' || inputs.matched-filters == 'all' ||
contains(inputs.matched-filters, '"<filter>"')`, with one more `|| contains(...)` term for each
other filter whose match also runs the step (the step that fetches the computed filters runs for
either of the two harnesses that read them). The quotes make the `contains` match one whole
name of the array: `ci_tools_test` without them would match `mirror_ci_tools_test` too. Before,
each gate was an output of the changes job and a `with:` line of its calling job, about 197
bytes of ci.yaml per gate, in a file .github/scripts/check-workflow-files.sh holds under 64,000
bytes; replacing the 50 of them with this one output took 10,512 bytes out of the file, and a
gate added now costs ci.yaml nothing.

.github/scripts/check-ci-filters.sh reads a step's filter out of the `contains` as it reads one
out of an output (rules 2 and 3, both through one reader, `gated_filters`); rule 2 asks an
output of the changes job only of a filter read through one, since the list hands on every filter
that matched. It holds the shape:
rule 19 holds `matched_filters` to its one value, `all` on a run that selects every job and on a fall-open
run included, and its job to one step of id `generate` running the generation; it refuses a
gate declaring a filter named `changes`, under which the paths filter would write that filter's
verdict in place of the list, or `<another filter>_count` or `_files`, names the paths filter
writes those filters' counts and files under, and refuses a filter name JSON would escape or two names that
differ only in case, which the quoted `contains` (GitHub's ignores case) could not tell apart;
rule 23 refuses a condition naming the list that is not that whole shape (`!= ''`, a `!` before
a `contains` or a term after the last, a `contains` without the quotes, a missing `all` or
result term), a job-level
read of it, and, in a condition or in any other `${{ }}` of a job, a spelling of the changes job
or an input it does not read (`needs['changes']`, `outputs['x']`, `INPUTS.x`, `inputs['x']`,
`toJSON(inputs)`). It also refuses every other read of a value that carries every filter's
verdict - the list, `filter_verdicts`, the ci-ok payload (`toJSON(needs.changes)`, which holds
both), `toJSON(needs)` and every job's outputs through `needs.*` (but `needs.*.result`): in a
condition but the payload's `!= ''`, which asks only whether ci.yaml is the caller, and in a
`run:`, `env:` or `with:` but ci.yaml's own `with:` to a called workflow, the ci-ok report
action's `changes:` and the ci-ok job itself. A step that read one of them for a filter
(`case '${{ inputs.matched-filters }}' in *apx*)`) would be gated on a filter no rule reads. No
job is gated on the list: ci-ok reads a job as selected by the output that is `'true'`
when changes selects it (ci-ok-classes.jq), and the list is never `'true'`, so each job
keeps an output of its own.
.github/scripts/ci-router-outputs.test.sh evaluates each gated step's `if:` through the `with:`
that ci.yaml's calling job passes, as GitHub would (`ci_router_outputs.py --steps`): with each
filter matched alone, the steps that run are exactly the steps naming that filter, a dispatch of a
branch hands on its filter step's list and runs the steps it names, and every one runs on a run
that selects every job, on a fall-open run and when changes did not succeed.

## The browser suite's two outputs, one per lane

Two outputs, one for each caller of .github/workflows/dispatch-browser.yaml that ci-ok needs.
Both gates start with browser_gate in .github/scripts/ci_job_reads.py. The full gate also names
packages/envoy/internal/cipher/store/**. dispatch_browser_pr selects the dispatch-browser-pr job,
which runs the `pull-request` lane's `@pr` rows on each selected push.
When the same pull-request run selects the full lane, its output is false: the full lane runs
every one of those rows and the same embedder check, so a second invocation adds no coverage.
The condition checks the full lane's paths as well as `lane:dispatch_browser`.
With no full-lane selection, the pull-request lane still runs. ci-ok requires the selected full
lane to succeed and explains the subset's skip as coverage on this head, not work deferred to
the merge queue. If generation widens every filter to every path, a labelled pull request
selects the full lane alone.
dispatch_browser selects the dispatch-browser job, which runs the full lane, a slow suite held
back as the others are, with its own label `lane:dispatch_browser`. A job runs whole or not at
all, so the two lanes are two jobs, and their checks carry the caller's id:
`dispatch-browser-pr / shard (1)` on an ordinary pull request; `dispatch-browser / shard (1)`
when the full lane is selected, on a labelled pull request or in the merge queue.
.github/ci-notes/ci.md#what-the-lane-input-reads says what each lane runs. The third
caller, dispatch-references, runs the `references` lane behind an output and a narrower filter
of its own, and gates nothing
(.github/ci-notes/ci-job-dispatch-references.md#the-reference-rows-preview-job).
If an issue names browser checks in its `ci_check` blocks, use only one browser lane.
For `@pr` rows, use `dispatch-browser-pr / <job>` unless another check of the issue already needs the full lane.
In that case, use `dispatch-browser / <job>` for those rows and keep `lane:dispatch_browser` on.

## Which lane a job runs in: the pull request or the merge queue

A pull request's run is a fast filter: the builds, the vets, the format, typecheck and lint
checks, and the fast tests. The merge queue runs a job when the queue's own generator selects it,
on the tree the change lands as, except the three jobs that run on a pull request alone (below),
so a slow test runs once, in the queue, and main stays green. The rule that
sorts a job, read off its pull-request runs (attempt 1, every leg of the job that ran succeeded,
a job's time from its first leg's start to its last leg's end; the numbers below are
2026-11-22's):

- A job whose pull-request run takes 10 minutes or less at the 90th percentile runs on a pull
  request wherever its paths select it.
- A build, vet, format, typecheck or lint check runs on a pull request whatever its job's time,
  so a change that does not build or is not formatted fails while its author still has it.
- Every other test is a slow suite: the merge queue runs it when the queue's own generator selects
  it, and a pull request runs it only
  under its `lane:<output>` label, for a need the pull request names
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
A job whose numbers cross the line moves class by the same rule. dispatch-references is in
neither class: it is outside ci-ok, runs on a pull request alone and never in the queue, whose
full lane already runs every row of it
(.github/ci-notes/ci-job-dispatch-references.md#the-reference-rows-preview-job). dispatch-browser-pr and worker-image,
the two jobs ci-ok reads as pull request only, run on a pull request alone too, and ci-ok accepts
their skip in the queue
(.github/ci-notes/ci.md#ci-oks-classes-are-read-off-each-jobs-if).

What this accepts: a slow test that would have failed the pull request now fails first in the
queue, where the failure takes the entry out and the queue rebuilds the groups behind it. Every
build, vet, format, typecheck and lint failure, and every failure of a fast test, still comes
back on the pull request. A large pull request, where a slow failure in the queue is likeliest
and costs most, runs its slow suites once more before the queue, at the head a reviewer
approves (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).

Why a slow suite runs in the queue and not on every pull request its paths select, measured on
2026-11-27 (dispatch://INFRA-3862) over the merge groups of 2026-11-25 and 2026-11-26 (1,085 runs;
289 pull requests merged) and 420 pull-request runs whose paths verdicts ci-ok logged: a merged
pull request had 10.98 pull-request runs and 3.75 merge-group runs, rebuilds included. So every
slow suite cost fewer runner-minutes in the queue, counting the queue runs a failure threw away,
than it would on the pull request: per merged pull request, envoy-go 80 in the queue against 265,
envoy-go-race 82 against 119, dispatch-browser 101 against 567. A pull-request run that ran one
of envoy's five unit suites reached its ci-ok in 33 minutes at the median (54 at the 90th
percentile), a run of the fast jobs alone in 11 (22), and envoy-go's paths select 86% of
pull-request runs. On a model of the queue's slot-hours, moving those five suites out of it would
have raised its ceiling by about 4% once their flaky tests are fixed (17 of the 27 queue failures
they caused in those two days were of a pull request that later merged with no new commit), at
that cost in runner-minutes and verdict time, and without the queue's run of them on the combined
tree.

## How a slow suite is held back on a pull request

A slow suite (.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue)
is held back through its job's `changes` output. The merge queue runs it when the queue's own
generator, against the queue's base, selects it, and that is where its result normally comes from; a pull request runs
it only when it carries its `lane:<output>`
label (.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request). Each such output is false on a pull-request run without the label, so
the skip is one `changes` chose: ci-ok reads it as it reads any other output, and no job's `if:`
knows about the label. The run says so where a reader looks: the changes job's log names each
suite it held back and why
(.github/ci-notes/ci-job-changes.md#the-changes-job-says-what-decided-each-slow-suite), and ci-ok's notice on
the pull request's checks names them again
(.github/ci-notes/ci.md#the-paths-filters-own-verdict-for-every-filter-before-the-label-term). The label is read
from the pull request the run's own event carries, so it takes effect at the next push,
reopen or ready-for-review, not when it is added: this workflow takes no `labeled`
trigger, which would start a run that joins this workflow's concurrency group and cancels the
pull request's run in progress. Take the label off once the run it was added for passes,
since every later push would run the slow suites again, unless a `ci_check` of the issue
names one of them: then that job's own `lane:<output>` stays on, since without
it that job's own check run (`test`) concludes `skipped`, no job of the file it calls starts, and
the run the check names (`test / test`) is absent.

## A lane label turns on one slow suite on a pull request

A pull request label `lane:<output>` turns on that one slow suite. `<output>` names an output whose own expression declares its lane label. The label turns that
output on where its paths matched. The label is for a pull request that needs one slow suite's result at its head, without
running the others. The result it needs is that of a test that only that suite runs, or of a
`ci_check` naming that job; the pull request's body names that need. Each term names its own
label, so the label that turns a job on is written beside it and nowhere else, and the paths term
stays: a lane label never runs a suite its filter did not select. Between 19:40 and 21:35Z on
2026-11-26 the slow suites took 13,072 of the 24,967 pull-request runner-minutes, and on Legion's
branches 819 of 9,384 went to a suite a `ci_check` of the issue named (dispatch://INFRA-3862).

No label runs every slow suite. No output carries a `full-ci` term any more, so that label turns
on nothing on a pull request, and the two needs it
was kept for are served otherwise. A change to the Dispatch store's migrations carries, before its
approval, the `lane:<output>` label of each suite the changes job's log says the run held back
(.github/ci-notes/ci-job-changes.md#the-changes-job-says-what-decided-each-slow-suite). Whoever wants every
slow suite on a head dispatches the workflow by hand instead: `gh workflow run ci.yaml --ref
<branch>` selects by paths as a merge group does, and `-f every-job=true` runs every job
(.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job).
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
.github/scripts/ci-router-outputs.test.sh evaluates ci.yaml's own outputs
(.github/scripts/ci_router_outputs.py) and holds them to what follows. Each lane label turns on
its own output, and every other output stays as an unlabelled pull request has it, but for
dispatch_browser_pr: `lane:dispatch_browser` turns it off when the full lane's
paths match, since the full lane covers that subset. The paths term still holds under a label. A
label naming no such output, `full-ci` among them, turns on nothing.

## A large pull request runs its slow suites once, at the approved head

A pull request of 100 changed files or more, or of 10,000 changed lines (additions and
deletions) or more, runs every slow suite its paths select once before it can enter the merge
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
    browser-image.yaml's build group, keyed the same way: GitHub keeps one running and one
    pending run per group, and a third arrival cancels the pending one, whatever
    cancel-in-progress says, which would leave a failed ci-ok with nothing failed. A second call
    that does start, after a refused read, lists no job while it waits in that group, so its own
    ci-ok fails 300 s after its `lead` ended. The group keeps that call waiting rather than
    cancelling it (`cancel-in-progress` is false; only a third call would cancel it), so it starts
    once the first run ends and runs every suite again (#5347's run 45411425611: its `approval / changes` started 5 s after the
    first run's `approval / ci-ok` ended). Its failed ci-ok stays until that run has ended and its
    failed jobs are re-run (`gh run rerun <run> --failed`, which GitHub refuses with HTTP 403 while
    the run is still running); the new attempt concludes as the suites that ran did. Its `lead`'s
    warning and its hold's error say so. Keying those two groups per run on this event instead was
    weighed and not taken: browser-image.yaml is part of the browser image's build recipe
    (ci_images.py's recipe_sha256), so any edit of it rebuilds the image and moves its row, and
    following does the same work with no second run of the suites at all.
  - `approval` calls this file, through its `workflow_call` trigger, when `lead` says to run. A
    called workflow runs under its caller's event, and on pull_request_review the lane term
    of every held-back output (`github.event_name != 'pull_request' || …`) is true, so each takes its
    paths filter's verdict, as on a merge group. ci-router-outputs.test.sh holds a review run's
    outputs equal to a merge group's for the same paths verdicts. This file's own ci-ok judges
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
dispatch-browser-pr and the dispatch-references preview on a pull request, so an approval's run
skips all three, and each ran at the same head on that head's push run; worker-image runs on a
pull request alone, so an approval's run skips it as a merge group does; ci-ok's step "Refuse a
draft pull request" runs on a draft's run alone, and an approval's run is of a pull request that
is no draft, so it skips that step as a merge group does; cancel-started, ci-ok's steps "Refuse a
re-run attempt of a merge-group run" and "Hold a failing verdict until this group is the front of
the queue", and every ci-ok-report post are merge-group mechanics; ci-ok's step "Set every other
ci-ok on this head to this job's conclusion" runs on an approval's run, as on a pull request's;
and two payload reads take the pull request's values on an approval's run, where a merge group's
take the group's: browser-image.yaml's BUILT_SHA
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

## Why the tool fallback proof carries no label term

The second source of every tool install, proved by driving it: no label term, so the
proof comes back on every change that selects it. It selects the arm64 half of that
proof too, which drives the same action over the same manifest through the same helper
and so reads the same files.

## The paths filter's own verdict for every filter, before the label term

The paths filter's own verdict for every filter, before the label term (`(github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'lane:<output>'))`) rewrites
the outputs the slow suites run behind. On a pull request without that
label each of those is `false` whether its paths matched or not, so a reader of the
outputs alone cannot tell "the filter said no" from "the label is absent"; with this
beside them ci-ok's report tells the two apart and says which
(`.github/scripts/ci-ok.jq#selection`). It gates no job and needs no plumbing of its
own: `toJSON(needs.changes)` carries every output of this job, so the ci-ok job and
ci-ok-report.sh both already have it. It is the one filter step's outputs as one object.
On a run that selects every job, that step is skipped and this is `{}`, which is right - the label
holds nothing back there, and the changes job's other outputs are all 'true', but for the list of
matched filters, which is `all` there. On a dispatch of a branch the step runs and this is its
verdicts, which no label term rewrites.

## The quality report in the lint job

The quality report reads the guide checker and its tests through
`scripts/tsconfig.guide-layout.json`.
The guide layout step in `tooling-checks` still runs the tests with Bun.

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
- From 2.4.12 the diagnostic for a file over `files.maxSize` is a warning (`!`), not an info
  (`i`) (biomejs/biome#9980), which .github/scripts/check-biome-tree.sh reads
  (.github/ci-notes/ci.md#why-every-biome-step-prints-every-warning-and-error).

A change of the pin runs `biome migrate --write` and `biome format --write .` over the tree, and
names the open pull requests whose own lines the new formatter rewrites.

## The fail-open jobs, and what they buy while changes is broken

`ci-ok` condenses the results of `lint` and the callers whose conditions contain `needs.changes.result != 'success' ||`; main's ruleset requires none of their names.
When `changes` fails, those jobs still run; `lint` runs on every change anyway.
`ci-ok` still fails, so the extra runs tell us whether anything else is broken.
`typecheck` and `test` have always run when `changes` fails, and jobs that took work from `test` kept that behavior.
`step-models-chain` took no suite from `test`, but uses the same condition as `plugin-pack` with its own output; both jobs call the same workflow (#two-jobs-that-call-one-file).
If a re-run of only failed jobs leaves a newly selected job skipped, `ci-ok` fails rather than passing without testing it.
Re-run every job in that case.

## Two jobs that call one file

`.github/scripts/check-workflow-files.sh` limits each workflow to 46 unique reusable workflows, including indirect calls, below GitHub's limit of 50.
`large-pr-lanes.yaml` calls `ci.yaml` and counts one more workflow than it does, so `ci.yaml` can call at most 45.
`ci.yaml` already calls 45, so a new job must use a workflow `ci.yaml` already calls or put its steps in `ci.yaml`.
Files with exactly two callers are named in those callers' own `uses:` values.
envoy-e2e-local and envoy-refill, which build the same listener and natsd, call
ci-job-envoy-e2e-local.yaml.
Such a file holds one job per caller and takes a `job` input. Each of its jobs carries exactly
`if: inputs.job == '<its id>'`, and each caller passes `job: <its own id>`. Each job ends with the
ci-ok-report step under its own id. A call runs the one job named for its caller, and the other
reads `skipped` under it.

.github/scripts/ci_filter_coverage.py holds that shape (check_called_jobs): once a file two
ci.yaml jobs call holds a job named for any of its callers, each caller must have a job of it
named for itself, which must carry that `if:`, and must pass its own id, since a job that ran
under a second caller would read files that caller's filter is never held to, and a caller with
no job of its own there runs nothing its filter is held to.
Each new half, envoy-refill and step-models-chain names the file it shares in its own `uses:`,
and `.github/scripts/ci_job_reads.py#job_file` reads it there, so its gates find their steps
there. Each job keeps a filter of its own, and both name the shared file, so a change to it
selects both.
dispatch-browser.yaml has three callers,
dispatch-browser, dispatch-browser-pr and dispatch-references, but every job of it runs under
any of them: it takes the caller's id as `job` for its artifact names, its read of its own jobs
and its report, never to pick a job
(.github/ci-notes/ci.md#the-browser-suite-jobs-their-lanes-their-inputs-and-why-the-matrix-is-in-the-called-file).

## The harness pool

.github/scripts/harness-pool.sh runs a job's script harnesses beside each other. A job's steps
run one after another, and a shell harness of fakes mostly waits - on a fake's answer, a poll, a
deadline - so as steps they kept the runner's other cores idle: on green pull-request jobs of
2026-11-22, before the test job and envoy-go-checks lost their builds, lints and typechecks to
tooling-checks and envoy-go-build, envoy-go-checks' harness steps were 944 s of its 1,292 s
median (n=724) and the test job's 366 s of its 638 s (n=416). Each harness makes its own
temporary directory (mktemp); the pool gives it none. Before the pool was written,
envoy-go-checks' 19 harnesses of the time were run at once on a dev box, each with its own
TMPDIR, and all passed but dev-stack.test.sh, which fails alone there too (its fakes use `$$` as
a port, and that box's process ids pass 65535).

Each harness step keeps its name, its `if:` and its working directory, and runs
`harness-pool.sh start <name> <command>`, which queues the command and returns: the step's
result says only that its harness was queued. The harnesses start in the order queued, no more
at once than the runner has processors (nproc), each in a session of its own with its standard
input from /dev/null, its output in a log of its own, SIGINT and SIGQUIT at their defaults (a
command started with `&` by a shell without job control starts with both ignored, which would
make a harness's own INT traps do nothing), and the runner's per-step files (GITHUB_STEP_SUMMARY,
GITHUB_OUTPUT, GITHUB_ENV, GITHUB_PATH, GITHUB_STATE) pointed at files of its own entry, since
the step that queued it has ended. The job's step "Wait for the script harnesses and judge
them" waits for the last of them and is their verdict: it prints each one's log in a group of
its own headed by its exit status, wall seconds, CPU seconds and seconds waiting for a slot,
fails with an `::error` naming each that failed, and writes the same table to the job summary.
It runs after a failed step too (`!cancelled()`), so a harness queued before the failure is
still judged. A cancel or the job's timeout during the wait signals it: the step `exec`s it, and
the runner signals a running step only when its condition no longer holds (on a cancel or the
job's timeout), which with `always()` it would always hold; on its own shutdown and on a step's
own timeout, whatever its condition. The runner sends an INT first when it cancels a step, when
the step times out and when the runner itself shuts down (actions/runner's ProcessInvoker,
CancelAndKillProcessTree). An INT stops the wait: it names each harness still running with its
log so far and exits 1. A TERM that reaches the wait while it still waits ends it at once, with
status 143 and no report, as a TERM ends the shell of a plain step; once the report has begun,
the wait ignores INT and TERM. The runner records no exit status for a step it stopped itself,
so .github/scripts/runner-shutdown.sh can read a shutdown, during the wait as during any step,
only where a TERM from outside the runner ended the step before the runner cancelled it. A wait
that trapped that TERM would report and exit 1, and the shutdown of a job whose suites the pool
runs would read as a failure of the change. A job cancelled before the wait began runs "Name the
script harnesses a cancelled job left" (`wait --now`, which exits 1) instead. A recorder killed
before its harness ended is a failure, and the pool ends that harness's session before its slot
goes to another. `start
--minutes <n>` bounds one harness as a step's timeout-minutes did and hands it
HARNESS_POOL_DEADLINE_MS. The runner ends a step's leftover processes only at the job's end, so
a harness outlives the step that queued it and the job's timeout-minutes still bounds it.

A harness belongs in the pool when nothing else in the job writes what it reads and it reads
nothing of its parents. Each job that queues shell harnesses (envoy-go-checks, envoy-session-stall and test)
also keeps a record of when each line of each harness's log was written.
GitHub stamps a job's log by the line, and a pooled harness's log reaches GitHub only
when the wait prints it at the end, so the job's log says when the wait printed each line and
nothing about when the harness wrote it: every shell row of the weekly test inventory had no
seconds for that reason. The pool starts .github/scripts/harness_line_times.py beside each
harness, on that harness's log, and it writes `<epoch seconds with microseconds>\t<the line's
bytes>` per line to the entry's `.lines`. A line's time is after its write and normally within
one poll of it, 50 ms; the sleep between polls is a least time, not a most, so a loaded runner
can make it later. The harness starts only once that stamper is reading, and a stamper not
reading two seconds after its harness's slot is granted is killed, so no line carries the time
of a late first read. When the harness ends the recorder gives up its slot (`<entry>.ended`)
before it drains the stamper, so a queued harness never waits on the record. The stamper then
reads the log out, compares what it stamped with the log itself hash for hash, and writes the
bytes it read; the recorder writes the log's own size beside it, and the wait drops that size
where the log has grown since (a process the harness left behind), so a reader can tell a whole
record from a part. The step "Upload the harness case
times" (.github/actions/harness-times-upload, `if: always()`) keeps those files, with each
entry's name, start, exact end (`.ended`), seconds, status and bound and the wait's count of what it judged, as the
artifact `harness-times-<the job's check
run id>` for 90 days, and .github/scripts/harness_case_times.py reads one run's cases out of
them (docs/testing.md#when-each-shell-harness-ran-its-cases). The record decides nothing: the
stamper reads the log and never the harness, every file the record needs is written so that a
failure to write it cannot end the recorder, the harness runs in a subshell of its own whose
`times` is the harness's CPU alone (`?` where that cannot be read, never 0), and a stamper that
fails leaves an incomplete record, which the reader reports as UNKNOWN, and its error output in
the entry's recorder log, which the wait prints in the harness's group. The upload step has
`continue-on-error: true` in each of those jobs: an upload that fails is a red mark on that step,
the job and its ci-ok report keep the harnesses' verdict, and the reader's UNKNOWN
for a job with no artifact covers the lost record. The one thing the
pool changes for a harness is PYTHONUNBUFFERED=1, so that a Python program's lines reach the log
when it prints them rather than when it ends and carry their own times.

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

## The browser suite jobs: their lanes, their inputs, and why the matrix is in the called file

Every browser row of the Dispatch suite, which .github/workflows/dispatch-browser.yaml
holds: the binaries job that builds the Go commands the lanes run, the dashboard job that
builds the SPA they serve, the shard legs, the three
`-alone` projects a machine each, the two-process job, the fake-embedder job that runs on the
pull-request and full lanes, the containerised visual review, and the merge job that joins the
shard and alone reports into one and posts its caller's ci-ok report. Three jobs of this file
call it.

Two lanes, and which run pays for which. dispatch-browser-pr runs `pull-request` on an ordinary
pull request, over the `@pr` rows (.github/ci-notes/ci.md#what-the-lane-input-reads). Such a run
proves those rows and no more - it is not the run that proves the suite before main.
dispatch-browser runs `full` - every project, the three `-alone` ones, the two-process job and
the visual review - in the merge group, on a workflow_dispatch and on a pull request carrying
`lane:dispatch_browser`, replacing the subset. The merge group also runs the whole
suite before it lands, and the nightly
(.github/workflows/dispatch-browser-nightly.yaml, which calls the same file with the full
lane, from main, under the job id dispatch-browser) runs it again on main's tip. A third lane,
`references`, is dispatch-references', a preview of the reference rows on a pull request that
gates nothing
(.github/ci-notes/ci-job-dispatch-references.md#the-reference-rows-preview-job).

Two inputs, each a literal of its caller's. `lane` decides the projects each job of the called
workflow runs, so nothing here chooses them a second time; it picks no browser to install any
more: the shard and alone jobs run in the image this repository builds, which carries all three
engines (dispatch://INFRA-1443), and the two-process job installs Chromium whatever the lane.
`job` is the caller's own id. GitHub names each job of a called workflow `<caller> / <job>`, and
`<outer> / <caller> / <job>` where the caller is itself in a called workflow, as ci.yaml is under
`.github/workflows/large-pr-lanes.yaml#approval`. An ordinary pull request's browser checks are
`dispatch-browser-pr / shard (1)` and the like. Under `lane:dispatch_browser`, the
full lane supplies `dispatch-browser / shard (1)` instead. An approval-time run's checks are
`approval / dispatch-browser / shard (1)`. A `ci_check` naming `dispatch-browser / merge`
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
dispatch-browser and dispatch-browser-pr each declare the same three, and dispatch-references
two of them
(.github/ci-notes/ci-job-dispatch-references.md#the-reference-rows-preview-job).
`contents: read` is every job of dispatch-browser.yaml's checkout; `actions: read` is the
merge job's `gh api .../actions/runs/<id>/jobs` read of this run's jobs, and `checks: write`
that job's last step, the ci-ok report.

## What the lane input reads

`.github/workflows/dispatch-browser.yaml#lane`, which each of its three callers here passes as a literal:
dispatch-browser-pr `pull-request`, which runs chromium, iphone, stub and stub-phone over the
`@pr` rows; dispatch-browser `full`, which runs every project, the three `-alone` ones,
the two-process job and the visual review over every row, and dispatch-references
`references`, which runs Chromium over the reference rows' spec files
(.github/ci-notes/ci-job-dispatch-references.md#the-reference-rows-preview-job).
Which lane a run gets is which caller runs: dispatch-browser-pr and dispatch-references on a
pull request alone, and dispatch-browser wherever its `dispatch_browser` output is true, which
a pull request gets only under `lane:dispatch_browser`
(.github/ci-notes/ci.md#the-browser-suites-two-outputs-one-per-lane). On the pull-request lane
the alone, multiprocess and visual jobs of the called file are skipped by their own `if:`, as
jobs of a lane it does not run, and on the references lane those three and the embedder job.
No other job of this file passes a lane: a job runs all its steps wherever it runs, and a job
that held a slow suite beside steps a pull request runs is two jobs now
(.github/ci-notes/ci.md#the-fast-half-of-a-split-job-comes-back-on-every-push).

## Why envoy's Go tests run in legs

A go test step lasts as long as its longest package, or as its packages' sum over the runner's
four cores when that is longer. envoy-go's unit step ran the module's 211 plain packages in one go
test: about 4,050 s of package time over four slots, 1,113 s at the median of ten green merge
groups on 2026-11-25 (14:00Z-17:15Z), after the job's other steps had spent about 8 minutes, so
envoy-go took 28.4-31.6 minutes there. In the eight green merge groups of 19:36Z-21:15Z that ran
it, envoy-go was 31.2-32.3 minutes and the slowest job of each, and those groups took 36.0-42.4
minutes where the four without it took 7.3-14.9, set by daemon-go-race's first leg. envoy-go-race
took 19.5-21.5 minutes, its one step ending with cmd/listener under the detector.

So each step runs in legs, one job per leg, all at the same time, each over the packages
`.github/go-legs.yaml` lists for it under packages/envoy, longest first, by area, so that a change
to one area's code can run that area's legs:

- envoy-go's unit step, through `packages/envoy/scripts/database-skips.sh --count-table`, in five
  legs: the broker's command cmd/cipherd with the writer hold's client and the NATS auth service,
  the rest of the broker, Dispatch's commands and lighter packages, Dispatch's heavier packages,
  and the rest of the module. The step kept go test's four `-p` slots: a leg is slot-bound as the
  one step was, so more slots on one runner would add load where more runners add none.
- envoy-go's other steps, which ran one after another before the unit step and after it, each on a
  runner of its own beside the legs: envoy-go-alone, the rows that a load on the runner can fail;
  envoy-go-race-impossible, the rest of the plain run the race build cannot make (the bus's
  allocation count, the priorities read's four tests over its corpus of production's counts, the
  API's two counts of the work of the walks of the list of terms and its 1 MB bound on the read
  route's judgment, and the documents package's memory bounds, render storms, upload past the
  decode cap and settlement past ygo's default queue), the four (`PG_STAT_STATEMENTS_TESTS`) on a
  second Postgres that preloads pg_stat_statements, started by the job on port 5433 for them;
  envoy-go-skips, the skip counter's own test, the store-form count and the two vets; and
  envoy-go-natslive, the container-backed matrix, the integration suite and the callout check.
- envoy-go-race's step in six legs: the listener's tests in two, a group each
  (`.github/go-legs/packages/envoy/cmd/listener.yaml`, written by `.github/scripts/go_legs_groups.py`
  as the daemon's are), the bus with the registry store, the session cache, kvwatch, the NATS
  credentials and the test NATS servers, Dispatch's delivery with the NATS auth service and the
  sign-in code flow, and the
  Dispatch store's tests in two more, a group each
  (`.github/go-legs/packages/envoy/internal/dispatch/store.yaml`), the last of which also runs the
  forced-order steps.

envoy-go-alone runs the rows whose assertion is a bound on how long something takes, on a runner
nothing else loads, since beside a leg's other packages such a row measures the load as much as the
product. Two kinds, each built from a list in `.github/scripts/ci_job_reads.py`, which the steps'
texts and the legs' `-skip` are both built from:

- the unit packages' rows whose bound, measured from the test's own clock, is under twice its
  slowest reading (`UNIT_ALONE_TESTS`, forty-five tests in twelve packages, by the rule of
  dispatch://INFRA-1075 that #2733 applied over its paired runs), one package and one test at a
  time (`-parallel 1`); the legs skip each by its name, which `hold_unit_alone_tests` holds to one
  package of the module. Each line of the step "Test the rows whose bound is on time, alone" is
  its package's own `-run`, built from that list, so a row added there and missing from the step
  fails the ci-filters job naming the step;
- the rows of the plain run the race build cannot make that a load on the runner can fail
  (`RACE_IMPOSSIBLE_ALONE_*`): every xid window test, which judges the statement-free gaps of a
  window against a bound; the xid rig's own tests, which read the thread clocks those gaps come
  from; the API's 200 ms bound on the issue list; and the auth service's restart storm, whose five
  hundred connections must all be admitted within the callout's deadline. The documents package's
  line runs under Go's cleanup detector and with `-v`, as its line in envoy-go-race-impossible
  does, and each line's `-run` is derived from the race lane's packages and their files'
  `//go:build !race` and `raceEnabled`, as that step's are.

It pulls no test image ([below](ci-job-envoy-go.md#why-envoy-go-alone-pulls-no-test-image)).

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

The rules the legs keep are the daemon's
([ci-job-daemon-go.md](ci-job-daemon-go.md#why-the-daemons-tests-run-in-legs)): each package
runs once, in one leg, which `.github/scripts/go_legs.py` holds against `go list ./...` in each leg;
a package the file names in no place runs in the last leg of the job `unlisted` names (here
envoy-go, whose leg 5 is the rest of the module), with a warning in every leg, since envoy-go is
held back on a pull request and a package added with no line would otherwise pass the pull
request and fail every leg of both jobs in the merge group; the gate's Run for the plain legs is
built from the module's `go list ./...` rather than from the file
(`.github/scripts/ci_job_reads.py#leg_run_packages`), so a change to only such a package's test
files still starts envoy-go; a package added under one of the race lane's trees
(`internal/dispatch/delivery`, `internal/dispatch/store`, `internal/kvwatch`) with no race leg
line would run in leg 5 without the race detector that `./<tree>/...` gave it on main, so
`.github/scripts/ci_job_reads.py#hold_envoy_legs` refuses it as that file is imported: the
ci-filters job fails naming it, and the changes job's generation falls open and selects every
job, which the lint job fails on without naming the package; each leg runs in its step's mode;
ci-ok reads the legs through ci.yaml's envoy-go and envoy-go-race
([below](#a-job-split-into-legs-is-judged-through-its-caller)); and the legs are rebalanced from
their own times. Two more are envoy's own:

- **The NATS auth service runs in two jobs, once in each.** Its hold rows read the broker's hold row
  from Postgres and skip without it, and only database-skips.sh counts skips, so a plain unit leg
  runs it for that count beside its race leg. `go-legs.yaml` names it under `twice`, and go_legs.py
  holds a package `twice` names to exactly two places, a leg of each of two jobs.
- **Every package of the counter's table is counted in some leg.** `--count-table` counts the skips
  of the table's packages among a leg's, and a leg with none of them prints `database_skips=NONE`
  rather than a zero. `.github/scripts/ci_job_reads.py#hold_envoy_legs` holds the entry: its job
  keys, the race legs to the race lane's envoy-go-race packages, `twice` to the race packages the
  table holds, and `elsewhere` to the packages other jobs' steps are built to run
  (envoy-go-race-api's and envoy-go-race-docs', envoy-go-natslive's integration suite, the text checks
  and envoy-go-build's). check-ci-filters.test.sh holds those refusals.

What it costs: each job repeats its setup, about 80 s for a unit leg and 65 s for a race leg, so
the legs use more runner minutes than the two jobs did. envoy-go-race-impossible installs
gotestsum, and envoy-go-skips installs gotestsum and jj. Neither installs Bun or sets a
testcontainers variable. Neither pulls a test image other than the Postgres service's image, which
envoy-go-race-impossible also runs as its second Postgres.
Standard runners on this public repository bill no money; the cost is runner concurrency.

## A job split into legs is judged through its caller

ci-ok needs the ci.yaml job that calls a legs file (daemon-go, envoy-go, envoy-go-race,
envoy-go-race-api, envoy-go-race-docs), and GitHub makes that caller's result out of every job of
the called file: a job that failed fails it, and a cancelled one fails it too. A job that its own
`if:` skipped fails nothing, so no job of those files carries an `if:` of its own: each runs
whenever the call runs. ci-ok.sh then fails a selected caller that did not succeed, and
`.github/scripts/runner-shutdown.sh` reads the legs' own check runs, under the caller's name,
for a runner the platform shut down.

No job of those files waits for the legs only to restate their result: no ruleset requires a
check-run name of the legs' callers (main's requires `ci-ok` and `pr-title`), and such a job
waits for a runner of its own on the run's critical path. `.github/scripts/ci-ok.test.sh` holds
each caller to this shape: ci-ok needs it, and its file holds no job of its id and no job with an
`if:`. It also hands ci-ok.sh each caller's result as GitHub would make it: a failed caller fails
ci-ok and names it, a failed caller whose leg the platform killed reads as a runner shutdown, and
a caller that succeeded passes.

## The envoy module's own workspace

packages/envoy has a go.work of its own (`use .`), so every go command run there selects the
versions packages/envoy/go.mod alone selects. Those commands include each of
ci-job-envoy-go.yaml's legs, the issue pods' checks, the release builds of envoy-listener and
agent-secrets (.github/workflows/release-envoy-listener.yaml) and the worker image's
agent-secrets build and the license notices of the modules it links, which both run in
packages/envoy (packages/daemon/docker/worker.Dockerfile's go and go-notices stages). The
server image builds at those versions too: packages/envoy/docker/Dockerfile copies
packages/envoy, its go.work with it, and no root go.work. So packages/envoy/go.mod alone decides the
versions of every binary built in packages/envoy. The root go.work decides only the versions of the
daemon's builds. A bump in packages/daemon/go.mod therefore changes nothing that a binary built in
packages/envoy links. Envoy has no reason to follow such a bump. When envoy-listener and
agent-secrets left the root workspace, packages/envoy/go.mod took each module that a package of
packages/envoy links at the version the root go.work selected for it then. The one exception is
github.com/gorilla/websocket, which stays at the version the pinned ygo fork requires. In the root
go.work the daemon's requirements (k8s.io/client-go) raise it past the version the fork's closing
handshake works with. So neither binary links a lower version of any other module than it linked
in the root workspace. packages/envoy/go.work.sum holds every checksum a download in this workspace
needs, and .github/scripts/check-go-work-sum.sh checks it as it checks the root's. packages/daemon
builds in the root go.work, which binds packages/envoy for it. An envoy test that fails at envoy's
own versions is fixed by raising the module it fails on in packages/envoy/go.mod, never by a return
to the root workspace.

## The CPU time of each envoy-go test binary

The CI filter engine refuses an env name outside `ENV_ALLOWED` around a go command it reduces or a step an exact entry pins, GOFLAGS among them, since most of its values change what go compiles or which tests run.
It takes this one value (`.github/scripts/ci_filter_coverage.py#GO_CPU_GOFLAGS`): with `-exec` go compiles the same files, and the wrapper hands the test binary its arguments unchanged, so the same tests run, which `.github/scripts/go-cpu.test.sh` holds the wrapper to.
It takes the value only whole, and only in a workflow's or a job's `env:`.
It takes it only for the steps of a ci.yaml job whose gate reads the wrapper, so that a change to the wrapper selects the job it runs in.
The grant is the job's, not the file's.
`.github/workflows/ci.yaml` holds the envoy-go job beside every other job, and a file that two jobs call runs its steps for each of them.
In such a file, the value is refused for the steps of each job whose gate does not read the wrapper.
Another `-exec`, the value beside another entry and the value in a step's `env:` are refused.

## The envoy-infra module, its own workspace and its live tests

The envoy-infra Pulumi plugin's module (packages/envoy/infra). It is not in the root go.work:
its own go.work binds it and packages/envoy, so Pulumi's requirements never move the versions
the Envoy binaries and the daemon build with, and every go command of ci-job-envoy-infra-go.yaml runs in that
workspace. Two jobs call that file
(.github/ci-notes/ci.md#two-jobs-that-call-one-file).
envoy-infra-go runs the natslive files against real
nats-server and Postgres, on testnats.Image, testnats.HubImage and testpg.Image, pulled first
for the reason .github/actions/pull-test-images gives: a slow suite (14.0 minutes at the 90th
percentile as the one job it was), held back behind its `envoy_infra_go` output
(.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request). That step runs only
the tests the tag adds, one call per package: envoy-infra-build's "Unit test envoy-infra" step
runs every untagged test of core, seed and gcp, so each call takes its -run from
.github/scripts/go-tagged-tests.sh, which reads the names off the source at run time, and
the TAG_RUNS entry of .github/ci-gates/envoy-infra-go.py holds envoy-infra-build's filter to every
file the natslive step reads, so a change that starts the tagged run starts the untagged one with
it. The step runs
packages/envoy/infra/scripts/natslive.sh with those three packages as its arguments, and it runs
them at once: each waits on real servers rather than computing (core 0.44 of one core, gcp 0.66
of one, of the runner's four), so in series they took 239, 1 and 400 seconds with three cores
idle (run 45950904157, job 140346269806), and together the step took 291 (run 45994063273, job
140489290342, whose packages were 256, 2.5 and 268 seconds). Every
pattern is read before any run starts, so a refused list fails the step with no run to orphan;
each run's output is printed whole under its own heading as that run ends, and the script fails
naming each package that failed. Each go test's -timeout is 25m, which fires before the runner
cancels this job at its 32 minutes, so a hung test prints the dump that names it. A script and
not a run: block, because what a script runs cannot be read line by line: one reading of it is
pinned by its SHA-256 in audited_scripts.AUDITED_SCRIPTS, as envoy-infra-build's race-unit.sh is,
and both go-test-step-expansion.py and check-ci-filters.sh's TAG_RUNS rule read the step through
that one reading. The gcp natslive tests pull no image: they install helm,
nats-server, the config reloader and the exporter with go install, at the versions the clustered
hub runs, and render the bundled chart from the path in the hub's registration.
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
envoy-go runs none of these packages plain any more (INFRA-1408) but the NATS auth service,
whose skips its unit legs count, and the test NATS servers, whose untagged run envoy-go-natslive's
natslive step takes its -run from (`.github/go-legs.yaml#twice` and
`.github/scripts/ci_job_reads.py#ENVOY_RACE_AND_PLAIN`): its unit legs leave out every other
package the lane runs, each package under a tree's directory among them, since
`.github/scripts/ci_job_reads.py#hold_envoy_legs` refuses a package added under a tree that no
race leg lists (`unlisted` would otherwise run it plain); and the one other plain run it keeps
of them is the step named "Test what the race build cannot run at all or at full size"
(envoy-go-race-impossible) and, for the rows that a load on the runner can fail, the step "Test
the xid window rows, the API's issue-list bound and the auth service's storm, alone"
(envoy-go-alone), which run the handful of assertions the detector makes impossible or shrinks
and nothing else.

The lane is three jobs: envoy-go-race (delivery, the Dispatch store, the bus, the listener,
the registry store, the session cache, kvwatch, natscred, the NATS auth service, the sign-in
code flow and the test NATS servers), envoy-go-race-api and envoy-go-race-docs, whose notes,
.github/ci-notes/ci-job-envoy-go-race-docs.md#why-the-document-service-runs-alone-under-the-race-detector,
say why the document service runs alone.

pmdoc is not in this lane: its tests run plain only, in envoy-go's unit-test step
(INFRA-1408). It sat here because LEGION-571's flakes - pmdoc's own under -race and load, not
a race in production code - cost three review rounds when nothing ran the package under -race
before a PR claimed it. Its product code is still race-instrumented wherever a race job
compiles it, since envoy-go-race-docs imports pmdoc; what went is the second, race-built run
of pmdoc's own tests.

No job of this lane installs Bun. pmdoc's Go tests read committed fixtures without Bun; the
fixture check and the differential that uses the browser editor run in envoy-go-build.
The delivery, bus, natscred and auth service tests run NATS in the test process
(internal/testnats), so no job here needs a container runtime of its own.

## Why the envoy lanes with a database restore go-envoy-test

dispatch-memory and dispatch-multiprocess restore go-envoy-test and save nothing, as the
two-builds jobs and envoy-go-claim-model do; envoy-go-race and envoy-go-race-api restored it too
until go-envoy-race, which holds the same modules, the ceiling program's objects and their race
objects, took its place for them (.github/ci-notes/ci-caches.md#the-envoy-race-lanes-family). Until they did, they
restored no cache at all, so their first go command, the ceiling step's
`go run ./internal/dispatch/store/cmd/connections`, downloaded 17 modules and compiled the store
from nothing: a median of 19 to 20 s of the step in each (16 to 23 s), against 1 s in envoy-go,
which restores the entry (20 green merge groups of 2026-11-25, 18:43Z to 22:37Z). The tests
after it downloaded more: 66 modules in dispatch-memory's memory step, which then compiled for
44 s before its first test ran (job 139546656768), and 101 in envoy-go-race's race step (job
139546656393). Each push to main fills the entry with the test binary of every package of the
envoy module, so it holds every module those steps download and the plain objects of every
package they build. The two plain jobs build cmd/dispatch's tests under `-tags memory` and
`-tags multiprocess`, so they reuse the entry's modules and the objects of the packages the tag
leaves as they are; the two race jobs reused its modules, and the ceiling step's plain `go run`,
since a `-race` build compiles every package again, which go-envoy-race now gives them. The
restore costs the entry's download: 17 to 21 s in envoy-go on the same arm64 runner (12 jobs of
that window, before #5600 took the module zips out of the entry, 676 MiB at 2026-11-26T02:56Z).
envoy-session-stall restores go-envoy, 192 MiB in 1 to 4 s, after which its ceiling step
downloaded 9 modules and its tests 2 and none, fewer seconds than go-envoy-test's larger download
would add, so it keeps go-envoy; envoy-go-race-docs, which kept go-envoy for the same reason,
restores go-envoy-race now.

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

So on such a run the `ci-ok` job is named `ci-ok (dispatch)`, and the reconcile step, "Set every
other ci-ok on this head to this job's conclusion", is skipped, since every ci-ok that step could
set is the pull request's or the queue's. GitHub evaluates a job's name only when the job runs.
ci-ok runs on every event, so it is `ci-ok` on every run but a dispatch off main, and GitHub
evaluates its name when the job is queued, after its needs: on scratch run 44872165102 the queued
check run 136750697832 was already named ci-ok. pr-title runs on every run but a draft's, and is
named `pr-title (dispatch)` on a dispatch, main's included, `pr-title (schedule)` on a scheduled
run (#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip) and pr-title on every other
run. A draft's run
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
pr-title is that its name is an expression at all. check-ci-filters.sh holds the job to that one
`if:` (ci_filter_coverage.py's PR_TITLE_IF).

Which dispatch is of main is read by a shell test, not by an expression. GitHub's expression
`==` and `!=` ignore case, so `github.ref != 'refs/heads/main'` is false for the branches
refs/heads/Main and refs/heads/MAIN, which git accepts (`git check-ref-format` passes both),
and `github.ref_name != 'main'` is false for those and for a tag named main too: a dispatch of
any of them would report ci-ok and run the reconcile step. The changes job's step "Read whether
this run's ref is exactly refs/heads/main" runs `[ "$GITHUB_REF" = refs/heads/main ]`, whose `=`
is case-sensitive, and writes is_main=true for exactly that ref and is_main=false for every
other; the job hands it on as the output `ref_is_main`. ci-ok's name is `${{ github.event_name ==
'workflow_dispatch' && needs.changes.outputs.ref_is_main != 'true' && 'ci-ok (dispatch)' ||
'ci-ok' }}` and the reconcile step's if: is `${{ always() && (github.event_name !=
'workflow_dispatch' || needs.changes.outputs.ref_is_main == 'true') }}`. The comparisons left
are of a fixed event name and of the string the step wrote, which case cannot change. A dispatch
whose changes job failed or was cancelled wrote no output, and reads as a dispatch of another
ref: it is named `ci-ok (dispatch)` and skips the reconcile step, main's included. Evaluated with
GitHub's expression library (@actions/expressions 0.3.61) and the step run by bash for each ref
(2026-11-21): the expression form read Main, MAIN and Main with changes failed as main, and the
shell form reads only exactly refs/heads/main as main.

The dispatched run still reaches its verdict and shows it on the head under its own name, so a
reader by name finds one ci-ok and one pr-title on a pull request's head, and they are the pull
request's own. Only a pull request's run and a merge group's, which the ruleset and the queue
read, and a run on main report ci-ok, and only the first two report pr-title: a run on main posts
its verdict on main's tip, which is no pull request's head and where a person reading that commit
looks for it. The name is chosen by the event and the ref of the run alone, so no run has to read
whether another run exists, and nothing races. check-ci-filters.sh holds both jobs to their one
`name:` (ci_filter_coverage.py's DISPATCH_NAMES), the reconcile step to its one `if:`
(RECONCILE_IF), the changes job to the output and the exact step (REF_OUTPUT, REF_STEP_RUN), and
every other job to a name that can evaluate to neither check.

## A cache restore comes before every step that can write a path it names

In a job that restores a cache entry (actions/cache/restore, or the restore half of actions/cache),
the restore runs before every step that can write a path the restore names. For the Go module
cache, `~/go/pkg/mod`, that is every step that can run a go command: a `go` line of the step's own,
a script that runs one, or a test that starts one. A lookup (`lookup-only: true`) extracts nothing
and is not held to it. Each restore step carries a `# why:` line naming this section: those of ci.yaml's job workflows,
ci-caches.yaml, dispatch-browser.yaml, docs-site.yaml, dispatch-browser-nightly.yaml and
release.yaml, and those of the architecture-note and spec-file actions. The restores of
release-envoy-infra.yaml and release-envoy-listener.yaml (one restore step and three setup-go
caches) follow the rule and carry no line, since each of those files names itself in its
`on.push.paths`, so an edit of either starts that release workflow on main.

Go leaves a module it extracts read-only: its files 0444, its directories 0555. The restore's tar
(`/usr/bin/tar -xf <entry> -P -C $GITHUB_WORKSPACE --use-compress-program unzstd`, GNU tar 1.35)
can neither replace nor add a file in such a directory. It logs `Cannot open: File exists` for each
file the earlier step left, extracts every other file of the entry, and exits 2, and
actions/cache/restore v6.1.0 then reports the whole restore as failed (`Failed to restore:
"/usr/bin/tar" failed with error: The process '/usr/bin/tar' failed with exit code 2`) and as a miss
(`Cache not found for input keys`). `~/.cache/go-build` is writable, so tar replaces what an earlier step wrote
there without a line in the log: that order is a cost to the earlier step only, and nothing shows
it.

So the instrument is the restore's own log: a `Cannot open: File exists` line in a job's restore
means a step before it wrote the module cache. Read on 2026-11-24 over the 22 jobs with a restore of
run 45317043698 (ci.yaml dispatched, every job selected) and the jobs of ci-caches.yaml run
45323050174, lint's go-notices restore was the only one with such a line. A reading of every step
before every restore of every workflow file, and of the scripts, actions and test files those steps
run, found one other step that writes a path its restore names, in the envoy fill below. No job restores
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

