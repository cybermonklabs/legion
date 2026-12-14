# Notes for the download-retry lanes' steps

The derivations and the history of `.github/workflows/ci-job-download-retry.yaml`, which points
into this file with `# why:` lines. A value's own arithmetic stays beside the value. What the
jobs' rigs are and how they work is in `.github/ci-budgets.md`, "The download-retry job's rig" and
"The download-retry-images job's rig"; the second rig serves the download-retry-images,
download-retry-images-apk and download-retry-images-worker jobs.

## The four jobs that prove the retries run only in a hand-started run

The proof lanes run only in a run of `.github/workflows/ci.yaml` started by hand with
`download-retry=true`:

```sh
gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f download-retry=true
```

The optional `download-retry-scope` choice defaults to `all`, which runs all four child jobs:
download-retry, download-retry-images, download-retry-images-apk and download-retry-images-worker.
Use `images` to run the three image jobs, download-retry-images, download-retry-images-apk and
download-retry-images-worker, without the sites job download-retry:

```sh
gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f download-retry=true -f download-retry-scope=images
```

Use `images-main` to run only download-retry-images, with its existing setup, Envoy, held-port,
`browser` and `browser-apt` builds:

```sh
gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f download-retry=true -f download-retry-scope=images-main
```

Use `omp-payload` to run only the existing `recover-omp-github`, `recover-omp-assets`,
`recover-go-index` and `recover-go-zips` start/action/report groups and the three image jobs that
`images` runs: download-retry-images, download-retry-images-apk and download-retry-images-worker:

```sh
gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f download-retry=true -f download-retry-scope=omp-payload
```

This scope excludes the stall and other sites arms and ordinary CI jobs.
Both OMP actions still validate the checksum, extract the archive and execute its version command.
Both Go module arms still run `go -C packages/envoy mod download` with no module cache restored,
and still empty the module cache between them, so the fault meets modules the runner lacks.
Setup-go runs for both scopes, because both run the Go module arms.
The image jobs run whole, with their existing builds, host lists, probes, 60 s faults, controls,
bounds, reports and cleanup.
The scope refuses `every-job`, `two-builds-previous` and `formal-models-deep` alongside the enabling flag.

Scope alone starts no proof lane, even beside `every-job=true`, and does not suppress ordinary CI.
The `all`, `images` and `images-main` commands still run the jobs ordinary dispatch selection admits
for that ref; `omp-payload` with `download-retry=true` alone limits the workflow to the proof.
These commands use the workflow files at that ref.
The omp-payload plan records `scope: omp-payload`, retains the actual event and comparison base, and
requests no ordinary configured population.
The root also excludes its native test, envoy-go and envoy-go-race-docs fallbacks and its always-run jobs.
The browser and pgvector image callers put this scope's guard in their failed-planning fallback.
Successful planning already selects neither image; keeping each planner output as its own disjunct
lets the image-trigger validator trace its coverage without an exception for the proof scope.
ci-ok still requires successful planning and the selected proof caller, while accepting those
explicitly excluded jobs' skips.
Its pass line says that ordinary CI was not selected.
An omp-payload run reports `ci-ok (dispatch)` even on main and never reconciles other ci-ok checks.
The other scopes retain their existing names and accounting.
No filter, label, merge group, scheduled run or dispatch without the enabling flag starts the proof.
A hand-started run at a pull request's head drives that head's checks #0946ed09, #23856666 and
#55bc6685 (dispatch://INFRA-1545, T7); an omp-payload result covers only its selected components.

The two lanes took 118.6 minutes at the 90th percentile over the 30 successful attempt-1 runs
of the retry pull request through 2026-11-23 (run 44624765546).
They run in no pull request, merge group or daily scheduled run: R3 of
`dispatch://INFRA-4858/spec` bars a pull-request job of 45 minutes or more, and waiting for the
proof in the merge queue would hold every group behind it for about two hours.

The `changes` outputs `download_retry` and `download_retry_images` require
`inputs.download-retry`; `download_retry_sites` also requires scope `all` or `omp-payload`.
Each boolean is the string `'true'` when its condition holds and `'false'` otherwise.
`download_retry_scope` is `inputs.download-retry-scope || 'all'`.
These outputs read neither `steps.select` nor any label.
The enabling condition belongs in the outputs: gating the caller's `if:` alone would leave a
selected job skipped, which `.github/scripts/ci-ok.sh` fails.
A false output instead leaves the proof unselected, whose skip ci-ok accepts.
`.github/scripts/ci-ok.jq#hand_run` keeps it off the list of work a pull request held back.
When the enabling flag is true, ci-ok requires the caller's selected child jobs to succeed.

`.github/scripts/ci-ok.test.sh` evaluates the four outputs, the caller's `if:` and all four child
gates for each scope, main and branch dispatches, and `every-job`, with the planner's outputs
all true and then all false.
It also covers pull requests, merge groups, schedules, dispatches without the flag or with it
false, and scope alone.
The harness checks ci-ok's selected, unselected and proof-only verdicts.
`.github/scripts/workflow-expressions.test.sh` executes the real scope step, evaluates every root
job's admission and checks the exact two OMP groups, two Go module groups and three image jobs.
It also checks that the scoped verdict cannot replace ordinary ci-ok.
`TestDispatchScopeAndNativeDeepPlan` tests the planner's omp-payload scope, empty ordinary requests
and immutable-plan round trip, alongside the existing dispatch scopes.
The scope string is not a boolean selection; ci-ok reads `omp-payload` with the enabling output
and actual dispatch event to distinguish its proof-only verdict from ordinary CI.

## download_retry_sites: The retry loop, the fault, the rig and the composite actions whose downloads it proves

This policy-only output covers the retry helper (`.github/scripts/ci-retry.sh`) and log guard (`.github/scripts/ci-log-guard.sh`),
the fault proxy and rig (`.github/scripts/ci-fault-proxy.py` and
`.github/scripts/download-retry-proof.sh`), the workflow's site steps, and the composite actions
whose downloads the lane proves: `install-changie`, `install-omp`, `install-claude-code` and
`setup-bun`, the last unfaulted beneath the others.
It selects nothing from Bazel graph reach and is true only with `download-retry=true` and scope
`all` or `omp-payload`; `omp-payload` admits only the two recovering OMP groups and the two
recovering Go module groups within that job.

## download_retry_images: The four Dockerfiles these lanes build

This policy-only output covers the image steps, proxy and rig, and the four Dockerfiles these lanes
build: the worker (`packages/daemon/docker/worker.Dockerfile`),
Envoy (`packages/envoy/docker/Dockerfile`), held-port (`packages/envoy/infra/host/heldportwrapper/Dockerfile`)
and browser (`.github/docker/browser.Dockerfile`) images.
`.github/pgvector-textsearch/pgvector-textsearch.Dockerfile` holds the fifth copy of the inline
retry, on its network RUN lines; no lane builds it, so its proof is the shared code
(`.github/scripts/ci-retry.test.sh` drives its copies) and its own CI build, with no fault leg of
its own.
It requires `download-retry=true`; `all`, `images` and `omp-payload` admit all three image jobs,
while `images-main` admits only download-retry-images.
It selects nothing from Bazel graph reach.

