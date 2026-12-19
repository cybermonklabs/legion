---
title: Release engineering
parent: legion
<<<<<<< 45bc301013dc8f1ed3c2244badc9bb5e4ee68b6f
depends_on: [envoy]
paths: [.github/workflows, .github/scripts, .github/ci, .github/ci-notes, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/install-strace, bazel, bazel/ci_tools.bzl, BUILD.bazel, MODULE.bazel, MODULE.bazel.lock, .bazelrc, .bazelversion, tools/bazelci, packages/dispatch/BUILD.bazel, packages/envoy/internal/tests3/BUILD.bazel, tools/testservices]
=======
depends_on: {envoy: build}
paths: [.github/workflows, .github/scripts, .github/ci, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/install-strace, bazel, bazel/ci_tools.bzl, BUILD.bazel, MODULE.bazel, MODULE.bazel.lock, .bazelrc, .bazelversion, tools/bazelci, packages/dispatch/BUILD.bazel, packages/envoy/internal/tests3/BUILD.bazel, tools/testservices]
>>>>>>> 162b61e30f967444ede8e8b9fc45cd9d321f3d83
---
