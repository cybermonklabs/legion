---
title: Dispatch server
parent: envoy
depends_on: [contracts, envoy-listener, dispatch-api, dispatch-architecture, dispatch-auth, dispatch-delivery, dispatch-docs, dispatch-duty, dispatch-embedqueue, dispatch-events, dispatch-legion, dispatch-model, dispatch-outbox, dispatch-pmdoc, dispatch-redeliver, dispatch-refs, dispatch-store, dispatch-text, dispatch-textversions]
paths: [packages/envoy/cmd/dispatch, packages/envoy/internal/dispatch/routes, packages/envoy/internal/dispatch/accesslog]
---
`cmd/dispatch` reads boot configuration and assembles Dispatch.
Most of the subsystems it assembles have child notes below.
`accesslog` imports `internal/contracts` for the header and query parameter it reads a page's build from and the upload and message sources its access line writes, which is the `contracts` edge, and the server's other wire types match the language-neutral contracts by rule, not by a Go source dependency.
Some packages it composes, for example `dashboard`, `processes`, `roles` and `testlimits`, have no note of their own and stay under the root note `envoy`; `roles` also serves the infra component (`infra/gcp/dispatch_roles.go`).

`DISPATCH_ROLES` accepts a comma-separated list of distinct `api`, `rooms` and `worker` roles; `all` on its own or an empty setting selects all three.
The `roles` package parses that set without folding case or trimming whitespace.
`routes.New(ctx, set)` mounts the API, dashboard and assets, `/auth/`, GitHub proxy and `/ws/live` only with `api`, and `/ws/doc/{room}` only with `rooms`.
A `worker`-only process mounts no application routes, but the router still provides background operations for the worker.
The outer HTTP mux mounts `/healthz`, `/livez` and `/metrics` for every role.
`/healthz` reports only the issuers and background GitHub reads configured and run on the process; its outbox field is false without a local publisher.

`cmd/dispatch/roles.go` declares each job's role mask and lease callers, including callers declared by the intakes and keyword fill.
Any selected role in a job's mask makes that job eligible to run; configuration can leave it idle without changing its reservations.
The parent status fix reserves a caller in every process.
Boot validates `DISPATCH_ROLES` and the eight `DISPATCH_POOL_SIZE_*` settings, reserves the selected roles' lease callers and checks them against the declarations before binding pprof or opening NATS or Postgres.
The store then opens with that role set, pool sizes and caller registry (`dispatch-store`).
The `dispatch: roles` boot line gives the role set, effective sizes of the selected configurable pools, `connections`, `lease_callers` and the document service's `process` ID.
After registry admission, `dispatch: jobs` lists the jobs that actually started.

Every role can start the shared listener hub, room sync, schema installer, startup announcer, profiler and NATS stream keeper.
`api` starts sign-in and service-token discovery where configured and can start the keyword fill.
`rooms` runs document socket schema admission.
`worker` runs the background reconciliation, ingestion and publishing jobs, including the outbox, embedding jobs, the priority members fill, the priority members fields fill, the issue_resolved fill, suggestion outcome sweep, the document jobs (compaction sweep, display tree fill, edit notices, block index and refs forms reconciliation, and the decision step) and the process registry prune.
The deploy fan-out (`delivery.RunDeployFanOut`) is a `worker` job with no lease: it locks each owed deploy row with `skip locked` and announces it on its issues in batches, using the shared pool and listener hub.
The worker's maintenance sweep (`api.RunMaintenanceSweep`) and delivery resume (`api.RunDeliveryResume`) run once a minute under separate leases, `suggestion-outcomes` and `delivery-resume`.
The Legion state intake (`legion.StartIntake`, `dispatch-legion`) starts on `worker` with NATS and consumes the held durable `legion-state-events`.

