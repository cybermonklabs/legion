---
title: Release engineering
parent: legion
depends_on:
  daemon: build
  envoy: build
paths: [.github, bazel, bazel/ci_tools.bzl, BUILD.bazel, MODULE.bazel, MODULE.bazel.lock, .bazelrc, .bazelversion, tools/quality, tools/models, tools/moves, tools/pinned, packages/dispatch/BUILD.bazel, packages/envoy/internal/tests3/BUILD.bazel, tools/testservices, tools/cioptions, tests/models]
---

## Tool copies

Each tool row of `.github/ci-tools.yaml` and `bazel/tools/pins.yaml` whose second source is `ghcr-mirror` has a copy in `ghcr.io/cybermonklabs/legion/ci`, stored as a blob under the row's digest.
`.github/scripts/ci-tools.sh` and `bazel/ci_tools.bzl` read that copy when the row's primary does not serve the bytes.
`.github/workflows/tool-mirrors.yaml` runs `.github/scripts/publish-tool-mirrors.py`, which stores each missing copy with ORAS after it checks the bytes against the row's digest.
It publishes from main only: on a push that changes a manifest, once a day, and on a dispatch whose `ref` input names the commit to read the manifests from.
On a pull request it checks the copies and pushes nothing.
ORAS itself is a row of `.github/ci-tools.yaml`, so the publisher installs it with a digest check and the package's copy as its second source.
`//:tool_mirrors_test` holds the publisher's manifest list to every manifest a reader names, and runs the publisher against a local registry.
