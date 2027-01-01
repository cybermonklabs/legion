# Dispatch server (Go)

`cmd/dispatch` builds `envoy-dispatch`, the Dispatch server; the web app has its own guide, `packages/dispatch/AGENTS.md`.
`packages/envoy/ARCHITECTURE.md`, "The Dispatch server", holds what the server holds, where its settings and routes live, and where its state lives.
The [server guides](../../../../docs/site/src/content/docs/dispatch/server/) hold the operator details.
The site's sidebar lists each page of that directory, so a new guide adds only its own page, and no heading or link in `README.md`.
The migration rules are in the comment of `Load` in [`pgmigrate/set.go`](../../internal/pgmigrate/set.go), the [store's README](../../internal/dispatch/store/README.md) and "Invariants" of [`packages/envoy/ARCHITECTURE.md`](../../ARCHITECTURE.md), and every error code the API's error writers render is declared in [`apicode`](../../internal/dispatch/api/apicode), whose package documentation says where a new code and its records go.
The [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) lists the settings.
The [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/) and [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) list the routes.

## Rules

- A route is one route file in package `api`, whose declaration states its policy; its module's defaults fill each policy field the declaration leaves at its zero value (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server").

- See [The Dispatch server](../../ARCHITECTURE.md#the-dispatch-server) for route and schema changes during rolling releases.

- A deployment can run an older build than `main`, so a pull request whose behaviour needs a deployed server says so in its body.

- The cleanup rules in [Clean up as you change](../../../dispatch/AGENTS.md#clean-up-as-you-change) cover this server too.
