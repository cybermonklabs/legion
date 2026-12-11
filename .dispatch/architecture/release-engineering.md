---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci-images.yaml, .github/actions/install-crane, .bazelrc, MODULE.bazel, MODULE.bazel.lock, bazel/ci_tools.bzl, bazel/go, bazel/sh, bazel/postgres, bazel/seaweedfs, bazel/patches, tools/testservices/seaweedready]
---

## Optional test services

The Go and shell test macros accept an optional `services` list.
`bazel/go/services.bzl` maps PostgreSQL and SeaweedFS service names to their rules and test environment variables.
`bazel/postgres` and `bazel/seaweedfs` use checksum-pinned archives declared through `MODULE.bazel`.
`tools/testservices/seaweedready` provides the SeaweedFS health check.
`bazel/patches` holds the `rules_itest` process-state race fix.

An opted-in target runs through `rules_itest` after its servers pass their health checks.
The selectors exclude its generated manual targets.
An empty `services` list keeps the existing rule and route.
This support changes no existing test target's rule, tags, environment, data or route, and no workflow's jobs or services.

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
