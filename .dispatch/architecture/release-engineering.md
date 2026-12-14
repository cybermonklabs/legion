---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/bazel-test, .github/actions/ci-unit-result, bazel, bazel/ci_tools.bzl, BUILD.bazel, MODULE.bazel, MODULE.bazel.lock, .bazelrc, .bazelversion, tools/bazelci, tools/models, tools/stallcontrols, tests/models]
---

The models command runs the conflict proof in separate `quint` and `go` CI legs, with PostgreSQL only where the manifest's Go comparisons require it.
`.github/ci/configurations.json` places the conflict proof's daemon test targets (`daemon_stall_notice_test`, `workflow_stall_notice_test`) in the `formal-models` configuration and out of `daemon-go`, since they need the pinned Quint, so a change to them selects that job.
The Go cache fill uses the same scratch-tree compiler inputs as those comparisons, and `models build-go` builds a Lean model's artifacts before that model's Go tests; each leg restores that build cache but runs every check it selects.
Each `formal-models` leg that runs a Go test builds that model's test binaries with `models build-go` before the timed `models run` (the `go` flag of `models select`), so the `ci` limit times the checks rather than a cold compile.
`models validate` refuses a model whose code list is empty, since selection reads that list to decide which changes run the model.
`tools/stallcontrols` applies each of the conflict proof's daemon controls, `old-policy` among them, to a copy of the repository and runs the replays there, so a control never changes the checkout; each replay's test binary has a deadline a minute before the control's own, so a replay that waits on reads the code never makes fails at its numbered state rather than being killed with no verdict.
