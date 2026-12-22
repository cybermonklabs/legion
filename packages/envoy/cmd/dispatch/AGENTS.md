# Dispatch server (Go)

`cmd/dispatch` builds `envoy-dispatch`, the Dispatch server; the web app has its own guide, `packages/dispatch/AGENTS.md`.
`packages/envoy/ARCHITECTURE.md`, "The Dispatch server", holds what the server holds, where its settings and routes live, and where its state lives.
The [server guides](README.md#server-guides) hold the operator details; the migration rules are [`pgmigrate`'s documentation](../../internal/pgmigrate/doc.go) and the [store's README](../../internal/dispatch/store/README.md), and every error code is declared in [`apicode/codes.go`](../../internal/dispatch/api/apicode/codes.go).
The [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) lists the settings.
The [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/) and [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) list the routes.

## Rules

- A route is one operation file in its module's operation package and one binding in its module's handler package (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server").
  Its policy comes from the operation or the module's defaults.
  Its entries go in the module's own test files.
  A route still in package `api` keeps its route file there until its module moves.

- Two builds serve one database while a release rolls ([Running more than one process](../../../../docs/site/src/content/docs/dispatch/server/processes.md), "Two builds at once").
  Remove a route only in the release after the one that stops calling it, and expand a migration in one release and contract it in the next (the store's README, "Rolling releases").

- A deployment can run an older build than `main`, so a pull request whose behaviour needs a deployed server says so in its body.
