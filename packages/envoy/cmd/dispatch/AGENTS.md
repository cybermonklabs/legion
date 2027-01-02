# Dispatch server (Go)

`cmd/dispatch` builds `envoy-dispatch`, the Dispatch server; the web app has its own guide, `packages/dispatch/AGENTS.md`.
`packages/envoy/ARCHITECTURE.md`, "The Dispatch server", holds what the server holds, where its settings and routes live, and where its state lives.
The [server guides](../../../../docs/site/src/content/docs/dispatch/server/) hold the operator details.
The site's sidebar lists each page of that directory, so a new guide adds only its own page, and no heading or link in `README.md`.
The migration rules are in the comment of `Load` in [`pgmigrate/set.go`](../../internal/pgmigrate/set.go), the [store's README](../../internal/dispatch/store/README.md) and "Invariants" of [`packages/envoy/ARCHITECTURE.md`](../../ARCHITECTURE.md), and every error code the API's error writers render is declared in [`apicode`](../../internal/dispatch/api/apicode), whose package documentation says where a new code and its records go.
The [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) lists the settings.
The [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/) and [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) list the routes.

## Rules

- A route is one route file in package `api` or in the package of its subject below it, whose declaration states its policy; its module's defaults fill each policy field the declaration leaves at its zero value (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server").

- See [The Dispatch server](../../ARCHITECTURE.md#the-dispatch-server) for route and schema changes during rolling releases.

- An answer type that embeds a model and replaces one of its JSON fields declares the embedded model before the replacement field, as `PlanFactsRead` does in `internal/dispatch/api/core/legionkit/plan_trees.go`.
  `encoding/json` writes the outer field in either order.
  The schema generator keeps the last field with a JSON name, so the other order can leave the model's type in the schema while the answer holds the replacement.

- A deployment can run an older build than `main`, so a pull request whose behaviour needs a deployed server says so in its body.

- A top-level two-build test whose first statement is not `t.Parallel()` goes in a dedicated shard group of both two-build suites, by the rule of `dispatch_build_test` in `packages/envoy/scripts/defs.bzl`; each shard of a suite runs no test while one such test is in no group, and the small `dispatch_twobuild_previous_groups_test` and `dispatch_twobuild_same_groups_test` fail the pull request, as they do when a group names a test that no two-build test file declares.
