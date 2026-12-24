# Notes for the Dispatch browser suite workflow

The derivations and the history of `.github/workflows/dispatch-browser.yaml`, which points into
this file. Each `# why:` line of that workflow names the section below that holds the derivation
or the record its step, its job or its key rests on, and the sections stand in the order their
comment blocks stood in the workflow file. A budget's own arithmetic stays beside the budget, in
the workflow file, where the comment that derived it held one.
In the text moved here, "this file" and "this workflow" refer to the workflow,
`.github/workflows/dispatch-browser.yaml`, and "this file's head" to its head comment, which is the
first sections below.

## The suite, its lane and the budget rule every job follows

Every job of the Dispatch suite's full browser lane is in one place.
.github/workflows/dispatch-browser-nightly.yaml calls it on main's tip every night, under the job
id dispatch-browser, which it passes as `job`: GitHub puts it before every job name of this file
(`dispatch-browser / shard (1)`), and it starts every artifact name.
A dispatch of the nightly on any ref but main runs its re-record job alone: its `main-only` job holds the lane to main, and compares the ref in the shell, since an expression compares strings without regard to case.
A branch runs the suite's Bazel targets with one job of ci.yaml instead, `gh workflow run ci.yaml --ref <branch> -f job=test-browser`, and `-f job=test-x86_64` for the targets that run Playwright on the host; neither runs this file's merge and flake-rate jobs.
So a change to this file runs here only once it is on main.
The nightly's concurrency group holds the event and the ref, and a dispatch's also its run id, so no dispatch takes the pending place of a scheduled run or of another dispatch; the two crons share the scheduled group.
A ref in that group cannot keep main's dispatches together, since GitHub compares strings, in an expression and in a group name, without regard to case, so a dispatch of a branch named `Main` would join them.
The dispatch-browser job, which runs only where main-only's shell compare found exactly main, holds a group of its own, `dispatch-browser-nightly-full-lane-<event>`: a second dispatch of main waits for the first one's full lane, and the scheduled lane never shares a group with a dispatch's.
ci.yaml calls this file no longer. Its test legs run the same Bazel targets, each where the
graph places it: the shard, alone and layout targets, tagged `browser`, in the `test-browser`
legs, and the two-process, verified GitHub, two-process witness, embedder, visual and
cross-build targets, which run Playwright on the host, tagged `x86_64`, in the `test-x86_64` legs
([graph selection](ci-job-targets.md#graph-selection-and-partitioning)); ci-ok's browser row
accounting reads the browser-class targets' rows ([the verdict](ci-job-targets.md#the-selection-and-the-verdict)).
The jobs take their dashboard and Go programs from Bazel's build outputs.
The rows run on the shards, the three `-alone` projects, the `chromium-bus` project, the
`chromium-layout` project ([the layout job](#layout-job)), and the two-process, verified GitHub,
two-process witness, fake-embedder and visual jobs.
The merge job combines the reports from the shard, alone and layout legs and publishes the run's
flake rate.

One lane, the full one: every parallel project, the three `-alone` ones, `chromium-bus`, `chromium-layout`, the
two-process job, the verified GitHub job, the two-process witness job ([its section](#two-process-witness-job)), the
visual review and the embedder job, over every row, the ask card's among them.

The parallel projects' rows run as spec groups. Each group is one Bazel test target,
`e2e_full_shard_<n>` (packages/dispatch/BUILD.bazel), that
declares its specs, their import closure and the fixtures they open, so a change to one spec
reaches its group's target and no other. A build action computes each group's closure from
the harness's modules in the tree being built (`:e2e_<id>_closure` over `:e2e_closure_srcs`,
`packages/dispatch/e2e/import-closure.bzl`), so no checked-in file lists it. A file that is no
module and that `e2e/browser-reads.bzl` does not list (an acceptance inventory, a shell script, a
helper under `e2e/__tests__/`) is no input of any closure. A file that `e2e/browser-reads.bzl`
lists is an input of every group's closure action, except `e2e/shard-weights.json`, which only the
split groups take; a group whose modules do not read the file writes the same directory and keeps
its key. A change to a module runs every group's action again, and a pull request's selection
(bazel-diff) reaches every group's target, since both hash inputs and not outputs; a group whose
directory comes out the same keeps its key, so its result comes from the cache wherever an earlier
run stored one for those inputs. The real-stack groups are the lists of
`packages/dispatch/browser-groups.bzl`, packed by each spec's measured full-lane time so each group
runs about six minutes of tests; a spec those lists do not name joins the group its path hashes
to, so a pull request that adds a spec changes one group and edits no list of them. A group added
at the end changes the number the hash is taken modulo, and so the group of every spec placed by
its hash: a change that adds one names each such spec in the group it ran in first. The files no
group holds are `e2e/browser-step-specs.bzl`'s, which the step targets run; `e2e/__tests__/full-lane.test.ts`
holds the groups' union to the files the full lane's projects select. The stub specs, the
layout rows among them, are one group, which serves the web build and starts no server; a
real-stack group starts its own file store, database and servers. The concurrent-edit witness,
the lane's longest spec, runs in two parts (Playwright's `--shard`). A group target that is not
`external` may be served from the cache, and the daily run with no cache compares it.

A reusable workflow, not a composite action, for the reason docs-site.yaml's head comment
gives: `services:` is a job-level key and a composite action's step keys do not include
timeout-minutes, and this file needs the second, on its steps; no job of it holds `services:` since
its two-process and embedder jobs' Postgres became the harness's own. That is also why the shard and alone jobs repeat
their step lists rather than sharing one - they are kept textually identical where they are the
same, so a reader can diff them.

That reason is a composite action's, and not a script's: a step that calls a script keeps its
own timeout-minutes. So a body the shard and alone jobs really share is a script, written
once and called from both, and that script's head is where what it does and why is written
down. There are two: .github/scripts/dispatch-browser-samples.sh for the memory and CPU
sampler and its two readings, and .github/scripts/dispatch-browser-postgres.sh for the
reading of the stacks' PostgreSQL, which stood as a copy in each job's own step list until a
review read the two together. Two more stood beside them, the Playwright install and the key
its apt archive cache was restored under: those two jobs run in the image this repository
builds now, which carries the three browsers and every host package they need, so both of
those scripts are gone with the steps that called them (dispatch://INFRA-1443).

The budget rule every job and step of dispatch-browser.yaml follows, this file being where it is written down now
that ci.yaml's dispatch job is gone: a step's budget is its measured maximum plus 15 per cent,
rounded up to the next whole minute, with a floor of two minutes; a job's budget is the sum of
its step budgets plus the measured maximum of every step without one. The budgets sit on the
steps and not on the job alone, because a step the runner cancels at its own budget fails that
step and names it (`The action '<step name>' has timed out after <N> minutes.`), where a job
budget cancels the job. So the `if: always()` and `if: failure()` upload steps still run and the
report, the memory samples and the CPU samples still reach the run, which a cancelled job loses.
A job budget is the backstop above the sum of its step budgets, so it never fires first.

One step follows another rule: the shard job's browser step, whose budget is a hang guard set
from the runners' spread rather than from the maximum, because on that step the maximum was a
verdict on the runner. Its 11 minutes, the maximum plus 15 per cent, cut a leg of run 44985914477
whose every row had passed, on a runner that ran the same rows 1.75 times slower than another of
the same minute. Its budget is that factor times the p90 of the measured legs of the lane at its
leg count, times the worst drift a row-time table up to a week old was measured to give, and
[the step's section](#shard-browser-budget)
holds the derivation.
Under Bazel a browser step's bound is held to what its job's ceiling leaves it; this one keeps its
hang guard, 9 s past what its ceiling leaves:
[the section on the Bazel steps](#bazel-budgets) says why.

No permissions: block, and that is not what decides this workflow's scopes. A called workflow
runs under the calling job's `permissions:`, and a caller that declares none hands it the
default GITHUB_TOKEN permissions rather than its own workflow's block (GitHub's
reusable-workflow reference, "Supported keywords for jobs that call a reusable workflow").
dispatch-browser-nightly.yaml's dispatch-browser job declares what these jobs need:
`contents: read` for every job's checkout, and the merge job's `actions: read` (it reads the
run's jobs through the API). No job of this file posts a check run.

## Bazel budgets

Every job runs its rows as Bazel targets. The jobs set up Bazel, and each but the verified GitHub
and two-process witness jobs publishes the declared Bun checkout install ([one install](#one-install)).
The shard job's legs build each group's data in their test invocation; the other
jobs build `//packages/dispatch:e2e_harness_data` before running their targets.
"Set up Bazel" restores the shared repository cache at `/tmp/legion-bazel`, one path outside the runner's work directory.
Builds and test results use the R2 remote cache when the call passes its secrets, which the nightly's call does not; there is no Bazel disk cache.
The shard and alone jobs run in a `container:`, whose steps the runner gives `runner.temp` as a path under `/__w`; a restore under it hashes another path than the bare fill's save and finds no entry ([Why the caches are at /tmp/legion-bazel](ci-caches.md#why-the-caches-are-at-tmplegion-bazel) cites the runner's and the toolkit's lines).
Each job's `timeout-minutes` is a ceiling that rises only for a step whose measured maximum the sum below cannot hold otherwise.
So the rule above stays true through the browser step's bound and not the job's, where the browser step's own longest run allows it.
The three steps carry no budget of their own, and the job counts each at its maximum over four runs: a cold one, with no remote cache, as the nightly runs and a fork's run would (49238021681, the nightly dispatched on this change's branch at 5b89b0ce5a1e); two runs of one earlier tree, 1021c0c3995e, its first with the cache, which built the web app and the Go programs (49188747410), and the same tree again, which took every build from the cache (49198445024); and the pull-request run of dfd0e894cef6 (49279311052), which read every modelled job but ask-card, the first run in which each published the declared install.
In the three earlier runs only the shard job published, so their publish figures are the shard legs'.
Since those runs `:web_dist` builds from the declared archive, which its build unpacks whole with `tar -x`, so a run that misses it pays that unpacking inside the data build; in run 49279311052 every job's data build started before any other had written the entry, so each built the web app itself and no job measured the hit.
A budget on each step would cost the rule's two-minute floor three times.

  step                                        cold        first      again      head's run   maximum
  Set up Bazel                                2-6 s       15-28 s    18-26 s    18-32 s      32 s
  Publish the declared Bun checkout install   29-32 s     21-26 s    24-27 s    20-32 s      32 s
  Build the legs' data with Bazel             194-296 s   52-228 s   53-103 s   59-120 s     296 s

The set-up is longest where the cache is: it then restores the repository cache.
The data build is longest cold, where it compiles the six Go programs and runs the Vite build.
Its 296 s, webkit-alone's cold leg, was read before this job published the declared install, so that step also ran a second install of the workspace; the shard legs, which published it, took 194 to 283 s cold, and the next cold run reads the step again.
The browser step's bound is then what the job's ceiling leaves, in whole minutes, but never less than the step's own longest run plus 15 per cent, which would cancel a run that passes, and never more than the bound the step's own section derives:

  job                    browser step, longest  x 1.15 ->  bound  job sum                 ceiling
  shard                  1,599 s                31 min     34   2,832 s, 47 min 12 s        56, 528 s left for 2 unread steps
  alone                    367 s                8 min      8     1,273 s, 21 min 13 s        22, 47 s left
  layout                   743 s                15 min     15    1,702 s, 28 min 22 s        29, 38 s left
  multiprocess             431 s                9 min     10   1,899 s, 31 min 39 s        33, 81 s left
  multiprocess-witness   1,079 s                21 min     21   1,723 s, 28 min 43 s        37, 497 s left
  embedder                  94 s                2 min      3     1,035 s, 17 min 15 s        19, 105 s left
  visual                   183 s                4 min      4       992 s, 16 min 32 s        17, 28 s left

The browser step's longest is the most over the runs its own section reads, 40 green merge-group runs of main (72 alone legs at most 64 s, 18 embedder runs at most 94 s, 18 visual runs at most 130 s) and the runs above.
Each job sum is the sum its own section writes, with the browser step's bound replaced by the one above and the three steps added at their maxima, 32 + 32 + 296 = 360 s; the verified GitHub and two-process witness jobs, which publish no install, add the other two, 32 + 296 = 328 s; each job's head comment writes it out.
A job's `bun install` step, which the publish replaced, stays inside the figure its section counts for the steps without a budget, so each sum counts both, as an upper bound.
The alone and visual ceilings are 22 and 17 minutes for the cold data build.
The alone row is chromium-alone's, whose browser step also runs `conversation-large.e2e.ts` and `deep-documents.e2e.ts`, and also the Dismissed timing row: its 367 s, which [the alone job's budget](#alone-budget) derives from the 333 s of job 151060783510 of run 49107222212 and the timing row's thirty-two counted pairs; the other legs' bound stays 3 minutes, from 141 s.
Its Bazel target, `//packages/dispatch:e2e_chromium_alone`, takes Bazel's `long` timeout, 900 s, above the browser step's 8 minutes, so the step's bound fires first: the target's attempt in run 48960447382 took 273.68 s, and 274 x 1.15 = 315 s passes `moderate`'s 300 s, which the other three alone targets keep ([the alone job's budget](#alone-budget)).
The layout row is the nesting-layout target's: its browser step's longest is read as its 681 s attempt in run 50108911372 and the 62 s Bazel spent before that leg's first attempt ([its section](#layout-budget)).
The multiprocess job's browser step runs the two-builds rows, the dashboard rows and the sign-in row in one target (//packages/dispatch:e2e_multiprocess). Before the dashboard was split, the sum of the three steps' longest GitHub readings was 216 s, 202 s and 13 s, or 431 s.
The two-builds rows run first (`bun run e2e:multiprocess:run -- two-builds.multiprocess`), with DISPATCH_E2E_WEB_DIST_B the `web/` of the previous build the job built under `$RUNNER_TEMP/dispatch-previous` and the retention step's build on DISPATCH_E2E_RETENTION_BUILD. The dashboard selection then runs as two concurrent Playwright shards, each with one worker and its own two-server stack and Postgres, and the sign-in runs last.
The dashboard selection runs as two concurrent Playwright shards because a two-process run refuses more than one worker and the target is `exclusive-if-local`. The first GitHub run of the split step sets the measured budget; until then the step keeps its bound.
The multiprocess and embedder steps pass HOME too: the Chromium their jobs' install steps put there is under the runner's HOME.
The verified GitHub and two-process witness targets install and inherit nothing of the kind: each launches the declared Chromium and starts its stacks' Postgres from the declared PostgreSQL 18 tree (`packages/dispatch/BUILD.bazel#_HOST_BROWSER_TOOLS`), so their jobs carry no install or pull step.
The multiprocess step's bound remains 10 minutes, and the embedder job's remains 3 minutes. Both exceed the GitHub readings above by at least 15 per cent; the new dashboard shards still need their first GitHub reading.
The multiprocess job's sum counts the fetch, the retention and the install steps at their budgets (2 + 3 + 4 min) and the steps without a budget at 279 s, as its section counts them.
The verified GitHub job's budgets are estimates, which [its section](#verified-github-budget) derives and reads against the job's green runs.
The two-process witness job's browser step runs the two-process witness file's rows in one target (//packages/dispatch:e2e_multiprocess_witness); its longest, 1,079 s, is a pod figure, and its bound is that longest plus 15 per cent, 21 minutes, which its ceiling leaves ([its section](#two-process-witness-job) derives both and counts its sum).
Every job's sum fits its ceiling; the shard job's leaves room for two steps no census has read yet ([its section](#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget)).
The shard job's browser step has 34 minutes, the hang guard its own section derives, under the 42 its ceiling leaves beside the steps the job counts (3,360 - 792 = 2,568 s), and 31 minutes (the longest plus 15 per cent) is under the guard.
The alone and visual jobs carry no bound beside the browser step's, and the rest of each sum is the measured maxima its section counts.
So the alone and visual ceilings of 22 and 17 minutes are 47 s and 28 s above their sums, and the shard job's 56 minutes leave 528 s for its two unread steps.
The shard legs pass `LC_ALL` and `LANG` through `--test_env`: they are the image's C.UTF-8, which Bazel's test environment drops, and Chromium on Linux turns a download's name into a file name in the locale's own encoding, so in the C locale a name outside ASCII cannot be one and the file saves as `download` (net/base/filename_util_internal.cc, FilePathToString16, through base's SysNativeMBToWide).
The shard script runs its own file store, writes reports and diagnostics into Bazel test
outputs, and uses the image's browsers through `PLAYWRIGHT_BROWSERS_PATH`. The nightly restores
those outputs before uploading them.
The remote cache's drain, the post step "Set up Bazel" adds ([the remote cache](ci-caches.md#the-remote-cache)), is in no step's bound and in no sum above: it runs after the job's last step, under the bound of "Set up Bazel", which sets none, waits only while the job's uploads stay queued, at most 60 s, and then counts the job's remote hits.

The slowest measured alone leg, chromium-alone in job 151060783510, took 492 s, 333 s of it its browser step.
The embedder job took 4.00 minutes and the visual job took 4.52 minutes.
The visual browser step also had a 120 s run; its budget still holds the slower 183 s run.
The visual suite runs Playwright in the pinned image through the runner's Docker, whose configuration is under `HOME`.


## Bazel units

Each leg of the shard job runs one suite, `//packages/dispatch:e2e_full_leg_<n>`: the full-lane
groups `packages/dispatch/browser-legs.bzl` places on that leg by the seconds the BUILD file
passes it (`browser-groups.bzl`'s packing estimates, each group's measured spec seconds summed),
longest first onto the least loaded leg, which the leg runs one after another. Each alone leg runs
its project's target. The nightly selects nothing: every job runs every leg. ci.yaml's test legs
run the same group targets as the graph places them, each `exclusive-if-local`, so Bazel runs each alone in
its leg.

## Why GOPROXY falls through to direct

A `|` between proxy entries makes a go command fall through to the next source after ANY error,
where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
proxy.golang.org reset a download mid-stream and turned a Go lane red on a module whose hash
go.sum already holds (sjawhar/legion#2512); with `|direct` the command fetches the same bytes
straight from the source and checks them against go.sum, so this is a second path, not a weaker
check.

## What the legs take from Bazel

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
The nightly jobs take from Bazel what their stacks run and serve.
Four targets build it.
This tree's web app is `//packages/dispatch:web_dist`, `bun run build:web` on the pinned Bun (`bazel/bun/defs.bzl#bun_build`).
The Go programs are `//packages/envoy:dispatch_e2e_binaries`: the server, the sign-in issuer, the broker, the request seeder, natsd and `connections`, in one directory (`bazel/go/static_binaries.bzl`).
The verified GitHub job's target also takes `//packages/envoy:dispatch_e2e_verified_github_binaries`: the webhook listener, its fixturebuckets and cmd/dispatch's test binary, the test-only IAP server, built the same way ([its binaries](#verified-github-binaries)).
The full lane's shards also take the historical web app, `//packages/dispatch:legacy_web_dist`, the build of the commit `packages/dispatch/e2e/legacy-web-dist.ts` pins (`packages/dispatch/web_build.bzl`).
Each build is data of the targets that read it. Real-stack commands use `.github/scripts/dispatch-browser-built-inputs.sh`; stub targets resolve the web build directly.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
The Go binaries the browser suite's stacks run: the Dispatch server, the real broker's
three commands and natsd, the bus of the alone job's `chromium-bus` leg, built once here and
handed to the shard and alone jobs in one artifact.
=======
The Go binaries the browser suite's stacks run: the Dispatch server, the real broker's
three commands, natsd, the bus of the alone job's `chromium-bus` leg, and fixturebuckets, which
applies the topology table to that bus, built once here and
handed to the shard and alone jobs in one artifact.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

One tree builds one set of these bytes, and each leg's key holds their digests as it holds those of its other data.
The web app's entry chunk carries the constant stamp `bazel` (DISPATCH_BUILD, `packages/dispatch/BUILD.bazel#web_dist`) and not the run's commit: a stamp of the commit would make each commit's bundle other bytes, and with it each leg's key.
The historical web app is the build of one pinned commit.
A change that rebuilds one of them to the same bytes leaves the legs' keys as they were, since a test's key holds its inputs' digests and not the actions that made them: the build runs again and no leg runs again for it (early cutoff).
The remote cache keeps each build, so a job reads one from it where an earlier job wrote it; jobs that start together before any of them wrote it each build it. No job uploads or downloads any of them as an artifact of the run.

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
Other browser jobs build or fetch `:e2e_harness_data` before their tests. Shard groups build only their own declared data when Bazel runs them.
The Go programs are built with cgo off, as `CGO_ENABLED=0 go build` builds, so each links no C library: one built on a runner or read from the remote cache runs in the shard and alone jobs' container, which carries no Go.
The multiprocess job's retention step reads the web app outside a target.
Its step "Find this tree's web dist, which the build above downloaded" names the directory the data build left under Bazel's execution root (`bazel info execution_root` with `bazel cquery --output=files`), which a hit downloads since it is a top-level output (`.github/actions/setup-bazel/remote-cache.sh`), and the retention step hands it to `retention-pair.ts --a` ([retention pair](#retention-pair)).
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
Why those two jobs do not build the binaries themselves: they run inside the browser container
image, which carries Playwright and its browsers rather than Go, and building five commands once
here keeps six shard legs and four alone legs from repeating the same Go build. The suite's own
scripts execute what this job built instead of building it
(packages/dispatch/e2e/run-server.sh's DISPATCH_E2E_SERVER_BIN, run-signin-issuer.sh's
DISPATCH_E2E_ISSUER_BIN and run-broker.sh's DISPATCH_E2E_BROKER_BIN_DIR).
=======
Why those two jobs do not build the binaries themselves: they run inside the browser container
image, which carries Playwright and its browsers rather than Go, and building six commands once
here keeps six shard legs and four alone legs from repeating the same Go build. The suite's own
scripts execute what this job built instead of building it
(packages/dispatch/e2e/run-server.sh's DISPATCH_E2E_SERVER_BIN, run-signin-issuer.sh's
DISPATCH_E2E_ISSUER_BIN, and run-broker.sh's and harness-bus.ts's DISPATCH_E2E_BROKER_BIN_DIR).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

## One install

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
Each job that reads the workspace's packages outside Bazel installs them once.
`bazel run //bazel/tools:publish_bun_checkout` publishes `@bun_checkout`, the canonical archive of `@bun_deps`' install, into the checkout's `node_modules`, for the steps that read it outside Bazel (the contracts build, the API types).
The verified GitHub and two-process witness jobs run no such step, so they publish nothing: their targets read the declared install in the copy each runs in (`bazel/bun/runner.sh`), and build their contracts there.
The data build reads the same install: `//packages/dispatch:web_dist` builds from that archive (`bazel/bun/build.sh`), and the targets that declare the `bun_checkout` tool verify the checkout against it before they run.
A `bun install` of the job's own would be a second install, since `:e2e_harness_data` reaches `@bun_deps` through `:web_dist` and Bazel fetches a repository to know the digests of an action's inputs even where the action is a hit.
The publish took 20 to 32 s in the runs [the Bazel budgets](#bazel-budgets) read, against 4 to 15 s for the `bun install` it replaced, beside which the data build no longer runs a second install.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
## Binaries budget

Measured over three dispatched runs, jobs 128520516081 (83 s), 128528093378 (84 s) and
128528969380 (69 s), whose build steps took 45, 52 and 56 s. No step here carries a
budget, so the rule in this file's head gives this job the measured maximum of every
step, 84 s, rounded up: two minutes. The job's `timeout-minutes: 10` is larger than that
on purpose and is not that arithmetic. Every run of that sample restored the Go cache; a
run that misses it builds five commands cold, which the planner measured at 3m37s for
./cmd/dispatch alone, and two minutes would cancel it. So the budget carries the cold build
rather than the warm one, as the multiprocess job's Playwright install step, "Install Playwright Chromium", carries
its own retry arithmetic rather than its measured maximum.

## Binaries cache

go-browser-binaries, restored only: .github/workflows/ci-caches.yaml fills it on every push to
main with the texts of this job's two steps, the build step's two `CGO_ENABLED=0` builds (five
binaries) and the connections step's `go run`, each in this job's directory, and saves only what
those builds used (.github/ci-notes/ci-caches.md#the-go-browser-binaries-family). No job here
saves it.

go-envoy is no answer: it is filled by a build of ./cmd/listener and
./internal/testnats/cmd/natsd alone (.github/workflows/ci-caches.yaml), so a job that restores it
and builds these four downloads and compiles their closure on a key that hit: 115 `go:
downloading` lines in job 129055096326 of run 42585736615. The job restored go-envoy-test before,
which is filled by `go test -count=1 -run '^$' ./...` over the whole envoy module with cgo on, so
it carries every module these builds read but not every object: with `CGO_ENABLED=0`, net and
os/user build other files, so every package above them has other cache keys, and on a
go-envoy-test entry 427 of the 1,034 packages of this job's closure were stale
(.github/ci-notes/ci-caches.md#the-go-browser-binaries-family has the measurements).

## Static binaries

One `go build -o <directory>/` writes one binary per package, each named after it:
dispatch, dev-oidc-issuer, requestseed and natsd; a second build names the broker's, from
./cmd/cipherd, broker. CGO_ENABLED=0 is pinned on the build
rather than left to the runner's default, so each binary is static by construction: the
shard and alone jobs run them in a container of this repository's own image, and a
binary with a PT_INTERP has a glibc there to disagree with. They are written under
$RUNNER_TEMP, so the checkout stays clean.

`-ldflags='-s -w'` leaves out the symbol table and the DWARF debug information, which no
leg reads: a panic's stack trace still names each function, file and line (Go keeps its own
line table for that), and `go version -m` still reads the build information. Without them the
artifact every shard and alone leg downloads was 107,568,042 bytes zipped and 248,108,722
unzipped (run 45062410823); stripped, it was 55,287,947 bytes zipped (run 45081810035), 49%
less, both as the run's artifact list gives `size_in_bytes`. The download is where a leg's run
has failed on the network: on 2026-11-22 five leg downloads of about 4,330 stalled for the
step's whole 2 minutes, and three legs failed when the second attempt stalled too (shard 4 of
merge group 45062410823 among them). Fewer bytes shorten a read whose connection slows; they do
nothing for one whose connection stops, which is the second read's to end and resume (the
section on why the second read of the binaries is a script).

## Binaries artifact

One name per caller for the whole run, `<job>-binaries`, with no `github.run_attempt` in it: a
re-run of a run's failed jobs re-runs a shard or an alone leg without this one, and that attempt
must find the artifact this job uploaded on the attempt before.

## Dashboard

Its thirteen consumers in the full lane are six shard legs, four alone
legs (including `chromium-bus`), and the visual, multiprocess and embedder jobs. In the
pull-request lane they are the six shard legs and the embedder and ask-card jobs.

The shards and alone jobs need both; the
other consumers need only the dashboard. Adding the frontend build after the Go build would
put both on the path to every shard. A separate job leaves the Go build and the job that fills
its cache identical. A queue wait or a slow artifact transfer can still delay a consumer.

The archive contains `index.html` and `assets/` at its root, not inside a `dist/` directory.
The placement step therefore moves the completed download directory whole to
`packages/dispatch/web/dist`. Unpacking it into `packages/dispatch/web` would scatter the
bundle beside the SPA's sources. The artifact name carries no `github.run_attempt`, for
the [same reason as the binaries artifact](#binaries-artifact).

It builds the one bundle every lane serves and no second one. The two-process job's two-builds
step serves a B that is no build of this source: the previous release's web dist, which that job
restores or builds itself
(.github/ci-notes/dispatch-browser.md#previous-build),
and every other two-process step serves this bundle from both processes. Until that step, the
job built a second bundle of this source under another build id, read by its rows alone, so it
built that one itself rather than taking it from here: an artifact of it would have been the same
single build, uploaded and downloaded once for one reader, with its minute in front of every job
that waits for this one.

No contracts build before the build step, where every job that runs Playwright carries one:
Vite resolves each `@legion/contracts` and `@legion/proof-editor` import through that package's
own `exports` to its `src/` (contracts by `packages/contracts/package.json#browser`), so this
build reads no built dist/ at all. .github/workflows/docs-site.yaml builds this same SPA without
one, and so does `packages/envoy/docker/Dockerfile#RUN bun run build:web`.

The dashboard build writes `dist/THIRD_PARTY_NOTICES.txt` and fails when it cannot determine a bundled package's license.
The build step lists that file to show it shipped with the bundle.


## Dashboard budget

The frozen sample spans 2026-11-26T04:30:20Z to 2026-12-03T04:30:20Z.
It includes 1,033 successful queue runs plus saved successful jobs from other runs.
The [longest dashboard job](https://github.com/cybermonklabs/legion/actions/runs/46929397036/job/143634543101)
took 141 s. The [longest remainder](https://github.com/cybermonklabs/legion/actions/runs/46928804842/job/143631866255)
after excluding the Bun dependency install was 110 s (116 s minus 6 s for Bun).
The wrapper allows up to 220 s for two attempts, each with a 105 s limit and 5 s before a forced kill.
The 110 s measured remainder plus that bound fits in 6 minutes.
This measurement does not guarantee future run times.

## Dashboard downloads

The shard, alone, two-process, embedder, ask-card and visual jobs download the primary dashboard
instead of running `bun run build:web`. The action writes to
`packages/dispatch/out/dispatch-e2e-dashboard-1`; the fallback writes to its own sibling,
`dispatch-e2e-dashboard-2`. The placement step moves the completed directory to
`packages/dispatch/web/dist`, which `run-server.sh` gives the server as `DISPATCH_WEB_DIST`.

The first read uses `actions/download-artifact` and has a two-minute limit. In
[run 46566060205](https://github.com/cybermonklabs/legion/actions/runs/46566060205),
the thirteen reads took 0–3 seconds each. That run does not measure the rate of stalled reads.
If the first read fails, the job has two minutes to read the same caller's artifact from the
same run with `.github/scripts/dispatch-browser-fetch-artifact.sh`. The first attempt writes
outside the served directory: a process that outlives its timeout cannot alter the fallback's
files. The job moves only the successful attempt's directory into `web/dist`. Its budget
allows one second for the move, using the shard census's binary placement as a reference.
No fallback rebuilds the dashboard. If neither read completes, the job fails before the tests.
=======
## Binaries budget

The recorded sample predates the six-binary build: three dispatched runs, jobs 128520516081
(83 s), 128528093378 (84 s) and 128528969380 (69 s), whose build steps took 45, 52 and 56 s.
No step here carries a budget, so the rule in this file's head gives this job the measured
maximum of every step, 84 s, rounded up: two minutes. The job's `timeout-minutes: 10` is larger
than that on purpose and is not that arithmetic. Every run of that sample restored the Go
cache. A cache miss makes this a cold build. The planner measured ./cmd/dispatch alone at
3m37s from a cold cache, not the full build,
and two minutes would cancel that command. The present build produces six binaries; this note
records no timing for the full set. So the budget carries the cold build rather than the warm
one, as the multiprocess job's Playwright install step, "Install Playwright Chromium", carries
its own retry arithmetic rather than its measured maximum.

## Binaries cache

go-browser-binaries, restored only: .github/workflows/ci-caches.yaml fills it on every push to
main with the texts of this job's two steps, the build step's two `CGO_ENABLED=0` builds (six
binaries) and the connections step's `go run`, each in this job's directory, and saves only what
those builds used (.github/ci-notes/ci-caches.md#the-go-browser-binaries-family). No job here
saves it.

go-envoy does not build the browser job's full binary set: its fill builds ./cmd/listener,
./internal/testnats/cmd/natsd and ./internal/testnats/cmd/fixturebuckets
(.github/workflows/ci-caches.yaml). When job 129055096326 of run 42585736615 ran, that fill
built the listener and natsd alone, and the browser job built four binaries. Despite a cache
key hit, that job printed 115 `go: downloading` lines while downloading and compiling their
closure. The job had previously restored go-envoy-test, whose fill runs
`go test -count=1 -run '^$' ./...` over the whole envoy module with cgo on. That entry carries
the modules but not every object the `CGO_ENABLED=0` builds need: net and os/user build other
files with cgo off, so every package above them has other cache keys. In the recorded comparison,
427 of the browser job's 1,034 packages were stale on a go-envoy-test entry
(.github/ci-notes/ci-caches.md#the-go-browser-binaries-family has the measurements).

## Static binaries

One `go build -o <directory>/` writes one binary per package, each named after it:
dispatch, dev-oidc-issuer, requestseed, natsd and fixturebuckets; a second build names the
broker's, from ./cmd/cipherd, broker. CGO_ENABLED=0 is pinned on the build
rather than left to the runner's default, so each binary is static by construction: the
shard and alone jobs run them in a container of this repository's own image, and a
binary with a PT_INTERP has a glibc there to disagree with. They are written under
$RUNNER_TEMP, so the checkout stays clean.

`-ldflags='-s -w'` leaves out the symbol table and the DWARF debug information, which no
leg reads: a panic's stack trace still names each function, file and line (Go keeps its own
line table for that), and `go version -m` still reads the build information. Without them the
artifact every shard and alone leg downloads was 107,568,042 bytes zipped and 248,108,722
unzipped (run 45062410823); stripped, it was 55,287,947 bytes zipped (run 45081810035), 49%
less, both as the run's artifact list gives `size_in_bytes`. The download is where a leg's run
has failed on the network: on 2026-11-22 five leg downloads of about 4,330 stalled for the
step's whole 2 minutes, and three legs failed when the second attempt stalled too (shard 4 of
merge group 45062410823 among them). Fewer bytes shorten a read whose connection slows; they do
nothing for one whose connection stops, which is the second read's to end and resume (the
section on why the second read of the binaries is a script).

## Binaries artifact

One name per caller for the whole run, `<job>-binaries`, with no `github.run_attempt` in it: a
re-run of a run's failed jobs re-runs a shard or an alone leg without this one, and that attempt
must find the artifact this job uploaded on the attempt before.

## Dashboard

Its thirteen consumers in the full lane are six shard legs, four alone
legs (including `chromium-bus`), and the visual, multiprocess and embedder jobs. In the
pull-request lane they are the six shard legs and the embedder and ask-card jobs.

The shards and alone jobs need both; the
other consumers need only the dashboard. Adding the frontend build after the Go build would
put both on the path to every shard. A separate job leaves the Go build and the job that fills
its cache identical. A queue wait or a slow artifact transfer can still delay a consumer.

The archive contains `index.html` and `assets/` at its root, not inside a `dist/` directory.
The placement step therefore moves the completed download directory whole to
`packages/dispatch/web/dist`. Unpacking it into `packages/dispatch/web` would scatter the
bundle beside the SPA's sources. The artifact name carries no `github.run_attempt`, for
the [same reason as the binaries artifact](#binaries-artifact).

It builds the one bundle every lane serves and no second one. The two-process job's two-builds
step serves a B that is no build of this source: the previous release's web dist, which that job
restores or builds itself
(.github/ci-notes/dispatch-browser.md#previous-build),
and every other two-process step serves this bundle from both processes. Until that step, the
job built a second bundle of this source under another build id, read by its rows alone, so it
built that one itself rather than taking it from here: an artifact of it would have been the same
single build, uploaded and downloaded once for one reader, with its minute in front of every job
that waits for this one.

No contracts build before the build step, where every job that runs Playwright carries one:
Vite resolves each `@legion/contracts` and `@legion/proof-editor` import through that package's
own `exports` to its `src/` (contracts by `packages/contracts/package.json#browser`), so this
build reads no built dist/ at all. .github/workflows/docs-site.yaml builds this same SPA without
one, and so does `packages/envoy/docker/Dockerfile#RUN bun run build:web`.

The dashboard build writes `dist/THIRD_PARTY_NOTICES.txt` and fails when it cannot determine a bundled package's license.
The build step lists that file to show it shipped with the bundle.


## Dashboard budget

The frozen sample spans 2026-11-26T04:30:20Z to 2026-12-03T04:30:20Z.
It includes 1,033 successful queue runs plus saved successful jobs from other runs.
The [longest dashboard job](https://github.com/cybermonklabs/legion/actions/runs/46929397036/job/143634543101)
took 141 s. The [longest remainder](https://github.com/cybermonklabs/legion/actions/runs/46928804842/job/143631866255)
after excluding the Bun dependency install was 110 s (116 s minus 6 s for Bun).
The wrapper allows up to 220 s for two attempts, each with a 105 s limit and 5 s before a forced kill.
The 110 s measured remainder plus that bound fits in 6 minutes.
This measurement does not guarantee future run times.

## Dashboard downloads

The shard, alone, two-process, embedder, ask-card and visual jobs download the primary dashboard
instead of running `bun run build:web`. The action writes to
`packages/dispatch/out/dispatch-e2e-dashboard-1`; the fallback writes to its own sibling,
`dispatch-e2e-dashboard-2`. The placement step moves the completed directory to
`packages/dispatch/web/dist`, which `run-server.sh` gives the server as `DISPATCH_WEB_DIST`.

The first read uses `actions/download-artifact` and has a two-minute limit. In
[run 46566060205](https://github.com/cybermonklabs/legion/actions/runs/46566060205),
the thirteen reads took 0–3 seconds each. That run does not measure the rate of stalled reads.
If the first read fails, the job has two minutes to read the same caller's artifact from the
same run with `.github/scripts/dispatch-browser-fetch-artifact.sh`. The first attempt writes
outside the served directory: a process that outlives its timeout cannot alter the fallback's
files. The job moves only the successful attempt's directory into `web/dist`. Its budget
allows one second for the move, using the shard census's binary placement as a reference.
No fallback rebuilds the dashboard. If neither read completes, the job fails before the tests.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

## Shard container

One group target of a lane's rows. Each runs its group's specs in its stack's projects of the
lane, as `--shard=1/1` (the witness's two parts as `1/2` and `2/2`), over four Playwright
workers, and the run's `globalSetup` starts one stack per worker, each
with a Postgres, a harness and a file-store bucket of its own (packages/dispatch/e2e/
harness-pool.ts), so this job has no `postgres:` service and no job-level DATABASE_URL:
one database cannot serve stacks that truncate it per row, and a run of more than one
stack starts a server per stack and hands each its own (e2e/harness-postgres.ts).

A split group's part is a share of its rows' time, not of its rows. Playwright's own
`--shard` cuts the rows into runs of equal count, and rows do not cost the same: at main
f02514268a it gave the full lane's heaviest leg 1.115 to 1.225 times the mean row time.
packages/dispatch/e2e/shard-reporter.ts, which the browser step names beside the failure
reporter, takes the split over: every leg places every row of every project the lane selects
by the row times that main's full-lane runs, and each run that `--run <id>` named, measured
(packages/dispatch/e2e/shard-weights.json), heaviest first onto the lightest leg, and keeps its
own rows. A row is placed on its own unless Playwright must run it in order with others - a
`serial` or `default`-mode `describe`, or a file of a project that is not fully parallel - and
then with them; every project of this lane is fully parallel, and two specs set a mode:
`e2e/task-form.e2e.ts` runs its rows in four `default` describes, each one unit, and
e2e/accessibility.e2e.ts deals the rows that share a seed (`seedOncePerBlock`, e2e/block-seed.ts)
into four `default`-mode `describe` blocks, each one unit. Every other row is its own unit today.
Until 2026-11-27 the unit was the file, and on 2026-11-26 that left
the heaviest leg at 1.21 times the mean (1.06 to 1.38 over the 28 merge-group runs of 17:03Z to
23:04Z): two files that had landed after the table was read, placed whole by their project's
median row, held a median 853 s of the lane's 9,086 and sat on leg 4 and leg 2, the slowest two
legs of every one of those runs. Placed row by row over those runs' own rows, the same table
puts the heaviest leg at 1.03 times the mean at those runs' four legs, and at 1.10 at six.
packages/dispatch/e2e/shard-split.ts says why Playwright 1.64.1 has no split by time of its own,
what the unit is and why, how every leg computes one placement, and what a row with no
measured time is placed by; `bun e2e/tools/shard-weights.ts --main <count>` reads the table
again, and `--run <id>` adds a named full-lane run's report. A run of more than one part, which
only the concurrent-edit witness's two parts are, prints its own line before its first row,
`shard N of M, placed by measured row time: ...`, with the rows of it that were placed by an
estimate; a whole group (`--shard=1/1`) places nothing, and neither reads the table nor prints it.

Each leg also writes two row lists into the rows/ directory its blob upload carries: every row
of the selection it read, and the rows Playwright gave it to run
(DISPATCH_E2E_LEG_ROWS_DIR in .github/scripts/dispatch-browser-shard-suite.sh). The merge
job's reading one holds the legs' lists against each other and fails by name on a row of
the selection that no leg ran or that two ran. Its row count cannot see either: a planted
reporter that put the selection's last file on no leg ran 1,616 of the 1,617 rows, and the legs'
count and the merged report both read 1,616.

The image this repository builds and publishes for every CI job that can launch WebKit or
Firefox (the row built from .github/docker/browser.Dockerfile in .github/ci-images.yaml)
starts from Playwright's own browser host, which bakes Chromium, WebKit and Firefox and
every host package they need under /ms-playwright - where its PLAYWRIGHT_BROWSERS_PATH
points. The Dockerfile adds PostgreSQL 18, pgvector, pg_textsearch 1.5.1, the SeaweedFS `weed`
binary, jq, python3 with PyYAML - which .github/scripts/ci-tools.sh imports to read a row
of .github/ci-tools.yaml, in the second-source step of ./.github/actions/setup-bun, which
runs before any browser step here - flock, a C/C++ toolchain for the dependency whose
install falls back to a source build, and a DejaVu core font added. So this job downloads
no browser and installs no browser host package from Ubuntu's mirror pool at run time
(dispatch://INFRA-1443). The digest is written out as a literal rather than through an
expression because .github/scripts/check-ci-images.sh reads a `container:` image out of
the parsed YAML and refuses one holding a `${{ }}`, which it cannot read as a reference.

--user 1001 is the image's own pwuser, and the uid the runner owns $GITHUB_WORKSPACE and
every bind mount with: initdb refuses to run as root and refuses a uid with no passwd
entry, so the stacks' clusters need exactly this uid. It is not a sandbox decision: the
suite runs Chromium with `--no-sandbox` at any uid, as it did on the bare runner before
this change, because playwright-core 1.64.1 - the version bun.lock resolves - adds that
argument unless a launch passes `chromiumSandbox: true`
(lib/coreBundle.js, `if (options.chromiumSandbox !== true) chromeArguments.push("--no-sandbox")`),
and nothing under packages/dispatch/e2e or docs/site/media passes it. --ipc=host is
Playwright's own Docker guidance, and what it buys is shared memory and nothing else:
without it the container gets Docker's default 64 MB of /dev/shm and Chromium runs out of
shared memory mid-page. With it /dev/shm is the host's, 7.9 GB, measured on this
container's first runs, so `--shm-size=2g` is not needed beside it. --init gives the
container a pid 1 that reaps the browsers' orphans, which four stacks of them make many of.

## The shard job's shell rule, its measured steps and its budget


This job runs no `go` command, directly or through a script: Bazel builds every binary the
suite's scripts would have built ([what the legs take from Bazel](#what-the-legs-take-from-bazel)). This job pins no
`defaults.run.shell`, so a `run:` that names no `shell:` is executed by `sh -e {0}`, not bash, as
each step's log shows, and must stay POSIX.
The runtime-input projection step is POSIX and runs under that `sh -e`; the by-name shard step uses `shell: bash` and delegates label construction to `.github/scripts/dispatch-browser-shard-by-name.sh`;
the alone job's step still builds its label with bash's `${VAR//-/_}`, which `sh` refuses.
A script a step calls runs in the shell its own first line names, out of reach of that `-e`: the suite's,
PostgreSQL's, record and readiness scripts carry `#!/usr/bin/env bash`.
The shared one-collection.sh carries `#!/bin/sh` and begins with `set -eu`.

The stacks' PostgreSQL binaries, this run's worker count, and the browser-suite script inputs are
passed as arguments or set inside `.github/scripts/dispatch-browser-shard-suite.sh` rather than in
a workflow-level `env:`. That wrapper also sets DISPATCH_E2E_FILE_STORE_ENDPOINT and DISPATCH_E2E_FILE_STORE_BUCKET.

The census the job's budget is read from, and the browser step's was: main's own full-lane runs, read from the
jobs API on 2026-11-21 near 16:15Z at main 75bd096e02. It takes every run of ci.yaml with
`event=merge_group`, and every run of dispatch-browser-nightly.yaml on branch `main`, that
GitHub's `created=2026-11-18..2026-11-21` filter lists and whose head commit is on main's
first-parent history (`git rev-list --first-parent 75bd096e02`), since the queue merges the
commit a merge-group run tested; every attempt of each; and every leg of each named
`dispatch-browser / shard (N)` or `full / shard (N)`. The queries:

  gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=merge_group&created=2026-11-18..2026-11-21&per_page=100'
  gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/dispatch-browser-nightly.yaml/runs?branch=main&created=2026-11-18..2026-11-21&per_page=100'
  gh api --paginate 'repos/cybermonklabs/legion/actions/runs/<id>/attempts/<n>/jobs?per_page=100'

A repeat of the last query asks for 30 jobs to a page: on 2026-11-28 GitHub answered a page of
100 of run 46179591750's 122 jobs with HTTP 502 (.github/scripts/dispatch-browser-run-reads.sh's
head gives the times at each page size).

545 runs listed, 278 of them on main's first-parent history, and 672 legs in those, every one of
which passed. The browser step over them, in seconds:

  created       legs  median  p95  max
  2026-11-18    188    344    448  510
  2026-11-19    176    363    457  493
  2026-11-20    164    404    476  516
  2026-11-21    144    414    507  531
  all           672    380    486  531

The browser step's budget was its `timeout-minutes: 11`, that maximum by the rule in this file's
head: 531 s, shard (2) of run 44917245139 (job 136888588252), and 531 x 1.15 = 611 s -> 11 min.
It is a hang guard now, 34 minutes, read from the measured legs of the lane at its leg count
rather than from this census's maximum, for the reason
[the step's section](#shard-browser-budget)
gives with its derivation. The step grows with the suite, not with its rows getting slower: run
44423948511 of 2026-11-18 ran 1,453 rows (363, 363, 364 and 363 a leg) and run 44909149810 at
67659e611c ran 1,600 (400 a leg), and the 1,260 rows both runs passed took 4,345 s and 4,393 s,
a ratio of 1.011. At the 9 minutes the 11 replaced, derived from the 419 s of the two runs of the
head that sharded this suite (42334424798 and 42316487530), 42 of the census's legs came within
60 s of the limit, 34 of the 144 of 2026-11-21, and in run 44908680493 of #4613 and run
44903205761 of #4199 three legs whose every row passed were cut at it.

The job budget, the shard job's `timeout-minutes`, follows the rule over the same census: one
window for every step. Each step without a budget of its own is counted at its maximum over
the census's 672 legs, and the image pull, `Initialize containers`, at the larger of that and
the 355 s busy-hour pull below, since no step holds the pull. The maxima, in seconds, with the
job of each (`run/job`):

  step                                                 max   leg
  Set up job                                             2   44917241841/136888799637
  Initialize containers                                176   44495468251/135462529348   (counted at 355, below)
  actions/checkout                                      20   44341608906/134936405641
  actions/download-artifact, first attempt              31   44754421273/136353201422   (no step: Bazel builds the binaries)
  actions/download-artifact, second attempt              0   never ran                  (no step: Bazel builds the binaries)
  Place the binaries of the attempt that completed       1   44917240344/136887948691   (no step: Bazel builds the binaries)
  Make the downloaded binaries executable                1   44917245139/136888588265   (no step: Bazel builds the binaries)
  ./.github/actions/setup-bun                            7   44495468251/135462529348
  bun install --frozen-lockfile                         52   44495468251/135462529348
  Build contracts for dispatch e2e                       2   44495468251/135462529348
  Build dispatch dashboard                              45   44430694686/135248042392   (no step: Bazel builds the dashboard)
  Read the lanes' PostgreSQL and time its provider      10   44495468251/135462529348   (no shard step: each real target starts its own database)
  Start an S3-compatible server for uploaded files       1   44917243574/136888280815   (no step: the browser step's target runs it)
  Wait for the S3-compatible server                     35   44495468251/135462529348   (no step: the browser step's target runs it)
  Browser-test dispatch dashboard                      531   44917245139/136888588252   (carries its own budget)
  upload-artifact, this leg's blob report                5   44495468251/135462529269
  What the run left behind                               1   44909149810/136862590255
  upload-artifact, the record directory                  3   44318690162/134858314626
  upload-artifact, the failed rows' traces               8   44727905640/136261054321
  Post Run ./.github/actions/setup-bun                   6   44869329727/136741454057
  Post Run actions/checkout                              5   44759465127/136370617001
  Stop containers                                        5   44490607323/135446360115
  Complete job                                           1   44917238659/136889169686

The three uploads are three steps of this job and not one, so the sum counts each of them.
The steps without a budget total 565 s with the pull at 355 s, the rows that are no steps of this
job among them; the job's sum below takes those out.

A measured table carries the head it was measured at: each rebuild of the image is other bytes
(layers 8 to 10 of the builds of 47a222cd differ, 344 bytes apart over 1.16 GB), so the census's
own legs, on the digest each pinned, are the reading.

THE IMAGE PULL, AT A BUSY HOUR. A quiet run reads the image pull, `Initialize containers`, at
45 s, and on 2026-11-18 a leg stalled on it while its siblings did not: in run 44213916667
alone (chromium-alone) spent 355 s pulling this image (1,161 MB) where the two other alone legs
took 38 and 39 s, and its budget cancelled it 3 s into its checkout. The pull's time was one
layer: the other nine arrived in 6 s and the 122 MB Firefox layer in 346 s, and shard (4) of
that run, pulling in the same minute, took 200 s on two layers. A merge group drops its entry
for a cancelled leg as for a failed one, and every group behind it is built again. So the pull
is counted at that 355 s, above the census's 176 s: no step holds it, so no step budget can cut
it and no step can read it again, and Docker's own retry ("Retrying in 5 seconds" in that log)
answers a failed read, not a slow one.

THE BROWSER STEP'S 34 MINUTES, AFTER THAT READING. The browser step's guard was read again on
2026-12-05 from main's own legs, as
[the step's section](#shard-browser-budget)
records. Over the 72 legs of that 2026-12-05 census, the steps without a budget of their own
sum to 424 s with the pull counted at 355 s (the image pull itself took at most 52 s, run
47489224136, job 145585320707), under the census's 565 s above. The job counts those 565 s less
the rows that are no steps of it: the store's start (1 s) and its readiness wait (35 s), since
each target starts, prepares, checks and stops its own file store inside its browser step;
`bun install --frozen-lockfile` (52 s), which the publish of the declared Bun install replaces;
and the dashboard build (45 s), the placing of the binaries (1 s) and making them executable
(1 s), since Bazel builds the dashboard and the binaries
([what the legs take from Bazel](#what-the-legs-take-from-bazel)). That is 430 s. On the full
lane the job then counts 2,040 + 430 + 2 (the API types' generation) = 2,472 s, and with
set-up, the publish and the data build at their maxima (32, 32 and 296 s, [Bazel budgets](#bazel-budgets)) 2,832 s, or
47 min 12 s. That leaves 528 s of the job's 56 minutes for the two steps no census has read
yet: the projection of the browser runtime inputs and the restore of the target's
outputs. The next census of this job's legs reads them. Those 72 legs' shard jobs ran 705 to
1,161 s.

The rows behind those seconds were the suite of the head those runs measured.
The earlier census counted 1,427 rows in 194 files. A default listing counted 1,373 rows in
191 files; a listing that named the three `-alone` projects counted 54 rows in three files.
The ten projects the shard command named (.github/scripts/dispatch-browser-shard-suite.sh)
counted 1,353 rows in 190 files. The two visual projects held 20
rows, which the visual job ran one at a time.
`packages/dispatch/e2e/configurations.ts#clockSpecNames` lists the current clock specs.
Use Playwright's `--list` with the three `-alone` projects for their current row counts.

## Where the leg count is written, and how it was chosen

ci.yaml's planner (`.github/scripts/ci-targets/targets.py`) places the group targets it selects
on at most seven `test-browser` legs (`JOBS`), by their measured times; a pull request leaves the
group targets out, as their timeout is long. The nightly's shard job runs six legs, one suite each
(`e2e_full_leg_<n>`). Each group target runs its spec files with one Playwright process, the
whole group as `--shard=1/1`; the concurrent-edit witness alone runs as two targets, `--split 1/2`
and `2/2`, which partition its rows. The row readers check each group's selection against what
its targets ran, and the two witness parts as one selection.

Why six and not four, measured on 2026-11-27 with the row placement at both counts, the two arms
of one tree differing only in the leg count (then written in the shard matrix, the `--shard`
denominator and the step's name). Eight pairs of dispatched runs of
.github/workflows/dispatch-browser-nightly.yaml, both arms of a pair started in one minute, timed
from the run's creation to the end of `dispatch-browser / merge`, every runner wait of the lane
counted:

- Four legs: 1,001 to 1,095 s, mean 1,040 s. Six legs: 782 to 926 s, mean 842 s.
- Six legs ended sooner in all eight pairs, by 115 to 263 s (mean 198 s). Two runs of one tree at
  four legs differ by about 60 s, so that gap is not runner spread.
- Four pairs of ci.yaml dispatches before them, timed from the run's creation to the end of
  `ci-ok (dispatch)`, where the browser lane was the last job before ci-ok: six legs ended sooner
  in each pair, by 112 to 240 s.
- The browser step over every leg of the 12 runs of each arm, those 8 and these 4: median 623 s
  over 48 legs at four legs, 428 s over 72 legs at six.
- The cost is two more jobs: 1.31 runner-hours a run against 1.21, 8 per cent.
- The pool was quiet in those runs: a shard leg waited a median 2 s for its runner. In the 28
  full-lane merge groups of 2026-11-26 a shard leg waited p50 230 s, p90 358 s. Over those waits,
  the longest of six is 5 s more than the longest of four drawn from one run, 25 s drawn
  independently. What the pairs cannot see is the extra load two more jobs a run put on a pool
  that is already full.

More legs again would be read the same way. Each leg pays about 112 s of setup (p50, job minus
browser step) and its own wait for a runner. The browser step's guard is read again at the new
count, since the drift of the placement is a larger share of a smaller leg.

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
## Shard binaries

What the binaries job built, in place of this job's own actions/setup-go
and go-envoy cache restore, which are gone: with no go command left here they bought
nothing, and the restore was there only for the build run-server.sh no longer does.
The directory is the one run-broker.sh built the broker's three binaries in, which is
the directory `packages/dispatch/e2e/real-broker.ts#requestseed` points into, so the suite runs requestseed from there; the server
binary rides along in it and is named by path in DISPATCH_E2E_SERVER_BIN, and the dev-oidc-issuer
of the broker's three is named by path in DISPATCH_E2E_ISSUER_BIN as well, for the sign-in issuer
e2e/served-addresses.e2e.ts starts (.github/scripts/dispatch-browser-shard-suite.sh). natsd rides
along in it too, which this job starts none of: only the alone job's `chromium-bus` leg runs a bus.

A BOUND OF ITS OWN AND A SECOND ATTEMPT. A read of this artifact took 2 to 6 s on every
leg but one, which took 428 s (the budget note above), so a slow read is answered by
reading again rather than by waiting. Each attempt carries this file's floor of 2
minutes, twenty times the longest of the other reads. That is not this file's rule of
the measured maximum plus 15 per cent, which the 428 s read would put at 9 minutes: those
9 minutes are the wait this bound is here to cut, since the same bytes took seconds on
every other leg. The second attempt runs only when the first did not end in success, and
a second failure fails the job there, by name. The second attempt is a script and not the
action again; the section after this one says why.

EACH ATTEMPT INTO A DIRECTORY OF ITS OWN. A step that runs past its budget in a
`container:` job ends the `docker exec` that started it, and the action's process inside
the container can outlive it (moby/moby#9098) and go on writing the files it was
extracting. Into a directory of its own, those writes reach nothing a later step reads:
the step after the two copies the attempt that succeeded into the directory
run-broker.sh serves from.

## Why the second read of the binaries is a script

On 2026-11-22, 5 of about 4,330 leg downloads of this artifact stalled for their step's whole 2
minutes (p50 3 s, p99 8 s): alone legs 137037296561 and 137185227791, shard legs 137092255904,
137105073720 and 137332367544. In 3 of them the second attempt, which was
actions/download-artifact again, stalled for its 2 minutes too and the leg failed: two
pull-request runs, and merge group 45062410823, which took #4234 out of the queue.

The stall was the leg's own connection to blob storage, not the artifact service: the
action had its answer's headers (it logs a deprecation warning from the unzip stream it
builds only after them) and then nothing for 120 s, while the other six legs of 45062410823
read the same blob at the same minute in 3 s. The stalls met three storage accounts and two
regions. Nor was it the unzip: the action's unzip-stream 0.3.4, fed that run's 107 MB zip in
random chunk sizes, finished 40 of 40 times in about 3 s on a developer machine.

The action cannot be told to do better. Its download (streamExtract, the same in v8.0.1 and
v8.0.2) ends a connection only after 30 s with no byte at all, starts again from byte 0, and
takes no input for either: a connection that goes slow rather than silent is never ended,
and one that is ended throws away what it read. So the second read is
`.github/scripts/dispatch-browser-fetch-artifact.sh`, which reads the named artifact by its REST
address with curl: an attempt whose connection stays under 1 MiB a second for 10 s ends
(`--speed-limit`, `--speed-time`), the next one opens a new connection and asks for the bytes
after the last one's (`--continue-at`), and the whole zip is held to the artifact's sha256
digest before it is unzipped. Each attempt prints its bytes, its speed and the TCP segments
the leg retransmitted during it, so the next stall says whether the connection was silent or
slow. Its first read stays actions/download-artifact, which reads in seconds on all but about
one leg in a thousand. The script runs in the step's 2 minutes, with the same directory of
its own as the action's attempt, and reads the artifact the action reads, `<job>-binaries`,
given the calling job's id (`${{ inputs.job }}`). Each caller reads only its
own build's binaries. A re-run uploads them again under the same name, and the action takes the highest id
of the run's artifacts of that name (run 45306887784 held three by its attempt 3, and the highest
id was not the newest by `created_at`), so the script takes that same one and reads its address,
size and digest from it.

## Binaries placement

The census the job's budget is read from counts this step, at its maximum of 1 s (the
shard job's measured steps above); it copies the five binaries on the runner's disk (141 ms
for the 106 MB artifact of the unstripped build on a pod, measured when the artifact held four).

## Shard executable bits

actions/upload-artifact keeps no executable bit, so all five arrive at mode 0644.
`packages/dispatch/e2e/run-server.sh#server_bin` and run-broker.sh refuse a path that is not executable, and that
refusal would otherwise surface in a stack's own log, far from this cause.

=======
## Shard binaries

What the binaries job built, in place of this job's own actions/setup-go
and go-envoy cache restore, which are gone: with no go command left here they bought
nothing, and the restore was there only for the build run-server.sh no longer does.
The directory is the one run-broker.sh built the broker's three binaries in, which is
the directory `packages/dispatch/e2e/real-broker.ts#requestseed` points into, so the suite runs requestseed from there; the server
binary rides along in it and is named by path in DISPATCH_E2E_SERVER_BIN, and the dev-oidc-issuer
of the broker's three is named by path in DISPATCH_E2E_ISSUER_BIN as well, for the sign-in issuer
e2e/served-addresses.e2e.ts starts (.github/scripts/dispatch-browser-shard-suite.sh). natsd and
fixturebuckets ride along in it too, neither of which this job starts: only the alone job's
`chromium-bus` leg runs a bus.

A BOUND OF ITS OWN AND A SECOND ATTEMPT. A read of this artifact took 2 to 6 s on every
leg but one, which took 428 s (the budget note above), so a slow read is answered by
reading again rather than by waiting. Each attempt carries this file's floor of 2
minutes, twenty times the longest of the other reads. That is not this file's rule of
the measured maximum plus 15 per cent, which the 428 s read would put at 9 minutes: those
9 minutes are the wait this bound is here to cut, since the same bytes took seconds on
every other leg. The second attempt runs only when the first did not end in success, and
a second failure fails the job there, by name. The second attempt is a script and not the
action again; the section after this one says why.

EACH ATTEMPT INTO A DIRECTORY OF ITS OWN. A step that runs past its budget in a
`container:` job ends the `docker exec` that started it, and the action's process inside
the container can outlive it (moby/moby#9098) and go on writing the files it was
extracting. Into a directory of its own, those writes reach nothing a later step reads:
the step after the two copies the attempt that succeeded into the directory
run-broker.sh serves from.

## Why the second read of the binaries is a script

On 2026-11-22, 5 of about 4,330 leg downloads of this artifact stalled for their step's whole 2
minutes (p50 3 s, p99 8 s): alone legs 137037296561 and 137185227791, shard legs 137092255904,
137105073720 and 137332367544. In 3 of them the second attempt, which was
actions/download-artifact again, stalled for its 2 minutes too and the leg failed: two
pull-request runs, and merge group 45062410823, which took #4234 out of the queue.

The stall was the leg's own connection to blob storage, not the artifact service: the
action had its answer's headers (it logs a deprecation warning from the unzip stream it
builds only after them) and then nothing for 120 s, while the other six legs of 45062410823
read the same blob at the same minute in 3 s. The stalls met three storage accounts and two
regions. Nor was it the unzip: the action's unzip-stream 0.3.4, fed that run's 107 MB zip in
random chunk sizes, finished 40 of 40 times in about 3 s on a developer machine.

The action cannot be told to do better. Its download (streamExtract, the same in v8.0.1 and
v8.0.2) ends a connection only after 30 s with no byte at all, starts again from byte 0, and
takes no input for either: a connection that goes slow rather than silent is never ended,
and one that is ended throws away what it read. So the second read is
`.github/scripts/dispatch-browser-fetch-artifact.sh`, which reads the named artifact by its REST
address with curl: an attempt whose connection stays under 1 MiB a second for 10 s ends
(`--speed-limit`, `--speed-time`), the next one opens a new connection and asks for the bytes
after the last one's (`--continue-at`), and the whole zip is held to the artifact's sha256
digest before it is unzipped. Each attempt prints its bytes, its speed and the TCP segments
the leg retransmitted during it, so the next stall says whether the connection was silent or
slow. Its first read stays actions/download-artifact, which reads in seconds on all but about
one leg in a thousand. The script runs in the step's 2 minutes, with the same directory of
its own as the action's attempt, and reads the artifact the action reads, `<job>-binaries`,
given the calling job's id (`${{ inputs.job }}`). Each caller reads only its
own build's binaries. A re-run uploads them again under the same name, and the action takes the highest id
of the run's artifacts of that name (run 45306887784 held three by its attempt 3, and the highest
id was not the newest by `created_at`), so the script takes that same one and reads its address,
size and digest from it.

## Binaries placement

The job's historical census, before fixturebuckets was included, recorded a maximum of 1 s for
this step (the shard job's measured steps above). The step copies the six binaries on the runner's
disk. The recorded copy took 141 ms for the 106 MB artifact of the unstripped build on a pod,
when the artifact held four binaries; it is not a measurement of the current six-binary artifact.

## Shard executable bits

actions/upload-artifact keeps no executable bit, so all six arrive at mode 0644.
`packages/dispatch/e2e/run-server.sh#server_bin` and run-broker.sh refuse a path that is not executable, and that
refusal would otherwise surface in a stack's own log, far from this cause.

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
## Why every job that runs the suite builds contracts first

WHY EVERY JOB THAT RUNS THE SUITE BUILDS CONTRACTS FIRST.
Playwright loads packages/dispatch/e2e/playwright.config.ts before it runs anything of this suite's own, and that config imports e2e/api.ts, which imports `@legion/contracts`.
Playwright's runner is Node, which takes that package's `default` export condition - `dist/`, which is gitignored - so a checkout that has never built it dies while the config loads, with `Cannot find module @legion/contracts/dist/index.js`.
No hook of the suite can be early enough: `globalSetup` runs after the config has loaded.
A workstation gets the build from `bun run e2e`, which carries `build:contracts`; every job of this workflow that runs Playwright itself builds the contracts before its browser step.
The verified GitHub and two-process witness targets build them themselves, in the copy of their declared files they run in, before their command (`packages/dispatch/BUILD.bazel#_HOST_BROWSER_BEFORE`, packages/dispatch's `build:contracts`), so their jobs build none.
It runs `build:dispatch`, the contracts entries Dispatch imports and no other.
`packages/dispatch/e2e/__tests__/contracts-build-entries.test.ts` holds that list to every contracts
subpath the dashboard and the proof editor import, so it compiles no contracts module Dispatch does not import.
packages/dispatch's `build:contracts` runs the same `build:dispatch`.

## Shard Postgres

What the stacks' databases are, and who runs them, read from the same binaries they use
and before they use them: packages/dispatch/e2e/harness-postgres.ts runs `initdb` once
per run and copies the data directory per stack, and the script starts one of those
clusters and asks it. The suite's own stacks leave nothing behind to read afterwards,
since the run stops them and loses their data directories when it ends
(e2e/global-teardown.ts), so the server version and the extension this job's image
carries are recorded here or nowhere. It also prints the `id` this job's steps run as,
which is what initdb stands or falls on, and times what the provider costs, which is the
figure harness-postgres.ts records for itself.

One script, .github/scripts/dispatch-browser-postgres.sh, called from the alone job's step of
this name. The shard job no longer runs it: each real group target starts its own stacks.
Its head says what each line it prints is for. The argument is the job's stack count, so the
copy time it prints is that job's own.

## File store

The file store the browser suite uploads through: the server runs with
DISPATCH_FILE_STORE_BUCKET set (e2e/run-server.sh reads
DISPATCH_E2E_FILE_STORE_ENDPOINT), so every upload and download the dashboard makes goes
through the store, as production's does. CI ran it as a `docker run` of this
repository's copy of the SeaweedFS image; a job inside a container can neither start a
container nor reach one, so that image's `weed` binary is baked into this job's image
(.github/docker/browser.Dockerfile) and started by the shard wrapper in the background.
A group target picks its own loopback ports for the master, filer, volume server, S3 gateway
and their gRPC listeners with `packages/dispatch/e2e/dispatch-browser-ports.py`; it passes the
master and filer ports to `one-collection.sh` and the S3 port to the harness. The helper also
picks the stub static server's port. These sockets close before the servers bind, so a concurrent
bind can still fail startup; the target must not reuse a server it did not start.
The data directory and log go under the target's private $RUNNER_TEMP.

The three flags after `-dir` are the image's, not weed's own defaults, and they come
with the binary because its entrypoint does not: that image's /entrypoint.sh adds
`-volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024` to every
`server` it runs, and copying the binary out left them behind. `-volume.max=0` is the
one that bites. Without it a volume server takes 8 volumes and no more, the master
grows seven for the first bucket it is asked about, and every later bucket is refused
with `topo failed to pick 1 from 0 node candidates` and
`create 7 volume, created 0: Not enough data nodes found!`. The suite makes one bucket
per stack, so the readiness wait's own bucket worked and ten upload rows of run
42409479235 failed on 502s from the Dispatch server's PutObject, every one of them for
a stack's own bucket.

The two flags after those, `-master.raftHashicorp -master.raftBootstrap`, are this job's own.
A one-node master on weed's default raft elects itself only after about 19 s: the log of
run 45048924209's shard 4 has "Starting RaftServer" at 17:33:08.6 and "is the leader" at
17:33:27.5, and the S3 gateway answers only after that, so the readiness wait below took
23 s at the median of 3,247 shard legs on 2026-11-22 (p90 24 s). With HashiCorp's raft and
a bootstrap of the empty data directory each run starts with, the master is leader within
about a second of its start. Measured with the weed 3.97 binary from that release on a
loaded developer machine, start to an object written and read back: 31 to 37 s with the
default raft, 10.5 to 13 s with these two flags, leader at 1.4 s. Neither flag changes
what the store keeps or serves: the data directory is new in every run, so there is no
earlier raft state to resume.

The flag after those, `-filer.collection=dispatch-e2e-objects`, names the collection the filer writes its own files into, its log among them, which is no bucket's; the store's preparation grows it before the filer stores anything ([the readiness wait](#why-the-stores-readiness-wait-writes-reads-and-deletes-an-object)).

So, for whoever moves the seaweedfs row of .github/ci-images.yaml to a new version:
read that image's /entrypoint.sh again and reconcile the three image flags with its `server`
case, because they are the script's and this job runs the binary without it. The row
pins a digest, so the entrypoint cannot change under this job between bumps, which is
what makes the rule a read at bump time rather than a check on every run. Read it with
`crane export ghcr.io/cybermonklabs/legion/ci@<the row's digest> - | tar -xO entrypoint.sh`.

## The file store's stop

The target stops its store with SIGKILL once the no-growth check has read it, and waits for
nothing: the store is the target's own, it goes with the target's runtime, and nothing reads it
after the check.

A stop signal is the one outcome after which the check asks the store nothing. The signal that
stops a target, Bazel's at the target's timeout, goes to the target's whole process group, the
store included, and SeaweedFS 3.97's master drops its volume server as soon as the store has it,
while the volume server waits out its 10 s. A check that asked the master then read "the master
lists no volume server" and printed it as a file-store error, though the store had served every
row until the signal: `e2e_full_shard_20` in run 50223462540 timed out at 904 s and showed only
that error. After a signal the target runs `one-collection.sh check-log`, the check's read of the
store's log for a growth, and its record `file-store-check.txt` names the step it ran.

A SIGTERM asks for SeaweedFS 3.97's graceful stop, and that stop can outlast any bound a leg can
spare. `weed server`'s interrupt hooks run one after another (weed/util/grace), and the volume
server's (weed/command/volume.go) first stops its heartbeats and sleeps
`-volume.preStopSeconds`, 10 s by default, so that a master can drop its volumes; then it logs
"graceful stop cluster http server" and stops that server through weed/util/httpdown, which
closes the idle connections and waits for every other one, for up to its `StopTimeout` of 30 s.
A connection that the store's own filer or S3 gateway opened to the volume server and never sent
a request on is not idle to httpdown, and it closes only when the volume server's 30 s read
deadline (`-idleTimeout`) ends it, a deadline that already runs during the 10 s sleep.

Measured on 2026-12-11 on a native node of the build cluster, with the image's `weed`, the
target's flags, the real readiness script and the no-growth check before each stop: of 12
SIGTERM stops, 5 took 10.0 to 10.2 s and logged "graceful stop gRPC", and 7 took 29.6 to
29.8 s and logged nothing after "graceful stop cluster http server"; with one more connection
held open that sent no request, 2 of 2 took 29.8 s; a SIGKILL took 0.1 s, 2 of 2.

## Why the store's readiness wait writes, reads and deletes an object

The readiness wait of the target that started the store.
`one-collection.sh prepare` makes the lane bucket and each stack's own (dispatch-e2e-files-worker-N) with `weed shell`'s s3.bucket.create, and a stack sends its bucket no PUT and takes it once a HeadBucket of it answers 200 (e2e/harness-pool.ts's stackBucket).
Then an object is written, read back and deleted, because a bucket is the filer's alone and says nothing about the volume server the objects land in: run 42404500479's job 128499619657 passed this wait with a bucket and then failed ten upload rows nineteen minutes later, every one of them a 502 from the Dispatch server's own PutObject.
A store that cannot take an object now fails here with the log the shard wrapper redirected -- which is what a job in a container has in place of `docker logs`.

Every collection a write of the run can go into is grown before anything is written, so that no write the run makes grows a collection: packages/envoy/internal/tests3/one-collection.sh says why a write must not, and it is the one implementation of the rule, which the Go tests' SeaweedFS server (tests3.Start) runs too.
Those collections are the server's own, `dispatch-e2e-objects`, which the target starts it with as its `-filer.collection` and which holds the filer's own files, and one for each bucket the run writes into, which holds that bucket's objects: the lane bucket and the bucket of each of the group's four stacks.
dispatch-browser-shard-suite.sh names the stacks' buckets once, one for each of its workers, and hands them to Playwright as DISPATCH_E2E_FILE_STORE_STACK_BUCKETS, of which each stack takes the one at its index; it builds the list of collections from them and passes it to the wait script (.github/scripts/dispatch-browser-wait-for-store.sh), which refuses a list that names no lane bucket.
The wait script runs `prepare` once the S3 port answers and before the first write, and `check` after the readiness object; the target's cleanup runs `check` again over its prepared store, and `check` fails on a collection outside the list.

Nothing in `prepare` waits on an event of the filer's metadata subscription.
An earlier form gave the filer a rule that put every path into one collection, and waited for the filer to log a marker it made after the rule.
SeaweedFS 3.97's filer can leave such an event unread, a lost wake-up in its subscription loop, and that wait gave up in CI job 141287676926 ("the filer did not put the rule for tests3 in force within a minute"); the reissue of the marker at each poll that followed was a retry around that cause, not a fix of it.
With no rule, the filer writes a bucket's objects into the collection of the bucket's name and its own files into its `-filer.collection`, and the S3 gateway reads a bucket it has never been asked about from the filer, so `prepare` grows those collections and makes those buckets with no wait on the filer.

Every request to the store has a bound, and every wait ends by its seconds. Each request goes
through the script's s3, under curl's --max-time, and one the store took and did not answer
within it fails readiness at once, by name, rather than holding it to the caller's 180 s bound or
the job's 56 minutes: a store that is still starting refuses the connection at once instead, which the waits try again
a second later. The store's answers come well inside 10 s. By the server's log of each of CI
run 44425048628's four shard legs, the S3 port's first answer and prepare's first request to
the master both came within 0.29 s of the gateway's start, and the bucket, the readiness
object's write, read and delete and check's request all came within 0.07 s. In three starts
with the store held to a tenth of a CPU on a dev box, the slowest answered request took
0.29 s. So 10 s is a store that stopped answering, and one that takes every connection and
never answers fails readiness 10 s into its first request, inside the caller's 180 s bound. The object's write has 15 s, past the 10 s after which the filer
answers 500 to a write that waits on storage being made, so that write is tried again and
`check` names its growth. The waits count seconds, not tries, since a try can take its whole
bound: the readiness wait's 60 tries of a 5 s bound held a store that never answered for
361 s.

Before its first request the wait reads the target's own store log for "Start Seaweed S3 API
Server ... at http port <its S3 port>", which SeaweedFS 3.97 logs only once its S3 listener is
bound (weed/command/s3.go). A store another process left on that port then gets no request and no
`prepare`: the target's own store cannot bind the port, ends with "S3 API Server listener on ...
error", and readiness fails naming the stopped store, with its log. The same two minutes bound
this read and the port's first answer.

The S3 port's wait ends when the store answers, so its bound decides only a store that never
does, and it is this file's rule over the slowest start read: from the first line of the
store's log, the master's start, to `Start Seaweed S3 API Server`, the port's opening. Over 77
starts - every shard leg with a record archive in the last 30 merge-queue runs of ci.yaml (68,
created 2026-11-20 05:31Z to 15:03Z), in its last 30 runs on main (4) and in run 44755108072
(5); the alone job starts no store, and its legs' archives hold no store log - the port opened
16.0 to 23.0 s after the master's start but once: 66.2 s, in run 44755108072's shard (1)
(job 136354712539), whose wait, then 60 tries a second apart, gave up at 60.9 s, before the
port opened. 66.2 s plus 15 per cent is 76.1 s, rounded up to the next whole minute: 2
minutes, which is also the rule's floor. The readiness object's wait keeps its 60 s: it starts
once prepare has seen the volume server registered. With prepare's own bounds
(one-collection.sh's head says how) the script could run 11 minutes on a store that answers
some requests and not others; the caller's 180 s deadline ends it first, well before the job's 56 minutes.
The readiness script uses Bash; the shared collection script stays POSIX sh.

## Shard browser budget

The shard job calls Playwright directly so it serves the dashboard Bazel built
([what the legs take from Bazel](#what-the-legs-take-from-bazel)) without building another.
`bun run e2e` would run Vite again. The run starts
its own servers: `globalSetup` starts this run's stacks on ports the OS chooses and
writes them into the environment every worker inherits, and `globalTeardown` stops them
(e2e/global-setup.ts, e2e/harness-pool.ts). The contracts step, "Build contracts for dispatch e2e", is what
Playwright's own Node runner needs, for the reason that step gives.

The browser step's body, its command, flags and sampler included, is .github/scripts/dispatch-browser-shard-suite.sh.

`.github/scripts/dispatch-browser-shard-suite.sh#--workers 4` is how many stacks this leg starts, one per Playwright worker, each
a harness, a bucket and a Postgres of its own, that last one an initdb and a pg_ctl out
of DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts), this image's PostgreSQL 18
with pgvector and pg_textsearch, whose postgresql.conf.sample preloads pg_textsearch in each
cluster that initdb makes. They are set on the command line, not in this step's `env:`, for the
reason the job's head gives.

The memory and CPU sampler both this job and the alone job run is
.github/scripts/dispatch-browser-samples.sh: MemAvailable and where the CPU goes,
every 5 s for the length of this step, started by .github/scripts/dispatch-browser-shard-suite.sh and read back at the end of it.
Its head says what each reading holds and what it does not; on this job `everything
else` holds the file store too, which runs beside the stacks. Both sample files are
written into the target's record directory, restored from Bazel test outputs before
the upload, beside the stacks' own logs: a file this step wrote into the
checkout would leave it dirty afterwards. The blob report goes beside the list
reporter's output, so a green run reports what it ran too.

The step's budget is `timeout-minutes: 34`, a hang guard: [the Bazel steps' section](#bazel-budgets) says why it is 34 beside the Bazel steps. The 34 are not the maximum plus 15 per
cent of this file's head, because on this step that rule made the limit a verdict on the
runner: the 11 minutes it gave cut shard (4) of run 44985914477 (job 137096923636) with 401 rows
passed and none failed, on a machine that ran them slower than another of the same minute.
How the 34 minutes are read (main's newest full-lane six-leg runs, read on 2026-12-05):

- The legs: the census rule of
  [the shell-rule section](#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget), read
  from the jobs API on 2026-12-05 near 12:30Z at main `650c28c403`. The queries:

    gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=merge_group&created=2026-12-01..2026-12-05&per_page=100'
    gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/dispatch-browser-nightly.yaml/runs?branch=main&created=2026-11-28..2026-12-05&per_page=100'
    gh api --paginate 'repos/cybermonklabs/legion/actions/runs/<id>/attempts/<n>/jobs?per_page=30'

  The newest 12 completed six-leg runs, each with one attempt: run 47510869649 of
  dispatch-browser-nightly.yaml and the 11 runs of ci.yaml's merge groups below, created
  2026-12-05 03:25Z to 10:44Z. There are 72 legs, every one passed, and none ended at the
  18-minute limit, so no leg is counted as cut. A census leg whose step ends at its limit
  counts at that time and is named as cut. The six browser steps' seconds, shard (1) to (6),
  and each run's shard-lane row time:

    run          workflow                       created            (1)   (2)   (3)   (4)  (5)   (6)  row time
    47510869649  dispatch-browser-nightly.yaml  2026-12-05 10:44Z    798   998   793   813  629   655  17,235 s
    47506628300  ci.yaml                        2026-12-05 09:54Z    766  1025  1024   731  993   975  20,217 s
    47506626914  ci.yaml                        2026-12-05 09:54Z    845  1023   812   632  708   985  18,297 s
    47504506878  ci.yaml                        2026-12-05 09:29Z   1048  1022   823   969  966   986  21,333 s
    47496228177  ci.yaml                        2026-12-05 07:52Z    831   955   788   919  809  1010  19,472 s
    47496226028  ci.yaml                        2026-12-05 07:52Z   1048   847   809   767  841   758  18,600 s
    47495844252  ci.yaml                        2026-12-05 07:47Z   1061  1041   744  1061  713   784  19,851 s
    47489224136  ci.yaml                        2026-12-05 06:29Z    763   838   983   969  954   800  19,451 s
    47476720043  ci.yaml                        2026-12-05 04:05Z    971  1001   627  1029  717  1068  19,875 s
    47473905769  ci.yaml                        2026-12-05 03:33Z    825   999   818   863  679   762  18,174 s
    47473135977  ci.yaml                        2026-12-05 03:25Z    831  1006   975   788  814   801  19,120 s
    47473133660  ci.yaml                        2026-12-05 03:25Z    747   917   960   963  826   930  19,580 s

  The browser step: median 843 s, the mean of the 36th and 37th of the 72 sorted legs:
  841 s (run 47496226028, job 145603367127) and 845 s (run 47506626914, job 145636722305).
  Its p90 is 1,025 s (nearest rank, the 65th of 72: shard (2) of run 47506628300,
  job 145636679338); its maximum is 1,068 s (shard (6) of run 47476720043,
  job 145538665601). The same median and p90 readings over the 2026-11-27 legs give that
  reading's 428 s and 502 s.
- Measured, not rescaled. The four-leg guard before this placement, 18 minutes like the six-leg
  reading before this one, was read from four-leg legs of 2026-11-21 and 2026-11-22, each
  rescaled to the balanced leg the time split gives (step = 24.0 s + 0.2549 x row time over 68
  legs of main), a p90 of 534 s. A rescale runs low: the same method over 112 legs of 2026-11-26
  (18.7 s + 0.2610 x row time) put the four-leg p90 at 666 s, and the four-leg arm's own 48 legs
  measured 722 s. So the guard reads the measured legs of the lane at its leg count, scaled only
  by how much the lane's row time has grown since they ran.
- The size: the legs and the row time come from the same 12 runs, so they are scaled by
  nothing: the growth is 1. The shard projects' row time is every non-skipped attempt of each
  row summed as `packages/dispatch/e2e/tools/shard-weights.ts#rowTimes` reads a row, from each
  run's `dispatch-browser-report-1` report.json, over `chromium`, `iphone`, `webkit`,
  `webkit-iphone`, `firefox`, `firefox-download-navigation`, `chromium-plain-http`,
  `chromium-plain-http-sign-out`, `stub` and `stub-phone`. Its median is 19,462 s over 2,980 to
  2,986 rows, from 17,235 s (run 47510869649) to 21,333 s (run 47504506878). The same sum over
  main's 17 runs the 2026-11-28 table was read from gives the 10,623 s this section named then,
  so the lane grew 1.83 times in about a week. Each leg's placement line put these runs at
  18,204 s and 18,226 s by the table read 2026-12-03T13:36Z.
- The factor: 1.75, the slowest runner seen. The leg that was cut ran its 401 rows at a
  per-row median 1.75 times the time job 137096931568 of run 44985911309 took for the same rows,
  started 3 s later (p10 1.42, p90 2.12; 660 s against 391 s of step).
- The drift: 1.115, the worst share of the mean the heaviest of six legs took under a row-time
  table (packages/dispatch/e2e/shard-weights.json) up to 7 days old. Read with this change's own
  code - each table built by `packages/dispatch/e2e/tools/shard-weights.ts#weightsOf` from the
  `report.json` of each run's `dispatch-browser-report-1` artifact, each of the 28 full-lane
  merge-group runs of 2026-11-26 17:03Z to 23:04Z placed by `placeUnits` over its own rows, and
  its legs' actual row time summed - over two tables:
  - the table read on 2026-11-22 08:58Z, 4.3 to 4.6 days before those runs: median 1.104, at
    most 1.115 (at four legs 1.030, at most 1.057);
  - a table of 2026-11-19, 6.7 to 7.4 days before them, from ci.yaml merge-group runs
    44532609614, 44533687876, 44551714993, 44558729067, 44568691866, 44575625234,
    44575705732, 44597478437, 44598907697, 44600595206, 44621611944, 44626977024,
    44632528247, 44632529216, 44632532026, 44633135919 and 44635344846: median 1.038, at most
    1.046 (at four legs 1.044, at most 1.055).

  The drift is larger at six legs than at four: the same error in a table is a larger share of a
  smaller leg. A row no table holds is placed by its project's median row, and placed row by row
  such rows spread over the legs in about equal counts, so the error a table's age brings is
  shared rather than landing on one leg. 1.115 is the worse of the two maxima.
- The result: 1,025 s x 1.75 x 1.115 = 2,000 s, rounded up to 34 minutes, 2,040 s.
- The reading before this one, as history: 18 minutes, from the 72 legs of the 12 dispatched
  full-lane runs of the six-leg measurement arm of 2026-11-27. Runs 45958185479, 45958195928,
  45960398549, 45960386754, 45962639657, 45962651147, 45965076698 and 45965064293 of
  dispatch-browser-nightly.yaml, and 45950654812, 45950666103, 45952714370 and 45952704161 of
  ci.yaml: median 428 s, p90 502 s, maximum 555 s, grown by 1.055 to the 10,623 s of main's
  17 full-lane runs of 2026-11-27 and 2026-11-28: 529 s x 1.75 x 1.115 = 1,032 s, rounded up
  to 18 minutes. Main's lane passed the 11,140 s that reading named for its next read, and at
  18 minutes pull requests' legs were cut at 1,080 s: cybermonklabs/legion#5198's shards (2),
  (5) and (6) in run 47418040698 and (2), (3) and (4) in run 47438973660, and
  cybermonklabs/legion#7075's shard (1) in run 47476614334.
- Beside the census, not in it: run 47491265436 of cybermonklabs/legion#5198 at `4dfc40f9` is
  a pull request's run, not main's. Its browser steps were shard (1) 1,080 s, cut at the
  18-minute limit (job 145591061905), shard (2) 964 s, (3) 953 s, (4) 825 s, (5) 957 s and
  (6) 879 s. No median, p90 or maximum above includes it.
- What the census cannot hold: it takes runs whose commit landed, so a merge group that a cut
  leg failed is outside it. Of the merge groups of ci.yaml created 2026-12-05 03:25Z to 10:45Z
  whose head commit is not on main's first-parent history (101 runs, 42 with shard legs, 176
  legs), none ended at 1,080 s; the longest was 1,057 s (run 47489227520, job 145585588746,
  passed).

What a hang looks like to it. A row cannot hang it: each row ends at its own budget, the 60 s of
`packages/dispatch/e2e/playwright.config.ts#testTimeout` or the longer one a row sets, and the leg goes on. What
reaches 34 minutes, besides a slow leg on a slow runner (below), is a leg that has stopped
running rows - a stack that never comes up in `globalSetup`, a teardown or a blob write that
never returns, a worker that stops reporting - whose log has stopped gaining rows. The runner
cancels the step and names it (`The action '<step name>' has timed out after 34 minutes.`). The
leg's blob report is never written, since Playwright writes it when the
run ends: the always-run upload finds no file (run 44985914477's cut shard 4 logged `No files
were found with the provided path: /__w/_temp/leg-report`), and the merge job says so by name -
reading one's `no blob report arrived from: shard-4` and reading three's `... uploaded no blob
report, so the merged report holds none of its rows` - and fails on the leg's result.

What the guard does not establish. 1,025 s is a p90, not a bound on a healthy leg: the same
factors on the census's maximum, 1,068 s, give 2,084 s, past the 2,040 s cap. So a leg cut at
34 minutes is not by itself evidence of a hang; it is a slow leg on a slow runner or a leg that
stopped running rows, and its log says which.

The suite grows, and the guard with it: the full lane's row time went from 6,792 s on 2026-11-22
to a median 9,086 s on 2026-11-26, and its shard projects' row time to a median 10,623 s over
main's 17 full-lane runs of 2026-11-27 and 2026-11-28, then 19,462 s over the 12 runs of
2026-12-05 above. Read the guard again, from measured six-leg legs, once that row time passes
about 19,860 s, the size at which the p90 leg reaches 1,045.5 s (2,040 s / (1.75 x 1.115)):
19,462 x (1,045.5 - 18.7) / (1,025 - 18.7). The 18.7 s a leg's step takes besides its rows is
the intercept of the 2026-11-26 fit, `18.7 s + 0.2610 x row time`, in "Measured, not rescaled"
above. Rounding 2,000 s up to 2,040 s leaves 2 per cent, and three of the twelve runs already
held more row time than that next-read point (47506628300, 20,217 s; 47504506878, 21,333 s;
47476720043, 19,875 s), so that read is near.

The week is what the guard holds, so each leg says when its table is past it: below its
placement line it prints a `::warning::` when e2e/shard-weights.json was read more than 7 days
before the run, or when a tenth of its rows sit in files the table has no entry for
(`packages/dispatch/e2e/shard-split.ts#tableWarnings`). Either one means
`bun e2e/tools/shard-weights.ts --main 17` is due (`--run <id>` adds a named full-lane run's
report); past the week, at the count split's 1.21 (read at four legs), a p90 leg on that runner
would end near 2,170 s (1,025 x 1.75 x 1.21).

## File store check

The file store's `check` again, over the target's run: no write of the suite grew storage, and
the collections of the list readiness prepared are still the store's only ones
(packages/envoy/internal/tests3/one-collection.sh). After a failed suite as after a green one,
since a write that grew storage is what a failed upload row then needs said by name, and only
when collection preparation passed, since without it there is nothing to check.
Each target checks its own store.
Its two-minute cleanup bound exceeds its own request bounds, 10 s for the master and 60 s for `weed shell`, so a stopped store fails by the request that hung rather than by the cleanup's timeout.


## Shard blobs

This leg's half of the run's report. Always, not on failure alone: the merge job reads
every leg's blob, and a leg whose blob is missing fails it by name.

One directory, not the two-line path this upload carried before the container: only the
first line of a multi-line path is translated into the container's own filesystem - a
`${{ runner.temp }}` is the runner's `/home/runner/work/_temp` where the job writes the
container's `/__w/_temp` - and upload-artifact reported `there will be 1 file uploaded`
for a four-line path whose four files all existed (runs 42407623876 and 42409479235).
The browser target writes blob-report/ and rows/ into one cached output directory, restored before upload, so the
artifact holds the same two entries under the same names, which is what
.github/scripts/dispatch-browser-latest-blobs.sh and the merge job read.

## What the shard job collects after a run

The target's cleanup prints diagnostics in its test log, which the job's log shows only for a target that failed (`--test_output=errors`), and collects them into the directory restored before the `${{ inputs.job }}-record-shard-${{ matrix.shard }}-${{ github.run_attempt }}` upload.
A failed row's trace says what the browser saw; these say what its stack's own servers did, which is
where a stack-only failure (a port, a migration, a server that never came up) is legible.
CI read `docker logs dispatch-e2e-files` for the store before this job ran in a
container of its own; the store's log is a file now, and the stacks' own servers write
beside it. The sampler's two files are already in this directory, which is why the
same artifact carries them in place of the samples artifact this job uploaded before.

The log glob is the run directory e2e/harness-pool.ts made under $TMPDIR, which the browser target
(.github/scripts/dispatch-browser-shard-suite.sh) points at its private $RUNNER_TEMP; mkdtempSync gives the directory a random suffix and each
stack writes under `worker-<its index>/log`, so the glob matches them however many
stacks ran.

Each stack's Postgres log is collected beside them, from `worker-<its index>/postgres.log` (the
binaries provider's `-l`, e2e/harness-postgres.ts). It holds every reset's own lines - `reset:
<phase> …`, each phase's time and the rows each table held at the reset's start (e2e/reset.ts) -
and the plan auto_explain wrote of any statement of a reset that ran slow, so a reset that ran
long names the statement it spent the time in. Those lines are in the server's log alone, at LOG.
What e2e/psql.ts copies to a worker's stderr, which reaches the job's log, is
every WARNING and NOTICE line psql prints for a statement of the worker's session - the reset's
WARNING lines a hung row needs (the backends it ended, the table it waits for and who holds it)
among them, and a notice such as a `drop … if exists` of nothing - but not the warning of the
ROLLBACK the session sends of its own after a failed statement. The browser step keeps the run's
logs whether the leg passed or not (`DISPATCH_E2E_KEEP_LOGS=1`, e2e/global-teardown.ts), so a
green leg's record holds them too, and the target's cleanup
(.github/scripts/dispatch-browser-shard-record.sh) prints each stack's count of resets and its
five slowest.

Always, not `if: failure()`: the config retries a failed row once on CI
(`retries: process.env.CI ? 1 : 0`), so a flaky row passes on its retry and this leg
ends green, and the memory and CPU readings are of the run that passed as much as of the
one that did not.

## Shard traces

The traces of the rows that failed, which the record script does not collect, are cached in the target's
test-results directory and restored before upload. Always, for
the reason that record gives - `if: failure()` would upload nothing of a row that failed
and passed on its retry, the trace the merge job's flake reading exists to explain among
it. The trace it carries is of the attempt that failed: the config's
`trace: 'retain-on-first-failure'` records the first attempt and keeps it when that
attempt failed. A green run's upload is small.

## Alone jobs

The three projects whose rows are read from the wall clock, one machine each. Each leg runs
one worker and names one project, and a wall-clock project takes nothing else with it - it
names no `dependencies` since dispatch://INFRA-1280 - so nothing else is on the machine
while it measures. No shard runs a clock row, since a shard
job's machine cannot hold one still enough to measure. A fourth leg, `chromium-bus`, is a leg
of this job for a reason of its own, which
.github/ci-notes/dispatch-browser.md#bus-leg gives.

Its steps are the shard job's, with three differences - one worker rather than four, the
Playwright command of .github/scripts/dispatch-browser-alone-suite.sh, and no file store on the machine - and their commands are kept
the same everywhere else, so the two can be diffed; the two bodies that are really shared
are scripts both jobs call, the sampler and the PostgreSQL reading, which is part of what
keeps them so. They are not one composite action for the reason this file's head gives.
The container, the `sh -e {0}` rule and the `env:` rule of the shard job's head hold here
too, and so do their reasons.

## Alone budget

This job takes the container because its matrix holds webkit-alone and firefox-alone,
which launch the two engines the image exists for; chromium-alone is a leg of a container
job and rides in it, which is what keeps one job list and not two
(dispatch://INFRA-1443). The shard job's head says what each option is for and why the
digest is a literal.

The browser step's budget of the legs other than chromium-alone, its `timeout-minutes: 3`, which the job's ceiling leaves it beside the Bazel steps ([the Bazel steps' section](#bazel-budgets)), is measured on the full lane.
The lane runs three legs of this job, so there is one run and three legs behind each
figure, in seconds:

  step                                    chromium-alone  firefox-alone  webkit-alone
  Browser-test dispatch dashboard                    116            111           141
  every other step summed                             74             72            82

The latest is run 48080947203, ci.yaml's full lane on a pull request labelled
`lane:dispatch_browser`, after `block-places` and `selection-in-view-cost` joined
`chromium-alone`: chromium-alone's browser step took 159 s (job 147541760988), and in the same
run firefox-alone's took 31 s, webkit-alone's 50 s and chromium-bus's 25 s. chromium-alone's
own budget is derived further down this section, from 367 s.

The rule is in this file's head. The other legs' browser step reached at most webkit-alone's
141 s over these readings and the nine legs below, so 141 x 1.15 = 162 s -> 3 min. A few legs
of each project is a thin reading, and these are the projects whose rows are read from the wall clock,
so a slower machine moves them further than it moves a parallel row. The 15 per cent the rule
adds is what carries that, and a leg that outran it fails the browser step by name, which is a
reading of its own.

The job budget, the alone job's `timeout-minutes`, is the rule's arithmetic, read on sha256:ba003193 and not on the
digest this file pins, for the reason the shard job's head gives, which also says why a
reading taken on that build carries across the rebuilds after it: the figures it replaces
were read at 99bdf09cf435, which pinned the image from before build-essential was added to it
(dispatch://INFRA-1443), over three legs of one run. The two steps that moved most are
`./.github/actions/setup-bun`, 2 -> 20 s, and `Initialize containers`, 38 -> 45 s, the
larger image to pull; neither carries a budget of its own, so both land in the sum that
is this job's whole margin, and the old one left it below what the rule gives.

This reading is the jobs API over every leg of this job at the two heads that pin
sha256:ba003193, every attempt: nine legs, the three legs of the full lane in each of
workflow_dispatch runs 42481269619, 42483357068 and 42487610878 of
dispatch-browser-nightly.yaml. The maximum each step reached over those
nine legs, in seconds:

  step                                                 max
  Set up job                                             2
  Initialize containers                                 45
  actions/checkout                                       9
  actions/download-artifact                              5   (no step: Bazel builds the binaries)
  Make the downloaded binaries executable                0   (no step: Bazel builds the binaries)
  ./.github/actions/setup-bun                           20
  bun install --frozen-lockfile                          9
  Build dispatch dashboard                              35   (no step: Bazel builds the dashboard)
  Read the lanes' PostgreSQL and time its provider       3
  Browser-test dispatch dashboard                       69   (carries its own budget)
  upload-artifact, this leg's blob report                2
  What the run left behind                               0
  upload-artifact, the record directory                  2
  upload-artifact, the failed rows' traces               1
  Post Run ./.github/actions/setup-bun                   1
  Post Run actions/checkout                              1
  Stop containers                                        1
  Complete job                                           1

The three uploads are three steps here too, and the sum below counts each of them:
2 + 2 + 1, not 2.

The most the browser step took over these nine legs is 69 s, webkit-alone's again, under the
141 s of the other legs' readings above, so the pooled maximum the rule reads for them is
still that 141 s.

The browser step was the one step of this job that carried a budget, so the job's budget was
that budget, then 180 s, plus the maxima above of every step without one, which summed to
137 s: 180 + 137 = 317 s, 5 min 17 s, rounded up to 6 minutes.

The shard job's note "THE IMAGE PULL, AT A BUSY HOUR" holds here too, and its leg is this
job's: in run 44213916667 alone (chromium-alone) spent 355 s pulling the image, and the
6-minute budget cancelled it 3 s into its checkout. So the pull is counted at that 355 s, and
the steps without a budget count 137 - 5 - 0 - 35 - 45 + 355 = 407 s: the table's sum less the
binaries' download, making them executable and the dashboard build, which are no steps of this
job since Bazel builds the binaries and the dashboard
([what the legs take from Bazel](#what-the-legs-take-from-bazel)), with the pull at 355 s in
place of its 45 s. Pull-request run 48960447382 read two of them above the table's maxima:
actions/checkout at 26 s (job 150594178574, chromium-alone) and
`bun install --frozen-lockfile` at 18 s (job 150594178582, webkit-alone), against the table's
9 and 9 s. So they count 407 + 17 + 9 = 433 s, which the paragraphs below add up.

chromium-alone runs the wall-clock specs `clockSpecNames` names, and it alone runs
`conversation-large.e2e.ts`, whose three rows read one issue of 3,500 comments that its
`beforeAll` seeds once. On pull-request run 47943619221, at 0fe7764b4d70, chromium-alone's
browser step ran 27 rows in 176 s (23:38:55Z to 23:41:51Z; 2.9 min in Playwright's report),
46 s of it that seed. The other three legs' browser steps took 43 s (firefox-alone), 60 s
(webkit-alone) and 20 s (chromium-bus). Run 48080947203, above, read chromium-alone at 159 s
with `block-places` and `selection-in-view-cost` and without `conversation-large`. So
chromium-alone's browser step has a budget of its own. The first full-lane runs that held all
three of those specs read it at 197 s (run 48605114674) and, after a merge of main, cut it at
its 4-minute budget after 239 s (attempt 1 of run 48695701924); the re-run of that job at the
same head took 224 s (attempt 2, 03:16:51Z to 03:20:35Z), and its whole job 371 s. Every spec
of the leg was slower there than at 197 s, main's own included (`conversation-large` and
`heavy-bodies` 11 per cent each), so the reading is the leg's and not one spec's. From the
longest reading that completed then, 224 x 1.15 = 257.6 s gave the step 5 minutes. Then
`deep-documents` joined the leg's specs with its five rows, and on pull-request run 48960447382,
at 3001de2a450e, the step took 293 s (job 150594178574, 10:26:57Z to 10:31:50Z), and its whole
job 444 s. From that reading, the longest that completed: 293 x 1.15 = 336.95 s, rounded up to
6 minutes. Bazel's timeout on the leg's target must sit above that bound too. The BEP of that
run records `testAttemptDurationMillis` 273680 for `//packages/dispatch:e2e_chromium_alone`, an
attempt of 273.68 s, under `testTimeoutSeconds` 300, Bazel's `moderate`: 274 x 1.15 = 315 s
passes 300 s, so that target takes `long`, 900 s (packages/dispatch/BUILD.bazel). 900 s is above
the step's 360 s, so the step's bound fires first and fails the step by name. The other legs keep
141 x 1.15 = 162 s -> 3 min, which none of them came near: in that run they took 59 s
(firefox-alone), 65 s (webkit-alone) and 44 s (chromium-bus). Their targets keep `moderate`,
whose 300 s is above those 3 minutes. A leg that outruns its budget fails the browser step by
name.

Then the Dismissed timing row (`inbox-dismissed-timing.e2e.ts`) went from eleven counted pairs
after one warm-up pair to thirty-two after six, each page sent to a blank page once its load is
read. Over the 57 chromium-alone legs of ci.yaml's pull-request runs from 11:09Z to 12:24Z on
2026-12-13, before that change, the browser step took 192 to 333 s, median 268 s, and the row
12.4 to 29.2 s over the 55 of them whose blob report holds it. The longest leg, job 151060783510 of
run 49107222212, took 333 s, 29.2 s of it the row. After the change, the row took 37.5 to 63.0 s
over 50 runs of the whole leg, one runner each (all 30 legs of run 49115966595 and the 20 legs run
49119511399 finished before it was cancelled for a newer head; the 63.0 s is the span between the
list reporter's lines for the row before it and for it, which prints it as `1.0m`), and 47.0 s in
the pull request's own leg, whose browser step took 259 s (job 151087963258 of run 49115971593).
So the longest is read as 333 - 29.2 + 63.0 = 366.8 s, 367 s, and 367 x 1.15 = 422 s rounds up to
8 minutes. The added time is the row's own loads: six warm-up and thirty-two counted pairs, each
page sent to a blank page once read, which is the measurement the row needs, so the bound rises
rather than the row shrinking. The timeout of the leg's Bazel target, `long`'s 900 s, stays above
it.

What still holds in CI: Playwright goes on to a `deep-documents` row's next step after a missed
deadline, but the leg's 8-minute step bound bounds the whole leg. The longest, 367 s, leaves that
bound 113 s, so a row that spends more than that on missed deadlines ends the leg at the browser
step, which fails by name.

The job's sum counts the longest leg's browser step, chromium-alone's 480 s, the 433 s above for
the steps without a budget and the three steps before the browser step at their maxima, 32, 32
and 296 s ([the Bazel steps' section](#bazel-budgets)): 1,273 s, 21 min 13 s, 47 s under the job's
ceiling of 22 minutes. Each leg's browser step fires first.

## Bus leg

The fourth entry of the alone job's matrix is the Playwright project
`packages/dispatch/e2e/configurations.ts#busProjectNames` names, `chromium-bus`
(`packages/dispatch/e2e/playwright.config.ts#busProjects`): the rows whose claim is a delivery
Dispatch's outbox makes. An answer goes to each agent its text names, an agent the answer named
that replies in the ask's thread gets the next reply there, and the writing list's answer box
holds its answer to the copy its party gets. They are the rows of the one file
`packages/dispatch/e2e/configurations.ts#busSpecPattern` selects, answer-parties.bus.e2e.ts,
whose box rows run the driver writing-surfaces.e2e.ts runs every other box with.

Why a project of its own. The outbox runs only for a server that has NATS
(`packages/envoy/cmd/dispatch/startup_services.go#OutboxPublishes`), and a server with NATS is another
server for every row of its stack: a mention's send waits for the events before it
(`packages/envoy/internal/dispatch/api/comment_delivery.go#mentionCopyHolderFor`), and
`GET /api/v1/messages/_test/queued` answers 404. So no other row may share the stack, and
`packages/dispatch/e2e/global-setup.ts#globalSetup` refuses a run that selects the bus project
beside any other (`packages/dispatch/e2e/configurations.ts#busRunOf`); every default project
that would see the file ignores it, and the project carries `default: false`.

Why a leg of this job and not a shard leg. A shard leg runs the full lane's projects in one run,
which that refusal turns down, and its four stacks would need four buses; a leg of this job
runs one project on one stack
(`.github/scripts/dispatch-browser-alone-suite.sh#--project="$project" --workers="$workers"`, one worker unless the layout target gives four), which is the
whole of what the bus project asks. Its rows read no clock. Like the three clock projects, it
takes the binaries and the dashboard from Bazel, builds the contracts, and starts one stack's Postgres
without a file store. `packages/dispatch/e2e/__tests__/shard-split.test.ts#shardSuiteScript`
holds the shard script to naming no bus project, and the shard split places none of its
rows. The merge job reads the leg as it reads every alone leg, `alone-share (chromium-bus)` becoming
`alone-chromium-bus`, so the artifact key does not change.

Where its bus comes from. Each stack of a bus run starts one natsd of its own before its
harness (`packages/dispatch/e2e/harness-pool.ts#startPool`), the nats-server of
`packages/envoy/internal/testnats/cmd/natsd/main.go#run`, JetStream on, on a loopback address it
claims for itself (127.0.0.1 off Linux) and a port the kernel chooses, both read back from its
log; the starter is
packages/dispatch/e2e/harness-bus.ts, beside harness-postgres.ts. Once natsd is ready, and
before its address reaches anyone, the starter applies the topology table to it with
`packages/envoy/internal/testnats/cmd/fixturebuckets/main.go#run`, as a deployment's provisioning
step applies it: the Dispatch server makes no stream and exits at boot on a bus with no
ENVOY_NOTIFICATIONS stream. natsd's address reaches both readers as the stack's
`DISPATCH_E2E_NATS_URLS`: `packages/dispatch/e2e/run-server.sh#nats_urls` hands it to the
server as its NATS_URLS, and `packages/dispatch/e2e/fake-envoy.ts#readBusFrames` reads the
frames the outbox publishes on `notifications.agent.>` off it, which the rows read through
`GET /__fixture/bus-frames`; a listener started with no bus answers that read 409, and a row
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
fails on it. The binary is the natsd of `//packages/envoy:dispatch_e2e_binaries`, which Bazel
builds beside the server ([what the legs take from Bazel](#what-the-legs-take-from-bazel)): this
job's container carries no Go, and no second build of nats-server is made. It is in the directory
`.github/scripts/dispatch-browser-built-inputs.sh` exports as DISPATCH_E2E_BROKER_BIN_DIR. A run
outside CI builds natsd once itself, with the caller's toolchain, into packages/envoy/out.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
fails on it. The binary is the one the binaries job builds beside the server
(`.github/scripts/ci_workflow_rules.py#BINARIES_FILLS`),
from the go-browser-binaries objects that job restores, which ci-caches.yaml's fill builds with
the same text, natsd included: this job runs no Go, for the container reason the binaries job's
head gives, and no second build of nats-server is made. It lands in the directory the leg's
script exports as DISPATCH_E2E_BROKER_BIN_DIR
(`.github/scripts/dispatch-browser-alone-suite.sh#DISPATCH_E2E_BROKER_BIN_DIR`), made executable
with the rest. A run outside CI builds natsd once itself, with the caller's toolchain, into
packages/envoy/out.
=======
fails on it. The two binaries are the ones the binaries job builds beside the server
(`.github/scripts/ci_workflow_rules.py#BINARIES_FILLS`),
from the go-browser-binaries objects that job restores, which ci-caches.yaml's fill builds with
the same text, natsd and fixturebuckets included: this job runs no Go, for the container reason
the binaries job's head gives, and no second build of nats-server is made. They land in the
directory the leg's script exports as DISPATCH_E2E_BROKER_BIN_DIR
(`.github/scripts/dispatch-browser-alone-suite.sh#DISPATCH_E2E_BROKER_BIN_DIR`), made executable
with the rest. A run outside CI builds both once itself, with the caller's toolchain, into
packages/envoy/out.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

What it costs. Three rows on one stack: the two answer rows, each an answer through the Inbox
and the outbox's publish and record of it, and the answer box's row, a walk of the writing
list's box with a question back and an answer. Its browser step took 25 s in run 48080947203
(the jobs API's time for the browser step of `alone (chromium-bus)`, the job's name in that
run), under the 3 minutes of the browser step and the 18 of the job that the alone job's
budget gives every leg. That is well under one shard leg, whose browser step took a median
428 s over the legs its budget was read from.

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
## Alone binaries

What the binaries job built, in place of this job's own actions/setup-go
and go-envoy cache restore, which are gone: the shard job's step of this name says why.
This job runs the server out of the same directory as the shard job, through run-server.sh, and
`chromium-bus`'s natsd out of it, through packages/dispatch/e2e/harness-bus.ts; its projects
select no row of packages/dispatch/e2e/broker-approval.e2e.ts, so it starts no run-broker.sh
(packages/dispatch/e2e/harness-real-broker.ts).
The shard job's steps of these names say why each attempt carries its own budget and
directory and why there is a second; the four steps are the same here.

## Alone executable bits

actions/upload-artifact keeps no executable bit, so all five arrive at mode 0644.
`packages/dispatch/e2e/run-server.sh#server_bin` refuses a server that is not executable,
and `packages/dispatch/e2e/harness-bus.ts#natsdBinary` refuses a natsd that is not, and that
refusal would otherwise surface in a stack's own log, far from this cause.

=======
## Alone binaries

What the binaries job built, in place of this job's own actions/setup-go
and go-envoy cache restore, which are gone: the shard job's step of this name says why.
This job runs the server out of the same directory as the shard job, through run-server.sh, and
`chromium-bus`'s natsd and fixturebuckets out of it, through packages/dispatch/e2e/harness-bus.ts;
its projects select no row of packages/dispatch/e2e/broker-approval.e2e.ts, so it starts no
run-broker.sh (packages/dispatch/e2e/harness-real-broker.ts).
The shard job's steps of these names say why each attempt carries its own budget and
directory and why there is a second; the four steps are the same here.

## Alone executable bits

actions/upload-artifact keeps no executable bit, so all six arrive at mode 0644.
`packages/dispatch/e2e/run-server.sh#server_bin` refuses a server that is not executable,
and `packages/dispatch/e2e/harness-bus.ts#busBinaries` refuses a natsd or a fixturebuckets that
is not, and that refusal would otherwise surface in a stack's own log, far from this cause.

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
## Alone contracts

The shard job's step of this name, for the reason it gives: Playwright's Node runner
reads `@legion/contracts` out of a build this checkout has to make before the config
loads, and the entries Dispatch imports are all it needs.

## Alone Postgres

The shard job's step of this name, on this job's one stack: what the image's PostgreSQL
is, who runs it and what the provider costs, read from the same binaries the stack uses.
That step says why it is read here or nowhere, and the script it calls says what each
line it prints is for. The argument is this job's stack count: one copy rather than
four, since this job runs one worker.

## Alone browser budget

The alone job calls Playwright directly so it serves the dashboard Bazel built
([what the legs take from Bazel](#what-the-legs-take-from-bazel)) without building another.
`bun run e2e` would run Vite again. The run starts
its own servers: `globalSetup` starts this run's stacks on ports the OS chooses and
writes them into the environment every worker inherits, and `globalTeardown` stops them
(e2e/global-setup.ts, e2e/harness-pool.ts). The contracts step, "Build contracts for dispatch e2e", is what
Playwright's own Node runner needs, for the reason that step gives.

The browser step's body, its command, flags and sampler included, is .github/scripts/dispatch-browser-alone-suite.sh.

One stack here, not four: it is one per Playwright worker, and this leg runs one
worker, which the command of .github/scripts/dispatch-browser-alone-suite.sh says in
`--workers="$workers"`, 1 unless the layout target gives another, rather than leaning on the
configuration's own default of the same number (`workers: 1`,
e2e/playwright.config.ts). These projects' rows are read from the wall clock, and
three other stacks on the machine would be in the reading. That stack is a harness and
a Postgres of its own, that last one an initdb and a pg_ctl out of
DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts), this image's PostgreSQL 18 with pgvector and
pg_textsearch, preloaded as in the shard job; the binaries directory is set on the command line,
not in this step's `env:`, for the reason the job's head gives.

No file store on this machine, and no DISPATCH_E2E_FILE_STORE_* names: the specs the three clock
legs run are clock specs, and neither they nor the bus leg's spec upload or download anything.
`chromium-alone` runs all eleven wall-clock specs: `agent-workspace-budget`, `agent-workspace-timing`,
`block-places`, `conversation-large`, `deep-documents`, `heavy-bodies`, `inbox-dismissed-timing`,
`nested-directive`, `priority-page-lab`, `selection-in-view-cost` and `textarea-list-newline-timing`
(`packages/dispatch/e2e/configurations.ts#clockSpecNames`).
`firefox-alone` and `webkit-alone` run `heavy-bodies` only.
The Dismissed focus and row-count spec stays in the regular Chromium project.
And `packages/dispatch/e2e/harness-pool.ts#stackBucket` makes no bucket at one stack: it
answers `undefined` on `count === 1`. A store serving nothing would be charged
to the very reading these rows exist for, which is why the `weed` the image carries is
started on the shard job's machines and not on these. A clock spec that later uploads
fails here by name rather than quietly.

The memory and CPU sampler both this job and the shard job run is
.github/scripts/dispatch-browser-samples.sh: MemAvailable and where the CPU goes,
every 5 s for the length of this step, started by .github/scripts/dispatch-browser-alone-suite.sh and read back at the end of it.
Its head says what each reading holds and what it does not; on this job `everything
else` is also the reading that says the machine was quiet, which is the claim these
rows rest on. Both sample files are written into the record directory that the step
"What the run left behind" collects and the upload after it uploads, under $RUNNER_TEMP
beside the stack's own run directory: a file
this step wrote into the checkout would leave it dirty afterwards. The blob report
goes beside the list reporter's output, so a green run reports what it ran too.

The step's budget is 8 minutes for chromium-alone and 3 for the other legs, which
[the alone job's budget](#alone-budget) derives: chromium-alone's 367 s gives its 8, and the other
legs' 141 s gives their 3. The containerised
reading taken on sha256:ba003193 moves neither: the most this step took over the nine legs
listed there is 69 s.

## Alone blobs

This leg's half of the run's report. Always, not on failure alone: the merge job reads
every leg's blob, and a leg whose blob is missing fails it by name. One directory, as
the shard job's upload of this name is and for the reason it gives.

## What the alone job collects after a run

What the run left behind: the stack's own server logs, in the job's own log and collected
into the one directory the `${{ inputs.job }}-record-alone-${{ matrix.project }}-${{ github.run_attempt }}` artifact takes, beside the sampler's two files, which
the browser step already wrote there. No file store runs on this machine, so there is no
store log to collect.

Always, not `if: failure()`: a green leg's logs are worth as much as a red one's here,
since they say what the stack's servers did while the clock was read, and the memory and
CPU readings are also what says the machine was quiet while it measured. These three
projects and `chromium-bus` set `retries: 0` of their own (e2e/playwright.config.ts), so no row
of this job is retried and none is reported flaky.

## Alone traces

The traces of the rows that failed, which the "What the run left behind" step does not collect: they are
under the checkout, so this path needs no translation and stays as it was. A row that
fails fails the leg, and the trace it carries is of its one attempt, which the config's
`trace: 'retain-on-first-failure'` keeps. A green run's upload is small.

## Layout job

The complete nesting-layout specs run apart from the spec groups, in a target and a job of their own.
Deep-document rows live in `packages/dispatch/e2e/deep-layout.e2e.ts`.
The margin regression lives in `packages/dispatch/e2e/margin-ask-layout.e2e.ts`.
Shallow comparisons live in `packages/dispatch/e2e/shallow-layout.e2e.ts`.
They run in the Playwright project `chromium-layout` (`packages/dispatch/e2e/playwright.config.ts#nestingLayoutProject`), which runs no other file.
`chromium`, `iphone`, `webkit` and `firefox` ignore those files, and the full lane's projects in `.github/scripts/dispatch-browser-shard-suite.sh` do not include the project, so no spec group runs one of their rows.
`packages/dispatch/e2e/browser-step-specs.bzl` lists the three files in `E2E_OTHER_STEP_SPECS`, so no group target declares them, and in `E2E_LAYOUT_SPECS`, which the layout target declares.
The project stays in Playwright's default selection, so the duplicate-row and no-browser listings, which name no project, still read every row.
`packages/dispatch/e2e/__tests__/full-lane.test.ts` holds `E2E_LAYOUT_SPECS` to the files the project owns, lists the full lane and the project's own rows, and holds each row to the layout target alone.

The target is `//packages/dispatch:e2e_layout`, a step target of the `browser` class with the identity `e2e-project:chromium-layout`.
Its command is `.github/scripts/dispatch-browser-alone-suite.sh chromium-layout 4`: the alone legs' script, with a worker count of 4, since these rows call no `measureDraw`, which refuses a run of more than one worker.
It runs the project over four workers, one stack each, in the browser image the alone targets run in.
The project sets `retries: 0`.
`packages/dispatch/e2e/harness-real-broker.ts` lists `chromium-layout` among the projects that select their own files alone, so a run of it starts no real broker.
No file store runs, and no stack gets a bucket (`packages/dispatch/e2e/harness-pool.ts#stackBucket`).
The script names its blob report `report-alone-chromium-layout.zip` and its row count `rows/alone-chromium-layout.txt`, the files ci-ok's browser row accounting owes a project target (`packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts`).

In ci.yaml every merge group, train, daily run and named `test-browser` dispatch selects the target ([routes and events](ci-job-targets.md#routes-and-events)); a pull request leaves it out, as its timeout is long ([the pull-request selection](ci-job-targets.md#the-pull-request-selection)).
`.github/ci/test-times.json` holds [its reading](#layout-budget) as the target's `uncached_seconds`, so the packing weighs its leg by it rather than by the job's 90th percentile.
`exclusive-if-local` runs it alone in its `test-browser` leg, and a failed or missing record of it fails ci-ok ([the verdict](ci-job-targets.md#the-selection-and-the-verdict)).

The nightly's `layout` job takes the alone job's steps, in the same container, with the PostgreSQL reading counting four copies, and runs the target by name.
Its blob, record and traces artifacts carry the same leg name, `<job>-blob-alone-chromium-layout-<attempt>` and the like; `.github/scripts/dispatch-browser-run-reads.sh` gives the job the leg `alone-chromium-layout`, so reading one holds its blob and row count against the merged report.
The merge job needs it and its verdict reads its result; it carries no `continue-on-error`.

## Layout budget

The budget follows this file's rule, from the one completed reading of the target on CI's runners.
The reading is pull-request run 50108911372 at 06f0e5898d00, from before its deadline took the target off pull requests: in its `test-browser (2)` leg (job 154504851854), on the browser image `ci@sha256:16a42335` that ci.yaml then pinned, the BEP records `testAttemptDurationMillis` 681251 for `//packages/dispatch:e2e_layout`, one attempt of 681.251 s (17:21:24Z to 17:32:46Z), 46 rows passed and 2 failed.
The two failed rows are the shallow parts that met two corpus documents the server refuses; they ran every other document of their parts, and the refused documents are left out of every run, so the reading holds the work a passing run does.
681.251 x 1.15 = 783.4 s, rounded up to 14 minutes: the target's `deadline` is 840 s, which takes Bazel's `long` timeout of 900 s, so a pull request leaves the target out.
The nightly step's bound also holds Bazel's start before the attempt: in the same leg (job 154504851854), the step "Run this leg's ordinary bazel test" began at 17:19:31Z and its first test attempt, a spec group's, at 17:20:33Z, 62 s later.
Those 62 s also built or fetched the leg's data, which the nightly job builds in an earlier step, so they can only over-state the nightly step's start.
So the step's longest is read as 62 + 681.251 = 743.3 s, and 743.3 x 1.15 = 854.7 s, rounded up to 15 minutes.
The deadline counts the attempt alone, so it fires before the step's bound wherever Bazel's start takes under the minute between them, and its failure names the target.

The nightly `layout` job never ran at that head, since the nightly runs main's tip, so its ceiling stands on measured steps of the alone and shard jobs, which run the same commands in the same container.
440 s for the steps without a budget: the 433 s that [the alone job's budget](#alone-budget) counts for them (its nine legs of nightly runs 42481269619, 42483357068 and 42487610878, the image pull at the 355 s of run 44213916667, and checkout and install at the 26 s and 18 s of run 48960447382), less the 3 s of its one-copy PostgreSQL reading, plus the 10 s of the shard job's four-copy reading of the same script (run 44495468251, job 135462529348, [the shard job's table](#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget)).
2 s for `Build contracts for dispatch e2e`, the shard job's maximum (the same job of run 44495468251).
360 s for the three Bazel steps at their maxima, 32 + 32 + 296 s ([the Bazel steps' section](#bazel-budgets), whose cold run is 49238021681).
900 + 440 + 2 + 360 = 1,702 s, 28 min 22 s, rounded up to a ceiling of 29 minutes, 38 s above the sum.

## Multiprocess rows

The browser target runs the [two-builds rows](#two-builds), [dashboard rows](#multiprocess-dashboard) and [sign-in row](#multiprocess-sign-in) in that order.
Its [Bazel budget](#bazel-budgets) accounts for those three parts together.

The browser suite's two-process mode (packages/dispatch/e2e/harness-processes.ts): two
envoy-dispatch processes against one Postgres, behind e2e/round-robin-proxy.ts, which is what a
rolling release puts in front of a browser. In the two-builds step B serves the previous
release's web dist, so a tab of one build meets the other build's process; in the steps after it
B serves the same dashboard as A. It runs only the *.multiprocess.e2e.ts specs, in Chromium, in a
job of its own so the default suite's job does not wait on the previous release's build and two
more servers. The two-process witness file is the one such spec it leaves out, which runs in a job
of its own as well ([its section](#two-process-witness-job)).

That Postgres is the harness's own, a `docker run` of the image the job's "Pull the multiprocess stack's Postgres image" step pulls, per Playwright run
(e2e/harness-postgres.ts), as the visual job's is, and not a `services:` container. The
harness starts its servers with crash safety off, so no commit waits for the runner's disk.
With it on, merge-group run 44456291758 (job 135332117623) failed here: the disk stopped
answering for about 5 s, the read mark a closed page left in flight could neither commit nor
be cancelled, and the next row's reset could not lock `user_document_reads` within its 5 s. A
service can be given those three settings too, on its `command:` line, as docs-site.yaml's is
(.github/scripts/postgres-service-settings.sh); this job takes the harness's server rather than a second copy of its
settings, and that server loads the stall library below as it starts, which a service,
started before any step has built the library, could do only after a restart. The suite's
row e2e/read-marker-disk-stall.multiprocess.e2e.ts stalls the disk on purpose, through the
library the harness preloads where DISPATCH_E2E_PG_STALL_DIR names a directory
(e2e/disk-stall.ts), and holds this job to the same reset.

## Multiprocess budget

The budgets of the install, dashboard and sign-in steps, and the job's `timeout-minutes` from
them, are measured: GitHub's jobs API over the 397 of the newest 400 ci.yaml runs that could be
read, created between
2026-11-05T04:52:45Z and 2026-11-05T21:06:27Z (268 pull_request, 120 merge_group, 12
push), over the 335 jobs of this name that concluded success. That window is before
cybermonklabs/legion#2771 took ci.yaml's push trigger away, which is why it holds push runs
and a window measured today would hold none; the durations are of the same steps either way.

  step                                                          median   95th    max
  Install Playwright Chromium                                     20 s   34 s  339 s
  Browser-test dispatch dashboard against two server processes   102 s  188 s  202 s
  Browser-test a sign-in across two server processes              11 s   12 s   13 s
  every other step summed                                         68 s   94 s  135 s
  the whole job                                                  207 s  305 s  516 s

The rule, and why the budgets sit on the steps rather than on the job alone, are in this
file's head; this job states only what it measured and what that rule gives here. 202 s x
1.15 = 232 s -> 4 min for the dashboard step, 13 s x 1.15 = 15 s -> the two-minute floor
for the sign-in step, and 4 min for the install step, for the reason
.github/ci-notes/dispatch-browser.md#chromium-install gives.
The job budget is the sum of its step budgets plus the measured maximum of every step
without one. The job's Postgres is the harness's own
(.github/ci-notes/dispatch-browser.md#multiprocess-rows says why), and the step that pulls its
image has no budget and counts at the 120 s the visual job counts its pull of the same digest
at (the time a browser step spent before its stack's first output on the run that found the
need; the pull took 13 s in run 44480885813). The dashboard step also starts the stack's
container and builds the stall library, and its first four runs that did so took 118 s, 114 s,
96 s and 106 s (runs 44480885813, 44501665975, 44528268121 and 44549420195), inside the 202 s
its 4 min derives from. With budgets on the steps, the
`if: failure()` upload of `${{ inputs.job }}-multiprocess-test-results-${{ github.run_attempt }}` still runs, which a cancelled job skips.

The move into this workflow changed none of that: the job runs the same steps on the same
machine, and full-lane run 42316487530 falls inside every figure above - 9 s install,
191 s dashboard, 12 s sign-in, 96 s in the steps without a budget, 313 s whole. The first
full-lane run after this job's Go cache restore moved from go-envoy to go-envoy-test,
42614920253 (job 129152410448), is inside them too - 9 s install, 106 s dashboard, 8 s
sign-in, 96 s in the steps without a budget, 219 s whole - and that restore reads
go-envoy-test-Linux-go1.27.3, 677,668,128 bytes, 22 s of those 96.

In job 144795569993 (run 47255389186, main, 2026-12-04, 4 min 23 s whole) a `bun run build:web`
of this tree took 47 s, beside 73 s for the dashboard step, 13 s for the sign-in step, 10 s for
the install and 13 s for the pull.

The job also fetches main's history, resolves, restores and builds the previous release, and
runs the retention tool and the two-builds rows. In the measured runs the fetch
took at most 5 s, inside the 2 minutes its loop carries, the resolve at most 1 s and the restore
at most 3 s. The build took 0 or 1 s on the 11 runs whose restore hit, and 77 s and 84 s on the
two that missed (jobs 144851068039 and 144852503953). A miss counts at 140 s, the build of one
release (legion-envoy-v35.108.1) in a two-CPU pod on 2026-12-04, which is above both misses and
above the 107 s median of 2026-11-22 (.github/ci-notes/ci-caches.md#the-two-dispatch-builds).
Run 47309483970 (job 144978598086, 2026-12-04) measured this job's build on a miss at 88 s, below
that figure as well, and the rule in this file's head takes the measured maximum, so the 140 s
stays while no run measures a miss above it.
The retention step's 3 minutes and the two-builds step's 5 minutes rest on pod figures too, which
their own sections give.

So the steps without a budget count at 135 + 1 + 3 + 140 = 279 s: every other step, the
resolve, the restore and a missed build. The 135 s is the most every other step took together
when the table above was read, which no reading splits by step, so it stays whole. The step that
finds this tree's web dist ([what the legs take from Bazel](#what-the-legs-take-from-bazel)) has
no reading yet and is in no sum. The job is 2 + 3 + 4 + 5 + 4 + 2 min - the fetch, the
retention, the install, the two-builds, the dashboard and the sign-in steps - plus 279 s and
120 s, 26 min 39 s, under its 33 minutes; [the Bazel budgets](#bazel-budgets) count the three
browser steps as the one target's 10 minutes, beside the three steps before it, and leave 81 s of the
33 minutes. The pod figures - the missed build, the retention walk and the two-builds rows -
are measurements of another machine, two CPUs against the runner's four. Each is above every CI
reading of its step, and the rule takes the measured maximum, so a CI run replaces one only by
measuring its step above it.

The dashboard step keeps the 4 minutes its 202 s derives from. It ran the two-builds spec's walk
and focus rows until the two-builds step took that spec, and it now runs the cross-build spec's
two kept-write rows. Run 47309483970 (job 144978598086) measured the step at 40 s with those two
rows in it, and the 202 s is still the step's measured maximum, so by the rule in this file's head
the budget stays at 4 minutes.

## Why the two-process job fetches main's history and the release tags

The two-process job runs .github/scripts/fetch-main-history.sh before packages/envoy/scripts/build-dispatch-build.sh.
That build reads origin/main, the legion-envoy-v* tags and the history that joins them to HEAD, while the checkout takes this
commit alone. The step fetches main and the release tags with their history but no file contents
(--filter=blob:none, and --unshallow on the one-commit checkout), and git archive fetches a
release's files only when a build reads them, which a restored build does not. The repository is
public, so the fetch needs no token and the checkout keeps none. Each attempt carries 30 s and
the step 2 minutes, and between attempts it ends every git process and deletes the locks a killed
git can leave. e2e/tools/retention-pair.ts reads the same history and tags
(`git merge-base HEAD origin/main`).

## Multiprocess cache

go-envoy-test, restored only, for the go commands packages/envoy/scripts/build-dispatch-build.sh
runs: the previous release's build where its restore misses ([previous build](#previous-build)),
and each candidate the retention step builds ([retention pair](#retention-pair)). Each builds
./cmd/dispatch with cgo on, as go-envoy-test's fill builds, so a release's packages that match
main's are in that entry: measured in a 4-CPU build-cluster pod at main 1cd586b462b, a cgo build
of this tree's ./cmd/dispatch took 6.2 s and compiled one package on a go-envoy-test entry. It
saves none.

## Previous release

The newest legion-envoy-v* release in the history of `git merge-base HEAD origin/main`, the release
production ran before this change, which `build-dispatch-build.sh --previous-release --resolve`
prints without building it, so the restore after it can key the entry on its commit. It is the
release the two-build tests take as their previous build on every run that names none. This
job names no other: a dispatch of ci.yaml that names another previous build runs the release
comparison ([the release route](ci-job-test-x86_64.md#earlier-dispatch-builds)).

## Previous build

Restored only, under the key and the path the x86_64 test legs of ci.yaml restore, written the same:
.github/workflows/ci-caches.yaml's dispatch-builds job fills that entry in main's scope on each
push to main and again once a release is tagged, and every merge group reads it
(.github/ci-notes/ci-caches.md#the-two-dispatch-builds). check_cache_round_trip in
.github/scripts/ci_workflow_rules.py holds this restore to that save as it holds that job's. A save
here would land in the run's own ref, which no later run reads. The build step after it leaves a
complete restored build as it is, and builds the release on a miss, a release tagged since the
last push to main among them. Both stand after the go-envoy-test restore, since the build runs go.
The build's `web/` is the dist the two-builds step serves as B; the job runs neither the release's
server nor its `dispatch` command, which the script builds with it, so a miss pays for those too.

## Multiprocess contracts

The shard job's step of this name, for the reason it gives: Playwright's Node runner
reads `@legion/contracts` out of a build this checkout has to make before the config
loads, and the entries Dispatch imports are all it needs. The steps
"Browser-test the two-builds rows against the previous release's dashboard" and
"Browser-test dispatch dashboard against two server processes" run `bun run e2e:multiprocess:run`,
which makes that build no second time; `bun run e2e:multiprocess`, the command a person runs,
makes it (packages/dispatch's build:contracts).

## Retention pair

packages/dispatch/e2e/tools/retention-pair.ts reads the pair the two-builds step is given, this
tree's web dist as A and the previous release's `web/` as B, file by file (e2e/two-builds-pair.ts).
Where each holds a lazily loaded file the other does not hold with the same bytes, a witness each
way, it builds nothing and its last line is empty. Otherwise it builds the release tags newest
first, below B's own release, with build-dispatch-build.sh into $RUNNER_TEMP/dispatch-retention,
and takes the first whose web dist holds witnesses both ways with A; its last line is then that
build's directory. The step prints the tool's report and hands its last line to the two-builds
step as DISPATCH_E2E_RETENTION_BUILD, so that step's retention rows roll over the build this step
took and build nothing inside the browser step's budget, and where the line is empty they skip
with the pair's verdict as their reason. A walk the tool cannot finish - a candidate whose build
failed, or none down to legion-envoy-v30.11.0 that qualifies - exits 1, which fails the step,
and the tool's stderr names each candidate it tried. It stands after the step that finds this
tree's web dist, which it reads, and after the go-envoy-test restore, since a build it starts runs
go.

The budget: the previous release paired with this tree measured witnesses both ways, so the tool
built nothing and ended in under a second (legion-envoy-v35.108.1's dist against this tree's, in
a two-CPU pod on 2026-12-04). One candidate's build took 140 s in that pod, and 140 s x 1.15 =
161 s -> 3 min. The tool walks down to its floor and counts no candidates of its own (its header
says why), so this budget is its bound in CI: a walk that has to pass over a candidate runs past
it and fails the step by name. No CI run has had to build a candidate, so the pod's 140 s is the
step's measured maximum, and a run whose walk builds one measures the step.

A build stamps its entry chunk with `DISPATCH_BUILD`, then GITHUB_SHA, then the clock
(`packages/dispatch/web/vite.config.ts#__DISPATCH_BUILD__`), and every chunk that imports the
entry carries that stamp in its hash. build-dispatch-build.sh sets `DISPATCH_BUILD` to the commit
it builds, so a release builds to the same bytes in the push to main that fills the cache, in this
job on a miss, and in each candidate the tool builds. A's dashboard, `//packages/dispatch:web_dist`,
carries the constant stamp `bazel` (`packages/dispatch/BUILD.bazel#web_dist`), which no release
carries, so a release that reads the same sources as this tree still pairs with A as two builds
with witnesses both ways, and the tool builds nothing, on a hit and on a miss. That holds only
while the stamp exists: a release and this tree
with the same sources are one build once a change removes `__DISPATCH_BUILD__`, and the tool then
walks down to the newest release whose lazily loaded files differ, which can take many builds. The
budget above re-derives from the first runs after that change.

## Chromium install

No apt in this step at all. Playwright's `chromium` entry in its ubuntu24.04-x64 table
adds no package this GitHub ubuntu-24.04 image lacks, so `--with-deps` installed only
Playwright's `tools` list: the CJK, Thai and Cyrillic font packages and xvfb. Measured
at the merge base in job 127214381394, that was `0 upgraded, 9 newly installed`, `Need
to get 21.1 MB of archives`, plus 12.8 MB of package indexes in `apt-get update`. All
of that is gone, and with it this step's removal of the runner image's chrome-stable
apt source, which it carried only because that source's index intermittently failed
`apt-get update`.

The fonts are not needed: the specs the multiprocess job runs for two processes are every *.multiprocess.e2e.ts there is
but the two-process witness file and the verified GitHub ones --
coedit, cross-build, read-marker-disk-stall, signin and two-builds today
(`packages/dispatch/e2e/configurations.ts#multiprocessSpecs` matches them by that suffix, so a new
one joins without an edit here) -- and they run
headless Chromium and compare no screenshot (none holds `toHaveScreenshot` or
`toMatchSnapshot`), and fonts-liberation and fonts-noto-color-emoji are on the image
already. A row that later needs CJK or Thai glyphs would fail visibly.

The verified GitHub and two-process witness jobs carry no such step. Their targets launch
Playwright's Chromium as `playwright install chromium` lays it out - Chrome for Testing, its
headless shell and ffmpeg at the revisions bun.lock's Playwright names - from a repository Bazel
fetches and holds each archive of to its sha256 (`bazel/chromium.bzl`, the `playwright_chromium`
tool of `bazel/tools/defs.bzl`), so their keys hold the browser's bytes. The repository's
`host-runtime.json` holds the digests of the host libraries Chrome and its headless shell load and
of the host's fonts, so a runner image that changes either gives those targets other keys.

The 4-minute budget: this step downloads browsers only, and Playwright makes up to
five attempts, across its download hosts, inside it. Of the 339 s maximum above,
measured in job 127214381394, 317 s were the Ubuntu mirror serving 21.1 MB at
66.4 kB/s, which this step no longer asks for; Chromium, its headless shell and
ffmpeg downloaded in 6 s there. Healthy today is a 20 s median and a 34 s 95th
percentile for the whole step.

No browser cache here: it would save about 4 s, since the three archives - Chrome for
Testing, its headless shell and ffmpeg - download in 8 to 9 s, and it would add about
250 MiB to a cache store already holding 18.6 GB in 162 entries, where each existing
playwright-Linux- entry is 481 MiB. There is no browser cache anywhere in this
workflow to join: the shard and alone jobs restored one until they moved into the
image that carries the browsers, which took their restores and ci-caches.yaml's
browsers job with them (dispatch://INFRA-1443). This job stays on the runner, because
nothing can make it launch another engine, and so keeps this one download.

## Postgres image

The image the harness starts each Playwright run's Postgres from, pulled here so the browser steps of its job after it do not pay for it inside their own budgets, as the visual job pulls it.
The digest is passed to each browser target and matches the image pulled by its job.
A job's copies must stay the same: a pull of another digest leaves a browser step to pull its own.

## Postgres connections

The stack's connection limit, DISPATCH_E2E_PG_CONNECTIONS, which e2e/harness-postgres.ts would otherwise compile and run inside the browser step.
Two processes fit in it: it is testlimits.FullSizeServerConnections, sized for eight (testlimits.MaxProcessesAtOnce), with the server's superuser reserve on top.
The nightly targets read it from the `connections` program Bazel builds with the stacks'
binaries: `.github/scripts/dispatch-browser-built-inputs.sh` runs it before the target command.


## Two builds

Runs e2e/two-builds.multiprocess.e2e.ts alone, with Dispatch A serving this tree's web dist and
Dispatch B, on this tree's server, the previous release's web dist (DISPATCH_E2E_WEB_DIST_B, the
`web/` of $RUNNER_TEMP/dispatch-previous). B is a release, never a second build of this tree.
Before any row the spec reads the pair file by file and prints its verdict: one build, where the
two dists hold the same files with the same bytes, or two builds, with each direction's witnesses.
Its roll rows stop every process of one build through the stack's control
(e2e/process-control.ts) and have a tab of that build load each of its lazy files from the process
left. Its retention rows roll over the build the retention step took
(DISPATCH_E2E_RETENTION_BUILD) where the pair lacks a witness, and skip otherwise.

It is a step of its own because only this spec reads a B of the previous release. The other
multiprocess specs hold a page to this tree's preconditions: a released page is read-only on a
fleet whose creatable elements grew (`pageWritable`, e2e/cross-build.multiprocess.e2e.ts), and
e2e/schema-switch.multiprocess.e2e.ts needs two servers on this tree's schema. So the dashboard
step after it runs them with B serving A's dist, and e2e/playwright.config.ts runs the two-builds
spec only in a run that names a B. The cross-build targets run against a previous release's
server and dist.

Its Postgres image and connection limit are the dashboard step's, for the reasons the two sections
above give. It sets no DISPATCH_E2E_PG_STALL_DIR, which only
e2e/read-marker-disk-stall.multiprocess.e2e.ts reads.

The budget: run 47309483970 (job 144978598086, 2026-12-04) measured this step at 88 s, with the
retention rows skipped because the pair holds witnesses both ways. The pod figures below are above
that reading, and the rule in this file's head takes the measured maximum, so the 5 minutes stay
from them. In a two-CPU pod on 2026-12-04, with B legion-envoy-v35.108.1's dist, the file took
156 s whole with the retention rows skipped: the walks 43.9 s and 41.1 s, the focus rows 1.3 s and
1.0 s, the rolls 19.2 s and 19.8 s and the missing asset 0.3 s. The two retention rolls add 60 s
where they run. (156 s + 60 s) x 1.15 = 248 s -> 5 min. Those pod figures are of another machine,
two CPUs against the runner's four.

## Multiprocess dashboard

Runs the multiprocess specs through the round-robin proxy with both processes serving A's
dashboard, the `//packages/dispatch:web_dist` the target takes from Bazel: the step names no DISPATCH_E2E_WEB_DIST_B, and
e2e/playwright.config.ts leaves the two-builds spec out of a run that names no B, so the step
before runs that one, and the two-process witness file out of a run that does not name it, which
the two-process witness job runs ([its section](#two-process-witness-job)). `e2e/multiprocess-run.sh` runs the dashboard selection in two concurrent `bun run e2e:multiprocess:run -- --shard=<n>/2` invocations, each with one worker and a stack of its own. Each has a separate test output, Bazel report directory, and, where the caller provides a stall directory, a separate directory for the stall library. Both must pass.
The harness starts one Postgres per shard from the image the "Pull the multiprocess stack's Postgres image" step pulls. DISPATCH_E2E_PG_STALL_DIR is the directory the
harness builds e2e/fsync-stall.c into and preloads into that server, which
e2e/read-marker-disk-stall.multiprocess.e2e.ts needs: on GitHub Actions
(GITHUB_ACTIONS=true) the row fails without it, and elsewhere, an agent's shell
included, it is skipped. The runner's own cc builds it.

## Multiprocess sign-in

Both processes sign people in through the dev OIDC issuer (DISPATCH_E2E_SIGNIN=oidc,
e2e/harness-signin.ts), and its one spec starts a sign-in on A and completes it on B. B serves
A's build, which this spec does not tell apart.
Its Postgres is a second one the harness starts from the same image.
Its run in e2e/multiprocess-run.sh names e2e/signin.multiprocess.e2e.ts: the OIDC profile also
selects the verified GitHub specs (`packages/dispatch/e2e/configurations.ts#verifiedGithubSpecs`),
which run in //packages/dispatch:e2e_verified_github, the [verified GitHub job](#verified-github-rows)'s
target, and not in this job's budget.

## Multiprocess traces

`if: failure()`, which this job can afford where the shard job cannot: its project sets
`retries: 0` (e2e/playwright.config.ts), so a row that fails fails this job and this
upload runs. The shard job's copy is `if: always()` because a retried row there can pass
and leave the job green.

## Verified GitHub rows

The verified GitHub specs (`packages/dispatch/e2e/configurations.ts#verifiedGithubSpecNames`):
UI (e2e/github-line-snippets.e2e.ts), ACCOUNT (e2e/github-account-link.multiprocess.e2e.ts) and
CACHE (e2e/github-snippet-cache.multiprocess.e2e.ts), in a job of their own beside the two-process
job. They are not a step of that job: its 33 minutes leave 81 s
([the Bazel budgets](#bazel-budgets)), less than the verified rows take, and no change raises a ceiling.

The job's target, //packages/dispatch:e2e_verified_github, makes two Playwright runs, each
`DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc` with `--project=chromium --workers=1`, as the
commands of packages/dispatch/e2e/README.md ("The verified GitHub profile") run them: UI and
ACCOUNT first, then CACHE with `DISPATCH_E2E_GITHUB_EVENTS=1`. CACHE runs alone because that
profile changes the server every row of its run meets: the stack gets a JetStream server, both
Dispatch processes take its address and turn their delivery intake on, and the Postgres
notification relay stands between them and Postgres (e2e/harness-github-events.ts,
e2e/harness-listeners.ts). One run with the profile would put UI's and ACCOUNT's rows on that
server, which their commands do not; one run without it would fail CACHE's event rows, which
refuse a run that started no listener (e2e/github-events.ts). Each run names its files, so a
renamed spec fails with no test found rather than dropping out; no row of the three calls
`test.skip`, and ACCOUNT's signed-IAP rows fail by name without the IAP server, so a missing
input is a red row and never a skipped one. Their project retries no row
(`packages/dispatch/e2e/playwright.config.ts#multiprocessProjects`).
The target lists each selection with `--list` before it executes that selection.

Where the target runs.
In ci.yaml it is a `test-x86_64` test the graph selects, tagged `x86_64`, `cpu:16` and `exclusive-if-local`, and not `external`: it runs in the sandbox, with no network, so a run whose inputs did not change takes its result from the cache, and the daily run with no cache compares it ([the daily run](ci-caches.md#the-daily-run-with-no-cache)).
The group, full and named `test-x86_64` routes run it; a pull request leaves it out, as its timeout is long ([the pull-request selection](ci-job-targets.md#the-pull-request-selection)).
Its data are :e2e_data, the run identity script, `_BUILT_DATA` (:web_dist, the built-inputs script and //packages/envoy:dispatch_e2e_binaries) and //packages/envoy:dispatch_e2e_verified_github_binaries, which Bazel builds from the listener, fixturebuckets and cmd/dispatch's Go test binary, //packages/envoy/cmd/dispatch:dispatch_test_inner, which `dispatch_test`'s deadline wraps (its test files, iap_fixture_entry_test.go among them, and every package they import).
Its tools are the declared Chromium and the PostgreSQL 18 tree its stacks start from (`_HOST_BROWSER_TOOLS`), so it carries no `leg-prepare:dispatch-host`, and a leg runs no preparation for it.
It runs in the sandbox through bazel/bun/runner.sh, in a copy of those files with the declared install, and builds the API documents and contracts' dist there first ([why](#why-every-job-that-runs-the-suite-builds-contracts-first)).
Only this target names those binaries, so a change to cmd/listener, internal/testnats/cmd/fixturebuckets or cmd/dispatch's tests reaches it and none of the shard, alone, multiprocess, embedder or visual targets.
In this file's nightly run the verified-github job runs it by name, and the merge job's verdict reads that job's result ([Verdict](#verdict)).
Each run writes its traces under the target's undeclared outputs (`--output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results/<run>"`), which Bazel keeps with the result and a `test-x86_64` leg keeps in its bazel-bep artifact; the nightly job uploads that directory on a failure ([why](#multiprocess-traces)).

## Verified GitHub budget

Every figure below is an estimate, with its basis, except the green runs the browser step's
paragraph names. The rule in this file's head replaces each with the measured maximum of the first
green runs.

The three programs of //packages/envoy:dispatch_e2e_verified_github_binaries build inside the
browser step's `bazel test`, since its target alone names them, after the data step has built the
libraries they share with :dispatch_e2e_binaries. After a cold data step of 132 s, the three took
9 s at `--jobs=4` in a builds-linux Job on 2026-12-14 (run 20261214T231713Z-8daef8607738-70cb), and
the remote cache serves them to a run of a tree an earlier run built.

The browser step's estimate: (62 x 10 + 7 x 15 + 33 + 10) s = 768 s, x 1.15 = 883 s -> 15 min.
62 rows: UI's 19, ACCOUNT's 22 with its six signed-IAP rows, CACHE's 21, each marked SLOW (2 s or
more).
10 s a row is three to five times the 2.0 to 3.6 s that one-process rows of the same harness
took in a two-CPU build pod on 2026-12-08, since each of these signs a person in through the
issuer, links through the fake GitHub and reads through two processes; the runner has four CPUs.
15 s for each start of the signed-IAP pair (six rows start one, and one more row starts one
over the stack's database). 33 s for the two runs' stacks: 13 s, the two-process sign-in step's
longest whole run, for the first, and 20 s for the second, which also starts natsd, the relay
and the listener. 10 s for the two `--list` passes before the two runs.
The step keeps 14 minutes, below that estimate: its three green runs at 60 rows, before the two
newest signed-IAP rows and the cache row's version-2 steps, took 236, 243 and 262 s (jobs
150565085239, 150628048161 and 150708364462 of runs 48949913909, 48969201086 and 48996344198),
and its first green run of all 62 rows took 253 s, of which the target took 230.4 s, in a job of
438 s (job 150787907035 of run 49022360810). A higher bound follows the rule in this file's head
on runs of all the rows, and changes this step's and the job's `timeout-minutes` and this section
together. The build of the three programs above runs inside this step's bound.

The steps with a budget: the browser step at 14 minutes. The steps without one count as the
two-process job counts them: 135 s for the checkout (that job's figure, which also holds its Bun,
contracts, Go set-up and restore, steps this job no longer runs, so an upper bound), and the two
steps before the browser step at the maxima [the Bazel budgets](#bazel-budgets) read, 32 + 296 s:
463 s. 14 min plus 463 s is 21 min 43 s, under the job's 35 minutes, which a change that only
lowers the sum leaves as it is. The Chromium the target launches is fetched inside the browser
step's `bazel test` where the repository cache does not hold it, about 313 MB: the three archives
of a Chromium install, 191, 120 and 2 MiB.

## Verified GitHub environment

The browser step sets no `env:`: the target needs no image reference and no browser install of the job's.
The target inherits LANG, LC_ALL and the run identity's file, LEGION_BROWSER_IDENTITY_FILE, which a
`test-x86_64` leg names (`env_inherit`, `packages/dispatch/BUILD.bazel#e2e_verified_github`).
The browser step passes through `--test_env` RUNNER_TEMP, from which the run identity's reader takes the identity where no LEGION_BROWSER_IDENTITY_FILE names it (.github/scripts/dispatch-browser-run-identity.sh), and GITHUB_WORKSPACE, as this file's other browser steps pass it.

The rest the target's command takes from its runfiles, as every browser target's does
([what the legs take from Bazel](#what-the-legs-take-from-bazel)): its command starts with
.github/scripts/dispatch-browser-built-inputs.sh, which exports, from
//packages/envoy:dispatch_e2e_binaries, DISPATCH_E2E_SERVER_BIN for both Dispatch processes
(e2e/run-server.sh), DISPATCH_E2E_ISSUER_BIN for the dev OIDC issuer (e2e/run-signin-issuer.sh),
DISPATCH_E2E_BROKER_BIN_DIR, whose natsd is the bus of CACHE's run (e2e/harness-bus.ts), and
DISPATCH_E2E_PG_CONNECTIONS, what its `connections` prints; from
//packages/envoy:dispatch_e2e_verified_github_binaries, DISPATCH_E2E_LISTENER_BIN, the webhook
listener CACHE's run starts (e2e/harness-github-events.ts), and DISPATCH_E2E_IAP_SERVER_BIN, the
signed-IAP pair ACCOUNT's rows start (e2e/iap-pair.ts); and DISPATCH_E2E_WEB_DIST, the
//packages/dispatch:web_dist both processes serve.
Its tools (`bazel/tools/with-tools.sh`) set PLAYWRIGHT_BROWSERS_PATH to the declared Chromium
install and PGBIN to the bin/ of the declared PostgreSQL 18 tree, which its script,
e2e/verified-github-run.sh, hands the harness as DISPATCH_E2E_PG_BIN, so each run's stack starts its
Postgres with that tree's initdb and pg_ctl (e2e/harness-postgres.ts's binaries provider) and reads
no image and no Docker. The command names the built-inputs options word by word, not through
`_VERIFIED_GITHUB_BUILT`: packages/dispatch/web/scripts/census/bazel-steps.ts reads a
`bun_script_test`'s command only as a literal list.

## Verified GitHub binaries

//packages/envoy:dispatch_e2e_verified_github_binaries holds what //packages/envoy:dispatch_e2e_binaries
does not: the listener with fixturebuckets beside it, and cmd/dispatch's test binary as
dispatch-iap-e2e, the test-only signed-IAP server (packages/envoy/cmd/dispatch/iap_fixture_entry_test.go),
each built with cgo off as the other programs are (bazel/go/static_binaries.bzl). fixturebuckets
stands beside the listener because no listener creates a key-value bucket it copies:
e2e/run-github-listener.sh provisions the stack's bus with it before the listener starts. The
target's command names the directory to .github/scripts/dispatch-browser-built-inputs.sh with
--verified-github-binaries, which exports DISPATCH_E2E_LISTENER_BIN and DISPATCH_E2E_IAP_SERVER_BIN
from it.

A test binary rules_go builds runs itself again under a reporting wrapper when it finds
XML_OUTPUT_FILE, which `bazel test` gives the target and so every process the harness starts. The
wrapper writes its own report over the target's, and under `--config=ci`'s GO_TEST_WRAP_TESTV=1
it starts the server with `-test.v=test2json`, which the server refuses as an unknown subcommand:
each signed-IAP row then fails. e2e/run-server.sh starts the IAP server with GO_TEST_WRAP=0, so the
server is the process it starts, as with `go test -c`'s binary.

A run outside Bazel, scripts/e2e/dispatch-github-verified.sh, builds the three itself with cgo off.

## Two-process witness job

The rows of e2e/concurrent-witness.multiprocess.e2e.ts outside witness mode, on two envoy-dispatch processes against one Postgres behind the round-robin proxy, both serving this tree's dashboard: the two real-stack controls, each class's one-shape controls (`packages/dispatch/e2e/witness/cases.ts#twoProcessCiControls`), and one case with no measured loss from each class that has one, each in an order whose frames cross the relay between the processes (`packages/dispatch/e2e/witness/cases.ts#twoProcessCiCases`).
Witness mode, which runs every control and every case in every order, runs outside CI.

Why a job of its own.
Its rows are long: each runs two Dispatch processes and their edits through to the check.
The multiprocess job's ceiling of 33 minutes leaves its browser step 10 minutes over a longest run of 431 s, and a ceiling rises only for a step whose measured maximum the sum cannot hold otherwise ([Bazel budgets](#bazel-budgets)), so that step's 15 per cent margin holds only a few such rows, not these.
This job runs on the full lane alone, as the multiprocess job does, and needs no other job, so it starts with the shard legs and runs beside them.

How the file is held to this job.
e2e/playwright.config.ts runs the file only in a run that names it, `DISPATCH_E2E_TWO_PROCESS_WITNESS=1`, or in witness mode, `DISPATCH_E2E_WITNESS=1` (`packages/dispatch/e2e/playwright.config.ts#namesTwoProcessWitness`), as it runs the two-builds spec only where a B is named.
//packages/dispatch:e2e_multiprocess_witness sets the first and names the file (e2e/multiprocess-witness-run.sh: `bun run e2e:multiprocess:run -- --output … concurrent-witness.multiprocess`); //packages/dispatch:e2e_multiprocess names neither, so the multiprocess job leaves the file out.
In ci.yaml the target is a `test-x86_64` test the graph selects on the group, full and named `test-x86_64` routes, tagged `x86_64`, `cpu:16` and `exclusive-if-local`, and not `external`, so a run whose inputs did not change takes its result from the cache; a pull request leaves it out, as its timeout is eternal ([the pull-request selection](ci-job-targets.md#the-pull-request-selection)).
Its tools are the declared Chromium and PostgreSQL 18 tree (`packages/dispatch/BUILD.bazel#_HOST_BROWSER_TOOLS`), as the [verified GitHub target's](#verified-github-environment) are, so it carries no `leg-prepare:dispatch-host`; it runs in the sandbox through bazel/bun/runner.sh, in a copy of its declared files, and builds the API documents and contracts' dist there first.
In this file's nightly run the job runs it by name, with the 21-minute browser-step bound inside its 37-minute ceiling.
The witness collection runs `DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1` with `--project=chromium`, the one project two-process mode declares, and so takes the file with no second variable.

What it reads, and the steps it leaves out.
Both processes serve this tree's web app, the `//packages/dispatch:web_dist` the target takes from Bazel with the stack's Go programs ([what the legs take from Bazel](#what-the-legs-take-from-bazel)), so the step names no DISPATCH_E2E_WEB_DIST_B, and the rows read no previous release, no retention build and none of main's history.
So the job has none of the multiprocess job's fetch, Go set-up and cache restore, resolve, restore and build of the previous release, nor its web-dist and retention steps.
It sets no DISPATCH_E2E_PG_STALL_DIR, which only e2e/read-marker-disk-stall.multiprocess.e2e.ts reads.
Each record names the commit it ran from (`packages/dispatch/e2e/witness/run.ts#sourceCommit`): DISPATCH_E2E_WITNESS_SOURCE_COMMIT where the caller passes one through `--test_env`, else GITHUB_SHA, the commit of the run that executes the target, which .github/scripts/dispatch-browser-run-identity.sh exports from the job's identity file when the test runs and which is no input of its key.
The copy the target runs in holds no git history, so `git rev-parse HEAD`, the record's fallback, answers nothing there, and a run with neither variable records the missing commit as an error.
Its traces go to the target's undeclared outputs (`--output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results"`).
Its other steps are the checkout and the two steps [the Bazel budgets](#bazel-budgets) count before the browser step: it runs no contracts build, Chromium install or image pull, since the target builds its contracts and declares its browser and its Postgres.

The budget, by the rule in this file's head.
No step but the browser step carries a budget.
The browser step carries 21 minutes, its longest run, 1,079 s, plus 15 per cent, rounded up to whole minutes (1,079 x 1.15 = 1,241 s).
That longest is not yet a GitHub run's: it is the longer of two runs of the witness file on two processes outside witness mode (`DISPATCH_E2E_PROCESSES=2 bunx playwright test --config=e2e/playwright.config.ts --project=chromium --workers=1 e2e/concurrent-witness.multiprocess.e2e.ts`) on a build-cluster pod with a 10-CPU limit, 1,079 s and 775 s, the first of which started the stack cold, with all 16 rows passing in both; the job's own runs replace it when this budget is derived again.
The checkout counts at 135 s, the multiprocess job's measured maximum for every step without one that [the embedder job](#embedder) counts for the same steps, which also holds the Bun, contracts, Go set-up and restore steps this job no longer runs, so an upper bound.
The two steps before the browser step count at their maxima, 32 + 296 s ([Bazel budgets](#bazel-budgets)).
21 min plus 135 + 32 + 296 s = 1,723 s, 28 min 43 s, under the job's ceiling of 37 minutes, 497 s left.
That ceiling is the one this job was given before its data moved to Bazel, the sum of its steps then rounded up; the sum fell, and a ceiling rises only for a step whose measured maximum the sum cannot hold, so it stays.

Its test results upload on `if: failure()`, for the reason [the multiprocess job's traces](#multiprocess-traces) give: the project sets `retries: 0`. The upload takes the target's test outputs, the directory `bazel info bazel-testlogs` names for it, since the target's run writes nothing into the checkout.
The merge job needs this job, as it needs every job of this workflow, and its verdict step reads no result of it, as it reads none of the embedder job's: this job uploads no blob report, and a failure of it fails the nightly workflow that calls this one.

## Embedder

The rows that read what the bar costs a model, which no other lane runs. The two tiers of
the command bar are a claim about embeddings - a keystroke makes none and a pause makes
exactly one - and the only thing that can read a count back is the fake embedder
(e2e/fake-embedder.ts) the server calls as it calls Bedrock, under DISPATCH_E2E_EMBEDDER=fake
(e2e/harness-embedder.ts). That switch is the server's, chosen before Playwright starts, so
no project of another lane can carry it and e2e/search-tiers.e2e.ts skips everywhere else.
This job is where it runs.

The nightly's dispatch-browser job, this file's one caller, runs these rows; ci.yaml's test-x86_64 legs run the embedder target wherever a change reaches it.

Its rows upload no blob report, as the multiprocess job's do not: the merge job joins the
shard and alone legs, and this job's own conclusion is what the calling job (the nightly's
dispatch-browser) reads. It is in the merge job's `needs` and in that job's name filter, where it gets a
null leg and is passed over by reading one, exactly as multiprocess is.

The embedder upload uses `if: failure()`.
Chromium retries a failed row, but a row that still fails after its retries fails the job and triggers that upload.


No budget measured on this file's own runs yet, so the embedder job's two step budgets are derived from the multiprocess job's measured steps, which are the same steps on the same machine: its install step's 4 min, and 4 min for a browser step whose two rows run in about 90 s locally.
The job's Postgres is the harness's own, for the reason .github/ci-notes/dispatch-browser.md#multiprocess-rows gives, and the step that pulls its image counts at that job's 120 s.
The job's sum is those two budgets, that job's measured 135 s maximum for every step without one and the pull: 4 + 4 min plus 135 s and 120 s = 12 min 15 s.
The first runs replace these with readings of their own, as this file's head requires.
Beside the Bazel steps the browser step's bound is 3 minutes, under the 4 counted above, and the job counts 4 + 3 min plus 135 + 120 + 32 + 32 + 296 s = 17 min 15 s, under its ceiling of 19 minutes ([the section on the Bazel steps](#bazel-budgets)).

## Embedder contracts

The e2e helpers the specs import read some of contracts' values from its built dist/,
through Playwright's own Node resolution (the shard job's step of the same name), which
takes the entries Dispatch imports alone. The "Browser-test the bar's two tiers against a counting embedder" step runs `bun run e2e:embedder:run`,
which makes neither that build nor the dashboard's; `bun run e2e:embedder`, the command a person
runs, makes both (packages/dispatch/package.json).

## The visual review, its docker run and its budgets

The containerised visual review: every page of packages/dispatch/e2e/review-routes.ts's shot
set compared against a committed baseline, in light and in dark, at a desktop width and two
of them again at a phone width. Eighteen pages and two, so forty comparisons, which is the
number of PNGs under `packages/dispatch/e2e/__screenshots__`.

The full lane only. A snapshot difference holds the merge queue, which is the point: a palette
or a layout regression is refused at the merge rather than found the next morning, and the
nightly tells nobody but the default branch's last committer (that workflow's own head says
so). The cost is that a flaky comparison would hold the queue too, which is why the tolerance
is measured from zero rather than defaulted (packages/dispatch/e2e/visual.e2e.ts).

Why a `docker run` inside a step and not a job-level `container:`. This job needs no container of
its own: the seed its run starts has to stay on the host, where `psql` is, and a page in a
bridge-networked container would reach the harness's 127.0.0.1 listeners over another address and
so be no secure context, so only the Playwright command goes into the image
(packages/dispatch/e2e/visual-run.sh's head says both). Every variable this job's run needs is
exported inside `.github/scripts/dispatch-browser-visual-suite.sh` rather than set in an `env:`,
keeping the same shape as the shard job's browser step.
The browser step's body, those exports included, is .github/scripts/dispatch-browser-visual-suite.sh.

It writes no blob report. The merge job's row accounting reads legs out of the job names with
a capture that knows `shard (N)` and `alone (P)` alone, and it fails the run when the merged
report holds rows no leg printed; the multiprocess job writes none for the same reason. This
job joins `merge`'s `needs:` and the verdict step's pair list instead, which is what makes a
red visual job fail the workflow.

The visual job's budgets, its `timeout-minutes` and its browser step's, are measured, from these runs of this job, in seconds. Later runs do not
make this list stale: it names what the numbers were derived from, and a run that outran a
budget fails the step by name, which is the signal to derive them again.

  step                              job 128655164325  128661965627  128664453706  128713801668  128720753224  129152410516
  checkout                                         8             7             -             7             7             8
  setup-go                                         7             9             -             6             9             9
  the go cache restore                             1             2             -             2             2            17
  setup-bun                                        2             1             -           218           131             2
  bun install                                      5             7             -             3             -             7
  the contracts build                              0             0             -             0             -             0
  the dashboard build                             33            37             -            23             -            30
  the image pull                                  33            26            32            32             -            35
  the browser step                                90           106            78             -             -            62
  the upload                                       1             1             -             2             1             1
  the whole job                                  180           201           163           318           272           172

The rule is in this file's head. The browser step's maximum was 106 s, so 106 x 1.15 = 122 s
-> 3 min, and the job budget was that step's 180 s plus the measured maximum of every step
without one, which is 333 s of the six columns together: 513 s -> 9 min.

The sixth column is the first full-lane run after this job's Go cache restore moved from
go-envoy to go-envoy-test, run 42614920253 (job 129152410516). That restore reads
go-envoy-test-Linux-go1.27.3, 677,668,128 bytes, where the five columns before it read
go-envoy: 17 s rather than the 1 to 2 s above, which is why that row's maximum moved and the
job budget still held.

The browser step then outran its budget, which is this rule's signal to derive it again. Over
the 17 merge-group runs of this job from 2026-11-14T08:40Z to 2026-11-15T06:25Z that passed,
it read 111-179 s, and two runs that day timed out on it at 183 s and 182 s (run 43687635217,
a merge group, and run 43691184536, a pull request). So 183 x 1.15 = 211 s -> 4 min, and the
job budget is that step's 240 s plus the same 333 s: 573 s -> 10 min.

The first of those runs was the only one this job had when these budgets were first written,
and one run proved too thin a sample: 90 s gave a 2-minute bound by the rule's own floor, and
the next run came in at 106 s, 14 s inside it. A third run then read 78 s, so the spread of
the browser step is 78-106 s over three runs and the 15 per cent the rule adds carries the
rest.

The job budget was 5 min on the first three columns, where setup-bun read 1-2 s because the
runner image carried the pinned Bun. The last two columns are runs during a GitHub release
CDN outage on 2026-11-08, where that same step downloaded Bun in 218 s and 131 s, and the
5-minute job budget cancelled both jobs - one in `setup-bun`, one in the dashboard build -
before any step budget could fire. That inverts this file's rule, which says the job budget
is the backstop that never fires first, so it is re-derived above from the maximum those
runs measured. A download this job does not control may not decide a required check.

The step "Pull the stack's Postgres image" was added later, for the reason
.github/ci-notes/dispatch-browser.md#visual-postgres gives,
and its pull is counted at the 120 s the browser step spent before the stack's first output
on the run that found it: 240 + 314 + 120 = 674 s, 11 min 14 s, rounded up to the 12 minutes
it had. The reverse-order browser step this job ran after it, with its own 4 minutes, is gone:
the section on the guard that took its place says why.

#4383 counted the steps without a budget at 314 s, the five columns' figure before the sixth
was added (240 + 314 + 120 = 674 s), where #2856 had already re-measured them at 333 s over the
six columns above, the sixth being run 42614920253 (job 129152410516). So the sum is
240 + 333 + 120 = 693 s, 11 min 33 s, and the budget stays 12 minutes. Three rows of that table
are no steps of this job: the dashboard build (37 s at its maximum), the Go set-up (9 s) and its
cache restore (17 s), since Bazel builds the dashboard and the server
([what the legs take from Bazel](#what-the-legs-take-from-bazel)). The steps without a budget
total 333 - 37 - 9 - 17 = 270 s. The browser step, those steps and the container pull sum to
240 + 270 + 120 = 630 s, and with the API types' generation (2 s) and the three steps before the
browser step (32, 32 and 296 s) 992 s, or 16 min 32 s, 28 s under the job's ceiling of 17 minutes
([the section on the Bazel steps](#bazel-budgets)).

## Visual contracts

The e2e helpers the visual specs import read some of contracts' values from its built
dist/, through Playwright's own Node resolution (the shard job's step of the same name,
which says why no hook of the suite can make this build, and why the entries Dispatch
imports are the ones it builds). The run inside the container reads it from this same
checkout, mounted there at its own path.

## Visual browsers

No Playwright install and neither browser cache: the image the "Pull the pinned Playwright copy" step pulls carries all three
engines at the Playwright version bun.lock pins, which is what makes its shots the ones
a person's `--update-snapshots` takes.

## Visual image

The copy in ghcr.io/cybermonklabs/legion/ci (.github/ci-images.yaml), named by the one
digest packages/dispatch/e2e/visual-run.sh runs, pulled here so the run of the "Browser-test dispatch dashboard against its baselines" step does not
pay for it inside the browser step's own budget. A failed pull is a fault of this
repository's own package, so it fails here and says so.

## Visual Postgres

THE STACK'S POSTGRES IMAGE, PULLED HERE FOR THE SAME REASON. e2e/harness-pool.ts's
startStack starts the stack's PostgreSQL with a `docker run` of DISPATCH_E2E_PG_IMAGE, the
digest the browser step exports (.github/scripts/dispatch-browser-visual-suite.sh), and a pull the runner had not made yet counts
inside that step's 4 minutes. On #4129 (run 44215262087, job 134503540243) the step
spent 120 s before the stack's first output, where five green visual jobs (134499880849,
134479592234, 134451447710, 134451520100, 134547177192) spent 7 to 15 s, and the step ran
past its budget at 250 s. Its log does not time the pull apart from the rest of that
start, so the 120 s is the bound this pull is given, not a measure of the pull alone. The
digest is written twice, here and in the browser step's script, and the two must stay the same:
a pull of another digest here leaves the browser step to pull its own inside its budget again.

## Visual writes

One seed serves the whole visual run, so a page that wrote to the corpus as it drew would change
what every row after it compares, and a baseline would hold another row's write. So no row's page
may write: e2e/visual-guard.ts, installed on each row's page before it navigates, stops every
request to `/api/` or to the sign-in routes beside it (`/auth/`) with a write method, every
document-socket frame that would change a document
(a Yjs update, or a sync reply whose structs or deletions change it), and every live-socket frame
that is no subscribe or unsubscribe, and the row then fails with the list of what it stopped, by
its own name. A read mark passes only exactly as the seed wrote it before any row
(`markWhatTheShotPagesRead`, e2e/review-seed.ts, which writes the marks into the seed file): a
reply the seed marked read, the spec's read at the version the seed wrote. Any other version, a
lower one moving the read back included, is stopped. The editor's own stamps as it loads a
document - a heading's id, an ordered list item's label, which Milkdown derives from the text and
no rendering carries - are dropped without failing the row: the guard reads each frame against the
server's document as the page was sent it and drops one that changes only those
(`changesOnlyDerived`, packages/proof-editor/src/sync-wire.mjs, the classifier the editor's own
pending-edit store reads). The first run of the guard stopped an update of 34 to 54 bytes that each
of four documents sent as it loaded, with no person typing (job 137537803811).

What a page cannot stop is a write the server makes while it answers. Three things close that.
Each row resolves every API read its page made to the GET route the table serves it by (the
committed OpenAPI document, which openapi_test.go holds to the table, a literal segment over a
wildcard), and fails on a read of a route, or of no route, on a sign-in read, and on a live view
kind, that packages/envoy/internal/dispatch/api/testdata/visual-shot-reads.json does not name. The
Go test TestTheVisualShotReadsWriteOnlyTheirCaches (visual_shot_reads_test.go) sends every route
that list names as the dashboard does, signed in with a session cookie, runs what GET /auth/whoami
runs (the cookie's identity and the event feed's head, on a server whose event horizon nothing has
built yet, as the page's first read finds it), and subscribes every view kind it names on GET
/ws/live; it reads every statement each read, each view and the work they detach run, through
read_only_token_test.go's tracer of a request's statements (markedStatements, writesOf). A read
may write the display-tree cache, the sign-in read nothing, and a live view the event horizon and a
deploy run's warning record, each a table that test sees written on that channel; any other write
fails it by the read or view and the table. It opens and closes a document's room as a page does
and holds the room to writing nothing. And the seed waits, before any row draws, until the
document service owes no document a settlement, and holds that the corpus records no check result
and no pull request's
head (`awaitNothingOwed`, e2e/review-seed.ts): an owed settlement runs when a page opens the room
and writes a version the shot would draw, and a result's commit is one the Verification tab's read
asks GitHub the pull request of, writing what it learns.

This replaces a second run of every row in reverse order, on a new stack and a new seed, about 67
s a job (p50 of 2026-11-22's full-lane runs). That run caught a write only when some later row's
shot happened to draw it, and could not say a row passes alone; the guard names the row that
wrote, whatever any other row draws, and stops the write before any other row can see it.

## Visual uploads

Always, not on failure alone: a reader of a green run wants the report too, and a run
that wrote a baseline no tree holds yet - a route this layer gained - leaves it here,
which is how that file reaches the pull request from a machine with no container. It
holds the run's results under test-results.

## Visual archive layout

The last pattern matches no file in THIS job and is not dead: it is what fixes the
archive's layout. This job runs one stack, and for one stack e2e/harness-pool.ts
leaves `logDir` unset, so the harness writes to stderr and no `worker-*/log/*.log`
is ever created. upload-artifact takes the archive root from the least common
ancestor of its patterns' search paths, so this `${{ runner.temp }}` pattern is what
keeps that root at the runner's work directory and the repository path inside the
archive. That path is the one e2e/visual-run.sh prints on a failed run, and the one
its header sends a reader to who takes a baseline from this artifact.
Delete it as unused and `test-results` moves to the top of the archive, off that path.

## Report merge

What the legs together ran. It joins every shard's, every alone leg's and the layout job's blob
report into one report, publishes four readings of it - the rows, the flake rate, the legs that
did not succeed and the row durations - and gives the run's verdict.

When the shard, alone and layout jobs were all skipped, no blob report is owed, so the merge job skips.
Standalone jobs still decide the called workflow's result directly: their failure or cancellation cannot become success because the report merge skipped.

`!cancelled()` prevents the report job from surviving a cancelled run.
`always()` reaches further and costs: it is not cancelled when the run is, so a run that was
cancelled would hold this job in the queue and then run it, and the run would stay in progress
behind it. The step-level `if: always()` inside this job are a different
thing and stay: a step's condition is about the steps before it, not about the run.

## Merge dependencies

The merge job waits for the shard, alone and layout blob reports and the multiprocess, verified
GitHub, two-process witness, embedder and visual jobs. Its verdict reads the shard, alone,
multiprocess, visual, verified GitHub and layout results.

## Merge runner

This job runs on arm64. It runs JavaScript actions, `bunx playwright merge-reports` and two
scripts over gh and jq, with
the runner image's own node, python3, gh and jq. The one toolchain it installs is Bun, from
the aarch64 row of .github/actions/setup-bun that tool-fallback.yaml's tool-fallback-arm job
proves. Playwright's report merge starts no browser. At busy
hours the x64 pool held this 35-second job for about 35 minutes (run 44126172228 on
2026-11-17), and it holds every browser run's verdict, after the legs.

## The merge job's measured steps and its budget

The budget is measured. Over the 32 concluded `dispatch-browser / merge` jobs of the last
43 completed ci.yaml runs, read from the jobs API on 2026-11-08, the job's maximum is
34 s: job 128737694112 of run 42481906495, 12:57:25Z to 12:57:59Z. The 37 s this comment
carried before was measured on another branch and is replaced by that sample.

Each step's own maximum over that sample, summed, is 40 s: Set up job 2 s, checkout 9 s,
setup-bun 3 s, `bun install` 7 s, Download every leg's blob report 2 s, Take the newest
attempt 0 s, Merge the legs' blob reports 3 s, Upload the merged report 3 s, Reading one
4 s, Reading two 1 s, Reading three 1 s, the verdict step 1 s, the ci-ok report step, which the
job ran then, 1 s, Post
setup-bun 1 s, Post checkout 1 s, Complete job 1 s.

One step carries a budget of its own: "Reading one, the rows", which calls
.github/scripts/dispatch-browser-run-reads.sh and so waits on gh-read.sh's ladder. The
ladder bounds transient failures rather than measuring them: up to three attempts, each bounded
by `timeout 30`, with waits of 10 s and 20 s between them. A bound takes no 15 per cent.
The paginated read supplies no selected response for a rate-limit decision. An unclassified
attempt that exits 1 still reads GitHub's rate_limit route, bounded by its own `timeout 30`.
Separately, the failed trace's validated final response supplies permanent-answer evidence.
A known permanent refusal stops before a budget probe, ladder pause or restart.
The helper returns 77, which this reader converts to its existing status 1 and one contextual
error, without an output file. A headerless secondary limit still retains the transient ladder.
Thus 30 + 30 s per attempt and 3 x 60 + 10 + 20 = 210 s remain transient upper bounds.
The step also runs packages/dispatch/e2e/tools/leg-rows.ts over the shard legs' row lists.
Its configured budget remains four minutes, above the transient ladder bound.
The rule's two-minute floor does not bind.

A spent API budget is not in that bound: when the rate_limit route shows the core budget this
read spends at 0, gh-read.sh's gh_wait_reset waits for its reset only when that falls at least
30 s before this step's limit and the job's, which the job's env passes as JOB_TIMEOUT_MINUTES
and the step's as STEP_TIMEOUT_MINUTES, and otherwise fails the step at once, naming the wait
and the limit. So the wait never outlives either budget, and the budgets need no room for it: a
step that would have to wait past them fails by name instead, and a re-run after the reset
reads the jobs again. A secondary rate limit is not waited for on this read: GitHub names its
wait in the answer's retry-after, which a paginated read leaves unread, so it is one of the
ladder's failed attempts.

So by the rule in this file's head the job's budget is the sum of its step budgets, that
one step's 240 s, plus the measured maximum of every step without one: 40 s less reading
one's 4 s is 36 s, and 1 s for "Report a refused blob download as a refused read", which
runs one `echo` and has no measurement of its own - 1 s is what this job's other
one-command steps measure. 240 + 37 = 277 s, which is 4 min 37 s, so 5 min. The job's
budget is above the step's, so the step's own budget fires first and names the step,
which is the reason this file's head gives for putting budgets on steps.

What that sample does not hold: no browser step failed in any of those runs, so no blob
report in them carries a failed row's trace, and the download, the merge and reading
three's per-leg merge all grow with those. A job cancelled at this budget gives no verdict,
so the run is red and read again from the jobs API; it cannot pass a verdict it never
reached.

## Why every leg's blob report is downloaded without merge-multiple, and the two layouts it lands in

Every leg's blob report and row count. A leg's artifact holds a blob-report/ directory, a
rows/ directory or both (a leg whose browser step wrote a count and no blob uploads rows/
alone), so the zips land together and the counts land beside them rather than among them:
`merge-reports` reads the zips of the directory it is given.

No `merge-multiple`, so when more than one artifact matches, each is extracted into a
directory named for it (dispatch-browser-blob-shard-1-2/blob-report/report-full-shard-11.zip, for the dispatch-browser caller)
and the step "Take the newest attempt of each leg's blob report" can tell the attempts
apart. A run's artifact list holds every attempt's artifacts and this pattern matches
them all; two attempts of one leg hold the same inner paths, so merging them into one
directory let one attempt overwrite the other in an order nothing fixes.
The pattern starts with the caller's id, the workflow's `job` input, as the shard and alone
jobs' upload names do, so the legs of two callers in one run would never join.

When exactly one artifact matches, the action extracts it into `path` itself, with no
directory named for it: v8.0.1's src/download-artifact.ts, at the pinned 3e5f45b2, writes
into `path` when `merge-multiple` is set or when `artifacts.length === 1`. blobs/ then
holds that artifact's blob-report/ and rows/ (blobs/blob-report/report-full-shard-11.zip). How
many artifacts the pattern matches, over every attempt of the run, is the run's - one leg
that uploaded a blob on one attempt makes one - so that step reads both layouts, and takes
a lone artifact whole: one artifact is one leg at one attempt, and there is nothing to
choose. That layout holds no artifact name, so no prefix is read there: the pattern is
the caller's own, so the one artifact it matched is that caller's.

## Refused blob download

A download `actions/download-artifact` could not complete is a failed read of the run's
artifacts and not a failed browser row, and the download step's own message says only
that the download failed: three merge jobs of pull request #2983 were first investigated
as test failures because of it (jobs 128735037875, 128729862923 and 128724678335, each
carrying `##[error]Unable to download artifact(s): Unable to download and extract
artifact: Artifact download failed after 5 retries.`, read 2026-11-08). This step says
which of the two it was and exits 0, the "Download every leg's blob report" step having already failed the
job. The script reads GITHUB_RUN_ATTEMPT, which Actions sets, so this step needs no
`env:` block and no token; it names the download step and that attempt and nothing
else, the action's own call and retries being in the download step's error line and
not anywhere this job can read.

This step is kept rather than deleted in favour of reading one's refused-download
branch (the download concluded `failure`), which names the refused download too, because
a run whose jobs read is refused as well exits reading one at its own refusal and never
reaches that branch, and then this step is the only line that names the refused download.

## Latest blob attempt

The newest attempt of each leg, and no other, into one directory of the shape that the steps
"Merge the legs' blob reports into one report", "Reading one, the rows" and "Reading three, the leg exits with no failed row" read. A leg a failed-only re-run did not run keeps the attempt that ran it, which
is what a failed-only re-run itself does with each job's result; the
script's head says what two attempts of one leg did to a merged report when they were
downloaded over each other. It runs from $GITHUB_WORKSPACE, this step's own directory.
Where several artifacts matched, its log names the attempt it took for each leg; where one
matched, it names the files it took. The third argument is the caller's id, the workflow's
`job` input, whose blob prefix the download step matched.

The step's id, `select-blobs`, is how "Reading one, the rows" reads its conclusion beside the
download's. Reading one reads only this step's directory; this step runs only after a download
that succeeded, and the merge step only after this step succeeded. So a leg is named as having
sent no blob only when both steps succeeded. A failed download's error keeps its own message,
the refused read that the section above describes, and the notice lists the legs it read
nothing of. When the download did not complete in another way, or this step did not complete
after a download that did, reading one names that step and how it ended, says that the job made
no merged report, and names the legs whose blob and whose count it did not read, claiming
nothing about whether those legs uploaded. Run
44754426131, attempt 1, is why: the job's limit cancelled its `bun install`, both steps were
skipped, and reading one named four shards as having sent no blob, though each blob had been
uploaded before the job started.

## What the merged report's three outputs are for

The JSON report is the one packages/dispatch/e2e/tools/check-slow-rows.ts reads, and
this merged report is now its source: one run's rows, from every leg, in one file. The
HTML report is for a person; the list reporter prints the run's result into this step's
own log. It reads the selected directory the "Take the newest attempt of each leg's blob report" step wrote, which holds one attempt
per leg. The three output paths are exported here rather than in an `env:` block, for
the reason the shard job's head gives.
The step's body, those exports included, is .github/scripts/dispatch-browser-merge-reports.sh.

## Reading output

Reading one. Each reading is written to the step summary, for a person, and printed as a
`::notice::` line, for a script reading the log: the two readers want the same figures in
different places.

## Why a leg that exits red with no failed row is named apart

Reading three. A leg that ended red with no failed row in the report died outside the
suite - a budget, a runner fault, a step before the browser step - and that is a different
fault from a failing row, so it is named apart.

## What reading four measures, and which rows it reads

Reading four. What a row of each layer costs, which nothing published before: the merge
job printed rows and the flake rate and no duration statistic at all, so
dispatch://INFRA-1407's k1 and dispatch://INFRA-983's R13 had no repeatable command to
read. The two classes are the `stub` and `stub-phone` projects' rows and every other
row, which is what "the project or tag the configuration gives them" names after that
change.

Read from the merged report's passing results alone, as the per-test budget in
e2e/playwright.config.ts is: a failed row's duration is the time it took to fail or to
reach its timeout, which says nothing about what the row costs, and a skipped row's is
not a run at all. A retried row contributes each attempt it passed, which is one.

## Verdict

The verdict, which the four readings ("Reading one, the rows", "Reading two, the flake rate", "Reading three, the leg exits with no failed row" and "Reading four, the row durations") do not give: they report, and this fails. Two
of the job's four failures are here - an upstream job that neither succeeded nor was
skipped, and a failed row in the merged report - and the
other two are in reading one, where they are found: a missing blob, and a row of the
selection that no shard leg ran or that two ran.

The verdict reads the shard, alone, multiprocess, visual, verified GitHub and layout results. The
embedder job uploads no blob report; its failure fails the called workflow directly.

## Flake rate

Reading two reads only the merged JSON report, with `jq`.
A flake is a row that failed and passed on its retry, which only the report of the whole run holds.
