# Dispatch HTTP server

See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

When a request ends while one of its statements runs, the server cancels the statement and keeps the connection if the database takes that cancel and the statement ends, both within 3 s (the abort bound), whether it ends on the cancel or with its own result.
Otherwise, or where the cancel's own connection is refused, it closes the connection, as it does at a statement's own deadline.
Where the statement still runs as its connection closes, the connection keeps its place in the pool until the database has ended the session, for up to 15 s more.
A statement that runs on past that is no longer counted in the pool, so the process can then hold more sessions than its connection budget allows for.
A statement on the health, room-appends, listener or lease pool closes its connection when its request ends, and so does a statement that takes a session-level advisory lock and fails.

## Build and run

```sh
cd packages/envoy
go build -o envoy-dispatch ./cmd/dispatch
./envoy-dispatch settings
```

`bun run dispatch:local` empties and reseeds the local database `dispatch_local`.
Where `DATABASE_URL` names a loopback address or a Unix socket, it empties the database behind that URL instead, even a remote one through a tunnel.
Unset it unless you mean to erase that database.
[Running locally](../../../../docs/site/src/content/docs/dispatch/server/running-locally.md) says how to keep your data between runs.
Run it from the repository root:

```sh
bun run dispatch:local
```

## Tests

Run `bazel test //packages/envoy/cmd/dispatch:dispatch_test` from the repository root.
