---
title: Release engineering
parent: legion
paths: [BUILD.bazel, .github/workflows, .github/scripts, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/setup-bazel, .bazelrc, MODULE.bazel, MODULE.bazel.lock, bazel/ci_tools.bzl, bazel/bun, bazel/go, bazel/sh, bazel/nats, bazel/postgres, bazel/seaweedfs, bazel/tools, bazel/patches, tools/bazelci, tools/testservices/seaweedready, packages/dispatch/BUILD.bazel, packages/envoy/internal/tests3/BUILD.bazel, packages/envoy/scripts, scripts/BUILD.bazel, scripts/sessions, scripts/e2e/lib/BUILD.bazel]
---

# Browser shard execution and reports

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
Before Bazel runs, the workflow prepares the pinned historical dashboard with `ensureLegacyPre6421WebDist` and hashes the actual supplied executables, executable modes, dashboard, contracts, generated API/OpenAPI files and historical dashboard.
It uses `tools/bazelci/runtimeinputs` through the shared Go `runtime-inputs browser` command and the single `inputidentity` encoder, and passes these browser-specific values to the shared `service-images` and `service-settings` inputs.
The direct-by-name route calls that same shared runtime writer.

Scheduled-main CI admits the existing full and pull-request callers separately.
Their three existing shard units register all eighteen labels with the shared paired-BEP daily comparator; the uncached side disables result reuse, remote reads and uploads.
Ordinary lane conditions, rows and retry policies are unchanged.
All eighteen targets explicitly retain `external`; declarations and a registered guard are not evidence that any target has a complete matching daily-main pair.
Each target needs its own matching pair in this declared configuration before a later eligibility change.

# Browser selection and producers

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

# CI image input closure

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

# Optional test services

The Go, shell and Bun test macros accept an optional `services` list.
`bazel/go/services.bzl` maps PostgreSQL, JetStream and core-only NATS, and SeaweedFS service names to their rules and test environment variables.
`bazel/postgres` and `bazel/seaweedfs` use checksum-pinned archives declared through `MODULE.bazel`.
`bazel/nats` uses the existing Bazel-built standalone NATS fixture.
`tools/testservices/seaweedready` provides the SeaweedFS health check.
`bazel/patches` holds the `rules_itest` process-state race fix.

An opted-in target runs through `rules_itest` after its servers pass their health checks.
The selectors exclude its generated manual targets.
The shell and Bun wrappers also accept `service_aliases` and preserve caller tags, including `external`.
An empty `services` list keeps the existing rule and route.
These interfaces do not by themselves move a target off job services or make its results reusable.

The session Bun suite, database-skip controls, callout stack proof and Stage 1 daemon proof own PostgreSQL through these wrappers.
The callout proof supplies its eight static stack executables as Bazel inputs through the existing `--binaries` seam and retains its authenticated NATS lifecycle.
Database-skips and Stage 1 still execute native Go commands against their actual checkout, with the declared SDK and offline workspace module proxy.
Their checkout runner's explicit `--with-declared-tools` argument activates the shared tool wrapper without replacing the outer CPU recorder.

Pi Legion main owns core-only NATS for OMP and a separate PostgreSQL/JetStream pair for its process fixtures.
The dedicated pair reaches both fixtures before module evaluation and remains separate from the core coordinates; score starts no server.
Its existing job activates the declared Go SDK/offline workspace proxy and PostgreSQL clients, retaining actual candidate, label and overlay builds.
The OMP installer can retain its verified original archive for the declared `omp_release` tool.
That repository copies only local bytes, checks the existing worker Dockerfile digest and exposes the existing file-release layout to the rig's unchanged archive/binary verifier.
The wrapper encodes the declared release path as a proper file URI before the rig's existing release lookup.
The job preloads the pinned real Docker judge image and passes its platform bytes/defaults and effective run settings through the shared action's optional `docker-images` and existing `service-settings` inputs.
Those settings come from the native judge's own argument builder, with runtime-input roles for generated paths and contents, connection coordinates, environment words and row guards.
The runner identity includes the actual Docker engine.
The existing scheduled-main daily comparator registers both Pi Legion labels; their scripts, intentional core-versus-JetStream skips and `external` tags stay unchanged.

The PostgreSQL readiness check reads back encoding, non-C collation, connection ceiling, preloads, ICU availability and archive extensions before tests start.
PostgreSQL and NATS keep their startup timing rows and write separate lifecycle receipts with the label, executable/digest, exact PID/start incarnation, endpoint, state root, readiness and final stop.
In a Linux Bazel test context, callout NATS restarts each get their own incarnation receipt.
The process-tree helper guards signals by start identity; receipts remain in test-owned output directories.

The opt-in setup action exports `LEGION_CHECKOUT_STATE` before Bazel runs.
Only database-skips and Stage 1 inherit it into their keyed test environments.
The existing runtime identity writer hashes semantic HEAD/ref/history/index/dirty and applicable jj facts with its canonical serializer; it excludes index stat-cache refreshes and ignored files.
The declared `checkout_state` tool verifies that inherited identity before the native command and refuses missing or stale values.
