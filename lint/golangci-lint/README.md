# golangci-lint

Golangci-lint runs the Go linters selected in [`.golangci.yml`](../../.golangci.yml).

## When the Bazel checks are added

The checks will use the v2.15.0 pin in `.github/ci-tools.yaml`.

`packages/daemon`, `packages/envoy/infra`, `tools`, `scripts/red-at-base`, and
`scripts/nats-census` will each have a target and a `<module>.json` list.
Give a new module its own entry in `targets.bzl`, with its module path, source
inputs and list. Remove the entry and list when the module goes away.

The `packages/envoy` module will use measured groups of Go packages instead.
An inner group starts at a directory with a `BUILD.bazel` (for example,
`internal/dispatch/api` is a single-package group in the design). Each group
excludes any inner group roots below it. The outer `./...` group checks the
remaining packages. Each group uses its own root's source aggregates and has
its own `packages_envoy_<group>.json` list.

Size each group, including the outer group, for at most 240 seconds in a cold
build Job. A single package above 240 seconds gets a group of its own. A
single package above 480 seconds, or an outer group that still cannot fit its
240-second bound after splitting, requires a fix before the checks are
adopted. Verify each group's run against the eight-minute merge-group limit.
A group measured above 12 GiB peak memory runs with the `exclusive` tag.

A new Go package joins the deepest group that contains it through that root's
source aggregates. If a group needs to split, move the existing list entries
with their packages and exclude the new root from the outer group. Removing
a package removes its findings; remove a group entry and its list only when
its covered roots are gone, or move its coverage and entries as part of a
regroup.

Run `bazel run //lint/golangci-lint:<name>.update` with the `name` from
`targets.bzl` to rewrite that module or group's list. Review the diff. If the
same change adds a module's source, the list may include only findings in paths
present at the base of that change.