The shared `pglisten.Hub` uses `dispatch-listener <process id>` in `pg_stat_activity` and carries the room-sync channels and the wakes of background loops.
It signals registered loops after each successful LISTEN because Postgres does not replay a notification sent before reconnect; the loops need not wait for it to run their boot passes.
The README's “Roles” and “Background loops” sections list the jobs and settings, including the conditions that enable the GitHub jobs.
GitHub rate reading (`runRateReading`) runs without a lease on `api` or `worker` when the App's private key is configured.
It logs each installation's permissions and counters every ten minutes and in the last minute before each known counter reset, counting calls by caller kind on the process's shared `githubrate.Counter`.

On `api`, when configured with the live agent stream relay, the server sends stops through `agentstream.NATS` on core NATS.
The request's reply subject is scoped to the destination session, as for replay.
The listener does not relay the request and JetStream does not retain it.
The server writes one `dispatch: agent stop` line per relay call, with the registered plugin and version when available.
The elapsed field ends at the session reply or timeout, before any withdrawal writes and registry lookup.

`cmd/dispatch` starts the merge window only on `worker`, only for the repositories `DISPATCH_MERGE_WINDOW_REPOS` names, and only with the GitHub App's private key.
It then runs the window's reconcile (`delivery.WindowReconcile.Run`, lease `merge-window-reconcile`) and its evaluator (`mergewindow.Run`, lease `merge-window`), which asks the conflict worker at `DISPATCH_MERGE_WINDOW_WORKER_URL`, a setting the boot requires beside a repository.
With the list empty, neither starts, so the window reads nothing from GitHub and posts no `merge-window` check run.
The deployment's `envoy-infra:gcp:Dispatch` renders the list from its input `mergeWindowRepos`, which is empty by default, and the worker's address from `mergeWindowImage`.
`DISPATCH_MERGE_WINDOW_QUEUE_CAPS` gives repositories of that list a merge queue cap, which the boot validates against the list and hands the evaluator (`mergewindow.QueueCaps`) and the API, and the component's `mergeWindowQueueCaps` renders; the read-only subcommand `merge-window-tail` prints the one removal of a queue's tail a new cap calls for (`mergewindow.TailRemovals`), and the read-only route `GET /api/v1/merge-window/repos/{owner}/{name}/tail` serves the same plan, both from one read (`delivery.ReadWindowTail`).

The keyword fill (`textversions.Run`, `dispatch-textversions`) takes nothing and writes nothing until the server listens and the registry of live server processes admits the process.
The `api` role retains the fill and both of its lease callers until the separate change that moves them to `worker`.
So the fill never runs inside a migration, and it never runs in a process that the registry refuses or has not admitted yet.
The pause of the fill reads the answers reads that its process serves, and a process that the registry has not admitted serves none.
The search coverage counts loop (`embedqueue.RunCounts`) starts only on `worker` and only after the server listens and the registry admits the process.
`joinRegistry` starts the announcer on every role and the registry prune (`processes.RunPrune`) on `worker` only, after admitting the process.
The registry uses the fixed-size pool from `store.Pool.RegistryConfig`.
The fill is a held duty.
One process at a time holds its `duty.Hold`, `search-text-versions-fill`, and writes `search_text_versions` from the event log, and every other process that runs the fill stands by.
Its two wakes are on the shared listener: `dispatch_events` wakes the holder's next pass, and `dispatch_duty_holds` wakes a standby's next try for the hold.
It continues from its cursor row in `search_text_versions_fill`, and before each batch it pauses while an answers read that its process serves has run longer than 800 ms, and for 10 s after such a read ends (`sessionanswers.SlowRead`, `sessionanswers.SlowWithin`).
`store.TextVersionsAt` answers the table at a past time for a search, and refuses a time past the reach of the fill (`dispatch-store`).
After each fill pass that ends without an error, the holder runs the fill's spec vector pass on the same goroutine and connection, which narrows each issue version of the table that a later version of the same issue replaced and marks it in `search_text_versions_spec` (`dispatch-textversions`); with no work left, the pass arms no timer and sends no statement.
The shutdown waits for the fill, so the fill releases its hold before the pool closes.

