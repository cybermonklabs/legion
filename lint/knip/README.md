# Knip

Knip finds unused JavaScript and TypeScript files, dependencies and exports.
[`knip.jsonc`](../../knip.jsonc) describes the workspaces and entry points.

## When the Bazel check is added

The target will use Knip 6.49.0 from the root `package.json` and `bun.lock`.
It will check the repository. A workspace joins through the root
workspace declaration. If Knip's plugins cannot discover a real entry point,
add it to `knip.jsonc` and name what runs it. Delete the entry when its runner
or file is removed; do not add an entry just to hide an unused file.

Run `bazel run //lint/knip:<name>.update`, using the `name` in `targets.bzl`, to
rewrite `baseline.json` after removing unused code or dependencies. Review the
diff.
