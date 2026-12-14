# Notes for the Dispatch browser suite workflow

The derivations and the history of `.github/workflows/dispatch-browser.yaml`, which points into
this file. Each `# why:` line of that workflow names the section below that holds the derivation
or the record its step, its job or its key rests on, and the sections stand in the order their
comment blocks stood in the workflow file. A budget's own arithmetic stays beside the budget, in
the workflow file, where the comment that derived it held one.
In the text moved here, "this file" and "this workflow" refer to the workflow,
`.github/workflows/dispatch-browser.yaml`, and "this file's head" to its head comment, which is the
first sections below.

## The suite, its two lanes and the budget rule every job follows

Every browser job of the Dispatch suite is in one place.
ci.yaml calls it from two jobs, each with a literal lane: dispatch-browser-pr with the pull-request lane on a pull request, and dispatch-browser with the full lane.
The nightly workflow calls it with the full lane, under the job id dispatch-browser.
On a pull request the full lane holds only its slow shard job; its reached fast jobs still run.
Each caller passes its own id as `job`, which GitHub puts before every job name of this file (`dispatch-browser-pr / shard-share (1)`) and which starts every artifact name, so two callers of one run share no artifact.
Separate jobs build the Go binaries and the dashboard.
The rows run on the admitted shards, the three `-alone` projects, the `chromium-bus` project, and the two-process, fake-embedder, ask-card and visual jobs.
The merge job combines the reports from the admitted shard and alone legs and publishes the run's flake rate.

Two lanes, one input.
`pull-request` runs the projects a pull request is held to over the rows tagged `@pr` and no others, with the fake-embedder job, which holds a check of the pull request it is on, and the ask-card job, which runs the ask card's rows the full real-stack share of the `@pr` rows cannot hold ([its section](#ask-card)); `full` runs every parallel project, the three `-alone` ones, `chromium-bus`, the two-process job, the visual review and that same embedder job, over every row, the ask card's among them.
The pull-request lane stays admitted when the full lane's fast jobs run on the same pull request: those jobs do not cover the held shard rows.
Scheduled main also runs that caller alongside the full lane for the daily target pairs.
Its grouped pull-request-or-schedule gate is read by the central ci-ok classifier, so a selected caller that skips, fails, is cancelled or is absent fails the daily verdict too.
The merge queue, a workflow_dispatch and the nightly run run the full lane's slow shards too.
The reference rows are a preview on a pull request that gates nothing; the pull-request lane's own legs run them after their rows ([their section](#the-third-lane-references)).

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
The derived job budget sits above the sum of its step budgets.
Where the fixed job ceiling is below that sum, the ceiling can fire before a step's own budget.

