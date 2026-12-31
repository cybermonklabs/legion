---
title: Release engineering
parent: legion
depends_on:
  daemon: build
  envoy: build
paths: [.github, bazel, bazel/ci_tools.bzl, BUILD.bazel, MODULE.bazel, MODULE.bazel.lock, .bazelrc, .bazelversion, tools/quality, tools/models, tools/moves, tools/pinned, packages/dispatch/BUILD.bazel, packages/envoy/internal/tests3/BUILD.bazel, packages/legion-cli, tools/testservices, tools/cioptions, tests/models]
---

The `legion_cli` release family builds the Go commands listed in `.github/legion-cli.json` for Linux and macOS on amd64 and arm64.
The reusable workflow builds the archives and npm packages without write credentials.
Each native runner checks the checksums and runs the command from both packages for its platform before the publisher can use the build.
The worker publisher attests every asset, publishes the four `@sjawhar/legion-cli-*` packages through npm trusted publishing, then creates `legion-cli-v<version>` with the assets and `SHA256SUMS`.
The public GitHub release is the boundary from which the planner counts the next release's changes.

An empty `binaries` object skips the family, and a command listed with `plugins: []` ships without a plugin launcher.
The worker image holds each listed command in its platform package, and puts a command marked `image: true` on `PATH`.
It takes the platform package that the same run built or, when the family skips, the published one after checking its attestation, and checks it against `SHA256SUMS` before installing it; a manual test image builds the commands without a version stamp.
A plugin that carries a command pins the new platform package version when that family releases and pins the previous public version when it skips.
The Claude Code and Codex npm packages share a release version and each carries only the commands that name it.
A plugin that carries a command marked `floating: false` publishes under the npm dist-tag `held`, and the publish step fails if `latest` names that version.
