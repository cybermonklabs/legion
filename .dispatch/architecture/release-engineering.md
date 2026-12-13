---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci, .github/ci-images.yaml, .github/ci-tools.yaml, .github/actions/install-crane, .github/actions/bazel-test, .github/actions/ci-unit-result, bazel, bazel/ci_tools.bzl, bazel/bazel_patterns.py, bazel/graph-records.sh, bazel/graph_records.bzl, bazel/sh/graph-replay.sh, BUILD.bazel, MODULE.bazel, MODULE.bazel.lock, .bazelrc, .bazelversion, tools/bazelci/cmd/bazel-shards, tools/bazelci/configurations]
---

The configured catalog in `.github/ci/configurations.json` supplies target membership, graph preparation identity and any combined graph step bound.
The shared invocation projection in `bazel/bazel_patterns.py` reads the admitted workflow's setup and environment without deciding selection.
`tools/bazelci/cmd/bazel-shards` prepares graph records before native Bazel execution and performs the final source gate afterward on the same deadline.
Its native follower retains BEP inode ownership, producer reaping, completion EOF and known-failure precedence.
`bazel/graph-records.sh` and `bazel/graph_records.bzl` both use the record boundary's validator, including records that replay does not consume.
Repository-time validation requires the client's `python3` and reads the watched source tree before transport can flatten a symlink.
The repository copies raw payload bytes to stable declared paths; producer paths and phase timing stay outside test action inputs and environments.
The lint workflow keeps its existing job admission and placement holds.
The shared archive reader owns manifest pins, source fallback and extraction for NATS and host-selected CI executables.
The tool runtime supplies changie to release fold checks and the complete workspace SDK to Darwin vet without changing other host-Go consumers.
