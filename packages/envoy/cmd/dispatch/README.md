# Dispatch HTTP server

When a request ends while one of its statements runs, the server cancels the statement and keeps the connection if the database takes that cancel and the statement ends, on the cancel or with its own result, both within the abort bound ([`AbortedStatementBound`](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)).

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

## Tests

Run `bazel test //packages/envoy/cmd/dispatch:dispatch_test` from the repository root for all shards of `dispatch_test` and every test target made from it, and `:dispatch_test_shard_<n>` for one shard.
