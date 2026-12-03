---
title: Dispatch server
parent: envoy
depends_on: [envoy-listener, dispatch-api, dispatch-architecture, dispatch-auth, dispatch-delivery, dispatch-docs, dispatch-duty, dispatch-embedqueue, dispatch-events, dispatch-legion, dispatch-model, dispatch-outbox, dispatch-redeliver, dispatch-refs, dispatch-store, dispatch-textversions]
---
Dispatch's server has no path of its own in these notes: `dispatch-app` holds `cmd/dispatch`, and `dispatch-platform` holds `internal/dispatch/routes`.
`cmd/dispatch` reads its boot configuration from the environment and assembles the server.
`internal/dispatch/routes` mounts the API (`api.Register`, `internal/dispatch/api`), the `/auth/` routes, the GitHub proxy, and the dashboard's files.
The wire types match the language-neutral contracts, which is a compatibility rule rather than a Go source dependency.
The module notes below list the server's code paths and the other modules each may import.

It also starts the background loops. The README sorts most of them into three shapes (`cmd/dispatch/README.md`, "Background loops"): woken loops (the embedding queue, the reference excerpts, the edit notices, the suggestion outcomes, the intakes' delivery settings, the block schema, `schemanodes.Installer`, and the copy of the GitHub reads' record, `githubreads.Copy`, which `/healthz` answers `github` from), boot passes (embedding coverage, task progress), and timers that stay because nothing announces what they would miss (the delivery reconcile, the architecture import and the webhook redelivery sweep, each jittered every period, the CI reconcile pass, `cireconcile`, every 5 minutes under lease `ci-reconcile` and only with NATS and the App's private key, the keyed writes' maintenance sweep, `api.RunMaintenanceSweep`, once a minute under lease `suggestion-outcomes`, and the GitHub rate reading, `runRateReading`, in every process that has the App's private key, with no lease, which logs one `github_rate_reading` JSON line for each installation of the App, with its listed permissions, every ten minutes and in the last minute before each counter reset of any installation: a pass is due 45 s before each known reset it has not yet tried in that minute, or at once when one is already inside it, and a reset counts as tried once a line of its installation is written in that minute, failed or not; it keeps the resets a failed reading could not read, and counts the process's own calls by caller kind on the one `githubrate.Counter` that the process's clients calling with installation tokens count on: the API's, and the CI reconcile's where the process has NATS). The Legion state intake (`legion.StartIntake`, `dispatch-legion`) is no timer: it runs whenever the server has NATS, takes each Legion daemon's state events from the held durable `legion-state-events`, and reads a daemon's state whole only where the events cannot carry it, among other times when a write of the project's Legion setting wakes it. Every woken loop waits on one shared listener per process, a `pglisten.Hub` named `dispatch-listener <process id>` in `pg_stat_activity`, which the document rooms' room sync is registered on too, on one held connection of the store's listener pool. It LISTENs on `dispatch_embeddings`, `dispatch_excerpts_owed`, `dispatch_edit_notices`, `dispatch_events`, `dispatch_block_schema`, `dispatch_duty_holds`, `dispatch_delivery_settings`, `dispatch_legion_settings` and `dispatch_github_read_attempts`, beside the room-sync channels. It LISTENs on `dispatch_embeddings` only with an embedder, on `dispatch_delivery_settings` only with NATS and the GitHub App, on `dispatch_legion_settings` only with NATS, and on `dispatch_github_read_attempts` only with the GitHub App. It LISTENs on the other five in every process. It signals every loop after each successful LISTEN, since Postgres does not replay a notification sent while it was reconnecting. No loop waits for it: each runs its boot pass whether or not it has connected.

`cmd/dispatch` starts the merge window only for the repositories `DISPATCH_MERGE_WINDOW_REPOS` names, and only with the GitHub App's private key.
It then runs the window's reconcile (`delivery.WindowReconcile.Run`, lease `merge-window-reconcile`) and its evaluator (`mergewindow.Run`, lease `merge-window`), which asks the conflict worker at `DISPATCH_MERGE_WINDOW_WORKER_URL`, a setting the boot requires beside a repository.
With the list empty, neither starts, so the window reads nothing from GitHub and posts no `merge-window` check run.
The deployment's `envoy-infra:gcp:Dispatch` renders the list from its input `mergeWindowRepos`, which is empty by default, and the worker's address from `mergeWindowImage`.

The keyword fill (`textversions.Run`, `dispatch-textversions`) takes nothing and writes nothing until the server listens and the registry of live server processes admits the process.
So the fill never runs inside a migration, and it never runs in a process that the registry refuses or has not admitted yet.
The pause of the fill reads the answers reads that its process serves, and a process that the registry has not admitted serves none.
The search coverage counts loop (`embedqueue.RunCounts`) also takes nothing and writes nothing until the server listens and the registry admits the process.
`joinRegistry` starts the registry's prune (`processes.RunPrune`) and the announcer only after the registry admits the process.
The fill is a held duty, and it has none of the three shapes above.
One process at a time holds its `duty.Hold`, `search-text-versions-fill`, and writes `search_text_versions` from the event log, and every other process that runs the fill stands by.
Its two wakes are on the shared listener: `dispatch_events` wakes the holder's next pass, and `dispatch_duty_holds` wakes a standby's next try for the hold.
It continues from its cursor row in `search_text_versions_fill`, and before each batch it pauses while an answers read that its process serves has run longer than 800 ms, and for 10 s after such a read ends (`sessionanswers.SlowRead`, `sessionanswers.SlowWithin`).
`store.TextVersionsAt` answers the table at a past time for a search, and refuses a time past the reach of the fill (`dispatch-store`).
The shutdown waits for the fill, so the fill releases its hold before the pool closes.

`cmd/dispatch` also starts the term-statistics refresh that the related-item check picks its keywords from (`api.RunSearchTermStatsRefresh`). The refresh has a tick at boot and then a tick every ten minutes. A tick runs a pass only when this process takes the lease `search-term-stats` and no process has served the ten-minute period of that tick yet (`duty.RunLeased`, `duty.Exclusive`). `cmd/dispatch/README.md` describes under "Search" what each check answers. That `advice.suggestions` shape holds no `decision` field: a check offers the items of the project it searched. Where the check searches by meaning and the store gives it a connection for a cross-project read, a check whose write asks a person a question also offers the answered questions of other projects. Such a check holds three connections of the store's shared pool for a moment rather than two, since its cross-project read runs beside its one-project read.

`cmd/dispatch`'s `brokerTokenVerifier` builds the broker-token verifier with `ciphertoken.Options.ServesReadOnly` set. So Dispatch accepts a read-only broker token, a read entry's or one narrowed to reading with or without a cut.

The server serves two versions of the API from the route table the handlers declare (`dispatch-api`): `/api/v2`, from the first `legion-envoy` release that carries pull request #4274, and the deprecated `/api/v1`. `cmd/dispatch` reads `DISPATCH_API_V1_END` at boot, an RFC 3339 instant it refuses to start on when it does not parse, and hands it to the router, whose check in front of every route sets `Sunset` on each `/api/v1` answer while the instant is ahead and answers every path under `/api/v1`, an unknown one and a test hook's included, `410 API_V1_ENDED` once it has passed, reading the clock on each request. Whatever the setting says, every `/api/v1` answer the check sees carries `Deprecation` and a `Link`. The check sets `Link: </api/v2>; rel="successor-version"` (`apiV1Index`, `routes/router.go`'s `endAPIV1`) before any route runs, and a mounted route sets its own `Link` (`linkSuccessor`, `v1_successor.go`). Some answers never reach the check, so none of them carries these headers or is ever the `410`. One is dev sign-in's (`DISPATCH_DEV_SIGNIN=1`): `requireHost` refuses a request whose `Host` is not the dashboard origin `421 HOST_MISMATCH` before the check runs. Another is the router's `400 FORWARDED_FOR_INVALID`, which `resolveClientAddress` answers, in front of everything else the router runs, a request from a trusted proxy (`DISPATCH_TRUSTED_PROXY_RANGES`) whose `X-Forwarded-For` that proxy could not have written. Another is the redirect to the clean path that `cmd/dispatch`'s own `ServeMux` in front of the router (`dispatchHandler`) answers a path under `/api/v1` that is not clean (`/api/v1//issues`) with, before the router runs. So an answer links `GET /api/v2` in these cases: once the end has passed, every answer, since the check answers the `410` itself and no route runs; before it, an unknown path's answer, the answer to a method its path's route does not serve (`writeNoRoute` writes both) and the cookie-origin guard's refusal, which no route writes; every answer of `GET /api/v1`, whose successor `GET /api/v2` is; an answer that holds no value its successor's path needs (a request refused before its handler resolves one), which names the successor's pattern in the link's `title`, where a keyed write's replay of the answer its key kept links what the first answer linked; and every answer of a post-freeze `/api/v1` route awaiting its `/api/v2` route (`packages/envoy/cmd/dispatch/README.md`, Routes). Where `routes/router.go` answers a path that no route serves with its 404 (`writeNoRoute`), the code is `NO_ROUTE` under `/api/v2` and `NOT_FOUND` under the other roots the server answers (`serverRoots`). `envoy-dispatch routes --version 2` prints the body `GET /api/v2` answers, as `envoy-dispatch routes` prints `GET /api/v1`'s, and `envoy-dispatch openapi` writes and checks the OpenAPI document of each version.

With `DISPATCH_TEST_HOOKS=1`, the setting `DISPATCH_TEST_CREATE_STAGED=1` makes a test process create each element that its manifest stages for the next version (`bootConfig.CreateStaged`, `pmdoc.CreateStagedForTest`). Without `DISPATCH_TEST_HOOKS=1`, the process refuses that setting and does not start. `TestEverySettingReachesItsReader` holds the setting to its reader: a process with the setting takes a document that holds a `decision` block and a plan that holds a `plan_role` block, both of which version 13 stages, and a process started the same way without it refuses each of them with the refusal that names its block. Both processes take a plan whose task names `merges`, which version 11 staged and version 12 creates.

## Modules

The `depends_on` edges in the module notes give the allowed import order, including imports through another module's dependencies.
The layers describe that order for readers; they do not add a rule.
A module holds the paths in its note and in each descendant note, except where a more specific path belongs to another module.

| Layer | Module note |
| --- | --- |
| lib | [lib](dispatch-lib.md) |
| platform | [platform](dispatch-platform.md) |
| L0 | [projects](dispatch-projects.md) |
| L0 | [identity](dispatch-identity.md) |
| L0 | [github](dispatch-github.md) |
| L1 | [graph](dispatch-graph.md) |
| L2 | [issues](dispatch-issues.md) |
| L3 | [documents](dispatch-documents.md) |
| L3 | [architecture](dispatch-architecture.md) |
| L3 | [priorities](dispatch-priorities.md) |
| L3 | [deploys](dispatch-deploys.md) |
| L3 | [legion](dispatch-legion.md) |
| L4 | [asks](dispatch-asks.md) |
| L5 | [posts](dispatch-posts.md) |
| L5 | [checks](dispatch-checks.md) |
| L6 | [agents](dispatch-agents.md) |
| L6 | [search](dispatch-search.md) |
| L6 | [going](dispatch-going.md) |
| use cases | [usecases](dispatch-usecases.md) |
| app | [app](dispatch-app.md) |
| legacy | [api](dispatch-api.md) |
| legacy | [model](dispatch-model.md) |
| load test | [loadtest](dispatch-loadtest.md) |

## Shared packages

- `packages/envoy/cmd/spec-check` — Other repositories check their specs through the published composite action.

- `packages/envoy/cmd/architecture-check` — Other repositories check their architecture notes through the published composite action.

- `packages/envoy/internal/runnerlog` — The spec and architecture checks share its output for the composite actions.

- `packages/envoy/internal/weborigin` — Dispatch and Cipher use the same web-origin rules.

- `packages/envoy/internal/principal` — Dispatch shares the principal type with the other Envoy services.

- `packages/envoy/internal/pglisten` — Dispatch and Cipher both listen for Postgres notifications through it.

- `packages/envoy/internal/routing` — The listener owns topic routing, which Dispatch also uses.

- `packages/envoy/internal/cistore` — The listener stores CI observations and publishes settlements; Dispatch reads them, with the deploys module claiming `reader.go`.

- `packages/envoy/internal/envconf` — The listener uses it to read environment settings.

- `packages/envoy/internal/roles` — The listener uses the role names and rules to route messages.

- `packages/envoy/internal/legionagents` — The listener uses the shared Legion agent vocabulary.

- `packages/envoy/internal/explaintest` — The Envoy packages share this test support.

- `packages/envoy/internal/pgmigrate` — Dispatch and Cipher share the Postgres migration runner and its packages.

- `packages/envoy/subjectforms` — The daemon uses this facade for `internal/contracts`; no Dispatch package imports it.
