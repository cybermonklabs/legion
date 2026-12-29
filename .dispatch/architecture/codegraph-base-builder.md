---
title: CodeGraph base builder
parent: codegraph-bases
depends_on: {codegraph-bases: build, envoy: build}
paths: [packages/envoy/internal/codegraphbases/builder, packages/envoy/internal/codegraphbases/jobspec, packages/envoy/cmd/codegraph-bases/build.go, packages/envoy/cmd/codegraph-bases/build_test.go, bazel/images/codegraph_builder.bzl, bazel/images/codegraph-builder-smoke.sh]
---

The scheduler renders Jobs through the builder's Job package.
Each pod allocates its generation at startup and uses the release and settings named by its request.
A Job checks the release, exact source revision and parent before it runs the forked CodeGraph engine.
Full builds and updates begin after one regional source list write succeeds. Each bucket must finish its own list write before it publishes a generation.
Full builds and updates happen in the main container.

Each bucket has its own publication and conditional index write.
The Job records its outcomes at the attempt's Job name so the scheduler can read them after the pod exits.
When the source is private, the builder requests a repository-scoped credential from the broker or uses a staged bundle that its account may read.
Test-only commands verify the role of their target buckets before any write.