## download_retry: Both lanes' policy outputs, on ci.yaml's one download-retry job

The caller passes `download_retry_sites`, `download_retry_images` and `download_retry_scope`
alongside `ci-ok-changes` to `.github/workflows/ci-job-download-retry.yaml`.
`.github/scripts/ci_ok_classes.py#native_fallbacks` classifies it as policy-only, with no Bazel
execution unit.
Its step-file declaration is `//.github/ci/jobs:download-retry_steps`, a `job_steps_test`
covering all four child jobs' actions, scripts, Dockerfiles, `packages/envoy/go.mod` and
`scripts/daemon-contract-order.sh`.
Both lanes share one caller and reusable workflow to stay within
`.github/scripts/check-workflow-files.sh#CALL_LIMIT`.

<a id="each-image-builds-budget-the-gates-price-for-that-build"></a>

## Each image build's budget: its key's price, the probe and what the fault adds

The `--budget` each report step of the download-retry-images, download-retry-images-apk and
download-retry-images-worker jobs holds its build to has three terms.

The first is the price the key holding that build puts on it where the image is built for real:
its measured build time plus the longest single ladder of the Dockerfile it builds, the two terms
that key's price comment carries. A ladder of the inline `retry()` is priced
`5 x (<bound> + 5) + 150 s`: five attempts, each sent TERM at its bound and KILL five seconds
later if TERM did not end it, and the 150 s of sleeps between them
(packages/daemon/docker/worker.Dockerfile, THE INLINE retry()). A build that runs past the price
its own key puts on it still fails.

The second is the probe's 20 s. None of those keys holds the probe, which is this rig's own:
`report` measures a build from the moment its proxy started, and the probe's two requests are
made between the two, each bounded at 10 s by the rig's PROBE_BOUND. Every site of the
download-retry job carries the same 20 s.

The third is what the injected fault can add to a build that passes (dispatch://INFRA-1545, round
64, INFRA-1310's architect's rule): for each retried call of its Dockerfile, the sleeps of that
call's ladder, and the time its failed attempts took in this head's run. Each arm's proxy runs
coalesced outages, `--coalesce-outage-gap <G>` (the section "The image arms' outages and their
coverage" below): the first request of a listed host opens an outage of 60 s, and the hosts a call
meets in turn join it or are passed on after it, wherever in the build their first request comes.
What the fault costs a build:

- docker build stops at the first RUN that fails, so at most one ladder runs out, and the build
  has failed by then. The longest single ladder in the first term pays for that.
- A retried call that passes spends at most its ladder's sleeps, however many listed hosts it
  meets: 10 + 20 + 40 + 80 = 150 s for the inline `retry()`, which every retried call of the four
  Dockerfiles runs. Under `--mode recover` a faulted host answers 504
  at once, so a failed attempt costs the work it did before it met that host, not its
  per-attempt bound, and the attempt that passed is in the build's measured time already. So the
  term is every retried call's sleeps plus its failed attempts' time, read from BuildKit's own
  times for each RUN's output in run 45383555145 at fbcc6647 (jobs 138409597173 and
  138409597020): a call's next attempt starts at its failed attempt's last line plus the sleep,
  and each failed attempt's time is its last line less its start.