The registry of live server processes (`internal/dispatch/processes`) records in each process's `server_processes` row how its build reads the keyword table's issue versions, `keyword_spec_vectors` (migration `20261202072449_search_text_versions_spec`).
`admit` writes `processes.KeywordSpecVectors`, 1, for a build that reads a narrowed issue version whole through `store.TextVersions`, and a row of an earlier build reads the column's default, 0.
`processes.EarlierKeywordSpecVectors` answers whether a row at 0 heartbeated within `store.OwnerLockLegacyWindow` of the database's `now()`, through the shared pool or a transaction its caller holds (`processes.RowQuerier`).
Each batch of the spec vector pass reads it in its own transaction and writes nothing while it answers true, since such a build reads a narrowed vector as the version's whole one.
`envoy-dispatch keyword-versions-restore` (`subcommands.go`, `textversions.RestoreSpecVectors`) is the rollback of the pass: it writes each narrowed issue version whole again and deletes every mark, a mark whose token is not the keyword fill's cursor row's without writing its row and counted in its line's `stale=`, and it refuses while a live process of this build serves and no process of an earlier build is in the fleet (`processes.NarrowingKeywordVersions`).
It opens and migrates its database and installs no block schema (`openMigratedWithoutBlockSchema`), and `cmd/dispatch/README.md` ("Database migrations") says when to run it.

`cmd/dispatch` also starts the term-statistics refresh that the related-item check picks its keywords from (`api.RunSearchTermStatsRefresh`). The refresh has a tick at boot and then a tick every ten minutes. A tick runs a pass only when this process takes the lease `search-term-stats` and no process has served the ten-minute period of that tick yet (`duty.RunLeased`, `duty.Exclusive`). `cmd/dispatch/README.md` describes under "Search" what each check answers. That `advice.suggestions` shape holds no `decision` field: a check offers the items of the project it searched. Where the check searches by meaning and the store gives it a connection for a cross-project read, a check whose write asks a person a question also offers the answered questions of other projects. Such a check holds three connections of the store's shared pool for a moment rather than two, since its cross-project read runs beside its one-project read.

`cmd/dispatch`'s `brokerTokenVerifier` builds the broker-token verifier with `ciphertoken.Options.ServesReadOnly` set. So Dispatch accepts a read-only broker token, a read entry's or one narrowed to reading with or without a cut.

The server serves two versions of the API from the route table the handlers declare (`dispatch-api`): `/api/v2`, from the first `legion-envoy` release that carries pull request #4274, and the deprecated `/api/v1`. `cmd/dispatch` reads `DISPATCH_API_V1_END` at boot, an RFC 3339 instant it refuses to start on when it does not parse, and hands it to the router, whose check in front of every route sets `Sunset` on each `/api/v1` answer while the instant is ahead and answers every path under `/api/v1`, an unknown one and a test hook's included, `410 API_V1_ENDED` once it has passed, reading the clock on each request. Whatever the setting says, every `/api/v1` answer the check sees carries `Deprecation` and a `Link`. The check sets `Link: </api/v2>; rel="successor-version"` (`apiV1Index`, `routes/router.go`'s `endAPIV1`) before any route runs, and a mounted route sets its own `Link` (`linkSuccessor`, `v1_successor.go`). Some answers never reach the check, so none of them carries these headers or is ever the `410`. One is dev sign-in's (`DISPATCH_DEV_SIGNIN=1`): `requireHost` refuses a request whose `Host` is not the dashboard origin `421 HOST_MISMATCH` before the check runs. Another is the router's `400 FORWARDED_FOR_INVALID`, which `resolveClientAddress` answers, in front of everything else the router runs, a request from a trusted proxy (`DISPATCH_TRUSTED_PROXY_RANGES`) whose `X-Forwarded-For` that proxy could not have written. Another is the redirect to the clean path that `cmd/dispatch`'s own `ServeMux` in front of the router (`dispatchHandler`) answers a path under `/api/v1` that is not clean (`/api/v1//issues`) with, before the router runs. So an answer links `GET /api/v2` in these cases: once the end has passed, every answer, since the check answers the `410` itself and no route runs; before it, an unknown path's answer, the answer to a method its path's route does not serve (`writeNoRoute` writes both) and the cookie-origin guard's refusal, which no route writes; every answer of `GET /api/v1`, whose successor `GET /api/v2` is; an answer that holds no value its successor's path needs (a request refused before its handler resolves one), which names the successor's pattern in the link's `title`, where a keyed write's replay of the answer its key kept links what the first answer linked; and every answer of a post-freeze `/api/v1` route awaiting its `/api/v2` route (`packages/envoy/cmd/dispatch/README.md`, Routes). Where `routes/router.go` answers a path that no route serves with its 404 (`writeNoRoute`), the code is `NO_ROUTE` under `/api/v2` and `NOT_FOUND` under the other roots the server answers (`serverRoots`). `envoy-dispatch routes --version 2` prints the body `GET /api/v2` answers, as `envoy-dispatch routes` prints `GET /api/v1`'s, and `envoy-dispatch openapi` writes and checks the OpenAPI document of each version.

