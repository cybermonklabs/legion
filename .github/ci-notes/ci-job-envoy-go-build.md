# Notes for the envoy-go-build targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from envoy-go-build.
A value's own arithmetic stays beside the value.

[Source context for “What the changes job does: the image copy and the shard plan” copied from ci.md](ci.md#what-the-changes-job-does-the-image-copy-and-the-shard-plan)
[Source context for “The commit a change is measured against” copied from ci.md](ci.md#the-commit-a-change-is-measured-against)

## envoy-go-build/edited-migrations

### The commit a change is measured against

The migration target builds and runs the existing edited-migrations command against that base,
with both stores' migrations declared as data.

## envoy-go-build/services

### What the changes job does: the image copy and the shard plan

The `envoy-go-build/services` pattern set of `x86-64-build` builds cmd/dispatch and cmd/listener,
plus internal/cipher/wake, internal/dispatch/envoy, internal/testnats/cmd/refillrig and
loadtest/listenerclient. The listenerwire clients test type-checks the latter four with the host
`go list -deps -export`; a Bazel build checks they compile but writes no export data into the host
Go build cache, so the test builds any export data that cache lacks itself.
