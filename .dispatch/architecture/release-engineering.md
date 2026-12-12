---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/bazel-test, .github/actions/ci-unit-result, bazel, bazel/ci_tools.bzl, BUILD.bazel, MODULE.bazel, MODULE.bazel.lock, .bazelrc, .bazelversion, tools/bazelci/cmd/bazel-shards, tools/bazelci/configurations]
---

CI's `lint` job runs `bun packages/dispatch/web/scripts/census-ui.ts --lint` through the harness pool to refuse hand-written controls, one-off layout/style values, free-element props and unmigrated card headers across Dispatch and `packages/proof-editor/src`, alongside `//packages/dispatch:build`'s route byte budget enforcement (`check:bundle-budget`).
