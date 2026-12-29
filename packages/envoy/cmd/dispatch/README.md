# Dispatch HTTP server

See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

## Build and run

```sh
cd packages/envoy
go build -o envoy-dispatch ./cmd/dispatch
./envoy-dispatch settings
```

`bun run dispatch:local` empties and reseeds the local database `dispatch_local`.
Where `DATABASE_URL` names a loopback address or a Unix socket, it empties the database behind that URL instead, even a remote one through a tunnel.
Unset it unless you mean to erase that database.

```sh
bun run dispatch:local
```

## Measurements outside Bazel

The version-size measurement and the repack command's copy and source-timeout checks run in an external build Job with the `versionmeasure` build tag.
The Bazel vet targets compile these files, but no Bazel target runs them: the size measurement exceeds the 60-second case cap, and the repack checks start their own PostgreSQL 18 cluster with pgvector and pg_textsearch.
Run each by name from `packages/envoy`: `go test -tags versionmeasure -count=1 -timeout 90m -run '^<name>$' ./cmd/dispatch`, with `DISPATCH_TEST_DATABASE_URL` naming a test PostgreSQL server and `pg_config` on `PATH` naming a PostgreSQL 18 whose library holds pgvector and pg_textsearch.

## Tests

<<<<<<< 7e88b86073e3345cd42889689480e4c545a67dc1
Run `bazel test //packages/envoy/cmd/dispatch:dispatch_test` from the repository root for the first shard of this package's tests, and `:dispatch_test_shard_<n>` for each other one.
`bazel query 'tests(//packages/envoy/cmd/dispatch:all)'` lists every test target.
=======
Run `bazel test //packages/envoy/cmd/dispatch:dispatch_test` from the repository root for the first shard of this package's untagged tests, and `:dispatch_test_shard_<n>` for each other one.
>>>>>>> d13d4984341f11b79e952beb5146c1363e478625
