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

- A deployment can run an older build than `main`, so a pull request whose behaviour needs a deployed server says so in its body.

- A top-level two-build test whose first statement is not `t.Parallel()` goes in a dedicated shard group of both two-build suites (a transition case, below, in its own target in place of a group of `dispatch_twobuild_previous_test`), by the rule of `dispatch_build_test` in `packages/envoy/scripts/defs.bzl`; each shard of a suite runs no test while one such test is in no group, and the small `dispatch_twobuild_previous_groups_test` and `dispatch_twobuild_same_groups_test` fail the pull request, as they do when a group names a test that no two-build test file declares.

- Each top-level test of `twobuild_step_test.go`, `twobuild_forward_repair_test.go` and `twobuild_migrations_test.go` is a transition case, and calls `contract.Ran(t)` (`packages/envoy/internal/twobuild/contract`), which writes `two-build transition case: <test>` in its log, so that a reader of the log can tell a case that ran from a case that was not selected.
  Each case runs in a target of its own in the suite `dispatch_twobuild_transition_test`, which `dispatch_twobuild_previous_test` makes with its `apart` argument and skips, so the case runs once in CI and keeps its case-limit row, its size row and one shard of that suite.
  A transition target gives `DISPATCH_PREVIOUS_BUILD`, and `DISPATCH_ROLLBACK_FLOOR_BUILD` too for a case whose `rollback-floor` subtest reads it (`_TWOBUILD_TRANSITION_FLOOR`); a transition case takes no dedicated shard group of `dispatch_twobuild_previous_test`.
  The small `dispatch_twobuild_transition_parts_test` fails the pull request when a test of those files has no target, when a target names a test that they do not declare, or when a case calls no `contract.Ran(t)`.