- The unit is the retried call, not the RUN line. One RUN line can hold several calls, each with a
  ladder of its own: the worker image's toolchain RUN (#45 of job 138409597020) slept
  150 + 4 x 70 = 430 s across its uv, Node, AWS CLI, Go and kubectl downloads and passed, and its
  runtime-base RUN (#16) slept 3 x 70 = 210 s, so 150 s a RUN line bounds neither. Every call is
  counted, whether this head's run saw it meet a fault or not, since which call first reaches a
  host turns on the order BuildKit runs the stages in.

The ladder starts its attempts at 0, 10, 30, 70 and 150 s.
A host first met on a later attempt can cost up to the whole ladder.

The four budgets, each call's sleeps and its failed attempts read from run 45383555145's two
images jobs as the third term above says:

- The worker image: the key of `.github/workflows/worker-image.yaml#build` job, which holds
  that build and no other fetch but the ci-ok report: 1800 s, the 30 minutes the job carried,
  which holds its build, plus the `go mod download` that packages/daemon/docker/worker.Dockerfile
  runs in its `go` stage, 5 x (900 + 5) + 150 = 4675 s. That key names no measured build of its
  own, so its 1800 s is the measured term here too. For these 60 s outages its Dockerfile makes 76
  inline retries in 24 RUN lines: 48 in 22, and the 28 curls of two more (mise's tarball, and the
  notices stage's 18 reads and 9 HEAD checks).
  The recorded calls other than the four tar-stage calls took 337.0 s in job 138409597020, 338 s rounded up: the go-modules
  download's four, 133.2 s; the plugin workspace install's one, 56.8 s; the runtime-base RUN's apt
  and pgdg calls, 45.9 s; the three other `apt-get update` calls' three each, 64.2 s; the
  azure-cli wheels' four, 21.5 s; the WebKit download's three, 8.1 s; and 7.3 s across the rest.
  The other four are the tar stage's `apk add`, musl's release and Ubuntu's two tar source files.
  Each is charged four failed attempts of 1 s: the
  stage's `apk add` failed an attempt in 0.753 s on a 504 for Alpine's index in job
  143681402394, which 1 s rounds up, and a curl attempt that met the proxy's 504 failed in
  0.142 s in job 143681402503 (the toolchain stage's uv download). That is 4 x 4 x 1 = 16 s, and
  338 + 16 = 354 s. The tar RUNs use `retry 65` for each file address.
  `fetch()` tries the next address only after the current address's ladder gives up.
  That ladder's 150 s of sleeps alone outlasts a 60 s outage, so no arm reaches a fallback address.
  The three file downloads therefore count as three calls in the 48, and their failed
  attempts carry the 1 s charge.
  The textsearch-build stage adds six calls: four apt calls, the key and the pinned git fetch.
  Until a corrected fault build measures them, each apt call is charged four failed attempts
  of 46 s, rounded above the recorded runtime-base aggregate of 45.9 s.
  The key and git each get four failed attempts of 1 s.
  The git fetch failed on a CONNECT 504 in 0.046 s in a gVisor pod.
  These are allowances, not measurements of the new stage.
  Their charge is `4 x 4 x 46 + 2 x 4 x 1 = 744 s`.
  The notices stage's three calls for agent-browser, the read of its installHook.js and the HEAD
  checks of its cli/Cargo.lock and pnpm-lock.yaml, are curls like the uv download's, so each is
  charged four failed attempts of 1 s: 3 x 4 x 1 = 12 s, making the failed-attempt term
  354 + 744 + 12 = 1110 s.
  1800 + 4675 + 20 + 76 x 150 + 1110 = 19005 s.
- The Envoy image: this build's own 203 s, measured in job 133743044741, plus the `bun install`
  and the `go mod download` that packages/envoy/docker/Dockerfile runs, at
  5 x (600 + 5) + 150 = 3175 s each. Its six
  retried calls are in five RUN lines (`apk add --no-cache git`, `apt-get update` and `apt-get
  install`, `bun install`, the go-licenses install and `go mod download`). The failed attempts of
  five of them took 139.7 s in job 138409597173, 140 s rounded up: the `bun install`'s one, 108.5
  s, which bun's own retries of each tarball keep running across the window; the `apt-get update`'s
  three, 21.5 s; `go mod download`'s three, 9.3 s; and the go-licenses install's four, 0.5 s. Its
  `apk add` is charged four failed attempts of 1 s each (as the worker tar stage's `apk add`
  above), adding 4 s for 144 s in all.
  203 + 3175 + 20 + 6 x 150 + 144 = 4442 s.
- The held-port image: this build's own 11 s, measured in the same job 133743044741, plus
  the `go mod download` that packages/envoy/infra/host/heldportwrapper/Dockerfile runs in its
  wrapper stage, 5 x (600 + 5) + 150 = 3175 s. Its two retried calls are in two RUN lines (`apk add
  --no-cache git` and `go mod download`): `go mod download`'s four failed attempts took 28.7 s, 29
  s rounded up, and `apk add` is charged four failed attempts of 1 s each, 4 s, for 33 s in all.
  11 + 3175 + 20 + 2 x 150 + 33 = 3539 s.
- The browser image: 71 s, the largest cold "Build and push" step in runs 42429205771,
  45386202309 and 45689869465, plus the `apt-get install` of the package set in
  .github/docker/browser.Dockerfile,
  5 x (300 + 5) + 150 = 1675 s, above the signing key's and the index read's 775 s each.
  Its final stage makes three retried calls, the signing key, `apt-get update` and `apt-get install`.
  Their failed attempts took 21.3 s, 22 s rounded up: the update's three, 21.2 s, and the key's
  three, 0.2 s.
  The textsearch-build stage adds four calls: the key, the index, the packages and the pinned git fetch.
  Until a corrected fault build measures them, its two apt calls each get four failed attempts
  of 22 s, rounded above the final stage's recorded aggregate.
  The key and git each get four failed attempts of 1 s, as for the worker stage.
  Their charge is `2 x 4 x 22 + 2 x 4 x 1 = 184 s`, making the failed-attempt term 206 s.
  Seven calls across three RUN lines give 71 + 1675 + 20 + 7 x 150 + 206 = 3022 s.

The builds do not fit one job. With its 300 s of base image pulls, the 900 s smoke build and about
200 s of checkout, bypass clearing and rig steps, one job holding the Envoy, held-port, browser
and worker builds would exceed GitHub's 360-minute hosted-job cap. The four hand-run jobs of
`.github/workflows/ci-job-download-retry.yaml` therefore run as separate jobs and keep their
limits (`.github/ci-budgets.md#the-budgets-note`): `download-retry-images` carries 282 minutes
(Envoy, held-port, and browser runs), `download-retry-images-apk` carries 135 minutes (the
`envoy-apk` and `heldport-apk` matrix legs), and `download-retry-images-worker` carries 356
minutes (one matrix leg per runner).

The Envoy and held-port arms take each build's own time as job 133743044741 measured it,
rather than the 1200 s envoy-smoke's key carries for its whole job: that term holds both builds
and the job's tests together, so charging it to each arm would count it twice.

## The worker image's job of its own

download-retry-images-worker builds the worker image under the same recovering fault as
download-retry-images, in a job of its own and once for each leg of its matrix: each leg is a
runner job of its own, shown as download-retry-images-worker, -worker-2 and so on (`run`).
The section above says why one job cannot hold this build with the others (dispatch://INFRA-1545,
round 63). The rig, the coalesced outages, the price each report holds the build to and what each
run faults are download-retry-images', and the `# why:` above the report step names the key. THE
WORKER RUNS below says which hosts each run lists and why run 1 lists every host, and THE STATED
LIMIT says which RUN lines no run faults.

It pulls no base image in a step of its own: BuildKit pulls the worker Dockerfile's FROM images
inside the build, as worker-image.yaml's own build does, through the daemon's own configuration
and not the build's http_proxy argument, so no pull meets the fault. Each is an image this
repository publishes, so a failed pull is a fault of its own package, seen and not retried over.
The pulls' time is inside the build's
report budget, whose measured term is worker-image.yaml's key for the same build with the same
pulls.

Its first step after the checkout reads the stamp of the commit's contract entries in main's merge
order, which the worker Dockerfile's go stage links into `legion` and refuses to build without
(main's #5399, scripts/daemon-contract-order.sh). The checkout is one commit deep, and the order
needs HEAD's history back to main's first-parent line and main's own, so the step fetches both with
no blob, as worker-image.yaml's step of the same name does, and hands the stamp to the build as
LEGION_CONTRACT_ORDER. It runs before the proxy starts, so it meets no fault: the fault is the
build's alone. That fetch and the stamp took 8 s from a one-commit-deep clone of main's d41b74eb
in an issue pod on 2026-11-25; the job's key counts the 30 s main's #5399 measured for a whole
blobless clone of this repository.

## The apk runs in a job of their own

download-retry-images-apk builds the Envoy and held-port images with `--hosts alpinelinux.org`
alone, as the legs of one matrix (`envoy-apk` and `heldport-apk`, shown as
download-retry-images-envoy-apk and download-retry-images-heldport-apk). Each leg is a runner job
of its own: `envoy-apk` builds packages/envoy/docker/Dockerfile with G = 190 s and report budget
4442 s, and `heldport-apk` builds the smoke image unproxied and then builds
packages/envoy/infra/host/heldportwrapper/Dockerfile with G = 290 s and report budget 3539 s.

Neither the `envoy` nor the `heldport` run of download-retry-images lists `alpinelinux.org`: in
both Dockerfiles `apk add --no-cache git` runs first in the Go build stage, so listing
`alpinelinux.org` in those runs would open outage 1 on `dl-cdn.alpinelinux.org` and put Envoy's
go-licenses install and held-port's `go mod download` inside G, leaving both unfaulted. Running
`alpinelinux.org` alone in download-retry-images-apk faults both `apk add` RUN lines while keeping
the existing runs' coverage of go-licenses and `go mod download` intact.

As in download-retry-images-worker, BuildKit pulls the FROM images inside the build through the
daemon's own configuration and not the build's `http_proxy` argument, so no base image pull meets
the fault; each base is an image this repository publishes.

## The image arms' outages and their coverage

THE COALESCED OUTAGE. Each image arm's proxy runs `--coalesce-outage-gap <G>`
(.github/scripts/ci-fault-proxy.py's header). The first request of a listed host opens an outage
of 60 s, and that host answers 504 until it ends. A host first reached while the outage is open
joins it and answers 504 until it ends too. A host first reached less than G s after it ended is
the same call going on, and is passed on. The first host reached G s or more after an outage
ended opens the next one. A host's first request decides it for the whole run: no later request
faults it again or extends an outage.

A real outage is one stretch of time, and a call that comes through one asks for its later hosts
at most its ladder's last sleep and one attempt's work after the outage ended, so G is that: 80 s,
the last sleep of the inline `retry()`'s 10, 20, 40 and 80 s, plus the longest single attempt of a
retried call measured in that arm's own builds, rounded up to the next whole 10 s, and the
rounding is the margin. A host first reached later than that is some other call's, and may open
the next outage. Each arm's G:

- the Envoy image, 190 = 80 + 110 s: its `bun install`'s failed attempt took 108.5 s in job
  138409597173 (at fbcc6647), longer than its go-licenses install's passing attempt of 92 s in job
  138666740472 (at e3e586f3), and 110 s is 108.5 s rounded up;
- the held-port image, 290 = 80 + 210 s: its `go mod download`'s fifth attempt ran from about
  172.5 s to 373.5 s, about 201 s, in job 138666740472, which 210 s rounds up;
- the browser image, every run, 380 = 80 + 300 s: two of its `apt-get install` attempts ran to
  their 300 s bound in job 136575882603, a whole 10 s already;
- the worker image, every run, 230 = 80 + 150 s: the go-modules stage's `go mod download`'s
  attempt 4 ran from 78.1 s to 224.3 s, 146.2 s, in job 138666740482 (at e3e586f3), which 150 s
  rounds up.

THE COVERAGE CRITERION. Every RUN line of an arm's Dockerfile that reaches a listed host meets a
faulted request in some run of that arm, but for the lines THE STATED LIMIT below names. It is
read from each build log's attempt lines, `retry: <what>: attempt <k> of 5 failed`, which every
inline `retry()` prints. The inline `retry()`
retries a transient fault at R1's floor and fails after its fifth attempt where one lasts; where
an attempt meets an answer its RUN's `permanent` pattern names, an answer no retry changes, it
prints `retry: <what>: attempt <k> of 5 failed with an answer no retry changes (exit <s>)` and
its RUN fails there (packages/daemon/docker/worker.Dockerfile, THE INLINE retry()), which the
report reads as a failure of this check, since an arm injects transient faults alone. A bare tool prints no
such line, so its fault is read from the proxy: a faulted host of that tool's own, first requested
inside its RUN's span in the job log, from the RUN's header line to its DONE line, since BuildKit
runs stages side by side and a time alone names no RUN. Each report prints the outages its proxy
opened and, for each host it decided, the second of
that host's first request and the outage it joined or `not faulted: after outage <N>, within <G>
s`, so the hosts it left within G are named, and a RUN line that reached a listed host and met no
fault can be found. The criterion counts RUN lines and not calls: a RUN line that makes several
calls meets a fault when one of them does.

THE HOSTS EACH ARM CONFIGURES AND WHAT A BUILD REACHES. Each arm's `--hosts` configures the
faulted host set from round 61 and 62's table of every host the four builds fetch from, with the
hosts images job 138228770096 (at f3e50c3f) showed each proxy passing and the two run 45383555145
showed each proxy faulting besides. The configured list is wider than the requests observed at
the current head in two places, kept in `--hosts` rather than dropped: `jdx.dev` stays in runs 1
and 2 (`ci-job-download-retry.yaml`), although `CI=true` on both `mise --version`
calls keeps every worker RUN from sending a request to `mise.jdx.dev` (zero `mise.jdx.dev` lines in run
45725459870 at `ebabaaf41cf0`; THE STATED LIMIT below), and `registry.yarnpkg.com` stays in run 1
by INFRA-1310's architect's ruling at 04:17Z although no run reaches it. They are the evidence of
what each arm faults, not a price: the budgets count retried calls.

- The worker image, 62 observed hosts (plus `jdx.dev` and `registry.yarnpkg.com` configured in
  `--hosts` but not reached at this head): deb.debian.org; registry.npmjs.org; github.com,
  objects.githubusercontent.com, release-assets.githubusercontent.com and
  raw.githubusercontent.com; nodejs.org; awscli.amazonaws.com; go.dev, pkg.go.dev
  and dl.google.com; dl.k8s.io and cdn.dl.k8s.io; storage.googleapis.com; releases.astral.sh; pypi.org
  and files.pythonhosted.org; www.postgresql.org and apt.postgresql.org; cdn.playwright.dev and
  playwright.download.prss.microsoft.com; azcliprod.blob.core.windows.net; proxy.golang.org,
  sum.golang.org, golang.org and google.golang.org; go.googlesource.com; cloud.google.com;
  dl-cdn.alpinelinux.org; the go-get hosts authelia.com and
  www.authelia.com, cel.dev, codeberg.org, dario.cat, dmitri.shuralyov.com, filippo.io,
  git.sr.ht, go.etcd.io, go.opencensus.io and contrib.go.opencensus.io, go.opentelemetry.io,
  go.uber.org, go.yaml.in, go4.org, gonum.org and www.gonum.org, gopkg.in, gotest.tools,
  honnef.co, k8s.io and sigs.k8s.io, modernc.org, mvdan.cc and rsc.io; gitlab.com; and Oh My
  Pi's model catalog, catalog.stencil.so, api.commandcode.ai, api.kilo.ai, api.venice.ai,
  coding-intl.dashscope.aliyuncs.com, hyper.charm.land and zenmux.ai. www.authelia.com is where
  authelia.com's go-get page sends the go command (the Envoy arm's proxy passed both), and
  www.gonum.org is where gonum.org's does. pkg.go.dev is the one the go.dev entry faulted in job
  138409597020 beside go.dev, first at 159.5 s. More are those of the tar stage, which main's
  #6697 added after those jobs: distfiles.alpinelinux.org, the first address of musl's release,
  and the addresses of Ubuntu's two tar source files. archive.ubuntu.com is now their first
  address, snapshot.ubuntu.com their second, and launchpad.net and launchpadlibrarian.net, where
  launchpad.net's source-file addresses send the download (a 303), their last fallback. Run 1
  lists the first address of each fetch, distfiles.alpinelinux.org (its alpinelinux.org entry
  covers it) and archive.ubuntu.com, and none of their fallbacks, which no arm reaches in a 60 s
  outage (THE WORKER RUNS); the later runs list the clusters THE WORKER RUNS names.
- The Envoy image, 25 hosts: dl-cdn.alpinelinux.org (faulted alone in `envoy-apk`);
  registry.npmjs.org; deb.debian.org; proxy.golang.org, sum.golang.org, golang.org and
  google.golang.org; storage.googleapis.com; github.com, which its proxy passed ten requests to in
  job 138228770096; and the go-get hosts authelia.com and www.authelia.com, cloud.google.com,
  dario.cat, dmitri.shuralyov.com, go.opencensus.io, go.opentelemetry.io, go.uber.org, go.yaml.in,
  gonum.org and www.gonum.org, gopkg.in, gotest.tools, honnef.co, k8s.io and rsc.io.
- The held-port image, 32 hosts: dl-cdn.alpinelinux.org (faulted alone in `heldport-apk`);
  proxy.golang.org, sum.golang.org, golang.org and google.golang.org; go.googlesource.com;
  storage.googleapis.com; and the go-get hosts authelia.com and www.authelia.com, cel.dev,
  charm.land, cloud.google.com, codeberg.org, dario.cat, git.sr.ht, go.mongodb.org,
  go.opencensus.io and contrib.go.opencensus.io, go.opentelemetry.io, go.uber.org, go.yaml.in,
  gocloud.dev, gonum.org and www.gonum.org, gopkg.in, gotest.tools, honnef.co, lukechampine.com,
  modernc.org, mvdan.cc, pgregory.net and rsc.io. contrib.go.opencensus.io's go-get page is one its
  `go mod download` asked for after a proxy error in job 138409597173, first at 87.7 s.
- The browser image: `browser` lists `github.com` alone for the pinned pg_textsearch git fetch
  in textsearch-build.
  `browser-apt` keeps `apt.postgresql.org,ubuntu.com,nodesource.com`, covering the apt repository
  and the base's azure.archive.ubuntu.com, security.ubuntu.com and deb.nodesource.com sources.
  Neither arm separately faults the signing-key curls to www.postgresql.org.

Why each arm lists them. The Envoy and held-port images list the module hosts a go command falls
through `|direct` to after a proxy error: the go-get page of each module path's host that the
go.sum files of their Go fetches name (the Envoy image's two, packages/envoy's and go-licenses
v2.0.1's, which scripts/go-third-party-notices.sh installs; the held-port image's, those of
packages/envoy/infra's workspace: its go.sum and go.work.sum, and packages/envoy's), where
golang.org already holds google.golang.org, and the repository hosts (`github.com`,
`go.googlesource.com`, and the self-hosted go-get hosts) that `git` clones when falling through
`|direct` after `apk add --no-cache git` runs. Both images' `apk add --no-cache git` calls read
Alpine's index and packages from `dl-cdn.alpinelinux.org`, faulted alone in
download-retry-images-apk. The Envoy image's notices
RUN's go-licenses report reads the same pages unretried, and a page it cannot read leaves only
that module's license URL unknown, which the notices do not print. proxy.golang.org serves its
module zips from storage.googleapis.com (googleapis.com), which images job 138228770096 showed
these builds' Go fetches reaching unfaulted (round 62).
The browser image's first arm faults github.com for the textsearch-build stage's pinned
pg_textsearch git fetch.
Its second arm lists Ubuntu's apt mirrors (azure.archive.ubuntu.com and security.ubuntu.com),
PostgreSQL's apt repository, and NodeSource's apt repository, deb.nodesource.com (nodesource.com).
The base's own build wrote /etc/apt/sources.list.d/nodesource.list for its Node 26 and left it
there (round 61), so the same retried `apt-get update` reads that index.

The worker image's hosts are apt, the npm registry, the Go module proxy and the release hosts of
mise, uv, Node, the AWS CLI, Go, kubectl and yq, each behind one of the Dockerfile's
inline retries, and since main's #4377 four more, each behind one too: the Google Cloud SDK's
archive and component list from dl.google.com (google.com), uv's CPython from releases.astral.sh
(astral.sh; its fallback is github.com), azure-cli's index and wheels from pypi.org and
files.pythonhosted.org (pythonhosted.org), and Playwright's WebKit from cdn.playwright.dev and
playwright.download.prss.microsoft.com (playwright.dev, microsoft.com). windows.net is the one
host here no retry stands behind: `az version` reads the newest azure-cli versions from
azcliprod.blob.core.windows.net and exits 0 without them, as the Dockerfile's toolchain step
says, so a build that meets the fault there passes. Three kinds more, each behind a retry too
(round 61): go-base's `apk add --no-cache git`, which reads Alpine's index and its packages from
dl-cdn.alpinelinux.org (alpinelinux.org); the corepack shims' default Yarn, 1.22.22, which Node
24.22.1's corepack 0.36.0 fetches from registry.yarnpkg.com under COREPACK_DEFAULT_TO_LATEST=0
(its default pnpm, 11.24.0, comes from the npm registry); and the module hosts a go command falls
through `|direct` to after a proxy error. Those are the go-get page of each module path's host
that the go.sum files of the build's three Go fetches name (go.work's modules, go-licenses v2.0.1
and gopls v0.23.0): authelia.com, cel.dev, codeberg.org, dario.cat, dmitri.shuralyov.com,
filippo.io, git.sr.ht, go.etcd.io, go.opencensus.io (contrib.go.opencensus.io with it),
go.opentelemetry.io, go.uber.org, go.yaml.in, go4.org, gonum.org, gopkg.in, gotest.tools,
honnef.co, k8s.io (sigs.k8s.io with it), modernc.org, mvdan.cc and rsc.io, where google.com and
golang.org already hold cloud.google.com and google.golang.org; and, since go-base carries git,
the repositories those pages name off github.com and go.googlesource.com: gitlab.com,
modernc.org's, and the ones codeberg.org, git.sr.ht, dmitri.shuralyov.com and gopkg.in serve
themselves. The go-notices stage's go-licenses report reads the same pages unretried, and a page
it cannot read leaves only that module's license URL unknown, which the notices do not print. The
tar stage's three fetching RUNs retry too: its `apk add` reads Alpine's index and its packages
from dl-cdn.alpinelinux.org, as go-base's does. The next RUN fetches
`https://distfiles.alpinelinux.org/distfiles/edge/musl-${MUSL_VERSION}.tar.gz`, then tries
`https://distfiles.alpinelinux.org/distfiles/v${branch}/musl-${MUSL_VERSION}.tar.gz` and
`https://musl.libc.org/releases/musl-${MUSL_VERSION}.tar.gz`, in that order,
where `branch` is the first two fields of `/etc/alpine-release`. musl.libc.org is last because it
keeps dropping connections from GitHub's runners while distfiles.alpinelinux.org serves the file.
The third RUN fetches each of `tar_${TAR_VERSION%-*}.orig.tar.xz` and `tar_${TAR_VERSION}.debian.tar.xz`
from `https://archive.ubuntu.com/ubuntu/pool/main/t/tar/${file}`, then tries
`https://snapshot.ubuntu.com/ubuntu/${UBUNTU_SNAPSHOT}/pool/main/t/tar/${file}` and
`https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/tar/${TAR_VERSION}/${file}`,
which redirects to launchpadlibrarian.net, in that order.
Each address goes through the canonical `retry 65`: curl has a 15 s connect timeout and a
60 s transfer limit, inside the retry's 65 s per-attempt bound, at which `timeout` sends TERM,
and KILL five seconds later if TERM did not end curl.
archive.ubuntu.com comes first because it serves the pinned files from Ubuntu's pool directly,
with no redirect, while launchpadlibrarian.net can hold a transfer past curl's 60 s `--max-time`
with no bytes sent, and `fetch()` tries the next address only when an address's ladder gives up:
five 60 s attempts and the 10, 20, 40 and 80 s waits between them, about 450 s for each file.
Once resolute-security supersedes TAR_VERSION, archive.ubuntu.com keeps a file in its pool only
while a published version of tar still uses it, so it drops at least TAR_VERSION's own
debian.tar.xz and answers 404 for it, which the RUN's `permanent` pattern gives up on at once,
and snapshot.ubuntu.com, which keeps serving the pool as it was at UBUNTU_SNAPSHOT, serves it;
THE TAR PIN LIMIT below says what that answer does to the worker runs.
And Oh My Pi's model catalog, which images job 138228770096 showed passing (round 62):
api.commandcode.ai (commandcode.ai), api.kilo.ai (kilo.ai), api.venice.ai (venice.ai),
catalog.stencil.so (stencil.so), coding-intl.dashscope.aliyuncs.com (aliyuncs.com),
hyper.charm.land (charm.land) and zenmux.ai. They are Oh My Pi's background model refresh in the
sessions the final RUN's `legion probe-image` starts. It is a fetch at all because, in the Oh My
Pi that .omp-pin names, `createAgentSession` (packages/coding-agent/src/sdk.ts) calls
`modelRegistry.refreshInBackground()` when its caller passes no registry, and main.ts calls it
after each non-interactive session it starts; that refresh
(packages/coding-agent/src/config/model-registry.ts) is online-if-uncached, so it fetches
models.dev's catalog from catalog.stencil.so (`MODELS_DEV_URL`,
packages/catalog/src/provider-models/openai-compat.ts) and the model lists of the providers that
need no key. Neither call reads a setting or an environment value that turns the refresh off, and
a refresh that fails is logged as the warning "background model refresh failed" and fails
nothing.

THE BROWSER'S RUNS. The final stage makes three retried calls: the signing key's download
from www.postgresql.org, `apt-get update` and `apt-get install`.
The textsearch-build stage also retries those three fetches and its pinned pg_textsearch git fetch.
Run 1, the `browser` arm, faults github.com alone so the textsearch-build git fetch opens the outage.
It no longer faults the signing-key curls separately.
Run 2, the `browser-apt` arm, retains `--hosts apt.postgresql.org,ubuntu.com,nodesource.com` so
the first apt index request opens its outage.
The browser-apt report from job 148052058809 observed both apt RUNs (#7 and #8) recovering on
attempt 4 (log lines 11064-11069).
That is per-RUN coverage: each apt RUN meets a fault, not every key, index and package call
inside it.
The retargeted browser arm's build report must establish the git-fetch RUN's recovery; selecting
github.com is not itself an observation.

THE WORKER RUNS. The worker image is built once for each run of the matrix of
download-retry-images-worker, each run a job of its own. A stage runs its RUN lines in order, and
the RUN that meets an outage retries through it, so only a run's first outage lands where an
unfaulted build reaches the host: every fault before a RUN moves the start of each RUN after it,
and later outages move with every fault before them. A run that lists one cluster of hosts alone
opens its first outage at that cluster's first request, where the seconds below put it, predicted
from the RUN spans of job 138666740482 and the uncached spans of worker-image job 138666741929
(both at e3e586f3). That is why each cluster has a run of its own, but for the hosts of the runtime
stage's `az version` and `legion probe-image`, which THE STATED LIMIT says run 1 faults or not as
stage timing falls. The runs and the RUN lines each targets, with the second its first request
comes in a clean no-cache build:

- Run 1, `worker`, the job named download-retry-images-worker: the first-minute cluster,
  deb.debian.org and dl-cdn.alpinelinux.org, which the four apt RUNs of plugin-deps, tools,
  toolchain and runtime-base and go-base's and the tar stage's `apk add` reach. It lists every host
  any run lists.
  Among them are registry.yarnpkg.com, which THE STATED LIMIT says no run reaches, and the hosts of
  the runtime stage's `az version` and `legion probe-image`, which it says run 1 faults or not as
  stage timing falls.
- Run 2, `worker-2`, about 10-20 s in: go, npm, github and the toolchain downloads, which the
  go-licenses stage's install, the go-modules stage's `go mod download`, the gopls stage's
  `go install`, the tools stage's mise curl, plugin-deps' workspace `bun install` and the toolchain
  stage's uv, Node, AWS CLI, Go, kubectl and yq downloads and its `npm ci` reach. It
  lists npmjs.org, github.com, objects.githubusercontent.com, release-assets.githubusercontent.com,
  jdx.dev, nodejs.org, awscli.amazonaws.com, go.dev, dl.k8s.io, googleapis.com, golang.org,
  googlesource.com and google.com, and the 22 go-get hosts and repository hosts authelia.com,
  cel.dev, codeberg.org, dario.cat, dmitri.shuralyov.com, filippo.io, git.sr.ht, gitlab.com,
  go.etcd.io, go.opencensus.io, go.opentelemetry.io, go.uber.org, go.yaml.in, go4.org, gonum.org,
  gopkg.in, gotest.tools, honnef.co, k8s.io, modernc.org, mvdan.cc and rsc.io. It lists
  distfiles.alpinelinux.org too, for the tar stage's musl download, which asks about 20-30 s in,
  after that stage's `apk add`.
- Run 3, `worker-3`, about 55-100 s in: the notices stage's fetches, from
  raw.githubusercontent.com.
- Run 4, `worker-4`, about 116 s in: the toolchain stage's azure-cli install, from astral.sh,
  pypi.org and pythonhosted.org.
- Run 5, `worker-5`, about 204-250 s in: the webkit-check stage's WebKit download, from
  playwright.dev and microsoft.com. It lists windows.net too, for the runtime stage's `az version`,
  which stays bare (the Dockerfile says why). Run 5 first reached azcliprod.blob.core.windows.net
  at 313.9 s in job 138996340699, within 230 s after its outage, so it did not fault it.
- Run 6, `worker-6`, about 30-70 s in: the tar stage's two Ubuntu source downloads, from
  archive.ubuntu.com, their first address. They are a run of their own because they come within
  G of the outage run 2 opens for the tar stage's musl download, so run 2 passes them on as that
  call going on, and a run that faults them with raw.githubusercontent.com opens its outage there
  and leaves the notices stage's fetches outside it: in job 143866572349, which ran while
  launchpad.net was the first address, the tar RUN's first request, to launchpad.net at 66.7 s,
  opened that run's only outage, and raw.githubusercontent.com came at 144.3 s, after it ended,
  not faulted. Each source file has snapshot.ubuntu.com and launchpad.net fallback addresses,
  launchpad.net sending the download to launchpadlibrarian.net (a 303), as the tar RUNs above
  describe. No arm reaches those addresses, or musl's later addresses (the distfiles v<branch>
  path and musl.libc.org), in a 60 s outage: the first address's ladder outlasts the outage and
  recovers before `fetch()` can try the next address.

THE TAR PIN LIMIT. Once resolute-security supersedes the pinned tar (ARG TAR_VERSION),
archive.ubuntu.com answers 404 for each pinned file that no published version of tar still uses,
at least TAR_VERSION's own debian.tar.xz. The build still passes,
from snapshot.ubuntu.com: the tar RUN's `permanent` pattern names that 404, so retry() gives the
address up at once and `fetch()` tries the next. But retry() prints
`attempt <k> of 5 failed with an answer no retry changes` for each such file, and the attempt
check refuses that line, a 404 being an answer no retry changes, so the images proof fails until
the pin moves. The refusal reaches every worker run, not run 6 alone: each run builds with
`--no-cache` and asks archive.ubuntu.com first, faulted or not, and the build log's reading in
`.github/scripts/download-retry-proof.sh#report` prints its F line, "with an answer no retry
changes, so its RUN failed there", for each such line whatever host it names; here the RUN did
not fail, since `fetch()` went on. The let-through rule,
`.github/scripts/download-retry-proof.sh#excuse`, spares only an address whose ladder ran out
on a host the arm did not fault, never one that an answer no retry changes stopped. The e2e
tar-pin proof, `scripts/e2e/tar-pin.sh`, which e2e.yaml's nightly runs on main, says when the
pin must move: it fails once resolute-security holds a newer tar and prints the three new
`ARG TAR_` lines, and the comment above ARG TAR_VERSION in
packages/daemon/docker/worker.Dockerfile says how a person moves them.

THE STATED LIMIT. Five fetching RUN lines meet no fault in these arms (coverage measured in
run 45590427437 at c7939327bc14, dispatch://INFRA-1545/artifact/r67-image-run-coverage-md).
Four are the worker image's, and no run can fault them: plugin-deps' `bun install` of the Oh My Pi plugins and its
`bun install` of the CodeGraph CLI (registry.npmjs.org is always first reached, so decided, by the
stage's workspace `bun install`), the toolchain stage's Cloud SDK install (dl.google.com is decided
by the same stage's Go tarball through go.dev's redirect) and the tools stage's omp, jj and gh
fetches (github.com and release-assets.githubusercontent.com are decided by the same stage's mise
curl or the toolchain stage's uv download). Each is a later RUN line on a host an earlier RUN line
of the same build already met in its outage, so a fault keyed to a host cannot single it out, and
each uses the same inline `retry()` that other lines prove under fault. The fifth is the
`go mod download` of the Envoy image's build stage, and unlike those four it is coverable. That
stage's go-licenses install decides proxy.golang.org first, at 5.8 s in outage 1 of job
139124852161 (5.7 s in job 138996340640), and the download's other hosts are first reached within
190 s after that outage ends (sum.golang.org at 77.2 s, storage.googleapis.com at 105.9 s and its
go-get hosts from 156.9 s), so none is faulted. An Envoy run that listed storage.googleapis.com and
those go-get hosts alone would open its outage at the download's first request there and fault it.
INFRA-1310's architect ruled at 07:29Z on 2026-11-25 that the arm adds no such run: it would run
every lane for about two hours more and add its build's 4442 s to download-retry-images' key, to
prove the inline `retry()` that other RUN lines prove under fault, the same `go mod download` among
them in the held-port image's wrapper stage and the worker image's go-modules stage. In
run 45383555145 (job 138409597173, at fbcc6647), a window per host faulted each Envoy host from
its own first request: the Envoy image's
`go mod download` failed three attempts, go's fall-through lines at 9.1, 19.2 and 39.3 s into the
step, and passed on the fourth, done at 84.9 s.

Two more RUN lines reach listed hosts and meet no outage: the worker image's go-notices RUN and
the Envoy image's notices RUN, each a go-licenses report through `go-third-party-notices.sh`.
Their reads of each module path's go-get page have no retry, and need none: a page read gets no
tool, toolchain or dependency, and a page they cannot read leaves only that module's license URL
unknown, which the notices do not print, as the worker and Envoy host paragraphs above say. Such
a read fails nothing: go-licenses v2.0.1's report logs it as a warning and goes on (its
report.go), and `go-third-party-notices.sh` fails only on the report's exit status. Their
hosts are decided before they run. In run 48399627388 (at 201fbbe7f3ea), the Envoy notices RUN
reached its go-get hosts at 155.4-156.4 s, within 190 s after outage 1 (job 148663810004); in
run 1 the worker go-notices RUN reached its hosts at 214.4-216.3 s, within 230 s after outage 1
(job 148663810200), and in run 2 earlier RUNs of the same build met them in outage 1 at 24.0-27.7 s
(job 148663810238). In run 48228325138 (at 39ace74fbfbc), run 2 met them in outage 1 at
29.4-38.9 s, and run 1 first reached them at 180.7-188.3 s, within 230 s after outage 1.

The runtime stage's check that every binary runs fetches nothing from mise.jdx.dev.
Both `mise --version` calls set `CI=true`. `show_latest` in mise's src/cli/version.rs at
v2026.8.12 returns before the read when ci_info's `is_ci()` is true.
ci_info 0.14.15 takes any CI, CONTINUOUS_INTEGRATION, BUILD_NUMBER or RUN_ID variable for CI,
so no RUN line of the worker image asks mise.jdx.dev for anything.

Two more RUN lines of the worker image meet a fault in run 1 or not, as BuildKit's stage timing
falls: the runtime stage's toolchain step, whose bare `az version` reaches
azcliprod.blob.core.windows.net, and the same stage's `legion probe-image`, on commandcode.ai,
kilo.ai, venice.ai, stencil.so, aliyuncs.com, charm.land and zenmux.ai. Neither fetch is a retried
call: azure-cli bounds its read and fails nothing without it (the Dockerfile says so above that
RUN), and the probe's fetch is Oh My Pi's background model refresh, which fails nothing (the
paragraph on the worker image's hosts above cites the code). Run 1 lists both sets of hosts. In job
139124852335 of run 45590427437 (at c7939327bc14), run 1's outage 2 ran from 353.7 s to 413.7 s:
windows.net opened it at 353.7 s and the seven catalog hosts joined it at 361.5 s, each inside its
RUN's span, so both lines met a faulted request, read from the proxy as the criterion above says.
In job 138996340654 of run 45551940814 (at c9788e014f22), outage 2 ran from 305.0 s to 365.0 s, and
those hosts were first reached at 366.4 s and 395.6 s, within 230 s of its end, so they were not
faulted. The runtime stage's retried corepack calls, on registry.npmjs.org, met no fault in either
run. A run that faults the catalog's hosts alone drives no retry, so the report's attempt check
refuses it: the build log holds no attempt line at all
(`.github/scripts/download-retry-proof.sh#report`). A worker run that lists those seven hosts
alone faults them and fails the attempt check: in job 138996340757 of run 45551940814 it faulted
all seven, 8 requests in all, in one outage from 246.5 s to 306.5 s, and the build reached its
last stage while the report failed on the attempt check alone. So no run lists them alone, and
run 1's `--hosts` keeps them (INFRA-1310's architect's ruling at 05:59Z on 2026-11-25).
registry.yarnpkg.com stays in run 1's `--hosts` by INFRA-1310's architect's ruling at 04:17Z
although no run reaches it: neither by-host list of job 138666740482 names it. And if a real
attempt runs longer than measured, a recovering call can meet a fresh outage, and the last-attempt
check then reds it.

## The sites lane's arms with a window per host

install-changie, install-omp and the Go module download each run once per outage of their call's
chain (dispatch://INFRA-1545, round 64, INFRA-1310's architect's ruling), each run faulting that
outage's host in a way only the call's retry passes:

- install-changie and install-omp: github.com; and release-assets.githubusercontent.com, where the
  release asset's address on github.com redirects. Each run lists its one host under
  `--per-host-window`.
- the Go download. With `|direct` in GOPROXY a go command falls through to the module's own source
  after an error, so a run whose direct sources answered would pass with no retry at all (check
  #0946ed09). The proxy.golang.org run faults every host in one window from the proxy's start:
  the proxy and every direct source are down together for 60 s, sum.golang.org among them.
  storage.googleapis.com, first reached after that window, has a run of its own.
  The storage.googleapis.com run lists the zips' host and the direct
  sources of packages/envoy's modules under `--per-host-window`: the module path hosts of its
  go.sum and the workspace's, and the repository hosts their go-get pages name (github.com,
  go.googlesource.com, gitlab.com).
  A module's direct host is first asked a second or so after its zip's 504, in the same attempt,
  so the windows overlap into one outage. golang.org cannot be listed without faulting
  proxy.golang.org and sum.golang.org, so go.googlesource.com, where its modules' repositories
  are, stands for it; a module whose direct host is not listed is fetched directly, and the call
  still needs its retry for the others.
- No run faults sum.golang.org alone (round 65, INFRA-1310's architect's ruling). This download
  runs on a complete go.sum, and with proxy.golang.org answering it asks no checksum database:
  round 64's sum.golang.org run, in job 138666740400 of run 45455967236 (at e3e586f3), after the
  step before it emptied the module cache, passed 4 tunnels to proxy.golang.org and 1 to
  storage.googleapis.com, refused nothing, and passed on attempt 1, so its three checks failed it
  as built. sum.golang.org is asked only after a `|direct` fall-through, which the
  proxy.golang.org run already faults, so an outage of sum.golang.org alone cannot fail this
  download.

A real outage is one window, and one host a run is one outage,
under which each ladder keeps attempts to spare: changie's curl, its attempts at 0, 1, 3,
7, 15, 31 and 63 s from its first, passes on its seventh of eight once a 60 s window from its
first request has closed, and install-omp's retry_fetch, at 0, 10, 30 and 70 s, on its fourth of
five.

Each run's window opens on its site's own first request to its host, not on the probe's: under
`--per-host-window` the probe asks for `download-retry-probe.<host>`, a name the entry covers and
no site fetches (`.github/scripts/download-retry-proof.sh#probe`), and the proxy keys a window by
the host a request names. Each run's report checks two things beyond what every recover arm
checks (the same script's `report`), and fails naming which:

- the faulted-host check: at least one of the site's own requests for its one host was refused,
  the probe's not counted, so a run whose site met no fault fails;
- the attempt check: the call passed on a retry and before its last attempt, so a call that
  passed at once ("the call passed with no retry") fails, and so does one that passed on its last.
  Which attempt passed is read from the retry helper's own attempt log, which `start
  --attempt-log` names and the site's step passes on as CI_RETRY_ATTEMPT_LOG: retry_fetch writes
  it for install-omp's curl and the Go download (.github/scripts/ci-retry.sh), and ci-tools.sh's
  ci_tools_curl for the eight attempts install-changie's curl makes itself, from curl's own line
  for each attempt that failed. Neither is inferred from the proxy's log.

Each run's budget is its ladder's sleeps plus the call measured at fbcc6647, plus the probe's
20 s, as every site carries it (.github/ci-budgets.md, "The download-retry job's rig"). The
measured call is the arm's time from its proxy's start less the sleeps its ladder took before the
attempt that passed, which the helper's own lines count: one `curl: (22)` line, or one "attempt
n of 5 failed" line, for each attempt that failed.

- install-changie: recover-changie ran 133 s and its curl failed seven attempts, which slept
  1 + 2 + 4 + 8 + 16 + 32 + 64 = 127 s, so the call took 6 s. Each of its two runs:
  127 + 6 + 20 = 153 s.
- install-omp: recover-omp ran 158 s and failed four attempts, which slept 10 + 20 + 40 + 80 =
  150 s, so the call took 8 s. Each of its two runs: 150 + 8 + 20 = 178 s.
- the Go download: recover-go ran 290 s and failed four attempts, which slept 150 s, so the call
  took 140 s. Each of its two runs: 150 + 140 + 20 = 310 s.

Each step's own key is above its runs' budget, so a run's report can fail it first:
install-changie's 29 minutes, install-omp's 8 and the Go download's 18.
Between the Go runs a step empties the module cache, so no run reads what an earlier one fetched.
The job's key includes the recover half's 5652 s sum.
The job's budget is
13342 + 3416 = 16758 s and 280 minutes.

## The carried arm's seed

The download-retry job's last arm faults the four GitHub hosts of the api.github.com tarball
route for the whole of its install, so the install passes only if no dependency comes from them.
proof-sdk is a tarball in the tree and comes from none of them. Two other dependencies of the
workspace do: the community skill packages `superpowers` and `compound-engineering`, which
packages/pi-legion and packages/claude-envoy take as `github:` tarballs. So after the caches are
emptied and before the fault starts, the step "Fetch the two community skill packages before
faulting GitHub" runs the seed command of `.github/workflows/ci-job-proof-sdk-offline.yaml`,
unchanged. It installs only those two packages' dependency graph, in which proof-sdk is not, into
a new cache, and names that cache to the arm's install through BUN_INSTALL_CACHE_DIR. A proof-sdk
fetch still reaches the fault and fails the arm. The seed is a download made before the proxy
starts, so it retries like the job's other installs, at 180 s an attempt, and the job keeps its
280 minutes.

## How the proxy reaches an origin

The proxy resolves an origin's name once and connects to its addresses as apt does
(`.github/scripts/ci-fault-proxy.py#connect_staggered`). It starts the first address, and it
starts the next one 0.25 s later while none has connected, or at once when every one it started
has failed. The first that connects carries the request, and the proxy gives up after 30 s in all.
The 0.25 s is apt's own wait before a host's next address:
Acquire::http::ConnectionAttemptDelayMsec, 250 ms by default, in apt's methods/connect.cc.

## Report verdict

Each report uses `continue-on-error: true` so a failed report does not skip later arms.
GitHub Actions includes only steps with an `id` in the `steps` context. Each report has an
ID of the form `report-<arm>`, where `<arm>` is its proxy name, except for the legs of
download-retry-images-apk (which share `report-apk`) and the legs of
download-retry-images-worker (which share `report-worker`), each naming its proxy by the matrix's
`run`. The verdict checks all steps with that prefix. It reads `outcome`, the result
before `continue-on-error` changes a failed report's `conclusion` to `success`.

The verdict does not count failures of the tested downloads or image builds directly.
A stalled download is expected to fail, and each report checks the site's outcome against
what its fault mode requires. Proxy start, probe, and cache clearing do not use
`continue-on-error`. A setup failure must fail the job and stop dependent steps.

Proxy cleanup runs even after a failure. It stops proxies a report did not stop and checks
that no proxy reaches the ci-ok report or its artifact upload. The only proxy-related entries
the jobs write to `$GITHUB_ENV` are the empty `no_proxy` and `NO_PROXY` values. Cleanup accepts
those empty values and rejects nonempty proxy or bypass values.

The verdict runs after cleanup unless the job is cancelled. The final step sends
`job.status`, which includes the verdict, to the caller's ci-ok reporter. The `ci-ok-changes`
input carries `.github/workflows/ci.yaml#toJSON(needs.changes)`. The reporter can post a failing
ci-ok immediately in a merge group, but neither lane runs in merge groups.
