# Dispatch HTTP server

See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

When a request ends while one of its statements runs, the server cancels the statement and keeps the connection if the database takes that cancel and the statement ends on a cancel, both within 3 s (the abort bound).
Otherwise, or where the cancel's own connection is refused, it closes the connection, as it does at a statement's own deadline.
Where the statement still runs as its connection closes, the connection keeps its place in the pool until the database has ended the session, for up to 15 s more.
A statement that runs on past that is no longer counted in the pool, so the process can then hold more sessions than its connection budget allows for.
A statement on the health, room-appends, listener or lease pool, and a statement that takes a session-level advisory lock, close their connection when their request ends.
Where the database has parsed a statement and then fails to describe it, on a cancel or at the statement's timeout for example, the server also closes that prepared statement at the database, within a further 3 s, and closes the connection if the database refuses that or does not answer.
The health, room-appends, listener and lease pools keep that cleanup within the statement's original context and deadline, rather than taking a further 3 s.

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

Run `bazel test //packages/envoy/cmd/dispatch:dispatch_test` from the repository root for the first shard of this package's untagged tests, and `:dispatch_test_shard_<n>` for each other one.
