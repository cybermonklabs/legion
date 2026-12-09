# Notes for the CI router

The derivations and the history of the CI router, `.github/workflows/ci.yaml`, and of how its `changes` job plans the required targets for each run into shard, browser and lint jobs.
Each `# why:` line of ci.yaml names the notes section (in this file, or in .github/ci-notes/ci-caches.md) that holds the derivation or the record its step, its job or its key rests on.
In ci.yaml a comment block of at most two lines stays where it is, beside the step or key it is about, until ci.yaml stands at the byte limit `.github/scripts/check-workflow-files.sh#LIMIT`:
then a derivation of two lines moves here too, as that check's refusal says, and its place keeps a `# why:` line.
A value's own arithmetic stays, and so does a comment inside a `run:` body, which is shell and stays with its command.
In the text moved here, "this file" and "this workflow" refer to `.github/workflows/ci.yaml`, where every one of these comments first stood.
A block moved with a line of its own that names where it stood, such as "On the `changes` job's checkout step:", stood beside that job, step or key, and its "this job", "this step", "above" and "below" read from there.

## What the changes job does: the image copy and the shard plan

`changes` is the run's first job, on arm64, and every shard, browser and lint job needs it.
It copies every row of `.github/ci-images.yaml` that ghcr.io/cybermonklabs/legion/ci does not hold, and every tool asset of `.github/ci-tools.yaml` (#what-the-changes-job-copies-and-why-the-order-is-the-point).
A fork's run skips the copy, since GitHub gives it no `packages: write`.
Then it runs `bazel run //tools/bazelci/cmd/bazel-shards -- plan` over `.github/ci/configurations.json`, with up to 5 x86-64 and 4 arm64 numbered shard entries plus the two dedicated arm64 release entries, and writes `$RUNNER_TEMP/shard-plan.json` and its label files.
Its `.github/actions/setup-bazel` step passes `restore-go-caches: 'false'`: neither the planner nor the cache helpers read host-Go caches, since Bazel builds them with rules_go and the plan runs Bazel's queries.
So the job restores no go-modules entry.
It still restores the repository caches and Bun's install cache, which the plan's queries can read when they fetch `@bun_deps`, and puts the Go SDK on PATH as every job that builds does (.github/ci-notes/ci-caches.md#the-bazel-input-fills).

The configuration file holds one configuration for each distinct set of flags: its runner architecture, its job (shard, browser or lint), its command (`test`, or `build` for targets that only compile), its startup flags and flags, and the target patterns of the units it was made from.
The package doc of `tools/bazelci/cmd/bazel-shards` says what each field is.
`tools/bazelci/configurations` is the one reader and schema for both `bazel-shards` and `bazel-tags`.
Its `Read` errors contain a `*configurations.Refusal`, available through `errors.As` even when wrapped.
The refusal gives the reason `Kind`, input `Path`, `Configuration` name, and relevant `Field` and `Value`; `PatternSet` identifies a set by its `from` value.
For test-timeout refusals, `DeadlineSeconds` gives the shard job's timeout converted to seconds.
These fields are the error API; `Error()` and the commands' `%v` output keep the same diagnostic text.
`plan` places ordinary shard configurations over their architecture's numbered entries by cold seconds, longest first (#the-plan-places-each-shard-label-by-its-cold-seconds), and keeps a shard configuration with `entry` whole in that named entry.
Each browser configuration goes whole to its browser job, and the lint configurations to the lint job.
No step reads what the change touched.
Merge groups, dispatches of main and schedules request every required target, while an ordinary pull request's push omits the sixteen held-back slow suites and the embedder preview whatever labels it carries, and no pull request's own run, an approved one's included, requests the worker image's targets (#a-pull-request-holds-back-the-slow-suites-and-a-request-at-its-head-runs-one).
A request names one source job and plans that job's targets alone, a held-back suite's or the worker image's among them (#requesting-a-held-back-suite-at-a-pull-requests-head).
`--event-name` and `--event-path` carry only that membership policy; each requested target keeps its configuration's flags, tagged filter and environment in every event, so its cache key does not change with the policy.
On a pull request's run, a step right after the checkout reads whether another run of the pull request at its head does or did this run's work, and when one does, every later step, the copy and the plan among them, skips (#the-same-head-read-and-the-skip-run).
The base script runs first, and its answer reaches the plan as `--base` (#the-commit-a-change-is-measured-against).
The changes job also classifies the move-registry check as `merged-range` for a merge group, for a validated replacement of a merge group's unit and for a dispatch of main, and `head` for every other run, and passes that normalized value as `--registry-mode`.
Only the registry check's dedicated configuration forwards REGISTRY_MODE and REGISTRY_HEAD_SHA, so this classification changes no other target's key.
A dispatch's `two-builds-previous` reaches the plan as the flag of the same name (#a-dispatch-that-names-a-previous-build).

The `envoy-go-build/services` pattern set of `x86-64-build` builds cmd/dispatch and cmd/listener, plus internal/cipher/wake, internal/dispatch/envoy, internal/testnats/cmd/refillrig and loadtest/listenerclient.
The listenerwire clients test type-checks the latter four with the host `go list -deps -export`;
a Bazel build checks they compile but writes no export data into the host Go build cache, so the test builds any export data that cache lacks itself.
The same build configuration compiles `//tools/bazelci/cmd/bazel-capture`, whose package has no tests;
the existing `//tools/...` test patterns hold the uploader, sweep, replay and recorder tests.
The capture workspaces under tools/bazelci/testdata stay fixtures, excluded from outer Bazel traversal by `.bazelignore` and from Gazelle by the root BUILD file.

`changes` uploads the plan and its label files as the artifact `shard-plan`, kept 30 days, which every job of the plan downloads, and writes each matrix's entries, each the plan's entry less its groups (`entry`, `architecture`, `runs_on`, and `restores` where a group's configuration declares one), as its outputs `shard`, `browser` and `lint`.

The same JSON envelope includes versioned `dispatch_admission` metadata for release readers.
It records the full configured compatibility suite, the tests of each pattern set of `.github/ci/configurations.json` that declares `"dispatch_admission": true` (the four sets from `dispatch-two-builds/`), including labels held back from a pull request.
The plan reads that field alone, so a set's source job decides nothing of the evidence.
It does not add a target to the run or select work from changed paths.

The planner queries Bazel's source-file dependency closure and `buildfiles()` for those labels.
The root module definition and lock join that query because they define the closure's external repositories, rather than appearing as `deps()` edges.
The resulting repository paths are the input reach for a release reader's unchanged-input rule, not a maintained path list.

These plans always record the effective `two_builds_previous`, either the dispatch override or the checkout's previous-build pin.
The existing plan artifact transports all this metadata without a new job, step or artifact.
The strict plan readers in `bazel-shards` and `bazel-replay` accept it.
Older plans remain readable.

A plan records which tests need proof, not a passing verdict.
A release reader must match each required configuration and label to the plan's actual groups and their label files.
It then reads those invocations' native BEP and manifests from `bazel-results-<job>-<attempt>`.
The manifest binds the run, head, attempt, job and invocation.
The native command options bind the configured flags and tagged filter.

Completed targets, test results and summaries must agree on Bazel's configuration id and show a complete pass.
Bazel's cached `PASSED` results count.
Whole-run success or a requested label alone does not prove that the compatibility suite passed.

The plan prints the time each query took and their sum.
The earlier 49-configuration plan took 156 s on two shared CPUs, 2 to 5 s per query, with the registry's varying inputs confined to its own query.
The step keeps its 15-minute bound.
The job's 35 minutes hold the copy's 25, which the job that made the copy before held for it, and the plan.

### Native smoke and held-port image outputs

The `smoke_image` and `heldport_image` labels remain required image tests and members of the same eight fetch exceptions.
Each now owns a `NativeImageArchive` build action with two declared files, `<name>.tar` and `<name>.identity.json`.
The Docker exporter writes a loadable `manifest.json` beside an OCI layout, and the identity file records its single manifest digest and config digest.
The test checks that these describe the same untagged image.
The action uses a private docker-container builder with the existing BuildKit pin from `.github/workflows/browser-image.yaml`, then removes that builder and its private files.
It needs this driver because the Docker driver does not support exporting the OCI-layout archive consumed by the held-port build.
The image rule normalizes host-Go tags to one private fixed value and disables the race flag: the recipes compile their own Go, and an image shared by smoke and Pulumi must use the same action/output paths in each consumer's configuration.
All four configured targets keep their x86-64 runner placement and their existing recipe and runtime checks.
The image actions retain the original 1,200-second smoke and 900-second held-port bounds.
All four configurations pass `--action_env=LEGION_RUNNER_TOOLS`, so the moved Docker build action, like each test, is keyed on the runner tools' recorded versions.

| Producer | Declared outputs | Actual consumers |
| --- | --- | --- |
| `//packages/envoy:smoke_image` | `smoke_image.tar`, `smoke_image.identity.json` | `smoke_test` loads the archive once on its runner; `heldport_image` extracts it and gives BuildKit an OCI-layout context pinned by its manifest digest. |
| `//packages/envoy/infra/host/heldportwrapper:heldport_image` | `heldport_image.tar`, `heldport_image.identity.json` | `host_test` under `pulumilive` loads it once on its runner before the healthy-listener/restart, adoption and seed tests. |

The test references use `legion-native-image:sha256-<complete config digest>`, tagged only from that loaded config ID, never a shared mutable `:ci` tag.
The release and manual callers retain their explicitly supplied prebuilt-image variables.
The ordinary `arm64-race-1800` host tests neither depend on nor load an x86-64 image.
The browser, merge-window and worker image targets are unchanged.

These archives are build-action outputs, not test logs.
They therefore follow the existing full-scope collector/uploader contract: a merge-group run or the registered scratch-branch dispatch can publish their action entries and CAS blobs, while a pull-request run's test-only scope cannot seed them.
`--remote_download_minimal` still materializes an archive when a local consumer action or test needs it.
CI must retain the producer entries and their complete blob closure and check the existing uploader bounds, including 2 GiB per blob and 20 GiB per run; source inspection establishes neither actual archive sizes nor successful publication.

A clean-runner proof must execute all three smoke tests and the three image-consuming Pulumi tests, not merely serve their test results.
The two proof arms retain the native execution logs showing executed and cache-served `NativeImageArchive` actions, respectively.
Change `--repo_env=LEGION_FETCH_FORCE_ID=<proof arm>` to force the consumers through their existing fetch markers while leaving the two exception producers' action keys and cache reads unchanged.
Use a fresh runner and empty Docker daemon for each actual consumer, including the held-port build; retain the downloaded archive/identity bytes, their digests, Docker load output and the Pulumi/container results.
The registered CI round owns those Docker and Pulumi executions.

## Native PostgreSQL image candidates

`//:pgvector_textsearch_image_amd64` runs in the existing `x86-64-home` configuration and `//:pgvector_textsearch_image_arm64` in `arm64`.
Their pattern sets come from `pgvector-textsearch-image`, which is neither a held-back suite nor a full-runs-only set.
Ordinary pull requests and merge groups therefore request both candidates without adding runner jobs or shard entries.
Each target keeps the moderate 300-second timeout and passes its explicit native platform to the shared `.github/scripts/browser-image.sh` helper.
The targets also declare Linux and their respective CPU constraints.
Their inputs include the complete `.github/pgvector-textsearch` context, `ci-image-build.yaml`, the helper and `ci_images.py`.
The helper reads that image's registered workflow, BuildKit pin, recipe hash and label, then builds and loads the candidate without publication or layer-cache imports or exports.
The Dockerfile compiles the pinned pg_textsearch source and checks the installed version, module, sample preload, actual startup, `SHOW shared_preload_libraries`, available version and `CREATE EXTENSION`.
Those PostgreSQL checks run inside the build; the separate loaded-browser probe remains browser-only.
The main-only `pgvector-textsearch-publish.yaml` publisher is not this pre-merge check.

Both candidates are runtime fetchers listed without exceptions in `bazel/fetch/targets.json`.
`step_test` gives each its own fetch-force marker.
Each architecture's real Bookworm inputs are pinned in `.github/pgvector-textsearch/packages-<architecture>.lock.json`.
Each lock has an empty runtime list, 63 compiler-transaction packages, the exact server-development archive and the pinned source tarball.
`deb_archives` retains the original archives and fetches only a lock matching `host_machine`.
The candidate's architecture-specific tool supplies that archive directory, the shared Go preparer and the required pinned PGDG key.
The helper runs `browser-inputs stage` to verify and dereference these runfiles before Docker starts.
The existing publisher runs the same executable's `prepare` mode before its build step.
The reusable workflow refuses every entry except `push` or `workflow_dispatch` at exactly `refs/heads/main`.
Its first preparation step checks the event and ref before checkout, and every job checks out `github.sha`, never a pull-request head.
A refused entry fails preparation, so the dependent build cannot push and publication and attestation cannot run.
Both routes pass the real-file directory as the named context `pgvector_textsearch_inputs`.
The Dockerfile verifies SHA-256 checksums and installs original compiler archives with maintainer scripts enabled.
Apt has no upstream sources or package indexes, and every Docker `RUN` uses `--network=none`.
There is no Apt update, Git fetch or curl download inside the build.
The server-development archive must match the base's `PG_VERSION`.
It is extracted, not installed, and `with_llvm=no` uses its server headers without an LLVM dependency.
The source commit, base digest, BuildKit pin, runtime checks, publication permissions and existing build and job bounds stay unchanged.
The launcher's Noble packages do not replace this Bookworm source build.

The recipe hash includes both locks through the complete context, its native platforms, build workflow, preparation Go sources, module and PGDG key row.
The publisher's path filters cover those preparation inputs.
The changed recipe does not change the existing output pin.
Rule 10 reads the registered recipe label on both `linux/amd64` and `linux/arm64`.
A row passes when both labels match this tree's recipe.
As for the browser, a recipe edit may instead retain only its single valid base digest while main publishes.
The check hashes the base's recipe with that commit's own hash rule and the image's registered build workflow, including historical preparation inputs.
This allowance requires readable, nonempty labels on both platforms, a readable base and a recipe hash that differs from the base's.
Missing, invalid or duplicate base pins, unchanged recipes, unreadable or missing platform labels and replacement or rollback digests refuse a stale pin.
Retaining a base digest proves no new build or publication and does not replace either native candidate's full build and startup checks.
After main publishes, an independent trusted pin update records the new digest.
Until then, every requested package check with no recipe delta refuses the stale pin.

The packages.postgresql entry in `bazel/deb/packages.lock.json` declares the separate launcher tool closure.
Each architecture includes `postgresql-18-pg-textsearch` version `1.5.1-3.pgdg24.04+2` from the PGDG archive.
The existing `@postgresql` repository extracts it beside the server and pgvector and includes its files in every PostgreSQL executable's runfiles.
`TOOLS["postgresql"]`, `PGBIN`, the wrappers and the real `legion-testpg` preload and extension checks remain unchanged.

## The plan places each shard label by its cold seconds

`plan --cold-seconds .github/ci/cold-seconds.tsv` reads the cold Bazel seconds of each (configuration, label): the seconds the label adds to its entry's Bazel commands in a run that reads no cache.
It places each architecture's shard labels over that architecture's entries longest processing time first: it takes the (configuration, label) items by their seconds, the most first, then by label, then by configuration, and gives each to the entry with the fewest seconds so far, the lowest-numbered one where several tie.
A label with no row costs its configuration's median row, or its architecture's where the configuration has none, and the plan prints how many labels have no row.
It prints each entry's predicted cold Bazel seconds, its labels' seconds summed, in its log and, through `--summary "$GITHUB_STEP_SUMMARY"`, in the changes job's summary.
The plan file holds none of these seconds, since `tools/bazelci/cmd/bazel-replay` reads it with no unknown field allowed.
The configurations, the manual rule, the browser and lint entries, the label files and the counts are as before.
The package doc of `tools/bazelci/cmd/bazel-shards` gives the file's shape and what the plan refuses in it.

The contiguous split it replaces gave each entry one stretch of the sorted labels, whatever they cost.
In run 47736009707, which read no cache (#7520's head `4e46160e`), `shard (arm64-3)` was cancelled at 65.00 minutes and `shard (x86-64-4)` at 60.78, past the 60 minutes of a shard job (#the-shard-browser-and-lint-jobs-run-the-plans-entries), while `shard (x86-64-3)` took 18.15 and `shard (arm64-1)` 13.95.
Longest processing time first keeps the largest entry within 4/3 - 1/(3m) of the best placement over m entries (Graham's bound), and `tools/bazelci/cmd/bazel-shards/plan_test.go#TestPlaceIsWithinTheLPTBound` holds the plan to it.

The file was read from recorded runs alone, with no run started for it: the job logs of run 47736009707, and #6877's runs 47738906071 and 47651077500 for what that run did not time.
That run's `shard-plan` artifact is gone, so its labels were rebuilt from the configurations and BUILD files at `4e46160e`: 835 (configuration, label) pairs, whose count in each configuration and each entry, and whose groups in each entry, are the ones the run's `changes` log printed.
Each configuration group of a job is one Bazel command, and its `Elapsed time` is the group's cold seconds:

- A group's Elapsed time is shared over its labels in proportion to their test seconds, the `in <s>s` of each test summary row.
  A build group's labels, which have no row, and a row of 0.0 s each take an equal share, the Elapsed time over the number of labels sharing it, and the rest goes by test seconds.

- A label with no time in run 47736009707 (its job's log is gone, or its group failed analysis) takes its #6877 test seconds times its configuration's ratio.

- A FAILED or TIMEOUT row of run 47736009707 with a passing #6877 time takes that passing time times its configuration's ratio, and leaves its group's Elapsed time to the group's other rows; one with no passing time keeps its own row.

- A configuration's ratio is the Elapsed times of its groups in run 47736009707 that kept every label's own row, over those groups' test seconds, where those test seconds reach 60; else its architecture's, pooled the same way over every such group of the architecture's configurations.
  Below 60 test seconds a command's own few seconds outweigh its tests: arm64-timeout-600's two groups ran 0.3 test seconds in 10.8 s of Elapsed time, a ratio of 36.
  Three configurations that needed a ratio had their own: arm64-envoy 0.973 (172.8 s over 177.7 s), arm64-timeout-360 1.068 (112.1 over 105.0) and x86-64-timeout-600 0.469 (111.6 over 238.0).
  The others took their architecture's: x86-64 0.798 (8,903.3 over 11,161.0) and arm64 0.720 (2,146.7 over 2,980.7).

- A label with no time in either run has no row.

That gave 819 rows: 377 shares of a group's Elapsed time by test seconds, 17 equal shares of the three `x86-64-build` groups, 392 #6877 times of labels the run did not time, and 33 passing #6877 times of rows that failed in the run.
Six of those labels are gone since: `//.github/scripts:check_workflow_secrets`, `//bazel:bazel_select_test` (11.7 s, with the path-filter selector), and the four airlock targets that the formal models' targets replaced (`proxyrules_airlock_test`, `proxyrules_fuzz_test`, `airlock_model` and `airlock-lean_steps`, 99.8 s in all), so their rows are gone.
The five formal-models targets take the times of the steps they replace in main's run 47727114855 (#7284's formal-models jobs): `airlock_ci_test` 157.0 s, the one target of `arm64-formal-models-airlock`, and of `arm64-formal-models` `fixture_ci_test` 17.0, `fixture_sim_test` 3.0 and `validate_test` 1.0, the step times' resolution; `formal-models_steps`, of `arm64-formal-models` too, takes 0.4, the median of the other 48 steps targets' rows.
At that point the file held 818 rows, and the arm64 labels cost 66.9 s more than in the prediction below, which was read before the formal models became targets and the selector test left: about 13 s more on each of five arm64 entries.
The 16 labels with no time in either run cost their configuration's median: eight of the `arm64` group that failed analysis in `shard (arm64-1)`, which #6877's head did not define (`//.github/actions/setup-bazel:remote_cache_test`, `//.github/ci/jobs:proof_sdk_offline_test`, `//.github/ci/jobs:tool_fallback_arm_test`, `//.github/scripts:check_workflow_secrets_test`, gone since with the checker, `//.github/scripts:dispatch_browser_report_test`, `//.github/scripts:dispatch_browser_target_test`, `//bazel/bun:tool_row_test`, `//bazel/dispatch:source_digest_mismatch_test`), `//packages/envoy/infra:provider_schema_test` of arm64-race-1800, also new since #6877, and seven of arm64-envoy that no #6877 summary read lists (`proxyrulestest_test`, `backends_listing_test` and `secretstoretest_test` under `packages/envoy/internal/cipher`; `seed-issue-shape_test`, `githubapptest_test`, `independent_test` and `specgraphtest_test` under `packages/envoy/internal/dispatch`).
Thirteen groups, 1,735.5 s of Elapsed time, gave it to no label: the browser groups of `alone`, `multiprocess` and `visual`, `x86-64-browser-full`, `x86-64-two-builds-browser`, `x86-64-heldport-image`, `x86-64-smoke` and `x86-64-smoke-image`, and arm64-4's `arm64-envoy-stacks` and arm64-1's `arm64-base`, each of whose rows failed and passed in #6877; and the three that failed analysis, arm64-1's `arm64` and `arm64-timeout-900` and arm64-4's `arm64-forced-order`.
A label added later costs its configuration's median until a cold run's logs give it a row, by the same method.
The removed one-target notices loop's historical row is no longer a placement input.
The native builds and notices configurations have no measured rows yet; the planner's unmeasured-label policy still applies.

ci.yaml plans at most five x86-64 and four arm64 numbered shard entries, plus the dedicated arm64 release-builds and release-notices entries: eleven shard entries in total.
At these maxima, a pull-request run gives at most 22 jobs a runner (`changes`, 11 shards, 4 browser, `lint`, `browser-report`, `priority-conflicts`, `changelog-fragments`, `pr-title` and `ci-ok`), and a merge-group run at most 23 (no `changelog-fragments`; `private-names` and `cancel-started`), as each job's `if:` gives.
Cold-seconds weights exclude the cache upload after Bazel, but the job's `timeout-minutes` includes it.
Complete-job proof must include setup, every target and teardown; a placement estimate is not a passing timing result.

## A pull request holds back the slow suites, and a request at its head runs one

An ordinary `pull_request` run requests all configured targets except the held-back sources and each pattern set that declares `"full_runs_only": true`, including the worker image's set.
The configuration file's map `.github/ci/configurations.json#held_back_suites` names the held-back sources by source job, the part before `/` in a pattern set's `from`.
They are the sixteen slow suites `daemon-go`, `dispatch-browser`, `dispatch-memory`, `dispatch-multiprocess`, `dispatch-two-builds`, `envoy-go`, `envoy-go-checks`, `envoy-go-claim-model`, `envoy-go-race`, `envoy-go-race-api`, `envoy-go-race-docs`, `envoy-infra-go`, `envoy-smoke`, `pi-legion`, `step-models-chain` and `test`, and the embedder preview `dispatch-browser-pr`.
The plan of a `pull_request` run leaves out each pattern set of those sources before querying, whatever labels the run's event carries (`tools/bazelci/cmd/bazel-shards/policy.go#readRunPolicy`).
A `lane:` label, `full-ci` and `large-pr` select nothing: a push that carries any of them, in any case, holds back what a push with no label holds back.
Each value of `held_back_suites` is the old lane label suffix of its source, and no label enables it.
The `changes` job's log names each pattern set it held back, with the request that plans it: `<set> (<configuration>) held back on a pull request; a request of <job> at the pull request's head plans it`.
A label that a pattern set of another source requests stays in the plan, once per configuration.
Each pattern set of the four browser configurations comes from `dispatch-browser` or `dispatch-browser-pr`, so the browser matrix of an ordinary pull request is empty, `browser_planned` is false and the run starts no `browser` job.
Its shard and lint matrices are planned as on every other run: at most five x86-64 and four arm64 numbered shard entries, the two dedicated arm64 release entries, and the lint entry.
The target planner uses neither changed paths nor prior workflow verdicts.
Merge groups, a dispatch of exactly `refs/heads/main` and main's scheduled audit request all configured targets.
A trusted approval of a large pull request requests every held-back suite once, at the approved head (#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).
A request of one source job plans that source's pattern sets alone (#requesting-a-held-back-suite-at-a-pull-requests-head), and a formal-models-deep dispatch requests none (#a-dispatch-can-run-the-formal-models-at-deep-depth).

On the `changes` job's step "Plan the required targets for this run into shard, browser and lint jobs":
Event policy changes membership alone; base, mode and job reach the plan as flags (ci-plan.sh).

The worker image's pattern set `worker-image/worker-image` (the image target `//packages/daemon:worker_image` and the step files `//.github/ci/jobs:worker-image_steps`, in the configuration `x86-64-worker-image`) declares `"full_runs_only": true` and is no held-back suite.
The plan of a `pull_request` run leaves out each set that declares the field, whatever the run's labels, and so does a trusted approval.
`tools/bazelci/configurations/configurations.go#Read` refuses the field on a set whose source job is a held-back suite.
Merge groups, a dispatch of main, main's scheduled audit and a local plan with no event request it with every other configured target.
A request of its source job, `worker-image`, plans it too, at a pull request's head as on any other branch, as a request of any source plans that source's sets (`tools/bazelci/cmd/bazel-shards/request_test.go#TestEveryConfiguredSourceRequest`).
.github/ci-notes/ci-job-worker-image.md#why-no-pull-requests-plan-requests-the-images-targets says why.

## Requesting a held-back suite at a pull request's head

A pull request needs a held-back suite's result at its head when a check names the suite, when a test that only that suite runs is the change's proof, and when the change fixes a failure of that suite that took the pull request out of the queue.
Before the approval of a change to `packages/envoy/internal/dispatch/store/migrations/**` or `packages/envoy/internal/pgmigrate/**`, request each suite that the `changes` job's log of the head's run names as held back, one request for each, at the head under test.
No label runs a suite on a push, so a request is how a pull request's head gets that result before its merge group.
The run that a trusted approval of a large pull request starts stays needed work: it plans every held-back suite once, at the approved head (#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).

A request names its source job and four values, and runs on the pull request's head branch:
`gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f job=<job> -f pull-request=<n> -f head-sha=<sha> -f issue=<KEY> -f check=<check id>`.
`<job>` is a source job in its exact case, `<sha>` is the pull request's current head in 40 lower-case hexadecimal characters, `<KEY>` is the Dispatch issue key of the check that needs the result, and `<check id>` is that check's id.
`.github/scripts/ci-request.sh`'s header gives each rule the request step holds a dispatch to, and each refusal.
A refused request runs no work, and its `ci-ok (dispatch)` fails with the reason.
GitHub refuses a request with no run on a branch whose `ci.yaml` does not declare `job`, so merge `main` into such a branch first.

Before a request, read the head and what already stands there:

1. Read the pull request's current head and its branch: `gh pr view <n> --repo cybermonklabs/legion --json headRefOid,headRefName`.

2. Read whether a pass of the job stands at that head.
   A request's entries are `request_<job>_<configuration>_<n>`, which no other source, head or run changes, and their check runs are `shard (<entry>)`, `browser (<entry>)` and `lint (<entry>)`.
   `gh api --paginate "repos/cybermonklabs/legion/commits/<sha>/check-runs?per_page=100" --jq '.check_runs[] | select(.name | startswith("shard (request_<job>_") or startswith("browser (request_<job>_") or startswith("lint (request_<job>_")) | [.name, .status, .conclusion] | @tsv'` lists them.
   A pass stands where the newest check run of each of those names concluded `success`.
   The `_` after the job keeps the entries of `dispatch-browser` apart from those of `dispatch-browser-pr`.

3. Read whether a request of the job at that head still runs, since its entries have no check run until `changes` ends:
   `(set -o pipefail; gh api --paginate "repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=workflow_dispatch&head_sha=<sha>&per_page=100" --jq '{total_count, workflow_runs: [.workflow_runs[] | {id, status, display_title}]}' | jq -s 'if (map(.total_count) | unique | length) == 1 and .[0].total_count < 1000 and ([.[].workflow_runs[].id] | unique | length) == .[0].total_count then [.[].workflow_runs[] | select(.status != "completed" and (.display_title | contains("job=<job> pull-request=")))] else error("the list is not whole") end')` lists them.
   GitHub lists at most 1000 runs for one filtered query, while each page's `total_count` counts them all, so the command takes the list only where its pages agree on a count below 1000 and list that many distinct runs, and fails otherwise rather than answer that no request runs.

4. Request the job only where no pass stands at the head and no request of it runs there.

An accepted request plans only the pattern sets of its source job, with each target's own configuration, flags and cache key.
It starts `changes`, the matrix jobs that hold its entries, `browser-report` where its plan holds a browser entry or a configuration that the database skip reports count, and `ci-ok (dispatch)`; `priority-conflicts` and `pr-title` skip.
Its run's name records the job and the four values: `CI request job=<job> pull-request=<n> head-sha=<sha> issue=<KEY> check=<check id>`.
A request of `dispatch-browser-pr` reports `browser (request_dispatch-browser-pr_browser-embedder_1)`.
A request of `dispatch-browser` reports `shard (request_dispatch-browser_x86-64-browser-full_1)` to `_5`, `browser (request_dispatch-browser_browser-alone_1)`, `browser (request_dispatch-browser_browser-embedder_1)`, `browser (request_dispatch-browser_browser-multiprocess_1)` and `browser (request_dispatch-browser_browser-visual_1)`.
A request runs in a concurrency group of its own run id, `ci-request-<run id>`, so no other dispatch cancels it or takes its place (#what-a-newer-push-cancels-and-what-is-never-cancelled).

## A replacement run of a merge group's lost unit

A `workflow_dispatch` that names `replaces-run` or `attempt`, or sets `reconcile` to true, is the merge queue's replacement run, or one that claims to be.
`.github/scripts/ci-request.sh` hands it to `.github/scripts/ci-replacement.sh` before it tries any other mode, a dispatch of `main` among them, and that script's header says what it accepts.
It accepts only what the queue's verdict dispatches: `github-actions[bot]`, on the group's `refs/heads/gh-readonly-queue/` branch at the group's head, naming the replaced `merge_group` run of `ci.yaml`, whose one `merge-group-work` record it reads, and a unit that run lost.
The unit is `shard:<entry>`, `browser:<entry>` or `lint:<entry>`, a lost entry of a matrix job; `browser-report` or `priority-conflicts`; or `changes`; `pr-title` is never replaced.
`reconcile` is admitted beside `job=browser-report` alone, and such a run is planned as any replacement of a lost `browser-report`.
INFRA-7800's producer writes the record, and until its pull request merges no run uploads one, so every replacement is refused.
A refusal writes `dispatch_mode=refused` and the reason, as a refused request does, so no work job starts and `ci-ok (dispatch)` fails with the reason.

An accepted replacement writes `replaces_run`, `base_sha` and `event_base_sha`.
`base_sha` is the base the group's own `changes` recorded, never one found again, since main moves between the group's run and its replacement.
Only a record whose `changes` was lost before it recorded a base lets a replacement of `changes` take a base of its own, through `.github/scripts/edited-migrations-base.sh`, and the selector writes that choice to `$RUNNER_TEMP/ci-replacement-choice.json` and a notice before any output; the record is never rewritten.
`event_base_sha` is the group's own `merge_group.base_sha`, from the record.
The base step and every base-reading target read `base_sha`, and `priority-conflicts` hands `.github/scripts/priority-conflicts.sh` the replaced run and both bases, so the replacement checks the group's own entry as the group's run did.
The planner replays the replaced run's plan (`--replaces-plan`): a lost matrix entry runs with its name and labels exactly as the group's run had them, with no query; a lost `browser-report` or `priority-conflicts` runs over that plan with no entry; a lost `changes` plans every target.

The run's name is `CI replacement: run <replaces-run>, work <job>, attempt <attempt>, head <sha>`, with `, reconcile` after it where `reconcile` is true, and the work can hold a colon (`shard:x86-64-1`).
In a replacement of every unit but `changes`, `browser-report` reads each entry from the newest complete source among the replaced run and its validated replacements (Decision 36, dispatch://INFRA-7845/comment/e856363b-252f-47ea-8de3-47cea0b87b3c): `.github/scripts/ci-replacement-family.sh` finds those runs by that name and takes one as a source only after it validates the run's own record and head.
It reads the runs list whole through `.github/scripts/gh-runs-list.sh`, which splits a query GitHub's cap of 1000 runs would cut by creation time, and fails the step where the list cannot be read whole, so no older replacement is left out unseen.
A run that has not ended is still a source, and its unfinished invocation is incomplete evidence, never a pass.
A replacement takes the concurrency group of its own run id, as a request does.

## A large pull request runs its slow suites once, at the approved head

`large-pr-label.yaml` labels a same-repository pull request with at least 100 changed files or 10,000 changed lines, and removes the label when it shrinks.
The label is size metadata, not a lane: an ordinary push carrying `large-pr` still holds back the sixteen suites and the embedder preview.
`large-pr-lanes.yaml` runs only for an approval of a non-draft `large-pr` by an OWNER, MEMBER, COLLABORATOR or installed review App (`user.type == 'Bot'`).
Its `lead` job follows the earliest open or passing approval run at that head, or calls `ci.yaml` when none exists.
The called workflow keeps the `pull_request_review` event, which `bazel-shards` validates against the same trust gate before requesting every configured target but the worker image's (#a-pull-request-holds-back-the-slow-suites-and-a-request-at-its-head-runs-one).
The approval caller passes only LEGION_CACHE_BUCKET, LEGION_CACHE_REGION and LEGION_CACHE_READER_ROLE explicitly, with `id-token: write`; it inherits no secrets and passes no writer role.
No ordinary review, untrusted approval or manual approval flag enables that policy.
The independent job named `ci-ok` holds the queue from run creation and concludes as `approval / ci-ok`, or as the earlier run it follows; `.github/scripts/large-pr-lanes.sh` retains the head-specific lead/hold protocol.
The two extra runner jobs, `lead` and the hold, keep an approval run within the 24-job bound.


## The shard, browser and lint jobs run the plan's entries

Each of the three jobs is a matrix over its entries of the plan: at most 5 x86-64 and 4 arm64 numbered shard entries, the dedicated `arm64-release-builds` and `arm64-release-notices` entries, up to four browser entries (`alone`, `multiprocess`, `embedder` and `visual`) and one lint entry.
An entry's runner is the plan's `runs_on`: ubuntu-24.04 for x86-64, ubuntu-24.04-arm for arm64.
Each job checks out, runs `.github/actions/setup-bazel`, downloads the plan, fetches the git objects its entry's groups read, stages the real `bazel-shards` executable through `bazel run --run_under='install -m 0755 --'`, and runs that copy for its entry.
The copy and the collector live in `$RUNNER_TEMP/bazel-ci-bin`, outside the outputs an audit clean removes.
The staging command remains the job's `driver-0000` Bazel invocation, with its native files and UUID.
The checkout is one commit deep, so the step "Fetch the git history this entry's groups read, and read the contract-order stamp their git_reads ask for" reads the entry's groups off the plan and fetches, with no blob and before Bazel runs, what they read:

- for a group whose flags pass `--test_env=CI_BASE_SHA`, the plan's `ci_base_sha`, one commit deep, where the checkout lacks it (#the-commit-a-change-is-measured-against); a plan with no base, or a group marked with its no-base fact, fetches no base, and a base asked for that is no whole commit fails the step;

- for one that runs `bazel/go/contract-order-status.sh` as its workspace status command (`x86-64-stamped`), or whose `git_reads` holds `order` (`x86-64-worker-image`), the checked-out commit's history and main's, which the contract entries' merge order reads (.github/ci-notes/ci-job-daemon-go.md#how-the-merge-order-unit-reads-mains-history).

ci.yaml writes the step once, in the shard job, as the anchor `.github/workflows/ci.yaml#git_history`, and the browser and lint jobs repeat it by its alias.
The step runs `.github/scripts/ci-entry-history.sh`, which calls `.github/scripts/fetch-depth-if-shallow.sh` for a missing base and `scripts/daemon-contract-order.sh --stamp` for the stamp a group's `git_reads` asks for.
`git_reads` is a field a configuration of `.github/ci/configurations.json` declares, holding `order`, `stamp` or both, and the plan copies it into each group of that configuration; `tools/bazelci/configurations/configurations.go#Read` refuses any other value and a value named twice.
The flags and `git_reads` decide every fetch, so a configuration that reads git gets what it reads in whichever job runs it, and the step names no configuration.
The fetch with no blob makes origin the checkout's promisor remote: git fetches a blob a target reads when it reads it, and a test's own fetch from origin takes no blob either.
`//packages/envoy/internal/dispatch/pmdoc/gen:differential` reads the base with `git archive` and fetches nothing itself: in run 47789266992, whose step fetched for the merge order alone, it failed with `fatal: not a tree object` on the base.
The other base-reading checks fetch the base themselves where the checkout lacks it, as in a run outside CI, and in CI find it fetched.
The move registry's test (`arm64-registry`) also fetches the commits from the base to the checked-out commit itself, with `.github/scripts/edited-migrations-base.sh --require-ancestor`, so a base that is no ancestor of that commit fails that test alone.
An entry whose groups' `git_reads` hold `stamp`, as `x86-64-worker-image`'s do, then reads that commit's contract-order stamp, and its run step passes the stamp as LEGION_CONTRACT_ORDER, which only `//packages/daemon:worker_image` inherits (.github/ci-notes/ci-job-worker-image.md#where-the-image-targets-contract-order-stamp-comes-from).
`restores` is a field a shard configuration of `.github/ci/configurations.json` declares, holding `airlock-fuzz`, and the plan copies it, once and sorted, into each shard entry that holds a group of that configuration.
The current consumer is `arm64-formal-models-airlock`, which declares `airlock-fuzz`.
`tools/bazelci/configurations/configurations.go#Read` refuses any other value, a value named twice, and the field on a browser or lint configuration.
The shard job's two fuzz corpus steps, which name the corpus's path and restore it, run only where the field holds `airlock-fuzz`, on the one entry that holds `//tests/models:airlock_ci_test`, the target that reads the corpus, and on no other arm64 entry (.github/ci-notes/ci-caches.md#the-two-fuzz-corpus-families).
None of these steps names a configuration.
`run` runs each configuration group of the entry, one after another, as `bazel <startup flags> <test|build> --config=ci <flags> --target_pattern_file=<label file>`, with CI_BASE_SHA in each command's environment (CI_COMPARISON_KIND=none and no CI_BASE_SHA for a plan with no base, whatever the job's environment holds), after it writes a dispatched previous build into `packages/envoy/scripts/dispatch-previous-build-commit.txt`; its package doc says the rest.
A group whose command fails leaves the others to run, so one entry reports every target it holds, and the job fails at the end naming each failed group.
Each invocation is collected with `bep.Bundle` before the next group runs, after a failure too.
The job uploads two artifacts, `bazel-results-<job>-<attempt>` and `bazel-cache-<job>-<attempt>`, with hidden files: the results artifact is kept 90 days, and the cache artifact 30 days.
Each contains one invocation-token subdirectory per invocation, with the existing single-invocation layout and UUID pairing.
In a run whose upload takes the entries of test actions alone (a pull request's run, the merge bot's staging run of an `automation/merge-bot/*` branch, and any other run of a branch's own code), each invocation's cache directory holds only the entries of the test actions that invocation executed, its tests' own and their `test.xml` generations', and the blobs they name: no build action's entry or output, and nothing an earlier invocation of the job left in the disk cache.
A merge group's run, a push, scheduled or dispatched run of `refs/heads/main`, and a dispatched run of a `refs/heads/scratch/` branch retain the disk cache's full population across the job; a run of a tag named `main` or of a branch `scratch-x` is none of these.
The first collection copies `ac/` and `cas/` whole.
Later collections take each new or SHA-256-changed AC file, each new or size-changed CAS file, and every executed spawn's own entry and complete available blob closure, even where collected earlier.
That closure includes non-inline output files, stdout, stderr, each Tree, its root Directory and the Tree's files, but not the empty blob.
The payloads together retain every file observed at collection and every distinct content of an AC path, including served entries, build entries and blobs no spawn names.
The shared job-local record is `$RUNNER_TEMP/bazel-new.collected.json`, beside the disk cache and outside both artifact roots, so helper, planner, driver, group and report collections use the same record automatically.
It advances only after a completed cache payload.
A missing record gives a whole copy; an unreadable record is a collection error and stays unchanged.
A missing closure blob raises no new collection error: the uploader still checks that invocation's payload or the bucket.
`tools/bazelci/bep/bundle.go#CacheScopeOf` reads which from the job's `GITHUB_EVENT_NAME` and `GITHUB_REF`, for `bazel-shards run` and for each `bazel-cache bundle` step alike, and the results directory is the same in either scope.
The smaller artifact grants nothing: the upload job reads each run's scope from GitHub's record of it and applies it to whatever the artifact holds (.github/ci-notes/cache-upload.md#what-the-upload-writes-in-which-order).
A collection error fails the job but leaves later configuration groups to run.
Results finish before cache output is opened, so a cache collection error leaves validated invocation metadata and reports independently readable.
The uploader's failure-first writes, missing-payload completion states and all archive and extraction bounds are unchanged.
In an audit-mode run (the `schedule` event, or a dispatch whose `audit` input is true), the driver synchronously runs plain `bazel clean` in the same output base before each required-work invocation.
It keeps fetched repositories and toolchain caches and never uses expunge.
After configuration flags it adds `--config=audit`, an empty `--disk_cache=`, `--noremote_accept_cached` and, for tests, `--nocache_test_results`, so an explicit configuration disk cache cannot override the audit.
Each shard entry writes timestamped runner `MemAvailable` and available disk space for the checkout filesystem to live stderr before its groups and every 15 seconds while they run.
The sampler joins before the driver returns; a sampling or live-log write error fails the job.
The lint job runs more steps: the `--runner-worker` case of `.github/scripts/gh-read.test.sh`, which reads the job's start off the real Runner.Worker, and a Bazel test has none among its parents, and on a pull request the quality report's steps (#the-quality-report-in-the-lint-job).
Each job ends with the ci-ok-report step (#ci-oks-classes-are-read-off-each-jobs-if).

`arm64-timeout-900` uses `--jobs=1` to keep its full API test-package archive compilations from overlapping other Bazel actions in the same invocation.
Its startup flag `--host_jvm_args=-Xmx1g` bounds the Bazel JVM heap to one GiB.
These bounds follow the configuration into every shard entry that holds its labels, without changing its target population or `--test_timeout=900`.
They bound action concurrency and JVM heap, not total runner memory.
Runner fit still requires the complete configured work and live memory/disk samples on the ARM runner; source checks and command capture do not measure it.

The shared `.github/actions/setup-bazel` action alone enables unprivileged user namespaces for every shard entry before its configuration groups run.
The shard caller leaves `restore-cache` and `restore-disk-cache` at their `true` defaults, so the action runs its namespace step.
The machine watch needs its own user, mount and PID namespaces and a private tmpfs mount.
The launcher's role-namespace tests need these namespaces too.

Ubuntu 24.04 restricts unprivileged user namespaces through AppArmor, so the action sets `kernel.apparmor_restrict_unprivileged_userns=0` on its disposable GitHub runner.
The `sysctl` command keeps `|| true` because a runner image without that key has no such restriction.
The following `unshare --user --map-root-user --mount --pid --fork --mount-proc true` is the verdict: a failure fails the step.
The tests still fail rather than skip when their namespace prerequisites are refused under `GITHUB_ACTIONS=true`.

Shard and browser jobs end within 60 minutes, the reader role's one-hour session.
The plan places the shard labels by their cold seconds so that a run with no cache ends within it, and says where its prediction does not (#the-plan-places-each-shard-label-by-its-cold-seconds).
Each shard configuration states a `--test_timeout`, each of whose values is under the shard job's `timeout-minutes` in the supplied workflow, converted to seconds, so Bazel's own deadline ends a hung test, and names it, before the runner cancels the job.
`bazel-shards plan` reads that bound from the file `--workflow` names and refuses a shard configuration that states no timeout or has a value at or above the bound (`tools/bazelci/configurations/configurations.go#Read`); the browser and lint configurations are not held to it.
arm64-race-3000 gives the API's race tests 3000 seconds, about twice the 1,517.6 s that the longest of them, api_test, took in #6877's run 47738906071, and arm64-race-docs and arm64-memory give 1800, against 555.9 s for docs_test and 356.8 s for dispatch_test in that run (dispatch://INFRA-7803/comment/54d5d73e-10ca-4264-8d73-75b3c85300e5).
The shard configurations that stated none take `--test_timeout=60,300,900,1800`: Bazel's own 60, 300 and 900 seconds for a short, moderate and long test, and 1800 for an eternal one, against 1,017 s for the longest test the cold-seconds file records of them, e2e_full_shard_5 of x86-64-browser-full (dispatch://INFRA-7803/comment/081ac675-0c1a-49e1-aea1-94faf39a33cc).
The one exception is x86-64-worker-image, whose image build has no passing time on record in this layout: it takes `--test_timeout=60,300,900,1200`, 2.1 times the longest "Build and push" step of the 20 newest successful runs of worker-image.yaml on main, 566 s in run 41058486970 (then 491 s in run 41783484645 and 460 s in run 42082057976), and 2.0 times the longest of release.yaml's 20 newest successful calls of it, 589 s in run 47712476578.
Lint has a 30-minute job limit, including the quality report, which ends three minutes before that limit.
The `arm64-release-builds` and `arm64-release-notices` configurations each declare an `entry` of the same name and run `bazel build` outside lint.
The plan keeps each configuration whole in its dedicated shard entry, after the numbered entries of its architecture, without changing ordinary labels' placement.
Configurations may share a dedicated entry only on the same architecture; browser and lint configurations cannot declare `entry`, and numbered shard names are reserved.
The builds entry queries the existing command packages for the exact target tag `release-cross-build`.
Only the generated native binaries carry that tag; normal binaries and tests under the wildcards are excluded.
Gazelle's command graph supplies Legion's four platforms, the Darwin cipher client's two platforms, and every infra command's four platforms, including a new command.
The notices entry builds the separate `//bazel/go:release_notices` root, which requests independent notices actions for the archives in the release target lists, each with its own declared file and the host checker `//tools:go_licenses`.
A test configuration would wrap these selections in `tests()` and silently omit their build actions.
It does not compile the Linux listener or cipher pair again: those families need notices only here.
The source and output mapping is in .github/ci-notes/ci-caches.md, under Native Go release builds and notices.
No release action reads a restored host Go build cache, and no job restores the retired go-notices family.
Complete cold-job timing remains unproven.

The git objects an entry's configuration groups read and the depth-1 checkout lacks are read off the plan's groups and fetched with no blob before Bazel runs: the plan's ci_base_sha, one commit deep, for a group whose flags pass --test_env=CI_BASE_SHA; HEAD's history and main's, which the contract entries' merge order reads, for one whose workspace status command is bazel/go/contract-order-status.sh or that holds x86-64-worker-image, fetched as worker-image.yaml's contract_order step fetches it.
Where the entry holds x86-64-worker-image, the step then reads the checked-out commit's stamp, as that step reads it.

On the env: of the shard job's step "Run this entry's configuration groups", at LEGION_E2E_DAEMON_LOG and LEGION_E2E_STEP_MODELS_EVIDENCE:
Paths under the runner's temporary directory, the same string on every runner of an architecture; the runner context is a step's, not a job's env.

## What the lint job runs

The lint job's entry is the lint configurations of `.github/ci/configurations.json`, both on arm64: the configuration named `lint`, and the one named `lint-base`.
Each check that was a step of the lint job before, the public private-name scan of the packed Claude Code plugin, and the census of the Dispatch web package's guides and scripts, a step of the dispatch-ui job before, is a target there, tagged manual so that a wildcard run of another configuration leaves it out, and holds as data every file it reads: the whole tree (`//:tree`) where it walks the tree or asks git for every tracked file, and then reads the checkout outside the sandbox; else the files it names, in a copy of them.
So the remote cache serves a check's result only for the files it read, and in an audit-mode run the lint job runs every check again and compares, as the shards do.

| Target | The step it was |
| --- | --- |
| `//:gazelle_diff` | Check every Go package's BUILD.bazel is the one Gazelle writes |
| `//bazel:test_inventory` | Check every test file is in a Bazel test target |
| `//.github/scripts:ci_bazel_jobs_test` | the inventory cases against the Bazel graph (every configuration's patterns and targets, the reads of the targets that read more than they name, the tree aggregates, the lock and pin inputs, the Go name lists) |
| `//.github/scripts:check_image_trigger_paths` | Check image triggers cover every image input |
| `//.github/scripts:check_bun_version`, `:check_playwright_version`, `:check_bun_workspace_manifests`, `:check_zod_version`, `:check_gh_version`, `:check_gitleaks_version` | the Bun, Playwright, zod, gh and gitleaks version checks |
| `//.github/scripts:check_azure_cli_lock_test` | Check the Azure CLI lock pins requirements.in's versions and records its compile command (#why-the-azure-cli-lock-check-reads-two-files) |
| `//.github/scripts:check_ci_images_tree`, `:check_ci_tools`, `:check_action_pins` | the image rows, the tool rows and the action pins, every buildx step's `cleanup: false` among them (#why-every-buildx-step-skips-the-builders-teardown) |
| `//.github/scripts:check_plugin_names`, `:check_kept_for_one_release`, `:check_fireevent_reasons`, `:check_readers_place` | the plugin names, the things kept for one release, the fireEvent reasons and the reader's place |
| `//.github/scripts:check_release_credentials`, `:release_push_fold_orphans` | the release workflows' credentials and the changelog fragments' packages |
| `//.github/scripts:gofmt_check` | Check the Go daemon's formatting |
| `//.github/scripts:check_legion_release_paths` | the legion release's version paths |
| `//.github/scripts:quality_class_check` | Check every tracked path has a quality class |
| `//.github/scripts:check_private_names_public` | the public private-name scan, the lint job's second job before |
| `//packages/claude-envoy:check_private_names_public` | the public private-name scan of the Claude Code plugin's built dist/ and legion/, the claude-envoy job's private-names job before, which scanned them in the packed tarball |
| `//packages/dispatch:census_names`, `:check_editor_imports` | the names census and the editor import rule of the Dispatch web package |
| `//packages/dispatch:census_guidance_scripts` | the census groups `guidance` and `scripts` of the Dispatch web package (`bun run census:structure --group guidance --group scripts`), the dispatch-ui job's "Check the web package's guides and scripts" before |
| `//.github/scripts:ci_citations_test`, `:ci_citations_check`, `:bun_lock_check`, `:biome_tree_check`, `:image_build_inputs_check`, `//scripts/e2e/lib:bun_test_nats_image`, `:bun_test_worker_tar` | the steps that ran `bazel test` already |
| `//.github/scripts:dispatch_envoy_boundary` (`lint-base`) | Dispatch reaches Envoy through public packages |
| `//.github/scripts:check_daemon_api_contract`, `:shellcheck_check` (`lint-base`) | the daemon API contract, and ShellCheck over the shell files the change adds or edits |

`lint-base` holds the checks that read the base commit, the three above and `//packages/dispatch:check_clones` (the dispatch-ui job's clone ratchet), and passes `--test_env=CI_BASE_SHA`, so only their keys follow the base (#the-commit-a-change-is-measured-against); the job's fetch step fetches the base before Bazel runs (#the-shard-browser-and-lint-jobs-run-the-plans-entries), and each check fetches it from origin itself, one commit deep and without blobs, where the checkout lacks it, but for the boundary target's mode script, which reads it on a pull request as the checked-out commit's first parent and fetches that commit two deep (#dispatch-reaches-envoy-through-public-packages).
The step that found main's commit under a merge group left with it: CI_BASE_SHA is that base now.
`//bazel:test_inventory` and `//.github/scripts:ci_bazel_jobs_test` ask Bazel about the tree, and the Bazel that runs them holds its server until they end: each asks through `bazel/sh/nested-bazel.sh`, a second server with an output base of its own, which reads the runner's `~/.bazelrc` and setup-bazel's caches, since the targets inherit HOME, BAZELISK_HOME, BAZELISK_VERIFY_SHA256 and BUN_INSTALL_CACHE_DIR.
ShellCheck is the `shellcheck` rows' `ci_tool`, and the Go of the Go checks the Go SDK Bazel fetched, so no step installs either (#where-a-jobs-tools-come-from-and-the-steps-that-became-targets).
`//.github/scripts:check_azure_cli_lock_test` is no manual target: it is the check's harness, whose first case runs the check over the files it reads, and the arm64 configuration's `test/test` subtracts it from `//.github/scripts:all`, as it subtracts `:ci_citations_test`, so the lint job alone runs it.
gh-read.test.sh's case that reads the job's start off this job's own Runner.Worker holds only on a step's own shell: a Bazel test is a child of the Bazel server, not of the step that runs bazel, so no Runner.Worker is among its parents.
Its target passes over that case, and the lint job's step "Read the job's start off the real Runner.Worker" runs it alone.

## Why the Azure CLI lock check reads two files

`.github/scripts/check-azure-cli-lock.sh` holds `packages/daemon/docker/azure-cli/requirements.txt`, the lock the worker image installs azure-cli from, to `packages/daemon/docker/azure-cli/requirements.in` beside it.
The lock must pin each requirement at the version requirements.in names, and its header must record the compile command that requirements.in's comment gives.
The image installs the lock with `--require-hashes`, which proves that the image installs what the lock names, not that the lock matches requirements.in.
A pin raised in requirements.in with no new lock would still build the old azure-cli, and the hash check alone does not detect that mismatch.

The check compares the pins and the compile command that the two files already hold, as text, and reads no other file.
It resolves nothing from PyPI and starts no uv, pip or other program.
The check refuses the ways the two files drift apart: a pin edited in one file and not in the other, a requirement the lock does not pin, and a lock written by another compile command.
It does not resolve the lock's transitive dependencies again, as the compile command would.
Whether the lock is still what the compile command would write today is settled when a bump runs the command again.

The two commands are compared with each run of whitespace read as one space.
uv indents the command it records in the lock's header with spaces of its own (`#    uv pip compile`), and requirements.in's comment indents it with others.

The check was a step of the lint job, which ran it on every change.
Its target now is its harness's, `//.github/scripts:check_azure_cli_lock_test` (`.github/scripts/check-azure-cli-lock.test.sh`), in the `lint` configuration: the harness's first case runs the check over the two files as they stand, and its other cases hold each refusal.
The plan requests it in every run that requests the lint configuration's targets, and its inputs are the check, the harness and the two files, so the remote cache serves its result to a change that touches none of them, and a change to either file runs it again.
The harness runs the check with every proxy and package index pointed at a closed port and with stand-ins for uv, pip, pip3, curl and wget first on `PATH`: none of them is called.

## Why every buildx step skips the builder's teardown

`.github/scripts/check-action-pins.sh`, the lint configuration's `//.github/scripts:check_action_pins`, holds every `docker/setup-buildx-action` step of the repository to `cleanup: false` under `with:`; the browser image's, the worker image's and the Envoy release's buildx steps carry it today, and their `# why:` lines point here.
With the default, `cleanup: true`, the action's Post step removes the builder it made (`docker buildx rm`) once every other step of the job has run.
Every job of this repository runs on a GitHub-hosted runner, which GitHub discards when the job ends, so that teardown spends time on a machine GitHub deletes.
With `cleanup: false` the builder goes with the runner.
The worker image's build measured the teardown: [job 145770431233 of run 47550988866](https://github.com/cybermonklabs/legion/actions/runs/47550988866/job/145770431233), a dispatched build on `ubuntu-24.04` with the default, spent 57 s in it, its Post step's `docker buildx rm` running from 18:10:20.68Z to 18:11:18.05Z.
The check holds every buildx step, so a new image build does not bring the teardown back.

The action reads the input with `core.getBooleanInput('cleanup')` ([its source at the pinned commit](https://github.com/docker/setup-buildx-action/blob/f87e5991a6d7451dcb8d9637bfbc97413f497069/src/context.ts)).
The check uses YAML 1.2 boolean literals.
The Actions runner's [YAML reader](https://github.com/actions/runner/blob/59540b3eb0fc69115cf94026fb3e68786b49af02/src/Sdk/DTPipelines/Pipelines/ObjectTemplating/YamlObjectReader.cs) also resolves plain scalars with that schema.
`getBooleanInput` accepts the strings `false`, `False` and `FALSE`, with surrounding whitespace trimmed.
The check accepts those quoted strings and their plain YAML 1.2 boolean forms.
It refuses missing `cleanup`, which takes the action's default `true`, and all other values.
In particular, `no` and `off` must not become accepted false values through PyYAML's YAML 1.1 resolver.

A refusal in a workflow names the job.
A step anchored in one job (`&name`) runs again in each job that aliases it (`*name`), so the check reads it once in each.
`.github/workflows/release-envoy-listener.yaml` runs its one builder step so, in the Envoy image's job and again in the merge-window image's job.

## The services every shard job starts

Every shard job starts the Postgres service on port 5432, on `.github/scripts/postgres-service-settings.sh --command`'s command line and read back by its step, a second Postgres on port 5433 that preloads `pg_stat_statements` (#why-every-shard-job-starts-a-second-postgres), and the NATS service on port 4222, the copy of nats:2.15.1, on the command line `--jetstream`.
The image's default configuration does not enable JetStream.
The service passes `--jetstream` to the image's nats-server entrypoint, so `command:` holds flags, not an executable name.
A shard holds labels of every configuration of its architecture, so it starts every service a test of any of them reaches.
The job's `env:` sets each Postgres address to a fixed string: LEGION_TEST_PG_DSN, DISPATCH_TEST_DATABASE_URL, BROKER_TEST_DATABASE_URL, LEGION_E2E_PG_DSN and DATABASE_URL name the 5432 service.
Only the `x86-64` and `x86-64-pi-legion` configurations name the NATS service, each with the same fixed flag `--test_env=LEGION_TEST_NATS_URL=nats://127.0.0.1:4222`, as `arm64-pg-stat` names the 5433 Postgres.
They hold the targets of the pi-envoy and pi-legion jobs, which set this client URL alone, and no daemon Go target.
The pi-legion targets have a configuration of their own because the two Bun suites conflict on one server.
pi-envoy's `card-delivery-omp.test.ts` calls `deleteRelayCapturingStreams` (`packages/pi-shared/test/omp-harness.ts`), which deletes each stream that captures a relay subject and fails if a second list still finds one.
pi-legion's `controller-start-omp.test.ts` adds such streams on purpose, and one of its cases makes a stream again while that delete runs.
In one configuration, Bazel can run both targets at the same time against the one service, so a pi-legion stream can fail a pi-envoy case.
`bazel-shards run` runs the configurations of one entry one after another, and each entry is a job with services of its own.
So the two targets never use one server at the same time, as under their old jobs, which each had a NATS server of their own.
The job's `env:` sets no NATS address, so a test of any other configuration sees neither LEGION_TEST_NATS_URL nor LEGION_TEST_NATS_MONITOR_URL, although `.bazelrc`'s ci configuration forwards both names.
The daemon's Go tests need this: `packages/daemon/internal/testnats` fails a test that sees one of the two without the other, and with neither set each test binary starts NATS servers of its own.
The daemon-go and envoy-go jobs that the shard replaced set neither name, so their tests ran on servers of their own too.
Setting LEGION_TEST_NATS_MONITOR_URL as well is no fix.
With both names set, every daemon test binary uses the one service and empties it for each test.
`packages/daemon/internal/testnats` allows that for one test binary at a time (`go test -p 1`), and a shard runs many daemon test targets at once.
The browser targets' own values, the Postgres image of the legs that start one among them, are fixed `--test_env` values of their configurations (.github/ci-notes/dispatch-browser.md#the-values-a-browser-target-reads-fixed-in-its-configuration).
Each value is the same string in every run of an architecture, so a variable that `.bazelrc`'s ci configuration or a configuration's bare `--test_env` passes keeps each target's key.
The worker image's contract-order stamp varies with the commit: the job's run step passes it, and only //packages/daemon:worker_image inherits it.
Until INFRA-8065's `bazel/go/services-kept.txt` lands, a shard starts these services as the jobs it replaced did; the pull request that lands second of the two makes each shard start the services its labels' lines name (dispatch://INFRA-8065/comment/8717c57c-62a0-4487-b199-e79922c61adc).

## The browser-report job

`browser-report` needs `shard` and `browser`, merges the blob reports of the browser targets that ran, and then runs the two database skip reports (#the-database-skip-reports).
A target writes its blob report under its test outputs, which its bundle preserves with its target association.
`browser-report` downloads every shard's results once (`bazel-results-shard-*`) and the browser jobs' (`bazel-results-browser-*`), and runs `bazel run //packages/dispatch:e2e_report_merge` over them.
That target takes the newest attempt of each target's blob report, merges them, reads two readings, the flake rate and the row durations, and fails on a failed row (.github/ci-notes/dispatch-browser.md#the-report-of-a-runs-browser-targets); the job uploads the merged report as `browser-report-<attempt>` and installs no tool, since the target holds the pinned Bun and `@bun_deps`' install.
A target the cache served brings its kept outputs only where its served result does, so a run whose every browser target was served with none has nothing to merge, and the job says so and succeeds.
A failed row failed its target too, so the merge gates nothing the targets do not; ci-ok judges the shard and browser jobs themselves.
It runs on arm64 for the reason the merge job does (.github/ci-notes/dispatch-browser.md#why-the-merge-job-runs-on-arm64).
Its 10 minutes hold Bazel's setup, the two downloads of results and the merge, which the replay of the issue's first runs measures; the merge job it replaced held 5 with Bun's own install.
The shard plan's download, a replacement's download of the replaced run's plan and read of its family, and the skip reports' count run within the same 10 minutes, and no run has measured them yet.

## The database skip reports

After the browser report, `browser-report` runs the two database skip reports that the envoy-go and envoy-go-race-api jobs ran before the shard plan, named `broker` and `dispatch-api` now.
Their steps run where the job was not cancelled, so a failed browser row hides neither report, and neither report hides the browser report.
The reports read the shards' results and the shard plan that the job downloaded before the merge, and the job runs `bazel run //tools/bazelci/cmd/bazel-shards -- report-skips` over them; the package doc of that command says the rest.

Each report makes go test -json events of its logs with `go tool test2json` and hands them to `database-skips.sh --report`, the one counter; no test runs again.
So an unexpected skip, an `EXPECTED_SKIPS` line whose test no log holds, and a counted package with test files whose tests all skipped fail the job, as they failed the old reports.
Each report reads the logs of the configuration whose `database_skips` names it in `.github/ci/configurations.json`, so `report-skips` names no configuration or unit: `arm64-envoy` declares `"database_skips": "broker"`, and `arm64-race-3000` declares `"database_skips": "dispatch-api"`.
`tools/bazelci/configurations/configurations.go#Read` refuses a report it does not know, a report on a browser or lint configuration, whose results no shard job collects, and one report on two configurations; a report that no configuration names fails.
The broker report reads its configuration's logs in `internal/cipher` and every package under it, `cmd/cipherd` and `internal/holdrecord`, and hands the counter each such package.
The dispatch-api report reads its configuration's logs in `internal/dispatch/api`, and hands the counter that package whole.
Each line a report prints names the report and its configuration, as `broker (arm64-envoy)`; no step or check reads those lines, and the counter's `database_skips=` line is the counter's own.
Each report reads every shard entry that holds a group of its configuration: the plan splits a configuration's labels over the entries, and a package's `EXPECTED_SKIPS` lines must find their tests across all of them.
The two reports stay apart, as the old ones were.

The producer's `shard-owed.sh skip-item` and `skips` modes read their counted configurations from every nonempty `database_skips` field in that same metadata.
A failed metadata read or a read with no counted member fails those modes; `rows` does not read skip metadata.
The `skips` mode calls the reporter with the native step's plan, configuration and workflow inputs and the actual `GITHUB_EVENT_NAME`.
On `workflow_dispatch` it forwards the normalized `DISPATCH_MODE` and `REQUESTED_JOB` when set.
When `$RUNNER_TEMP/family/sources` exists, it forwards `$RUNNER_TEMP/replaced/shard-plan.json` as `--replaces-plan`, `REPLACES_RUN` as `--replaces-run` and each sources-file line as one `--source`, under the native step's same condition.
The two skip producer modes are not yet wired into `ci.yaml`; the native `browser-report` step still owns the counts.

Of each shard job, a report reads the newest attempt's artifact alone.
With several matching artifacts, the download gives each a directory named `bazel-results-<job>-<attempt>`.
With one matching artifact, the download extracts it into its path directly.
The report then reads its job and attempt from the invocation manifests, whose origins must agree on the repository, run, job and attempt.
It binds each log to the invocation the shard job collected for its group, whose origin must name the plan's head, that job, that attempt and that configuration.
A test the cache served keeps its `test.log` there and is counted.
A report counts nothing where a group of its configuration did not pass, since the shard job's failure is the verdict, as the old reports ran only after their legs passed.
A failure of an x86-64 entry or of another configuration does not stop a report.
A configuration with no group in the plan is a held-back suite only where `.github/ci/configurations.json` holds back each of its pattern sets, and its report then passes.
A planned group whose artifact or invocation is missing, or that the reader refuses, fails its report, and never reads as `database_skips=NONE`.

The reports run the go of the Go SDK Bazel fetched, which the binary holds in its data and puts first on the counter's PATH, and the runner's jq, which `LEGION_RUNNER_TOOLS` fingerprints; no step installs either.
The `bazel run` of the reports is an invocation of its own, collected at once as `skips-0000` into the job's one results and cache pair.

## The router: every check a pull request or the merge queue runs

The router starts these jobs subject to the plan's membership policy, and no target is selected by what the change touched:

| Job | Jobs started | Runner | What it does |
| --- | --- | --- | --- |
| `changes` | 1 | arm64 | the image copy and the shard plan (#what-the-changes-job-does-the-image-copy-and-the-shard-plan) |
| `shard` | at most 11 | the entry's | five x86-64 and four arm64 numbered entries, plus two dedicated arm64 release entries (#the-shard-browser-and-lint-jobs-run-the-plans-entries) |
| `browser` | 0 to 4, and 0 on an ordinary pull request | x86-64 | the plan's browser entries |
| `lint` | 1 | arm64 | the plan's lint entry and the Runner.Worker case |
| `browser-report` | 1 | arm64 | the merged browser report and the two database skip reports (#the-browser-report-job, #the-database-skip-reports) |
| `priority-conflicts` | 1 | arm64 | #why-a-change-that-conflicts-with-a-priority-pull-request-fails |
| `pr-title` | 1 | arm64 | #the-pr-title-job-what-it-checks-and-why-it-posts-nothing |
| `changelog-fragments` | 1, on a pull request | arm64 | #the-jobs-outside-ci-oks-accounting |
| `private-names` | 1, on a merge group | arm64 | #the-private-names-job-on-a-merge-group |
| `cancel-started` | 1, on a merge group | arm64 | #the-merge-queues-cancel-act-mains-queue-builds-each-group-on-top |
| `formal-models-deep` | on a `formal-models-deep` dispatch alone: `formal-models`, then one `formal-models-legs` job for each model | arm64 | the formal models at deep depth (#a-dispatch-can-run-the-formal-models-at-deep-depth) |
| `ci-ok` | 1 | arm64 | the verdict (#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router) |

So a pull request's run gives a runner to at most 22 jobs and a merge group's to at most 23, within the 24 of R9 of dispatch://INFRA-7803/spec, which counts a job that GitHub gave a runner; `formal-models-deep` runs in neither.
Run 47789266992, a pull request's run with one browser entry, gave a runner to 19.
`ci-ok` fails when `changes` did not succeed, when a job the plan started did not succeed, and when a job the plan did not start ran (#the-jobs-that-run-on-every-change).
Main's ruleset requires ci-ok and pr-title, and private-names once an administrator adds it after .github/workflows/private-names.yaml reports it;
this file posts private-names on a merge group alone, and runs that job on the daily run under the name `private-names (schedule)` (#the-private-names-job-on-a-merge-group).
ci-ok is the `ci-ok` job at the end of this file, which needs every job of it but itself and those CI_OK_EXEMPT names, and fails when .github/scripts/ci-ok.sh's verdict over their results is failure, so the verdict rides on that job's own check run
— a job's check run is in its run's own check suite, where a check run posted with POST /repos/.../check-runs joins the Actions App's first suite at that commit, which is another workflow's as often as not (.github/scripts/post-check-run.sh's header holds the measurement).
Every job but `changes` and those CI_OK_EXEMPT names still ends with the ci-ok-report step (.github/actions/ci-ok-report), which posts a failing ci-ok at once when that job's own result decides a merge-group run of the queue's front group, so the queue drops a doomed group at the first failure rather than at the end of the run;
a group behind the front posts nothing early, since the queue cannot drop it before the groups in front of it end (.github/scripts/ci-ok-report.sh's header says what that costs), and the ci-ok job holds a failing verdict of such a group until the group is the front (.github/scripts/ci-ok-hold.sh), so the queue builds nothing on a failed entry;
on every other run but a skip run and a dispatch off main the ci-ok job's last step then sets each ci-ok check run that a ci-ok-report step posted on the head to its own conclusion, so one verdict stands at the end of every attempt.
pr-title, another check that ruleset requires, is the `pr-title` job at the end of this file, in the same shape and for the same reason:
it runs check-pr-text.sh on a pull request that is not a draft and on the merge queue's group, the two events this workflow runs that carry a pull request's text, and its own check run is the report, so it posts nothing.
An edit of the title or the body, the event this workflow does not run on, gets that same check as a job's own check run too:
from private-names.yaml's edit job for a pull request into main, and from pr-title.yaml, whose header says why it runs on nothing else, for a stacked one.
The docs site's build on a push to main, and its GitHub Pages deploy, are docs-pages.yaml's, a workflow of its own with no `on.push.paths` filter so the site builds on each push to main.

What a workflow file of this repository holds, and where its longer shell bodies and prose go
instead, is the rule .github/ci-notes/README.md writes down.

A new test or check joins the run as a Bazel target in the `BUILD.bazel` beside its code that a pattern of a configuration of `.github/ci/configurations.json` matches, and no workflow changes for it.
A target that needs flags no configuration has gets a configuration of its own: its architecture, its job, its command, its flags and its patterns.
A flag is a fixed string, the same in every run, so a target has one key in each kind of run; `bazel-shards plan` refuses a flag that takes its value from the workflow (`${{ ... }}`).
`bazel/test-inventory.sh` holds every test file to a Bazel test target.
check-workflow-files.sh (rules 12 to 19 in `.github/scripts/ci_workflow_rules.py`) refuses a job whose `if:` tests an output of `changes` but in the same-head skip term, the replacement marker term or, on the five jobs the plan starts, its own start gate (#ci-oks-classes-are-read-off-each-jobs-if), and holds the report step to every job, the ci-ok job's `needs:` to every job of the file but the exempt ones, and the re-run term to every job but `ci-ok` and `pr-title`: each of those two is named for a check main's ruleset requires, where a skip is a passing required check, so each refuses such an attempt in a step of its own instead.

Caches: no step of this workflow saves an Actions cache entry.
Its jobs restore `setup-bazel`'s families: `bazel-repository` (the repository and repository contents caches), `go-modules` and `bun-cache`, which `.github/workflows/ci-caches.yaml` fills on a push to main (.github/ci-notes/ci-caches.md#the-bazel-caches).
`changes`, whose planner and cache helpers read no host-Go caches, restores no `go-modules` entry (#what-the-changes-job-does-the-image-copy-and-the-shard-plan).
No job of this workflow restores the retired `go-notices` family, which no workflow fills, and a `go-modules` miss restores nothing in its place (.github/ci-notes/ci-caches.md#the-go-module-cache).
The one other restore is the shard job's, of the airlock's fuzz corpus, which the deep legs of ci-job-formal-models.yaml save, on the shard entry whose restores name `airlock-fuzz` (.github/ci-notes/ci-caches.md#the-two-fuzz-corpus-families).
The other Go families that ci-caches.yaml fills, go-envoy and go-envoy-test, serve the release and results workflows and the nightly's re-record job, which restore them, and no job of this workflow.
A build or test result comes from the remote cache (#the-remote-cache-each-bazel-job-reads).

Runners: a job of this workflow runs on ubuntu-24.04-arm unless it needs an x86_64 machine, and runs on ubuntu-24.04 then.
The two pools queue apart, and both queue.
On 2026-11-16 a job of this repository waited 456 s for an ubuntu-24.04 runner at the median and 678 s at the 90th percentile, and the jobs every run waits on twice (`changes` at the start, and `ci-ok` after the last job ends) paid that x86_64 wait both times.
On the run that first moved jobs here (run 44069656523, 2026-11-17), the 24 arm64 jobs waited 217 s at the median and 542 s at most, the 19 x86_64 ones 890 s and 1428 s:
an arm64 job that starts with twenty others still waits for its turn, but the gating jobs started in 7 to 23 s (`lint` 7 s, `ci-ok` 14 s, `changes` 17 s, `pr-title` 23 s).
A configuration's architecture is the runner of the job it was made from, each kept on ubuntu-24.04 for a reason of its machine:
a tool with no arm64 row in .github/ci-tools.yaml, the pinned Oh My Pi build, whose release ships linux-x64 alone, a browser, an image of this repository built for linux/amd64, or the release's own listener archives, which only an x86_64 runner builds with Go's default cgo.
The browser jobs run on x86-64, since the browser targets run Playwright's browsers and the image built for linux/amd64.

## Why the router runs on these events and no others

No `paths:`: every change starts this workflow, and run policy alone holds back the sixteen slow suites and the embedder preview on ordinary pull requests and leaves the worker image's targets out of every pull request's plan.
No `branches:` on pull_request: a pull request on any base is tested.
No `edited`: a title or body edit starts no run (private-names.yaml and pr-title.yaml check those).
`ready_for_review` is there because pr-title runs when a draft is marked ready: a draft's run runs the work at its head, but its pr-title skips (the draft term of its `if:`), so with no push after the draft the head would get no pr-title until the next push (Decision 47, dispatch://INFRA-7843/comment/578a72bf-b3e8-40de-a723-ec9942427ee0).
Marking the draft ready changes no input of the draft's run, so the run it starts is a same-head run: it starts no work job, runs pr-title, and its ci-ok takes the draft run's verdict (#the-same-head-read-and-the-skip-run).
No `closed`: tests-closed.yaml cancels a closed pull request's run (.github/ci-notes/ci.md#what-a-newer-push-cancels-and-what-is-never-cancelled).
merge_group runs the router on the merge queue's commit of each queued group, the entries ahead of it included, and ci-ok reports there, so the required checks pass on the merged tree before anything lands;
a target whose inputs a pull request's run already passed is served from the remote cache there.
No `push`: the queue tests every change on the tree it lands as, so a run on a push to main would only test that tree again, and .github/workflows/ci-caches.yaml fills the caches on that push instead.
workflow_dispatch is the bypass check's (.github/workflows/main-bypass-check.yaml):
it starts a run at main's tip when a commit reached main without a passing merge-group ci-ok, naming in `migration-base` the commit main pointed at before the push.
A dispatch of any other ref is a request of the one source job its `job` input names (#requesting-a-held-back-suite-at-a-pull-requests-head), the release comparison, a replacement (#a-replacement-run-of-a-merge-groups-lost-unit) or a deep run of the formal models, each on that ref's own tree, and it reports under names of its own (.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own).
release-envoy-listener.yaml's release_publish dispatches it at each legion-envoy-v* tag it pushes, naming the release before that one as the two-build tests' previous build (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build).
`schedule` starts one run a day at main's tip in the daily audit mode (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), and a dispatch whose `audit` input is true runs in that mode too.
`large-pr-lanes.yaml` calls this file at a trusted approval of a large pull request, preserving its `pull_request_review` event and requesting every configured target but the worker image's (#a-pull-request-holds-back-the-slow-suites-and-a-request-at-its-head-runs-one).
This file's inputs remain dispatch inputs: `migration-base`, `two-builds-previous`, `audit`, `formal-models-deep` and `formal-models-models`, and a request's and a replacement's `job`, `pull-request`, `head-sha`, `issue`, `check`, `replaces-run`, `attempt` and `reconcile`.
`formal-models-deep` and `formal-models-models` select the separate deep-model run and its models (#a-dispatch-can-run-the-formal-models-at-deep-depth).

## The daily run: every job a merge group can run, at main's tip

The `schedule` trigger starts this workflow once a day.
GitHub starts a scheduled run on the latest commit of the default branch, main, with main's copy of this file:
a schedule starts from the default branch alone (GitHub's "Events that trigger workflows", `schedule`), so a change to the trigger, or to what a scheduled run selects, takes effect once it is on main, and no pull request's run shows it.
The trigger is this file's: the deployment reads the scheduled runs by workflow file and event.

What it runs, and why.
The scheduled run audits every configuration group.
`.bazelrc`'s audit configuration disables remote and disk result reads and cached test results.
`bazel-shards run --audit` also clears same-job action state with a synchronous clean before each group and applies final disabling options after configuration flags.
The output base and execution paths stay the same, so the input keys remain comparable.
A test whose cached pass rests on an input its key does not hold therefore runs again within a day of the change that broke it.
A dispatch whose `audit` input is true runs the same mode on its ref.
After their invocations, every shard, browser and lint entry runs `bazel-cache daily` against its results root, including after a failed group or collection.
This comparison does not depend on whether setup-bazel enabled the remote reader.
Of the job's own steps, the daily step alone holds the bucket and region secrets and setup-bazel's three credential outputs in its `env:`, as setup-bazel's reader start holds the same values in its own, and the reader role reaches no daily step (#the-remote-cache-each-bazel-job-reads).
ci.yaml writes that step once, in the shard job, as the anchor `.github/workflows/ci.yaml#daily_comparison`, and the browser and lint jobs repeat it by its alias.
An unavailable cache must fail the audit:
the daily command's existing required-identifier, credential and bucket-read failures remain failures, not skipped comparisons.
Daily evidence must include the requested/configured completions, summaries, full run/shard/retry result population and corresponding executed spawns, plus BuildFinished and the stream's last message.
One surviving shard or configuration cannot supply another's missing verdict.
`NO_STATUS`, `FAILED_TO_BUILD` and `TOOL_HALTED_BEFORE_TESTING` are missing daily verdicts, even when the cache holds a failure.
Partial streams remain readable for the uploader, which conservatively records known failures before any pass.
What it does not run: cancel-started, which cancels the runs of the groups the queue replaced, while a scheduled run replaces none.

Its hour, 16:37 UTC, and the reading it rests on: 2,564 merge-group runs of ci.yaml were created in one week before this trigger was added (`gh api
repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=merge_group&created=…`, one query per half day, since the API returns at most 1,000 runs for a query).
Per UTC hour of creation: 00 126, 01 76, 02 86, 03 60, 04 100, 05 124, 06 115, 07 140, 08 161, 09 162, 10 124, 11 136, 12 171, 13 111, 14 83, 15 68, 16 61, 17 102, 18 111, 19 78, 20 98, 21 105, 22 94, 23 72.
Hour 03 has one run fewer, but lies between dispatch-browser-nightly.yaml's full lane and e2e.yaml's nightly;
hour 16 is clear of every other schedule of the repository.
A dispatch of main, which runs every job, took 45 min (run 46386407029), 56 min (46239011106) and 117 min (44273912999), so a run started at 16:37 ends well before any other schedule starts.
Minute 37 is off the hour: GitHub's documentation of `schedule` says "High load times include the start of every hour" (https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#schedule).

Its group.
The workflow's group of a scheduled run is `ci-schedule-<run id>`, and its cancel-in-progress is false, so no run cancels it and it cancels none (#what-a-newer-push-cancels-and-what-is-never-cancelled).
Keyed on github.sha, a scheduled run would be the group of the bypass check's dispatch of main at the same commit, and GitHub cancels a pending run of a group when another is queued in it, whatever cancel-in-progress says (GitHub's "Control the concurrency of workflows and jobs":
"When a new job or workflow run is queued, any existing pending job or workflow run in the same group is canceled").
It is keyed on the run id, not the commit, because main can stay at one commit for a day and a re-run of an older scheduled run keeps that run's id, so no two scheduled runs share a group either.
No run of another event can have such a group:
a pull request keys on its number and its head, a merge group on a commit, a dispatch that names `job`, `replaces-run` or `attempt`, sets `reconcile` or runs the formal models deep on its own run id, any other dispatch of main on a commit, and any other dispatch of another ref on that ref.

The browser image pin is a separate cause of failure: the daily run can fail after a new recipe merges and before the reviewed pin update merges.
See [the browser image publication and pin procedure](browser-image-publish.md#why-only-main-publishes-the-browser-image).

Its verdict, on main's tip.
The changes job's ref step reads refs/heads/main on a scheduled run, so ref_is_main is true, the ci-ok job is named `ci-ok`, and its step "Set every other ci-ok on this head to this job's conclusion" runs, exactly as on the bypass check's dispatch of main (#why-every-other-ci-ok-on-this-head-is-set-to-this-jobs-conclusion):
the verdict stands on main's tip, which is no pull request's head.
pr-title checks nothing on a scheduled run, which carries no pull request:
find-pr-payload.sh, which reads one for a merge group alone, would hand check-pr-text.sh the schedule's own payload, and that script would fail on it.
So the job is named `pr-title (schedule)`, which no ruleset reads:
a pr-title that checks nothing never carries the plain name (#why-a-dispatched-run-off-main-reports-under-names-of-its-own).
Rule 16 of check-workflow-files.sh (`.github/scripts/ci_workflow_rules.py#dispatch_name`) holds that name.

private-names (#the-private-names-job-on-a-merge-group) runs on a scheduled run too, over main's tip, and is named `private-names (schedule)` there, which no ruleset reads:
the plain name, a check main's ruleset requires, stays off every run a merge group did not start, as pr-title's `(schedule)` name keeps the plain pr-title off a scheduled run.
What the job runs on that run is main's own:
a schedule runs main's copy of this file over main's tip, so no pull request changes it, and the job holds no list (PRIVATE_NAME_PUBLIC_ONLY=yes) and `contents: read` alone.
check-workflow-files.sh rule 16 holds its name and its `if:` (`.github/scripts/workflow_paths.py#merge_group_check_name` and `.github/scripts/workflow_paths.py#MERGE_GROUP_CHECK_JOB_IF`).

A scheduled run uploads each job's build events, execution logs and test logs as
`bazel-results-<job>-<attempt>` and `bazel-cache-<job>-<attempt>` (#the-shard-browser-and-lint-jobs-run-the-plans-entries),
and its shard plan as `shard-plan`, which say what each job ran.

## A dispatch that names a previous build

release-envoy-listener.yaml's release_publish dispatches this workflow at each legion-envoy-v* tag it pushes, with `two-builds-previous` naming the release before that one.
The run is the release comparison: `.github/scripts/ci-request.sh` admits a dispatch off main that names `two-builds-previous` and no `job`, and its plan holds only the pattern sets of `dispatch-two-builds` and `lint`, at the tag.
Its `changes` checkout takes main's history and the release tags (`fetch-depth: 0`), which `bazel-shards plan --two-builds-previous` reads: the plan refuses a name that is no commit of the checkout, a commit outside the history of the checked-out commit and one older than legion-envoy-v30.11.0, the oldest either two-build test can run as the earlier side, then downloads GitHub's archive of the commit once and writes the commit and the archive's SHA-256 into the plan.
Without an override, a plan with `dispatch_admission` records the commit and digest of the checkout's previous-build pin instead.
Each job writes the effective pin into its checkout's `packages/envoy/scripts/dispatch-previous-build-commit.txt` before Bazel runs.
The previous build's key follows that pin, and every other target keeps the tag's own key.
Only the release comparison reads it: a dispatch of exactly `refs/heads/main` does not read it, and the request step refuses a dispatch that names it beside `job`; its concurrency group adds the input (#what-a-newer-push-cancels-and-what-is-never-cancelled).

On the `changes` job's checkout step:
One commit deep: the base script below fetches only the history its answer needs.

## A dispatch can run the formal models at deep depth

Off `main`, a deep run is a request of `formal-models`: dispatch `ci.yaml` on a branch with `job=formal-models` and `formal-models-deep=true`.
On an open pull request's head branch or at its head commit, every request rule in `.github/scripts/ci-request.sh` applies, including the four values `pull-request`, `head-sha`, `issue` and `check`.
The run name includes the job and those values.
Set `formal-models-models` to space-separated model IDs, or leave it empty for every model.
The deep job passes that string unchanged to the called workflow's `models` input.
The request step refuses a deep dispatch off main with no `job`, another `job`, `two-builds-previous`, a tag, or an invalid request identity, with the reason.
An ordinary `job=formal-models` request without the deep input selects only the source's ci-depth pattern sets in `arm64-formal-models`, not the deep job (#the-formal-models-and-the-code-they-cover).

On exactly `refs/heads/main`, the deep dispatch keeps its deep-only work and the supplied ancillary jobs: changes, priority-conflicts, pr-title and ci-ok.
The request step writes mode `deep` without a requested job; an off-main deep request writes the same mode with requested job `formal-models` and skips priority-conflicts and pr-title.
`bazel-shards plan` makes no query and plans no ci-depth target or full graph in either deep case, and its matrix jobs and browser-report skip.
Its scheduling outputs retain priority-conflicts and pr-title only on main's deep dispatch.

The job `formal-models-deep`, whose `if:` reads the raw deep input, calls .github/workflows/ci-job-formal-models.yaml with the named models (#what-formal-models-runs).
The called workflow reads mode `deep` from the existing `ci-ok-changes` input before starting its selector, so a refused request starts neither the selector nor a model leg.
Every non-deep run skips the deep job.
The model legs run without Bazel or a Bazel cache entry and keep their 350-minute limit.
They restore the fuzz corpus, and on main alone save it (.github/ci-notes/ci-caches.md#the-two-fuzz-corpus-families).
ci-ok holds the deep work and any planned ancillary job to success, and the unplanned jobs to a skip (#ci-oks-classes-are-read-off-each-jobs-if).
A refused dispatch fails with its reason; a failed changes job fails the verdict without blaming the skips it caused.
The verdict's name and reconcile guard read the raw `formal-models-deep` input, not an admission output: even if changes fails before writing a mode, the run reports `ci-ok (dispatch)` on every branch, main included, and sets no other `ci-ok` check (#why-a-dispatched-run-off-main-reports-under-names-of-its-own).
The request harness, `bazel-shards`' `TestFormalModelsDispatchDepth`, the workflow expression rows in `.github/scripts/ci-run-expressions.test.ts`, and `.github/scripts/ci-ok.test.sh` exercise these paths with failing negative controls; they run no live model.

ci-results.yaml's scheduled run, at 03:23 UTC on main, runs at deep the models a program check names ([its job formal-models](#why-the-ci-results-workflows-are-a-pair-and-why-their-jobs-hold-no-private-input));
any other model runs at deep only on such a dispatch.
Each deep router dispatch has its own workflow-level run-id group.
Off main each leg's group uses the run id and `matrix.model.id` (the model, or `<model>/<leg>` for a depth with `legs`), so two requests on one ref cannot replace or queue behind each other, and distinct legs in one run cannot share a group.
On exactly main each leg retains its ref-and-model group: a newer run can replace a pending leg of the same ref and model, never a running one.
The group reads changes' case-sensitive `ref_is_main` output through `ci-ok-changes`, so `refs/heads/Main` is off main even though GitHub compares strings without regard to case.
`cancel-in-progress` stays false for every deep leg and for the deep workflow run.

## The commit a change is measured against

Every base-reading check reads one CI_BASE_SHA: the migration check, the pmdoc differential,
the move registry, the daemon API contract, ShellCheck, the clone gate, browser recipe admission
and the Dispatch boundary target's choice of check.
The changes job runs `.github/scripts/ci-find-base.sh`, which calls `.github/scripts/edited-migrations-base.sh`, resolves its answer to a whole commit, and appends `sha` and `registry_mode` to GITHUB_OUTPUT.
The job gives that commit to `bazel-shards plan --base`; each job exports it from the plan.
edited-migrations-base.sh is the only base policy:

- on a pull request and on a schedule, the checked-out commit's first parent;

- on a merge group, the merge base of HEAD with main, under every queued entry ahead of it;

- on the merge queue's replacement run of a group, the base that group's own run recorded (MERGE_GROUP_BASE), never found again, since main moves between the group's run and its replacement;

- on a dispatch with a migration-base input, that commit;

- on a dispatch off main without the input, the merge base with main;

- on a dispatch of main without the input, no base: the script keeps its existing exit 2.

A configuration whose tests read the base passes it with `--test_env=CI_BASE_SHA`, so only those targets' keys follow the base.
No target reads an event file or chooses another base;
browser recipe admission compares with that commit's merge base with main, which the commit and main's history decide (#what-the-changes-job-copies-and-why-the-order-is-the-point).
The same flag makes the entry's job fetch the base, one commit deep and with no blob, before Bazel runs (#the-shard-browser-and-lint-jobs-run-the-plans-entries).
The registry check alone also receives REGISTRY_MODE, computed before Bazel:
`merged-range` for a merge group, for a validated replacement of a merge group's unit and for a dispatch of main, `head` for every other run.
Its Head and MergedRange operations stay unchanged.
Only that configuration also declares REGISTRY_HEAD_SHA, the plan's immutable Head.
MergedRange reads that commit, and Head mode must report that same head:
two histories with the same final tree can have different committed-move results, so the tree and base alone cannot key the check.
The Dispatch boundary target alone inherits GITHUB_EVENT_NAME, the event name and no event file:
its mode script chooses `check --exact` only on a pull request, and there reads the base as the checked-out commit's first parent, which is CI_BASE_SHA by the policy above (#dispatch-reaches-envoy-through-public-packages).
The migration target builds and runs the existing edited-migrations command against that base, with both stores' migrations declared as data.
The clone target runs the existing check:clones command in the checkout with the pinned Bun/install and its inherited four-minute bound.

The `pull_request` event's own `base.sha` is not that commit.
It is the commit the branch was cut from, older than the merge commit's first parent whenever main has moved since.
Measured against it, a base-reading check would read main's own commits since then as the pull request's.

A merge group's event names the head of the group ahead as base_sha, but that is not the base these checks use.
They compare with main under the whole group: otherwise a passing group could merge an earlier group's unchecked change under the queue's HEADGREEN rule.
A merge group reuses a base-reading check's pull-request result only where main has not moved between the runs;
otherwise the changed CI_BASE_SHA makes the check run again.
The ci-ok job's hold and ci-ok's report read the event's `base_sha` for the queue's mechanics:
the hold waits until the queue's branch is at the group's parent, and the report (.github/actions/ci-ok-report) names that parent and the queue's branch.
The priority-conflicts and pr-title checks instead read every pull request from main's commit under the group to its head through `.github/scripts/merge-group-entries.sh`.
That script runs `.github/scripts/edited-migrations-base.sh` with a 180-second bound to find main's commit under the group, so both checks cover the entries ahead that the queue can merge with a passing group (#why-a-change-that-conflicts-with-a-priority-pull-request-fails,
#the-pr-title-job-what-it-checks-and-why-it-posts-nothing).
`changelog-fragments` checks the fragments a pull request adds against its merge commit's first parent, which `.github/scripts/edited-migrations-base.sh` finds.

A local plan has no base to read: `bazel-shards plan --no-base`, accepted only with no `--event-name` and refused beside `--base`, plans every configuration a local plan plans, the base-reading ones among them.
CI never passes `--no-base`: every event keeps its base, and a plan with neither `--base` nor `--no-base` is refused as before.
The plan reads no event and no base from the GitHub environment, and resolves or invents no base.
A configuration reads the base where its flags pass `--test_env=CI_BASE_SHA`, so the planner keeps no list of them: today `arm64-base`, `arm64-registry`, `x86-64-base` and `lint-base`.
Each group of such a configuration passes `--test_env=CI_COMPARISON_KIND=none` in its place, the explicit no-base fact, in the `comparison.kind=none` form the `lint-inputs` facts give it, and carries `"comparison": {"kind": "none", "commit": null}`; the plan holds the same comparison in place of `ci_base_sha` and names those configurations in `no_base_configurations`.
A plan with a base holds none of the three, so it has the bytes the plans before `--no-base` had, and every reader reads it as before; `run`, `report-skips` and `bazel-replay` refuse a plan whose comparison disagrees with itself, and the readers deployed before `--no-base` refuse a plan with no base as one with a field they do not know.
Each check applies its own missing-base behaviour, and none reads `origin/main`, an event or a base in its place:
the daemon API contract runs its rules that read HEAD, says it compares no base and exits 0 where HEAD passes;
ShellCheck reads no file, prints a line that starts `INCOMPLETE:` naming the missing base, and no pass;
the boundary target's mode script chooses `check`, and `prove`, `patterns` and the lint run as ever;
the clone gate runs its scan, its marks and the head baseline's own checks, and its ratchet compares nothing;
the pmdoc differential builds no base revision and runs the gates that read the head alone;
the migration check loads the head's sets and compares none;
the image package check gives rule 10 no recipe base, so a pin behind the recipe is refused;
and the registry check's `TestRegistryMoves` skips, naming the missing base, while its fixture tests run.
Bazel's test result has only pass and fail, so ShellCheck's target passes and carries its incomplete result beside its exit status: under Bazel the check also writes its INCOMPLETE line into a `*.part` file of `TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR`, which Bazel joins into the test's `test.outputs_manifest/ANNOTATIONS`, and the build events name.
`bazel-shards run` reads, after each group's collection and whatever its status, the incomplete marker of every target of the group that wrote one, from no list of targets, and prints each incomplete target with its reason.
It ranks a failure, then an incomplete result, then a pass: it exits 1 where a group's command or collection failed, else 3 where a target is incomplete, else 0 (the run section of `tools/bazelci/cmd/bazel-shards/main.go`).
So a check that fails still fails the run beside ShellCheck's incomplete result, and a run whose one gap is ShellCheck exits 3, which is no pass.
A CI plan always has a base, so no CI run reaches the incomplete state.

## The commit main pointed at before the push the bypass check read

The commit main pointed at before the push the bypass check read, which main-bypass-check.yaml passes as `migration-base`.
The changes job passes that input to `.github/scripts/edited-migrations-base.sh`, then gives the script's answer to `bazel-shards plan --base`.
Every base-reading check compares the range the push merged with this run's tree.
A full 40-hexadecimal commit is written into the plan.
Without the input, a dispatch off main takes its merge base with main; a dispatch of main has no base and the script exits 2, as before.

## What a newer push cancels, and what is never cancelled

On pull_request the key is the pull request's number and its head, `ci-<number>-<head sha>`, with cancel-in-progress off and `queue: max`.
A second event at the same head, a `reopened` or a `ready_for_review` with no push, neither cancels the run of that head nor replaces a run that waits behind it: it waits in the group until the run ahead of it ends, and then finds that run's work done (#the-same-head-read-and-the-skip-run).
A push of a new head opens a group of its own, so the group cancels nothing on it: the cancel step of the new head's changelog-fragments job cancels the runs of older heads, by head and never by event, since GitHub does not promise that runs enter a group in the order of their events (#the-cancel-of-a-pull-requests-older-heads).
`queue` is `max` on pull_request alone, through the expression `github.event_name == 'pull_request' && 'max' || 'single'`, which GitHub accepted on a run of 2026-12-05 (47562216671): GitHub refuses `queue: max` beside a cancel-in-progress that is true, which a dispatch of a branch keeps, so every other event keeps the default, `single`.
tests-closed.yaml joins the group of the closed head when the pull request closes, with cancel-in-progress, cancelling what of that head still waits or runs; a merged pull request's closed event carries github.ref = the base branch, so the number and the head, not the ref, name the pull request's run on every event.
A reopen within about a minute of the close can race tests-closed.yaml's run: tests-closed.yaml says what happens and what to do.
A merge group is a group of its own per commit (its head) and is never cancelled: the queue waits for its ci-ok.
A dispatch that names `job`, `replaces-run` or `attempt`, or sets `reconcile` (a request, its refusal or a replacement), keys on its own run id (`ci-request-<run id>`), and a formal-models-deep dispatch keys on its own run id too (`ci-formal-models-deep-<run id>`): no other run can have such a group, so no other dispatch cancels a request or takes its place, and a request cancels no other run (#requesting-a-held-back-suite-at-a-pull-requests-head).
Any other dispatched run of a ref other than main, the release comparison or a dispatch that names no `job` and is refused, keys on that ref (`ci-refs/heads/<branch>`) and cancels the ref's older dispatched run of that group, waiting or running:
the newer dispatch tests the ref's newer state, and the older run's `ci-ok (dispatch)` is required by nothing (.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own), so a cancelled one blocks no merge.
A re-run of such an older run (`gh run rerun`) joins that same group, so it cancels the ref's newer run of that group, waiting or running, and tests the older commit in its place:
re-run only the newest such dispatch of a ref, or dispatch again.
A dispatch that names two-builds-previous (#a-dispatch-that-names-a-previous-build) adds that input to the key (`ci-refs/tags/<tag>-<previous>`;
on main, `ci-<commit>-<previous>`), so release_publish's run at a release's tag, which names the release before it, and a run a person or another workflow starts at that tag beside another release are two groups, and neither cancels the other:
the deployment repository's move of Dispatch can read a run of either kind.
Two dispatches of one ref that name the same previous build share a group, and the newer cancels the older.
Keyed on the ref alone, the second cancelled the first:
on 2026-11-29, run 46273103161 at legion-envoy-v35.60.2, naming legion-envoy-v35.51.1's commit, cancelled that tag's release_publish run 46271851086, which named legion-envoy-v35.60.1's.
A dispatch of main that names none of `job`, `replaces-run`, `attempt`, `reconcile` and `formal-models-deep` keys on its commit and is never cancelled: each bypass check's run answers for its own push.
That one comparison is GitHub's `github.ref != 'refs/heads/main'`, which ignores case, so a dispatch of a branch spelled refs/heads/Main keys on its commit and is never cancelled either;
it errs toward running, and the names read the ref step's exact shell test, not this.
GitHub compares concurrency group names without regard to case too, so two branches whose names differ only in case share one group, and a dispatch of one cancels the other's.
A scheduled run is a group of its own, keyed on its run id (`ci-schedule-<run id>`), and is never cancelled;
it cancels nothing either, since no run of another event can have that group (#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).

## The cancel of a pull request's older heads

The step "Cancel the runs of this pull request's older heads" of changelog-fragments runs
`.github/scripts/ci-pull-request-runs.sh cancel`, whose header says what it reads, in what order,
and what each line of its log means. It is a step of that job because the job runs on every
pull_request run, a draft's included, needs no job and installs nothing: it starts with the run,
and its `actions: write` reaches no step that runs the change's code.

It cancels a run of the same pull request, waiting or running, only when that run tests an older
head: only when three reads of the pull request's head, the first two at least ten seconds apart
and the third after its lists of the runs, all give this run's own head, and then only a run of
another head created before this one (a re-run keeps its run's id and creation time). It never
cancels a run created after its own, whatever that run's head. When the three reads agree on
another head, it cancels no other run, and cancels itself only on attempt 1, when that head is a
fast-forward descendant of its own and not the event's `before`: a re-run never cancels itself.
So a stale read, a push back, a rebase or a late event can leave an older head's run to run to its
end, with its reason in the log; its verdict lands on its own head, not on the pull request's, so
that costs runner time and changes no verdict, where a cancel on less evidence could cancel the
run of the current head.

A fork's pull request has a read-only token, so its cancel is refused, and the step warns. A run
that has already ended answers 409, a notice. Any other refused cancel, and any refused read, fails
the step once every cancel it decided was asked. The job's `continue-on-error: true` keeps that
failure off the job's conclusion, so the step's own conclusion is the one to read. The step's 3
minutes hold its ten-second wait, its two lists in five statuses, the completed list, three reads
and the cancels, each through gh-read.sh's ladder.

Each of those lists goes through `.github/scripts/gh-runs-list.sh`, which reads it whole or refuses
it: GitHub lists at most 1000 runs for one filtered query, while each page's `total_count` counts
them all, so a list is taken only where its pages agree on a count below 1000 and list that many
distinct runs. A larger list is read again in windows of its runs' creation time, and one that no
window lists whole (1000 runs or more in one second) is refused. A list refused so is a refused
read here: an older head's run past the cap is never read as no run at all.

## The same-head read and the skip run

On a pull_request run, the changes job's step "Read whether another run at this head does or did
its work" runs `.github/scripts/ci-pull-request-runs.sh same-head` right after the checkout, with
the `actions: read` the job holds for it. It prints the group the run evaluated,
`ci-<number>-<head sha>`, and lists the pull request's runs at its head. Another run counts when it
did not end `cancelled`, was created before this run, and either its `changes` job has not
completed or its latest attempt shows a `changes` that succeeded and a work job that did not end
skipped: any job but `changes`, `ci-ok`, `pr-title` and `changelog-fragments`. The step then writes
that run's id to the output `same_head_run`, with a notice naming it. A skip run starts no work
job, and a run whose `changes` did not succeed planned none, whatever job ran after it on
`!cancelled()`, so neither counts: a reopen after a close cancelled the run runs the work. A
draft's run does the work, so the run that marking the draft ready starts counts it, whether the
draft run's ci-ok still runs or has ended: that ready run starts no work job, runs `pr-title`, and
its `ci-ok` takes the draft run's verdict (Decision 47,
dispatch://INFRA-7843/comment/578a72bf-b3e8-40de-a723-ec9942427ee0,
#why-the-router-runs-on-these-events-and-no-others). A run created after this one waits behind it
in the group, so it never counts. The step runs on pull_request alone, since large-pr-lanes.yaml
calls this file under pull_request_review, whose payload carries a pull request too.

With `same_head_run` set, the run is a skip run. Every later step of changes skips, so it plans
nothing and writes no start gate, and `shard`, `browser`, `lint`, `browser-report` and
`priority-conflicts` each carry, beside their own start gate, the skip term
`!needs.changes.outputs.same_head_run`, a conjunct of their `if:`, so none starts. `pr-title`,
which main's ruleset requires and which reads the pull request's text, which an event can change
with no push, and the advisory `changelog-fragments` still run, and `ci-ok` takes the verdict of
the run `same_head_run` names (#a-skip-runs-verdict). ci-ok-classes.jq reads the five as the
planned class, which ci-ok holds to a skip on a skip run, where `changes` plans nothing
(#ci-oks-classes-are-read-off-each-jobs-if).

A read GitHub refuses at every attempt of gh-read.sh, and a list of the runs at the head that
`.github/scripts/gh-runs-list.sh` cannot read whole (#the-cancel-of-a-pull-requests-older-heads
says when), writes no `same_head_run`, fails nothing, and warns under the title `same-head read
refused`, so the run does its work, as every run did before the read: a refused read on a run with
no other run at its head, which is most runs, must not turn the head red, and an earlier run past
GitHub's cap of 1000 runs a query is never read as no run. The step's 3 minutes hold its list and
the jobs read of each run it counts, each through gh-read.sh's ladder, and the step is
`continue-on-error`: a step that fails or runs out of time writes no output either, so the run
does its work.

### The pull-request audit

The read-only `.github/scripts/ci-pull-request-audit.py` judges the recorded cancel steps, attempt pairs and same-head work decisions.
Its live mode uses the existing `gh api` reader and records `raw/population.json` before reading individual pull requests.
The version-1 inventory contains `v: 1`, `captured_until`, unique initial `runs`, `pulls_by_run` keyed by run ID, and `windows`.
Each `pulls_by_run` value is a PR-number list, or null while PR resolution is unknown or refused.
Each window records half-open UTC `start` and `end`, its `parent` window's zero-based index or null, `total_count`, distinct `listed_count`, `run_ids` and `complete`; a branch window also records `branch` and `pull`.
The reader asks for `total_count` first and subdivides a window with 1,000 or more runs until each leaf is below that cap.
API bounds include their last second, so the query ends at the half-open end minus one second; run IDs are deduplicated.
A capped one-second leaf, a refused read or a distinct count that disagrees with `total_count` leaves acquisition unresolved.
The same reader acquires branch history from the pull request's recorded creation time through the recorded capture upper bound, preserving an earlier run whose later attempt overlaps the measurement window.
Successful PR resolution updates `pulls_by_run` before direct PR and branch reads, and unresolved members remain in the initial inventory.

`--recount` makes no API call.
It verifies contiguous root and split-child coverage, each known initial run's membership, and the mapped PRs and required files.
It checks each leaf's distinct IDs against its `total_count` below 1,000 and against the saved runs.
The recorded capture upper bound must reach the measurement window's end.
A known initial run must satisfy the same event, head-repository, branch and PR-lifetime ownership predicate used to select runs for judging; an ID present in the branch listing alone does not establish ownership.
A split parent is not a complete leaf, a missing runs file is not a recorded empty list, and every route in `refused.json` is an unresolved acquisition finding.
Legacy captures without source-supplied `population.json` remain readable for partial cancel, permission, duplicate-work and no-opportunity findings, but their population completeness is unresolved and they cannot pass.
Recount does not manufacture captured inventory from those partial files; only the self-test's `Case` builder supplies synthetic complete inventory.

## Why the router's permissions block is empty

Every job of this file declares a `permissions:` block of its own, so nothing runs under the workflow-level default.
It stays empty rather than becoming an unreviewed grant to a job added later with no block of its own, as release.yaml's does (.github/ci-notes/release.md#why-the-workflow-level-permissions-block-is-empty-and-the-stages-a-release-waits-for).
The token also clones and downloads pinned tools, which this public repository serves without more.
Each job's block holds the scopes its own steps use, and the line of each scope in ci.yaml names what uses it:

- shard, browser, lint and browser-report: `id-token: write`, the OIDC token setup-bazel trades for the remote cache's reader role (#the-remote-cache-each-bazel-job-reads), and the two scopes of the ci-ok-report step each of them ends with.
  `actions: read` reads the run's jobs, which that step names in the check it posts, and `checks: write` posts ci-ok.
  lint's quality-report step posts its own check run with that `checks: write` too (#the-quality-report-in-the-lint-job).

- changes: the ghcr.io push its copy makes (#why-the-changes-job-holds-packages-write), setup-bazel's `id-token: write`, and `actions: read`, the same-head step's read of the pull request's runs at its head and their jobs (#the-same-head-read-and-the-skip-run).

- priority-conflicts: its read of the priority pull requests, beside the ci-ok-report step's two scopes (#what-the-priority-conflicts-jobs-scopes-are-for).

- ci-ok: `actions: read` and `checks: write` for its hold, verdict and reconcile steps (#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router); the verdict step of a skip run reads the jobs of the run whose work it found with that `actions: read` (#a-skip-runs-verdict).

- pr-title: what check-pr-text.sh and find-pr-payload.sh read, and neither of the ci-ok-report step's two scopes, since it posts nothing (#what-the-pr-title-jobs-scopes-are-for).

- cancel-started: `actions: write`, the cancel.

- private-names: `contents: read` alone.

- changelog-fragments: `contents: read`, and `actions: write`, the cancel of the pull request's runs of older heads (#the-cancel-of-a-pull-requests-older-heads).

docs-pages.yaml publishes the site to GitHub Pages.

## ci-ok's classes are read off each job's if

ci-ok holds every job CI_OK_EXEMPT does not name to what its class asks, and no list beside the jobs names them: ci-ok-classes.jq reads each job's own `if:`.
A job whose `if:` tests no output of `changes` is in its always-run list, `changes` itself today.
Three terms may test an output, each a conjunct of the whole `if:`.
The start gate `needs.changes.outputs.<the job's id, each - an _>_planned == 'true'` puts each of the five jobs the plan starts (`shard`, `browser`, `lint`, `browser-report` and `priority-conflicts`) in the planned class, mapped to that output: `changes` publishes the gate from the plan (Decision 39, dispatch://INFRA-7843/comment/06785a70-8741-4c25-a402-97d6a61b45fb), and ci-ok holds the job to success where the gate is 'true' and to a skip everywhere else, a skip run's, a refusal's and a formal-models-deep dispatch's runs among them, where `changes` plans nothing.
The skip term `!needs.changes.outputs.same_head_run` holds a job back on a skip run alone (#the-same-head-read-and-the-skip-run); a job whose `if:` tests no other output is in the same-head list, which ci-ok holds to success on every run but a skip run, where it holds each of them to a skip, and which holds no job today.
The marker term `needs.changes.outputs.merge_group_base != ''`, beside the merge group's own test, selects no work and moves a job to no class.
So a job whose `if:` tests an output of `changes` in any other way, a gate behind a `||`, under a negation or on another job's output among them, is in no class, and ci-ok.sh fails its result.
`changes` plans the run's requested targets into the shard, browser and lint jobs, and the remote cache, not a selection, decides which targets run again.
One input of the dispatch is read off the `if:`s too:
a formal-models-deep dispatch runs the formal models alone (#a-dispatch-can-run-the-formal-models-at-deep-depth).
A job whose `if:` holds `inputs.formal-models-deep` alone (formal-models-deep) is in `deep_run` and `deep_only`, held to success on such a dispatch and to a skip on every other run.
A job of the always-run or the same-head list whose `if:` holds `!inputs.formal-models-deep` is in `not_deep`, held to a skip on such a dispatch, and no job is there today: the jobs of the shard plan, which hold that term, are planned jobs, whose gate such a dispatch leaves unset.
`deep_run` is the list such a dispatch holds to success: every job of the always-run and same-head lists but the not_deep ones, and the deep_only ones.
The ci-ok job's "Read ci-ok's classes off each job's condition" step reads the lists out of this file (.github/scripts/ci-ok-classes.sh) and hands its verdict, by the input, the list it holds to success (ALWAYS_RUN: always_run, or deep_run), the same-head list (SAME_HEAD: same_head, or none on such a dispatch, whose deep_run holds them) and the list it holds to a skip (SKIPPED: deep_only, or not_deep); ci-ok-report.sh, which runs from a composite action this file hands its job's own inputs alone, reads the always-run and same-head lists the same way out of this file at the commit the run checked out, as a merge group is no dispatch.
No reader works a job's class out a second way:
rule 16 of check-workflow-files.sh (`.github/scripts/ci_workflow_rules.py#check_ci_ok`) refuses each job the program leaves in no class and refuses an env that still binds `CI_OK_SELECTED_BY`, `CI_OK_PULL_REQUEST_ONLY`, `CI_OK_MERGE_GROUP_ONLY` or `CI_OK_ALWAYS_RUN`; `ci-ok-report.test.sh` and `ci-workflow-rules.test.sh` hold the program to each shape of `if:`.

## The jobs that run on every change

The jobs that run on every change are every job of this file but those CI_OK_EXEMPT names and formal-models-deep:
`changes`, and the five jobs the plan starts where it holds their work, `shard`, `browser`, `lint`, `browser-report` and `priority-conflicts`.
ci-ok passes only when `changes` succeeded and each planned job did what `changes` planned for it: a job whose gate is 'true' succeeded
— a skipped, cancelled or absent one fails the verdict, since nothing else says the job ran, and a matrix job's result is the worst of its entries' — and every other one skipped, and when formal-models-deep skipped.
A skip run plans nothing, so ci-ok holds the five to a skip there and judges the run apart (#a-skip-runs-verdict).
On a formal-models-deep dispatch it holds changes and formal-models-deep to success, priority-conflicts to success on main's deep dispatch alone, which plans it, and shard, browser, lint and browser-report to a skip.
ci-ok.sh reads these lists rather than knowing those names.

## The jobs outside ci-ok's accounting

The jobs outside ci-ok's accounting, each for a reason of its own.
`cancel-started` exists only to stop a merge-group run the queue has already thrown away, so it runs only on `merge_group`, holds `actions: write`, runs no dependency code, reports no result to ci-ok and is no job any verdict waits for.
`ci-ok` is the verdict: it reports nothing to itself, and the jobs it judges are its `needs:`, which check-workflow-files.sh rule 16 holds to every job of this file but the exempt jobs.
`pr-title` is another check main's ruleset requires, carried by that job's own check run:
its result is nothing the verdict waits for, it carries no report step, and the queue reads it as a check of its own, so a verdict that needed it would only make one required check wait for the other.
`changelog-fragments` gives pull request authors warnings and never gates a merge.
It checks out the pull request's merge commit and checks only fragments added relative to its first parent.
It runs on a pull request's run and needs no other job.
Its first step cancels the runs of the pull request's older heads (#the-cancel-of-a-pull-requests-older-heads), and the warning step runs whatever that step concluded.
Use `--custom Issue=pr<number>` for the filename's issue part and the `Issue` field.
The checker finds deployment project prefixes in the repository's `legion/<KEY>-<number>` branches.
In other fields and the body, it warns only for keys with one of those prefixes, apart from `LEGION` and the placeholder `ACME`.
The step log lists every finding, including findings past GitHub's annotation limit.
`private-names` runs on a merge group's first attempt, for the check of that name:
its result is the group's `private-names` check run, so it carries no report step, and the verdict waits for nothing of it (the next section says why the job exists).
On the daily run it runs as `private-names (schedule)`, and a failure of it shows in the run's conclusion.
That check asks none of the ci-ok rules of a job named here, and refuses one that carries the ci-ok-report step:
ci-ok.sh fails a result for a job in none of its classes.
The list is a JSON array written over lines rather than one long one, and it is the one list of ci-ok's this file keeps:
a job outside the accounting is a decision, which no `if:` says.

## The private-names job on a merge group

.github/workflows/private-names.yaml reports `private-names` on each same-repository pull request's head, from a `pull_request_target` run that checks the head and its text with the deployment's own list (.github/ci-notes/private-names.md).
No `pull_request_target` run comes on a merge group, so once main's ruleset requires `private-names`, the queue needs that check from this job:
it runs on the group's first attempt, holds no secret, since a pull request's own workflow files run it, and runs the rules check-private-names.sh spells over the group's tree (PRIVATE_NAME_PUBLIC_ONLY=yes).
Its name is an expression that is `private-names` only where a group's first attempt runs it.
On the daily run the job runs as `private-names (schedule)` (#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), and on every other run GitHub skips it and its check run carries the expression's text, never `private-names`:
a skipped job's check run is a pass, and a pull request's head must get `private-names` from the list's run and nothing else.

## Why changes, pr-title, cancel-started and ci-ok run on arm64

changes, pr-title, cancel-started and ci-ok run on arm64:
pr-title, cancel-started and ci-ok run JavaScript actions and shell scripts over the image's own gh, jq, yq, git and coreutils, and `changes` copies images and runs Bazel's queries, so the architecture reaches nothing they compute;
at busy hours the x64 pool queues a job for about 15 minutes where the arm64 pool starts one in seconds (INFRA-4222).
priority-conflicts runs there for the same reason: git, jq and gh are all it runs.

## Why a change that conflicts with a priority pull request fails

A pull request labelled `priority` merges first.
No other change may land ahead of it a conflict with it, which would leave the priority pull request, once approved or queued, to resolve a conflict it did not make.
The priority-conflicts job runs .github/scripts/priority-conflicts.sh on every pull request and on every merge group: `changes` sets its start gate, `priority_conflicts_planned`, on every run that is neither a dispatch nor a skip run, and on the dispatches `tools/bazelci/cmd/bazel-shards/outputs.go#plannedJobs` names (a dispatch of main, main's deep dispatch, the release comparison and a replacement of a lost `priority-conflicts` or `changes`), so ci-ok fails with it and the check is required without a change to main's ruleset.
A person asked for exactly that: a blocking check that holds every other change to the priority pull requests all the time.
The script's header says what it reads, what counts as a change's conflict, and why a read it could not make fails the check rather than pass it.

The label is read live on every run, through GraphQL, a page of 100 at a time, and the check makes no Dispatch call:
whoever keeps the label in step with the priorities moves it on the pull requests, and the next run reads it.
Only a priority pull request that is approved or in the merge queue is held against other changes:
one still in review may change much before it lands, and holding every other pull request to a head that may not merge would block work for nothing.
A change whose every pull request is labelled `priority` is not held to the others;
a priority pull request in a merge group with other pull requests is judged with them.
In a merge group the change is every squash commit from main's commit under the group to its head (#the-commit-a-change-is-measured-against), which .github/scripts/merge-group-entries.sh lists:
the group's own pull request and each entry ahead of it, which the queue lands with the group.
So a group behind an entry that conflicts with a priority pull request fails too, and a priority pull request that is itself an entry of that range is passed over as one of the change's own, since it lands with the group.
Where the group conflicts with a priority pull request, the script judges each commit of the range on the commit before it, and the failure names the pull requests whose own commits add the conflict, each to merge main.
A priority entry is never one of them: priority pull requests are not held to each other, so a conflict that only a priority entry's commit adds, such as an entry ahead that conflicts with another approved priority pull request, fails neither that entry's group nor the groups behind it.
Where no one commit adds the conflict alone, the failure names every pull request of the group that is not labelled `priority`.

A priority pull request that has fallen behind main does not fail every other change in the conflicts it already has with main.
The plain merge of a change with such a head carries every one of those conflicts, and on 2026-11-26 the one approved priority pull request, #4156, conflicted with main in 304 files, so a check of the plain merge would have failed every pull request of the repository.
Where the plain merge conflicts, the script merges the change's base with the priority pull request too and counts only the conflicts the change's merge adds to that one:
a new conflict anywhere, inside a file the priority pull request already conflicts on or not, fails the check, and one the base's merge holds alike does not.
The script's header says how it tells them apart.

Both events, because they answer two questions.
On a pull request the check tells the author at once, at the push, and judges the change as the queue will land it, one squash commit on its base, so a pull request a priority pull request is stacked on gets the verdict its merge group will get.
The merge group is the gate: a pull request that passed before a priority pull request was approved is checked again when it is queued, against the priority pull requests approved or queued then, and the ci-ok-report step posts the failing ci-ok as soon as the job fails at the front of the queue.
A failure names the priority pull request, its title and the files, and the remedy: wait for it to merge, then merge main and resolve the conflict.

What it costs: one ubuntu-24.04-arm job on every pull request push and every merge group, which is a standard runner of a public repository and bills nothing.
Its timeout is 10 minutes; it fetches only when a priority pull request other than the event's own is approved or queued, and the script's header counts the git merge-tree runs it makes for each.

## What the priority-conflicts job's scopes are for

`pull-requests: read` is the script's one read: the open pull requests labelled priority, through GitHub's GraphQL API.
`contents: read`, `actions: read` and `checks: write` are the ci-ok-report step's, the step every job ci-ok judges ends with.
The script's fetch needs no token: this repository is public, and the script fetches it anonymously, as the ci-ok job's hold step reads the queue's refs.

## A citation names a symbol, never a line

A line number names whatever line a later edit moves there, and nothing reads a citation of a file the citing change does not touch, so a line-number citation in the CI's own files drifts with the next merge that edits the cited file.
A citation under .github is therefore one exact token on one line:
a backtick, the path of a tracked file from the repository root as git ls-files prints it, a hash, a name, a backtick, as in `.github/workflows/ci.yaml#changes`.
Several names are several tokens, each with its path.

.github/scripts/ci_citations.py reads every tracked text file under .github as plain text, and
claims this much and no more:

- a token whose path is no tracked file fails, and so does a token whose name its file's code does not hold.
  The code is the cited file as its language's own scanner reads it:
  Python's tokenize, the typescript package's parser for TypeScript and JavaScript (one bun run of .github/scripts/ci_citations_code.ts), go/scanner for Go (one go run of .github/scripts/ci_citations_code.go), and for shell, YAML and the other hash-comment kinds a pass that removes a hash comment outside quotes.
  So a rename fails the change that makes it even when a comment keeps the old name.
  In Python, TypeScript, JavaScript and Go an identifier must be one of the file's identifier tokens, so a string or a Python docstring that keeps the old name holds nothing either.
  Any other name, such as a quoted test title, must be text of the code whose ends run into no longer word:
  a letter, a digit, an underscore or a hyphen right beside an end that is one of those means a longer word, so setup-go is held by neither setup-golang nor setup-go-x;

- a code span that starts with a path word and goes on with a hash, a colon or two colons and a name, and is no token, fails:
  a citation in that span is either a token, which is held, or refused, never skipped.
  A code span is read as CommonMark pairs one, from its backticks to the next run of as many, over every line of its paragraph, so a span over three lines is read as one over two is.
  A token wrapped onto another line is refused rather than joined, for a token is one line so that a search for it finds every citation of its name, and where a wrap fell, at a space or inside a word, and what comment marker it added, is a guess.
  In a span's line break a comment marker is one only where a space or the line's end follows it, so a token wrapped just before its hash is refused too.
  A path word followed by a space alone is a command, such as `.github/scripts/release-push.sh release`, and is read as prose;

- a path word followed right away by a hash and a name, outside a token, fails:
  a token with its backticks left off, or one inside a code span that other text starts.
  A Markdown file's path, a hash and a heading's anchor, as this note's links are written, is a link and passes.
  Inside a code span that the path does not start, a colon after it is a command's or an annotation's, such as ::error file=ci.yaml::x, and is read as prose, as a space before a hash is;

- a line number written beside a path word fails, in each spelling its docstring lists, a line that wraps between the path and the number included.
  A spelling it does not list passes: a colon and a space before the number, an @ before it, "ln" or "around line" are none of them.
  The rule is the listed spellings, not every way to write a line;

- a backticked text that is no token fails only where it stands beside a path word:
  right after it (after nothing, a possessive, a comma, a colon or an opening parenthesis, on the path's line or wrapped onto the next), or followed by in, of or from and the path word, because either is the shape of a name written beside its path, which no check could hold.
  A citation is rewritten as a token, and a text that is no citation is reworded so that it does not stand beside the path.
  Any other backticked text is read as prose and is not checked, so a citation written further from its path, as in "ci.yaml holds, among others, the `x` output", is neither held nor refused.
  That is the stated limit of this rule, and the test shows it.

A path word is the path of a tracked file, the end of one that holds a slash or a dot, or a capitalised file name such as CODEOWNERS.
A backticked text with a hash in it that is no citation reads as a token whose path names no file, so it is written without the backticks or reworded.
A name is chosen so that the rename of what the citation means fails it, and so is text the cited code holds once:
a word every such file holds, such as a YAML key like if:
or a shell case's command word, is no such name, and nor is text that another part of the same file holds too, which the rename of the part the citation means leaves standing.
The release command of release-push.sh is cited by its case arm, `.github/scripts/release-push.sh#release)`:
that file holds the arm's text once, so the rename of the arm alone fails the citation, which a citation of its usage line would not.

No file outside .github is read for its citations.
The check runs in the lint job, which every pull request and merge group runs, since a rename can be in any file of the repository, as the lint configuration's `//.github/scripts:ci_citations_check`, beside its test, `//.github/scripts:ci_citations_test` (.github/scripts/ci-citations.test.sh);
each holds the pinned Bun and Go its scanners need.
The TypeScript scanner's bun run resolves typescript from this repository, where the scanner stands:
in CI from the node_modules of @bun_deps' install, which each target places in the checkout (bazel/tools/defs.bzl).
A local run with no node_modules does not fail on that:
Bun installs typescript itself into its own cache, at the version the root package.json and bun.lock give.

## The census of file classes and the ShellCheck error gate

The root .gitattributes gives every tracked path one value of the attribute `quality-class`: its class.
Git, not a program of this repository, decides a path's class:
`git check-attr` and the pathspec `:(attr:quality-class=NAME)` read the file, and the last line of it that matches a path sets that path's value, so each path has exactly one.
tools/quality/internal/census/classes.go holds the table of classes:
for each, the tools of the quality report that read its files, or the reason no tool reads them.

Three fallback lines class a file by its directory:
a file in a `bin/` directory or under packages/daemon/docker/ is `shell`, and a file under packages/dispatch/e2e/ is `text`.
Every line of a file kind comes after them, so a file whose kind a line names takes that kind's class.
A file of a kind no line names, under one of those directories, keeps the fallback's class:
under packages/daemon/docker/ that is `shell`, which ShellCheck then reads.
So a new kind of file there needs its own line.

The lint configuration's `//.github/scripts:quality_class_check` refuses a path with no class value and names it:
`git ls-files ':(attr:!quality-class)' ':(attr:-quality-class)'
':(attr:quality-class)'` lists each path whose attribute is unspecified, unset (a line `x -quality-class`) or set with no value (a bare `quality-class`).
The ShellCheck gate below reads the `shell` class, and a shell file with no class is one it would never read.
The check also refuses a tracked .gitattributes outside the root:
one could move files into or out of `shell` where the gate's sweep trigger, which watches the root file alone, cannot see it.
A value the table does not hold passes that check, since the path has a value, and fails the quality report's check instead (`tools/quality/internal/census/census.go#Check` counts it, `set` and `unset` among them, as unknown).
To add a class, add its line to .gitattributes and its row to classes.go:
the census package's tests TestRootGitattributesUsesOnlyKnownClassesAndEveryClass and TestRootGitattributesSetsEveryClassByValue hold the two to each other.

The lint-base configuration's `//.github/scripts:shellcheck_check` runs .github/scripts/check-shellcheck.sh with the ShellCheck of the `shellcheck` rows of .github/ci-tools.yaml (0.11.0, a `ci_tool` the target holds), with `--norc --severity=error` over the `shell`-class files the change adds or changes: `git diff --no-renames --diff-filter=d` from the base commit to the checked-out commit, through the pathspec `:(attr:quality-class=shell)`.
When the change edits .gitattributes, the script or a ShellCheck row, it reads every `shell`-class file instead, because a reclassified file or another ShellCheck then reaches files the diff does not list.
`bazel-pins rows-changed` validates both manifests, then reads rows with `tools/bazelci/pins.ParseRows`.
It selects every row whose name starts with `shellcheck`, regardless of its section, and compares their fields and non-comment row text.
An edit outside those selected rows keeps the incremental scan.
When the manifest changed, the script selects the full scan for any of these cases:

- The selected rows differ or either selection is empty.

- Either manifest is unreadable, invalid YAML or has selected fields outside the flat subset that `ParseRows` reads.

- Git cannot supply the base manifest.

- Neither `BAZEL_PINS` nor the Go fallback can run the command.

`--norc` and no `-x` make the result for each file depend on that file alone, so once main holds no error, the changed files are the whole set that can hold a new one.
The base is CI_BASE_SHA (#the-commit-a-change-is-measured-against), which the configuration passes with `--test_env=CI_BASE_SHA`, so the target's key follows the base, and which the script fetches from origin, one commit deep and without blobs, where the checkout lacks it; the daemon API contract check reads the same commit.
When the `shell` class lists no tracked file, the check prints UNKNOWN and fails: an edit of .gitattributes that leaves the class empty passes the census, since every path still has a value, and would leave this check nothing to read and a pass.
Before partitioning the selected files by size, the script writes a NUL-delimited `du` inventory and checks that `du` succeeded.
A missing or unreadable selected path, or a producer failure after valid rows, fails the check before any file is linted.
A typo in one pattern that leaves the class non-empty is the quality report's to show, as an unknown class value.

The script runs one ShellCheck process per file, with `--` before the file's name.
One ShellCheck process holds the memory of every file it read, so a process over many files grows past what the runner holds and is killed with no finding printed.
A process per file holds only that file, but the largest shell files still need more than a share of the runner:
each of the two largest takes gigabytes alone, one of them more than 4 GiB.
So a file of 400 KiB or more runs alone, one after another.
The rest run from a per-file queue, starting the next file as soon as a slot is free, with as many files at once as the available memory holds in 4 GiB parts, at least one and no more than the CPUs.
No cap holds a process to its share: the Docker run that capped each one is gone with the image.
A file with a finding prints it in gcc form, and its status 1 needs no other line; any other status prints an error naming the file and the status.
With no changed `shell` file, xargs runs nothing and the check passes.

## The quality report in the lint job

The last steps of the lint job, after its targets, put the Bun Bazel fetched on PATH, build tools/quality/cmd/quality and run `quality report`:
for each of eight standard linters (golangci-lint, tsc, dependency-cruiser, Knip, ShellCheck, sqruff, ryl and markdownlint), the findings the change adds, removes and keeps, read on the merge commit's first parent (the base) and on the merge commit (the head), with the head's tool versions and the base's configuration files.
A tool runs only when the change touches a file of a class it reads (tools/quality/internal/census/classes.go), so with no such file the report installs nothing.
The job summary holds the table and the findings, the artifact `quality-report` holds report.json for 30 days, and a step posts the check run `quality-report` on the pull request's head.

These steps are R8's second exception (dispatch://INFRA-7803/spec, R8):
on a pull request alone, after the job's targets, they install the report's tools and the workspace's packages at run time, as the report does on `main`.
The report runs a bare `bun`, so the first step, `.github/scripts/quality-bun-path.sh`, puts Bazel's own pinned Bun (`@bun//:bun`, held to the digest of its `.github/ci-tools.yaml` row) on PATH with three Bazel commands and no `--config=ci`:
`bazel fetch --repo=@bun`, `bazel info output_base` and `bazel cquery --output=files @bun//:bun`, which build, test and run no target.
It reads the file under the output base, where the fetch puts it, since the execution root's `external/` holds only the repositories of the last command that ran actions.
Then the report itself installs the workspace's packages in the head checkout and in the base worktree (`tools/quality/internal/tools/jsenv.go#PrepareJS`), its npm tools (`tools/quality/internal/tools/jsenv.go#NpmTools`), and golangci-lint, and runs ShellCheck's and sqruff's images.
None of these steps builds a target or writes a cache entry, and no merge-group, `main` or daily run runs them, so nothing they install reaches a target's key.
Their time is part of the lint job, which `ci-ok` needs, so R11's pull-request feedback time counts it.
`c-quality-exception` of dispatch://INFRA-7803 checks each of these limits.
The report and its tools are INFRA-6473's.

The report's `golangciInstall` builds the pinned linter from its module-cache tree with the recipe of `//.github/scripts:dispatch_envoy_boundary`.
It locates that exact module version, downloads it when the tree is absent, then runs `go build ./cmd/golangci-lint` there.
The build uses `GOWORK=off`, `GOFLAGS=-mod=readonly` and the same version/date linker stamps.
Both builds inherit the job's Go SDK, GOCACHE and GOMODCACHE, so Go can reuse matching compile actions.
The report keeps its own versioned binary cache and verifies the binary's version on each side.
It never reads the boundary target's disposable `TEST_TMPDIR` binary.

The report's tools write the tree they read: on a change that reaches the dashboard's composite TypeScript programs, tsc's adapter (`tools/quality/internal/tools/tsc.go#tscBuild`) cleans and builds `packages/dispatch/.tsbuild/`, and `tools/quality/internal/tools/jsenv.go#PrepareJS` runs `bun install --frozen-lockfile` and builds packages/contracts.
On a pull request the report takes the job's checkout for the head side, as `tools/quality/cmd/quality/report.go#headTree` does where HEAD is the head, and the `all_files` of each package (`glob(["**"])`) holds every file under `packages/dispatch`, `.tsbuild/` among them once it exists.
So the report's steps come after the job's targets, and no target of the job reads what they write.

Within one report, tsc's adapter keeps successful `--showConfig` results from selection for the following run with the same compiler, root and program paths.
Each root's run consumes those results before its first clean or build changes that tree.
It reads any selected programs that selection did not inspect on that side.
Selection also keeps each side's tracked program membership, including a side with no changed files.
A program genuinely absent in that commit is not input; an expected program that disappears or cannot be opened fails the report instead of reducing its coverage.
A new plan discards previous snapshots and membership, and a run accepts membership only for its matching compiler, root and plan.
Failed reads and run-time reads are not cached.
Both cleans, reference traversal, strict flags and selected checks remain unchanged.

The steps run in the lint job, which every pull-request run already starts, and not in a job of
their own: a job of its own would add one runner allocation and one queue wait to every
push, and the shared runner pool is full at its busiest hours; it would repeat the checkout and
setup this job has already done; and it would hold the daemon's read of the head's checks open
while it ran (`packages/daemon/internal/daemon/merge_state_query.go#headChecks` waits on every
running check run).

The Bun, build and report steps run on `pull_request` alone, never on a merge group or a dispatch, so the merge queue runs none of it.
Each step carries `continue-on-error`, and the report step has `timeout-minutes: 15` beside the report's own deadline of 14 minutes, so a finding, a tool that cannot read its input or a hang never fails lint, and ci-ok never depends on the report.
The deadline starts with the report, so it covers the git reads, the base worktree's checkout (a partial clone fetches each base blob then), the queue read and each class/configuration Git read as well as the tools.
The step passes `--job-timeout` the job's own limit (`JOB_TIMEOUT_MINUTES`), and the report ends earlier where that limit, counted from the job's start, leaves less than 3 minutes for the upload, the check and the job's end;
the summary names such a deadline, and with no time left each selected tool's row is FAILED, naming the job's limit.
The job's start is the `started_at` of the record the queue read reads;
when that read fails, it is the start of the step's Runner.Worker process, read from /proc as `.github/scripts/gh-read.sh#_gh_read_deadline` reads it (`tools/quality/internal/busy/busy.go#WorkerStart`).
With neither, nothing keeps the report inside the job's limit, so it sheds the whole-tree tools, as the busy limit below does, and says why.
The token the step passes reaches the queue read alone: the report takes `GH_TOKEN` out of its environment before it starts a tool, git or docker.
On a runner (`GITHUB_ACTIONS=true`) the report removes none of its worktrees or files, since GitHub throws the runner away, so no cleanup runs between the summary and the step's limit.
The report's verdict is the check run `quality-report`, posted complete through .github/scripts/post-check-run.sh, which no ruleset requires.
It is failure when a tool could not read its input, ran past its deadline or was not at its pin (a FAILED row), or when a path has no class or one the table does not hold.
A failed check is read by Legion's daemon, which wakes the pull request's roles on "`<head>` failed quality-report", so a role sees a tool that could not read the change as it sees any failed check.
It is neutral when a row is PARTIAL and none is FAILED:
the tool ran, and the change holds files it did not read (a TypeScript or JavaScript file in no tsc program, a Go file that the default build tags leave out);
the row keeps the counts of what it read, and the summary names each file it did not, so the row is neither clean nor failed.
GitHub and the daemon count neutral as passed.
Otherwise it is success.
A new finding never fails it.
The report invalidates any earlier `conclusion` file before writing outputs and publishes its conclusion only after report.json, summary.md and the step summary have all been written successfully.
On a same-repository pull request, the post step runs whenever the report build was attempted, including a failed build.
It posts failure when Bun setup, the build, report execution or artifact publication did not succeed, regardless of any conclusion file, and its summary names those step outcomes.
Only when all four steps succeeded does it read `conclusion`; a missing or invalid file still means failure.
The check keeps the original run's URL and external id and the pull request's original head SHA.
A fork's read-only token cannot post a check run, so the post step skips a fork's pull request; its job summary still holds the report.

The quality report reads the guide checker and its tests through
`scripts/tsconfig.guide-layout.json`.
The configured target `//scripts:bun_test_semantic_line_breaks_guides` runs the guide tests with Bun, and `//scripts:typecheck_guide_layout` type-checks the checker and its tests.
Both belong to the `arm64` configuration's `tooling-checks/tooling-checks` pattern set and run in an arm64 shard entry.

The tools module's unit-test targets belong to the `arm64-timeout-900` configuration's `text-checks/text-checks` pattern set and block like any test.
Tests that need a real linter skip there (no target sets QUALITY_REQUIRE_TOOLS), since the report's own run on every pull request reads the real tools.

The report sheds the four tools that read a whole tree (golangci-lint, tsc, dependency-cruiser and Knip) when the lint job waited more than 5 minutes for its runner, which it reads from its own job's record, and says so in their rows.
The repository variable `QUALITY_REPORT=off` (Settings, Secrets and variables, Actions, Variables) turns the build and the report off at once, without a commit;
deleting the variable turns them on again.

## Dispatch reaches Envoy through public packages

The `lint-base` configuration's `//.github/scripts:dispatch_envoy_boundary` target runs from `packages/envoy` with the configuration `packages/envoy/.golangci-boundaries.yml`.
Its fixed `dispatch-reaches-envoy-through-public-packages` depguard rule refuses an import of a package under `packages/envoy/internal` in Dispatch's server (`internal/dispatch` and `cmd/dispatch`, not `cmd/dispatch-seed`) that is neither Dispatch's own nor on the file's allow list.
Its `forbidigo` rule refuses a use of the bus client's raw NATS handles there: the methods `JS` and `Connection` and the field `Conn` of `bus.Client`, which return the connection or the JetStream context, and its methods `AddReconnectHook` and `ConfirmMarkedBy`, which hand the connection to the callback they take.
Generated `dispatch-module-order-*` depguard rules refuse imports that violate the module order declared by the notes under `.dispatch/architecture/`.
The configuration checks generated Go files too (`linters.exclusions.generated: disable`), because modules hold generated files such as `dispatchwire/events`.
No rule reads a test file.
A new denied import or raw handle fails the target, and with it the lint job and `ci-ok`, on the pull request and in the merge group.
For the fixed Envoy-boundary rules, a file that still has a denied import or handle is excluded by its path and by a `text:` that names only the packages it imports or the handles it uses, one rule per linter, with a comment naming the issue that removes them: a new denied import or a new raw handle in that file still fails the target, and the pull request that removes one takes it out of that text and deletes the exclusion with the last one.
For the module-order rules, exclusions are generated from `cmd/dispatch-modules/baseline.txt`.
The root `.golangci.yml` stays the quality report's, which blocks nothing (`.github/ci-notes/ci.md#the-quality-report-in-the-lint-job`), so the boundary target changes none of the report's counts.

Each rule names its own files in the configuration, not through the step's package patterns alone, so a rule keeps to its files whatever the step loads.
`dispatch-reaches-envoy-through-public-packages` has a `files` list: the files under `internal/dispatch` and `cmd/dispatch`, less `$test`.
Each generated module-order rule names its module's claimed paths, less any more specific claim of another module, and less `$test`.
`forbidigo` has no list of files, so two exclusion rules, each matching that rule's own message, set its files: one drops its findings outside `internal/dispatch/` and `cmd/dispatch/` (`path-except`), and the other drops those in a `_test.go` file (`path`).
Another `forbidigo` rule, with a message of its own, keeps its own files.
The configuration sets `run.tests` to false, which keeps the step from loading and type-checking the test files while no rule reads them; a rule set that reads test files turns it on, and these rules leave the test files out by their own file lists either way.
While `run.tests` is false, the `path` scope rule matches no finding (and `path-except` matches none where no package outside Dispatch's server uses a forbidden handle), so golangci-lint's warning that such a scope rule is unused names no stale exclusion.

It is a target of the existing lint job, not a job of its own, so it adds no checkout or runner.
The plan requests it on pull requests and merge groups, and Bazel's cache decides whether it runs.
An audit-mode run runs it again, as it does the other lint targets.
It is in `lint-base`, whose `--test_env=CI_BASE_SHA` makes its key follow the base (#the-commit-a-change-is-measured-against), and it inherits `GITHUB_EVENT_NAME` from the Bazel command's environment (`env_inherit`), so the event is in its key and in no other target's: the mode script below reads both, the event and, on a pull request, the base.

The target reads golangci-lint's version from `tools/quality/internal/tools/golangci.go#GolangciVersion`, the quality report's pin, so the repository keeps one pin, and refuses a missing version with an `::error` on that file.
It finds the pinned module's tree in the module cache with `go list -m`, which may fetch version metadata.
When that names no tree, it runs `go mod download` and looks up the tree again, as `packages/envoy/scripts/forced-order.sh` finds nats-server's.
It then builds `./cmd/golangci-lint` there with the Go SDK the target holds, `GOWORK=off` and `GOFLAGS=-mod=readonly`, so the module's own go.mod and go.sum pin every dependency and nothing writes to the cache.
`go install <package>@<version>` would also look up the module's latest version for a deprecation notice, and no module cache answers that under `GOPROXY=off`.
A build from a module tree reports its version as `(devel)`, and `prove` (below) refuses a golangci-lint whose `version --short` is not the pinned release, so the build stamps the release with `-X main.version`, beside `-X main.date`, without which golangci-lint reports the module's version.
The binary goes in the test's temporary directory, not the quality report's cache.
The target is listed among the runtime fetchers in `bazel/fetch/targets.json` and holds its outage-drill marker.

Next, the target runs `../../.github/scripts/dispatch-modules-mode.sh`, which prints the check it chooses and why, and then three commands from `packages/envoy`: `go run ./cmd/dispatch-modules check` or `check --exact`, `go run ./cmd/dispatch-modules prove --golangci-lint "$golangci"` with the binary it built, and that `golangci-lint` with `-c .golangci-boundaries.yml` over the patterns that `go run ./cmd/dispatch-modules patterns` prints.
It records each of those commands' statuses and fails at its end when any failed, so one run shows every failure; where `patterns` fails or prints nothing, the target prints an `::error` and does not run the lint.
A failure of the version read, the build or the mode script fails the target before those commands run.
`prove` runs golangci-lint over two scratch trees before the lint itself, so the target takes Bazel's long timeout.

Each Dispatch Go package belongs to one module note, `.dispatch/architecture/dispatch-<module>.md`: the most specific claim of the note's `paths`, or of a note under it, holds the package, and the note's `depends_on` names the modules that its packages may import, directly or through their own `depends_on`.
`go run ./cmd/dispatch-modules write` writes the module-order rules and an exclusion for each line of `cmd/dispatch-modules/baseline.txt` between the markers of `.golangci-boundaries.yml`, writes `internal/dispatch/tables/lint-packages.txt` whole, and rewrites the baseline with its lines sorted.
`check` writes nothing.
It fails on the notes' order problems, on a Go file that does not parse, on a Go file under `internal/dispatch`, a `cmd/dispatch*` or `dispatchwire` that no module holds, where the committed list and `write`'s cover different packages that the lint must load, where the committed sections decide a file otherwise than `write`'s rules and exclusions, and on a refused import that no line of the baseline holds.
It warns, and its status stays, on what a move leaves and the next `write` drops: a pattern of the list that covers no package that the lint must load, and a line of the baseline that no import needs.
`check --exact` also fails where a byte of a generated section, of the list or of the sorted baseline differs from `write`'s.
`prove` plants the proof's rows, each a fixture package of one import (an import for each ordered pair of modules, each nest of claims and each fixed rule among them), in two scratch trees copied from the notes and the tracked files of `packages/envoy`, makes each tree's rules with `write`'s code, checks with `go list` that each planted file loads, runs the given `golangci-lint` over the fixture packages, and fails where a reported refusal differs from the one its row expects.
It refuses a `golangci-lint` of another release than `GolangciVersion`, and takes both the stock version string and a custom-gcl build's, so the proof runs the linter that the lint runs.
The lint runs over the patterns of the list that cover a package: for a pattern whose directory a move left absent, `go list` gives an error package, which golangci-lint would report as a load error.

The mode script chooses the check by the event and by the diff from the first parent of the commit the run checked out, which on a pull request is GitHub's merge commit, whose first parent is the base, the commit CI_BASE_SHA names (#the-commit-a-change-is-measured-against):

| Event | The change | The check |
| --- | --- | --- |
| `pull_request` | a move: it adds a file `tools/moves/registry/<id>/manifest.json`, and the head holds `tools/moves/registry/registry_test.go` | `check` |
| `pull_request` | no move, and it changes `packages/envoy/.golangci-boundaries.yml` or `packages/envoy/internal/dispatch/tables/lint-packages.txt` | `check --exact` |
| `pull_request` | no move, and it changes neither | `check` |
| `merge_group` and every other event | any | `check` |

A move's map renames the generated entries and runs no `write`, so a move's head is held to the decisions, and a head that changes an output is held to the bytes.
A manifest's name alone makes no move: `tools/moves/registry/registry_test.go#TestRegistryMoves`, run by `//tools/moves/registry:registry_test` in the `arm64-registry` configuration, holds each registry directory that a head adds to its map applied to the merge base, and without that test an ordinary pull request could add a manifest to skip `check --exact`.
On a pull request the script fetches the first parent with `.github/scripts/fetch-depth-if-shallow.sh --depth=2`, as `.github/scripts/edited-migrations-base.sh` does, and fails with an `::error` when it cannot read that commit, rather than fall back to `check`; the target runs it in the checkout, outside the sandbox, and is tagged `requires-network`.
A run of the target outside CI passes the event itself (`GITHUB_EVENT_NAME=push bazel test //.github/scripts:dispatch_envoy_boundary` runs `check`): the script refuses to run without one.
`.github/scripts/dispatch-modules-mode.test.sh`, the target `//.github/scripts:dispatch_modules_mode_test` that the arm64 configuration's `test/test` set holds (`//.github/scripts:all`), holds each row in fixture repositories cloned one commit deep, as `actions/checkout` leaves a run's tree.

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

The target's `data` is the one list of what it reads: each input of its commands that can change a refusal or a check's result.
`check` reads every non-test Go file of the `packages/envoy` module, whatever its build constraint, so the target holds the `go_files` of the module's packages (`//packages/envoy:go_tree`, which `bazel/tree-aggregates.sh` writes), not the sources of its Go libraries: `bazel/go/defs.bzl` says why the two differ.
The Go rules and handwritten packages share that filegroup convention through `bazel/go/defs.bzl#all_files`.
`bazel/tree-aggregates.sh` holds each aggregate to the packages under its directory, so a package added there fails the tree-aggregates-complete case of `.github/scripts/ci-bazel-jobs.test.sh` until the script writes it in, and then reaches the target: a package added anywhere in the module changes what `check` decides, since the test-support rule denies each package of test support there.
The target holds `//tools/moves/registry:moves`, each move's map and the registry's `registry_test.go`, because the mode script reads them to choose `check` or `check --exact`, so a cached result's check is the one its head chooses; a map changes no refusal, and a move's Go files are in the target.
A change to any file the target holds gives it a new key, a change to a test file under Dispatch's server too, though `run.tests: false` keeps golangci-lint from loading it; the Go test targets, which hold the test files, check that a package with a changed test file still loads.

## Why every Biome step prints every warning and error

Every step that runs Biome over a tree links here, and each but lint's whole-tree check carries `--diagnostic-level=warn --max-diagnostics=none`.
Biome prints 20 diagnostics by default, and infos count among the 20, so the error that fails a step can be one it does not print. #5195's lint run (https://github.com/cybermonklabs/legion/actions/runs/45179104499/job/137708378563) printed 20 infos, then `Diagnostics not shown: 17.` and `Found 1 error.`:
the error, a formatting error in packages/envoy/internal/dispatch/api/testdata/visual-shot-reads.json, was among the 17, and the log did not name it.

`--max-diagnostics=none` removes the limit.
`--diagnostic-level=warn` leaves out the infos, and an info fails no step:
of Biome's flags, only `--error-on-warnings` makes a diagnostic below an error fail, and it makes warnings fail, not infos.
The level must not go above `warn`.
Biome counts only the diagnostics the level keeps, so with `--diagnostic-level=error
--error-on-warnings` a tree whose one fault is a warning exits 0, where the step without the level exits 1.

Lint's whole-tree check runs .github/scripts/check-biome-tree.sh, which passes `--max-diagnostics=none` and no `--error-on-warnings`.
Biome does not read a file of its `files.maxSize` or more and says so in one diagnostic, a warning from Biome 2.4.12 (an info before), while it exits 0;
the script fails naming each such file from that diagnostic, whatever its severity mark.
`--files-max-size` would not stand in for it:
it does not change the limit of a nested biome.json that sets none (packages/claude-envoy's), which stays at Biome's default of 1 MiB.
With the mark read as one exact letter, the pinned Biome's `!` made the script blind to every skipped file:
.github/scripts/check-biome-tree.test.sh's size cases are what failed.

## Why Biome is pinned

Every package.json that names `@biomejs/biome` names it as `2.5.15` exactly, so bun.lock holds one Biome and no install moves it.
These facts set the pin, and a move of it reads each again.

- 2.4.x has a race in the workspace's file sources (biomejs/biome#10268, fixed by #10774 in 2.5.2).
  `insert_source` takes a file source's index from `boxcar::Vec::iter().position()`, which skips slots other threads are still writing and so counts a wrong index; the lookup that follows finds nothing.
  A scan that indexes the three biome.json files at once then fails with "The file …/biome.json does not exist in the workspace" and "the configuration resulted in errors":
  1 of 3,841 Biome steps in 1,000 CI runs (tooling-checks, run 45831764910), and 33 of 1,339,721 runs of that step's command on a tree of only the configs at 2.4.11, against 0 of 1,339,711 at 2.5.15.
  The same miss on any other file the scanner indexes is a warning the scanner drops unless `--verbose`, so that file leaves the module graph for the run, and `noImportCycles` and `noFloatingPromises` read less than the tree:
  two tsconfig.json files did so in one of 336,000 runs with `--verbose`.

- 2.5.2 to 2.5.4 can deadlock when a type-aware rule is on (#10931, fixed in 2.5.5), and
  `noFloatingPromises` is one.

- From 2.5.14 Biome stops type inference at 200,000 types and says so in an internal warning.
  packages/contracts/src/dispatch-api.generated.ts, which `bun install`'s postinstall writes, is past it.
  The file is in .gitignore, but Biome still reads it as a module the checked files import, so biome.json leaves it out with `!!`;
  the whole tree's diagnostics are the same with and without it, less that warning.

- 2.5.15 panics ("path is expected to be under the root") on a file symlink that points outside the project while `vcs.useIgnoreFile` is on (biomejs/biome#12984, fixed in 2.6.9).
  No tracked file is such a link, so the panic is loud where it can happen:
  a change that adds one fails every Biome step until it goes or the pin moves to 2.6.9.
  For this reason .github/scripts/check-biome-tree.test.sh copies the script into its fixtures rather than linking it.
  2.6.9 is not the pin yet: on this tree it checks 6,740 files in place of 3,155 and reports 2,787 errors.

- 2.5.15's launcher, the `bin/biome` script that `bunx biome` runs and that starts the native binary, exits 0 when a signal kills that binary:
  it takes its exit code from the child's exit status, which is null then, so a crash reads as a pass (biomejs/biome#12233, fixed by #12251 in 2.6.0, though Biome's changelog lists it under 2.6.2).
  The repository patches the launcher with that fix (`patches/@biomejs%2Fbiome@2.5.15.patch`) until the pin moves; a move to 2.6.0 or later deletes the patch.

- From 2.4.12 the diagnostic for a file over `files.maxSize` is a warning (`!`), not an info
  (`i`) (biomejs/biome#9980), which .github/scripts/check-biome-tree.sh reads
  (.github/ci-notes/ci.md#why-every-biome-step-prints-every-warning-and-error).

A change of the pin runs `biome migrate --write` and `biome format --write .` over the tree, and
names the open pull requests whose own lines the new formatter rewrites.

## What the changes job copies, and why the order is the point

`changes` copies each upstream row .github/ci-images.yaml names that the package does not hold into ghcr.io/cybermonklabs/legion/ci (.github/scripts/mirror-ci-images.sh), and fills the copy of every tool asset of .github/ci-tools.yaml (.github/scripts/mirror-ci-tools.sh), under one login.
The order is the point: every shard, browser and lint job needs `changes`, so the copy for this change lands before any service, test image or tool fetch reads the package, and `//.github/scripts:check_ci_images_package`, a target of an arm64 shard, reads the package after it.
It runs on a pull request, a merge group and a dispatch, which is every event that can bring a new row in, and skips a fork's run, which gets no `packages: write`.

`check_ci_images_package` runs from the checkout in `arm64-base`, which passes `--test_env=CI_BASE_SHA` only to that check.
The immutable commit is part of this target's native key, not a global environment input for unrelated targets.
The script invokes `edited-migrations-base.sh` in keyed mode with `--main-merge-base` at that same working path.
It fetches the declared commit and main as deep as their merge base needs and exports that merge base as `RECIPE_BASE`, without reading the event: the commit of main under a stacked pull request's branch, and the declared commit itself wherever that is a commit of main.
The [browser publication and pin procedure](browser-image-publish.md#why-only-main-publishes-the-browser-image) defines rule 10's recipe comparison and retained-base-pin exception.
It also defines independent pinning and the stale-pin interval for requested package checks.

The lint configuration's tree-mode image check, `//.github/scripts:check_ci_images_tree`, accepts `${{ matrix.model.postgres && '<pinned image>' || '' }}` in a workflow service.
An empty image starts no service.
The checker accepts only this matrix-flag form and checks its literal against the same pins as an unconditional image.

## Why the changes job holds packages write

`packages: write` is the ghcr.io push, which is `crane copy` for an image row and the registry API call .github/scripts/mirror-ci-tools.sh makes for a tool row, and `contents: read` the checkout.

## The tool fallback proof: what it drives, what it only reasons about, and how to read it when it is red

The live proof of the second source every tool install of this repository has: it faults the hosts the first sources are on, installs every tool through the source .github/ci-tools.yaml names for it, and then serves eighteen corrupted payloads and reads the refusal of every one of them.
It is two targets, `//.github/ci/jobs:tool_fallback_test` in an x86-64 shard and `:tool_fallback_arm_test` in an arm64 one, each a harness that runs the steps of the jobs it replaced (tool-fallback, and tool-fallback-arm with tool-fallback-arm-bazel) as a runner runs a job's steps, each install action whole (`.github/ci/jobs/steps.sh` and the Go command in `tools/cmd/ci-composite`).
.github/ci-notes/ci-job-tool-fallback.md holds the derivation of each step and case, and says in its first lines where a run of the targets departs from the jobs' steps.

It is permanent rather than a scaffold.
A second source nothing exercises rots — a copy nothing fills, a seam a refactor dropped, a digest nobody reads — and the hour of 504s this work answers is the hour nobody wants to learn that in (dispatch://INFRA-1873).
This repository's own principle is that testing means booting and running it, so what says the fallback works on the day the assets are down is a proof that takes them down and installs anyway.

Once the fault is up, no step of the proof needs a GitHub release host to answer.
Every install that must succeed reads a source the fault does not hold — the ghcr copy, npm, PyPI or get.pulumi.com — or, for the Pulumi CLI, whose primary is get.pulumi.com and whose second source is the release asset, the origin serving that release's own staged bytes; the bytes the corrupted cases serve were staged before the fault; and the one case about a binary a third party installed seeds mise's install directory from that staged payload rather than downloading one inside the fault.
The remote cache keeps the result green on every other day: each target holds .bun-version, the manifest, the helper beside it, the Bazel-built ci-composite binary and the actions it installs with (the x86-64 one every file under .github/actions), and not the worker image's Dockerfile, so a change that reaches none of them is served the result a run already passed, and only a change to what the proof reads runs it again.
Both fetch from the network on purpose: they are members of R13's exception class (bazel/fetch/targets.json), and the cache serves their results whole.
.github/scripts/ci-tools-proof.sh is the rig both harnesses drive, and .github/scripts/ci-tools-proof.test.sh holds its ladder-report verb to logs of its own.
The copies this proof reads are filled by the changes job (#what-the-changes-job-copies-and-why-the-order-is-the-point), which every shard needs, so the copy of a new row lands before either target reads it.

THE JOB TOKEN MISE READS GITHUB'S API WITH.
Five of the six install-jj installs of the two targets give the job token to mise, for its GitHub reads, in their second step, as a runner does: three of the four in the x86-64 harness, and both in the arm64 one.
The sixth, base-jj, the install with nowhere to go, fails in its first step, so its second step never reads `github.token`.
Only two of the five reach GitHub with the token, the x86-64 harness's case 5 and the arm64 harness's first install-jj, which both run before the fault.
The fault refuses the GitHub reads of the other three.
ci-composite reads `github.token` from the file that CI_COMPOSITE_GITHUB_TOKEN_FILE names each time it evaluates the expression, and both targets take one env, `.github/ci/jobs/BUILD.bazel#_TOOL_FALLBACK_ENV`, which names one constant path, /var/tmp/legion-ci/github-token.
So a test's key holds the path and never the token, which is in no argument, environment value, data file or runfile of the test.
The shard job writes the token there in a step of its own, before Bazel runs the entry's tests (setup-bazel has already built its helpers with Bazel by then), and no Bazel command's environment holds it.
GitHub discards the job's runner, and the file with it, at the job's end.
The path is under /var/tmp because a linux-sandbox gives each test an empty /tmp of its own and keeps the rest of the host's files readable; the targets keep their sandbox.
Off CI the file is absent, and mise reads GitHub's API with no token, as it did before.
Under `GITHUB_ACTIONS=true` a token that is not there (no file named, or the file absent, empty or only whitespace) fails the install, so no CI run reads the API without the token in silence.
A file that cannot be read fails the install everywhere, and each failure names the path and never the content.
`tools/cmd/ci-composite/main_test.go#TestCompositeGitHubTokenFileBoundary` holds each case against a local API that reports what the step authenticated with.

WHAT THIS PROOF DRIVES, AND WHAT IT ONLY REASONS ABOUT.
Everything a case is read on is driven here: the fault, the origin that stands in for all four sources, the corrupted payloads, and the removals each case makes before it.
One thing is not: oven-sh/setup-bun, the Node action .github/actions/setup-bun's second step pins, which no Bazel test runs.
The harness runs a stand-in of it in its place, `tools/cmd/ci-composite/setupbun.go#setupBunRelease`, which keeps a Bun of the pinned version already at ~/.bun/bin/bun, as that action does, and otherwise downloads the release asset that action downloads, and which reads no Actions cache at all, so every case is a reading of an install and none of a cache.
So what this proof does not drive is that action's own download code; what it drives is the release asset's bytes, setup-bun's second source, and the digest check after either, which are this repository's.

READING THIS PROOF WHEN IT IS RED.
The target's test.log is the job's log as the jobs' were: each step opens a `::group::` naming its command, each step of an install action prints `composite-action: <action>: <step>`, and a step that fails ends the run with `::error::step: <command> exited <status>, so the job fails here`.
The rig's own refusals are `::error::ci-tools-proof:` lines, and the helper's are `::error::ci-tools:` lines, which name the row and the source that served the bytes.

BEFORE YOU PUT A BOUND ON A STEP OF THIS PROOF: A BOUND BELONGS ONLY WHERE FIRING IT IS LOUD.
Each install carries the jobs' `timeout-minutes: 11` as its step's `--timeout 660` (steps.sh hands it to timeout(1)), and a step its bound ends leaves the same outcome behind as a step that failed on its own.
So on a step with no `--continue-on-error` a bound is loud: it fails the run.
On one of the twenty-six installs whose control passes a step whose outcome is `failure`, a bound is silent: a hang would satisfy that control and leave the run green, where the target's own timeout would have failed it.
That is why each of those installs is timed as well as read - the eight with nowhere to go by .github/scripts/tool-fallback-nowhere-controls.sh, the eighteen corrupted cases by `report` itself - and why a new bound on a step some later assertion accepts the failure of needs the same treatment or none at all (dispatch://INFRA-2605).

## The arm64 half of the tool fallback proof

The same two halves of the Bun install, proved again on an arm64 runner, by `//.github/ci/jobs:tool_fallback_arm_test`.
.github/actions/setup-bun's third step selects a row from `uname -m` — `bun-linux-aarch64` there — and reads .github/ci-tools.yaml through .github/scripts/ci-tools.sh, which needs python3 with PyYAML.
What this half adds is the install from npm when the release asset serves nothing, which nothing else drives on arm64 and which the arm64 leg of .github/workflows/release-envoy-listener.yaml would otherwise meet first, on a push to main and so only after a merge.
It proves both halves: the healthy path, where the release asset serves Bun and the action's fourth step holds it to the aarch64 row, and the npm path, under the fault the x86-64 proof uses, where the release hosts answer nothing and the second source serves the same binary.
Each half ends in a reading of what the runner holds: the machine, the version, the path, the row's own pins, and what ci_tools_verify reads that binary as against the row.
The npm half says which source served it as well, because neither the version nor the digest can: the release asset and the npm package are one binary by design, so a run where the release host answered after all would read exactly as a run where npm served.
What says it is the fault proxy's own 504 for github.com after the probe, the refusal that sent the install to its second source.
The stand-in of oven-sh/setup-bun reads no Actions cache (#the-tool-fallback-proof-what-it-drives-what-it-only-reasons-about-and-how-to-read-it-when-it-is-red), and the npm half takes ~/.bun/bin away before its install all the same, so no Bun the healthy half left behind satisfies it.
After the Bun halves it proves the other arm64 rows the same way: crane-aarch64, changie-aarch64, mise-aarch64, jj-aarch64 and elan-aarch64, each installed once from its release asset and once under the fault, where each must read its ghcr copy and each install's own 504 is read after a probe of its own.
`setup-bazel`'s arm64 rows (bazelisk-aarch64 and bazel-aarch64) are proved the same way by the steps of tool-fallback-arm-bazel, the second job the target runs, with a RUNNER_TEMP and a HOME of its own, as a second runner had.

## The browser suite's targets in this router

Every browser row of the Dispatch suite runs in a Bazel target of `packages/dispatch/BUILD.bazel`; full runs request them all, while an ordinary pull request's push holds back both the full suite (`dispatch-browser`) and the embedder preview (`dispatch-browser-pr`) whatever labels it carries, and a request of either source at the pull request's head runs it (#requesting-a-held-back-suite-at-a-pull-requests-head).
The x86-64 shard entries hold the full lane's shard legs (configuration `x86-64-browser-full`, as many as `packages/dispatch/BUILD.bazel#_SHARDS` says), and the `browser` job's four entries hold the alone, multiprocess, embedder and visual legs (configurations `browser-alone`, `browser-multiprocess`, `browser-embedder` and `browser-visual`).
No step of those jobs builds, places or starts anything for a leg: each target holds the Go binaries and the dashboard it serves, places them in the checkout, starts its stacks' Postgres and a shard leg's file store from pinned images, and writes its reports under its test outputs, which the job's kept test logs carry (.github/ci-notes/dispatch-browser.md#what-a-browser-target-runs).
A leg fails where its run failed, and also where its rows do not match: a shard or alone leg's own check (.github/scripts/dispatch-browser-own-check.sh) holds the unique row ids of its blob report to the row count its run printed, and fails where they differ, the report is missing or a shard leg's row lists are (.github/ci-notes/dispatch-browser.md#why-a-shard-or-alone-leg-counts-the-rows-of-its-blob-report); the embedder, multiprocess and visual legs hold each Playwright run's rows to the `--list` of its declared selection, and fail where they differ, the listing failed or no row passed or was flaky (.github/ci-notes/dispatch-browser.md#why-the-embedder-multiprocess-and-visual-legs-count-their-rows-against-their-listing).
Each shard entry then uploads its full-lane targets' row lists and compares the six legs' lists once it sees them all, so a row that no leg ran, or two legs ran, fails the entry whose upload the run lists last (.github/ci-notes/dispatch-browser.md#why-each-shard-entry-compares-the-full-lane-shard-targets-row-ids).
The `browser-report` job merges what the targets that ran wrote (#the-browser-report-job).

The full lane holds every row the former pull-request lane and reference rows held.
Those two former lanes have no targets (the plan of dispatch://INFRA-7803, departure 6).
A trusted approval of a large pull request requests both sources once, at the approved head (#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).
A requested browser target keeps the same configuration and cache key on a pull request and a merge group.
`.github/workflows/dispatch-browser.yaml` is no longer called from here: `dispatch-browser-nightly.yaml` calls it on main to request the full lane every night, with the same configurations' flags and no remote cache reader (.github/ci-notes/dispatch-browser.md#the-nightly-full-lane).

## The gorilla/websocket hold

The root go.work is the one list of Go modules (packages/daemon, packages/envoy, packages/envoy/infra and tools), so every go command of the repository selects versions in one resolution, and Bazel's go_deps reads the same go.work (its `go_deps.from_file` line in MODULE.bazel):
go and Bazel build with the same version of each module.
One module is held below what the requirements select.
github.com/gorilla/websocket stays at v1.5.4-0.20240701034025-d67f41855da4, the version the pinned ygo fork requires (packages/envoy/go.mod, the comment above its ygo replace).
The daemon's k8s.io/client-go requires v1.5.4-0.20250319132907-e064f32e3674, which the version selection would take, and with it ygo's closing handshake ends on a reset (the fork's RELEASE_NOTES.md).

`replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4`
holds it, written where each kind of build reads it:

- The root go.work, for every build in the workspace:
  CI's Go jobs, the issue pods' checks, the daemon's release builds, the release builds of envoy-listener and agent-secrets (.github/workflows/release-envoy-listener.yaml runs them in packages/envoy, under the root go.work), and the worker image's go and go-notices stages (packages/daemon/docker/worker.Dockerfile copies go.work).
  go_deps applies a go.work's replace after its version selection, so Bazel's targets build the held version too.

- packages/envoy/go.mod, for the builds with no workspace: the server image
  (packages/envoy/docker/Dockerfile copies packages/envoy and no go.work) and the GOWORK=off builds
  of .github/scripts/build-envoy-command.sh.

- packages/envoy/infra/go.mod, for the heldport wrapper image's build in module mode.

- packages/daemon/go.mod, for a build of the daemon with no workspace, though no shipped one runs so.

A requirement alone would not hold it: `go work sync` writes the version the workspace selects into each module's go.mod, which a build with no workspace then selects.
A replace is not synced.
In every one of those modes `go list -m github.com/gorilla/websocket` prints the held version after its `=>`.
The daemon itself links no package of gorilla/websocket (`go list -deps -test ./...` in packages/daemon names none), so the hold moves what packages/envoy and packages/envoy/infra link, not the daemon.

The hold ends with a fix of ygo's closing handshake for the newer gorilla, cut in
cybermonklabs/ygo: then the four replace lines go, and the selection takes the newer version again.
An envoy test that fails at the held version is fixed in envoy or in the fork, never by a second
resolution: a go.work of a module's own would give go a version selection that Bazel's one go_deps
cannot follow.

## What envoy-go-race-impossible runs in its plain run

The pattern set from envoy-go/race-impossible (the configuration arm64-pg-stat of .github/ci/configurations.json) runs the tests the race detector makes impossible that hold no bound on the wall clock, which the race job of each of these packages therefore cannot make, so envoy-go keeps a plain run of exactly them:
internal/bus counts HoldsSeed's allocations, which the race runtime's own allocations would be counted into;
the API's priorities read's four tests run over a corpus of production's counts (15,771 issues, 699,947 events), whose seed is heavy work, and the bound's test prints read times, which the detector stretches;
the API's read route judges a document of 1 MB in bounded work (TestTheReadRouteJudgesADocumentOfOneMebibyteInBoundedWork, spec_form_bound_plain_test.go), a ratio of the judging thread's CPU time and of the process's heap allocation between a broken document and a clean one, which the detector's shadow memory and instrumentation change;
and the documents package measures the heap a room keeps, which the detector's shadow memory and instrumentation move, and holds two regressions at a size that cannot shrink:
an upload past the decode cap of 1 << 20 items (TestAnUploadPastTheDecodeCapRebuildsTheDocument), which took 150.3 s and peaked at 1.6 GiB under the detector, and a settlement that stamps 150,000 blocks, more than ygo's default pending queue of 100,000 (TestASettlementStampsMoreBlocksThanYgosDefaultQueue), which grew the binary by about 2.7 GB under it.
Neither of the two starts a goroutine of its own, and the parallel tests of their code stay in the race build.
Those are out of the race build altogether (//go:build !race), and the two render-reuse storms run fewer seeds and fewer edits under it (raceEnabled), so this is their full-size run.
The API's two tests of the work of the walks of the list of terms read raceEnabled too:
the race build walks each of their sizes and holds what each walk found, and the API's target in the pattern set (`api_norace_test`) counts each walk's statements in a build of the package's tests with coverage counters (spec_form_terms_counted_test.go), on the service's Postgres, and runs the 1 MB bound.
On the same Postgres it runs the API's three tests of the fill of the fields priority_members stores (`//go:build !race`):
the priorities read keeps its answer while the fill runs, and answers as the walk over a row of an issue gone before it, on the corpus of production's counts its binary builds (priority_read_fields_fill_test.go), and the cost of an append beside the fill, which skips unless DISPATCH_APPEND_COST is 1 (priority_members_append_cost_test.go).
The API's second target in the pattern set (`api_pg_stat_test`) runs the four on the Postgres the job's step "Start a Postgres that preloads pg_stat_statements" starts (DISPATCH_PG_STAT_DATABASE_URL, which the target's env names as its server's variable, storetest's DatabaseURLFromEnv):
the bound's test reads each statement's database time from pg_stat_statements, which a server loads only at its start, and the service starts on the one command line every Postgres service is held to, which preloads nothing.
The four assert no time: the bound's test holds the answers of the reads it times, their shape under each plan (the statements, the round trips and the event probes) and each form's buffers on the generic plan against the plan for its values, and prints their times, which c-both-forms' step, outside CI, holds to the bound, and the other three hold answers, walks and buffer ratios on clones of the corpus the first of them builds once per test binary (storetest.OpenFrom), so they run in its go test, on the same server.
On a four-CPU build pod (c4d-highmem-8, INFRA-5791), the bound's test (TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan) took 93.7 s for the corpus's build and its 840 reads, TestThePrioritiesReadKeepsItsPlansWithAProjectNamed 3.2 s, TestThePrioritiesReadWalksIssuesOnceOnTheCorpus 42.2 s and TestThePrioritiesReadAnswersAsTheMergeBaseAnswers 12.3 s, 151.4 s for the package's run.
The documents package's target runs under Go's cleanup detector (`GODEBUG=checkfinalizers=1`), as `envoy-go-race-docs`'s run of the rest of it does, since it is the one package that registers a cleanup.
The rows of that run that a load on the runner can fail (the xid window tests, the xid rig, the API's issue-list bound and the auth service's restart storm) run alone in `envoy-go-alone`.
The 1 MB bound stays here: its heap ratio reads only its own process's allocations, and its CPU ratio measured 1.1 times the work against its bound of 3 with all four test binaries running at once.
The test binary runs it, a serial test, before any parallel test of its package starts.
The API's mention sender claim model is out of the race build too and runs in the configured pattern set from `envoy-go-claim-model`, not a job of its own.
The API's source guards and `one_expression_guard_test.go` beside them carry that tag as well and run in `//packages/envoy/internal/dispatch/api:api_source_guards_test` under the `arm64-timeout-900` configuration.
`.github/scripts/go_name_lists.py` (rule 3) checks that every `//go:build !race` test and every `raceEnabled` test of a package in a race unit is covered by a plain unit, so a test added to either and missing from a plain target fails CI naming it.

The configuration arm64-pg-stat's four targets (`bus_norace_test`, `api_norace_test`, `api_pg_stat_test` and `docs_norace_test`) need not share one `bazel test`:
bazel-shards splits the arm64 labels over the arm64 shard entries, and each entry runs its share of them in one `bazel test` of its arm64-pg-stat group.
That `bazel test` runs the targets it is given at the same time, as Bazel does when no `exclusive` tag holds one apart.
That is safe because none of their tests holds a bound on the wall clock, and the rows that a load on the runner can fail stay in envoy-go-alone, as above.
Each moved row is still a serial test in its own test process, so no other test runs in that process while the row reads its heap or its thread's CPU time.
Each target keeps its own `test.log` and `test.xml`.
It keeps its own `-test.run`, GODEBUG and database URL, and runs under the configuration's 8-minute `--test_timeout`.
The test timeout is derived in [the targets' timing note](ci-job-envoy-go.md#why-the-race-impossible-targets-have-an-eight-minute-test-timeout).
`bazel test` names each target that failed and fails its group if any did, and the shard job fails with that group.
Where the four share an entry, the pg-stat target's 223 s runs beside the others in that group rather than after them.

## Why every shard job starts a second Postgres

The priorities read's four tests over its corpus of production's counts run on a Postgres that preloads `pg_stat_statements` (`//packages/envoy/internal/dispatch/api:api_pg_stat_test`):
the bound's test reads each statement's database time from it, and INFRA-5791's checks run the four on such a server.
A server loads that module only at its start, and the job's Postgres service starts on the one command line `.github/scripts/postgres-service-settings.sh --command` prints, which `check-workflow-files.sh`'s rule 7 holds every Postgres service to and which preloads nothing.
So each shard job's step "Start a Postgres that preloads pg_stat_statements" (`.github/workflows/ci.yaml`) starts one more Postgres, from the service's own image, which the runner already holds, on port 5433, with the settings those checks name, and holds it to preloading the module before Bazel runs;
`api_pg_stat_test`'s configuration names it in DISPATCH_PG_STAT_DATABASE_URL.
A shard starts it whichever labels the plan gave it, since any arm64 entry can hold that target.
Its 3 minutes bound the seconds a server takes to start.

## Why envoy-go-alone pulls no test image

The `envoy-go/alone` pattern set in `.github/ci/configurations.json` runs no row that starts a container.
Its `arm64-timeout-600` configuration sets no `TESTCONTAINERS_RYUK_DISABLED` and no build tag, so the NATS rig's `natslive` container half is not compiled.
The starters of the two rigs an untagged build can link, internal/testpg's `URL` and internal/tests3's `Start`, have no caller in these rows' packages.
No target adds the old job's image pull: at main it cost 7 to 8 s per run (jobs 140853846659 and 140850239615 of runs 46104362970 and 46103162044).

## The envoy-infra module, its workspace and its live tests

The envoy-infra Pulumi plugin's module (packages/envoy/infra).
The root go.work binds it with packages/daemon, packages/envoy and tools, so every go command of its targets runs at the one resolution of the repository, as Bazel does (.github/ci-notes/ci.md#the-gorillawebsocket-hold).
The pattern set from envoy-infra-build (configuration arm64-race-1800) holds every target of the module under the race detector, its vets of the files behind the live-test tags (pulumilive, natslive) among them, as linux and as darwin compile them; its unit tests start no container.
The same set requests the quoted-path proof of the gcp fixtures, `//packages/envoy/infra/scripts:quoted_path_control_test`: one head sample of their named tests under each TMPDIR forcing (a space, a single quote and a question mark), with each sample's events kept among the target's undeclared outputs (packages/envoy/infra/README.md).
The one from envoy-infra-go (configuration arm64-natslive-infra, `--config=natslive`) runs the natslive files of core, seed and gcp against real nats-server and Postgres, on testnats.Image, testnats.HubImage and testpg.Image, with `--test_timeout=1500` (25 m), so a hung test prints the dump that names it.
The gcp natslive tests pull no image: they install helm, nats-server, the config reloader and the exporter with `go install`, at the versions the clustered hub runs, and render the bundled chart from the path in the hub's registration.

## The checks whose subject is text: each module's internal/textcheck package, the Dispatch

The checks whose subject is text: each module's `internal/textcheck` package, the Dispatch API's static source checks, which read the module's own source, and the two pure pins of `packages/daemon`'s supervise table.
The pattern set also holds each test whose data is the whole tree (`//:tree`) and that lint does not run itself, in a target apart from its package's other tests, so a change anywhere runs those tests and not the rest of their package.
None of them opens a database, starts a container or needs `bun install`;
they run in the pattern set from text-checks (configuration arm64-timeout-900), so in an arm64 shard entry, which starts the Postgres and NATS services as every shard entry does.
The three Go lanes (`daemon-go`, `envoy-go` and `envoy-infra-build`) exclude those targets from their units (`.github/scripts/go_name_lists.py` holds the split targets in step).
Those targets depend on the trees they walk, so a change to a checked text reaches them, and every change reaches the whole-tree tests.

## The race lane: what it runs, why it is three jobs, and what is not in it

The race lane: delivery (its intake handler reads the routing settings the poll loop publishes, from NATS's delivery goroutine), the Dispatch store (the pool's one-connection guard, and the hold mark of its own each concurrent read takes), the bus (two connects on one SOCKS5 dialer record each dial's error in one record and read it back, TestConnectsSharingADialerRecordItsLastError), the listener, where the role claim watcher, the session and interest watchers and the request handlers meet, with the role claim view, its lock and its epoch in the registry store and the watchers' completeness and rescans in kvwatch (INFRA-141), the session cache, whose reads take its shared lock beside watcher writes and the expiry timer's callback as kvwatch's resume point is read while a replaced watcher still applies, natscred, whose service keeper probes with the connection's options while internal/bus may be setting its handlers (natscred/probe_race_test.go, which only the race build compiles, so this lane is its one run), the NATS auth service (internal/cipher/natscallout), which starts a goroutine per request from nats.go's delivery callback, counts those waiting for a decision slot and waits them out at Close, the sign-in code flow (internal/oidc), whose sign-ins and refreshes use one shared x/oauth2 config at the same time (TestCodeFlowGrantsUseTheDiscoveredConfigWithoutARace checks that use for a data race), the Dispatch API and the document service - all under the race detector.
A read that walks a live document without its lock races the room's peers, which no ordinary run shows:
envoy-go's unit-test step runs without -race (LEGION-499).
The lane sits beside envoy-go because -race runs these packages several times slower, and each job carries a package deadline of its own, since go test's ten-minute default is a whole package's.
`envoy-go` runs none of these packages plain except the NATS auth service, whose skips its unit legs count, and the test NATS servers:
its `envoy-go/legs` unit subtracts every other package of the race lane, and `envoy-go-race-impossible` / `envoy-go-alone` run the handful of `//go:build !race` and `raceEnabled` targets that the race detector makes impossible or shrinks, held complete by `.github/scripts/go_name_lists.py` (rule 3).
The lane is three jobs: envoy-go-race (delivery, the Dispatch store, the bus, the listener, the registry store, the session cache, kvwatch, natscred, the NATS auth service, the sign-in code flow and the test NATS servers), envoy-go-race-api and envoy-go-race-docs, whose notes, .github/ci-notes/ci.md#why-the-document-service-runs-alone-under-the-race-detector, say why the document service runs alone.

api then sat apart, on a runner of its own, because isolation is what made it fast:
sharing a runner, the race binaries contended for the four vCPUs, and alone api fell from 1099.487 s to 746.718 s.
The packages left in envoy-go-race shared one runner until their sum, about 4,000 s of package time over four slots, set that job's 20 minutes;
they then ran in six legs, a runner each, the listener's tests split over two of them and the Dispatch store's over two more.
Their targets now run in the numbered arm64 shard entries, which the plan makes with `--shards-arm64 4`.
Running a heavy package apart also read its seconds as its own job's, and left the others' numbers standing when one was red.

envoy-go-race-api's tests drive the Dispatch store, so its job carries the lane's Postgres
service.

pmdoc is not in this lane: its tests run plain only, in envoy-go's unit-test step (INFRA-1408).
It sat here because LEGION-571's flakes - pmdoc's own under -race and load, not a race in production code - cost three review rounds when nothing ran the package under -race before a PR claimed it.
Its product code is still race-instrumented wherever a race job compiles it, since envoy-go-race-docs imports pmdoc;
what went is the second, race-built run of pmdoc's own tests.

No job of this lane installs Bun: the API's TestAReadingIsAChildNodeOfTheDecisionItReads runs this tree's dispatch command under the pinned Bun, which `api_test` holds as a tool (bazel/tools/defs.bzl), with @bun_deps' install in the checkout.
pmdoc's Go tests read committed fixtures without Bun; the fixture check and the differential that uses the browser editor run in envoy-go-build.
The delivery, bus, natscred and auth service tests run NATS in the test process (internal/testnats), so no job here needs a container runtime of its own.

Delivery, the Dispatch store, the bus, the listener, the registry store, the session cache, kvwatch, natscred, the NATS auth service, the sign-in code flow and the test NATS servers share this runner.
The Dispatch store's tests take their databases from `packages/envoy/internal/dispatch/store/store_test.go#testDatabaseURL` and delivery's from storetest.Open (`packages/envoy/internal/dispatch/store/storetest/storetest.go#Open`), each of which reads DISPATCH_TEST_DATABASE_URL and skips without it, and `packages/envoy/cmd/listener/dispatch_resolution_test.go#migratedDispatchDatabase` gets its database through internal/testpg, so the job carries the lane's Postgres service;
the registry store itself is the NATS KV view, and natscred's, the auth service's, the code flow's and the test NATS servers' tests open no store, so they need none.

`packages/envoy/internal/dispatch/store/search_text_test.go#TestSearchTextKeepsEveryLexeme` reads
a fixed corpus, testdata/search-corpus, which the store's test target names in its data.
A change to Markdown elsewhere in packages/envoy does not reach the store's tests through it.

## The mention sender's claim model alone, on a runner of its own

The mention sender's claim model alone, on a runner of its own:
its search takes every core the runner has for as long as it runs, which beside envoy-go's other steps would put its minutes on theirs and theirs on its deadline.
Its rules' test opens the store, so the job carries a Postgres service.

## Why the document service runs alone under the race detector

The document service alone, under the race detector, with a deadline of its own.
It is by far the slowest package of the race lane - 1773 s of the 1842 s the first step of envoy-go-race spent on main at 14d907b6 (job 123461966609) - and sharing a 30-minute step with the other five groups left it no headroom:
that step died on go test's own deadline at job 123503246603.
Its own filter is the closure of this one package, not packages/envoy/**, so a change elsewhere in the module does not start this job.
No Bun: no test file here runs it, and no job of this lane installs it.
It runs under -race because a read that walks a live document without its lock races the room's peers, which no ordinary run shows (`packages/envoy/internal/dispatch/docs/live_read_race_test.go#TestReadsOfALiveDocumentRunBesideItsPeers`, LEGION-499).

The same run is the package's run under Go's cleanup detector:
GODEBUG=checkfinalizers=1 makes the runtime report a cleanup or a finalizer whose closure or argument reaches the object it is attached to, a cycle that keeps that object alive for the life of the process, and that is the defect that held this package's memory (dispatch://INFRA-1085).
This is the only package of the repository that registers a cleanup, so no other job needs it.
The detector is the runtime's own bookkeeping and runs beside the race detector in one process, so no job runs the package again for it:
the job envoy-go-docs-finalizers that ran all of its tests a second time, plain, for this detector alone (994.286 s, job 137289139624, against 1770.949 s for this run, job 137289139255) is gone.
The package's TestMain count of the services its tests left alive, which that job ran with -v to print, prints here too, since -json streams the binary's own output (`docs: 1286 services
built, 0 still alive` in job 137289139255), and fails the run as it did there.
What the race build cannot run or runs shrunk runs plain, under the cleanup detector too:
the room-memory bounds, the upload past the decode cap, the settlement that stamps more blocks than ygo's default queue and the full-size render-reuse storms in envoy-go-race-impossible's step "Test what the race build cannot run at all or at full size", and the xid window tests, whose gap bound only a plain build judges, in envoy-go-alone's step "Test the xid window rows, the API's issue-list bound and the auth service's storm, alone", on a runner nothing else loads.

## The real-process memory tests, and why they are a job of their own

The real-process memory tests (packages/envoy/cmd/dispatch/memory_test.go, LEGION-481):
each row starts a Dispatch server, drives it over HTTP and the document websocket and reads its resident memory from /proc, and together they run past go test's default ten-minute deadline, which took envoy-go red at 600 s (run 37116639565).
They build only under the `memory` tag, which the configuration sets with `--config=memory`, so envoy-go's unit run leaves them out and this job runs them with a deadline of its own (`--test_timeout`).
It runs only the tests the tag adds: the tagged build of the package's test target holds its untagged tests too, which envoy-go's unit has run already, so the configuration's `tag` (arm64-memory in .github/ci/configurations.json) makes `bazel-shards plan` give it a --test_filter of the names the tag adds, read off the source when the plan runs (taggedFilter, tools/bazelci/cmd/bazel-shards/tagged.go).
The plan fails where the tag adds no test, so no run takes an empty filter, which would run every test.

The same configuration runs the CI store's memory test the same way, under the same tag and with its names in the same filter.
The test, in packages/envoy/internal/cistore/heap_bound_test.go, fills a CI bucket of 53,232 and then 106,464 records of 116 check runs each, 3.3 GB on disk, on a NATS server it runs in a child process, and reads the store's live heap and the test process's resident memory at each count.
Its bucket would hold up envoy-go's unit leg, which runs the package's untagged tests in about 25 s, for minutes;
its fill fits this job's runner, ubuntu-24.04-arm, with 4 CPUs, 16 GB of memory and 14 GB of disk for a public repository, whose Dispatch tests have ended by then.

## The Dispatch server's two-process tests

The two-process tests (packages/envoy/cmd/dispatch/multiprocess_test.go, INFRA-66):
each row starts two real envoy-dispatch processes against one Postgres and one NATS - which is what production runs - and drives them over HTTP, their own logs and NATS's own consumer and stream reads.
They build only under the `multiprocess` tag, so envoy-go's unit run leaves them out, and they are a job of their own for the reason dispatch-memory is:
envoy-go's unit step runs under go test's default ten-minute package deadline, which the memory tests already took red at 600 s (run 37116639565), and one row here waits out a durable hand-over or a maintenance loop's tick, tens of seconds each.
Each row's NATS runs in its own test process (internal/testnats), so the job needs no container runtime of its own.
It runs only the tests the tag adds: `-tags multiprocess ./cmd/dispatch` would run the package's untagged tests a second time, envoy-go's unit step having run them already, so the configuration's `tag` (arm64-multiprocess-dispatch) makes `bazel-shards plan` give it a --test_filter of the names the tag adds, read off the source when the plan runs (taggedFilter).
The plan fails where the tag adds no test, so no run takes an empty filter, which would run every test.
The rows run beside each other, up to the package's eight process slots at once (cmd/dispatch/process_slots_test.go):
run one after another they took 13 minutes, nearly all of it waiting, with the runner's four cores 91% idle.

## The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts

The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go):
each row starts an envoy-dispatch of an earlier build and one of this tree against one Postgres and one NATS, which is what a rolling release runs, and drives each build's CLI, stored documents, document socket and bus traffic against the other (cmd/dispatch/README.md, "Two builds at once").
They build only under the `twobuild` tag, a configuration of their own.
Most rows run the previous build, the release packages/envoy/scripts/dispatch-previous-build-commit.txt pins, or the commit a dispatch names (#a-dispatch-that-names-a-previous-build);
the first-rollout row runs the first-rollout build instead, the newest release before the first that registers its schema numbers, which packages/envoy/scripts/dispatch-first-rollout-commit.txt pins.
Each pin file holds the commit and the sha256 of GitHub's archive of it.
Each release is a Bazel build target, //packages/envoy/scripts:dispatch_previous_build and :dispatch_first_rollout_build:
the repository rule dispatch_release_source (bazel/dispatch/repositories.bzl) downloads the archive with that sha256, so Bazel's repository cache holds it, and the rule dispatch_build (bazel/dispatch/defs.bzl) runs build-dispatch-build.sh on it with the Go SDK and the Bun Bazel fetched, and declares the built directory as its output.
Neither build holds the other's pin, so a new pin runs that build alone; neither carries no-cache, so a served build serves the tests that hold it.
The tests hold their builds in their data:
//packages/envoy/cmd/dispatch:dispatch_test under --config=twobuild both, the browser targets //packages/dispatch:e2e_cross_build_previous and :e2e_cross_build_first_rollout one each, and the browser target //packages/dispatch:e2e_multiprocess the previous build, which they read from their runfiles;
nothing reaches them through --test_env.
Which commit a pin may name is held where a pin is written:
release-envoy-listener.yaml's release_publish pushes the branch release-pin/<tag>, which writes each release it tags into the previous pin and whose pull request the deployment's Legion controller opens (.github/ci-notes/release-envoy-listener.md#why-release_publish-pushes-the-branch-that-pins-the-previous-dispatch-build), and `bazel-shards plan` checks the commit a dispatch names;
each refuses a commit older than legion-envoy-v30.11.0.
Each row's NATS runs in its own test process (internal/testnats), so the tests need no container runtime of their own.
Then the browser half (packages/dispatch/e2e/cross-build.multiprocess.e2e.ts), which runs twice:
the browser suite's two-process mode with Dispatch B run from the previous build's envoy-dispatch and web dist, and from the first-rollout build's, and each direction's page served by one build against the other build's server.
The two runs are two targets, which their configuration runs one after the other (`--local_test_jobs=1`); each writes under a directory of its own beneath e2e/test-results, since a run empties its output directory when it starts and a shared one would let the second run delete the first run's artifacts (packages/dispatch/BUILD.bazel).
The Go suite runs once more with this tree's own build as the previous build, under --config=twobuild-same, whose dispatch_test holds //packages/envoy/scripts:dispatch_head_build, the same rule's build of this tree's own files in place of a release's archive.

## The server-change soak

The server-change soak (packages/envoy/cmd/listener/server_change_test.go, INFRA-547):
it drives two real envoy-listener binaries over a three-server NATS cluster, with a session stand-in moved between the servers by lame-duck shutdowns and forced kills and three senders publishing through the listener, and holds every message to reaching its session or failing its sender.
It builds only under the `serverchange` tag, so no untagged run of the package builds it, and it is a job of its own because it is slow and serial:
it sends for at least a minute and waits out each server's restart and the JetStream catch-up after it, which, beside the listener's other tests, would hold up the job that runs them - envoy-go-race, which runs cmd/listener under the race detector, where it would be slower still.
It runs only the tests the serverchange tag adds, since `envoy-go-race` runs the package's untagged tests already (`envoy-go/legs` subtracts `cmd/listener` so the race lane runs it under the detector):
its configuration's `tag` (arm64-serverchange) makes `bazel-shards plan` give it a --test_filter of the names the tag adds, read off the source when the plan runs (taggedFilter), so a second serverchange test added later runs here instead of being left out of a hand-written list.
The plan fails where the tag adds no test, so no run takes an empty filter, which would run every test.
The cluster runs in the test process (internal/testnats), so the job needs no container runtime and no database.

## The secrets broker's two-process tests

The two-process tests of the secrets broker (packages/envoy/cmd/cipherd/multiprocess_test.go, INFRA-236):
each row starts real cmd/cipherd binaries against one Postgres - which is what the broker's Deployment runs once it carries more than one replica - and drives them over real HTTP and their own logs.
They race one refresh token and one device code against both processes, migrate one empty database with both at once, prove a retag read by one process is enforced by the other through the reread fan-out, and signal a process to watch it fail readiness while it serves a request out past the old shutdown budget.

They build only under the `multiprocess` tag, so envoy-go's unit run leaves them out, and they could not run there in any case:
that step runs under go test's default ten-minute package deadline, which the memory tests already took red at 600 s (run 37116639565), and the rows here wait out a migration race, a ten-second fan-out window and a twelve-second drain, tens of seconds each.
A job of their own rather than a step in dispatch-multiprocess, whose Postgres service and shape this copies, so that each runs only on what it reads:
the broker's closure (broker_multiprocess) shares little with the Dispatch server's (dispatch_multiprocess).
They need no NATS and no test-container pull - the broker starts nothing in a container - so neither step is here.
The step runs only the tests the tag adds:
`-tags multiprocess ./cmd/cipherd` would run the package's untagged tests a second time, envoy-go's unit step having run them already, so the configuration's `tag` (arm64-multiprocess-cipherd) makes `bazel-shards plan` give it a --test_filter of the names the tag adds, read off the source when the plan runs (taggedFilter).
The plan fails where the tag adds no test, so no run takes an empty filter, which would run every test.

## The formal models and the code they cover

Every run whose plan reads every source, a pull request's push included, requests the formal models' targets, which are no held-back suite, as it requests every other required target but two kinds:
the held-back suites an ordinary pull request's push holds back, and the worker image's set on any pull request's run, an approval's included (#a-pull-request-holds-back-the-slow-suites-and-a-request-at-its-head-runs-one).
A request plans them only where it names `formal-models`, and a formal-models-deep dispatch plans none (#a-dispatch-can-run-the-formal-models-at-deep-depth);
the remote cache decides which run again.
They are the pattern sets `formal-models/<unit>` of the configurations `arm64-formal-models` and `arm64-formal-models-airlock` (.github/ci/configurations.json), each a step of the formal-models job that ran on main:

- `formal-models/formal-models`: `//tests/models:validate_test`, `models validate`, and
  `//tests/models:fixture_sim_test`, the fixture's simulation as a pod runs it
  (`models run fixture --depth sim --seed 0x51a7 --samples 10000 --steps 12`), with
  `//.github/ci/jobs:formal-models_steps`, the step files of the deep job;

- `formal-models/fixture`: `//tests/models:fixture_ci_test`, the fixture's leg at the depth ci;

- `formal-models/airlock`: `//tests/models:airlock_ci_test`, the airlock's leg at the depth ci,
  alone in `arm64-formal-models-airlock`, whose flags are the other's and which declares the
  restore `airlock-fuzz`, so the shard job restores the airlock's fuzz corpus on the entry that
  holds this target and on no other (#the-shard-browser-and-lint-jobs-run-the-plans-entries).
Each runs the models command from the checkout through tests/models/models.sh, and its data is
what the command reads, which the comment above the targets in tests/models/BUILD.bazel lists:
the manifest and each model's files, every model's manifest-validation inputs, the Go packages a
leg's comparison compiles and every package of this repository they import, the workspace's module
files, the installer and its pins, and the tools.
So a change to a model, its code, its Go comparison, the models command or a tool pin gives the
targets a new key, and a run of a change to none of them reads their results from the cache.
No run narrows the models to those a change reaches: no CI step passes the models command
`--changed-since`, and every run requests every model's leg.
A model the manifest adds needs a leg target and a pattern set of its own beside these;
validate_test checks the manifest whole on every run.

## What formal-models runs

At the depth ci, in the shard jobs, each leg target runs `models run <model> --depth ci
--enforce-limit`, as each leg of the formal-models job ran it on a runner of its own, with its report, the go test -json events, and its Markdown summary among the test's undeclared outputs.
The legs are exclusive, so Bazel runs each alone on its arm64 entry, the runner each model's limit was measured on, and the configurations' `--test_timeout=1500` is the leg's 25 minutes.
The tools come from Bazel, so the run downloads none:
Quint, its evaluator, the Temurin Java runtime and Apalache from ci_tool repositories, which models.sh lays out as install-model-tools installs them, markers and all, so the installer finds each installed;
Lean's lake from the lean_toolchain repository; Go from the Go SDK.
The airlock's leg fuzzes from the corpus the shard job restores on its entry (.github/ci-notes/ci-caches.md#the-two-fuzz-corpus-families):
@airlock_fuzz_corpus (bazel/go/fuzz_corpus.bzl) copies it in, so a cached result is keyed on the corpus it ran with.
Where no corpus was restored, the repository holds an empty corpus, zero inputs, which is as much part of the key:
the leg fuzzes from the seeds, as the formal-models leg did from an empty fuzz directory on a restore miss, and its log says `Go fuzz corpus: … (0 entries, 0 bytes)`.
A later run that restores a corpus has another key, and runs the leg again.

At the depth deep, on a formal-models-deep dispatch alone, .github/workflows/ci-job-formal-models.yaml runs with no Bazel.
Its select job builds the Go command, validates the manifest, runs the fixed-seed fixture simulation with the pod's arguments, and gives every model of the manifest, or each model the dispatch names, a leg of its own, as `models select --depth deep` writes them.
A model has one entry, or, where its depth has `legs`, one entry for each leg, which runs with `--leg <name>`.
An empty matrix skips the legs.
Each leg runs `models run <id> --depth deep --enforce-limit` and times out after 350 minutes;
the simulator draws and reports a fresh seed and deep input families use `GITHUB_RUN_NUMBER` to choose a shard.
One leg's failure does not stop the others.
Quint legs run simulation and exhaustive TLC where the manifest calls for them.
Only a leg that needs Java installs the pinned JRE and Apalache.
Lean legs install elan, which no cache holds (.github/ci-notes/ci-caches.md#the-elan-home), and check their proofs and axioms.
The matrix starts PostgreSQL only for Go tests that need it and installs Bun only for a generator that needs it.
The command prints its summary to the log and to the Actions step summary, and the leg uploads the Go test events on failure as well as on success.
Each job of the file ends with its ci-ok report, under the caller's id, formal-models-deep.

A leg passes `--enforce-limit` at both depths.
If a model reaches its limit for that depth, the command stops its runs, reports the limit, and fails the leg.
A run in a pod or on a person's machine omits the flag, runs each check to its end, and reports each model's time against its limit.

Every leg runs on the standard `ubuntu-24.04-arm` runner: an arm64 shard at `ci`, and a job of its own at `deep`.
The limit is 25 minutes per leg at `ci`, 25 minutes for the deep select job and 350 minutes per deep leg.
Standard runners in this public repository cost $0 in runner charges.

## The Lean model of the airlock, and why its fuzz run is two minutes

The Lean model of the airlock and the Go code it covers: the model is built, the axioms the
theorems Axioms.lean names rest on are printed and held to the three Lean's own kernel admits, and
FuzzAirlock drives Validate, Decide and Rewrite against the model's program, so a change made
on one side and not on the other fails here rather than in production.

The fuzz run is two minutes (the manifest's `depths.ci.fuzz`, which `//tests/models:airlock_ci_test` runs), because this is a required check and a required check stays short.
The ten-minute run the issue's verification asks for is the implementer's recorded result on the head that merges, not this target.

## Why the container smoke test is a job of its own

The container smoke test, the envoy-infra plugin's live tests, and the image both run.
Its own job, gated on envoy_smoke: the image is built from the Dispatch SPA and the Bun workspace as well as the Go sources, so a Dispatch-only change changes the image and must smoke it, without running envoy-go's whole Go suite.
When the smoke lived in envoy-go, PR #1562 (packages/dispatch only) skipped envoy-go and never smoked the image it changed (run 36494702052). .github/scripts/check-image-trigger-paths.sh fails the build when envoy_smoke misses a file the build reads.

## What the local end-to-end job runs

packages/envoy/scripts/e2e-local.sh: signed GitHub fixtures and a direct message through a real
listener and NATS, every frame rendered by both inbound renderers (renderInbound and Go's
Deliverer.Text) and checked against the acceptance contract.

## The session stall suites, the session state rig and the live Dispatch stack

The session stall suites (INFRA-548): each freezes a session's NATS path behind envoy-client's stall proxy (test/stall-proxy.ts) on a real natsd and listener, which test/envoy-stack.ts starts (Bazel links both once, below), and holds the client to a reconnect within 60 s:
envoy-client's shared connection options on their own, then the real pi-envoy extension and the real claude-envoy channel server on consumer delivery, each subscribing its relay subject again on the new connection, registering a new epoch, and showing the message sent while it was cut off once.
They run only with LEGION_E2E_ENVOY_STACK=1, which each suite's own target sets in its env, and which the configuration arm64-envoy-stacks passes to every target of its group as well (`--test_env=LEGION_E2E_ENVOY_STACK=1`, beside `--test_env=LEGION_E2E_DISPATCH_STACK=1`).
The other test targets of envoy-client, pi-envoy and claude-envoy set neither variable, so they skip them.

The session state rig (dispatch://INFRA-392) runs on the same stack and needs no agent:
it SIGSTOPs a child process carrying envoy-client's own registration and heartbeat and holds the listener to `unresponsive` — the role claim kept, the send stored — until the gone horizon.
Its longest property waits out that horizon and one reaper pass:
the role claim reaper runs at ENVOY_ROLE_CLAIM_REAP_INTERVAL, which the rig sets to two seconds, so the suite costs the horizon rather than the five minutes that reaper's own default would cost it.
The live Dispatch-stack suites ride the same pattern set (dispatch://INFRA-1727).
Each builds packages/envoy's ./cmd/dispatch, makes a database of its own on DISPATCH_TEST_DATABASE_URL and runs the real `dispatch` CLI against that server (packages/envoy-client/test/dispatch-stack.ts), so it needs a PostgreSQL and a Go:
its target holds the go tool (bazel/tools/defs.bzl), the Go SDK Bazel fetched, first on its PATH, and the ci configuration of .bazelrc passes it DISPATCH_TEST_DATABASE_URL, the shard job's Postgres service.
The envoy-client package's own test targets set no LEGION_E2E_DISPATCH_STACK, so a suite gated on it skips there; it runs in its own target, which sets it.
Each suite's Bazel target declares what it builds and reads, so a change to any of it gives the target a new key and the run tests it again.

Each of these suites, the role topics and CI-result suites and the role takeover smoke beside them starts a stack of its own (test/envoy-stack.ts, test/dispatch-stack.ts, test/ci-results-stack.ts, packages/pi-envoy/scripts/smoke-role-takeover.sh):
its binaries built into a scratch directory of its own that also keeps its servers' state (natsd and the listener for the Envoy stacks and the role takeover smoke aside, below), its servers on ports the kernel chose for them, and each Dispatch server and the CI-result stack's brokers on a database of their own.
They share the checkout, the Postgres service and the Go module and build caches.
Most of each suite's time is a real window or timer it is about (nats.js's ping and dial timers, the listener's live window, gone horizon and reap interval):
when a dedicated envoy-session-stall job ran them, as one step after another, the thirteen were 628 s of that job's 673 s median (31 green merge-group jobs, runs 46065919629 to 46103162044, 2026-11-27 and 28), and over the ten of them that ran on 2026-11-27 the runner's four cores were 9.6 to 10.5 % busy (vmstat every 5 s, four jobs of probe run 46024057392).
So each suite is a Bazel target of the pattern set from envoy-session-stall/envoy-session-stall (the configuration arm64-envoy-stacks of .github/ci/configurations.json), and they run beside each other:
bazel-shards places the configuration's labels in the arm64 shard entries, and each entry runs its share of them in one `bazel test` of its arm64-envoy-stacks group, with the configuration's flags (`--test_timeout=900` and the two `--test_env` flags above).
Each target's result is its verdict; no job of its own runs them any more.

The suites that start a Dispatch server, the NATS auth service or the CI-result stack build those commands themselves (./cmd/dispatch, the auth service, and ./cmd/cipherd, ./cmd/dev-oidc-issuer, ./cmd/dev-proxy-stands and ./cmd/cipher), with the go of the Go SDK their targets hold, and the fixture CI job's suite builds ./cmd/ci-report and ./cmd/spec-check beside the CI-result stack's four.
They build on the shard entry's GOCACHE (`/tmp/legion-bazel/gocache`, which setup-bazel sets and the ci configuration passes to each test), which no step of the shard job restores, and no step builds them before the group's `bazel test` starts, so the first build of each in a run compiles it, beside the other suites' rows.
When the dedicated job ran the suites one step after another, only the first suite that built each paid that compile:
22.6 s to the first Dispatch suite's first row against 5.9 s for the next (job 140522567454), and 49.5 s to the first CI-result suite's first row against 11.3 s for the second (job 140850240061).
That job compiled each command once, before any suite started, since a compile beside the suites shares the processors with rows that read real clocks; the arm64-envoy-stacks configuration has no such step.

natsd and the listener, by contrast, are built once, by Bazel:
`//packages/envoy:envoy_stack_bin` holds both in one directory, and the targets of the four stall suites, the newer-subject delivery suite and the role topics (test/envoy-stack.ts) and of the role takeover smoke hold it as the `envoy_stack` tool (bazel/tools/defs.bzl), whose LEGION_ENVOY_STACK_BIN names that directory, so each starts the two binaries and builds nothing.
A build in each suite would share the processors with rows that read real clocks, as a compile does.

## What the refill live proof shows

packages/envoy/scripts/e2e-refill.sh, the refill live proof (INFRA-261):
on a real listener and a NATS server of its own, the listener keeps its copy of a bucket while it reads the bucket again, and refuses its two list routes, with no active-sessions sample, while it cannot stand behind that copy.
The job runs every scenario of the script: reread, interrupt (stop and restart), recreate-live (both shapes) and refuse.

## The checks the ci-filters job runs

Runs three workflow and repository checks as Bazel targets of the configuration arm64-actionlint,
whose pattern set comes from ci-filters/ci-filters:

- `.github/scripts/check-workflow-files.sh` (rules 1 to 19, including `.github/scripts/ci_workflow_rules.py`),
  holding every workflow file to 64,000 bytes, valid YAML, and the router, cache, merge-group,
  `ci-ok`, browser-binaries and CI-results rules; `.github/workflows/workflow-files.yaml` runs it
  a second time in a file small enough to start when `ci.yaml` is too large to.

- `actionlint` 1.7.12 (with `.github/actionlint.yaml` and ShellCheck at warning severity).

- `.github/scripts/testcontainers_links.py`, listing the commands and self-starting test binaries
  of the daemon and envoy modules so none links `testcontainers-go`.

## What the proof editor's offline proof shows

The proof that no install of this repository fetches the proof editor's upstream sources over the network:
a frozen install runs behind a proxy that answers HTTP 504 for the hosts of the old `github:sjawhar/proof-sdk` route, pinned to a commit, and the target fails when the proxy's log holds a single refusal.
It is `//.github/ci/jobs:proof_sdk_offline_test`, in the arm64 configuration;
its harness, `.github/ci/jobs/proof-sdk-offline.test.sh`, says what it runs and why those hosts.

## Why the browser image's build runs on a merge group too

The existing `//:browser_image` target runs in `x86-64-home`, in the shard job.
Every pull request's run requests it, since its source, `browser-image`, is no held-back suite, and merge groups request it with every required target.
Native input-keyed reuse decides whether it executes.
The [browser build and probe procedure](browser-image-publish.md#why-only-main-publishes-the-browser-image) defines its recipe, probe and main-only publication.

## Why the reusable browser build has no publication scopes

The reusable build and its caller grant only `contents: read`.
The [publisher procedure](browser-image-publish.md#why-only-main-publishes-the-browser-image) defines that ceiling and the separate publication rights.
These rights are separate from the shard's OIDC remote-cache reader permission.


## The merge window worker's image is built on every change to what it builds from

The merge-window-image job builds packages/envoy/docker/merge-window.Dockerfile, the image of the merge window's conflict worker, into the runner's Docker and pushes nothing;
the release builds and publishes the same file (release-envoy-listener.yaml).
The build runs the image's git probe, so a git without `merge-tree --merge-base` or `--strategy-option`, which the worker's conflict method runs, fails the pull request rather than the release.
The job runs on a pull request and on a merge group, with no lane label, whenever a file the build reads changes:
its Bazel target declares those files, and `.github/scripts/check-image-trigger-paths.sh` proves it covers every COPY of the Dockerfile.
That check reads every COPY of a Dockerfile whatever stage a build stops at, which is why the worker has a Dockerfile of its own:
as a stage of packages/envoy/docker/Dockerfile, its build would owe the Envoy image's whole input set, the web stage's among them.
It runs on a standard runner, which a public repository is not billed for.

## The pr-title job: what it checks, and why it posts nothing

pr-title, another check main's ruleset requires of this router, and with `ci-ok` and `private-names` one of the jobs of this file named for a required check.
A pull request's title, body and commit messages reach main's squash commit, the generated release notes and GitHub's pages, and its comments and reviews are public on its page, so this job checks them, and that the title is a conventional commit subject, at every push to a pull request that is not a draft, when a draft is marked ready, and on the merge queue's group.
It holds no secret, so it checks the rules check-private-names.sh spells;
.github/workflows/private-names.yaml checks the same text and the head's files with the deployment's own list, and reports `private-names` on each pull request's head (.github/ci-notes/private-names.md).

It posts nothing: pr-title is this job's own check run, which GitHub puts in this run's own check suite, where a check run created with POST /repos/.../check-runs under GITHUB_TOKEN joins the Actions App's first suite at that commit instead, which has left a required check green in another workflow's suite and the merge queue refusing to enqueue (.github/scripts/post-check-run.sh's header holds those measurements).
So no step here calls that script, and the job holds no `checks: write`.

A merge group carries no pull request, only the queue branch it runs on, so find-pr-payload.sh reads every pull request the group lands, the squash commits from main's commit under the group to its head (#the-commit-a-change-is-measured-against), which .github/scripts/merge-group-entries.sh lists:
the one that branch names and each entry ahead of it, which the queue lands with the group.
It writes each in the shape check-pr-text.sh wants;
the check step's .github/scripts/pr-title-check.sh runs check-pr-text.sh over each, names each whose text fails, and fails when any fails, so a group behind an entry whose title is no conventional commit subject fails too.
pr-title.yaml and private-names.yaml's edit job run on an edit alone, whose payload carries the pull request, so a pull request that is not a draft gets its pr-title from this job when it is opened, reopened or pushed to, a draft gets one when it is marked ready, and a fork's head gets one too:
a job's check run costs no token scope, where a POST needs `checks: write`, which a fork's run's read-only GITHUB_TOKEN does not carry.
A dispatched run and a scheduled run carry neither a pull request nor a group and have no text to check, so there the checkout and the check are skipped and the job does nothing, under the name `pr-title (dispatch)` or `pr-title (schedule)`, which no ruleset reads.
Its `if:` (Decision 41, dispatch://INFRA-7843/comment/0ab01999-69e7-402a-b2d9-ffff5cd39e51) is `!cancelled()`, the draft term `!github.event.pull_request.draft` and, on a dispatch alone, a `changes` that succeeded and planned it (`pr_title_planned`), which a dispatch of main and main's deep dispatch do and a request, the release comparison and a replacement do not.
So on a pull request's events and a merge group's it runs after a failed or skipped `changes` too, a merge group's re-run attempt among them.
A job GitHub skips still posts a check run, and a skipped one is a pass;
GitHub does not evaluate the name of a job it skips, so a skipped run of this one, a draft's or a request's, carries its `name:` expression's own text and not `pr-title`, and rule 16 of check-workflow-files.sh admits on this job that one `if:` and `needs: changes` alone (`.github/scripts/ci_workflow_rules.py#PR_TITLE_IF`) (.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own).

## What the pr-title job's scopes are for

What the two scripts this job runs, find-pr-payload.sh and check-pr-text.sh, read through gh, and nothing else, through GitHub's GraphQL API, whose budget is apart from the REST one the rest of CI spends:
the pull request's commits, from GitHub's comparison of its base branch with its head, and the commits of its base branch that touch .github/issue-key-cutoff (`contents: read`;
the REST compare route reads the commits instead when that comparison is short, as it is past 1000 commits), the pull request itself, its reviews and its review comments (`pull-requests: read`, which find-pr-payload.sh's read of each pull request a merge group lands needs too), and its issue comments (`issues: read`).
The issue-key rule's releases and diffs are REST reads, made only once that rule is active (`contents: read`, and `pull-requests: read` for the pull request's files).
No `checks: write`, since this job posts no check run, and no `actions: read`, since it carries no ci-ok-report step:
CI_OK_EXEMPT holds it outside ci-ok's accounting (this file's env says why).

## Why pr-title refuses a re-run attempt in a step of its own

A merge group is tested once: the queue builds a new group rather than re-running one, so an attempt above the first checks a tree the queue is no longer waiting on.
This job therefore carries no `github.run_attempt == '1'` term, unlike every job of this file but the verdict, and refuses such an attempt in a step instead.
`ci-ok` carries that same step for the same reason, and the two share the rule because they are the two jobs named for a check main's ruleset requires:
an `if:` can only take the job away, a skipped job's check run is a passing required check, and a dead group must get a real failure rather than the check concluded by nothing.
It comes before the checkout because no step after it runs once it has failed.

## What the pr-title job checks out

The job reads nothing of the tree but pr-title-check.sh, the find-pr-payload.sh and
check-pr-text.sh it runs, the gh-read.sh both of those source, the check-private-names.sh that
check-pr-text.sh runs, and, on a merge group, the merge-group-entries.sh that find-pr-payload.sh
runs, with the edited-migrations-base.sh that one runs and its fetch helper, so the .github cone
is the whole checkout it needs.

## What the pr-title check step maps, and how it runs its scripts

The step maps no secret: a merge group and a pull request's own events run that pull request's workflow files, which could print one.
PRIVATE_NAME_PUBLIC_ONLY=yes runs check-private-names.sh's rules that the script spells, on every event, and refuses a term list it is handed (that script's header).
The deployment's own list is checked on each pull request's head and text by .github/workflows/private-names.yaml, from main's copy of both scripts, under the check name `private-names`, or `pr-title` at an edit of the title or the body (.github/ci-notes/private-names.md).
The step runs pr-title-check.sh by the checkout's own path, which runs the other two from its own directory, and check-pr-text.sh runs check-private-names.sh from its own directory.

On the step "Check the pull request's title, body, branch name, commits, comments and reviews":
On a merge group pr-title-check.sh also checks the entries ahead of the group's own; the step fails when any fails.

## The merge queue's cancel act: Main's queue builds each group on top

The merge queue's cancel act.
Main's queue builds each group on top of the group below it, so when a group fails, every group built on it can no longer merge:
the queue takes that pull request out and rebuilds the groups above it.
That removal deletes the group's branch, so .github/workflows/merge-group-removed.yaml force-cancels the removed group's own run, and the groups built on the failed one keep their runners until the queue rebuilds them.

`cancel-started` runs at the start of every merge-group run, with no `needs:` so that it starts at once, and it has one act:
it cancels the groups of the same pull request the queue has replaced, which test a tree that will not land.
Its own queue branch names that pull request (`gh-readonly-queue/<base>/pr-<n>-<parent sha>`), and .github/scripts/merge-group-cancels.sh decides from it and the run list which runs those are:
the script makes no GitHub call and prints one `cancel <run id>` line per run to force-cancel, in the order to act on them; its header says what it reads and why.

Each cancel is `POST /repos/{owner}/{repo}/actions/runs/{id}/force-cancel`, acted on in that order.
A force-cancel bypasses `if: always()` — the step of a running job is left skipped, not run, measured on a probe run of this repository
— so a force-cancelled run posts no ci-ok, and its ci-ok job, which waits for every job of the run, is left unstarted or cancelled rather than concluding one.
That is what this act wants: a failing ci-ok on a group the queue still holds could take an innocent pull request out of the queue.
The run of the front group, whose base is the tip of main, posts that group's failing ci-ok from the job that failed, through the merge-group branch of .github/scripts/ci-ok-report.sh, so the queue reads the verdict and rebuilds the groups above it without waiting for the rest of that run.
A group behind the front posts nothing early:
the queue takes its pull request out only once the groups in front of it have ended, and a failing ci-ok makes the queue count the group as no longer building and build another on it, which built 41 groups in 28 minutes behind one broken entry on 2026-11-22 (.github/scripts/ci-ok-report.sh's header).
Its run's ci-ok job reaches its verdict at the end of the run and holds a failing one until the group is the front, for the same reason (.github/scripts/ci-ok-hold.sh).
The cost: when the group becomes the front before that run ends, the entry leaves at the run's end, or when a later job of the run fails once the group is the front, rather than the moment the groups in front end.

The job follows these rules:

  * it runs only on `merge_group` and only on attempt 1
    (.github/ci-notes/ci.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step
    says why a re-run attempt does nothing);

  * `permissions:` is `actions: write` and nothing else.
    `gh run list` and the force-cancel need it (a scope granted `write` grants its read);
    the checkout needs no `contents: read`, because this repository is public and GitHub serves a public repository's git data to any valid token
    — measured here with `git ls-remote` over https against a public repository the token holds no grant on at all, which succeeded;

  * it carries no ci-ok-report step and reports nothing to ci-ok, so its id is in
    CI_OK_EXEMPT in this file's env, outside ci-ok's accounting;

  * it runs this repository's own .github/scripts/cancel-started-act.sh, and the merge-group-cancels.sh that script runs, out of the run's own checkout and nothing else:
    no bun, no go, no node, no installed dependency, no npm or bunx tool.
    A merge-group run checks out the queued tree, so the script it runs is the queued change's copy, which that change's review has read;

  * its step's token is ${{ github.token }}, and its time limit is short: the act is a
    handful of API calls.

A force-cancel that fails leaves a warning rather than a red job: the run it names may have
completed between the list and the call, and an act that reclaims nothing is no failure of
the run it runs in.

The act reads its run list through .github/scripts/gh-read.sh's gh_read, three attempts, so a refusal GitHub lifts by itself is read again:
merge-group run 45467602844 (pull request #5331's second group) went red whole when that list answered HTTP 500 once, in job 138706588845.
A list still refused after the three attempts fails the job as before.
That is the whole of the protection, on purpose:
from 2026-11-24T22:00Z to 2026-11-27, 1,212 merge-group runs ran, 90 failed, and cancel-started succeeded in all 90, so the act's refusals are not told apart by status.
The removal act of .github/workflows/merge-group-removed.yaml reads through the same ladder, and a read still refused there ends its job red with nothing cancelled.

## What the cancel-started job checks out

The job reads nothing of the tree but .github/scripts/cancel-started-act.sh and the
merge-group-cancels.sh it runs, so the .github cone is the whole checkout it needs.

## The verdict, one of the checks main's ruleset requires of this router

The verdict, one of the checks main's ruleset requires of this router.
It needs every job of this file but the jobs outside its accounting (.github/ci-notes/ci.md#the-jobs-outside-ci-oks-accounting), runs under `always()` so that a failed, skipped or cancelled job still reaches a verdict, and fails when .github/scripts/ci-ok.sh's verdict over `toJSON(needs)` is failure.
ci-ok is therefore this job's own check run, which GitHub puts in this run's own check suite, where a check run created with POST /repos/.../check-runs under GITHUB_TOKEN joins the Actions App's first suite at that commit instead, which is another workflow's as often as not (.github/scripts/post-check-run.sh's header holds that measurement).

A job of its own waits for a runner, and that wait is the cost of this shape:
it is created with the run but starts only once the last of its needs has ended, when the pool is busiest with the next wave;
the "Runners" paragraph of .github/ci-notes/ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs holds the readings of that wait.
This job runs on ubuntu-24.04-arm because it needs nothing of an x86_64 machine, and that pool queues apart from the x86_64 one and is idle by the time the last need ends:
on the run the "Runners" paragraph of .github/ci-notes/ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs measures, it started 14 s after it was created.
The shape is kept because a late verdict is right while one in another workflow's suite blocks the head until a person re-runs it.
What this job cannot do, and the ci-ok-report step every other job ends with still does, is post the failing ci-ok of a merge-group run one job's result has already decided:
this job waits for every job of the run, and a group that can no longer merge should leave the queue at the first failure rather than at the last job's end.
What this job does do, when its verdict fails on a merge-group run, is hold that failure until the group is the front of the queue:
a failing ci-ok on a group behind the front makes the queue build on the failed entry, and decides nothing sooner (the "Hold a failing verdict until this group is the front of the queue" step says why).

This job's `if:` is `always()` and nothing else.
The advisory `changelog-fragments` job runs independently of the verdict.
Every job but `pr-title` and this one is skipped on a re-run attempt of a merge-group run by `github.run_attempt == '1'` (.github/ci-notes/ci.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step says why); this job does not carry that term.
A job an `if:` holds back is skipped, and a skipped job's check run is a passing required check, so the term would leave the head a ci-ok nothing judged: a merge group would merge on it.
An `if:` can only take the job away, while what that attempt must get is a verdict, so the job runs on it and a step of it concludes the failure:
the refusal step "Refuse a re-run attempt of a merge-group run", for an attempt above the first.
`pr-title`, another job named for a check that ruleset requires, holds no attempt term for the same reason and refuses such an attempt in a step of its own too;
`private-names` runs on a merge group's first attempt and on the daily run alone, under a name that is `private-names` on that attempt alone, so a skipped run of it posts no check of that name (#the-private-names-job-on-a-merge-group).

`checks: write` and `actions: read`: the verdict step reads this run's check runs and their annotations, to tell a job a runner shutdown killed from one the change broke (ci-ok.sh's call of runner_shutdown_kills, runner-shutdown.sh), which `checks: read` covers and the `checks: write` here carries, and the reconcile step reads this head's ci-ok check runs and PATCHes them with that scope.
`actions: read` is the hold step's one read of this run's creation time, and a skip run's verdict step's read of the jobs of the run whose work it found (#a-skip-runs-verdict).
The checkout needs no `contents: read`, as `cancel-started`'s does not
— this repository is public, and GitHub serves a public repository's git data to any valid token
— and the hold step's `git ls-remote` of the queue's refs needs no token at all.

## A skip run's verdict

A skip run (#the-same-head-read-and-the-skip-run) starts no work job, so its own jobs say nothing
of the head. ci-ok.sh reads the jobs of the run `same_head_run` names, that run's latest attempt,
through the jobs API with this job's `actions: read`, and passes only when that run's `ci-ok`
completed `success`, `changes` succeeded, and each job of the same-head and planned classes was
skipped, since a skip run plans nothing. It
fails, naming that run, when that run's ci-ok ended otherwise, has not completed, or the read is
refused at every attempt of gh-read.sh, and it fails naming a same-head or planned job that ran on
the skip run, whose `if:` then lost the skip term.
The head's pull-request group is `ci-<number>-<head>`.
It queues these runs with `cancel-in-progress: false`.
The skip run normally waits until the earlier run ends, so the earlier verdict is complete when the skip run starts.
If that verdict is still live, ci-ok.sh fails and names that run.
The reconcile step does not run on
a skip run (#why-every-other-ci-ok-on-this-head-is-set-to-this-jobs-conclusion), so a failure of the
skip run's own read never sets that run's ci-ok. A re-run of that run that passes does not set the
skip run's ci-ok either: that check run is the skip run's own job's, which the reconcile step
passes over and GitHub refuses to let a token PATCH (.github/scripts/ci-ok-reconcile.sh's header).

## The job reads nothing of the tree but ci-ok.sh, ci-ok-classes.sh and the scripts they source

The job reads nothing of the tree but ci-ok.sh, ci-ok-classes.sh, ci-ok-classes.jq,
ci-ok-hold.sh, ci-ok-reconcile.sh, ci.yaml (whose jobs' `if:`s the always-run list is read off),
and the gh-read.sh and runner-shutdown.sh they source, so the .github cone is the whole checkout
it needs.

## Why a re-run attempt of a merge-group run is refused in a step

A merge group is tested once: the queue builds a new group rather than re-running one, so an attempt above the first judges a tree the queue is no longer waiting on, and the verdict over it is failure whatever the jobs of the run did.
Every other job of the file is held back on such an attempt by a term of its own `if:`, so what this job would read there is a run of skips;
this step refuses it before the verdict step reads them.

The refusal is a step and not a term of this job's `if:` because a job an `if:` holds back is skipped, and a skipped job's check run is a passing required check:
the group would read a ci-ok nothing judged and merge on it.
An `if:` can only take the job away, and what a dead group must get is a verdict, so the job runs and a step of it fails.
It comes after the checkout because the reconciliation step, "Set every other ci-ok on this head to this job's conclusion", runs under `always()` and reads ci-ok-reconcile.sh out of the tree.

## NEEDS is `toJSON(needs)`: `changes`' result and outputs with every other job's result

NEEDS is `toJSON(needs)`: `changes`' result and outputs with every other job's result, which is the shape ci-ok.sh takes.
A failure here fails the job, and the job's check run is the verdict.
GH_TOKEN and HEAD_SHA are what that script asks GitHub with:
a job of this run that ended `failure` is read against the check runs on this head, where the runner's shutdown annotation tells a job the platform killed from one the change broke (runner-shutdown.sh).
That read is this job's `checks: write`, which carries the `checks: read` it needs;
the reconcile step, "Set every other ci-ok on this head to this job's conclusion", reads the same route with the same token.
GITHUB_REPOSITORY and GITHUB_RUN_ID, the rest of what it reads, are Actions' own.

## Why a failing verdict of a group behind the front waits for the front

On attempt 1 of a merge-group run whose verdict step failed, this step, right after the verdict, keeps the job open until the group is the front of the queue:
until the queue's branch is at `github.event.merge_group.base_sha`, the group's parent commit.
The job's own check run is the ci-ok the queue reads, and it stays in progress while the step waits, so the queue still counts the group as building.
A failing ci-ok on a group behind the front decides nothing sooner
— the queue takes a failed entry out only once every group in front of it has ended
— and makes the queue build the next entry at once, on top of the failed one, a group the rebuild then throws away. .github/scripts/ci-ok-hold.sh's header holds the measurement and says when the step stops sooner:
once the queue no longer holds the group (its gh-readonly-queue branch is gone or moved), on a read GitHub refuses, which prefers the failing verdict as every refusal of the ci-ok steps does, and when the group is CI_OK_HOLD_AGE_SECONDS, 170 minutes, old, counted from its run's creation, so the job concludes inside the queue's own 180-minute check timeout.
It reads both refs with `git ls-remote` every 30 seconds, which spends none of the installation's REST API budget;
its one REST read, the run's creation time, waits for no budget reset.

The step's env carries that reasoning in two numbers, and this is where they are derived.
`CI_OK_HOLD_AGE_SECONDS` is 10,200 seconds, 170 minutes from the run's creation.
The merge_queue rule of main assumes a check failed 180 minutes into the group.
The last pause, the last read's ladder and the job's end fit in the 10 minutes left.
`CI_OK_HOLD_RUN_SECONDS` is 3,330 seconds, the longest merge-group run of 2026-11-22, 55.5 minutes (run 44966798236).
It is taken off the age when the run's creation cannot be read and the hold counts from its own start.

It keys on the verdict step's own outcome (`steps.verdict.outcome`), not on `failure()`, so a passing verdict never waits whatever a later step does;
`!cancelled()` lets it run after that failed step.
The refusal of a re-run attempt is the verdict of a tree the queue no longer waits on, so the step skips any attempt above the first.
The reconcile step after it is skipped in exactly the case it runs, so it is the job's last step there and the job's check run concludes the moment it ends;
that reconcile would only set a posted ci-ok of this head to failure, which every ci-ok a report step posts already is.
Its own timeout-minutes, 175, lets a run created moments before it hold for nearly the whole age, 170 minutes, and for its last pause and read, whose ladder is 30 s, then three attempts and their pauses, two minutes;
the verdict and reconcile steps carry 10 each, the whole job's limit before this step, so their wait for a spent API budget is as long as it was.

## Why every other ci-ok on this head is set to this job's conclusion

A ci-ok the ci-ok-report step posted stays on the head as it was:
no re-run updates a check run a job created with POST, and it can sit in another workflow's check suite, so a run that failed and was re-run green would stay blocked by it.
This step sets each ci-ok check run that a ci-ok-report step posted on the head to what this job concluded, so one verdict stands at the end of every attempt; it passes over every job's own ci-ok check run, this job's and another run's, which GitHub refuses to let it PATCH (ci-ok-reconcile.sh says what it passes over and why a refusal only warns).
`job.status` is this job's conclusion, and `always()` is what runs the step after the verdict, the "Judge every job of this run" step, failed.
On a dispatch of any ref but exactly refs/heads/main the step is skipped:
that run's verdict is not the head's ci-ok, so it sets no ci-ok of the head either (the next section says why).
On a merge group's first attempt whose verdict failed it is skipped too: the hold step ends that job, and every ci-ok posted on that head is failure already.
On a skip run it is skipped as well (`!needs.changes.outputs.same_head_run`): a skip run's verdict is that of the run at its head whose work it found (#a-skip-runs-verdict), so a failure of its own read must not set that run's ci-ok, and the head keeps one verdict, that run's.

## Why a dispatched run off main reports under names of its own

A workflow_dispatch run of a ref other than main tests that ref's own tree, while a pull request's run tests the merge of the branch with its base.
Both put their check runs on the same commit, the branch's head, which is the pull request's head, so under the plain names that commit carried two ci-ok check runs with two verdicts over two trees, and a pr-title that the dispatched run skips.
Pull request #3513 at a368687e is the case, read on 2026-11-21:
its pull_request run 44860489650, over the merge with main, failed in dispatch-browser / binaries, dispatch-ui and docs / build, and its ci-ok check run 136722779787 concluded failure at 03:58:53Z;
workflow_dispatch run 44860519340 of the branch passed, and its ci-ok check run 136723497213 concluded success at 04:02:35Z;
the same run posted pr-title check run 136712596880, skipped.
GitHub's own reading of the pull request did not take the dispatched run's:
the commit's statusCheckRollup held 74 contexts, 73 check runs of pull_request runs and one of CodeQL, and no check run of the dispatched run, ci-ok failure among them.
That is GitHub's documented rule (docs.github.com, "Troubleshooting required status checks", "Checks from some workflow jobs are not evaluated":
the checks of a workflow_dispatch run's jobs do not appear in a pull request's checks and satisfy no required check).
A reader that takes the commit's check runs by name did:
`commits/<sha>/check-runs?check_name=ci-ok` lists both, the dispatched run's first, and a record that keeps one check run per name and lets the higher id replace the lower, as packages/envoy/internal/cistore's does (cistore.go's check-run update), would hold the dispatched run's success as the head's ci-ok, and its skipped pr-title as the head's pr-title.

So on such a run the `ci-ok` job is named `ci-ok (dispatch)`, and the reconcile step, "Set every other ci-ok on this head to this job's conclusion", is skipped, since every ci-ok that step could set is the pull request's or the queue's.
GitHub evaluates a job's name only when the job runs.
ci-ok runs on every event, so it is `ci-ok` on every run but a dispatch off main, and GitHub evaluates its name when the job is queued, after its needs:
on scratch run 44872165102 the queued check run 136750697832 was already named ci-ok.
pr-title is named `pr-title (dispatch)` on a dispatch, main's included, `pr-title (schedule)` on a scheduled run (#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip) and pr-title on every other run.
A run that skips it leaves its name unevaluated, and its check run carries the text of the expression, `github.event_name == 'workflow_dispatch' && … || 'pr-title'`, with the conclusion skipped.
A dispatch skipped it until #5231 (check run 136745386648 of scratch dispatch run 44871030917, and the dispatch run of #5231's head 1bca361a), and the job then carried no `if:`, so that no check run named by an expression's literal text stood on a head.
Decision 41 (dispatch://INFRA-7843/comment/0ab01999-69e7-402a-b2d9-ffff5cd39e51) gives it one `if:` again: on a dispatch it runs only where `changes` planned it, a dispatch of main and main's deep dispatch, and it skips on a draft's run, a request, the release comparison and a replacement (#the-pr-title-job-what-it-checks-and-why-it-posts-nothing).
Such a skipped check run is named by the expression's text, which is not pr-title, so it neither satisfies nor blocks the required check (Decision 46, dispatch://INFRA-7843/comment/c50592e8-c895-401f-a018-adb7fe5013f8).
(A title or body edit, draft or not, still gets a pr-title from private-names.yaml or pr-title.yaml.)
pr-title's name reads nothing but the event, whatever `changes` concluded, and what keeps a skipped pr-title from posting a pass named pr-title is that its name is an expression at all.
Rule 16 of check-workflow-files.sh admits on the job that one `if:` and `needs: changes`, and refuses every other (`.github/scripts/ci_workflow_rules.py#PR_TITLE_IF`).
Which dispatch is of main is read by a shell test, not by an expression.
GitHub's expression `==` and `!=` ignore case, so `github.ref != 'refs/heads/main'` is false for the branches refs/heads/Main and refs/heads/MAIN, which git accepts (`git check-ref-format` passes both), and `github.ref_name != 'main'` is false for those and for a tag named main too:
a dispatch of any of them would report ci-ok and run the reconcile step.
The changes job's step "Read whether this run's ref is exactly refs/heads/main" runs `[ "$GITHUB_REF" = refs/heads/main ]`, whose `=` is case-sensitive, and writes is_main=true for exactly that ref and is_main=false for every other.
The job hands it on as `ref_is_main`.
The name and the reconcile step share one condition, `github.event_name == 'workflow_dispatch' && (inputs.formal-models-deep ||
needs.changes.outputs.ref_is_main != 'true')`, which `.github/scripts/ci_workflow_rules.py#limited_dispatch` writes:
this file's dispatch takes the input `formal-models-deep`, and such a dispatch runs the formal models alone, a verdict that is no pull request's on main too.
The name uses the dispatch label when that condition is true.
The reconcile step skips when the condition is true or the hold step runs.
The string comparisons are on fixed event names and on the output of the shell step.
A dispatch whose changes job failed or was cancelled wrote no output, and reads as a dispatch of another ref:
it is named `ci-ok (dispatch)` and skips the reconcile step, main's included.
Evaluated with GitHub's expression library (@actions/expressions 0.3.61) and the step run by bash for each ref (2026-11-21):
the expression form read Main, MAIN and Main with changes failed as main, and the shell form reads only exactly refs/heads/main as main.

The dispatched run still reaches its verdict and shows it on the head under its own name, so a reader by name finds one ci-ok and one pr-title on a pull request's head, and they are the pull request's own.
A pull request's run, a merge group's run and the daily run or the bypass check's dispatch on main report ci-ok.
Only the first two report pr-title, a pull request's run only where it is no draft's: they are the runs the ruleset and queue read.
Runs on main post their verdict on main's tip, which is no pull request's head.
No job reads whether another run exists to decide these names.
Rule 16 of check-workflow-files.sh holds the jobs to their names (`.github/scripts/ci_workflow_rules.py#dispatch_name`) and the reconcile step to its condition (`.github/scripts/ci_workflow_rules.py#reconcile_condition`).
It also holds the changes job to its output and exact step (`.github/scripts/ci_workflow_rules.py#REF_OUTPUT`, `.github/scripts/ci_workflow_rules.py#REF_STEP_RUN`).
Other jobs cannot use either required check name.

## A cache restore comes before every step that can write a path it names

In a job that restores a cache entry (actions/cache/restore, or the restore half of actions/cache), the restore runs before every step that can write a path the restore names.
For the Go module cache, `~/go/pkg/mod`, that is every step that can run a go command:
a `go` line of the step's own, a script that runs one, or a test that starts one.
A lookup (`lookup-only: true`) extracts nothing and is not held to it.
The step that broke this was a test: lint's "Check every NATS server a script starts or installs is one the floor takes" runs `bun test scripts/e2e/lib/nats-image.test.ts`, and that file runs `go build ./natsversion/cmd/natsfloor` when it loads.

Each restore step carries a `# why:` line naming this section:
those of ci.yaml's job workflows, ci-caches.yaml, dispatch-browser.yaml, docs-site.yaml, dispatch-browser-nightly.yaml and release.yaml, and those of the architecture-note and spec-file actions.
The restores of release-envoy-infra.yaml and release-envoy-listener.yaml (one restore step and three setup-go caches) follow the rule and carry no line, since each of those files names itself in its `on.push.paths`, so an edit of either starts that release workflow on main.

Go leaves a module it extracts read-only: its files 0444, its directories 0555.
The restore's tar (`/usr/bin/tar -xf <entry> -P -C $GITHUB_WORKSPACE --use-compress-program unzstd`, GNU tar 1.35) can neither replace nor add a file in such a directory.
It logs `Cannot open: File exists` for each file the earlier step left, extracts every other file of the entry, and exits 2, and actions/cache/restore v6.1.0 then reports the whole restore as failed (`Failed to restore:
"/usr/bin/tar" failed with error: The process '/usr/bin/tar' failed with exit code 2`) and as a miss (`Cache not found for input keys`).
Lint's job 138186405808 (run 45317043698, a dispatch of 72001eaa368, with the restore after that test) logged 1,139 such lines, 744 of them as `##[error]` lines, over the five modules the test's build had extracted:
github.com/klauspost/compress@v1.20.1 471, golang.org/x/crypto@v0.58.0 388, github.com/nats-io/nats.go@v1.55.0 241, nkeys@v0.4.16 30 and nuid@v1.0.1 9.
The rest of the entry did land, so the notices step after it was not cold:
92 s there, against 102 s on a clean restore with the restore first (job 138246432797, run
45335461923) and 105 s for the same script in ci-caches.yaml's notices job (job 138205905737).
What the order cost was a restore that read as a miss, a log of errors that were no fault, and the earlier build, which compiled with no cache at all:
the floor test took 12.02 s in the first job and 8.02 s in the second.
`~/.cache/go-build` is writable, so tar replaces what an earlier step wrote there without a line in the log:
that order is a cost to the earlier step only, and nothing shows it.

So the instrument is the restore's own log: a `Cannot open: File exists` line in a job's restore means a step before it wrote the module cache.
Read on 2026-11-24 over the 22 jobs with a restore of run 45317043698 (ci.yaml dispatched, every job selected) and the jobs of ci-caches.yaml run 45323050174, lint's go-notices restore was the only one with such a line.
A reading of every step before every restore of every workflow file, and of the scripts, actions and test files those steps run, found one other step that writes a path its restore names, in the envoy fill below.
Two earlier go commands write elsewhere:
envoy-go-build runs the architecture-note and spec-file actions before its restore of the module cache, and their builds keep module and build caches of their own under `$RUNNER_TEMP` (.github/scripts/build-envoy-command.sh).
No job restores `~/.bun/install/cache` or `node_modules`, and no manifest of the workspace has an install script, so a `bun install` writes no restored path.

No check of the workflow text holds this rule.
The go command lint's restore met was inside a test file a `bun test` step loads, which no reading of the step's `run:` sees.
A rule that refuses a `go` line before a restore of the module cache passes that case and refused the envoy fill below;
one that also refuses `bun install` and `bun test` steps refuses six steps that write no restored path.
A check at run time is exact: right before an extracting restore, fail when a path it names already holds anything, and when it cannot read one.
That is the next step if a job breaks this rule again; until then the rule is this note and the line above each restore.

The envoy fill had the second instance: ci-caches.yaml's envoy job filled go-envoy and go-envoy-test in one job, so the go-envoy-test restore unpacked over the go-envoy restore and build, and a step before it made the module cache writable (`chmod -R u+w ~/go/pkg/mod`) so tar could replace those files (no such line in job 138205905583, run 45323050174).
go-envoy-test now fills in a job of its own, envoy-test, which restores first and then builds the listener and natsd as the envoy job does and the test binaries, so its entry still holds go-envoy's objects, built on its own entry, and the chmod step is gone.
A run-time check would pass both jobs.

## Why the CI results workflows are a pair, and why their jobs hold no private input

.github/workflows/ci-results.yaml runs the program checks of .dispatch/spec that name one of its jobs, and each job uploads its report as one artifact of the run, named spec-report--<job id>--${{ github.run_attempt }} and kept 7 days.
GitHub lists a run's artifacts for the run, not for an attempt, so naming the artifact for the attempt keeps a rerun that uploads nothing from leaving an earlier attempt's report to be read for it.
Dispatch reads the run and the attempt's artifact by that name with its own GitHub App and writes each result itself:
when the run completes, and, for a run the event missed, in its reconcile pass within those 7 days.
It takes a run only of main's copy of the workflow:
a push run of .github/workflows/ci-results-push.yaml whose referenced workflows name ci-results.yaml at refs/heads/main, or a scheduled run of ci-results.yaml on refs/heads/main.
A branch's own copy is a file anyone who can push the branch can edit, so a run of it gives no result.
That is why a push has a caller of its own:
its one job calls cybermonklabs/legion/.github/workflows/ci-results.yaml@main, so the steps that run the tests and upload the report are main's, run on the pushed commit.
A local path would run the branch's own copy, and a call pinned to a commit SHA would name that SHA and not main.
A pusher can still edit the caller on the branch, so Dispatch reads the caller at the run's commit and takes the run only where its one job has the permission `contents: read`, the call and at most `with: {depth: ci | deep}`, with no `secrets:`, `name:`, `if:` or other key.
Rule 19 (p) of `.github/scripts/check-workflow-files.sh` (via `.github/scripts/ci_workflow_rules.py`) holds main's own caller to that shape with no `with:`, so main's caller runs at the depth ci, and a branch's caller can ask for the depth deep.
ci-results.yaml has no push trigger of its own, since a push run of it would run the branch's copy, and its schedule runs main's newest commit once a day.

ci-results.yaml's job formal-models runs the checks of model properties:
the model each program check that names it gives as the first word of its selector, run with the models command (tools/models/cmd/models) and --enforce-limit at the run's depth, ci on a push and deep on the daily schedule, so the schedule runs it at deep.
It runs on ubuntu-24.04-arm, the runner [the formal models' legs](#what-formal-models-runs) run the same checks on, where each model's limit was measured.
Its select step asks the models command for the legs of those models before step checks, since rule 19 (j) puts no step between checks, tests and upload, and the job installs what a leg needs from that answer:
elan for a Lean model, installed on each such run by .github/actions/install-elan, since no workflow fills an elan cache (.github/ci-notes/ci-caches.md#the-elan-home), and Java, which the models command installs with Apalache when MODELS_JAVA is 1.
It refuses a model that needs Postgres or Bun, naming it:
the job holds no Postgres service, and .github/actions/setup-bun saves Bun to the Actions cache on a run of main, while rule 19 (c) admits one save in the file, the fuzz corpus.
It refuses too a check that names it with a runner other than models, naming the check and its runner, since such a check gives it no model to run.
The job restores the newest Go fuzz corpus of the family models-fuzz-corpus- at both depths, where a model fuzzes, and saves it once, at the depth deep, after the report is uploaded:
the schedule's save is main's, and a branch's deep call saves to that branch's cache scope, which no run of main reads.
No job deletes an entry: each goes after 7 days unread, by GitHub's eviction.
Each attempt of a deep run saves at most one entry: the deep probe's run saved one entry of 53,399 bytes.
Its timeout is one number per depth, twice the time the job took on a probe run of the workflow's own copy, rounded up to the next 10 minutes and at most 360 minutes, GitHub's cap:
70 minutes at deep (32 min 21 s) and 10 at ci (4 min 5 s), the runs named in the comment above it.
The last line of its step summary names the minutes and seconds the job had run, its timeout and the depth, so each run shows how near its limit it came.

No job of the pair holds a private input: with Dispatch reading the run, the private input stays on Dispatch's side, where no branch's code reaches, and the jobs need no secret, no ID token, no tailnet and no broker.
A push run runs the pushed branch's workflow files and code, and the log of a run of this public repository is public, so each stored secret lives in an Environment that admits main alone, which a push run of a branch cannot read.
Rule 19 (q) refuses in either file a read of the secrets context, a grant of id-token: write, and a step of the Tailscale action or of the results action.

What stays the same: a branch's test code still runs in the job that writes the report, and can still print a false verdict, as it could when the job wrote its results through the broker.
The commit, the job and the check of each result are read from GitHub's record of the run and from the files at its commit, never from the job.

## Where a job's tools come from, and the steps that became targets

A job that builds, tests or lints prepares its runner with the checkout, `.github/actions/setup-bazel` and the service containers its tests reach, and no other step installs a tool (R8 of dispatch://INFRA-7803/spec), but for two exceptions:
the lint job's `--runner-worker` case of `.github/scripts/gh-read.test.sh`, which installs nothing, and the quality report's steps (#the-quality-report-in-the-lint-job).
Each tool a test runs that the runner image does not carry is in the data of the target that runs it:
a `ci_tool` repository of a `.github/ci-tools.yaml` row (`bazel/tools/repositories.bzl`), a Debian package that `bazel/deb/packages.lock.json` pins, the Chromium that `bazel/playwright/browsers.lock.json` pins, or the Go SDK Bazel fetched for go.work.
A target names them in `tools` (`bazel/tools/defs.bzl`), and `.bazelrc`'s run-under command, `//bazel/tools:with_tools`, puts each one's directory first on PATH, makes its variables absolute (LEGION_TEST_OMP, LEGION_TEST_CLAUDE, LEGION_TEST_UV, PGBIN, PLAYWRIGHT_BROWSERS_PATH and the rest), and places `@bun_deps`' install in the checkout for a target that runs there and holds `bun_checkout`.
A configuration whose tests run under a command of their own (its `run_under`) names that command after `//bazel/tools:with_tools`, since a second `--run_under` replaces the first.
`setup-bazel` puts the Go SDK on PATH for the host go of the steps and targets that run one, and writes LEGION_RUNNER_TOOLS, the SHA-256 of the runner image's version lines, which `.bazelrc`'s ci configuration passes to every test beside LEGION_SERVICE_IMAGES, the workflows' service images, and LEGION_SERVICE_SETTINGS, the settings the jobs start those services and ci.yaml's port-5433 Postgres with (`.github/scripts/check-ci-images.sh`'s rule 11 holds each string to the workflows).
`setup-bazel` also turns Ubuntu's AppArmor restriction on unprivileged user namespaces off before Bazel runs a test, since the machine watch's test and the daemon launcher's role-namespace tests fail under GITHUB_ACTIONS where the kernel refuses one.

The steps that ran a tool a job installed became targets, and stay targets:
`//.github/actions/architecture-check:action_run` and `//.github/actions/spec-check:action_run` (the composite-action runs and their count checks), `//packages/envoy/internal/dispatch/pmdoc/gen:differential` (the pmdoc differential, which reads CI_BASE_SHA), `//packages/envoy/scripts:e2e_local` (the local acceptance run), `//packages/envoy/infra:provider_schema_test` (the provider schema check), `//tests/models:airlock_ci_test` and `:fixture_ci_test` (each model's leg at the depth ci, with Lean, or Quint, Java and Apalache, from ci_tool repositories), and `//.github/scripts:ci_citations_check`, `:bun_lock_check`, `:biome_tree_check` and `:image_build_inputs_check`.
A manual one runs in the configuration whose patterns name it, since `bazel-shards plan` keeps a manual target a pattern names:
`differential` in `x86-64-base`, which passes `--test_env=CI_BASE_SHA`.
The builds the browser targets read became build targets they hold, `//packages/dispatch:e2e_binaries` and `:e2e_dashboard` (.github/ci-notes/dispatch-browser.md#what-a-browser-target-runs).
#what-the-lint-job-runs lists the lint job's checks.

The two reports that ran `database-skips.sh --report` over the logs of envoy-go's and envoy-go-race-api's legs are steps of `browser-report` now, which read the logs the shard jobs collected, with no tool a step installs (#the-database-skip-reports).
R15 also holds a database-backed test whose database is not set to failing, naming it, under GITHUB_ACTIONS (`testdb.SkipOutsideCI`).
Within the packages they count (#the-database-skip-reports), the reports count every other skip, such as a `t.Skip` left in a test.

## The remote cache each Bazel job reads

`.github/actions/setup-bazel` gives each job that builds or tests a remote cache, so a target whose inputs a run already built or tested is served from the cache and does not run again (R1 of dispatch://INFRA-7803/spec).
The job only reads it: the upload job after the run copies the job's new entries to the bucket.

Which job reads it:

- A job reads it when it builds or tests, its run is not from a fork, all three reader identifiers are set, and the reader role's trust admits the run.

- Each Bazel job of ci.yaml passes the secrets `LEGION_CACHE_BUCKET`, `LEGION_CACHE_REGION` and `LEGION_CACHE_READER_ROLE` to setup-bazel's inputs `cache-bucket`, `cache-region` and `cache-reader-role`, and no workflow or job variable holds them.
  A trusted workflow caller passes only those three secrets explicitly.
  A caller that passes none, as every other workflow that runs setup-bazel, reads no remote cache.

- A fork or a missing identifier prints `setup-bazel: no remote cache: <why>`, starts no reader and writes no remote configuration.
  Outside audit mode, the job runs every requested target and fails no step for that absence.

- A run whose OIDC subject the reader role's trust does not admit makes no sign-in and reads no cache: `decide` prints one `::warning::` that names the event and the ref, and gives `read=false`, so the job runs every requested target (own defect (12), dispatch://INFRA-7803/comment/56884297-e12a-4680-8e21-0cb4fd698378).
  Such a run is a dispatch of ci.yaml on a pull request's own `legion/<key>` branch, whose sign-in the role would refuse.
  `decide` holds the trust's subjects in one list, `ADMITTED_SUBJECTS`: a `pull_request` event, and the refs `refs/heads/gh-readonly-queue/main/*`, `refs/heads/main`, `refs/heads/scratch/*` and `refs/heads/automation/merge-bot/*`, the live reader role's `sub` list, which `deploy/aws/ci-cache/Pulumi.yaml` declares (the merge bot's line from cybermonklabs/legion#7705).
  A change to the role's list changes that one list.
  A pull_request event's subject is `pull_request`, and every other event's is its ref, so a dispatch on a `scratch/` tag reads no cache.

- A sign-in that fails on a run the trust admits fails the job: the sign-in step does not continue on error, since a refusal on `main` or in a merge group is a fault of the cache's setup to fix.
  R20's outage path is another case: the sign-in succeeded and the bucket does not answer, and the job runs on (the table below).

- `.github/actions/setup-bazel/remote-cache.sh decide` makes that choice, and `remote-cache.test.sh` beside it holds each case.

How it reads it:

- setup-bazel fetches bazel-remote from the `bazel-remote` row of `.github/ci-tools.yaml`, or its `bazel-remote-aarch64` row on an arm64 runner, held to the row's digest as bazelisk is, and starts it with `--dir=$RUNNER_TEMP/bazel-remote --max_size=20 --storage_mode=uncompressed --grpc_address=127.0.0.1:9092 --http_address=127.0.0.1:9093 --num_uploaders=0`.

- `--storage_mode=uncompressed` keeps each entry as Bazel sent it, and `--num_uploaders=0` makes the job's bazel-remote write nothing to the bucket.

- The pinned `aws-actions/configure-aws-credentials` action assumes the reader role with the job's OIDC token.
  It takes the role and the region from setup-bazel's inputs and requests a 3600-second session.
  Each reader job grants `id-token: write` and ends within 60 minutes.
  With `output-env-credentials: false` it exports neither the region nor the session's three credentials to the job's environment: the pinned source's `exportRegion` and `exportCredentials` export only where that input is true.
  With `output-credentials: true` it gives the three credentials as its step outputs, each masked.

- setup-bazel builds `bazel-cache` as a Bazel target once per job, before starting the reader.
  It discovers its executable path with `bazel info execution_root` and `bazel cquery --output=files`, before the build.
  It installs a real executable copy under `$RUNNER_TEMP/bazel-ci-bin` and uses its bundle command to collect that build's native invocation as `helpers-0000`; no symlink into cleaned Bazel outputs remains.
  The setup action's `job` input includes the matrix identity so this invocation belongs to the same artifact pair as the job's other invocations.

- bazel-remote uses `--s3.auth_method=access_key`, the region and bucket identifiers, and `--s3.endpoint=s3.us-east-1.amazonaws.com`, and reaches S3 over HTTPS with no proxy between.
  Its S3 client, minio-go v7.0.98 in bazel-remote v2.6.4, sends each request for an Amazon endpoint to the bucket's dual-stack host, `<bucket>.s3.dualstack.us-east-1.amazonaws.com`, and not to the endpoint it is given.
  A local recorder, `bazel-s3proxy`, stood between them before, and it refused every request to that host with a plain-text 403, which minio read as `Access Denied.`: every job's first remote-cache call failed (own defect (11), dispatch://INFRA-7803/comment/cd5377e7-2862-4602-adca-ddd98b22b406).
  So the jobs start no proxy and write no request record, and S3's own server access logs count the bucket's requests (dispatch://INFRA-7803/comment/0ed95db4-fca4-4f4e-8124-1d9a54052d7c).
  The three temporary AWS credentials reach it only as `BAZEL_REMOTE_S3_ACCESS_KEY_ID`, `BAZEL_REMOTE_S3_SECRET_ACCESS_KEY` and `BAZEL_REMOTE_S3_SESSION_TOKEN`.
  A dispatch whose `GITHUB_REF_NAME` starts with `scratch/` uses `--s3.prefix=scratch`.
  Every other run uses the shared prefix, matching the uploader's namespace rule.

- Startup waits up to 30 seconds for bazel-remote's gRPC port.
  A failed start adds no remote configuration and stops the process it started.
  Its log is not printed or uploaded because bazel-remote includes the bucket in its startup log.

- An `always()` step stops bazel-remote after the job's last Bazel command (`remote-cache.sh stop`).
  Cleanup checks the PID's process start time and signals no unrelated process.
  Stopping the cache reader gives its owned process five seconds to handle TERM.
  If it needs KILL, stop returns failure even after termination succeeds.
  KILL only requests exit, so stop observes the same PID and start time for at most five further seconds before removing process state.
  If that identity still runs, stop returns failure and retains the PID state for another cleanup attempt.
  The daily comparison still records its own bucket requests into `$RUNNER_TEMP/bazel-s3-requests`, as `bazel-cache daily` requires, and no step uploads that directory.

Where each private value goes, and where it never goes:

- Of setup-bazel's steps, the bucket reaches the reader decision and the reader's start, the region those two and the sign-in, and the role the reader decision and the sign-in.
  The shard, browser and lint jobs, the only jobs with a daily comparison, give that step the bucket and the region as well, and never the role.
  Each is in a step's own `env:` or the sign-in's input, never in a workflow or job variable.

- The session's three credentials reach the reader's start and, in the shard, browser and lint jobs, the daily comparison, as `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and `AWS_SESSION_TOKEN` in each step's own `env:`.
  The reader's start takes them from the sign-in's outputs `aws-access-key-id`, `aws-secret-access-key` and `aws-session-token`, and the daily comparison from setup-bazel's outputs of those names, which pass the sign-in's on.
  Where the job did not sign in, each output is empty, and the daily comparison fails for the missing credentials.

- No Bazel command's environment holds any of them.
  Bazel writes its client's whole environment into each invocation's build events (`--client_env` in the unstructured command line, as tools/bazelci/testdata/README.md records), and the job uploads those events in its `bazel-results-*` artifact.
  So a variable of the workflow's or the job's `env:`, or one a step exported, would be in every invocation's events.

- A job granted `id-token: write` holds two more such values: the runner sets `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN` in each of its steps, and a process with both can ask for the job's OIDC token.
  Each step that runs a Bazel command unsets both before it.
  A step added to such a job that runs Bazel unsets them too.

The lines it adds to `~/.bazelrc`, each `common` so every command that takes it reads it:

| Line | Why |
| --- | --- |
| `--remote_cache=grpc://127.0.0.1:9092` | the job's own bazel-remote |
| `--remote_upload_local_results=false` | the job writes nothing to the cache; the upload job does |
| `--remote_download_minimal` | a served action's outputs stay in the cache unless a later action reads them |
| `--remote_download_regex=.*testlogs/.*` | a served test's log (`test.log`), JUnit report (`test.xml`) and undeclared outputs still reach bazel-testlogs, where the job reads them |
| `--remote_timeout=10s` | a read the bucket does not answer ends within it; Bazel 8.9.0's default is 60 s |
| `--remote_retries=1` | one retry of a read; the default is 5 |
| `--remote_retry_max_delay=1s` | the wait before that retry |
| `--experimental_circuit_breaker_strategy=failure` | past the threshold, Bazel stops reading the cache for the rest of the invocation, so an outage costs seconds and not 10 s an action |
| `--experimental_remote_failure_rate_threshold=10` | the share of failed calls, in percent, that opens the breaker |
| `--experimental_remote_failure_window_interval=60s` | the window that share is counted over |

The last six are R20's values: when the bucket does not answer, a read is a miss and the action runs, so the job takes about as long as a full miss and fails nothing for it.
A step that reads an action's output from `bazel-bin` after its build finds it only where the job built it: `--remote_download_minimal` leaves a served output in the cache, so such a step asks Bazel for it on its own command (`--remote_download_outputs=toplevel`, or a `--remote_download_regex` of its own).

What every job's `~/.bazelrc` holds, whether it reads the remote cache or not:

- `common --disk_cache=$RUNNER_TEMP/bazel-new`: empty at the job's start, it holds what this job's own actions made, of which each invocation's cache artifact keeps the entries its run's scope takes for the upload job (#the-shard-browser-and-lint-jobs-run-the-plans-entries).
  No step restores a disk cache from the Actions cache any more, and `.github/workflows/ci-caches.yaml` saves none (`.github/ci-notes/ci-caches.md#the-bazel-caches`).

- `build:ci --build_event_json_file=$RUNNER_TEMP/bazel-invocation/bep.json` and `build:ci --execution_log_compact_file=$RUNNER_TEMP/bazel-invocation/execution-log.binpb.zst`: each build, test and run invocation under `--config=ci` writes its build events and its compact execution log there, and replaces the last invocation's, so the step that runs an invocation reads the two before the next one starts.
  A `--config=ci` cquery or info reads build lines too and rewrites the two files, which the step has read by then.

- The two lines are setup-bazel's and not `.bazelrc`'s because Bazel 8.9.0 creates neither file's directory: in a pod on 2026-12-06, an invocation whose directory was missing printed `Unable to write to '…/bep.json'. Omitting --build_event_json_file.`, and one whose log's directory was missing failed with `Error initializing execution log: … (No such file or directory)`.
  setup-bazel makes `$RUNNER_TEMP/bazel-invocation` before it names it, and a `--config=ci` command outside CI writes neither file.

- A `--build_event_json_file` or `--execution_log_compact_file` on a command line replaces the rc's: `bazel-shards run` passes both for each invocation, in a directory of its own, so no invocation of a shard, browser or lint job replaces another's.

What `.bazelrc`'s ci configuration holds for the cache:

- No `--nocache_test_results`: a test whose inputs are those of a run that passed it is served that result.

- The daily audit mode is `bazel-shards run --audit`: it cleans the same output base before each group, then applies `--config=audit`, `--disk_cache=`, `--noremote_accept_cached` and test-result disabling flags after configuration flags.
  Plain clean preserves fetched inputs and toolchains; real driver and collector copies outside the cleaned outputs keep collection available.

- `test:ci --test_env=LEGION_RUN_FUZZ_ITERS=2000` and `test:ci --test_env=LEGION_KEPT_PROPERTY_RUNS=8`: a value that differs by the kind of run gives a target a new key in each kind, so it never hits, and these are the counts a pull request ran with.

Each service a test reaches is at a fixed address, `localhost` and the port its job publishes, such as `postgres://postgres:ci@localhost:5432/postgres?sslmode=disable`, since an address that changes between runs gives each test that reads it a new key in every run.
The cost of the published port was measured before (dispatch://INFRA-5962, scratch run 46055613107, three runs each way): go test's package time for `./cmd/dispatch` had a median of 547.8 s through the published port and 460.6 s at the container's address, with the port's proxy, docker-proxy, at 6.8 to 6.9 % of the machine's CPU.
A run that serves the suite from the cache pays neither, and a run that misses pays the proxy.
