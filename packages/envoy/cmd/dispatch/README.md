# Dispatch HTTP server

When a request ends while one of its statements runs, the server cancels the statement and keeps the connection if the database takes that cancel and the statement ends, on the cancel or with its own result, both within 3 s (the abort bound).

See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [problem types](https://cybermonklabs.github.io/legion/dispatch/reference/problems/) (one entry for each `/api/v2` refusal code), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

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

Run `bazel test //packages/envoy/cmd/dispatch:dispatch_test` from the repository root for the first shard of this package's tests, and `:dispatch_test_shard_<n>` for each other one.
