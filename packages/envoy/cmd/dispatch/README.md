# Dispatch HTTP server

The `envoy-dispatch` Go binary serves the Dispatch dashboard and API.
People sign in through a configured Cognito pool, directly with Google, or through Identity-Aware Proxy.
Dispatch identifies people by lowercase email and makes the dashboard's GitHub reads as the GitHub App.
Dispatch keeps application state in Postgres.
The [`subcommands` table](subcommands.go) defines the subcommands and lists them when Dispatch refuses an unknown argument.
See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

## Required configuration

Each feature declares its settings in `cmd/dispatch/settings_<feature>.go`; [`settings.go`](settings.go) orders their rows into one table.
`envoy-dispatch settings` prints that table.
The site generates the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) from this output.

See [Credentials and scopes](../../../../docs/site/src/content/docs/dispatch/server/credentials-and-scopes.md) for how Dispatch authenticates and authorizes callers.
For Google Cloud deployments, see [`envoy-infra:gcp:Dispatch`](../../infra/README.md#gcpdispatch).

## Server guides

Add a new guide as a page in `docs/site/src/content/docs/dispatch/server/` and link it below.
In a change that adds a setting, a route, a mounted path or a migration, `dispatch-readme-guard` refuses a README edit, so link the new page in a change of its own.

- [Webhook redelivery](../../../../docs/site/src/content/docs/dispatch/server/webhook-redelivery.md)

- [Closing stale pull requests](../../../../docs/site/src/content/docs/dispatch/server/closing-stale-pull-requests.md)

- [Merge window](../../../../docs/site/src/content/docs/dispatch/server/merge-window.md)

- [CI reconcile](../../../../docs/site/src/content/docs/dispatch/server/ci-reconcile.md)

- [Moving uploaded files to the bucket](../../../../docs/site/src/content/docs/dispatch/server/moving-uploaded-files.md)

- [Identity](../../../../docs/site/src/content/docs/dispatch/server/identity.md)

- [Local Postgres](../../../../docs/site/src/content/docs/dispatch/server/local-postgres.md)

- [A large test database](../../../../docs/site/src/content/docs/dispatch/server/large-test-database.md)

- [Running locally](../../../../docs/site/src/content/docs/dispatch/server/running-locally.md)

- [The live socket behind a proxy](../../../../docs/site/src/content/docs/dispatch/server/live-socket-behind-a-proxy.md)

- [Checking a deploy](../../../../docs/site/src/content/docs/dispatch/server/checking-a-deploy.md)

- [Running more than one process](../../../../docs/site/src/content/docs/dispatch/server/processes.md)

- [Background loops](../../../../docs/site/src/content/docs/dispatch/server/background-loops.md)

- [Dispatch store and migrations](../../internal/dispatch/store/README.md)

- [Shared migration runner](../../internal/pgmigrate/doc.go) (`go doc ./internal/pgmigrate` from `packages/envoy`)

- [Pre-deploy census](../../../../docs/site/src/content/docs/dispatch/server/pre-deploy-census.md)

- [Node and tuple store census](../../../../docs/site/src/content/docs/dispatch/server/store-census.md)

- [Credentials and scopes](../../../../docs/site/src/content/docs/dispatch/server/credentials-and-scopes.md)

- [Stored-order check](../../../../docs/site/src/content/docs/dispatch/server/stored-order-check.md)

- [Reference graph](../../../../docs/site/src/content/docs/dispatch/server/reference-graph.md)

- [Search](../../../../docs/site/src/content/docs/dispatch/server/search.md)

- [Answering a question](../../../../docs/site/src/content/docs/dispatch/server/answering-a-question.md)

- [Keyed writes](../../../../docs/site/src/content/docs/dispatch/server/keyed-writes.md)

- [Access log](../../../../docs/site/src/content/docs/dispatch/server/access-log.md)

- [Reads at a past time](../../../../docs/site/src/content/docs/dispatch/server/reads-at-a-past-time.md)

- [Dispatch topics](../../../../docs/site/src/content/docs/dispatch/server/topics.md)

- [Document edit operations](../../../../docs/site/src/content/docs/dispatch/server/document-edit-operations.md)

- [Element weights](../../../../docs/site/src/content/docs/dispatch/server/element-weights.md)

- [API errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md)

- [Backfills](../../../../docs/site/src/content/docs/dispatch/server/backfills.md)

- [Giving a project to another owner](../../../../docs/site/src/content/docs/dispatch/server/project-ownership.md)

- [Merge-group cancel](../../../../docs/site/src/content/docs/dispatch/server/merge-group-cancel.md)

- [Rewrite and Define](../../../../docs/site/src/content/docs/dispatch/server/rewrite-and-define.md)

- [Adding a lens kind](../../../../docs/site/src/content/docs/dispatch/server/adding-a-lens-kind.md)

- [Converting a pre-mortem](../../../../docs/site/src/content/docs/dispatch/server/converting-a-pre-mortem.md)

## Input errors

[Input errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md)

## Document errors

[Document errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md)

## Comment errors

[Comment errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md)

### The `merge-window` check run

[The `merge-window` check run](../../../../docs/site/src/content/docs/dispatch/server/merge-window.md#the-merge-window-check-run)

### Profiling

[Profiling](../../../../docs/site/src/content/docs/dispatch/server/running-locally.md#profiling)

### Two builds at once

[Two builds at once](../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once)

### The Legion state intake

[The Legion state intake](../../internal/dispatch/legion/intake.go) (`legion.Intake`)

### Pre-deploy census

[Pre-deploy census](../../../../docs/site/src/content/docs/dispatch/server/pre-deploy-census.md)

### The node and tuple store census

[The node and tuple store census](../../../../docs/site/src/content/docs/dispatch/server/store-census.md)

### Backfilling the node and tuple store

[Backfilling the node and tuple store](../../../../docs/site/src/content/docs/dispatch/server/backfills.md#backfilling-the-node-and-tuple-store)

### The type migrations of the block schema

[The type migrations of the block schema](../../internal/dispatch/store/migrations/20261109051232_graph_supertags.up.sql) (each later type migration's header names its own change)

### The view over the store

[The view over the store](../../internal/dispatch/store/migrations/20261109215947_graph_edges_tuples.up.sql)

### Merge-group cancel

[Merge-group cancel](../../../../docs/site/src/content/docs/dispatch/server/merge-group-cancel.md)

### Rewrite and Define

[Rewrite and Define](../../../../docs/site/src/content/docs/dispatch/server/rewrite-and-define.md)

### Adding a lens kind

[Adding a lens kind](../../../../docs/site/src/content/docs/dispatch/server/adding-a-lens-kind.md)

### Converting a pre-mortem

[Converting a pre-mortem](../../../../docs/site/src/content/docs/dispatch/server/converting-a-pre-mortem.md)

### The one removal of a queue's tail

[The one removal of a queue's tail](../../../../docs/site/src/content/docs/dispatch/server/merge-window.md#the-one-removal-of-a-queues-tail)

### Expert press corpus

[Expert press corpus](../../../../docs/site/src/content/docs/dispatch/server/large-test-database.md#expert-press-corpus)

### One pacer per deployment

[One pacer per deployment](../../../../docs/site/src/content/docs/dispatch/server/rewrite-and-define.md#one-pacer-per-deployment)

### The stand-in model

[The stand-in model](../../../../docs/site/src/content/docs/dispatch/server/rewrite-and-define.md#the-stand-in-model)

### The test models

[The test models](../../../../docs/site/src/content/docs/dispatch/server/rewrite-and-define.md#the-test-models)

## Reads at a past time

[Reads at a past time](../../../../docs/site/src/content/docs/dispatch/server/reads-at-a-past-time.md)

## Tests

```sh
cd packages/envoy
export DISPATCH_TEST_DATABASE_URL='postgres://postgres:dispatch@127.0.0.1:55432/dispatch?sslmode=disable'
go test -timeout 20m ./internal/dispatch/api
go test -timeout 20m $(go list ./internal/dispatch/... ./cmd/dispatch/... | grep -v '/internal/dispatch/api$')
go vet ./...
```

Run `internal/dispatch/api` separately with a 20-minute deadline, as the [Go testing guide](../../../../docs/testing.md#gos-package-deadline) recommends.

`./scripts/dev-postgres.sh` prints the database URL to set ([Local Postgres](../../../../docs/site/src/content/docs/dispatch/server/local-postgres.md)).
Its server preloads `pg_stat_statements` and `pg_textsearch` (`-c shared_preload_libraries=pg_stat_statements,pg_textsearch`, replacing the image's own preload argument); the priorities read's bound test, `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan`, reads each statement's database time from `pg_stat_statements` and stops where that module is not preloaded.
When `dispatch-pg` already exists on the pinned image, the script reads `shared_preload_libraries` from its server; where either library is missing (a container created before the script passed that argument), the script refuses it and prints the move-aside commands that dump its databases and restore them into a new container with both libraries preloaded.
To run one API test, use `go test -run '^TestName$' ./internal/dispatch/api` with the test's name.

The commands above do not run the opt-in memory, multiprocess and two-build suites.
Use those suites for claims about real servers running together on one database.
Each needs `DISPATCH_TEST_DATABASE_URL`.

```sh
go test -tags memory -count=1 -timeout 60m ./cmd/dispatch        # resident memory of real servers
go test -tags multiprocess -count=1 -timeout 30m ./cmd/dispatch  # two servers, one database
bash scripts/build-dispatch-build.sh --previous-release --out "$TMPDIR/dispatch-previous"
bash scripts/build-dispatch-build.sh --commit edb69e0d7588ec037847182e74a04a343a0664c9 --out "$TMPDIR/dispatch-first-rollout"
DISPATCH_PREVIOUS_BUILD="$TMPDIR/dispatch-previous" DISPATCH_FIRST_ROLLOUT_BUILD="$TMPDIR/dispatch-first-rollout" \
  go test -tags twobuild -count=1 -timeout 30m ./cmd/dispatch   # this build beside earlier ones
```

[Two builds at once](../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) says what the two-build test runs and why it needs the first-rollout build.
