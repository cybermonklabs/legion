---
title: Release engineering
parent: legion
depends_on: {daemon: build, envoy: build, contracts: build}
paths: [.github, bazel, bazel/ci_tools.bzl, BUILD.bazel, MODULE.bazel, MODULE.bazel.lock, .bazelrc, .bazelversion, tools/ci-retire, tools/quality, tools/models, tools/moves, packages/dispatch/BUILD.bazel, packages/envoy/internal/tests3/BUILD.bazel, tools/testservices, tools/testkeys, tests/models]
---

The worker image also holds `agent-secrets`, and the Listener image also holds `agent-secrets` and `envoy-infra`.
A change of `agent-secrets` alone gives the worker image no new version, and a change of `envoy-infra` alone gives the Listener image none: in `.github/release-version-args.json`, the `legion` paths leave out the first and the `legion_envoy` paths the second, by choice.
The image under a commit's tag, when that commit's run publishes one, holds the change, and a version tag holds it from the next release of the image's own family.
