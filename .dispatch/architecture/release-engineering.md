---
title: Release engineering
parent: legion
paths: [BUILD.bazel, .github/workflows, .github/scripts, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/setup-bazel, .bazelrc, MODULE.bazel, MODULE.bazel.lock, bazel/ci_tools.bzl, bazel/bun, bazel/go, bazel/sh, bazel/nats, bazel/postgres, bazel/seaweedfs, bazel/tools, bazel/patches, tools/testservices/seaweedready, packages/dispatch/BUILD.bazel, packages/envoy/internal/tests3/BUILD.bazel]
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
It uses the shared `runtime_inputs.py` byte readers and canonical encoding, and passes these browser-specific values to the shared `service-images` and `service-settings` inputs.
The direct-by-name route calls that same shared runtime writer.

Scheduled-main CI admits the existing full and pull-request callers separately.
Their three existing shard units register all eighteen labels with the shared paired-BEP daily comparator; the uncached side disables result reuse, remote reads and uploads.
Ordinary lane conditions, rows and retry policies are unchanged.
All eighteen targets explicitly retain `external`; declarations and a registered guard are not evidence that any target has a complete matching daily-main pair.
Each target needs its own matching pair in this declared configuration before a later eligibility change.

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
