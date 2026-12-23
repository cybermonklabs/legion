# Dispatch HTTP server

The `envoy-dispatch` Go binary serves the Dispatch dashboard and API.
People sign in through a configured Cognito pool, directly with Google, or through Identity-Aware Proxy.
Dispatch identifies people by lowercase email.
It can use short-lived, repository-scoped tokens from the secrets broker to read GitHub for check result comparisons without a GitHub App key.
Architecture reads and the App's background jobs still use the configured App.
Dispatch keeps application state in Postgres.
The [`subcommands` table](subcommands.go) defines the subcommands and lists them when Dispatch refuses an unknown argument.
See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

## Required configuration

Each feature declares its settings in `cmd/dispatch/settings_<feature>.go`; [`settings.go`](settings.go) orders their rows into one table.
`envoy-dispatch settings` prints that table.
The site generates the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) from this output.

`envoy-dispatch config check` records the inputs of each value check and derives group requirements without connecting to services.
A setting whose acceptance depends on a refused, open or required setting enables no requirement outside its circular requirement component.
Within that component each original candidate trigger supports its own group's requirements, but stays open to outside readers.
Either-or companions appear as one requirement listing the alternatives.
Problems are printed once per setting: own-value refusals first, then cross-check refusals and conflicts, then requirements, sorted by name within each class.
Serving boot uses the same judgment and fails with its first problem, but ignores unknown environment variables so it can run with an older deployment's unread settings.
Serving boot reuses the local configuration and App credentials that this judgment loaded.

For a broker-backed result read, the Dispatch access line, the `dispatch: broker-backed GitHub token used` line, and the `dispatch: broker-backed GitHub comparison answered` line share `log_id`.
Join the token-use line's `grant_id` to `grant` on the broker's `broker: released a grant` line.
That line's `request` matches `request_id` on the broker's `broker: grant log` decision line.
The comparison line names the repository and the compared `base` and `head`, but not the authorization header or the response body.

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
The [compatibility testing guide](compatibility-testing.md) covers the two-build inputs and the evidence for a restore.
