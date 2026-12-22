# dependency-cruiser

Dependency-cruiser checks imports and cycles against the rules in
[`.dependency-cruiser.json`](../../.dependency-cruiser.json).

## When the Bazel check is added

The check will use version 18.9.0 from the root `package.json` and `bun.lock`.
It will scan `packages/` and `scripts/` and use dependency-cruiser's own
`known-violations.json` format. Run `bazel run //lint/dependency-cruiser:<name>.update`,
where `<name>` is the check's `name` in `targets.bzl`, to rewrite that list.

Files join when they come under those roots and match the existing configuration.
Deleting or moving files out of scope removes their edges from the graph; rewrite
and review the list to remove violations that no longer occur.
