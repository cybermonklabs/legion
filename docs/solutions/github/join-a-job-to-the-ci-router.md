---
title: "Join a Test to CI: Make It a Bazel Test Target"
category: github
tags:
  - github-actions
  - bazel
  - ci
  - merge-queue
date: 2026-10-27
status: active
module: ci
related_issues: []
symptoms:
  - "a new test never runs in CI"
  - "a test runs in CI on the wrong machine"
---

# Join a Test to CI: Make It a Bazel Test Target

Declare the test in its package's `BUILD.bazel`.
Gazelle writes Go targets (`bazel run //:gazelle`); the Bun and shell macros are in `bazel/bun/defs.bzl` and `bazel/sh/defs.bzl`.
Declare every file, tool and service the test uses.
A change can reach the test only through its declared inputs and the Bazel files that define them.

On a GitHub pull request, `ci` checks the inventory, builds affected targets and runs affected small tests.
There is no job or path filter to add.
The deployment runs `bazel test //...` independently and posts `legion/full-suite` on the tested commit.

Run `bazel test --config=ci <label>` to exercise the target locally.
See [Running tests with Bazel](../../testing/running-tests-with-bazel.md) for target attributes and runtime inputs.
