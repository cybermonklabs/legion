---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/bazel-test, .github/actions/ci-unit-result, bazel, bazel/ci_tools.bzl, BUILD.bazel, MODULE.bazel, MODULE.bazel.lock, .bazelrc, .bazelversion, tools/bazelci]
---

The formal-models job selects the Envoy merge-state model through its manifest code paths and runs its bounded CI depth with the pinned model tools.
Its Go replays exercise the shared state machine and the Dispatch repository resolver; deep bounds remain off the merge path.
The envoy-go unit step skips that model's Go tests by name, so each runs once, under formal-models; `go-legs.yaml` places `internal/mergestate` in the leg that installs the pinned Quint.

