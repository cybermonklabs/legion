---
title: "A fixture shared by two tests is an input of both Bazel targets"
category: github
tags:
  - ci
  - bazel
  - shared-fixture
date: 2026-10-29
status: active
module: .github/workflows
---

# A fixture shared by two tests is an input of both Bazel targets

When two tests compare their answers through a shared fixture, both test targets declare the fixture in `data`.
A change to that fixture then reaches both targets through the Bazel graph.
Declaring it on only one target lets that half pass while the other half never runs, which proves nothing about drift.

For a fixture-only change, check that Bazel's reverse dependencies reach both test targets.
Do not rely on one target's broader source set to cover the other target's read.

## Evidence

- sjawhar/legion#2478, review round 4: `packages/contracts/fixtures/checks-settlement/listener-rules.json`
  is read by `packages/daemon/internal/daemon/check_settlement_test.go:56` and
  `packages/envoy/internal/cistore/settlement_fixture_test.go:56`. The `test` filter reached it
  through `packages/contracts/**`; `envoy_go` lists its fixtures one by one and did not name it,
  so a change to the fixture alone skipped the Envoy half. Fixed in 72675d21 (`ci.yaml` `envoy_go`,
  three RULES entries); with the RULES and without the filter line the check failed with
  `envoy-go reads packages/contracts/fixtures/checks-settlement/listener-rules.json, which its
  filter envoy_go does not match`.
