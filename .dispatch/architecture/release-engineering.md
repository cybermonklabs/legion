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