With `DISPATCH_TEST_HOOKS=1`, the setting `DISPATCH_TEST_CREATE_STAGED=1` makes a test process create each element that its manifest stages for the next version (`bootConfig.CreateStaged`, `pmdoc.CreateStagedForTest`). Without `DISPATCH_TEST_HOOKS=1`, the process refuses that setting and does not start. `TestEverySettingReachesItsReader` holds the setting to its reader: a process with the setting takes a plan that holds a `plan_role` block and a document that holds a `check` block carrying `ci_repo`, both of which version 15 stages, and a process started the same way without it refuses each of them with the refusal that names its element. Both processes take a document that holds a `decision` block, which version 12 reads and version 15 creates, and a plan whose task names `merges`, which version 11 reads and version 12 creates.

Before anything connects, `resolveBootConfig` checks the connection budget (`cmd/dispatch/connection_budget.go`): with `DISPATCH_CONNECTION_BUDGET` and `DISPATCH_CONNECTION_PROCESSES` both set, the process multiplies the process count by the demand of its own role set at the configured pool sizes (`store.ConnectionsFor`). It refuses to start when the product exceeds the budget and otherwise logs one `dispatch: connection budget` line. Both name the four numbers. Setting only one refuses startup; with both unset, the process logs `dispatch: no connection budget is set`. `envoy-infra`'s `gcp:Dispatch` renders the two from its `connectionBudget` input for each role entry (`envoy`).

`cmd/dispatch` builds one `accesslog.Shares` on the process's metrics registry and the real clock, hands it to the router and to the API, so every access line, the router's refusals included (`accesslog.Refused`), charges its `db_ms` to its caller, and runs the ledger's loop (`Shares.Run`), which logs a `dispatch: caller share` line at each UTC minute boundary for each caller over a tenth of the minute's database time. `/metrics` serves the ledger's counter `envoy_dispatch_caller_database_seconds_total{caller_kind}` and, from `store.Pool.Stats` and the registry's own pool (`processes.Registration.PoolStat`), the `dispatch_db_pool_in_use_conns`, `dispatch_db_pool_open_conns` and `dispatch_db_pool_max_conns` gauges by `pool`, read at the scrape (`cmd/dispatch/pool_metrics.go`). Every statement of the server's role runs under the role's default `statement_timeout` of 30 s unless its path sets its own bound or lifts it for a lock wait (`dispatch-store`).

The README lists the two delivery-rank routes: `POST /api/v1|v2/projects/{key}/delivery-rank`, the read-only decision for an exact set of a project's returned and starting issues, and `GET /api/v2/legion/admission-blocks`, each configured project's newest stored admission block with the time Dispatch stored it, which `legion rank-readers` reads.
