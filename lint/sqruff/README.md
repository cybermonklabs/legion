# sqruff

Sqruff lints SQL with [`.sqruff`](../../.sqruff).

## When the Bazel check is added

The check will take version 0.44.0 from `.github/ci-tools.yaml`.

Tracked `quality-class=sql` files join through `.gitattributes`. Removing a
file removes it from the check; there is no per-file registration. The list,
`baseline.json`, also counts unparsable sections of existing migrations by
file under `unparsable`.

Run `bazel run //lint/sqruff:<name>.update`, using the `name` in `targets.bzl`,
to rewrite the list after fixing or removing findings. Review the diff.
