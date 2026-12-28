# Dispatch HTTP server

See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

## Build and run

```sh
cd packages/envoy
go build -o envoy-dispatch ./cmd/dispatch
./envoy-dispatch settings
```

From the repository root, start a disposable local instance:

```sh
bun run dispatch:local
```

This command empties and reseeds `dispatch_local`, or, where `DATABASE_URL` names a loopback address or a Unix socket, the database behind it, even a remote one through a tunnel.

## Tests

Run `bazel test //packages/envoy/cmd/dispatch:dispatch_test` from the repository root.
