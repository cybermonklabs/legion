# Biome limits

Biome is pinned to 2.5.15 in the root [`package.json`](../../package.json) and
[`bun.lock`](../../bun.lock), which also selects the repository's patch. The
limits checks will use that same dependency and a separate configuration.
The root Biome check keeps its existing rules.

## When the Bazel checks are added

The two checks will cover tracked `quality-class=typescript` and
`quality-class=javascript` paths. They will check cognitive complexity (15),
lines per function (60), lines per file (1,000) and nested test suites (5).
The complexity and lines-per-function limits will exempt test files.

Files join or leave through their tracked class in `.gitattributes`, not a
per-package target. Each check will have a separate JSON list named by its
`baseline` in `targets.bzl`. Run `bazel run //lint/biome-limits:<name>.update`
for the entry that covers the affected file class to rewrite its list after
fixing or removing findings. Review the diff.
