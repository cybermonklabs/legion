---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/bazel-test, .github/actions/ci-unit-result, bazel, bazel/ci_tools.bzl, BUILD.bazel, MODULE.bazel, MODULE.bazel.lock, .bazelrc, .bazelversion, tools/bazelci, tools/models, tools/stallcontrols, tests/models]
---

The models command runs the conflict proof in separate `quint` and `go` CI legs, with PostgreSQL only where the manifest's Go comparisons require it.
The Go cache fill uses the same scratch-tree compiler inputs as those comparisons; each leg restores that build cache but runs every check it selects.
`tools/stallcontrols` applies each of the conflict proof's daemon controls, `old-policy` among them, to a copy of the repository and runs the replays there, so a control never changes the checkout.
