# Dispatch HTTP server

The `envoy-dispatch` Go binary serves the Dispatch dashboard and API.
People sign in through a configured Cognito pool, directly with Google, or through Identity-Aware Proxy.
Dispatch identifies people by lowercase email.
Dispatch keeps application state in Postgres.
The [`subcommands` table](subcommands.go) defines the subcommands and lists them when Dispatch refuses an unknown argument.
See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

When a request ends while one of its statements runs, the server cancels the statement and keeps the connection if the database takes that cancel and the statement ends on a cancel, both within 3 s (the abort bound).
Otherwise, or where the cancel's own connection is refused, it closes the connection, as it does at a statement's own deadline.
Where the statement still runs as its connection closes, the connection keeps its place in the pool until the database has ended the session, for up to 15 s more.
A statement that runs on past that is no longer counted in the pool, so the process can then hold more sessions than its connection budget allows for.
A statement on the health probe's pool or the room-appends pool, and a statement that takes a session-level advisory lock, close their connection when their request ends.

## Required configuration

Each feature declares its settings in `cmd/dispatch/settings_<feature>.go`; [`settings.go`](settings.go) orders their rows into one table.
`envoy-dispatch settings` prints that table.
The site generates the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) from this output.

See [Credentials and scopes](../../../../docs/site/src/content/docs/dispatch/server/credentials-and-scopes.md) for how Dispatch authenticates and authorizes callers.
For Google Cloud deployments, see [`envoy-infra:gcp:Dispatch`](../../infra/README.md#gcpdispatch).

## Server guides

Add new guides in `docs/site/src/content/docs/dispatch/server/`, where the site's sidebar lists them automatically.
Add no heading, list entry or link to this README; a new server guide adds only its own page.

## Build and run

```sh
cd packages/envoy
go build -o envoy-dispatch ./cmd/dispatch
./envoy-dispatch settings
```

The image builds the server the same way, with `-X main.buildCommit=<commit>` among its `-ldflags` ([`docker/Dockerfile`](../../docker/Dockerfile)), and Bazel builds it as `//packages/envoy/cmd/dispatch:dispatch`.
`envoy-dispatch settings` prints each setting and when it is required; `DATABASE_URL` is the one setting required without condition: the server and every subcommand that opens the database need it.
With no argument the binary serves.

```sh
bun run dispatch:local
```

Run at the repository root, it builds the web app and this server from the tree, starts Postgres with `packages/envoy/scripts/dev-postgres.sh` unless `DATABASE_URL` is set (it must name a database on this machine, and any other is refused), empties and seeds that database, and prints the URL that opens the dashboard signed in ([Running locally](../../../../docs/site/src/content/docs/dispatch/server/running-locally.md)).
To run the server on a database that keeps what you put in it, follow [Running it on your machine](https://cybermonklabs.github.io/legion/dispatch/running-dispatch/#running-it-on-your-machine), which runs `go -C packages/envoy run ./cmd/dispatch` with the settings a local server needs.

## Tests

Run `bazel test //packages/envoy/cmd/dispatch:dispatch_test` from the repository root.
