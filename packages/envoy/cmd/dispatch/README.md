# Dispatch HTTP server

The `envoy-dispatch` Go binary serves the Dispatch dashboard and API.
People sign in through a configured Cognito pool or directly with Google.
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

For a broker-backed result read, the Dispatch access line, the `dispatch: broker-backed GitHub token used` line, and the `dispatch: broker-backed GitHub comparison answered` line share `log_id`.
Join the token-use line's `grant_id` to `grant` on the broker's `broker: released a grant` line.
That line's `request` matches `request_id` on the broker's `broker: grant log` decision line.
The comparison line names the repository and the compared `base` and `head`, but not the authorization header or the response body.

See [Credentials and scopes](../../../../docs/site/src/content/docs/dispatch/server/credentials-and-scopes.md) for how Dispatch authenticates and authorizes callers.
For Google Cloud deployments, see [`envoy-infra:gcp:Dispatch`](../../infra/README.md#gcpdispatch).

When Google refuses a refresh under domain sign-in, Dispatch ends the person's browser sessions and records a hold without revoking their personal tokens or secrets broker credentials.
Dispatch refuses held personal tokens, and a broker configured to check holds refuses the person's broker credentials when Dispatch reports a hold.
If the broker cannot get a fresh hold answer, it can use the last one it saved.
[Running Dispatch](../../../../docs/site/src/content/docs/dispatch/running-dispatch.md#when-google-refuses-a-persons-refresh) explains the refusals and how signing in again restores access.
See [the broker operator guide](../../../../docs/site/src/content/docs/broker/operate.md#how-the-broker-reads-whether-dispatch-holds-a-persons-credentials) for the configuration and outage behavior.
Dispatch refuses to start in Identity-Aware Proxy mode because it would keep no Google refresh token.
[Checking the domain at deploy time](../../../../docs/site/src/content/docs/dispatch/running-dispatch.md#checking-the-domain-at-deploy-time) explains the boot refusal for a mismatched domain, the people census and the command to run when the domain changes on purpose.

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
