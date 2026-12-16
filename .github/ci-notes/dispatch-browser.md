# Notes for the Dispatch browser targets

The derivations behind the Dispatch browser suite's Bazel targets (`packages/dispatch/BUILD.bazel`),
the scripts they run (`.github/scripts/dispatch-browser-*.sh`, `packages/dispatch/e2e/*-run.sh`) and
the re-record job of `.github/workflows/dispatch-browser-nightly.yaml`. A `# why:` line or a comment
that cites a section below names the derivation its value rests on.

## The targets and where they run

ci.yaml runs every browser target as a Bazel test the graph selects
([graph selection](ci-job-targets.md#graph-selection-and-partitioning)), and its daily full route
(schedule `37 16 * * *` on main) runs every one of them: that is the one full browser lane.

- The `browser`-tagged targets run in the `test-browser` legs, in the browser image's container
  ([test-browser](ci-job-test-browser.md)): each lane's spec groups, `e2e_full_shard_<n>` and
  `e2e_pull_request_shard_<n>` ([the group targets](#the-group-targets)), and the alone targets
  `e2e_chromium_alone`, `e2e_firefox_alone`, `e2e_webkit_alone` and `e2e_chromium_bus`
  ([alone targets](#alone-targets)).
- The targets that run Playwright on the host, tagged `x86_64`, run in the `test-x86_64` legs
  ([test-x86_64](ci-job-test-x86_64.md)): `e2e_multiprocess`, `e2e_multiprocess_witness`,
  `e2e_verified_github`, `e2e_embedder`, `e2e_ask_card`, `e2e_visual` and the cross-build
  targets `e2e_cross_build_<build>`.

Every one is `exclusive`, so Bazel runs it alone in its leg, and ci.yaml's planner
(`.github/scripts/ci-targets/targets.py`) packs the selected targets onto the legs by their measured
times ([legs from the selection](ci-job-targets.md#legs-from-the-selection)). The full lane's groups
carry `merge-group-placement` (merge groups and the daily run) and the pull-request lane's carry
`merge-group-excluded` (reached pull requests and the scheduled full run). The alone targets carry
no placement tag, so a change that reaches one runs it, on a pull request too. The ask-card target
has [its own placement](ci-job-test-x86_64.md#ask-card-placement); that exclusion does not remove the
ask-card rows the full lane's groups run.

ci-ok's browser row accounting (`.github/scripts/ci-ok-browser-rows.sh`, which runs
`packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts`) owes each selected `browser`-class
target its records ([the verdict](ci-job-targets.md#the-selection-and-the-verdict)) and holds each
lane's rows, over all its groups and parts, to running exactly once (`legRowFaults`,
`packages/dispatch/e2e/leg-rows.ts`). Each target keeps its reports among its Bazel test outputs
([what a target keeps](#what-a-target-keeps-after-a-run)), which the legs' `bazel-bep-*` artifacts
carry.

`dispatch-browser-nightly.yaml` runs one job, `re-record`: it re-records every stubbed row against
the real harness and compares statuses (`packages/dispatch/e2e/tools/compare-recordings.ts`). Its
head comment says what it guards and derives its budget; it builds the contracts and installs
Chromium for the reasons [the contracts](#why-every-job-that-runs-the-suite-builds-contracts-first)
and [the Chromium install](#chromium-install) give.

## The budget rule

A step's budget is its measured maximum plus 15 per cent, rounded up to the next whole minute, with
a floor of two minutes; a job's budget is the sum of its step budgets plus the measured maximum of
every step without one. The budgets sit on the steps and not on the job alone: a step the runner
cancels at its own budget fails that step and names it (`The action '<step name>' has timed out
after <N> minutes.`), where a job budget cancels the job and skips its `if: always()` steps. A job
budget is the backstop above the sum of its step budgets, so it never fires first.

A Bazel target's timeout (`moderate` 300 s, `long` 900 s, `eternal` 3,600 s) holds its longest
measured run plus 15 per cent by the same arithmetic.

## What the targets take from Bazel

Four targets build what the stacks run and serve.
This tree's web app is `//packages/dispatch:web_dist`, `bun run build:web` on the pinned Bun (`bazel/bun/defs.bzl#bun_build`).
The Go programs are `//packages/envoy:dispatch_e2e_binaries`: the server, the sign-in issuer, the broker, the request seeder, natsd and `connections`, in one directory (`bazel/go/static_binaries.bzl`).
The verified GitHub target also takes `//packages/envoy:dispatch_e2e_verified_github_binaries`: the webhook listener, its fixturebuckets and cmd/dispatch's test binary, the test-only IAP server, built the same way ([its binaries](#verified-github-binaries)).
The full lane's groups also take the historical web app, `//packages/dispatch:legacy_web_dist`, the build of the commit `packages/dispatch/e2e/legacy-web-dist.ts` pins (`packages/dispatch/web_build.bzl`).
Each build is data of the targets that read it. Real-stack commands start with `.github/scripts/dispatch-browser-built-inputs.sh`, which exports their paths; stub groups resolve the web build directly.

One tree builds one set of these bytes, and each target's key holds their digests as it holds those of its other data.
The web app's entry chunk carries the constant stamp `bazel` (DISPATCH_BUILD, `packages/dispatch/BUILD.bazel#web_dist`) and not the run's commit: a stamp of the commit would make each commit's bundle other bytes, and with it each target's key.
The historical web app is the build of one pinned commit.
A change that rebuilds one of them to the same bytes leaves the targets' keys as they were, since a test's key holds its inputs' digests and not the actions that made them: the build runs again and no target runs again for it (early cutoff).
The remote cache keeps each build, so a leg reads one from it where an earlier leg wrote it.

The Go programs are built with cgo off, as `CGO_ENABLED=0 go build` builds, so each links no C library: one built on a runner or read from the remote cache runs in the test-browser legs' container, which carries no Go.

## The group targets

The parallel projects' rows run as spec groups. Each group is one Bazel test target of each lane,
`e2e_full_shard_<n>` and `e2e_pull_request_shard_<n>` (tags `e2e-lane:<lane>` and
`e2e-shard:<n>`), that declares its specs, their import closure and the fixtures they open, so a
change to one spec reaches its group's two targets and no other. The real-stack groups are the
lists of `packages/dispatch/browser-groups.bzl`, packed by each spec's measured full-lane time so
each group runs about six minutes of tests; a spec those lists do not name joins the group its path
hashes to, so a pull request that adds a spec changes one group and edits no list of them. Until
the import manifest (`e2e/browser-imports.bzl`) is generated again, that group takes the whole
harness as its inputs, and the manifest's drift test fails. The files no group holds are
`e2e/browser-step-specs.bzl`'s, which the step targets run; `e2e/__tests__/pull-request-lane.test.ts`
holds the groups' union to the files each lane's projects select. The stub specs, the layout rows
among them, are one group, which serves the web build and starts no server; a real-stack group
starts its own database and servers, and its file store is its declared service
(`//bazel/seaweedfs:server`, started by svcinit), so the target owns it under block-network. Each
group runs in the sandbox through `bazel/bun/runner.sh`, in a copy of its runfiles with the
declared install and contracts built in the copy first, so it reads only what it declares. Each
group target carries `daily-compare` and may be served from the cache.

Each target runs `.github/scripts/dispatch-browser-shard-suite.sh`, which calls Playwright directly,
so it serves the dashboard Bazel built and builds no other (`bun run e2e` would run Vite again). It
runs its group's specs in its stack's projects of the lane with four Playwright workers, and the
run's `globalSetup` starts one stack per worker, each with a Postgres, a harness and a file-store
bucket of its own (`e2e/harness-pool.ts`), on ports the OS chooses; `globalTeardown` stops them. One
database cannot serve stacks that truncate it per row. Each Postgres is an initdb and a pg_ctl out
of DISPATCH_E2E_PG_BIN (`e2e/harness-postgres.ts`), the image's PostgreSQL 18 with pgvector and
pg_textsearch, whose postgresql.conf.sample preloads pg_textsearch in each cluster initdb makes.

The concurrent-edit witness, `e2e/concurrent-witness.e2e.ts`, the lane's longest spec, runs as two
group targets per lane, `e2e_<lane>_shard_201` and `e2e_<lane>_shard_202` (`BROWSER_SPLIT_SPECS`,
`packages/dispatch/browser-groups.bzl`): the runner's `--split 1/2` and `--split 2/2` pass
Playwright's own `--shard=1/2` and `--shard=2/2`, which place the rows by count. Every other group
runs whole, as `--shard=1/1`. Each target names its outputs `<lane>-shard-<n>`, so ci-ok's reader
owes one record per target. They are two targets and not one with Bazel `shard_count`: ci.yaml's
planner places targets on legs, and Bazel runs every shard of one `exclusive` target in the same
leg one after another, which would hold that leg past its ten minutes.

Each group writes two row lists (`e2e/shard-reporter.ts`, which the runner names beside the failure
reporter): every row of the selection before Playwright's shard filter, and the rows Playwright
gives this shard to run. ci-ok's reader holds every list of a lane against the others and fails by
name on a row of the selection that no target ran or that two ran. The row count cannot see either,
since it counts only what ran.

The targets inherit `LC_ALL` and `LANG` (`env_inherit`): they are the image's C.UTF-8, which Bazel's
test environment drops, and Chromium on Linux turns a download's name into a file name in the
locale's own encoding, so in the C locale a name outside ASCII cannot be one and the file saves as
`download` (net/base/filename_util_internal.cc, FilePathToString16, through base's
SysNativeMBToWide). They inherit `PLAYWRIGHT_BROWSERS_PATH` too, which points at the image's
browsers.

What a hang looks like. A row cannot hang a group: each row ends at its own budget, the 60 s of
`packages/dispatch/e2e/playwright.config.ts#testTimeout` or the longer one a row sets, and the run
goes on. What reaches the target's Bazel timeout (`long`, 900 s) is a run that has stopped running
rows: a stack that never comes up in `globalSetup`, a teardown or a blob write that never returns, a
worker that stops reporting. Its log has then stopped gaining rows.

The test-browser legs run in the image this repository builds for every CI job that can launch
WebKit or Firefox (the row built from `.github/docker/browser.Dockerfile` in
`.github/ci-images.yaml`). It starts from Playwright's own browser host, which bakes Chromium, WebKit
and Firefox and every host package they need under /ms-playwright, where its
PLAYWRIGHT_BROWSERS_PATH points, so a leg downloads no browser and installs no browser host package
at run time. The job's container options in ci.yaml (`&browser-options`):

- `--user 1001` is the image's own pwuser, and the uid the runner owns $GITHUB_WORKSPACE and every
  bind mount with: initdb refuses to run as root and refuses a uid with no passwd entry, so the
  stacks' clusters need exactly this uid. It is not a sandbox decision: the suite runs Chromium
  with `--no-sandbox` at any uid, because playwright-core 1.64.1, the version bun.lock resolves,
  adds that argument unless a launch passes `chromiumSandbox: true` (lib/coreBundle.js,
  `if (options.chromiumSandbox !== true) chromeArguments.push("--no-sandbox")`), and nothing under
  packages/dispatch/e2e or docs/site/media passes it.
- `--ipc=host` is Playwright's own Docker guidance, and what it buys is shared memory and nothing
  else: without it the container gets Docker's default 64 MB of /dev/shm and Chromium runs out of
  shared memory mid-page. With it /dev/shm is the host's, 7.9 GB, so `--shm-size=2g` is not needed
  beside it.
- `--init` gives the container a pid 1 that reaps the browsers' orphans, which four stacks of them
  make many of.
- The three `--security-opt` options are Bazel's linux-sandbox's ([the sandbox](ci-caches.md#the-sandbox)).

## Why every job that runs the suite builds contracts first

Playwright loads packages/dispatch/e2e/playwright.config.ts before it runs anything of this suite's own, and that config imports e2e/api.ts, which imports `@legion/contracts`.
Playwright's runner is Node, which takes that package's `default` export condition - `dist/`, which is gitignored - so a checkout that has never built it dies while the config loads, with `Cannot find module @legion/contracts/dist/index.js`.
No hook of the suite can be early enough: `globalSetup` runs after the config has loaded.
A workstation gets the build from `bun run e2e`, which carries `build:contracts`.
In CI the preparation of every leg that holds a Dispatch Playwright target builds it before the leg's tests (`.github/scripts/dispatch-e2e-prepare.sh`, the `playwright` and `dispatch_host` facts), and the re-record job builds it in a step of its own.
Both run `build:dispatch`, the contracts entries Dispatch imports and no other.
`packages/dispatch/e2e/__tests__/contracts-build-entries.test.ts` holds that list to every contracts
subpath the dashboard and the proof editor import, so it compiles no contracts module Dispatch does not import.
packages/dispatch's `build:contracts` runs the same `build:dispatch`.

## File store

The file store the browser suite uploads through: the server runs with DISPATCH_FILE_STORE_BUCKET
set (e2e/run-server.sh reads DISPATCH_E2E_FILE_STORE_ENDPOINT), so every upload and download the
dashboard makes goes through the store, as production's does. Each real-stack group target declares
the store as its Bazel service, `//bazel/seaweedfs:server` (`services = ["seaweedfs"]`,
`bazel/go/services.bzl`): svcinit starts one `weed server` for that test alone, on 127.0.0.1 and on
ports it assigned and held, health-checks its S3 gateway before the test runs and stops it after.
The `weed` is SeaweedFS 3.97, from the release archive MODULE.bazel pins for each CPU type, and
`bazel/seaweedfs/weed_server.sh` sets its flags.

The three flags after `-s3`, `-volume.max=0 -master.volumePreallocate
-master.volumeSizeLimitMB=1024`, are the SeaweedFS image's, not weed's own defaults: that image's
/entrypoint.sh adds them to every `server` it runs, and a binary run without the entrypoint leaves
them behind. `-volume.max=0` is the one that bites. Without it a volume server takes 8 volumes and
no more, the master grows seven for the first bucket it is asked about, and every later bucket is
refused with `topo failed to pick 1 from 0 node candidates` and
`create 7 volume, created 0: Not enough data nodes found!`. The suite makes one bucket per stack, so
the readiness wait's own bucket worked and ten upload rows of run 42409479235 failed on 502s from
the Dispatch server's PutObject, every one of them for a stack's own bucket.

The two flags after those, `-master.raftHashicorp -master.raftBootstrap`, are this repository's own.
A one-node master on weed's default raft elects itself only after about 19 s (the log of run
45048924209's shard 4 has "Starting RaftServer" at 17:33:08.6 and "is the leader" at 17:33:27.5),
and the S3 gateway answers only after that. With HashiCorp's raft and a bootstrap of the empty data
directory each start makes, the master is leader within about a second of its start. Measured with
the weed 3.97 binary on a loaded developer machine, start to an object written and read back: 31 to
37 s with the default raft, 10.5 to 13 s with these two flags, leader at 1.4 s. Neither flag changes
what the store keeps or serves: the data directory is new in every start, so there is no earlier
raft state to resume.

So, for whoever moves MODULE.bazel's SeaweedFS archives to a new version: read the `server` case of
that version's image entrypoint again and reconcile the three image flags with it, because they are
the entrypoint's and svcinit runs the binary without it.

## Why the store's readiness wait writes, reads and deletes an object

svcinit's health check (`//tools/testservices/seaweedready`) waits for the S3 gateway to answer. Its
wait ends when the store answers, so its bound decides only a store that never does, and it is
[the budget rule](#the-budget-rule) over the slowest start read: from the first line of the store's
log, the master's start, to `Start Seaweed S3 API Server`, the port's opening. Over 77 starts in CI
the port opened 16.0 to 23.0 s after the master's start but once: 66.2 s (job 136354712539 of run
44755108072). 66.2 s plus 15 per cent is 76.1 s, rounded up to the next whole minute: 2 minutes,
which is also the rule's floor. The same 2 minutes are the service's `health_check_timeout`
(`bazel/seaweedfs/BUILD.bazel`), portDeadline in `packages/envoy/internal/tests3/seaweedfs.go` and the
port wait of `.github/scripts/dispatch-browser-store-prepare.sh --wait`.

Then the runner prepares the store with `.github/scripts/dispatch-browser-store-prepare.sh`, under a
180 s bound. One collection is grown before anything is written, so that no write the run makes
grows a collection: packages/envoy/internal/tests3/one-collection.sh says why a write must not, and
it is the one implementation of the rule, which the Go tests' SeaweedFS server (tests3.Start) runs
too. An anonymous PUT makes the lane's bucket, as each stack makes its own
(dispatch-e2e-files-worker-N) with the same request (e2e/harness-pool.ts). Then an object is
written, read back and deleted, because a bucket PUT is answered by the filer alone and says nothing
about the volume server the objects land in: run 42404500479's job 128499619657 passed a wait of
the bucket alone and then failed ten upload rows nineteen minutes later, every one of them a 502
from the Dispatch server's own PutObject. A store that cannot take an object now fails preparation,
with its log. The script's `check` follows the readiness object.

Every request to the store has a bound, and every wait ends by its seconds. Each request goes
through the script's s3, under curl's --max-time, and one the store took and did not answer within
it fails preparation at once, by name. The store's answers come well inside 10 s: by the server's
log of four CI starts, the S3 port's first answer and prepare's first request to the master both
came within 0.29 s of the gateway's start, and the bucket, the readiness object's write, read and
delete and check's request all came within 0.07 s; in three starts with the store held to a tenth
of a CPU on a dev box, the slowest answered request took 0.29 s. So 10 s is a store that stopped
answering. The object's write has 15 s, past the 10 s after which the filer answers 500 to a write
that waits on storage being made, so that write is tried again and `check` names its growth. The
readiness object's wait has 60 s: it starts once prepare has seen the volume server registered.
The waits count seconds, not tries, since a try can take its whole bound.

A caller that starts its own `weed server` and has no health check
(`scripts/e2e/dispatch-github-verified.sh`) passes `--wait <server pid>`: before its first request
the script then reads the store's log for "Start Seaweed S3 API Server ... at http port <its S3
port>", which SeaweedFS 3.97 logs only once its S3 listener is bound (weed/command/s3.go). A store
another process left on that port then gets no request and no `prepare`: the caller's own store
cannot bind the port, ends with "S3 API Server listener on ... error", and preparation fails naming
the stopped store, with its log.

## File store check

The file store's `check` again, over the target's run: no write of the suite grew storage, and the
one collection is still the store's only one (packages/envoy/internal/tests3/one-collection.sh).
After a failed suite as after a green one, since a write that grew storage is what a failed upload
row then needs said by name, and only when preparation passed, since without it there is nothing to
check. Its two-minute bound exceeds its own request bounds, 10 s for the master and 60 s for
`weed shell`, so a stopped store fails by the request that hung rather than by the bound. Its exit
is written into the record as `file-store-check.txt`.

## What a target keeps after a run

A group target writes at the top of its Bazel undeclared outputs, with `<leg>` its output name
([the group targets](#the-group-targets)):

- `blob-report/report-<leg>.zip`, its Playwright blob report;
- `rows/<leg>.txt`, the row count the list reporter printed (`Running N tests`), `rows/<leg>.seconds`,
  the seconds from the runner's start through the store's check and the record, by which ci-ok's
  reader names a group past the 600 s a group may take, and the two row lists
  `rows/<leg>.selection.jsonl` and `rows/<leg>.ran.jsonl`;
- `dispatch-e2e-record/`: the sampler's `memory-samples.txt` and `cpu-samples.txt`, each stack's
  server logs and Postgres log, the store's log (`weed.log`), `file-store-check.txt` and the run's
  `playwright-log.txt`;
- `test-results/`, the traces of the rows that failed.

An alone target writes `blob-report/report-alone-<project>.zip`, `rows/alone-<project>.txt` and its
record directory, which `.github/scripts/dispatch-browser-alone-record.sh` fills with the stack's
own server logs beside the sampler's two files; no store runs, so there is no store log. The visual
target copies its stack's logs into `logs/` of its outputs and Playwright's results, a failed row's
shots among them, into `test-results/` (e2e/visual-run.sh says how to take a baseline from them).

Each keeps its record whether the run passed or not. The config retries a failed row once on CI
(`retries: process.env.CI ? 1 : 0`), so a flaky row passes on its retry and a group ends green, and
the record and the samples are of the run that passed as much as of one that did not. The alone
projects set `retries: 0`, and there a green run's logs say what the stack's servers did while the
clock was read, and the samples say whether the machine was quiet. A failed row's trace says what
the browser saw; the record says what its stack's own servers did, which is where a stack-only
failure (a port, a migration, a server that never came up) is legible. The config's
`trace: 'retain-on-first-failure'` records each row's first attempt and keeps it when that attempt
failed, so a flaky row carries the trace of the attempt that failed.

Each target runs its stacks under a short directory of its own under /tmp, not $TEST_TMPDIR: each
stack's Postgres serves on a unix socket in the run directory, whose path holds at most 107 bytes
(e2e/harness-postgres.ts's socketPathLimit), and $TEST_TMPDIR's path alone can pass that. The run
directory e2e/harness-pool.ts makes there has a random suffix (mkdtempSync), and each stack writes
under `worker-<its index>/log`, so the record's glob matches them however many stacks ran.

Each stack's Postgres log is collected from `worker-<its index>/postgres.log` (the binaries
provider's `-l`, e2e/harness-postgres.ts). It holds every reset's own lines - `reset: <phase> …`,
each phase's time and the rows each table held at the reset's start (e2e/reset.ts) - and the plan
auto_explain wrote of any statement of a reset that ran slow, so a reset that ran long names the
statement it spent the time in. Those lines are in the server's log alone, at LOG. What e2e/psql.ts
copies to a worker's stderr, which reaches the target's log, is every WARNING and NOTICE line psql
prints for a statement of the worker's session - the reset's WARNING lines a hung row needs (the
backends it ended, the table it waits for and who holds it) among them - but not the warning of the
ROLLBACK the session sends of its own after a failed statement. The runner keeps the run's logs
whether the run passed or not (`DISPATCH_E2E_KEEP_LOGS=1`, e2e/global-teardown.ts), and the group's
cleanup (`.github/scripts/dispatch-browser-shard-record.sh`) prints each stack's count of resets
and its five slowest.

The memory and CPU sampler both the group and the alone targets run is
`.github/scripts/dispatch-browser-samples.sh`: MemAvailable and where the CPU goes, every 5 s for
the length of the Playwright run. Its head says what each reading holds and what it does not; on a
group `everything else` holds the file store too, which runs beside the stacks.

## Alone targets

The three projects whose rows are read from the wall clock, `chromium-alone`, `firefox-alone` and
`webkit-alone`, and `chromium-bus` ([the bus target](#the-bus-target)) are a target each,
`e2e_<project>` (tag `e2e-project:<project>`). Each runs
`.github/scripts/dispatch-browser-alone-suite.sh <project>`, one project with `--workers=1`, so one
stack, and is `exclusive`, so Bazel runs nothing else in its leg while it measures. A wall-clock
project names no `dependencies`, so it takes nothing else with it. That stack is a harness and a
Postgres of its own, as a group's are.

No file store, and no DISPATCH_E2E_FILE_STORE_* names: the clock specs and the bus spec upload or
download nothing. `chromium-alone` runs all ten wall-clock specs: `agent-workspace-budget`,
`agent-workspace-timing`, `block-places`, `conversation-large`, `deep-documents`, `heavy-bodies`,
`inbox-dismissed-timing`, `nested-directive`, `priority-page-lab` and `selection-in-view-cost`
(`packages/dispatch/e2e/configurations.ts#clockSpecNames`). `firefox-alone` and `webkit-alone` run
`heavy-bodies` only. The Dismissed focus and row-count spec stays in the regular Chromium project.
`packages/dispatch/e2e/harness-pool.ts#stackBucket` makes no bucket at one stack: it answers
`undefined` on `count === 1`. A store serving nothing would be charged to the very reading these
rows exist for, which is why no alone target declares the store. A clock spec that later uploads
fails by name rather than quietly.

On these targets the sampler's `everything else` is also the reading that says the machine was
quiet, which is the claim these rows rest on. The three clock projects and `chromium-bus` set
`retries: 0` of their own (e2e/playwright.config.ts), so no row of them is retried and none is
reported flaky.

## Alone budget

Each alone target's Bazel timeout holds its longest Playwright run plus 15 per cent
([the budget rule](#the-budget-rule)).

`chromium-alone`'s longest is 367 s. Over its 57 runs in ci.yaml's pull-request runs from 11:09Z to
12:24Z on 2026-12-13 its Playwright run took 192 to 333 s, median 268 s; the longest, job
151060783510 of run 49107222212, took 333 s, 29.2 s of it the Dismissed timing row
(`inbox-dismissed-timing.e2e.ts`).
That row then went from eleven counted pairs after one warm-up pair to thirty-two after six, each
page sent to a blank page once its load is read, and took 37.5 to 63.0 s over 50 runs of the whole
project (runs 49115966595 and 49119511399). So the longest is read as 333 - 29.2 + 63.0 = 366.8 s,
367 s, and 367 x 1.15 = 422 s passes `moderate`'s 300 s: `e2e_chromium_alone` takes `long`, 900 s
(packages/dispatch/BUILD.bazel). The added time is the row's own loads, which is the measurement the
row needs, so the bound rises rather than the row shrinking.

The other three targets' longest is webkit-alone's 141 s, and 141 x 1.15 = 162 s is under
`moderate`'s 300 s, which they keep: in pull-request run 48960447382 they took 59 s (firefox-alone),
65 s (webkit-alone) and 44 s (chromium-bus).

Playwright goes on to a `deep-documents` row's next step after a missed deadline, but the target's
timeout bounds the whole run: the longest, 367 s, leaves `long`'s 900 s 533 s, so a run that spends
more than that on missed deadlines ends at the timeout, which fails the target by name.

## The bus target

`e2e_chromium_bus` runs the Playwright project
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

Why an alone target and not a group. A group runs its stack's projects of the lane in one run,
which that refusal turns down, and its four stacks would need four buses; an alone target runs one
project on one stack, which is the whole of what the bus project asks. Its rows read no clock.
`packages/dispatch/e2e/__tests__/shard-split.test.ts#shardSuiteScript` holds the group runner's
lanes to naming no bus project.

Where its bus comes from. Each stack of a bus run starts one natsd of its own before its
harness (`packages/dispatch/e2e/harness-pool.ts#startPool`), the nats-server of
`packages/envoy/internal/testnats/cmd/natsd/main.go#run`, JetStream on, on a loopback address it
claims for itself (127.0.0.1 off Linux) and a port the kernel chooses, both read back from its
log; the starter is packages/dispatch/e2e/harness-bus.ts, beside harness-postgres.ts. Its address
reaches both readers as the stack's `DISPATCH_E2E_NATS_URLS`:
`packages/dispatch/e2e/run-server.sh#nats_urls` hands it to the server as its NATS_URLS, and
`packages/dispatch/e2e/fake-envoy.ts#readBusFrames` reads the frames the outbox publishes on
`notifications.agent.>` off it, which the rows read through `GET /__fixture/bus-frames`; a listener
started with no bus answers that read 409, and a row fails on it. The binary is the natsd of
`//packages/envoy:dispatch_e2e_binaries` ([what the targets take from Bazel](#what-the-targets-take-from-bazel)),
in the directory `.github/scripts/dispatch-browser-built-inputs.sh` exports as
DISPATCH_E2E_BROKER_BIN_DIR. A run outside Bazel builds natsd once itself, with the caller's
toolchain, into packages/envoy/out.

## Postgres image

A test-x86_64 leg whose part holds a `leg-prepare:dispatch-host` target pulls the pinned Postgres
image before its tests and appends DISPATCH_E2E_PG_IMAGE to GITHUB_ENV
(`.github/scripts/dispatch-e2e-prepare.sh`), so no target pays for the pull inside its timeout; each
such target inherits the variable and the harness starts its stacks' Postgres from that image. A
script that names the digest itself (`.github/scripts/dispatch-browser-visual-suite.sh`) names the
same one: a pull of another digest leaves the target to pull its own.

## Postgres connections

The stack's connection limit, DISPATCH_E2E_PG_CONNECTIONS, which e2e/harness-postgres.ts would otherwise compile and run inside the target.
Two processes fit in it: it is testlimits.FullSizeServerConnections, sized for eight (testlimits.MaxProcessesAtOnce), with the server's superuser reserve on top.
The targets read it from the `connections` program Bazel builds with the stacks' binaries: `.github/scripts/dispatch-browser-built-inputs.sh` runs it before the target command.

## Chromium install

The targets that run Playwright on the host take packages/dispatch's Chromium from the preparation
of their test-x86_64 leg (`.github/scripts/dispatch-e2e-prepare.sh`, the `dispatch_host` fact), and
the re-record job from its step "Install Playwright Chromium": both run `bunx playwright install
chromium`, with no apt at all. Playwright's `chromium` entry in its ubuntu24.04-x64 table adds no
package the GitHub ubuntu-24.04 image lacks, so `--with-deps` installed only Playwright's `tools`
list: the CJK, Thai and Cyrillic font packages and xvfb. Measured in job 127214381394, that was
`0 upgraded, 9 newly installed`, `Need to get 21.1 MB of archives`, plus 12.8 MB of package indexes
in `apt-get update`.

The fonts are not needed: the `*.multiprocess.e2e.ts` specs
(`packages/dispatch/e2e/configurations.ts#multiprocessSpecs` matches them by that suffix, so a new
one joins without an edit here) and the verified GitHub specs run headless Chromium and compare no
screenshot (none holds `toHaveScreenshot` or `toMatchSnapshot`), and fonts-liberation and
fonts-noto-color-emoji are on the image already. A row that later needs CJK or Thai glyphs would
fail visibly.

The re-record job's 4-minute budget for the step: it downloads browsers only, and Playwright makes
up to five attempts, across its download hosts, inside it. The step's measured maximum, 339 s in job
127214381394, was 317 s of the Ubuntu mirror serving 21.1 MB at 66.4 kB/s, which no install asks
for now; Chromium, its headless shell and ffmpeg downloaded in 6 s there. Over 335 successful runs
of the same install the step took a median 20 s and a 95th percentile of 34 s.

No browser cache: it would save about 4 s, since the three archives - Chrome for Testing, its
headless shell and ffmpeg - download in 8 to 9 s, and it would add about 250 MiB to the cache store.
The test-browser legs need none: their image carries the browsers.

## Multiprocess rows

`//packages/dispatch:e2e_multiprocess` runs the [two-builds rows](#two-builds), [dashboard rows](#multiprocess-dashboard) and [sign-in row](#multiprocess-sign-in) in that order (`e2e/multiprocess-run.sh`).

The browser suite's two-process mode (packages/dispatch/e2e/harness-processes.ts): two
envoy-dispatch processes against one Postgres, behind e2e/round-robin-proxy.ts, which is what a
rolling release puts in front of a browser. In the two-builds run B serves the previous release's
web dist, so a tab of one build meets the other build's process; in the runs after it B serves the
same dashboard as A. It runs only the *.multiprocess.e2e.ts specs, in Chromium, in a target of its
own, so no group waits on the previous release's build and two more servers. The two-process
witness file is the one such spec it leaves out, which runs in a target of its own as well
([its section](#two-process-witness)). Its project sets `retries: 0` (e2e/playwright.config.ts), so
a row that fails fails the target.

That Postgres is the harness's own, a `docker run` of the image the leg's preparation pulled
([Postgres image](#postgres-image)), per Playwright run (e2e/harness-postgres.ts). The harness
starts its servers with crash safety off, so no commit waits for the runner's disk. With it on,
merge-group run 44456291758 (job 135332117623) failed here: the disk stopped answering for about
5 s, the read mark a closed page left in flight could neither commit nor be cancelled, and the next
row's reset could not lock `user_document_reads` within its 5 s. The harness's server also loads
the stall library below as it starts. The suite's row e2e/read-marker-disk-stall.multiprocess.e2e.ts
stalls the disk on purpose, through the library the harness preloads where
DISPATCH_E2E_PG_STALL_DIR names a directory (e2e/disk-stall.ts), and holds the target to the same
reset.

Its longest run is the sum of the three runs' longest: 216 s (the two-builds rows' pod figure with
the retention rolls), 202 s and 13 s, 431 s; a previous build its leg did not restore adds a build
of about 140 s ([previous release](#previous-release)). Both sit inside the target's `long`
timeout, 900 s.

## Previous release

The newest legion-envoy-v* release in the history of `git merge-base HEAD origin/main`, the release
production ran before this change, which the target prepares under its own $TEST_TMPDIR with
`packages/envoy/scripts/dispatch-build-prepare.sh prepare previous`: a verified copy of the
DISPATCH_BUILD_CACHE entry its leg restored, else the build. It reads origin/main and the release
tags, which a test-x86_64 leg fetches without their files before its tests
(`.github/scripts/fetch-main-history.sh`, [earlier Dispatch builds](ci-job-test-x86_64.md#earlier-dispatch-builds)).
The build's `web/` is the dist the two-builds run serves as B. It is the release the two-build tests
take as their previous build on every run that names none; a dispatch of ci.yaml that names another
previous build runs the release comparison instead. A build of one release (legion-envoy-v35.108.1)
took 140 s in a two-CPU pod.

## Retention pair

packages/dispatch/e2e/tools/retention-pair.ts reads the pair the two-builds run is given, this
tree's web dist as A and the previous release's `web/` as B, file by file (e2e/two-builds-pair.ts).
Where each holds a lazily loaded file the other does not hold with the same bytes, a witness each
way, it builds nothing and its last line is empty. Otherwise it builds the release tags newest
first, below B's own release, with build-dispatch-build.sh into $TEST_TMPDIR/dispatch-retention,
and takes the first whose web dist holds witnesses both ways with A; its last line is then that
build's directory. The target hands that line to the two-builds run as
DISPATCH_E2E_RETENTION_BUILD, so that run's retention rows roll over the build the tool took and
build nothing themselves, and where the line is empty they skip with the pair's verdict as their
reason. A walk the tool cannot finish - a candidate whose build failed, or none down to
legion-envoy-v30.11.0 that qualifies - exits 1, which fails the target, and the tool's stderr names
each candidate it tried. The previous release paired with this tree measured witnesses both ways,
so the tool built nothing and ended in under a second; a candidate's build costs what the previous
release's does ([previous release](#previous-release)).

A build stamps its entry chunk with `DISPATCH_BUILD`, then GITHUB_SHA, then the clock
(`packages/dispatch/web/vite.config.ts#__DISPATCH_BUILD__`), and every chunk that imports the
entry carries that stamp in its hash. build-dispatch-build.sh sets `DISPATCH_BUILD` to the commit
it builds, so a release builds to the same bytes in the push to main that fills the cache, in the
target on a miss, and in each candidate the tool builds. A's dashboard, `//packages/dispatch:web_dist`,
carries the constant stamp `bazel` (`packages/dispatch/BUILD.bazel#web_dist`), which no release
carries, so a release that reads the same sources as this tree still pairs with A as two builds
with witnesses both ways, and the tool builds nothing, on a hit and on a miss. That holds only
while the stamp exists: a release and this tree with the same sources are one build once a change
removes `__DISPATCH_BUILD__`, and the tool then walks down to the newest release whose lazily loaded
files differ, which can take many builds.

## Two builds

Runs e2e/two-builds.multiprocess.e2e.ts alone, with Dispatch A serving this tree's web dist and
Dispatch B, on this tree's server, the previous release's web dist (DISPATCH_E2E_WEB_DIST_B, the
`web/` of $TEST_TMPDIR/dispatch-previous). B is a release, never a second build of this tree.
Before any row the spec reads the pair file by file and prints its verdict: one build, where the
two dists hold the same files with the same bytes, or two builds, with each direction's witnesses.
Its roll rows stop every process of one build through the stack's control
(e2e/process-control.ts) and have a tab of that build load each of its lazy files from the process
left. Its retention rows roll over the build the retention tool took
(DISPATCH_E2E_RETENTION_BUILD) where the pair lacks a witness, and skip otherwise.

It is a run of its own because only this spec reads a B of the previous release. The other
multiprocess specs hold a page to this tree's preconditions: a released page is read-only on a
fleet whose creatable elements grew (`pageWritable`, e2e/cross-build.multiprocess.e2e.ts), and
e2e/schema-switch.multiprocess.e2e.ts needs two servers on this tree's schema. So the dashboard
run after it runs them with B serving A's dist, and e2e/playwright.config.ts runs the two-builds
spec only in a run that names a B. The cross-build targets run against a previous release's
server and dist.

Its Postgres image and connection limit are the dashboard run's. It sets no
DISPATCH_E2E_PG_STALL_DIR, which only e2e/read-marker-disk-stall.multiprocess.e2e.ts reads.

In a two-CPU pod, with B legion-envoy-v35.108.1's dist, the file took 156 s whole with the retention
rows skipped: the walks 43.9 s and 41.1 s, the focus rows 1.3 s and 1.0 s, the rolls 19.2 s and
19.8 s and the missing asset 0.3 s. The two retention rolls add 60 s where they run: 216 s.

## Multiprocess dashboard

Runs the multiprocess specs through the round-robin proxy with both processes serving A's
dashboard, the `//packages/dispatch:web_dist` the target takes from Bazel: the run names no
DISPATCH_E2E_WEB_DIST_B, and e2e/playwright.config.ts leaves the two-builds spec out of a run that
names no B, so the run before runs that one, and the two-process witness file out of a run that does
not name it, which `e2e_multiprocess_witness` runs ([its section](#two-process-witness)).
`bun run e2e:multiprocess:run` runs the rows alone, where `bun run e2e:multiprocess`, the command a
person runs, builds the contracts and the dashboard first (packages/dispatch/package.json).
It runs against one Postgres the harness starts from the pinned image. DISPATCH_E2E_PG_STALL_DIR
($TEST_TMPDIR/pg-stall) is the directory the harness builds e2e/fsync-stall.c into and preloads into
that server, which e2e/read-marker-disk-stall.multiprocess.e2e.ts needs: on GitHub Actions
(GITHUB_ACTIONS=true) the row fails without it, and elsewhere, an agent's shell included, it is
skipped. The runner's own cc builds it.

## Multiprocess sign-in

Both processes sign people in through the dev OIDC issuer (DISPATCH_E2E_SIGNIN=oidc,
e2e/harness-signin.ts), and its one spec starts a sign-in on A and completes it on B. B serves
A's build, which this spec does not tell apart.
Its Postgres is a second one the harness starts from the same image.
Its run in e2e/multiprocess-run.sh names e2e/signin.multiprocess.e2e.ts: the OIDC profile also
selects the verified GitHub specs (`packages/dispatch/e2e/configurations.ts#verifiedGithubSpecs`),
which run in //packages/dispatch:e2e_verified_github ([verified GitHub rows](#verified-github-rows))
and not in this target.

## Verified GitHub rows

The verified GitHub specs (`packages/dispatch/e2e/configurations.ts#verifiedGithubSpecNames`):
UI (e2e/github-line-snippets.e2e.ts), ACCOUNT (e2e/github-account-link.multiprocess.e2e.ts) and
CACHE (e2e/github-snippet-cache.multiprocess.e2e.ts), in a target of their own,
//packages/dispatch:e2e_verified_github.

The target makes two Playwright runs, each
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

In ci.yaml it is a `test-x86_64` test the graph selects, with the tags of //packages/dispatch:e2e_multiprocess: `x86_64`, `exclusive`, `leg-prepare:dispatch-host`, `no-sandbox` and `requires-network`.
It carries neither `slow` nor `merge-group-placement`, so a pull request whose change reaches it runs it, and so do the merge-group and full routes.
Its first green run of all 62 rows took 230.4 s in the target (job 150787907035 of run 49022360810), inside its `long` timeout.
Its data are :e2e_data, the run identity script, `_BUILT_DATA` (:web_dist, the built-inputs script and //packages/envoy:dispatch_e2e_binaries) and //packages/envoy:dispatch_e2e_verified_github_binaries, which Bazel builds from the listener, fixturebuckets and cmd/dispatch's Go test binary, //packages/envoy/cmd/dispatch:dispatch_test_inner, which `dispatch_test`'s deadline wraps (its test files, iap_fixture_entry_test.go among them, and every package they import).
Only this target names those binaries, so a change to cmd/listener, internal/testnats/cmd/fixturebuckets or cmd/dispatch's tests reaches it and none of the group, alone, multiprocess, embedder or visual targets.
The three programs build inside the target's `bazel test`, after the libraries they share with :dispatch_e2e_binaries: after a 132 s cold build of those libraries the three took 9 s at `--jobs=4`, and the remote cache serves them to a run of a tree an earlier run built.

## Verified GitHub environment

The target inherits (`env_inherit`, `packages/dispatch/BUILD.bazel#e2e_verified_github`)
DISPATCH_E2E_PG_IMAGE, the stack's Postgres image, which its leg's preparation sets
([Postgres image](#postgres-image)), HOME, under which that preparation installs Chromium, LANG,
LC_ALL, DISPATCH_E2E_PG_CONNECTIONS and the run identity's file, LEGION_BROWSER_IDENTITY_FILE.

The rest the target's command takes from its runfiles, as every browser target's does
([what the targets take from Bazel](#what-the-targets-take-from-bazel)): its command starts with
.github/scripts/dispatch-browser-built-inputs.sh, which exports, from
//packages/envoy:dispatch_e2e_binaries, DISPATCH_E2E_SERVER_BIN for both Dispatch processes
(e2e/run-server.sh), DISPATCH_E2E_ISSUER_BIN for the dev OIDC issuer (e2e/run-signin-issuer.sh),
DISPATCH_E2E_BROKER_BIN_DIR, whose natsd is the bus of CACHE's run (e2e/harness-bus.ts), and
DISPATCH_E2E_PG_CONNECTIONS, what its `connections` prints; from
//packages/envoy:dispatch_e2e_verified_github_binaries, DISPATCH_E2E_LISTENER_BIN, the webhook
listener CACHE's run starts (e2e/harness-github-events.ts), and DISPATCH_E2E_IAP_SERVER_BIN, the
signed-IAP pair ACCOUNT's rows start (e2e/iap-pair.ts); and DISPATCH_E2E_WEB_DIST, the
//packages/dispatch:web_dist both processes serve.

The leg hands the target DISPATCH_E2E_PG_IMAGE where packages/dispatch/e2e/README.md's command
("The verified GitHub profile") hands it DISPATCH_E2E_PG_BIN, a Postgres installation: the
test-x86_64 runner has Docker, and the harness takes the image instead.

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

## Two-process witness

The rows of e2e/concurrent-witness.multiprocess.e2e.ts outside witness mode, on two envoy-dispatch processes against one Postgres behind the round-robin proxy, both serving this tree's dashboard: the two real-stack controls, each class's one-shape controls (`packages/dispatch/e2e/witness/cases.ts#twoProcessCiControls`), and one case with no measured loss from each class that has one, each in an order whose frames cross the relay between the processes (`packages/dispatch/e2e/witness/cases.ts#twoProcessCiCases`).
Witness mode, which runs every control and every case in every order, runs outside CI.

Why a target of its own. Its rows are long, about 48 s each: each runs two Dispatch processes and their edits through to the check.
Its longest measured run, 1,079 s, plus 15 per cent is 1,241 s, past `long`'s 900 s, so //packages/dispatch:e2e_multiprocess_witness takes `eternal`, and the multiprocess target keeps `long`.
That longest is the longer of two runs of the witness file on two processes outside witness mode (`DISPATCH_E2E_PROCESSES=2 bunx playwright test --config=e2e/playwright.config.ts --project=chromium --workers=1 e2e/concurrent-witness.multiprocess.e2e.ts`) on a build-cluster pod with a 10-CPU limit, 1,079 s and 775 s, the first of which started the stack cold, with all 16 rows passing in both.

How the file is held to this target.
e2e/playwright.config.ts runs the file only in a run that names it, `DISPATCH_E2E_TWO_PROCESS_WITNESS=1`, or in witness mode, `DISPATCH_E2E_WITNESS=1` (`packages/dispatch/e2e/playwright.config.ts#namesTwoProcessWitness`), as it runs the two-builds spec only where a B is named.
The target sets the first and names the file (`bun run e2e:multiprocess:run -- concurrent-witness.multiprocess`); //packages/dispatch:e2e_multiprocess names neither, so it leaves the file out.
In ci.yaml the target is a `test-x86_64` test the graph selects; it carries `merge-group-placement`, so a pull request leaves it out and every other route runs it.
The witness collection runs `DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1` with `--project=chromium`, the one project two-process mode declares, and so takes the file with no second variable.

What it reads. Both processes serve this tree's web app, the `//packages/dispatch:web_dist` the target takes from Bazel with the stack's Go programs ([what the targets take from Bazel](#what-the-targets-take-from-bazel)), so it names no DISPATCH_E2E_WEB_DIST_B, and the rows read no previous release, no retention build and none of main's history.
It sets no DISPATCH_E2E_PG_STALL_DIR, which only e2e/read-marker-disk-stall.multiprocess.e2e.ts reads.
Each record names the commit it ran from by `git rev-parse HEAD` of the checkout, which the target runs in (`bazel/sh/defs.bzl#step_test`).
Its project sets `retries: 0`, as the multiprocess target's does.

## Embedder

The rows that read what the bar costs a model, which no other target runs. The two tiers of
the command bar are a claim about embeddings - a keystroke makes none and a pause makes
exactly one - and the only thing that can read a count back is the fake embedder
(e2e/fake-embedder.ts) the server calls as it calls Bedrock, under DISPATCH_E2E_EMBEDDER=fake
(e2e/harness-embedder.ts). That switch is the server's, chosen before Playwright starts, so
no project of another target can carry it and e2e/search-tiers.e2e.ts skips everywhere else.
//packages/dispatch:e2e_embedder is where it runs, a `test-x86_64` test with no placement tag, so a
change that reaches it runs it.

The target runs `bun run e2e:embedder:run`, which makes neither the contracts build nor the
dashboard's; `bun run e2e:embedder`, the command a person runs, makes both
(packages/dispatch/package.json). Its Postgres is the harness's own, for the reason
[the multiprocess rows](#multiprocess-rows) give. Chromium retries a failed row, and a row that
still fails after its retries fails the target. Its two rows run in about 90 s locally, inside its
`moderate` timeout.

## Ask card

`//packages/dispatch:e2e_ask_card` runs `bun run e2e:ask-card:run` over the ask card's specs in a
test-x86_64 leg ([its placement](ci-job-test-x86_64.md#ask-card-placement)).

## The visual review and its docker run

The containerised visual review, `//packages/dispatch:e2e_visual`: every page of
packages/dispatch/e2e/review-routes.ts's shot set compared against a committed baseline, in light
and in dark, at a desktop width and two of them again at a phone width. Eighteen pages and two, so
forty comparisons, which is the number of PNGs under `packages/dispatch/e2e/__screenshots__`.

A snapshot difference fails the target, which holds the merge queue, and so would a flaky
comparison: the tolerance is measured from zero rather than defaulted
(packages/dispatch/e2e/visual.e2e.ts).

Why a `docker run` of the Playwright command alone. The seed the run starts has to stay on the
host, where `psql` is, and a page in a bridge-networked container would reach the harness's
127.0.0.1 listeners over another address and so be no secure context, so only the Playwright
command goes into the image (packages/dispatch/e2e/visual-run.sh's head says both). The target runs
`.github/scripts/dispatch-browser-visual-suite.sh`, which exports every variable the run needs and
calls visual-run.sh. The image is the copy in ghcr.io/cybermonklabs/legion/ci
(`.github/ci-images.yaml`) named by the one digest visual-run.sh runs; it carries all three engines
at the Playwright version bun.lock pins, which is what makes its shots the ones a person's
`--update-snapshots` takes, so the target needs no Playwright install. The run inside the
container reads the contracts build from this same checkout, mounted there at its own path.

Its stack's Postgres is a `docker run` of DISPATCH_E2E_PG_IMAGE (e2e/harness-pool.ts's
startStack), the digest the suite script exports, which the leg's preparation pulled
([Postgres image](#postgres-image)). A pull inside the target is charged to its run: one run (job
134503540243 of run 44215262087) spent 120 s before the stack's first output, where five green runs
spent 7 to 15 s.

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
pending-edit store reads).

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

The guard names the row that wrote, whatever any other row draws, and stops the write before any
other row can see it, which a second run of every row in reverse order could not.
