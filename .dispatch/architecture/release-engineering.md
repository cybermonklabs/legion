---
title: Release engineering
parent: legion
paths: [BUILD.bazel, .github/workflows, .github/scripts, .github/ci-images.yaml, .github/actions/install-crane, bazel/ci_tools.bzl, packages/dispatch/BUILD.bazel, packages/envoy/internal/tests3/BUILD.bazel]
---

## Browser selection and producers

`.github/workflows/ci.yaml` reads the existing Bazel selector's `dispatch_browser_pr` output to admit the pull-request browser lane.
The full `dispatch-browser` lane replaces it when that lane is selected on the same pull-request head.
Scheduled and explicit every-job runs retain their whole-job selection.

`.github/workflows/dispatch-browser.yaml` declares `dispatch-browser-pr/ask-card` against `//packages/dispatch:e2e_ask_card`.
The selected unit keeps its native `bun run e2e:ask-card:run` execution and failure artifacts.
The full lane's Chromium and iPhone shards cover those same four ask-card spec files instead of starting a second ask-card job.

The reusable workflow starts `binaries` for selected shard work, pull-request references, or full-lane alone work.
It starts `dashboard` for shard or embedder work, pull-request references or ask-card work, or full-lane alone, multiprocess, or visual work.
An empty `ci-ok-changes` input runs the producers and jobs required by the caller's lane, as the nightly workflow needs.

A references-only pull-request selection starts the shard job for its references step and starts `merge-references`.
It skips the normal shard browser step, normal shard artifacts, and normal report merge.
The normal `merge` job runs only for selected shard or full-lane alone work whose job was not skipped.
An ask-card, embedder, visual, or multiprocess failure still fails its caller even when normal report merging is skipped.

## CI image input closure

The router reads the existing selector's `browser_image` and `pgvector_textsearch_image` outputs before either caller starts `ci-image-build.yaml`'s `prepare` job.
Both callers retain fail-open admission when `changes` fails and whole-job admission on every-job runs.
Direct dispatches of the reusable image workflow keep their existing build and publication rules.

Each image declares its own image target and `//.github/ci/jobs:<job>_steps` target in `prepare.env`.
The image targets model the Dockerfile and its reads.
The step targets also hold the complete build contexts hashed by `.github/scripts/ci_images.py`: `//:github_docker` for the browser image and `//:github_pgvector_textsearch` for the pgvector-textsearch image.
A new or edited file anywhere inside one context therefore selects that image without selecting the other.
Both step targets include `.github/workflows/ci-image-build.yaml`, `.github/ci-images.yaml`, `.github/scripts/ci_images.py`, and the install-crane and ci-ok-report actions.
The shared setup files select both images, while each image's Dockerfile and context remain isolated from the other image.
Browser suites still use pinned image digests and do not wait for these image builds.

`ci-ok` accepts an unselected caller's skip.
A selected caller must succeed; a skipped, failed, cancelled, or absent selected job, or a failed selector, still fails the verdict.

## Browser shard execution and reports

`packages/dispatch/BUILD.bazel` defines six shards for each of `full`, `pull-request` and `references`.
Each shard runs `.github/scripts/dispatch-browser-shard-suite.sh` with four Playwright workers and the lane's existing project and file selection.
The wrapper starts a real SeaweedFS server in a fresh runtime directory for that execution.
It reuses `dispatch-browser-wait-for-store.sh` and `packages/envoy/internal/tests3/one-collection.sh` for bounded readiness, collection preparation and the no-growth check.
Cleanup checks prepared storage after successful and failed suites or readiness failures, stops the owned processes on exit and signals, and preserves the original failure status and logs.
The existing `e2e/harness-pool.ts` and `e2e/harness-postgres.ts` still start and stop each worker's Postgres; there is no separate browser service framework.

The target puts `leg-report/blob-report`, `leg-report/rows` (count, selection and executed row lists), `dispatch-e2e-record` and any traces in `TEST_UNDECLARED_OUTPUTS_DIR`.
The workflow restores those files from that invocation's BEP through `dispatch-browser-shard-outputs.sh` before its existing artifact uploads.
When the shared daily action has run a fresh comparison, restoration uses its retained first-invocation testlogs, never the newer live testlogs.
The record retains preparation and final no-growth status receipts beside the real store log; they describe those actual helper calls, not a cache-hit proof.
Executed and reused results use the same restoration path, and one lane cannot supply another lane's leftover report.
The existing merge and merge-references row consumer refuses missing or empty leg blobs, row lists and counts, including when no merged report exists.

The shard targets declare Bun, the exact checkout install and PostgreSQL clients with `bazel/tools/defs.bzl`'s `tool_attributes`; their workflow flags select `//bazel/tools:with_tools`.
The image's PostgreSQL 18 server, pgvector and pg_textsearch remain the existing harness's server provider.
`jobs.shard` sets up Bazel and runs `bazel run --config=ci //bazel/tools:publish_bun_checkout` before it generates the API types and builds contracts; that step publishes into the checkout the same `@bun_checkout` archive that `//bazel/tools:with_tools` verifies.
The publisher never overwrites or repairs an existing member; on a checkout that already holds some members, it may publish the missing ones before verification refuses the mismatched existing install.
`jobs.dashboard` prepares the pinned historical dashboard once for `full` with `ensureLegacyPre6421WebDist`, and each `full` shard downloads that copy.
Before the browser tests run, the shard job hashes the actual supplied executables, executable modes, dashboard, contracts, generated API/OpenAPI files and, for `full`, the historical dashboard.
It projects them with `//tools/bazelci/cmd/runtime-inputs browser <lane>`, which reads them with the shared `//tools/bazelci/runtimeinputs` byte readers and writes them with the canonical `//tools/bazelci/inputidentity` encoding, and passes these browser-specific values to the shared `service-images` and `service-settings` inputs.
The direct-by-name route passes the same values to that program's `services` kind, as `bazel-test` does.
No browser target inherits the per-run CI identity: each job's "Set up Bazel" step writes it to `$RUNNER_TEMP/run-identity.env`, and the shard, alone, multiprocess, cross-build, embedder and visual targets start their commands with `.github/scripts/dispatch-browser-run-identity.sh`, which exports it from that file when the test runs, so their test action keys do not change from run to run.
The wrapper starts the file-store readiness check in a session of its own, so stopping that tree at the 180 s deadline never signals the wrapper's own process group.

Scheduled-main CI admits the existing full and pull-request callers separately.
Their three existing shard units register all eighteen labels with the shared paired-BEP daily comparator; the uncached side disables result reuse, remote reads and uploads.
Ordinary lane conditions, rows and retry policies are unchanged.
All eighteen targets explicitly retain `external`; declarations and a registered guard are not evidence that any target has a complete matching daily-main pair.
Each target needs its own matching pair in this declared configuration before a later eligibility change.
