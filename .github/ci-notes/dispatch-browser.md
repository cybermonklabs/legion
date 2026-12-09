# Notes for the Dispatch browser suite

The derivations and the records behind the Dispatch browser suite's targets, the scripts they run, and the two workflows that run them.
Each `# why:` line of `.github/workflows/dispatch-browser.yaml` names the section below that holds its reason, and the scripts of `.github/scripts/dispatch-browser-*.sh` cite their sections by anchor.

## The suite, its full lane and the budget rule every job follows

Every browser row of the Dispatch suite runs in a Bazel test target of `packages/dispatch/BUILD.bazel`, and no job step runs a row, starts a store or installs a tool for it.
The full lane's targets are the shard legs `e2e_full_shard_1` to `_<n>`, as many as `packages/dispatch/BUILD.bazel#_SHARDS` says (#where-the-leg-count-is-written-and-how-it-was-chosen), the four alone legs `e2e_chromium_alone`, `e2e_chromium_bus`, `e2e_firefox_alone` and `e2e_webkit_alone`, and `e2e_multiprocess`, `e2e_embedder` and `e2e_visual`.
`ci.yaml` requests these full-lane targets on merge groups, dispatches of main, schedules and trusted large-PR approvals, and a request of `dispatch-browser` at a pull request's head plans them in that request's own run; an ordinary pull request's push holds them back whatever labels it carries, and holds back `e2e_embedder` too, since the embedder preview `dispatch-browser-pr`, whose `dispatch-browser-pr/embedder` set requests it, is held back as well (`.github/ci-notes/ci.md#a-pull-request-holds-back-the-slow-suites-and-a-request-at-its-head-runs-one`).
The preview's fast `dispatch-browser-pr/ask-card` set requests `e2e_ask_card` in the same `browser-embedder` configuration, so an ordinary pull request's push holds it back with `e2e_embedder`.
It uses that configuration's pinned Postgres image and connection limit, the same prebuilt stack and runner tools, and target-local reports.
The embedder and ask-card targets run `.github/scripts/dispatch-browser-package-suite.sh` with `embedder` or `ask-card`, respectively.
The helper runs the package script for that suite and independently lists its selection, then compares the final-result count with the listing through `.github/scripts/dispatch-browser-list-rows.sh`.
A request of `dispatch-browser-pr` runs the preview alone, both of its sets, as `browser (request_dispatch-browser-pr_browser-embedder_1)` (`.github/ci-notes/ci.md#requesting-a-held-back-suite-at-a-pull-requests-head`).
The remote cache decides which requested targets run: the x86-64 shard entries hold the shard legs, the `browser` matrix holds only the requested browser entries (all four for the full suite, only `embedder` for a request of `dispatch-browser-pr`, and none for an ordinary pull request's push), and `browser-report` merges what the targets that ran wrote (`.github/ci-notes/ci.md#the-browser-report-job`).
`.github/workflows/dispatch-browser.yaml`, which `dispatch-browser-nightly.yaml` calls, requests the full lane's targets and the fast ask-card target every night with the same configuration flags.
The pull-request lane and the references lane have no targets, since the full lane holds every one of their rows (the plan of dispatch://INFRA-7803, departure 6).
Their arms stay in `.github/scripts/dispatch-browser-shard-suite.sh`, and no target runs them: `packages/dispatch/web/src/__tests__/reference-lane.ts` reads them for the tests that hold the pull-request lane's `@pr` budget and the references lane's spec files.

The budget rule for a job of these workflows that carries one: a step's budget is its measured maximum plus 15 per cent, rounded up to the next whole minute, with a floor of two minutes, and a job's budget is the sum of its step budgets plus the measured maximum of every step without one.
`dispatch-browser-nightly.yaml`'s re-record job is held to it.
A target's own bound is its Bazel `timeout`, which the shard and browser jobs' `timeout-minutes` hold with every other target of their entry.

## What a browser target runs

Every browser target runs `.github/scripts/dispatch-browser-target.sh` from `packages/dispatch` of the checkout, outside the sandbox (a `step_test`, `bazel/sh/defs.bzl`), with the leg's command after it.
The wrapper's head says each step; this section says why the steps are these.

It places what the suite reads from the checkout, under one lock on the runner, each copy replaced only where it differs from what the target holds:

- The six Go binaries of `:e2e_binaries`, which the Bazel Go toolchain builds from `//packages/envoy:dispatch_e2e_binaries`, go to `packages/envoy/out/dispatch-e2e-broker`.
  It is the one directory `e2e/run-broker.sh` serves and `e2e/real-broker.ts` runs `requestseed` out of, and `run-broker.sh` writes its secrets file there, so the binaries are copies and not links into Bazel's read-only outputs.

- The dashboard of `:e2e_dashboard` goes to `web/dist`, the path the harness serves to every process (`e2e/harness-processes.ts`).
  It is the `web/` of `//packages/envoy/scripts:dispatch_head_build`, this tree's `bun run build:web` under a fixed stamp, so its bytes are a function of its sources and a served build serves every target that holds it.

- The OpenAPI documents are assembled with `bun packages/contracts/scripts/gen-api.ts` from the repository root before the contracts build, under the same placement lock.
  The checkout install uses `--ignore-scripts`, so it does not run the root postinstall that normally assembles these documents.
  The wrapper hashes both committed entry directories, `scripts/gen-api.ts` and `scripts/openapi-files.ts` under `packages/contracts`, and assembles again when that hash changes or either output document is missing.

- The contracts' dist, which Playwright's Node runner reads (#why-every-job-that-runs-the-suite-builds-contracts-first), is built by `bun run build:dispatch` when the contracts' sources differ from the ones it was last built from.

It refuses a `DISPATCH_E2E_PG_CONNECTIONS` other than what the `connections` binary prints (#the-values-a-browser-target-reads-fixed-in-its-configuration).
It exports the binaries' paths, the JSON report's path (#what-a-leg-keeps-after-its-run), a `HOME` under the test's own `$TEST_TMPDIR`, and a `TMPDIR` of the leg's own under `/tmp`, which it mounts into the browser image at its own path and removes when the leg ends.
The harness puts each stack's Postgres socket under `TMPDIR` (`packages/dispatch/e2e/harness-postgres.ts#socketUrl`), and a unix socket's path holds at most 107 bytes, which a path under `$TEST_TMPDIR` passes (168 bytes in run 47736009707).
Each suite runs Playwright through the target's own Bun, `bun x playwright`: the target holds the pinned Bun and no `bunx`, and the browser image carries none.

Where a leg runs:

- The shard and alone legs run in the browser image of .github/ci-images.yaml, which .github/docker/browser.Dockerfile builds, by its digest, through `docker run --network host` with the checkout and Bazel's output base mounted at their own paths.
  Main's `browser-image-publish.yaml` publishes this image after a recipe change merges.
  A later trusted `mirror-ci-images.sh pin-built` operation verifies main's attestation and updates the row and this shell-script consumer.
  A full-lane shard leg runs WebKit and Firefox projects beside Chromium's, and `firefox-alone` and `webkit-alone` are alone legs, so these legs need the browsers' system libraries and the DejaVu font the image installs: without that font a layout row of the reasoning link measured 0.8 px off (the Dockerfile's comment names the runs).
  The leg's Playwright runs there whole, and not against a browser server in the image: `download.path()`, which `e2e/download-names.e2e.ts` reads, throws on a remote browser.
  In the image the leg's stacks take PostgreSQL 18 with pgvector from the image's own binaries (`DISPATCH_E2E_PG_BIN`) and a shard leg's file store is the image's `weed`, since a process in the container reaches no Docker daemon to run their images.
  The container takes the runner's four CPUs and all but a gigabyte of its 16 GB, which a leg had in the `container:` job that ran it before, and the wrapper removes it however the test ends, since a container whose `docker run` client Bazel's timeout kills keeps running.

- The multiprocess, embedder, ask-card and visual legs run on the runner, and each stack's Postgres is a `docker run` of `DISPATCH_E2E_PG_IMAGE` (`e2e/harness-postgres.ts`).
  They hold the Chromium of the pinned `@playwright/test` (`bazel/playwright`, the `chromium` tool of `bazel/tools/defs.bzl`), the pinned Bun with `@bun_deps`' install placed in the checkout, the Go SDK and PostgreSQL's `psql`, which the seed runs (`e2e/psql.ts`).
  The visual leg runs its Playwright in the pinned Playwright image (`e2e/visual-run.sh`), whose own comments say why.

The two cross-build targets of the two-build tests (`e2e_cross_build_previous`, `e2e_cross_build_first_rollout`) place this tree's binaries, dashboard and contracts' dist through the same wrapper and run on the runner as the multiprocess leg does.
Their `x86-64-two-builds-browser` configuration sets `--local_test_jobs=1` so one target's Postgres container teardown cannot change the runner's network while the other's Chromium loads its chunks.

## The values a browser target reads, fixed in its configuration

A value a target reads that is no file is a fixed `--test_env` of its configuration in `.github/ci/configurations.json`, the same string in every run, so it keeps the target's key:

- `DISPATCH_E2E_PG_CONNECTIONS=1020`, the connections each stack's Postgres must allow beyond its superuser reserve: `testlimits.FullSizeServerConnections`, 8 processes at once times `store.ConnectionsPerTestProcess` (125) plus 20, which `internal/dispatch/store/cmd/connections` prints.
  The wrapper runs that binary, which the target holds, and refuses another value, naming the one to write, so a change to the store's pools fails the targets by name rather than starving a stack.

- `DISPATCH_E2E_FILE_STORE_ENDPOINT=http://127.0.0.1:18333` and `DISPATCH_E2E_FILE_STORE_BUCKET=dispatch-e2e-files`, the address and the bucket of the store a shard leg starts (#the-file-store-the-shard-job-starts-and-the-flags-it-needs).

- `DISPATCH_E2E_PG_IMAGE`, the pgvector copy by digest, for the legs on the runner.

- `LC_ALL=C.UTF-8` and `LANG=C.UTF-8`: Chromium on Linux turns a download's name into a file name in the locale's own encoding, so in the C locale a name outside ASCII cannot be one and the file saves as `download` (net/base/filename_util_internal.cc, FilePathToString16, through base's SysNativeMBToWide).

The values the jobs set before are gone from the configurations: `GITHUB_WORKSPACE` and `RUNNER_TEMP` (the scripts find the checkout from their own path and write under the test's directories), `PLAYWRIGHT_BROWSERS_PATH` and `HOME` (the browsers are the image's or the target's own), `DISPATCH_E2E_PG_STALL_DIR` (the multiprocess leg sets it under its `$TEST_TMPDIR`), and `DISPATCH_E2E_RETENTION_BUILD` (the two-builds rows run the retention tool themselves where the pair they were given lacks a witness, #why-the-multiprocess-leg-fetches-mains-history-and-the-release-tags).

## What a leg keeps after its run

Each leg writes under `$TEST_UNDECLARED_OUTPUTS_DIR`, which a run with `--nozip_undeclared_test_outputs` keeps as the target's `test.outputs/`.
The shard and browser jobs bundle those outputs before the next invocation runs, with their target associations, into `bazel-results-<job>-<entry>-<attempt>`; each job's results artifact holds one subdirectory per invocation.
The nightly's leg jobs upload their kept test logs as `<job>-kept-<leg>-<attempt>`.
Both preserve:

- `playwright-report.json`, Playwright's JSON report of the leg, which the cache's upload reads: a browser target's configuration retries a failed row once on CI, so a leg whose row failed and passed exits 0 where its row check passes (#why-a-shard-or-alone-leg-counts-the-rows-of-its-blob-report, #why-the-embedder-multiprocess-and-visual-legs-count-their-rows-against-their-listing) and Bazel records a pass, and the report is where the retry shows, as a failure of the target's digest (dispatch://INFRA-7803, R5).
  The shard, alone, embedder, ask-card, visual and cross-build legs name the `json` reporter beside the ones they run; the multiprocess leg's three runs write blob reports, and `playwright merge-reports --reporter=json` joins them into the one file, since a JSON reporter of each run would write that file over the run before.

- `blob-report/`, the shard and alone legs' blob report, which the report of the run merges (#the-report-of-a-runs-browser-targets).

- `rows/`, the row count the list reporter printed, which a shard or alone leg holds its blob report to (#why-a-shard-or-alone-leg-counts-the-rows-of-its-blob-report), and the shard legs' two row lists (`e2e/shard-reporter.ts`), which the shard jobs compare across the six legs (#why-each-shard-entry-compares-the-full-lane-shard-targets-row-ids).

- `record/`, the memory and CPU samples and what the run left behind: the stacks' server logs, each stack's Postgres log with every reset's own lines, and a shard leg's file store log (.github/scripts/dispatch-browser-shard-record.sh and .github/scripts/dispatch-browser-alone-record.sh).
  The legs keep their run's logs whether they passed or not (`DISPATCH_E2E_KEEP_LOGS=1`), since a flaky row passes on its retry and the leg ends green.

- `test-results/`, the traces of failed rows (Playwright's `--output`), which the targets write here rather than in `e2e/test-results`, so two targets of one checkout never share or empty one directory.

## Why a shard or alone leg counts the rows of its blob report

A Playwright run that exits 0 says that no row failed, not that the blob report the run's report merges holds every row the run scheduled.
So at its end each shard and alone leg's suite runs `.github/scripts/dispatch-browser-own-check.sh`, its own check, which holds the leg's blob report to the count that the list reporter printed in its `Running N tests using M workers` line, which the suite keeps in `rows/`, and fails where they differ (dispatch://INFRA-7844, R1).
A row is a test that has an `onTestEnd` event in the zip's `report.jsonl`, the event stream of Playwright 1.64.1's blob reporter (blob format version 2), counted once by its `testId` whatever its outcome: passed, flaky, skipped or failed, so a retried row is one row.
A row the blob's suite tree names and that never ended is no row: the stats of `playwright merge-reports --reporter=json` count every row of that tree, one with no result among the skipped, so their sum would match the printed count with a row missing.
The check also fails where the blob report is missing or cannot be read, where the run printed no count, and, for a shard leg, where either of its two row lists is missing; it names every fault it finds in one run.
It prints one line with both numbers and both files, so the target's `test.log` keeps the proof, and a result that the cache serves carries the line of the run that made it.
A run that failed ends the leg on its own status, whatever the check found, so the check never turns a failed run green; a run that passed ends it on the check's.
The check reads the zip with the browser image's `unzip` and `jq`, and runs no Playwright.
`.github/scripts/dispatch-browser-own-check.test.sh` holds the check to real Playwright blob reports and one derived from them whose last row never ended, and `.github/scripts/dispatch-browser-target.test.sh` runs both suites over real blob reports and the list output of the same runs (`.github/scripts/testdata/browser-rows/`).

## Why each shard entry compares the full-lane shard targets' row ids

Each leg's count sees only what that leg ran: a row that no leg kept is in no leg's report and no leg's count, and a row two legs kept is in both, so every leg's own check passes (`packages/dispatch/e2e/leg-rows.ts#legRowFaults` says how a reporter plant of 2026-11-22 did that).
So after its run each shard entry uploads its full-lane targets' two row lists as `browser-rows-<entry>-<attempt>`, from the native results' `<configuration>-0000/testlogs/dNNNNNN/test.outputs/rows/` (step "Keep this entry's browser row lists"), and then runs `.github/scripts/shard-owed.sh rows` (step "Compare the full-lane shard targets' row ids"), whose header gives the rule: the entry checks its own upload first, once the run's artifacts list shows it, acts only once it sees every owed entry's lists, and never waits for another entry, so the entry whose upload the run lists last compares all six legs with //packages/dispatch:e2e_leg_rows.
The run's artifacts list can lag a finished upload: in run 48046054569, job 147414116684 finalized its upload of its row lists at 11:46:42.48Z, and the list its comparison read by 11:46:43.77Z did not hold it, so the step failed a target that passed, though a read of the list minutes later held it.
So where the list does not show the entry's own upload and one of the entry's targets passed, the step reads the list again after waits of 2, 4, 8, 16 and 30 s, six reads over 60 s, until it shows the upload, and fails, naming the reads and the wait, only where the last read does not; it then takes the other entries' lists from that last read, so of two entries whose uploads land within the lag the one whose upload the run lists last sees both.
The upload takes the row-list glob from the native results tree, and the comparison finds each list recursively under the downloaded artifact.
A replacement of one shard unit owes the replaced run's whole owed set, and takes each other entry's lists from its newest complete source among the replaced run and each validated replacement of it, through `.github/scripts/ci-replacement-family.sh` (Decision 36, dispatch://INFRA-7845/comment/e856363b-252f-47ea-8de3-47cea0b87b3c).
It reads that family only after the wait for its own upload, for the same reason: of two replacements whose uploads land within the lag, the one whose upload is listed last then reads a family that holds the other's lists.
Both steps are the shard job's, before its cache reader stops, so the one Bazel invocation of the comparison reads the remote cache, and the merge groups and the nightly's full lane gain it with no change to their rows or legs.

## Why the embedder, multiprocess and visual legs count their rows against their listing

These legs and the ask-card preview keep no blob report (the embedder, ask-card and visual legs write none, and the multiprocess leg's three runs write theirs under its `$TEST_TMPDIR` and merge them into its JSON report), so each holds every Playwright run it makes to the count that `playwright test --list --reporter=list` prints for that run's selection, and fails where they differ (dispatch://INFRA-7844, R1).
`.github/scripts/dispatch-browser-list-rows.sh` is the check, which each leg's suite runs after each run: `dispatch-browser-package-suite.sh` after the embedder or ask-card run, `dispatch-browser-multiprocess-suite.sh` after each of its three, the two-builds, dashboard and sign-in runs, and `dispatch-browser-visual-suite.sh` after its one.

- **The rows of a run** are those the list reporter's summary gives a final result: passed, flaky, skipped or failed.
  A row that skips itself while it runs was run, since Playwright started it and its own condition skipped it: `two-builds.multiprocess.e2e.ts` skips a retention row on the data of the run, so a count of the passed and flaky rows alone would fail a correct multiprocess leg.
  A retried row is one row, and an interrupted row or one that did not run is none.
- **The count** is the `--list` of the selection the leg declares, never of the run's own command line, so a filter added to the run's command alone leaves rows that the listing counts and the run does not report, and the check fails it.
  Each suite declares each run's selection once, and the run and its listing both take it.
  The embedder leg's selection is the package script `packages/dispatch/package.json#e2e:embedder:run`, and the ask-card leg's is `packages/dispatch/package.json#e2e:ask-card:run`.
  Each multiprocess run's selection is the environment that picks its projects and files (`DISPATCH_E2E_WEB_DIST_B`, `DISPATCH_E2E_PG_STALL_DIR`, `DISPATCH_E2E_PROCESSES`, `DISPATCH_E2E_SIGNIN`), with its command and its file filter.
  The visual leg's selection is the configuration with its `visual` and `visual-phone` projects.
  `e2e/visual-run.sh` names the same two projects before the arguments it is given, as a person's command, and Playwright reads a project or a configuration named twice as once.
  The visual leg lists on the host, where no row runs, since the container's environment changes no project and no row of that selection.
- **A listing that fails** fails the run's check, whatever it printed before it failed: each suite hands the check the listing's own exit status, and a plausible total from a listing that then failed is no count of the selection.
- **The floor:** a run in which no row passed or was flaky fails too, and a run whose rows are all flaky passes.
  Every visual row skips itself where `DISPATCH_E2E_VISUAL_SEED` is unset (`packages/dispatch/e2e/visual.e2e.ts#shoot`), and only `e2e/visual-run.sh` sets it, in the container, so without the floor a lost seed would skip every visual row and pass.

The check prints one line per run with both numbers and both files, so the target's `test.log` keeps the proof, and a result that the cache serves carries the lines of the run that made it.
The suites send each run's output to the log as before and to a file the check reads (`tee`).
A run that failed ends the leg on its own status, so the check never turns a failed run green, and the multiprocess leg stops at the first run that fails, its check included.
`.github/scripts/dispatch-browser-list-rows.test.sh` holds the check to real Playwright output of runs with a row that skipped itself, every row flaky, every row skipped, a failed row and a filter on the command alone (`.github/scripts/testdata/browser-list-rows/`), and `.github/scripts/dispatch-browser-target.test.sh` runs the three suites over the same output: the package suite for the embedder and ask-card legs, the multiprocess suite, and the visual one through the real `e2e/visual-run.sh` and a copy of it that passes no seed.
The embedder and ask-card cases also filter only the run of a copied helper, leaving its selection's listing complete, and require the row-count mismatch to fail.

## Where the leg count is written, and how it was chosen

The count is written once, in `packages/dispatch/BUILD.bazel#_SHARDS`, which names the shard targets `e2e_full_shard_1` to `_<n>` and passes the count to `.github/scripts/dispatch-browser-shard-suite.sh` as the `--shard` denominator.
The other places that need the count hold no copy of it:

- `.github/ci/configurations.json` names each shard target in the `x86-64-browser-full` configuration, and `.github/scripts/ci-bazel-jobs.test.sh` holds that list to Bazel's targets: a pattern that matches no target fails it, and so does a test target that no configuration holds.
  A change of the count is that line and the configuration's list of targets, which the inventory test refuses to leave behind.

- The nightly's `legs` job, `.github/workflows/dispatch-browser.yaml#legs`, runs `bazel-shards browser-legs` over the configuration file and `ci.yaml`, whose shard timeout the shared configuration reader validates.
  It hands the `shard` job the sorted shard target numbers of `x86-64-browser-full` as its matrix (`fromJSON`).
  It refuses a list other than 1 to N, which `--shard=<leg>/<legs>` numbers the legs by, rather than start a matrix that leaves some leg's rows to no job.
  The same command hands the `browser` job every configuration whose `job` is `browser`, in the planner's `browserJobs` order (`tools/bazelci/cmd/bazel-shards/config.go`) and in configuration-file order within each kind.
  A second valid configuration of a known kind becomes another matrix entry without a workflow edit.
  The reader retains its duplicate-name and architecture checks and refuses unknown browser kinds; the command refuses either empty matrix.
  The sparse checkout holds those two inputs, the Go workspace and module files, and `tools/bazelci`, and the job sets up the Go version of `go.work` without saving a cache.
  It runs on arm64 for the reason the merge job does (#why-the-merge-job-runs-on-arm64): at busy hours the x64 pool holds a short job far longer than it runs, and every leg of the night waits for this one.

- `packages/dispatch/e2e/__tests__/shard-split.test.ts` lists the split at the count: `packages/dispatch/e2e/__tests__/shard-legs.ts#shardLegs` reads the one line `_SHARDS = <n>` out of the BUILD file's text, which the harness lane's data holds, and refuses no such line, a second one, or a value that is no whole number above 0, naming the file and `_SHARDS`.
  It reads the file rather than a variable the harness lane's target would set, because the harness lane also runs outside Bazel: `dispatch-unit-repeat.yaml`'s harness legs and a workstation's `bun run test` run `bun run test:harness e2e/__tests__` in the checkout.

Why six and not four, measured on 2026-11-27 with the row placement at both counts, eight pairs of dispatched nightly runs, both arms of a pair started in one minute, timed from the run's creation to the end of its merge job:

- Four legs: 1,001 to 1,095 s, mean 1,040 s.
  Six legs: 782 to 926 s, mean 842 s.

- Six legs ended sooner in all eight pairs, by 115 to 263 s (mean 198 s), where two runs of one tree at four legs differ by about 60 s.

- The browser step over every leg of the 12 runs of each arm: median 623 s over 48 legs at four legs, 428 s over 72 legs at six.

- The cost was two more jobs: 1.31 runner-hours a run against 1.21, 8 per cent.

More legs again would be read the same way, now that a leg is a target: on a served run a leg costs nothing, and on a miss each leg pays its own setup.

## The file store the shard job starts, and the flags it needs

A shard leg starts the file store its stacks upload through: the server runs with `DISPATCH_FILE_STORE_BUCKET` set (`e2e/run-server.sh` reads `DISPATCH_E2E_FILE_STORE_ENDPOINT`), so every upload and download the dashboard makes goes through the store, as production's does.
The store is the browser image's `weed`, copied out of this repository's SeaweedFS image (`.github/docker/browser.Dockerfile#weed`), started in the background by the shard suite on 127.0.0.1:18333, with its data directory and its log under the test's `$TEST_TMPDIR`, and stopped by the suite's trap.

The three flags after `-dir` are the image's, which its entrypoint adds to every `server` it runs and which copying the binary out left behind: `-volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024`.
`-volume.max=0` is the one that bites: without it a volume server takes 8 volumes and no more, and every bucket after the first is refused with `topo failed to pick 1 from 0 node candidates`, which failed ten upload rows of run 42409479235, one bucket being made per stack.

The two flags after those, `-master.raftHashicorp -master.raftBootstrap`, make a one-node master leader within about a second of its start, where weed's default raft elects itself after about 19 s (run 45048924209's shard 4).
Neither changes what the store keeps or serves: the data directory is new in every run.

Whoever moves the seaweedfs row of `.github/ci-images.yaml` to a new version reads that image's /entrypoint.sh again and reconciles the three image flags with its `server` case: `crane export ghcr.io/cybermonklabs/legion/ci@<the row's digest> - | tar -xO entrypoint.sh`.

## Why the store's readiness wait writes, reads and deletes an object

The shard suite runs `.github/scripts/dispatch-browser-wait-for-store.sh` once the store has started, under `timeout 180`.
An anonymous PUT makes the bucket, as each stack makes its own with the same request (`e2e/harness-pool.ts`), and then an object is written, read back and deleted, because a bucket PUT is answered by the filer alone and says nothing about the volume server the objects land in: run 42404500479's job 128499619657 passed a wait with a bucket and then failed ten upload rows nineteen minutes later.

One collection is grown before anything is written, so that no write the run makes grows a collection: `packages/envoy/internal/tests3/one-collection.sh` says why a write must not, and it is the one implementation of the rule, which the Go tests' SeaweedFS container (`tests3.Start`) runs too.
The wait script runs its `prepare` once the S3 port answers and before the first write, and its `check` after the readiness object.

Every request to the store has a bound, and every wait ends by its seconds: each request goes through the script's `s3`, under curl's `--max-time` of 10 s, where the store answered every request of CI run 44425048628's four shard legs within 0.29 s.
The S3 port's wait has 2 minutes: over 77 starts the port opened 16.0 to 23.0 s after the master's start but once, 66.2 s (run 44755108072's shard 1), and 66.2 s plus 15 per cent rounds up to 2 minutes, which is also the rule's floor.
The suite's 3 minutes hold that wait and the 24 s the script takes once the store answers.

## Why the file store is checked again after the browser step

After its Playwright run the shard suite runs the check of one-collection.sh again over the whole run, under `timeout 120`: no write of the suite grew storage, and the one collection is still the store's only one.
It runs after a failed run as after a green one, after the leg's record is kept, since a write that grew storage is what a failed upload row then needs said by name; a failed check fails the leg.

## Why every job that runs the suite builds contracts first

Playwright loads `packages/dispatch/e2e/playwright.config.ts` before it runs anything of the suite's own, and that config imports `e2e/api.ts`, which imports `@legion/contracts`.
Playwright's runner is Node, which takes that package's `default` export condition, `dist/`, which is gitignored, so a checkout that has never built it dies while the config loads, with `Cannot find module @legion/contracts/dist/index.js`.
No hook of the suite can be early enough: `globalSetup` runs after the config has loaded.
A workstation gets the build from `bun run e2e`, which carries `build:contracts`; a browser target gets it from `.github/scripts/dispatch-browser-target.sh`, and `dispatch-browser-nightly.yaml`'s re-record job from a step of its own.
Each runs `build:dispatch`, the contracts entries Dispatch imports and no other (`packages/dispatch/e2e/__tests__/contracts-build-entries.test.ts` holds that list to every contracts subpath the dashboard and the proof editor import).

## The shard job's shell rule, its measured steps and its budget

The shard and alone legs ran in a job with a `container:` of the browser image until their targets took the image over.
What held there still decides where a job of these workflows runs: a `container:` job's `run:` steps run under `sh -e`, and a process in the container reaches no Docker daemon, so a job that starts a container, as the harness's Postgres image provider does, or runs `go` through the harness, runs on the runner.
`dispatch-browser-nightly.yaml`'s re-record job runs on the runner for those two reasons, and its budget is the rule of #the-suite-its-full-lane-and-the-budget-rule-every-job-follows.
A browser target that needs the image runs it from its own command (#what-a-browser-target-runs), so no job of `ci.yaml` or of `dispatch-browser.yaml` runs in a container.

## Why the multiprocess leg fetches main's history and the release tags

The two-builds rows of the multiprocess leg serve B the previous release's dashboard, and where that pair lacks a witness either way they walk the release tags for a retention pair (`packages/dispatch/e2e/tools/retention-pair.ts`), which reads `origin/main`, the `legion-envoy-v*` tags and the history that joins them to HEAD.
The checkout takes one commit, so `.github/scripts/dispatch-browser-multiprocess-suite.sh` first runs `.github/scripts/fetch-main-history.sh`, which fetches main and the release tags with their history but no file contents, three attempts of 30 s each.
The repository is public, so the fetch needs no token.
The walk's result depends on the tags as well as on the target's inputs, so a release tagged after a cached pass is read only when the target runs again; a pair with witnesses both ways builds and reads nothing of it.

## The report of a run's browser targets

`//packages/dispatch:e2e_report_merge` is the report: `.github/workflows/ci.yaml#browser-report` and the merge job of `dispatch-browser.yaml` run it with `bazel run`, over the directories they downloaded the run's results into.
`.github/scripts/dispatch-browser-report.sh` takes the newest attempt of each target's blob report (#why-only-the-newest-attempt-of-each-leg-is-merged), merges them with `playwright merge-reports` into an HTML report, a JSON report and the list reporter's lines, reads the flake rate and the row durations (#what-reading-four-measures-and-which-rows-it-reads) into the step summary and the log, and fails where the merged report holds a failed row.
A failed row failed its target too, so the report gates nothing the targets do not; `ci-ok` judges the shard and browser jobs.
The verdict's case of one failed full-lane leg on a merge group, in `.github/scripts/ci-ok-report.test.sh`, lets `browser-report` succeed, so that a report failure cannot mask a verdict that ignores the failed leg.
Where no target's blob report is there, it says so and ends.
Only a shard or alone target keeps one there; the embedder, ask-card, multiprocess and visual targets keep none where the report reads.
The target holds the pinned Bun and `@bun_deps`' install, which the script places in the checkout through `//bazel/tools:with_tools` before the merge, so the job installs no tool.
The merges run Playwright through that Bun, `bun x playwright merge-reports`, because the target declares the `bun` tool and no second executable.
`browser-report` uploads the merged report as `browser-report-<attempt>`, and the nightly's merge job as `dispatch-browser-report-<attempt>`.
Each uploads `report.json` and `report-html` of one directory, and actions/upload-artifact roots a zip of several paths at their common directory, so `report.json` is at the root of either zip: the nightly's of run 47811622603 holds it there, beside `report-html/`.
`packages/dispatch/e2e/tools/shard-weights.ts` reads main's row times from both names: it finds each upload step by its id, `merged-report`, and reads the artifact name the step gives on a run's first attempt, the nightly's with the `job` input `dispatch-browser-nightly.yaml` passes, so a renamed artifact is read where it is renamed, and a step it cannot find or a name it cannot read stops it, naming the file and the step.

Readings one and three of the merge job left with it.
They read the run's jobs through the API to name the legs that owed a blob and the legs that failed with no failed row, and in a run the cache decides a leg is a target, which owes nothing when it is served.

## Why every leg's blob report is downloaded without merge-multiple, and the two layouts it lands in

The report reads the results artifacts whole: `browser-report` downloads `bazel-results-shard-*` and `bazel-results-browser-*`, every shard's results and the browser jobs', and the nightly's merge job downloads `<job>-kept-*`.
For packed results, the report validates each invocation through `bazel-cache ran` and reads the target association from its manifest.
The nightly's kept-log directories still identify their targets by path.
No `merge-multiple`, so when more than one artifact matches, each is extracted into a directory named for it, and the report reads each attempt from that name: a run's artifact list holds every attempt's artifacts, and two attempts of one entry hold the same inner paths.

When exactly one artifact matches, the action extracts it into `path` itself, with no directory named for it: v8.0.1's src/download-artifact.ts, at the pinned 3e5f45b2, writes into `path` when `merge-multiple` is set or when `artifacts.length === 1`.
With one artifact, one job entry at one attempt, there are no attempts to choose between; for packed results, the invocation's manifest still identifies each target.

## Why only the newest attempt of each leg is merged

A re-run of a run's failed jobs uploads its results under the next attempt's number, and an entry the re-run did not run keeps the attempt that ran it, which is what `.github/scripts/ci-ok-report.sh` does with the jobs' ci-ok reports.
Merged over each other, two attempts of one leg gave a report of whichever was copied last: driven with real Playwright 1.64.1 blobs, one copy order gave `{"expected":2,"unexpected":0,"flaky":0}` and the other `{"expected":0,"unexpected":1,"flaky":0}`, so a green re-run could be published red, or a red one green.
Two attempts of one target are alternatives, not separate results, so a superseded failed attempt is never retained beside the attempt that replaced it.
So the report takes, for each target within each run, the blob report of the highest attempt, prints the attempt it took and the ones it passed over, and fails on two directories of one target at one attempt rather than choosing.
For a replacement family, it then selects each target's newest complete source, the highest run id that holds its blob report, for the published report.
Only the newest complete attempt of that target in each passed-over run joins the separate older report; that run's superseded attempts are not judged.
Pinned Playwright 1.64.1 keeps each blob's testcase objects separate in that merge, so a failed row from any retained older source fails the step even beside another source's passing row.

## Why the merge job runs on arm64

arm64, for the reason .github/ci-notes/ci.md#why-changes-pr-title-cancel-started-and-ci-ok-run-on-arm64 gives (INFRA-4222).
The report runs `playwright merge-reports`, which starts no browser, and two scripts over jq, with the Bun Bazel fetched for the runner's machine.
At busy hours the x64 pool held the 35-second merge job for about 35 minutes (run 44126172228 on 2026-11-17), and it holds every browser run's report.

## What reading four measures, and which rows it reads

Reading four: what a row of each layer costs, as a row count, a median and a 95th percentile.
The two classes are the `stub` and `stub-phone` projects' rows and every other row.
It reads the merged report's passing results alone, as the per-test budget in `e2e/playwright.config.ts` is: a failed row's duration is the time it took to fail or to reach its timeout, which says nothing about what the row costs, and a skipped row's is not a run at all.
A retried row contributes each attempt it passed, which is one.

## The nightly full lane

`dispatch-browser-nightly.yaml` calls `.github/workflows/dispatch-browser.yaml` on main alone, with the full lane under the job id `dispatch-browser`, which keeps its artifact names those the readers of main's reports read.
Unlike an ordinary pull request's push, which holds back the full lane and the embedder preview, it requests every full-lane target.
It runs those targets as `ci.yaml`'s full runs do, with the flags of their configurations in `.github/ci/configurations.json`:

- `legs`, on arm64, which derives both matrices from the configuration file, sharing the planner's browser-kind order (#where-the-leg-count-is-written-and-how-it-was-chosen).

- `shard`, one leg on ubuntu-24.04 for each target `legs` lists, each running its `e2e_<lane>_shard_<n>` target with the `x86-64-browser-full` configuration's flags (`.github/scripts/dispatch-browser-run-legs.sh`), and uploading the target's test logs as `<job>-kept-shard-<n>-<attempt>`.

- `browser`, one leg for each browser configuration `legs` lists, currently `browser-alone`, `browser-multiprocess`, `browser-embedder` and `browser-visual`, in that order, each running its configuration's targets.

- `merge`, on arm64, which runs the report over every leg's kept test logs (#the-report-of-a-runs-browser-targets) and uploads it.

Its jobs read no remote cache (the cache's reader identity admits `ci.yaml`'s runs alone), so every target runs, as a nightly of the full lane should.
A scheduled run is held to no bar (`.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip`).
The leg jobs' 60 minutes and the merge job's 15 are bounds on a cold build of the binaries and the dashboard and a leg's rows.
The `legs` job keeps its five-minute bound for its sparse checkout, Go setup and matrix preparation.
Its complete cold duration on the hosted ARM runner must be measured; a local helper run does not measure that job.
A red night fails the run, which notifies the person who last edited its cron; the run posts no check, since no job of it reports ci-ok.