The alone job allows 12 minutes for chromium-alone's browser step and 3 minutes for each other leg's, under the job's ceiling of 18 minutes, which no change raises.
[Its budget section](#alone-budget) records the sources and keeps earlier measurements as history.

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
ci.yaml's dispatch-browser and dispatch-browser-pr jobs each declare what these jobs need:
`contents: read` for every job's checkout, and the merge job's `actions: read` (it reads the
run's jobs through the API) and `checks: write` (the ci-ok report it ends with, which only
those two calls turn on). dispatch-browser-nightly.yaml's dispatch-browser job declares the first
two: its call passes no `ci-ok-changes`, so the report step skips there and no check is posted.

## Bazel budgets

The modelled jobs run rows as Bazel targets; ask-card retains its complete native command and setup.
For modelled jobs, two steps come before the browser step, "Set up Bazel" (.github/actions/setup-bazel) and "Build the legs' data with Bazel" (`bazel build //packages/dispatch:e2e_data`), and the browser step is a .github/actions/bazel-test step that runs the leg's target.
"Set up Bazel" restores the shared repository cache at `/tmp/legion-bazel`, one path outside the runner's work directory.
The shard and alone jobs run in a `container:`, whose steps the runner gives `runner.temp` as a path under `/__w`; a restore under it hashes another path than the bare fill's save and finds no entry ([Why the caches are at /tmp/legion-bazel](ci-caches.md#why-the-caches-are-at-tmplegion-bazel) cites the runner's and the toolkit's lines).
Each job's `timeout-minutes` is a ceiling that no change raises.
So the rule above stays true through the browser step's bound and not the job's, where the browser step's own longest run allows it.
The two Bazel steps carry no budget of their own, and the job counts each at its maximum over a run that restored no Bazel cache, so it built cold.
A budget on each would cost the rule's two-minute floor twice, where the steps took 2 to 5 s and 43 to 62 s.
The browser step's bound is then what the job's ceiling leaves, in whole minutes, but never less than the step's own longest run plus 15 per cent, which would cancel a run that passes, and never more than the bound the step's own section derives:

  job           set-up  data build  browser step, longest  x 1.15 ->  bound  job sum                 ceiling
  shard            4 s        59 s  1,068 s                21 min     34   3,369 s, 56 min 9 s         56, 9 s short
  alone           15 s        68 s    616 s (estimate)     12 min     12   1,742 s, 29 min 2 s         18, 662 s short
  multiprocess     2 s        43 s    431 s                9 min     10   1,945 s, 32 min 25 s        33
  embedder         3 s        47 s     94 s                2 min      3   1,086 s, 18 min 6 s         19
  visual           2 s        45 s    183 s                4 min      4     944 s, 15 min 44 s        15, 44 s short

The alone row is chromium-alone's, whose clock specs cover the background-read budget, block placement, large conversations, deep documents and the Dismissed timing row.
No run has measured `deep-documents.e2e.ts` or the Dismissed timing row's thirty-two pairs beside `background-read-budget.e2e.ts`, so its 616 s adds three readings.
The first is chromium-alone's 484 s browser step (job 150742392118) on run 49007650717, which held every clock spec but `deep-documents.e2e.ts`.
The second is the 69 s by which main's 293 s reading with `deep-documents.e2e.ts` (job 150594178574 of run 48960447382) exceeds its 224 s without it (attempt 2 of run 48695701924).
The third is the Dismissed timing row's longest reading after it went to thirty-two counted pairs, 63.0 s; the row's time inside job 150742392118 is not read, so the whole 63.0 s is added ([the alone job's budget](#alone-budget)).
So its bound is 616 x 1.15 = 708.4 s, rounded up to 12 minutes.
The other legs' bound stays 3 minutes, from 141 s; runs 48979155799 and 49007650717 measured them at 79 s at most (webkit-alone, job 150661921736).
Its set-up is 15 s and its data build 68 s, the most "Set up Bazel" and the data build took over the four alone legs of runs 48979155799 and 49007650717 (both chromium-alone, job 150742392118), above the 10 s that run 48960447382 read and the earlier model's recorded cold data-build maximum of 62 s.
Its Bazel target, `//packages/dispatch:e2e_chromium_alone`, takes Bazel's `long` timeout, 900 s, above the browser step's 12 minutes, so the step's bound precedes the target's ([the alone job's budget](#alone-budget)).
The native command's earlier 291 s reading is history, not a Bazel measurement.
Its job sum is `720 + 4*120 + 459 + 15 + 68 = 1742 seconds`, 29 minutes 2 seconds, 662 s over the job's ceiling of 18 minutes.
The whole chromium-alone job took 714 s in job 150742392118 of run 49007650717.
[Alone budget](#alone-budget) gives the sources and the work included in the browser-step limits.

The other rows retain the earlier model's per-job setup and data-build inputs; this integrated alone reading does not remeasure them.
That earlier sample contains six shard legs, four alone legs, and one each of multiprocess, embedder and visual.
The browser maximum also includes an earlier run and the runs in each job's section.
An additional main sample has 40 green merge-group runs.
It contains 72 alone legs at most 64 s, 18 embedder runs at most 94 s and 18 visual runs at most 130 s.
Those alone readings remain historical inputs, not the Bazel command's bound.
For the other jobs, each sum replaces its section's browser budget with the table's bound and adds the two Bazel maxima.
Each job's workflow comment writes that sum out.
The multiprocess job's browser step runs the two-builds rows, the dashboard rows and the sign-in row in one target (//packages/dispatch:e2e_multiprocess), so its longest is the sum of the three steps' longest in the sections below: 216 s (the two-builds rows' pod figure with the retention rolls), 202 s and 13 s, 431 s.
The two-builds rows run first (`bun run e2e:multiprocess:run -- two-builds.multiprocess`), with DISPATCH_E2E_WEB_DIST_B the `web/` of the previous build the job built under `$RUNNER_TEMP/dispatch-previous` and the retention step's build on DISPATCH_E2E_RETENTION_BUILD, which the step passes through `--test_env`; then `bun run e2e:multiprocess:run`, then the sign-in (`DISPATCH_E2E_SIGNIN=oidc bunx playwright test`).
The multiprocess and embedder steps pass HOME too: the Chromium their jobs' install steps put there is under the runner's HOME.
Its bound is 10 minutes, which its ceiling of 33 leaves, under the 11 those sections derive; the job sum counts the fetch, the two downloads, the retention, the install and the connections steps at their budgets (2 + 2 + 2 + 3 + 4 + 2 min) and the steps without a budget at 280 s, as its section counts them.
The shard, alone and visual jobs do not fit.
The shard job's browser step has 34 minutes, the hang guard its own section derives, and not the 33 the ceiling leaves: 33 minutes, 1,980 s, are under the 2,000 s that guard reads before it rounds up to whole minutes (a p90 leg on the slowest runner seen, under a table up to a week old), so they would cut such a leg, and 21 minutes (the longest plus 15 per cent) is under both.
Every other bound in the alone and visual jobs is a download attempt at the rule's two-minute floor (their first attempts took 7 s and 3 s at most in main's runs above, the second never ran), and the rest of each sum is the measured maxima its section counts.
So their ceilings stay 56, 18 and 15 minutes, 9 s, 662 s and 44 s below their sums, since no change raises a ceiling.
The shard legs pass `LC_ALL` and `LANG` through `--test_env`: they are the image's C.UTF-8, which Bazel's test environment drops, and Chromium on Linux turns a download's name into a file name in the locale's own encoding, so in the C locale a name outside ASCII cannot be one and the file saves as `download` (net/base/filename_util_internal.cc, FilePathToString16, through base's SysNativeMBToWide).
The suite script reads the placed binaries under GITHUB_WORKSPACE, writes its reports under RUNNER_TEMP, where the steps after the browser step read them, and runs the image's browsers from its PLAYWRIGHT_BROWSERS_PATH, so the legs pass those too.
The shard job's step has a 34-minute hang guard; under it the legs ran 670 to 1,048 s in the runs above, and main's 72 legs of its section's census 627 to 1,068 s.
The shard job's pull-request lane runs a second browser step after its own, the reference rows' ([the third lane's section](#the-third-lane-references)), and carries 14 minutes for its own, less than the 30 the job's 56 leave beside that step's 3, so that a hung leg ends sooner: 14 minutes hold the lane's own rows more than four times over (below), and only the full lane's longer rows need more.
The lane's own rows took 155 s at most over 18 legs (155 x 1.15 = 178 s, 3 min), and the reference rows' step 92 s (92 x 1.15 = 106 s, 2 min; the hang guard from the runners' spread, 1.75 x the p90 of 90 s x 1.115, is 176 s, 3 min).
Those two steps and the 17 s of steps that upload the second run's output give the lane the sum 840 + 180 + 480 + 503 + 4 + 59 + 180 + 120 = 2,366 s, 39 min 26 s, under the same ceiling of 56; the full lane's sum is 3,369 s.
A step cut at its bound fails by name, which signals that its bound needs another derivation.
Since no ceiling rises, a sum that then passes its ceiling is closed by making a step faster.
The remote cache's drain, the post step "Set up Bazel" adds ([the remote cache](ci-caches.md#the-remote-cache)), is in no step's bound and in no sum above: it runs after the job's last step, under the bound of "Set up Bazel", which sets none, waits only while the job's uploads stay queued, at most 60 s, and then counts the job's remote hits.

The slowest measured alone leg, chromium-alone in job 150742392118, took 714 s, 484 s of it its browser step.
The embedder job took 4.00 minutes and the visual job took 4.52 minutes.
The visual browser step also had a 120 s run; its budget still holds the slower 183 s run.
The visual suite runs Playwright in the pinned image through the runner's Docker, whose configuration is under `HOME`.


## Bazel units

The shard job carries one unit for each job of ci.yaml that calls this file, and a second for the pull-request job's reference rows: its lane's six leg targets, all six reading the same data (`:e2e_data`), so ci.yaml's first job lists all six legs of a unit or none.
Leg `<n>` runs `//packages/dispatch:e2e_<lane>_shard_<n>`, whose `--shard=<n>/6` splits the lane's rows.

The embedder job's unit is its one target, a unit of each of the two jobs whose lanes run it, and each job's own step files (`//.github/ci/jobs:<job>_steps`, which a change to one of its actions or scripts reaches, running the job whole).
They stand in this unit and not in the first, the shard legs: those run in the CI container, and the embedder job on the runner whose python3 the target's check (bazel/sh/job-steps.sh) runs with.

ci.yaml's call runs the legs of its job's shard unit, and of its alone unit, where the first job listed it; a caller that passes no ci-ok-changes (the nightly) lists no unit and runs every leg.
The alone job's unit is its four projects' targets, which hold the same data, so ci.yaml's first job lists all four legs or none; each project runs the leg its target is at in the unit's sorted labels.

## The third lane, references

The reference rows are a second selection of the pull-request lane's shard legs: the `chromium`
project over every row of the eleven spec files the reference framework's Verification document
names and the nine of the reading list's walk, with main's parse-count walk beside them, so a pull
request that changes the reference framework gets those rows from CI at its head rather than from
a run by hand.
They run only where the pull-request lane runs; the full lane's held shards do not replace them on a pull request.
They gate nothing.
The selection's spec files are written in one place, the `references)` arm of
.github/scripts/dispatch-browser-shard-suite.sh, the script the leg's browser steps run.

Where they run. A leg of the shard job runs the pull-request rows (the unit `shard`, the target
`e2e_pull_request_shard_<n>`) and uploads their blob report, record and traces. The reference rows
then run (the unit `references`, the target `e2e_references_shard_<n>`), and the script's
references lane first removes what the first run left under `$RUNNER_TEMP` (`leg-report`,
`dispatch-e2e-record` and the stacks' run directories) and the package's `e2e/test-results`, which
this run would otherwise mix with its own. They run in a step of their own, with the same
binaries, dashboard, install, Postgres and file store. That step
carries `continue-on-error` and 3 minutes. Its blob report, row lists, record and traces are
uploaded as `<job>-references-…` artifacts, and its stacks' buckets are
`dispatch-e2e-files-references-worker-<n>`, since each stack PUTs its bucket (e2e/harness-pool.ts)
and the first run's four are in the file store already. The stacks are a Playwright run's own, which
its `globalSetup` starts and its `globalTeardown` stops, so the second run starts four of its own:
13 to 17 s on a leg. The file store's check follows both runs.

Its units. The first job lists `dispatch-browser-pr/references` beside `dispatch-browser-pr/shard`,
and the two units' targets read one list of data (`:e2e_data`), so they are reached by the same
changes and the job's shard job runs both steps or neither. No unit, job or output of the router
is the reference rows' alone.

Their merge job. `merge-references` runs beside the lane's merge job, on arm64, and does for the
reference rows' blob reports what that job does for the lane's: it downloads
`<job>-references-blob-*`, which the lane's `<job>-blob-*` does not match (and
`dispatch-browser-latest-blobs.sh` refuses a blob of the other name, by name, in either job),
takes the newest attempt of each leg's blob, merges them, uploads the merged report as
`<job>-references-report-<attempt>`, and runs readings one, two and four and a verdict. It leaves
out reading three, which names the legs that did not succeed: a leg's result is the pull-request
rows', the reference step being `continue-on-error`. Its verdict reads `success` in the shard slot
for the same reason and `skipped` in the three of the jobs the lane does not run. It carries
`continue-on-error` and 5 minutes, the merge job's 240 + 37 s, and posts no ci-ok report: a failure
of it is the red check `dispatch-browser-pr / merge-references` and nothing a verdict reads.

## Why GOPROXY falls through to direct

A `|` between proxy entries makes a go command fall through to the next source after ANY error,
where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
proxy.golang.org reset a download mid-stream and turned a Go lane red on a module whose hash
go.sum already holds (sjawhar/legion#2512); with `|direct` the command fetches the same bytes
straight from the source and checks them against go.sum, so this is a second path, not a weaker
check.

## Binaries

The Go binaries the browser suite's stacks run: the Dispatch server, the real broker's
three commands and natsd, the bus of the alone job's `chromium-bus` leg, built once here and
handed to the shard and alone jobs in one artifact.

Why the build is a job of this file rather than of each caller: an artifact is visible only
inside the run that uploaded it, and every caller runs this file - ci.yaml's dispatch-browser and
dispatch-browser-pr jobs and dispatch-browser-nightly.yaml's
dispatch-browser job. A build left in one caller would hand the others' runs nothing, and their
shard and alone jobs would fail downloading an artifact their run never held. The artifact is
`<job>-binaries`, named for the caller, so callers that share a run each download their own.

Why those two jobs do not build the binaries themselves: they run inside the browser container
image, which carries Playwright and its browsers rather than Go, and building five commands once
here keeps six shard legs and four alone legs from repeating the same Go build. The suite's own
scripts execute what this job built instead of building it
(packages/dispatch/e2e/run-server.sh's DISPATCH_E2E_SERVER_BIN, run-signin-issuer.sh's
DISPATCH_E2E_ISSUER_BIN and run-broker.sh's DISPATCH_E2E_BROKER_BIN_DIR).

ci.yaml's two callers hold the `dispatch_browser` and
`dispatch_browser_pr` outputs and the merge-group attempt term, and the
nightly calls this file unconditionally.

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

## Shard container

One leg of the lane's rows. Each leg runs the lane's projects with `--shard=N/M`, M the job's leg
count, over four Playwright workers, and the run's `globalSetup` starts one stack per worker, each
with a Postgres, a harness and a file-store bucket of its own (packages/dispatch/e2e/
harness-pool.ts), so this job has no `postgres:` service and no job-level DATABASE_URL:
one database cannot serve stacks that truncate it per row, and a run of more than one
stack starts a server per stack and hands each its own (e2e/harness-postgres.ts).

A leg's share is a share of the lane's row time, not of its rows. Playwright's own
`--shard` cuts the rows into runs of equal count, and rows do not cost the same: at main
f02514268a it gave the full lane's heaviest leg 1.115 to 1.225 times the mean row time.
packages/dispatch/e2e/shard-reporter.ts, which the browser step names beside the failure
reporter, takes the split over: every leg places every row of every project the lane selects
by the row times that main's full-lane runs, and each run that `--run <id>` named, measured
(packages/dispatch/e2e/shard-weights.json), heaviest first onto the lightest leg, and keeps its
own rows. A row is placed on its own unless Playwright must run it in order with others - a
`serial` or `default`-mode `describe`, or a file of a project that is not fully parallel - and
then with them; every project of this lane is fully parallel and no spec sets a mode, so every
row is its own unit today. Until 2026-11-27 the unit was the file, and on 2026-11-26 that left
the heaviest leg at 1.21 times the mean (1.06 to 1.38 over the 28 merge-group runs of 17:03Z to
23:04Z): two files that had landed after the table was read, placed whole by their project's
median row, held a median 853 s of the lane's 9,086 and sat on leg 4 and leg 2, the slowest two
legs of every one of those runs. Placed row by row over those runs' own rows, the same table
puts the heaviest leg at 1.03 times the mean at those runs' four legs, and at 1.10 at six.
packages/dispatch/e2e/shard-split.ts says why Playwright 1.64.1 has no split by time of its own,
what the unit is and why, how every leg computes one placement, and what a row with no
measured time is placed by; `bun e2e/tools/shard-weights.ts --main <count>` reads the table
again, and `--run <id>` adds a named full-lane run's report. Each leg prints its own line before
its first row, `shard N of M, placed by measured row time: ...`, with the rows of it that were
placed by an estimate.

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
the parsed YAML and refuses one holding a `${{ }}`, which it cannot resolve to a row.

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


This job runs no `go` command, directly or through a script: the binaries job builds every binary
the suite's scripts would have built and hands them over in one artifact. This job pins no
`defaults.run.shell`, so a `run:` that names no `shell:` is executed by `sh -e {0}`, not bash, as
each step's log shows, and must stay POSIX. The one step that names one is the step that tests the
leg's target by name: its `shell: bash` lets it build the label with bash's `${VAR//-/_}`, which
`sh` refuses as a bad substitution (the alone job's step of that name does the same). A script a
step calls runs in the shell its own first line names, out of reach of that `-e`: the suite's,
PostgreSQL's and the record's scripts carry `#!/usr/bin/env bash`. The file store's wait script
and the one-collection.sh it runs carry `#!/bin/sh` and begin with `set -eu`.

The stacks' PostgreSQL binaries, this run's worker count, and the browser-suite script inputs are
passed as arguments or set inside `.github/scripts/dispatch-browser-shard-suite.sh` rather than in
a workflow-level `env:`. DISPATCH_E2E_FILE_STORE_ENDPOINT and DISPATCH_E2E_FILE_STORE_BUCKET stay
in the browser step's own `env:` so no unrelated step inherits them.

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
  actions/download-artifact, first attempt              31   44754421273/136353201422   (carries its own budget)
  actions/download-artifact, second attempt              0   never ran                  (carries its own budget)
  Place the binaries of the attempt that completed       1   44917240344/136887948691
  Make the downloaded binaries executable                1   44917245139/136888588265
  ./.github/actions/setup-bun                            7   44495468251/135462529348
  bun install --frozen-lockfile                         52   44495468251/135462529348
  Build contracts for dispatch e2e                       2   44495468251/135462529348
  Build dispatch dashboard                              45   44430694686/135248042392   (the dashboard job makes it now)
  Download dashboard, first and fallback attempts        -   not in this census         (each has a two-minute limit)
  Read the lanes' PostgreSQL and time its provider      10   44495468251/135462529348
  Start an S3-compatible server for uploaded files       1   44917243574/136888280815
  Wait for the S3-compatible server                     35   44495468251/135462529348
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
The steps without a budget total 565 s with the pull at 355 s, or 520 s without the dashboard
build. Both dashboard download attempts have separate limits.

The job's budget before this census was 540 s for the browser step plus the maxima of 24 legs
in five runs at the two heads that pinned sha256:ba003193 (CI runs 42481141876 and
42483222992, workflow_dispatch runs 42481269619, 42483357068 and 42487610878 of
dispatch-browser-nightly.yaml), 219 s, then the pull at 355 s, and it left out the contracts
build and the placing of the binaries, which this census counts. A measured table carries the
head it was measured at: each rebuild of the image is other bytes (layers 8 to 10 of the
builds of 47a222cd differ, 344 bytes apart over 1.16 GB), so the census's own legs, on the
digest each pinned, are the reading.

THE TWO NETWORK READS, AT A BUSY HOUR. The sum before this census read the binaries download at 5 s and the
image pull, `Initialize containers`, at 45 s, from quiet runs, and on 2026-11-18 a leg of
each job stalled on one of them while its siblings did not: in run 44228250420 shard (4)'s
download of dispatch-e2e-binaries (106 MB, 101 MiB) took 428 s where the run's six other
legs took 2 to 6 s, and the job budget cancelled the leg at about 13 minutes; in run
44213916667 alone (chromium-alone) spent 355 s pulling this image (1,161 MB) where the two
other alone legs took 38 and 39 s, and its budget cancelled it 3 s into its checkout. The
pull's time was one layer: the other nine arrived in 6 s and the 122 MB Firefox layer in
346 s, and shard (4) of that run, pulling in the same minute, took 200 s on two layers. A
merge group drops its entry for a cancelled leg as for a failed one, and every group behind
it is built again. So the download now carries a budget of its own and a second attempt
(.github/ci-notes/dispatch-browser.md#shard-binaries),
and the pull is counted at that 355 s, above the census's 176 s: no step holds it, so no step
budget can cut it and no step can read it again, and Docker's own retry ("Retrying in 5
seconds" in that log) answers a failed read, not a slow one. The job's budget was the
browser step's 1,080 s, the two download attempts' 120 s each, and the steps without a
budget at the census's 565 s: 1,885 s, 31 min 25 s, which rounded up to 32 minutes until the
file store's two steps raised it (below). The browser step's own budget still fires before
the job's.

THE FILE STORE'S TWO STEPS, AFTER THAT READING. Each has a budget of its own, so the job
counts each at it. "Wait for the S3-compatible server" runs one-collection.sh's prepare and
check around its readiness object, and took 17.9 to 24.3 s on a dev box, against the census's
35 s above. Its first wait, for the S3 port, ends when the store answers, and its bound, 2
minutes, decides only a store that never does; the section on why the store's readiness wait
writes, reads and deletes an object derives it. Its `timeout-minutes` is 3: the port wait's
120 s and the step's own 24 s are 144 s, so a store that answers in the bound's last second
still fits. "Check that no write grew the file store", after the browser step, is a read of the
store's log, one request to its master and one `weed shell` command: under a second in each of
CI's four shard legs, and no row above. Its `timeout-minutes` is 2, past its own bounds, 10 s
for the request and 60 s for the shell, so a store that stops answering fails it by the request
that hung, not by the step's end. Including dashboard placement, the steps without a budget sum
to 565 - 35 - 45 + 1 = 486 s. The browser step (1,080 s), four artifact attempts (120 s each),
and the two file-store steps (180 and 120 s) give 2,346 s, or 39 min 6 s. The job allowed 40 minutes.

THE BROWSER STEP'S 34 MINUTES, AFTER THAT READING. The browser step's guard was read again on
2026-12-05 from main's own legs, as
[the step's section](#shard-browser-budget)
records. Over the 72 legs of that 2026-12-05 census, the steps without a budget of their own
sum to 424 s with the pull counted at 355 s (the image pull itself took at most 52 s, run
47489224136, job 145585320707), under the 486 s the job counts. So the job keeps 486 s and
changes by the browser step alone: 2,040 + 120 + 120 + 120 + 120 + 486 + 180 + 120 = 3,306 s,
or 55 min 6 s, and the job allows 56 minutes. Those 72 legs' shard jobs ran 705 to 1,161 s, and
one first download of the binaries reached its two-minute limit (run 47495844252, job
145600978524) and its second attempt took 24 s.

The rows behind those seconds were the suite of the head those runs measured.
The earlier census counted 1,427 rows in 194 files. A default listing counted 1,373 rows in
191 files; a listing that named the three `-alone` projects counted 54 rows in three files.
The ten projects the shard command named (.github/scripts/dispatch-browser-shard-suite.sh)
counted 1,353 rows in 190 files. Four of those projects were in the pull-request lane, which
counted 1,252 rows before filtering by `@pr` and 282 after. The two visual projects held 20
rows, which the visual job ran one at a time.
`packages/dispatch/e2e/configurations.ts#clockSpecNames` lists the current clock specs.
Use Playwright's `--list` with the three `-alone` projects for their current row counts.

## Where the leg count is written, and how it was chosen

The shard job's matrix is the one place the leg count is written. The browser step hands its
script `${{ strategy.job-total }}`, the number of jobs the matrix starts, and the script passes it
to Playwright as the `--shard` denominator
(`.github/scripts/dispatch-browser-shard-suite.sh#--shard=$shard/$legs`). The step's name reads the
count the same way, and the split by row time (packages/dispatch/e2e/shard-reporter.ts) reads it
from that `--shard`, so a change to the matrix moves all three and no line holds a count that can
disagree with it. A denominator other than the jobs that run would leave the rows the placement
gives the missing legs on no leg, and the merge job's reading one would name each of them
(packages/dispatch/e2e/tools/leg-rows.ts). packages/dispatch/e2e/__tests__/shard-split.test.ts
reads the matrix (`shardLegs`) to list the split at the job's count, and refuses a matrix other
than the one key `shard` listing 1 to N: an `include` or a second key changes how many jobs
GitHub starts without changing that list.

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

## Why every job that runs the suite builds contracts first

WHY EVERY JOB THAT RUNS THE SUITE BUILDS CONTRACTS FIRST.
Playwright loads packages/dispatch/e2e/playwright.config.ts before it runs anything of this suite's own, and that config imports e2e/api.ts, which imports `@legion/contracts`.
Playwright's runner is Node, which takes that package's `default` export condition - `dist/`, which is gitignored - so a checkout that has never built it dies while the config loads, with `Cannot find module @legion/contracts/dist/index.js`.
No hook of the suite can be early enough: `globalSetup` runs after the config has loaded.
A workstation gets the build from `bun run e2e`, which carries `build:contracts`; a job that runs Playwright itself needs this step, and every job of this workflow that runs rows carries it, the ask-card job among them: its browser step runs `bun run e2e:ask-card:run`, which builds neither contracts nor the dashboard (packages/dispatch/package.json).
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

One script, called from here and from the alone job's step of this name, as this file's
head says a body the two jobs share must be: it stood as a copy in each job's step
list, the two differing in nothing but the number of copies they made, until a review
read them together (dispatch://INFRA-1443).
Its head says what each line it prints is for. The argument is this job's stack count,
the `--workers 4` the browser step passes Playwright (.github/scripts/dispatch-browser-shard-suite.sh), so the copy time it prints
is this job's own.

## File store

The file store the browser suite uploads through: the server runs with
DISPATCH_FILE_STORE_BUCKET set (e2e/run-server.sh reads
DISPATCH_E2E_FILE_STORE_ENDPOINT), so every upload and download the dashboard makes goes
through the store, as production's does. CI ran it as a `docker run` of this
repository's copy of the SeaweedFS image; a job inside a container can neither start a
container nor reach one, so that image's `weed` binary is baked into this job's image
(.github/docker/browser.Dockerfile) and started here, in the background, on the same
127.0.0.1:18333. Its data directory and its log go under $RUNNER_TEMP, which the run
keeps and the checkout never sees.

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

So, for whoever moves the seaweedfs row of .github/ci-images.yaml to a new version:
read that image's /entrypoint.sh again and reconcile the three image flags with its `server`
case, because they are the script's and this job runs the binary without it. The row
pins a digest, so the entrypoint cannot change under this job between bumps, which is
what makes the rule a read at bump time rather than a check on every run. Read it with
`crane export ghcr.io/cybermonklabs/legion/ci@<the row's digest> - | tar -xO entrypoint.sh`.

## Why the store's readiness wait writes, reads and deletes an object

The readiness wait of the step that started it. An anonymous PUT makes the bucket, as
each stack makes its own (dispatch-e2e-files-worker-N) with the same request
(e2e/harness-pool.ts). Then an object is written, read back and deleted, because a
bucket PUT is answered by the filer alone and says nothing about the volume server the
objects land in: run 42404500479's job 128499619657 passed this wait with a bucket and
then failed ten upload rows nineteen minutes later, every one of them a 502 from the
Dispatch server's own PutObject. A store that cannot take an object now fails here, by
this step's name, with the log the "Start an S3-compatible server for uploaded files" step redirected -- which is what a job in a
container has in place of `docker logs`.

One collection is grown before anything is written, so that no write the run makes grows a
collection: packages/envoy/internal/tests3/one-collection.sh says why a write must not, and it
is the one implementation of the rule, which the Go tests' SeaweedFS container (tests3.Start)
runs too. The wait script (.github/scripts/dispatch-browser-wait-for-store.sh) runs its
`prepare` once the S3 port answers and before the first write, and its `check` after the
readiness object; the step after the browser step runs `check` again over the whole run.
If the filer does not log the marker that follows its configuration change, `prepare`
reissues that directory update at each poll within the same wait.
This wakes a SeaweedFS 3.97 metadata reader that missed the first notification.
`prepare` still waits for the filer to process the marker before any object is written.

Every request to the store has a bound, and every wait ends by its seconds. Each request goes
through the script's s3, under curl's --max-time, and one the store took and did not answer
within it fails the step at once, by name, rather than holding it to the step's 3 minutes or
the job's 56: a
store that is still starting refuses the connection at once instead, which the waits try again
a second later. The store's answers come well inside 10 s. By the server's log of each of CI
run 44425048628's four shard legs, the S3 port's first answer and prepare's first request to
the master both came within 0.29 s of the gateway's start, and the bucket, the readiness
object's write, read and delete and check's request all came within 0.07 s. In three starts
with the store held to a tenth of a CPU on a dev box, the slowest answered request took
0.29 s. So 10 s is a store that stopped answering, and one that takes every connection and
never answers fails the step 10 s into its first request, inside the step's 3 minutes. The object's write has 15 s, past the 10 s after which the filer
answers 500 to a write that waits on storage being made, so that write is tried again and
`check` names its growth. The waits count seconds, not tries, since a try can take its whole
bound: the readiness wait's 60 tries of a 5 s bound held a store that never answered for
361 s.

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
some requests and not others; the step's 3 minutes end it first, well before the job's 56. The
script is POSIX sh, as this job's steps that name no `shell:` are.

## Shard browser budget

The shard job calls Playwright directly so it uses the downloaded dashboard without rebuilding
it. `bun run e2e` would run Vite again. The run starts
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
written into the record directory that the step "What the run left behind" collects and
the upload after it uploads, under
$RUNNER_TEMP beside the stacks' own run directory: a file this step wrote into the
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

## File store environment

The file store the "Start an S3-compatible server for uploaded files" step started. Set on the
browser step alone rather than written to `$GITHUB_ENV`, so no later step inherits it.

## File store check

The file store's `check` again, over the whole run: no write of the suite grew storage, and
the one collection is still the store's only one
(packages/envoy/internal/tests3/one-collection.sh). After a failed suite as after a green one,
since a write that grew storage is what a failed upload row then needs said by name, and only
when the step that waits for the store passed, since without it there is nothing to check.
The check follows both the pull-request and reference-row runs.
Its two-minute step budget exceeds its own request bounds, 10 s for the master and 60 s for `weed shell`, so a stopped store fails by the request that hung rather than by the step's timeout.


## Shard blobs

This leg's half of the run's report. Always, not on failure alone: the merge job reads
every leg's blob, and a leg whose blob is missing fails it by name.

One directory, not the two-line path this upload carried before the container: only the
first line of a multi-line path is translated into the container's own filesystem - a
`${{ runner.temp }}` is the runner's `/home/runner/work/_temp` where the job writes the
container's `/__w/_temp` - and upload-artifact reported `there will be 1 file uploaded`
for a four-line path whose four files all existed (runs 42407623876 and 42409479235).
The browser step writes blob-report/ and rows/ into one directory instead, so the
artifact holds the same two entries under the same names, which is what
.github/scripts/dispatch-browser-latest-blobs.sh and the merge job read.

## What the shard job collects after a run

What the run left behind: in the job's own log, where a reader of a failed row looks
first, and collected into the one directory the `${{ inputs.job }}-record-shard-${{ matrix.shard }}-${{ github.run_attempt }}` artifact takes. A failed row's
trace says what the browser saw; these say what its stack's own servers did, which is
where a stack-only failure (a port, a migration, a server that never came up) is legible.
CI read `docker logs dispatch-e2e-files` for the store before this job ran in a
container of its own; the store's log is a file now, and the stacks' own servers write
beside it. The sampler's two files are already in this directory, which is why the
same artifact carries them in place of the samples artifact this job uploaded before.

The log glob is the run directory e2e/harness-pool.ts made under $TMPDIR, which the browser step
(.github/scripts/dispatch-browser-shard-suite.sh) pointed at $RUNNER_TEMP; mkdtempSync gives the directory a random suffix and each
stack writes under `worker-<its index>/log`, so the glob matches them however many
stacks ran.

Each stack's Postgres log is collected beside them, from `worker-<its index>/postgres.log` (the
binaries provider's `-l`, e2e/harness-postgres.ts). It holds every reset's own lines - `reset:
<phase> …`, each phase's time and the rows each table held at the reset's start (e2e/seed.ts) -
and the plan auto_explain wrote of any statement of a reset that ran slow, so a reset that ran
long names the statement it spent the time in. Those lines are in the server's log alone, at LOG.
What e2e/psql.ts copies to a worker's stderr, which reaches the job's log, is
every WARNING and NOTICE line psql prints for a statement of the worker's session - the reset's
WARNING lines a hung row needs (the backends it ended, the table it waits for and who holds it)
among them, and a notice such as a `drop … if exists` of nothing - but not the warning of the
ROLLBACK the session sends of its own after a failed statement. The browser step keeps the run's
logs whether the leg passed or not (`DISPATCH_E2E_KEEP_LOGS=1`, e2e/global-teardown.ts), so a
green leg's record holds them too, and this job's step "What the run left behind"
(.github/scripts/dispatch-browser-shard-record.sh) prints each stack's count of resets and its
five slowest.

Always, not `if: failure()`: the config retries a failed row once on CI
(`retries: process.env.CI ? 1 : 0`), so a flaky row passes on its retry and this leg
ends green, and the memory and CPU readings are of the run that passed as much as of the
one that did not.

## Shard traces

The traces of the rows that failed, which the "What the run left behind" step does not collect: they are
under the checkout, so this path needs no translation and stays as it was. Always, for
the reason that step gives - `if: failure()` would upload nothing of a row that failed
and passed on its retry, the trace the merge job's flake reading exists to explain among
it. The trace it carries is of the attempt that failed: the config's
`trace: 'retain-on-first-failure'` records the first attempt and keeps it when that
attempt failed. A green run's upload is small.

## Alone jobs

The three projects whose rows are read from the wall clock, one machine each. Each leg runs
one worker and names one project, and a wall-clock project takes nothing else with it - it
names no `dependencies` since dispatch://INFRA-1280 - so nothing else is on the machine
while it measures. The full lane alone: a pull request runs no clock row, since a shard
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

Both mutually exclusive Bazel browser branches allow chromium-alone 12 minutes and each other leg 3 minutes.
The job keeps its ceiling of 18 minutes, which no change raises, 662 s under the step-plus-job sum that [the Bazel steps' section](#bazel-budgets) writes out.
Run 49007650717 measured every clock spec but `deep-documents.e2e.ts`, and the end of this section derives the browser-step values from it, from main's reading with `deep-documents.e2e.ts` and from main's readings of the Dismissed timing row.

The following readings describe the earlier native command.
Its initial `timeout-minutes: 3` budget came from full-lane run 42316487530, at the head that sharded this suite, and the legs other than chromium-alone still carry it.
The readings after `e2e/background-read-budget.e2e.ts` joined the step replaced that limit for a while.
The pull-request lane runs no leg of this job, so there is one run and three legs behind each figure, in seconds:

  step                                    chromium-alone  firefox-alone  webkit-alone
  Browser-test dispatch dashboard                    116            111           141
  every other step summed                             74             72            82

The latest is run 48080947203, ci.yaml's full lane on a pull request labelled
`lane:dispatch_browser`, after `block-places` and `selection-in-view-cost` joined
`chromium-alone`: chromium-alone's browser step took 159 s (job 147541760988), and in the same
run firefox-alone's took 31 s, webkit-alone's 50 s and chromium-bus's 25 s. chromium-alone's
own budget is derived further down this section, from its readings.

The rule is in this file's head. The other legs' browser step reached at most webkit-alone's
141 s over these readings and the nine legs below, so 141 x 1.15 = 162 s -> 3 min. A few legs
of each project is a thin reading, and these are the projects whose rows are read from the wall clock,
so a slower machine moves them further than it moves a parallel row. The 15 per cent the rule
adds is what carries that, and a leg that outran it fails the browser step by name, which is a
reading of its own.

The native job budget, the alone job's `timeout-minutes`, was the rule's arithmetic, read on sha256:ba003193 and not on the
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
dispatch-browser-nightly.yaml. The pull-request lane runs no leg of this job, so CI runs
42481141876 and 42483222992 contribute none. The maximum each step reached over those
nine legs, in seconds:

  step                                                 max
  Set up job                                             2
  Initialize containers                                 45
  actions/checkout                                       9
  actions/download-artifact                              5
  Make the downloaded binaries executable                0
  ./.github/actions/setup-bun                           20
  bun install --frozen-lockfile                          9
  Build dispatch dashboard                              35   (the dashboard job makes it now)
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

The shard job's note "THE TWO NETWORK READS, AT A BUSY HOUR" holds here too, and one of its
two legs is this job's: in run 44213916667 alone (chromium-alone) spent 355 s pulling the
image, and the 6-minute budget cancelled it 3 s into its checkout. The download carries the
same budget and second attempt as there, and the pull is counted at that 355 s. Over the
3-minute browser step, the job's budget counted the browser step (180 s), four bounded
artifact attempts (120 s each), and 137 - 5 - 45 + 355 - 35 + 1 = 408 s for the steps without
a budget: 1,068 s, or 17 min 48 s, rounded up to 18 minutes.

The four-leg reading. Full-lane run 47604994284, at aa99c927d22d63c50a91c9e99ee603e15cab9cbf,
ran this job's four legs, and each of them
passed; its shard legs 5 and 6 failed rows of their own, so the run as a whole did not pass,
but neither is a leg of this job. The jobs API's `started_at` and `completed_at` give each
leg's whole browser step and whole job, in seconds:

  leg              job id          browser step   job
  chromium-alone   145946546136             241   351
  firefox-alone    145946546160              45   134
  webkit-alone     145946546144              60   124
  chromium-bus     145946546109              20   117

A later whole-step maximum was 251 s in run 47635989948.
Before `inbox-dismissed-timing` joined the selection, the whole-step maximum was
chromium-alone's successful 261 s whole browser step in run 47650410195 (job 146094873897).
All four alone legs succeeded, but other jobs failed, so the run as a whole did not pass.
The measurement includes every clock spec that leg ran, background-read-budget among them,
so it replaces the 141 s maximum above rather than adding to it.

For steps without a budget, the retained sum counts each step at the larger of its maximum
over run 47604994284's four legs and the maximum the 408 s above counts it at. Four steps
raise that sum: actions/checkout from 9 to 28 s (chromium-alone), bun install --frozen-lockfile
from 9 to 15 s and Stop containers from 1 to 2 s (both chromium-bus), and the contracts build,
"Build contracts for dispatch e2e", which the 408 s left out, at 1 s. The 1 s the 408 s holds
for the dashboard's placement is what this run measured, and the binaries' placement took 0 s.
Every other step stayed at or under the maximum the table above gives it: Set up job 1 s (2),
Initialize containers 43 s (counted at the busy-hour pull's 355 s), ./.github/actions/setup-bun
3 s (20), the PostgreSQL reading 2 s (3), the three uploads 2, 2 and 1 s, still three steps
(2 + 2 + 1), What the run left behind 0 s, the two post-run steps 1 s each, and Complete job
0 s (1). The two first downloads took 5 s and 3 s at most, inside their 2 minutes, and neither
second attempt ran. So the steps without a budget sum to 408 + 19 + 6 + 1 + 1 = 435 s.
With the 6-minute browser-step budget, that reading gave the job a sum of 360 + 4 x 120 + 435 =
1,275 s, or 21 min 15 s, rounded up to 22 minutes.

Full-lane run 48046350723, at d33ed58c0911e5c67b54d4a401f9b713efc1d799, measured the combined
selection, with `inbox-dismissed-timing`, on all four alone legs, and each passed. The jobs
API gives each leg's whole browser step and whole job, in seconds:

  leg              job id          browser step   job
  chromium-alone   147420066261             255   329
  firefox-alone    147420066311              45   141
  webkit-alone     147420066590              63   130
  chromium-bus     147420066178              25   107

At that reading, the browser step's measured maximum stayed 261 s, from job 146094873897
of run 47650410195: run 48046350723's maximum of 255 s was not more.
A later run replaces that maximum only when it measures more; a timeout or failed assertion
is not a complete measurement.
[The rule in this file's head](#the-suite-its-two-lanes-and-the-budget-rule-every-job-follows)
gave 261 x 1.15 = 300.15 s, rounded up to a 6-minute browser-step limit.

For steps without a budget, each step keeps the larger of its retained maximum and the new
measurement. In that run, `actions/checkout` rose from 28 to 38 s on `firefox-alone`.
No other step without a budget exceeded its retained maximum.
Initialize containers took 38 s and stayed counted at the busy-hour pull's 355 s.
The retained sum became
435 + (38 - 28) = 445 s. The two first artifact downloads took at most 3 s each, inside their
2 minutes, and neither second attempt ran.

That gave the job 360 + 4 x 120 + 445 = 1,285 s, or 21 min 25 s, rounded up to 22 minutes.

Full-lane run 48100526008, at fb191023ef17f357222854dbe361e04b1452a335, measured the same
combined selection on all four alone legs, and each leg passed:

  leg              job id          browser step   job
  chromium-alone   147611837733             291   389
  firefox-alone    147611837700              44   156
  webkit-alone     147611837726              50   142
  chromium-bus     147611837753              25   124

The native command's complete whole-step maximum was 291 s, replacing 261 s.
At that reading, the rule gave 291 x 1.15 = 334.65 s, rounded up to the same 6-minute browser-step limit.
For steps without a budget, only `bun install --frozen-lockfile` raised a retained maximum,
from 15 to 18 s. Initialize containers took at most 45 s, below the retained 355 s.
Checkout took at most 26 s, below the retained 38 s.
The retained sum became 445 + (18 - 15) = 448 s.
The first binaries download took at most 38 s and the first dashboard download 3 s,
inside their 2-minute budgets. Neither second attempt ran.

The native job counted the browser step (360 s), four bounded artifact attempts (120 s each) and
the retained 448 s: 360 + 4 x 120 + 448 = 1,288 s, or 21 min 28 s, rounded up to the same
22-minute job limit. These limits described the native command, not the Bazel wrapper.

The Bazel job budget starts from that 448 s of overhead.
The completed jobs APIs for native run 48197865098 and Bazel run 48207550988 expose the same two post operations.
Setup-bun's post maximum rose from one second to six seconds, adding five seconds.
Checkout's post maximum stayed at one second.
There is no new distinct post operation.

Run 48207550988's four alone legs passed, but the run failed elsewhere and lacked the `background-read-budget` clock rows (`e2e/background-read-budget.e2e.ts`).
Their browser steps do not measure the Bazel command with those rows, and those legs do not establish a cold-cache condition.
The [earlier budget model](https://github.com/cybermonklabs/legion/blob/f6e969538d9747d457ad3cf40e39593b7e7e07c6/.github/ci-notes/dispatch-browser.md#L92-L103) records a 62 s data-build maximum from its no-restored-cache sample.
Run 48207550988 gives a later 7 s set-up maximum.
Its data build took 52, 60, 43 and 50 s on chromium-alone, webkit-alone, firefox-alone and chromium-bus.
Those lower readings do not replace the model's recorded cold maximum.

Integrated run 48281005114, attempt 1 of a pull_request run at aa066ccfb9e186bf660f63f7354e6a8d8f3f9e49, measured the Bazel command on all four alone legs.
Each leg passed, but other jobs failed, so the run as a whole did not pass.
Every leg ran the selected-unit branch, and every target-by-name branch skipped.
The jobs API gives each leg's whole browser step and whole job, in seconds:

  leg              job id          browser step   job
  chromium-alone   148225424092             285   415
  firefox-alone    148225424114              41   191
  webkit-alone     148225424095              60   213
  chromium-bus     148225424069              30   175

At that reading, the browser-step maximum was chromium-alone's 285 s.
The rule gave 285 x 1.15 = 327.75 s, rounded up to a 6-minute limit for both browser branches.
Neither run 48207550988 nor run 48281005114 measured the target-by-name branch: it skipped on every leg of both.
Its limits rest on the source comparison in [Alone browser budget](#alone-browser-budget): it runs the same suite script over the same rows.
The 291 s above is the native command's reading, not a Bazel measurement, and stays as history.

For steps without a budget, each step keeps the larger of its retained maximum and the integrated measurement.
Only "What the run left behind" rose, from 0 to 1 s.
Every other step without a budget stayed at or under its retained maximum, the two Bazel steps among them.
Set up Bazel took at most 7 s, the retained maximum.
The data build took at most 52 s, below both run 48207550988's 60 s and the retained model's 62 s cold maximum.
The first binaries download took at most 4 s and the first dashboard download 2 s, inside their 2-minute budgets.
The steps without a budget, other than the two Bazel steps, sum to 448 + 5 + 1 = 454 s.

The selected-unit action downloads its target list, runs Bazel, copies BEP/testlog output and uploads that output inside the browser step.
That work counts inside the browser-step limit, not again at job level.
The two setup-bazel cache actions restore only and add no cache-save post-step.
Only one browser branch runs in a job.
The sum therefore counts one browser-step limit and four 120-second artifact attempts.

With the 6-minute limit, the job's arithmetic was `360 + 4*120 + 454 + 7 + 62 = 1363 seconds`, 22 minutes 43 seconds, rounded up to 23 minutes.

chromium-alone runs the wall-clock specs `clockSpecNames` names, and it alone runs
`conversation-large.e2e.ts`, whose three rows read one issue of 3,500 comments that its
`beforeAll` seeds once. On pull-request run 47943619221, at 0fe7764b4d70, chromium-alone's
browser step ran 27 rows in 176 s (23:38:55Z to 23:41:51Z; 2.9 min in Playwright's report),
46 s of it that seed. The other three legs' browser steps took 43 s (firefox-alone), 60 s
(webkit-alone) and 20 s (chromium-bus). That run held no `background-read-budget.e2e.ts`, and
alone it gave chromium-alone's browser step 176 x 1.15 = 202.4 s, rounded up to 4 minutes.
The other legs keep 141 x 1.15 = 162 s -> 3 min, which none of them came near in either run.
One run is a thin reading, as the 141 s above was, and a leg that outruns its budget fails the
browser step by name.

Run 48281005114's 285 s held `background-read-budget.e2e.ts` and not `conversation-large.e2e.ts`, and run 47943619221's 176 s held the second and not the first.
Until a run measured the two together, chromium-alone's browser step took 9 minutes from those two readings added, (285 + 176) x 1.15 = 530.15 s, which counted the clock specs both runs held twice.
The job counted that 540 s limit: `540 + 4*120 + 454 + 7 + 62 = 1543 seconds`, 25 minutes 43 seconds, rounded up to 26 minutes.

Run 48546107493, attempt 1 of a pull_request run at d8122f14ae8a2abe297b68d6e74b0a4a5d29b94e, was the first run to hold both clock specs.
Each alone leg passed; every leg ran the selected-unit branch, and every target-by-name branch skipped.
The jobs API gives each leg's whole browser step and whole job, in seconds:

  leg              job id          browser step   job
  chromium-alone   149173689228             392   549
  firefox-alone    149173689539              51   195
  webkit-alone     149173689486              71   233
  chromium-bus     149173689230              29   194

Run 48450818749, attempt 1 of a pull_request run at b0f24295a55c6f393abddee40fed22a0f549b874, held both specs too, with an older walk of the paged comments route in `conversation-large.e2e.ts`.
Its chromium-alone leg (job 148840788444) took 351 s in its browser step and 496 s as a job.
The maximum over the readings that held both specs was run 48546107493's 392 s.
So chromium-alone's browser step took 392 x 1.15 = 450.8 s, rounded up to 8 minutes, in both browser branches, and the job `480 + 4*120 + 454 + 7 + 62 = 1483 seconds`, 24 minutes 43 seconds, rounded up to 25 minutes.
Set up Bazel took at most 7 s (webkit-alone), the retained maximum, and the data build at most 55 s (chromium-alone), below the retained 62 s.

On main, `block-places` and `selection-in-view-cost` joined chromium-alone after the base those two runs merged.
Run 48080947203, above, read chromium-alone at 159 s with `block-places` and `selection-in-view-cost` and without `conversation-large`.
The first full-lane runs that held all three of those specs read it at 197 s (run 48605114674) and, after a merge of main, cut it at its 4-minute budget after 239 s (attempt 1 of run 48695701924); the re-run of that job at the same head took 224 s (attempt 2, 03:16:51Z to 03:20:35Z), and its whole job 371 s.
Every spec of the leg was slower there than at 197 s, main's own included (`conversation-large` and `heavy-bodies` 11 per cent each), so the reading is the leg's and not one spec's.

Run 48749834018, attempt 1 of a pull_request run at b0e5c2ee2873bc0920c2c05174a2b48d1e291944, held `selection-in-view-cost.e2e.ts` beside `background-read-budget.e2e.ts` and `conversation-large.e2e.ts`, and not `block-places.e2e.ts`.
Each alone leg passed; every leg ran the selected-unit branch, and every target-by-name branch skipped.
The jobs API gives each leg's whole browser step and whole job, in seconds:

  leg              job id          browser step   job
  chromium-alone   149883506140             396   549
  firefox-alone    149883506196              38   176
  webkit-alone     149883506584              67   216
  chromium-bus     149883506463              27   169

Until a run measured `block-places.e2e.ts` beside `background-read-budget.e2e.ts`, chromium-alone's browser step added to run 48749834018's 396 s the 48 s by which run 48695701924's 224 s, with `block-places` and `selection-in-view-cost`, exceeded run 47943619221's 176 s, with neither.
That gave it (396 + 48) x 1.15 = 510.6 s, rounded up to 9 minutes, in both browser branches.

Then `deep-documents` joined the leg's specs on main with its five rows. On pull-request run
48960447382, at 3001de2a450e, without `background-read-budget.e2e.ts`, chromium-alone's step took
293 s (job 150594178574, 10:26:57Z to 10:31:50Z), 69 s more than run 48695701924's 224 s
without `deep-documents.e2e.ts`, and its whole job 444 s. The other legs took 59 s
(firefox-alone), 65 s (webkit-alone) and 44 s (chromium-bus).

This branch's pull-request runs at the heads that hold `block-places.e2e.ts` beside
`background-read-budget.e2e.ts`, and not `deep-documents.e2e.ts`, read chromium-alone's whole
browser step at 365 s (job 150610786268 of run 48965762647), 385 s (job 150661921766 of run
48979155799), 482 s (job 150711314642 of run 48997249068) and 484 s (job 150742392118 of run
49007650717). Each alone leg passed; every leg ran the selected-unit branch, and every
target-by-name branch skipped. The other legs took at most 79 s (webkit-alone, job 150661921736).

Then the Dismissed timing row (`inbox-dismissed-timing.e2e.ts`) went from eleven counted pairs after one warm-up pair to thirty-two after six, each page sent to a blank page once its load is read.
Over the 57 chromium-alone legs of ci.yaml's pull-request runs from 11:09Z to 12:24Z on 2026-12-13, before that change, main's browser step took 192 to 333 s, median 268 s, and the row 12.4 to 29.2 s over the 55 of them whose blob report holds it.
The longest leg, job 151060783510 of run 49107222212, took 333 s, 29.2 s of it the row.
After the change, the row took 37.5 to 63.0 s over 50 runs of the whole leg, one runner each (all 30 legs of run 49115966595 and the 20 legs run 49119511399 finished before it was cancelled for a newer head; the 63.0 s is the span between the list reporter's lines for the row before it and for it, which prints it as `1.0m`), and 47.0 s in its pull request's own leg, whose browser step took 259 s (job 151087963258 of run 49115971593).
On main, without `background-read-budget.e2e.ts`, that gave chromium-alone 333 - 29.2 + 63.0 = 366.8 s, 367 s, and an 8-minute bound.
The added time is the row's own loads, which is the measurement the row needs, so the bound rises rather than the row shrinking.

No run has measured `deep-documents.e2e.ts` or the timing row's thirty-two pairs beside `background-read-budget.e2e.ts`.
The provisional combined-step estimate adds to the 484 s longest branch reading the 69 s difference between main's two `deep-documents` readings and the timing row's whole 63.0 s maximum, since the row's time in job 150742392118 is not read.
That gives (484 + 69 + 63) x 1.15 = 708.4 s, rounded up to 12 minutes, in both browser branches.
Adding only the row's increase in main's longest leg, 63.0 - 29.2 = 33.8 s, gives (484 + 69 + 33.8) x 1.15 = 674.8 s, which rounds up to the same 12 minutes.
The other legs keep 141 x 1.15 = 162 s -> 3 min.

Bazel's timeout on the leg's target must sit above that bound too. The BEP of run 48960447382
records `testAttemptDurationMillis` 273680 for `//packages/dispatch:e2e_chromium_alone`, an
attempt of 273.68 s, under `testTimeoutSeconds` 300, Bazel's `moderate`: 274 x 1.15 = 315 s
passes 300 s, so that target takes `long`, 900 s (packages/dispatch/BUILD.bazel). 900 s is above
the step's 720 s, so the step's bound precedes the target's and fails the step by name. The other legs'
targets keep `moderate`, whose 300 s is above their 3 minutes.

What still holds in CI: Playwright goes on to a `deep-documents` row's next step after a missed
deadline, but the leg's 12-minute step bound bounds the whole leg. The leg's estimated 616 s
leaves that bound 104 s, so a row that spends more than that on missed deadlines ends the leg at
the browser step, which fails by name.

For steps without a budget, each step keeps the larger of its retained maximum and the new
readings. Runs 48960447382, 48979155799 and 49007650717 raised four of them: "Make the
downloaded binaries executable" from 0 to 1 s (job 150594178574), "Place the binaries of the
attempt that completed" from 0 to 1 s (job 150661921736), the blob report's upload from 2 to
3 s and the failed rows' traces' upload from 1 to 3 s (both job 150742392118). Checkout took at
most 26 s and `bun install --frozen-lockfile` 18 s, at or under the retained 38 and 18 s, and
Initialize containers at most 69 s, under the retained 355 s. So the steps without a budget sum
to 454 + 1 + 1 + 1 + 2 = 459 s. Set up Bazel took at most 15 s and the data build 68 s (both
job 150742392118), above run 48960447382's 10 s and the retained 62 s cold maximum.

The job's arithmetic counts that 720 s limit, the longest leg's, with the rest as above:
`720 + 4*120 + 459 + 15 + 68 = 1742 seconds`.
That is 29 minutes 2 seconds.
The job's ceiling stays 18 minutes, since no change raises a ceiling, so the sum is 662 s over it.
The whole chromium-alone job took 714 s in job 150742392118 of run 49007650717.
The sources are the historical readings above, the completed jobs APIs of runs 48197865098, 48207550988, 48281005114, 48450818749, 48546107493, 48749834018, 48960447382, 48965762647, 48979155799, 48997249068 and 49007650717, the readings of runs 47943619221 and 48695701924, main's Dismissed timing readings of runs 49107222212, 49115966595, 49119511399 and 49115971593, and the actions:
`.github/actions/bazel-test/action.yml` and `.github/actions/setup-bazel/action.yml`.
The job derivation retains the maximum for each unbudgeted step and counts only its executable path.
The measured overhead of 230 s (714 - 484) leaves the 720 s browser step inside the 1,080 s job ceiling.
If downloads consume their full bounds, the job ceiling can fire first.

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

Why a leg of this job and not a shard leg. A shard leg runs a lane's ten projects in one run,
which that refusal turns down, and its four stacks would need four buses; a leg of this job
runs one project on one stack
(`.github/scripts/dispatch-browser-alone-suite.sh#--project="$project" --workers=1`), which is the
whole of what the bus project asks. Its rows read no clock. Like the three clock projects, it
downloads the binaries and the dashboard, builds the contracts, and starts one stack's Postgres
without a file store. `packages/dispatch/e2e/__tests__/shard-split.test.ts#shardSuiteScript`
holds the shard job's lanes to naming no bus project, and the shard split places none of its
rows. The merge job reads the leg as it reads every alone leg, `alone-share (chromium-bus)` becoming
`alone-chromium-bus`, so the artifact key does not change.

Where its bus comes from. Each stack of a bus run starts one natsd of its own before its
harness (`packages/dispatch/e2e/harness-pool.ts#startPool`), the nats-server of
`packages/envoy/internal/testnats/cmd/natsd/main.go#run`, JetStream on, on a loopback address it
claims for itself (127.0.0.1 off Linux) and a port the kernel chooses, both read back from its
log; the starter is
packages/dispatch/e2e/harness-bus.ts, beside harness-postgres.ts. Its address reaches both
readers as the stack's
`DISPATCH_E2E_NATS_URLS`: `packages/dispatch/e2e/run-server.sh#nats_urls` hands it to the
server as its NATS_URLS, and `packages/dispatch/e2e/fake-envoy.ts#readBusFrames` reads the
frames the outbox publishes on `notifications.agent.>` off it, which the rows read through
`GET /__fixture/bus-frames`; a listener started with no bus answers that read 409, and a row
fails on it. The binary is the one the binaries job builds beside the server
(`.github/scripts/ci_workflow_rules.py#BINARIES_FILLS`),
from the go-browser-binaries objects that job restores, which ci-caches.yaml's fill builds with
the same text, natsd included: this job runs no Go, for the container reason the binaries job's
head gives, and no second build of nats-server is made. It lands in the directory the leg's
script exports as DISPATCH_E2E_BROKER_BIN_DIR
(`.github/scripts/dispatch-browser-alone-suite.sh#DISPATCH_E2E_BROKER_BIN_DIR`), made executable
with the rest. A run outside CI builds natsd once itself, with the caller's toolchain, into
packages/envoy/out.

What it costs. Three rows on one stack: the two answer rows,
each an answer through the Inbox and the outbox's publish and record of it, and the answer
box's row, a walk of the writing list's box with a question back and an answer, so 10 to 20 s
each for the first two and 30 to 60 s for the third was the expectation, with natsd's start of
well under a second added to the stack's. Its first full-lane run, 47604994284, took less: the
jobs API's time for the browser step of `alone (chromium-bus)`, which passed, was 20 s, and for
the job 117 s; run 48080947203 read that step at 25 s.
The leg's browser step now has the other legs' 3-minute limit, inside the job's 18-minute ceiling.
In integrated run 48281005114, its Bazel browser step took 30 s and its job 175 s.
[The job's budget section](#alone-budget) preserves those measurements and gives the Bazel accounting.
Its measured step was well under one shard leg, whose browser step took a median 428 s
over the legs its budget was read from.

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

Each alone Bazel target runs `.github/scripts/dispatch-browser-alone-suite.sh`, which calls Playwright directly and uses the downloaded dashboard without rebuilding it.
`bun run e2e` would run Vite again. The run starts
its own servers: `globalSetup` starts this run's stacks on ports the OS chooses and
writes them into the environment every worker inherits, and `globalTeardown` stops them
(e2e/global-setup.ts, e2e/harness-pool.ts). The contracts step, "Build contracts for dispatch e2e", is what
Playwright's own Node runner needs, for the reason that step gives.

Each target's Playwright command, flags and sampler are in `.github/scripts/dispatch-browser-alone-suite.sh`.

The selected-unit action maps the sorted targets to legs 1 through 4: `chromium-alone`, `chromium-bus`, `firefox-alone` and `webkit-alone`.
The nightly branch names the same target from `matrix.project`, replacing hyphens with underscores.
Both branches use `bazel test --config=ci` and forward the same environment:
`DISPATCH_E2E_PG_CONNECTIONS`, `GITHUB_WORKSPACE`, `RUNNER_TEMP`, `PLAYWRIGHT_BROWSERS_PATH`, `LC_ALL` and `LANG`.
The action additionally records BEP/test output and uploads it within the browser step.
Both branches run the same suite script, project argument and connection argument.
This source comparison establishes the same row selection, not a measured duration.
Integrated run 48281005114 measured the selected-unit branch only, and the target-by-name branch's limit rests on this comparison.

One stack here, not four: it is one per Playwright worker, and this leg runs one
worker, which the command of .github/scripts/dispatch-browser-alone-suite.sh says in
`--workers=1` rather than leaning on the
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
`background-read-budget`, `block-places`, `conversation-large`, `deep-documents`, `heavy-bodies`,
`inbox-dismissed-timing`, `nested-directive`, `priority-page-lab` and `selection-in-view-cost`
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

Both browser branches allow chromium-alone 12 minutes and the other legs 3 minutes, under the job's ceiling of 18 minutes.
[The job's budget section](#alone-budget) derives them and keeps run 48100526008's native measurement as history.
chromium-alone's provisional 12 minutes combine run 49007650717's measured 484 s, which held every clock spec but `deep-documents.e2e.ts`, the 69 s difference between main's readings of 293 s (run 48960447382) and 224 s (run 48695701924), and the Dismissed timing row's 63.0 s maximum after it went to thirty-two counted pairs.
The other legs' 3 minutes rest on the 141 s, which none of those runs came near.
The containerised reading taken on sha256:ba003193 moves none of them: the most this step took over the nine legs listed there is 69 s.
The `e2e_chromium_alone` target uses Bazel's `long` timeout class so its own limit cannot expire before the 12-minute browser-step limit.
The other three alone targets stay `moderate`.
No Playwright row guard changes.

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

## Multiprocess rows

The browser target runs the [two-builds rows](#two-builds), [dashboard rows](#multiprocess-dashboard) and [sign-in row](#multiprocess-sign-in) in that order.
Its [Bazel budget](#bazel-budgets) accounts for those three parts together.

The browser suite's two-process mode (packages/dispatch/e2e/harness-processes.ts): two
envoy-dispatch processes against one Postgres, behind e2e/round-robin-proxy.ts, which is what a
rolling release puts in front of a browser. In the two-builds step B serves the previous
release's web dist, so a tab of one build meets the other build's process; in the steps after it
B serves the same dashboard as A. It runs only the *.multiprocess.e2e.ts specs, in Chromium, in a
job of its own so the default suite's job does not wait on the previous release's build and two
more servers.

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

The budgets of the install, dashboard and sign-in steps, and the job's `timeout-minutes` from them, are
measured (the connections step's is the floor, as the end of this section says): GitHub's
jobs API over the 397 of the newest 400 ci.yaml runs that could be read, created between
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
without one, rounded up: 4 + 4 + 2 min plus 135 s = 13 min, until the job's Postgres moved
from a `services:` container to the harness's own (.github/ci-notes/dispatch-browser.md#multiprocess-rows says why). That added
two steps: the image's pull, which has no budget and counts at the 120 s the visual job
counts its pull of the same digest at (the time a browser step spent before its stack's
first output on the run that found the need; the pull took 13 s in run 44480885813), and the
connections read, which takes the two-minute floor until runs of it are measured. 4 + 4 +
2 + 2 min plus 135 s and 120 s = 16 min 15 s -> 17 min. The dashboard step now also starts
the stack's container and builds the stall library, and its four runs since took 118 s,
114 s, 96 s and 106 s (runs 44480885813, 44501665975, 44528268121 and 44549420195), inside
the 202 s its 4 min derives from. With budgets on the steps, the
`if: failure()` upload of `${{ inputs.job }}-multiprocess-test-results-${{ github.run_attempt }}` still runs, which a cancelled job skips.

The move into this workflow changed none of that: the job runs the same steps on the same
machine, and full-lane run 42316487530 falls inside every figure above - 9 s install,
191 s dashboard, 12 s sign-in, 96 s in the steps without a budget, 313 s whole. The first
full-lane run after this job's Go cache restore moved from go-envoy to go-envoy-test,
42614920253 (job 129152410448), is inside them too - 9 s install, 106 s dashboard, 8 s
sign-in, 96 s in the steps without a budget, 219 s whole - and that restore reads
go-envoy-test-Linux-go1.27.3, 677,668,128 bytes, 22 s of those 96.

The two dashboard downloads have separate two-minute limits. Until the two-builds step, the job
also built a second bundle of this source for B, counted at the previous dashboard build's 45 s,
and the placement counted at 1 s: 135 + 45 + 1 = 181 s for the steps without a budget, and 4 +
4 + 2 + 2 + 2 + 2 min plus 181 s and 120 s = 21 min 1 s -> 22 min. That build is gone. In job
144795569993 (run 47255389186, main, 2026-12-04, 4 min 23 s whole) it took 47 s, beside 73 s
for the dashboard step, 13 s for the sign-in step, 10 s for the install and 13 s for the pull.

The job runs six steps more now: the fetch of main's history, the resolve, the restore and the
build of the previous release, the retention tool and the two-builds step. The first four are the
dispatch-two-builds job's steps of the same names, run the same way, so they count at that job's
figures. Over its 13 jobs that concluded success in the 100 newest completed ci.yaml runs, read
on 2026-12-04 (created 05:17Z to 06:23Z; the jobs of one more run could not be read), the fetch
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

So the steps without a budget count at 135 + 1 + 1 + 3 + 140 = 280 s: every other step, the
placement, the resolve, the restore and a missed build. The job is 2 + 2 + 2 + 3 + 4 + 2 + 5 +
4 + 2 min - the fetch, the two downloads, the retention, the install, the connections, the
two-builds, the dashboard and the sign-in steps - plus 280 s and 120 s, 32 min 40 s, rounded up
to 33 minutes. The pod figures - the missed build, the retention walk and the two-builds rows -
are measurements of another machine, two CPUs against the runner's four. Each is above every CI
reading of its step, and the rule takes the measured maximum, so a CI run replaces one only by
measuring its step above it.

The dashboard step keeps the 4 minutes its 202 s derives from. It ran the two-builds spec's walk
and focus rows until the two-builds step took that spec, and it now runs the cross-build spec's
two kept-write rows. Run 47309483970 (job 144978598086) measured the step at 40 s with those two
rows in it, and the 202 s is still the step's measured maximum, so by the rule in this file's head
the budget stays at 4 minutes.

## Why the two-process job fetches main's history and the release tags

The bounded loop of the dispatch-two-builds jobs' step of the same name
(.github/workflows/ci-job-dispatch-two-builds.yaml), one script both run,
.github/scripts/fetch-main-history.sh (its test: fetch-main-history.test.sh), for the reason the comment
above that job's checkout gives: packages/envoy/scripts/build-dispatch-build.sh reads origin/main,
the legion-envoy-v* tags and the history that joins them to HEAD, and the checkout takes this
commit alone. The step fetches main and the release tags with their history but no file contents
(--filter=blob:none, and --unshallow on the one-commit checkout), and git archive fetches a
release's files only when a build reads them, which a restored build does not. The repository is
public, so the fetch needs no token and the checkout keeps none. Each attempt carries 30 s and
the step 2 minutes, and between attempts it ends every git process and deletes the locks a killed
git can leave, as that job's does. e2e/tools/retention-pair.ts reads the same history and tags
(`git merge-base HEAD origin/main`). The fetch took at most 5 s in the dispatch-two-builds jobs
the job budget's section counts.

## Multiprocess cache

go-envoy-test, restored only: this job's `go build -o ./dispatch-e2e ./cmd/dispatch` builds with
cgo on, as go-envoy-test's fill does, so that family's entry holds its closure. Measured in the
4-CPU build-cluster pod of .github/ci-notes/ci-caches.md#the-go-browser-binaries-family (main
1cd586b462b): 6.2 s and 1 compile on a go-envoy-test entry, against 26.7 s and 250 compiles on a
go-browser-binaries entry, whose objects are `CGO_ENABLED=0` ones. It saves none.

## Previous release

The newest legion-envoy-v* release in the history of `git merge-base HEAD origin/main`, the release
production ran before this change, which `build-dispatch-build.sh --previous-release --resolve`
prints without building it, so the restore after it can key the entry on its commit. It is the
release the dispatch-two-builds job takes as its previous build on every run that names none. This
job names no other: a dispatch that names another previous build runs the dispatch-two-builds job
alone.

## Previous build

Restored only, under the key and the path the dispatch-two-builds job restores, written the same:
.github/workflows/ci-caches.yaml's dispatch-builds job fills that entry in main's scope on each
push to main and again once a release is tagged, and every pull request and merge group reads it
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
tree's web/dist as A and the previous release's `web/` as B, file by file (e2e/two-builds-pair.ts).
Where each holds a lazily loaded file the other does not hold with the same bytes, a witness each
way, it builds nothing and its last line is empty. Otherwise it builds the release tags newest
first, below B's own release, with build-dispatch-build.sh into $RUNNER_TEMP/dispatch-retention,
and takes the first whose web dist holds witnesses both ways with A; its last line is then that
build's directory. The step prints the tool's report and hands its last line to the two-builds
step as DISPATCH_E2E_RETENTION_BUILD, so that step's retention rows roll over the build this step
took and build nothing inside the browser step's budget, and where the line is empty they skip
with the pair's verdict as their reason. A walk the tool cannot finish - a candidate whose build
failed, or none down to legion-envoy-v30.11.0 that qualifies - exits 1, which fails the step,
and the tool's stderr names each candidate it tried. It stands after the dashboard's placement,
which it reads, and after the go-envoy-test restore, since a build it starts runs go.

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
job on a miss, and in each candidate the tool builds, and none of them carries the stamp of the run
that builds it, which A's dashboard carries (GITHUB_SHA). A release that reads the same sources as
this tree therefore still pairs with A as two builds with witnesses both ways, and the tool builds
nothing, on a hit and on a miss. That holds only while the stamp exists: a release and this tree
with the same sources are one build once a change removes `__DISPATCH_BUILD__`, and the tool then
walks down to the newest release whose lazily loaded files differ, which can take many builds. The
budget above re-derives from the first runs after that change.

## Multiprocess server

run-server.sh builds it too, inside the harness's boot wait for each server
(e2e/harness-start.ts, bounded by the listener's bootMs); built here, both servers find it
current and start in seconds.

## Chromium install

No apt in this step at all. Playwright's `chromium` entry in its ubuntu24.04-x64 table
adds no package this GitHub ubuntu-24.04 image lacks, so `--with-deps` installed only
Playwright's `tools` list: the CJK, Thai and Cyrillic font packages and xvfb. Measured
at the merge base in job 127214381394, that was `0 upgraded, 9 newly installed`, `Need
to get 21.1 MB of archives`, plus 12.8 MB of package indexes in `apt-get update`. All
of that is gone, and with it this step's removal of the runner image's chrome-stable
apt source, which it carried only because that source's index intermittently failed
`apt-get update`.

The fonts are not needed: this job's specs are every *.multiprocess.e2e.ts there is --
coedit, cross-build, read-marker-disk-stall, signin and two-builds today
(`packages/dispatch/e2e/configurations.ts#multiprocessSpecs` matches them by that suffix, so a new
one joins without an edit here) -- and they run
headless Chromium and compare no screenshot (none holds `toHaveScreenshot` or
`toMatchSnapshot`), and fonts-liberation and fonts-noto-color-emoji are on the image
already. A row that later needs CJK or Thai glyphs would fail visibly.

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
The digest is the browser steps', written in each job that cites this section once in its pull and once in each of its browser steps: four times in the two-process job, twice in the embedder and ask-card jobs.
A job's copies must stay the same: a pull of another digest leaves a browser step to pull its own.
Each new step's name carries the lane, as the embedder job's build step's does, for the reason .github/ci-notes/dispatch-browser.md#embedder-server gives.

## Postgres connections

The stack's connection limit, read outside the browser steps' budgets, where
e2e/harness-postgres.ts would otherwise compile it (DISPATCH_E2E_PG_CONNECTIONS), as the
visual job reads it. Two processes fit in it: it is testlimits.FullSizeServerConnections,
sized for eight (testlimits.MaxProcessesAtOnce), with the server's superuser reserve on top.
The binaries job publishes the same limit for the shard and alone jobs, whose containers have no Go.
`e2e/harness-postgres.ts` reads that output through `DISPATCH_E2E_PG_CONNECTIONS` instead of compiling the helper there.


## Two builds

Runs e2e/two-builds.multiprocess.e2e.ts alone, with Dispatch A serving this tree's web/dist and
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
spec only in a run that names a B. The cross-build spec runs against a previous release in the
dispatch-two-builds job, with that release's server beside its dist.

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
dashboard, downloaded from the dashboard job: the step names no DISPATCH_E2E_WEB_DIST_B, and
e2e/playwright.config.ts leaves the two-builds spec out of a run that names no B, so the step
before runs that one. `bun run e2e:multiprocess:run` runs the rows alone, where
`bun run e2e:multiprocess`, the command a person runs, builds the contracts and the dashboard first
(packages/dispatch/package.json).
It runs against one Postgres the harness
starts from the image the "Pull the multiprocess stack's Postgres image" step pulls. DISPATCH_E2E_PG_STALL_DIR is the directory the
harness builds e2e/fsync-stall.c into and preloads into that server, which
e2e/read-marker-disk-stall.multiprocess.e2e.ts needs: on GitHub Actions
(GITHUB_ACTIONS=true) the row fails without it, and elsewhere, an agent's shell
included, it is skipped. The runner's own cc builds it.

## Multiprocess sign-in

Both processes sign people in through the dev OIDC issuer (DISPATCH_E2E_SIGNIN=oidc,
e2e/harness-signin.ts), and its one spec starts a sign-in on A and completes it on B. The
step before built the dashboard; B serves A's build, which this spec does not tell apart.
Its Postgres is a second one the harness starts from the same image.

## Multiprocess traces

`if: failure()`, which this job can afford where the shard job cannot: its project sets
`retries: 0` (e2e/playwright.config.ts), so a row that fails fails this job and this
upload runs. The shard job's copy is `if: always()` because a retried row there can pass
and leave the job green.

## Embedder

The rows that read what the bar costs a model, which no other lane runs. The two tiers of
the command bar are a claim about embeddings - a keystroke makes none and a pause makes
exactly one - and the only thing that can read a count back is the fake embedder
(e2e/fake-embedder.ts) the server calls as it calls Bedrock, under DISPATCH_E2E_EMBEDDER=fake
(e2e/harness-embedder.ts). That switch is the server's, chosen before Playwright starts, so
no project of another lane can carry it and e2e/search-tiers.e2e.ts skips everywhere else.
This job is where it runs.

On the pull-request and full lanes, where the alone and multiprocess jobs run on `full`
alone: this is one Chromium install and two rows of about 90 s, and it holds a check of the
pull request it is on (check k2 of the embedding bar's issue, the bar's embedding count) rather
than a clock reading or a second server shape. A lane that skipped it would leave the claim
unread until the merge queue.

Its rows upload no blob report, as the multiprocess job's do not: the merge job joins the
shard and alone legs, and this job's own conclusion is what the calling job (ci.yaml's
dispatch-browser or dispatch-browser-pr) reads. It is in the merge job's `needs` and in that job's name filter, where it gets a
null leg and is passed over by reading one, exactly as multiprocess is.

The embedder upload uses `if: failure()`.
Chromium retries a failed row, but a row that still fails after its retries fails the job and triggers that upload.


No budget measured on this file's own runs yet, so the embedder job's two step budgets are derived from the
multiprocess job's measured steps, which are the same steps on the same machine: its install
step's 4 min, and 4 min for a browser step whose two rows run in about 90 s locally. The job
budget is those two plus that job's measured 135 s maximum for every step without one,
rounded up: 4 + 4 min plus 135 s = 11 min. The first runs replace these with readings of
their own, as this file's head requires. Its Postgres then moved from a `services:`
container to the harness's own, for the reason .github/ci-notes/dispatch-browser.md#multiprocess-rows gives, which
added that job's two steps for it at that job's figures: the pull at 120 s and the
connections read at its two-minute floor. 4 + 4 + 2 min plus 135 s and 120 s = 14 min 15 s
-> 15 min. The two dashboard download attempts now add up to four minutes. The job's limit is
4 + 4 + 2 minutes plus 136 s (including placement), 120 s and 240 s: 18 min 16 s, rounded up to 19 minutes.
Beside the Bazel steps the job's 19 leave the browser step 3 of the 4 minutes counted above: [the section on the Bazel steps](#bazel-budgets).

## Embedder contracts

The e2e helpers the specs import read some of contracts' values from its built dist/,
through Playwright's own Node resolution (the shard job's step of the same name), which
takes the entries Dispatch imports alone. The "Browser-test the bar's two tiers against a counting embedder" step runs `bun run e2e:embedder:run`,
which makes neither that build nor the dashboard's; `bun run e2e:embedder`, the command a person
runs, makes both (packages/dispatch/package.json).

## Embedder server

run-server.sh builds it too, inside the harness's boot wait; built here, the server
finds it current and starts in seconds. The name carries the lane to distinguish it from the
multiprocess job's step that builds the same binary.

## Ask card

The ask card's four spec files run in the pull-request lane's native ask-card job when the configured plan selects `dispatch-browser-pr/ask-card`.
They carry no `@pr`, so the normal pull-request shards do not duplicate them.
The full lane's Chromium and iPhone shards cover them with the other untagged rows.
The references lane covers different spec files.
The job requires `inputs.lane == 'pull-request'` and its unit's selection; an empty `ci-ok-changes` input runs it directly for that lane.
`bazel/coverage-list.py` lists the native command with Playwright's `--list --reporter=json`, retaining its files, projects and pull-request-only eligibility.

It is the embedder job's shape: one Chromium install, one stack on the harness's own Postgres, the server built once so the harness finds it current, its own contracts build, and the dashboard job's build, downloaded and placed as every job that runs rows takes it ([that section](#dashboard-downloads)), so the job needs the dashboard job.

Its Postgres is a `docker run` of the image its "Pull the ask-card stack's Postgres image" step pulls, started by the harness per Playwright run (e2e/harness-postgres.ts), with its connection limit read by a step of its own (DISPATCH_E2E_PG_CONNECTIONS), as the embedder and two-process jobs' are, and not a `services:` container, for the reason .github/ci-notes/dispatch-browser.md#multiprocess-rows gives.

Like the embedder job its rows upload no blob report: the merge job joins the shard and alone legs, and this job's own conclusion is what the calling job (ci.yaml's dispatch-browser-pr) reads.
It is in the merge job's `needs` and in that job's name filter, where it gets a null leg and is passed over by reading one, exactly as embedder is.

The ask-card upload uses `if: failure()` for the same reason as the embedder upload.


The budgets follow this file's rule, from the job's own runs read from GitHub's jobs API.
Run 44557664075 (job 135678256428, fb63391f) took 432 s, the browser step 255 s and the install 8 s; run 44541397676 (job 135620579087, 531b0a61) took 429 s, the browser step 250 s and the install 9 s; both started a `services:` Postgres.
Run 44954889405 (job 137001425688, 8813966a), on the harness's Postgres, took 345 s, the browser step 216 s, the install 8 s, the pull 11 s and the connections read 1 s.
Those three also ran ask-card-reviewer.e2e.ts, which this job does not run, and not the phone row that the section on this job's browser step names; the pull request they ran on had 28 other runs after run 44557664075, and each skipped the job.
The eight runs from run 46555600558 (job 142330946164, 6b11257a) to run 46667800698 (job 142718443874, 4615d647) ran the four spec files and the phone row on the harness's Postgres, six of them passing and two whose browser step exited 1 after 240 s: the browser step took 206 to 258 s, the most in run 46636333638 (job 142605790829, c898e491), the install at most 9 s, the pull at most 29 s and the connections read at most 1 s.
All eleven browser steps ran `bun run e2e`, so their seconds hold the contracts and dashboard builds that the job's contracts step and the dashboard job make now; the first runs of the step as it is now re-derive its budget, as this file's head requires.
So the browser step is 258 s x 1.15 = 297 s -> 5 min, the install step keeps the 4 min of .github/ci-notes/dispatch-browser.md#chromium-install, the connections read takes the two-minute floor, and each of the two dashboard downloads has its two minutes.
Every step without a budget took at most 170 s (429 - 250 - 9), a figure that holds the 20 to 23 s the runner spent starting the `services:` container of the first two runs, and at most 151 s (427 - 258 - 8 - 9 - 1) in the eight.
The contracts step is inside the 170 s, at the 0 s it took in the first two runs, and the dashboard's placement adds the 1 s its section counts, so the steps without a budget count at 171 s; the pull counts at the 120 s the embedder job counts it at.
The job's budget is 4 + 5 + 2 + 2 + 2 min plus 171 s and 120 s = 19 min 51 s -> 20 min.

## Ask card server

run-server.sh builds it too, inside the harness's boot wait; built here, the server finds it current and starts in seconds.
The name carries the lane to distinguish this server build in the logs from the multiprocess and embedder jobs' builds of the same binary.

## Ask card rows

`bun run e2e:ask-card:run`, which runs Playwright over the four spec files in two projects: `chromium`, which runs every row of them but the one tagged `@phone-only`, and `iphone`, which runs the rows tagged `@phone`, as the shard job's pull-request lane names the two (.github/scripts/dispatch-browser-shard-suite.sh).
It builds neither contracts nor the dashboard: the job's "Build contracts for dispatch e2e" step makes the first, and the dashboard job the second, which the steps before this one download and place; `bun run e2e:ask-card`, the command a person runs, makes both first (packages/dispatch/package.json).
Today `iphone` runs one row, ask-card-quote.e2e.ts's Quote reply on a phone, and `chromium` the other 58.
The `iphone` project is Chromium at an iPhone 13's screen, so the one Chromium install serves both.
The stack's server calls the stand-in model (e2e/fake-model.ts), which the harness starts, so the step calls no real model and reads no secret.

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
240 + 333 + 120 = 693 s, 11 min 33 s, and the budget stays 12 minutes. The dashboard build of
that table, 37 s at its maximum, now runs in the producer. The steps without a budget total
333 - 37 + 1 = 297 s with dashboard placement. The browser step, those steps, the container pull
and both downloads sum to 240 + 297 + 120 + 240 = 897 s, or 14 min 57 s. The job allows 15 minutes.
The browser step's bound is 4 minutes, and with the two Bazel steps the job's sum is 44 s above its ceiling of 15: [the section on the Bazel steps](#bazel-budgets).

## Visual cache

go-envoy-test, restored only, for the reason the two-process job's step of this name gives:
this job's run-server.sh builds the Dispatch server with `go build -o ./dispatch-e2e
./cmd/dispatch`, cgo on, the same build. It saves none.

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

What the legs together ran. It joins every shard's and every alone leg's blob report into one
report, publishes four readings of it - the rows, the flake rate, the legs that did not
succeed and the row durations - and is the one job of this workflow that reports ci-ok, so a run gets one verdict
and not nine.

When both blob-producing jobs were skipped, no blob report is owed, so the merge job skips.
That includes a pull-request call whose only test job is native ask-card.
Standalone jobs still decide the called workflow's result directly: their failure or cancellation cannot become success because the report merge skipped.

`!cancelled()` prevents the report job from surviving a cancelled run.
`always()` reaches further and costs: it is not cancelled when the run is, so a pull-request
run that ci.yaml superseded (`cancel-in-progress`) would hold this job in the queue and then
run it, the superseded run would stay in progress, the next run of that group would queue
behind it, and the old head would collect a red ci-ok. ci.yaml writes `!cancelled()` on its
own jobs for the same reason. The step-level `if: always()` inside this job are a different
thing and stay: a step's condition is about the steps before it, not about the run.

## Merge dependencies

Every job of this workflow, the binaries and dashboard jobs among them: a build that failed
leaves the jobs that run rows skipped and no blob report anywhere, and without those two in this
list the run would be reported as legs that uploaded nothing rather than as the build that never
handed them anything. The verdict step, "Fail when a leg failed or the merged report holds a
failed row", names both as it names the rest.

## Merge runner

This job runs on arm64. It runs JavaScript actions, `bunx playwright merge-reports` and two
scripts over gh and jq, with
the runner image's own node, python3, gh and jq. The one toolchain it installs is Bun, from
the aarch64 row of .github/actions/setup-bun that ci.yaml's tool-fallback-arm job proves.
Playwright's report merge starts no browser. At busy
hours the x64 pool held this 35-second job for about 35 minutes (run 44126172228 on
2026-11-17), and it holds every browser run's verdict, after the legs and before ci-ok.

## The merge job's measured steps and its budget

The budget is measured. Over the 32 concluded `dispatch-browser / merge` jobs of the last
43 completed ci.yaml runs, read from the jobs API on 2026-11-08, the job's maximum is
34 s: job 128737694112 of run 42481906495, 12:57:25Z to 12:57:59Z. The 37 s this comment
carried before was measured on another branch and is replaced by that sample.

Each step's own maximum over that sample, summed, is 40 s: Set up job 2 s, checkout 9 s,
setup-bun 3 s, `bun install` 7 s, Download every leg's blob report 2 s, Take the newest
attempt 0 s, Merge the legs' blob reports 3 s, Upload the merged report 3 s, Reading one
4 s, Reading two 1 s, Reading three 1 s, the verdict step 1 s, the ci-ok report 1 s, Post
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
three's per-leg merge all grow with those. A job cancelled at this budget posts no ci-ok,
so the run is red and read again from the jobs API; it cannot pass a verdict it never
reached.

## Why every leg's blob report is downloaded without merge-multiple, and the two layouts it lands in

Every leg's blob report and row count. A leg's artifact holds a blob-report/ directory, a
rows/ directory or both (a leg whose browser step wrote a count and no blob uploads rows/
alone), so the zips land together and the counts land beside them rather than among them:
`merge-reports` reads the zips of the directory it is given.

No `merge-multiple`, so when more than one artifact matches, each is extracted into a
directory named for it (dispatch-browser-blob-shard-1-2/blob-report/report-shard-1.zip, for the dispatch-browser caller)
and the step "Take the newest attempt of each leg's blob report" can tell the attempts
apart. A run's artifact list holds every attempt's artifacts and this pattern matches
them all; two attempts of one leg hold the same inner paths, so merging them into one
directory let one attempt overwrite the other in an order nothing fixes.
The pattern starts with the caller's id, the workflow's `job` input, as the shard and alone
jobs' upload names do, so the legs of dispatch-browser and of dispatch-browser-pr in one run of
ci.yaml never join. The shard legs' reference rows upload as `<job>-references-blob-shard-…`,
which `<job>-blob-*` does not match: merge joins the legs of the lane's own rows alone, and
merge-references reads the reference rows' legs through `<job>-references-blob-*`.

When exactly one artifact matches, the action extracts it into `path` itself, with no
directory named for it: v8.0.1's src/download-artifact.ts, at the pinned 3e5f45b2, writes
into `path` when `merge-multiple` is set or when `artifacts.length === 1`. blobs/ then
holds that artifact's blob-report/ and rows/ (blobs/blob-report/report-shard-1.zip). How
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
is what .github/scripts/ci-ok-report.sh already does with the jobs' ci-ok reports; the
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
skipped, the binaries job among them, and a failed row in the merged report - and the
other two are in reading one, where they are found: a missing blob, and a row of the
selection that no shard leg ran or that two ran.

The dashboard job's result is read apart from the other five, and only `success` admits a run:
every job that runs rows serves what it built, so a `skipped`
there is a producer that did not run, and it leaves every one of those jobs skipped too - which
the other five results, written for the jobs a lane's own `if:` holds back, would read as a lane
that ran nothing. An empty result is read the same way. The lanes keep their own reading: the
alone, two-process and visual jobs are skipped by their `if:` on the lanes that do not run them,
and that is still a pass.

## ci-ok report

ci.yaml's dispatch-browser and dispatch-browser-pr calls only: on a merge-group run whose group
the calling job's own result decides it posts the failing ci-ok at once, and on every other run
it posts nothing, the verdict being `.github/workflows/ci.yaml#ci-ok` job's own check run
(.github/actions/ci-ok-report says how). It reports under the caller's id, the workflow's `job`
input, so dispatch-browser and dispatch-browser-pr each report for themselves. This is the job
that posts for that call: it needs every job of this workflow but merge-references, and the step is its last,
which is the shape `.github/scripts/ci_workflow_rules.py#check_ci_ok` (rule 16 of
check-workflow-files.sh) holds a called workflow to. The nightly workflow passes no
`ci-ok-changes`, and the step skips; and the reference rows' merge job, `merge-references`, has no
such step at all: it gates nothing, so a failure of it must reach no verdict
([its section](#the-third-lane-references)).

## Flake rate

Reading two reads only the merged JSON report, with `jq`.
A flake is a row that failed and passed on its retry, which only the report of the whole run holds.
