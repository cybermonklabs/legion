---
title: Running more than one process
---
## Running more than one process

Two builds can serve one Postgres and one NATS during a rolling update, so a browser or command can reach either build.
A roll needs shared signing keys and compatible builds, and the same embedder settings on every server unless it is the roll that changes them ([Running more than one copy](/legion/dispatch/running-dispatch/#running-more-than-one-copy)).

**Every process's `DISPATCH_SIGNING_KEY` holds the key that the others sign with** (under `DISPATCH_DEV_SIGNIN=1`, `DISPATCH_DEV_SIGNIN_SHARED_KEY` instead).
A process refuses to start while a live process's keys do not share its own both ways.
A session cookie, or the sign-in's state cookie, minted by one process is presented to whichever process the next request reaches.
Each refresh token that this release stores is sealed under a key derived from the signing key that was current then, and any process whose `DISPATCH_SIGNING_KEY` still holds that key opens it.
Keep `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` consistent across processes, because the sign-in exchange must use the callback URL with which sign-in began.

**A release keeps the previous build working on the surfaces in [Two builds at once](#two-builds-at-once), except where that section or a stop-first migration needs the earlier build stopped.**
Cross a stop-first migration, which the store's rules call stop-the-world, only with every server of the earlier release stopped ([store upgrade rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases)).

Do not roll Dispatch back past `91be99d7ce57`; fix forward instead.
A build whose keyed layer lets an unresolved caller reach the handler can run a write without recording its key, so retrying a lost answer can write twice.
A priority change of an existing issue must take the dependency lock as well as its owner lock, because another writer can change the dependency graph while the priority write decides.

**A rollout that adds a project to `DISPATCH_PARENT_STATUS_RULE_PROJECTS` leaves a window until the last process of the previous configuration stops.**
An older build, or any build that does not list the project, can still accept writes that break the rule there after the new process repairs its trees.
The next `envoy-dispatch migrate` run, step-off start, or step-on start of a process whose roles include `worker` repairs them ([The parent status repair](#parent-status-repair)).
A restart of a step-on process without `worker`, such as an `api` pod, repairs nothing.

A model or thinking switch is a person's one-line direct message `/model <value>` or `/effort <value>`, as the live view sends.
It must be a person's own Send or Aside, not one an agent wrote for them, on no issue and no broadcast's copy.
Dispatch sends that shape with `connected_only` (`isSessionSwitch` in `api/messages.go`, enforced in `api/relay_message_intent.go`), because queuing it would change a stopped session's model at an unknown later time.

- One `worker` process publishes the events outbox at a time, and another takes over once its hold lapses or is released.
  One that is killed is replaced once its hold lapses, six seconds after its last renewal;
  one whose NATS stays down for three seconds, or whose failed sends meet a connection that does not answer a probe, or whose expiry pass finds by a probe a connection that does not answer (a probe made two seconds after the last one that answered, or as the pass ends when the pass reports a failure or ran two seconds or longer), or whose handover of a kept copy, in a scan batch or the fallback pass, fails a read or its forward and finds by a probe a connection that does not answer, with no failed send needed for either, releases the hold too.
  One that finds its hold lost releases it as well, which stops its renewal and deletes the row only while the row still names it.
  An outbox publish can repeat if its holder dies after NATS acknowledges it but before Postgres records it.
  JetStream's message-id deduplication lasts only `DeliveryDuplicateWindow`; it is not an exactly-once guarantee across crashes or ledger loss.
  A role claim's drain can run before an outbox keep reaches the lane; an edge claim starts no drain, so the copy can wait for a later handover while the holder receives newer events.
  The outbox's handover uses the drain's message id so JetStream can collapse their competing forwards.
  A failed handover read or forward needs a connection probe: a silent NATS connection can time out a read without reporting a connection change.
  An owner's topic send must precede its later session sends, other than the controller feed's, because a session following both subjects receives them in stream order.
  A stalled topic send therefore delays that owner's session copies too, and an owner with an unanswered send is left out of every other batch, but for a project's controller feed, which has a lane of its own.
  Up to four concurrent batches let unrelated owners proceed while a role forward waits for acknowledgement.
  Once every `worker` process's NATS client has reported itself disconnected for 3 seconds, a Retry answers `pending`, as a message's create does from the start of the loss; nothing is lost, and the intents go out once a `worker` process reconnects, within `model.IntentMaxRetryAge`, which must stay shorter than the stream's duplicate window.
  The log line that ends a publisher's turn carries `stopped` and `stopped_by`, which bound the moment that it stopped; the one that begins a turn (`took the publisher hold`) carries `started`, read before it published.
  Keep batch statements off the connection reserved for hold renewal, because a long statement must not make a live publisher lose its hold.

- GitHub budgets the App and each installation, not each Dispatch process, so the shared holds in `github_rate_limits` must apply across the fleet.
  GitHub may ban an integration that keeps sending requests while limited.
  An installation's primary GraphQL points are separate from its REST budget and other installations' points; secondary limits can hold REST and GraphQL together.
  Keep installation tokens in process memory: a shared token would not increase GitHub's budget and would put live credentials in Postgres and its backups.

- <a id="github-proxy-memory"></a>Each process keeps its own GitHub proxy cache, so two processes can answer the same read differently for a while.
  Treat a repository's installation as a refreshable cache entry, because moving the App to another installation must not leave a process using the old installation indefinitely.
  Judge the shared route roster's expiry by the database's clock, so that processes whose host clocks differ agree on whether a stored answer is fresh.
  Session cookies, the sign-in state and the merge-group cancel worker's claims are judged by each host's own clock, so keep the hosts' clocks synchronized.

- Times that one process writes and another compares come from the database's clock, never a host's:
  an issue's `claimed_at`, an ask's answer time (the answer route's and a carried approval's, the `created_at` of the `ask.answered` event beside it) and the "snooze must be in the future" check, as the delivery claims' lease, the route roster's age and the GitHub rate limits are.

<<<<<<< base
- The keyword fill stays on one holder because it pauses for slow answer reads on that holder's own process; taking a lease per batch would let it escape that pressure by moving to another process.

- <a id="parent-status-repair"></a>The parent status repair reopens each closed issue of a listed project with an open descendant, and changes no links.
  A read or reopen that fails in the parent status repair, other than by a stop signal, ends the migrate run or the step-off boot with exit 1 and writes no new receipt: on Kubernetes the migrate Job's failure stops the Deployment's update (elsewhere, do not roll out after a failed run), and a failed step-off boot keeps that process from serving.
||||||| f6f9f244
- Route status and the agents list come from one stored listener answer.
  Every issue read judges its `route_status` against the `route_roster` row (migration `0159`), the listener's last live-session list, and `GET /api/v1/agents` lists that row's sessions, so both processes read a route the same way, list the same agents, and a `route_status` page read on either is cut from the same answer.
  A process that finds the row older than five seconds by the database's clock asks the listener once, however many of its reads wait, and stores the answer, unless the other process stored one from a later call;
  a listener that did not answer is stored too, so every process reads `unknown` and answers the agents list `503 ENVOY_UNAVAILABLE` for the next five seconds together (`api/issue_route_status.go`).
  A refresh of the answer between two page reads can still move issues across a page boundary, as any change does under offset paging.

- The subscriber routes read the listener's filtered queries alone.
  The `/api/v1` and `/api/v2` issue and document subscriber lists ask the listener `GET /v1/interests/?subject=` for each base subject of their owner, whose rows the listener narrows to the topics that deliver it, and `GET /v1/sessions?ids=` for the sessions those rows name, in groups of at most 200, never either whole list (`api/subscribers.go`).
  A removal reads `GET /v1/interests/{session}?subject=` for each base subject.
  An answer that names a session the read did not ask for, a listener's that ignores `ids=`, is refused with `503 ENVOY_UNAVAILABLE` and logged at Error (`envoy.Client.SessionsByID`).

- GitHub's rate limits hold every process.
  GitHub budgets the App and each installation, not a process, and may ban an integration that keeps sending requests while limited.
  The REST transport records limits in `github_rate_limits` (migration `0160`) and checks the shared hold before it sends a request.
  Scope `app` holds the calls the App JWT signs (installation lookups, token mints, the webhook delivery endpoints) and `installation:<id>` the calls under that installation's token, each for the wait GitHub gave, by the database's clock.
  GitHub budgets each installation's GraphQL points apart from its REST calls and from every other installation's points, so a GraphQL query's primary limit is held under `graphql:installation:<id>`, the installation whose token met it, and holds that installation's queries alone; a limit met with a token that names no installation is held under `graphql`, which holds every query; a GraphQL secondary limit is held under `installation:<id>`, as GitHub shares it with that installation's REST calls (`githubapp.Client.GraphQL`).
  For the same reason a REST call's primary limit under `installation:<id>` holds that installation's REST calls and not its GraphQL queries: each row keeps beside its end (`until`) the end that holds every transport (`shared_until`, migration `20261222194400`), and a query waits for that one alone.
  A secondary limit moves both ends by its own wait.
  A write by a release before that migration sets only `until`, and the migration's trigger then makes the whole hold hold every transport, since nothing says which limit it is.
  Where a REST call's primary limit holds past the hold of every transport, the row's cause, process and start are the REST hold's, and the hold of every transport, a secondary limit (the one limit that moves it on such a row), keeps its own start (`shared_started_at`, migration `20261223003600`), since a `github_rate` message names a hold by its scope and its start: the messages report such a secondary limit as a hold of its own, and the REST primary limit as a hold of each REST resource it stops (`core`, `search` and `code_search` of an installation, `core` of an App or a user), each named `<scope>/<resource>@<start>`.
  When a query with an installation token meets a secondary limit, Dispatch also records the limit under `graphql` and pauses every installation's GraphQL queries for the wait GitHub gave, as a precaution.
  A call under an active hold fails without asking GitHub, except for the rate reading's `ReadPastHold`, which is sent past a REST call's primary limit alone and held by the part of a hold that holds every transport.
  The GitHub proxy answers a held read as the [access log](/legion/dispatch/server/access-log/#handler-error-lines) page says, beside its other answers to GitHub's failures.
  When a rate limit or a permission refusal prevents intake from storing a merge or deploy run, intake saves the accepted envelope before acknowledging it.
  A delivery reconcile pass retries the saved pull request or run by ID, without searching for merges or listing deploy runs.
  The [webhook redelivery sweep](/legion/dispatch/server/webhook-redelivery/) stops.
  A database that cannot be read or written leaves each process to GitHub's own answers, with a log line.
  Installation tokens stay in each process:
  GitHub budgets the installation, not the token, and storing tokens would put live credentials in Postgres and its backups.
  A repository's installation is remembered for ten minutes, so every process finds an App moved to another installation within that.

- <a id="github-proxy-memory"></a>Each process keeps the GitHub proxy's memory to itself (`internal/dispatch/githubapi/cache.go`), so two processes can answer one read differently for a while.
  A process remembers up to `proxyAbsentRepositories` repositories with no installation, or a suspended one, each for `proxyAbsentWindow`, and answers each with the same `404` again without asking GitHub.
  It keeps a `200` answer from GitHub whose body fits in `proxyCacheBodyLimit` until it evicts it, or until a later answer of the same read replaces or removes it, unless that later answer is a `5xx`, a limit or no answer.
  A kept answer is served only while it was validated at most `proxyStaleIfError` ago and no newer check-run read marked it stale.

- Dispatch processes share two PostgreSQL advisory locks per GitHub App installation, one for bulk GraphQL reads and one for targeted reads.
  A query holds its lock for one request and any work to record the response's cooldown.
  Each process can hold up to four installations' connections in each lane.
  A query waits for a connection or lock for up to 20 seconds, or until its caller's earlier deadline.
  A full lane logs the waiting installation and any tracked holders, and increments `envoy_dispatch_github_graphql_pool_waits_total` for that lane.

- No leased background loop starts a pass beside another process's pass of the same loop, and the one overlap is a holder whose lease connection died: its pass can run on beside the new holder's, to its end or, in the three loops below, to its first write.
  Each pass takes a named session-level advisory lease for its length (`duty.Exclusive`), so a process whose attempt lands inside another's pass finds it held and logs a skip.
  The leased timer loops that the `store.LeasePoolSize` comment (`internal/dispatch/store/pool.go`) lists write each pass to `duty_passes` (migration `0115`), so a process whose tick lands between another's passes still finds the period served and logs a skip.
  A row per lease and period is what keeps two builds whose interval for one loop differs from each running on every tick after the other's pass: the processes at one period make one pass per period between them, whatever the processes at another period do.

- A lease or a hold keeps one holder, and it does not stop the late write of a holder that lost it, such as a pass whose lease connection died while its GitHub read ran on.
  Three loops would do harm with such a write: the merge window reconcile (`merge-window-reconcile`), the check states settler (`check-states:<KEY>`) and the Legion state intake (hold `delivery-intake-legion-state-events`).
  Each writes under a generation of its lease's name, a row of `duty_lease_generations` that a holder advances once it holds the lease and before its first write (`duty.ExclusiveFenced`, `duty.AdvanceGeneration`).
  Each of their writes, save a wake (`pg_notify`), the GitHub client's rate ledger and the intake's age-based read prune, reads that row `for share` in its own transaction (`duty.BeginFenced`); where the generation has moved past the holder's, the write writes nothing and the pass ends.
  An advance that timed out and landed late can move it under a holder that still owns its hold.
  Once a write of the Legion state intake is refused for that, the intake stops delivering at a later check, and its next take-over advances the generation again.
  A build older than migration `20261225072844` advances no generation and checks none, so while a roll from it runs, a late write of its processes, or of a process one of them took the lease from, still commits.
  The new holder's advance waits for an open write of the old one, and Postgres ends such a transaction once it is idle for ten seconds.
  Its row lock ends at most ten seconds after its last statement ends.
  A waiting advance then proceeds; one that already timed out must be tried again.
  Every other leased loop's late write is a claim, a compare-and-set or an idempotent write, except that a late GitHub readiness repair or sweep can clear a retry that a newer read set, which leaves that observation to the next sweep; no admission reads it.

- Leased woken loops take their lease with no period:
  a process that finds it held tries again until a pass of its own runs, since the other process's pass may have read before the change that woke this one.
  The [suggestion outcome sweep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/suggestion_outcomes.go) takes no lease at all:
  each of its pages holds the `suggestion_outcome_cursor` row `for update`, which serialises two processes by itself.
  The settlement resumption is leased because a settlement reads the store under the document's lock whichever process runs it, so one process per minute arms every owed settlement.

- The BM25 counts fill (lease `search-items-fill`, `api.RunBM25CountsFill`) is leased and is no loop of a cadence: it is one pass over the search table's long texts, started once at boot in each process whose roles include `api`, since it pauses on the answers reads its own process serves, as the keyword fill does, and it takes its lease with no period because its record in `search_items_bm25_terms_fill` says when there is nothing left to do.
  A process that finds the lease held logs the skip and tries again every five minutes until that record reads done, so a holder killed mid-pass costs the fill one wait rather than lasting until something next boots.

- The search word counts' walk (lease `search-word-counts-fill`, `api.RunSearchWordCountsFill`) runs in each process whose roles include `worker`, on a lease caller of its own: it walks whenever a project is on the counts' not-filled list, looking every minute, and takes its lease with no period.
  The walk and the BM25 counts fill can run at the same time, in processes of different roles, and each takes the search items lock for one bounded batch.

- Held duties use a renewable hold, not a lease for each pass or delivery.
  Loops without a lease do work local to their process, run steps that are safe to repeat, or use another way to claim or serialize shared work, such as the search items worker's transaction lease (`duty.TryTransactionLease`), and the file text extractor's claim of its rows of `file_text` for a minute (`api.RunFileTextExtractor`, [Backfills](/legion/dispatch/server/backfills/#backfilling-the-file-text-of-uploaded-files)).
  [Background loops](/legion/dispatch/server/background-loops/) locates the loop classes and their code owners.
  Every caller of the [lease pool](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) that the process's roles declare reserves a connection by name at boot, including callers that renew holds, and a process reserves no caller outside its roles.
  `store.LeaseCallers.Complete` refuses startup unless the reservations match the callers those roles declare.
  `store.LeasePoolSize` in `internal/dispatch/store/pool.go` declares the pool's default size in a process that runs all three roles, and its comment names each caller and why it holds a connection; `leaseCallersOf` in `cmd/dispatch/roles.go` gives the callers each set of roles declares.
  The [`reserveLeases` comment](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/startup_leases.go) describes how those callers reserve their connections by name at boot.

- <a id="parent-status-repair"></a>The parent status repair runs before any process of a release serves, with projects in `DISPATCH_PARENT_STATUS_RULE_PROJECTS`.
  Dispatch refuses to start, and `envoy-dispatch migrate` refuses its run, if a listed key does not name an existing project.
  It is a release pass (`api.RunParentStatusRepairAtBoot`, `parentStatusReleasePass` in `cmd/dispatch/release_passes.go`): `envoy-dispatch migrate` runs it on every run, also where this build's receipt is recorded already, since what it finds was left by a process of an older build or of a build a rollback restored; with `DISPATCH_MIGRATE_STEP` off, the boot runs it after building the API dependencies.
  Either way it runs before granting fallback project owners, and a step-off process runs it before starting the events outbox or serving HTTP.
  It then records its end for the release build in `release_pass_receipts`, and a step-on process's `/readyz` names `pass parent-status-repair` until that receipt is recorded.
  A step-on process listens before it opens the database: its readiness gate serves only `/livez`, `/readyz` and `/metrics` until the receipt is recorded and the registry of live servers admits the process, and it starts the events outbox and its background loops only once both hold, some (the boot repairs, the decisions step, the search index build, the meaning vector partitions and index build, the display tree fill, the event store's ClickHouse migrations and the `server.started` announcer below) only after the gate opens.
  A step-on process whose roles include `worker` runs the repair again once its readiness gate has opened, as a one-shot boot repair under the lease `parent-status-repair-once-ready` (`bootRepairJobs` in `cmd/dispatch/boot_repairs.go`).
  A restart of a step-on process without `worker`, such as an `api` pod, repairs nothing.
  During a roll that adds a project, a process of the earlier list can still close a newly listed issue over an open one until it stops; the next start or migrate run repairs it.
  With the step off, the optional profiler, the NATS stream presence loop and receipt-stream checkpoint work can already be running during repair.
  Dispatch reopens each closed issue in a listed project with an open descendant, regardless of that descendant's project.
  Each reopen and its comment commit together, and it also reopens any closed ancestor in a listed project.
  The repair changes no links and leaves open issues, including held issues, alone.
  The repair itself takes no lease: the same issue owner locks as for an HTTP reopen prevent two processes reopening an issue twice; the boot repair's lease only keeps two step-on processes from running it at once.
  The repair logs its `reopened` and `failed` counts.
  A failed read or reopen ends the migrate run or the step-off boot with exit 1 and writes no new receipt: a failed migrate run stops the rollout (on Kubernetes, the migrate Job's failure stops the Deployment's update), and a failed step-off boot keeps that process from serving.
=======
- Route status and the agents list come from one stored listener answer.
  Every issue read judges its `route_status` against the `route_roster` row (migration `0159`), the listener's last live-session list, and `GET /api/v1/agents` lists that row's sessions, so both processes read a route the same way, list the same agents, and a `route_status` page read on either is cut from the same answer.
  Each process judges the row for its reader: to somebody who may not see an agent, a role that only this agent holds and the agent's own session route read `no_holder`, in the field and in the `route_status` filter.
  A process that finds the row older than five seconds by the database's clock asks the listener once, however many of its reads wait, and stores the answer, unless the other process stored one from a later call;
  a listener that did not answer is stored too, so every process reads `unknown` and answers the agents list `503 ENVOY_UNAVAILABLE` for the next five seconds together (`api/issue_route_status.go`).
  A refresh of the answer between two page reads can still move issues across a page boundary, as any change does under offset paging.

- The subscriber routes read the listener's filtered queries alone.
  The `/api/v1` and `/api/v2` issue and document subscriber lists ask the listener `GET /v1/interests/?subject=` for each base subject of their owner, whose rows the listener narrows to the topics that deliver it, and `GET /v1/sessions?ids=` for the sessions those rows name, in groups of at most 200, never either whole list (`api/subscribers.go`).
  A removal reads `GET /v1/interests/{session}?subject=` for each base subject.
  An answer that names a session the read did not ask for, a listener's that ignores `ids=`, is refused with `503 ENVOY_UNAVAILABLE` and logged at Error (`envoy.Client.SessionsByID`).

- GitHub's rate limits hold every process.
  GitHub budgets the App and each installation, not a process, and may ban an integration that keeps sending requests while limited.
  The REST transport records limits in `github_rate_limits` (migration `0160`) and checks the shared hold before it sends a request.
  Scope `app` holds the calls the App JWT signs (installation lookups, token mints, the webhook delivery endpoints) and `installation:<id>` the calls under that installation's token, each for the wait GitHub gave, by the database's clock.
  GitHub budgets each installation's GraphQL points apart from its REST calls and from every other installation's points, so a GraphQL query's primary limit is held under `graphql:installation:<id>`, the installation whose token met it, and holds that installation's queries alone; a limit met with a token that names no installation is held under `graphql`, which holds every query; a GraphQL secondary limit is held under `installation:<id>`, as GitHub shares it with that installation's REST calls (`githubapp.Client.GraphQL`).
  For the same reason a REST call's primary limit under `installation:<id>` holds that installation's REST calls and not its GraphQL queries: each row keeps beside its end (`until`) the end that holds every transport (`shared_until`, migration `20261222194400`), and a query waits for that one alone.
  A secondary limit moves both ends by its own wait.
  A write by a release before that migration sets only `until`, and the migration's trigger then makes the whole hold hold every transport, since nothing says which limit it is.
  Where a REST call's primary limit holds past the hold of every transport, the row's cause, process and start are the REST hold's, and the hold of every transport, a secondary limit (the one limit that moves it on such a row), keeps its own start (`shared_started_at`, migration `20261223003600`), since a `github_rate` message names a hold by its scope and its start: the messages report such a secondary limit as a hold of its own, and the REST primary limit as a hold of each REST resource it stops (`core`, `search` and `code_search` of an installation, `core` of an App or a user), each named `<scope>/<resource>@<start>`.
  When a query with an installation token meets a secondary limit, Dispatch also records the limit under `graphql` and pauses every installation's GraphQL queries for the wait GitHub gave, as a precaution.
  A call under an active hold fails without asking GitHub, except for the rate reading's `ReadPastHold`, which is sent past a REST call's primary limit alone and held by the part of a hold that holds every transport.
  The GitHub proxy answers a held read as the [access log](/legion/dispatch/server/access-log/#handler-error-lines) page says, beside its other answers to GitHub's failures.
  When a rate limit or a permission refusal prevents intake from storing a merge or deploy run, intake saves the accepted envelope before acknowledging it.
  A delivery reconcile pass retries the saved pull request or run by ID, without searching for merges or listing deploy runs.
  The [webhook redelivery sweep](/legion/dispatch/server/webhook-redelivery/) stops.
  A database that cannot be read or written leaves each process to GitHub's own answers, with a log line.
  Installation tokens stay in each process:
  GitHub budgets the installation, not the token, and storing tokens would put live credentials in Postgres and its backups.
  A repository's installation is remembered for ten minutes, so every process finds an App moved to another installation within that.

- <a id="github-proxy-memory"></a>Each process keeps the GitHub proxy's memory to itself (`internal/dispatch/githubapi/cache.go`), so two processes can answer one read differently for a while.
  A process remembers up to `proxyAbsentRepositories` repositories with no installation, or a suspended one, each for `proxyAbsentWindow`, and answers each with the same `404` again without asking GitHub.
  It keeps a `200` answer from GitHub whose body fits in `proxyCacheBodyLimit` until it evicts it, or until a later answer of the same read replaces or removes it, unless that later answer is a `5xx`, a limit or no answer.
  A kept answer is served only while it was validated at most `proxyStaleIfError` ago and no newer check-run read marked it stale.

- Dispatch processes share two PostgreSQL advisory locks per GitHub App installation, one for bulk GraphQL reads and one for targeted reads.
  A query holds its lock for one request and any work to record the response's cooldown.
  Each process can hold up to four installations' connections in each lane.
  A query waits for a connection or lock for up to 20 seconds, or until its caller's earlier deadline.
  A full lane logs the waiting installation and any tracked holders, and increments `envoy_dispatch_github_graphql_pool_waits_total` for that lane.

- No leased background loop starts a pass beside another process's pass of the same loop, and the one overlap is a holder whose lease connection died: its pass can run on beside the new holder's, to its end or, in the three loops below, to its first write.
  Each pass takes a named session-level advisory lease for its length (`duty.Exclusive`), so a process whose attempt lands inside another's pass finds it held and logs a skip.
  The leased timer loops that the `store.LeasePoolSize` comment (`internal/dispatch/store/pool.go`) lists write each pass to `duty_passes` (migration `0115`), so a process whose tick lands between another's passes still finds the period served and logs a skip.
  A row per lease and period is what keeps two builds whose interval for one loop differs from each running on every tick after the other's pass: the processes at one period make one pass per period between them, whatever the processes at another period do.

- A lease or a hold keeps one holder, and it does not stop the late write of a holder that lost it, such as a pass whose lease connection died while its GitHub read ran on.
  Three loops would do harm with such a write: the merge window reconcile (`merge-window-reconcile`), the check states settler (`check-states:<KEY>`) and the Legion state intake (hold `delivery-intake-legion-state-events`).
  Each writes under a generation of its lease's name, a row of `duty_lease_generations` that a holder advances once it holds the lease and before its first write (`duty.ExclusiveFenced`, `duty.AdvanceGeneration`).
  Each of their writes, save a wake (`pg_notify`), the GitHub client's rate ledger and the intake's age-based read prune, reads that row `for share` in its own transaction (`duty.BeginFenced`); where the generation has moved past the holder's, the write writes nothing and the pass ends.
  An advance that timed out and landed late can move it under a holder that still owns its hold.
  Once a write of the Legion state intake is refused for that, the intake stops delivering at a later check, and its next take-over advances the generation again.
  A build older than migration `20261225072844` advances no generation and checks none, so while a roll from it runs, a late write of its processes, or of a process one of them took the lease from, still commits.
  The new holder's advance waits for an open write of the old one, and Postgres ends such a transaction once it is idle for ten seconds.
  Its row lock ends at most ten seconds after its last statement ends.
  A waiting advance then proceeds; one that already timed out must be tried again.
  Every other leased loop's late write is a claim, a compare-and-set or an idempotent write, except that a late GitHub readiness repair or sweep can clear a retry that a newer read set, which leaves that observation to the next sweep; no admission reads it.

- Leased woken loops take their lease with no period:
  a process that finds it held tries again until a pass of its own runs, since the other process's pass may have read before the change that woke this one.
  The [suggestion outcome sweep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/suggestion_outcomes.go) takes no lease at all:
  each of its pages holds the `suggestion_outcome_cursor` row `for update`, which serialises two processes by itself.
  The settlement resumption is leased because a settlement reads the store under the document's lock whichever process runs it, so one process per minute arms every owed settlement.

- The BM25 counts fill (lease `search-items-fill`, `api.RunBM25CountsFill`) is leased and is no loop of a cadence: it is one pass over the search table's long texts, started once at boot in each process whose roles include `api`, since it pauses on the answers reads its own process serves, as the keyword fill does, and it takes its lease with no period because its record in `search_items_bm25_terms_fill` says when there is nothing left to do.
  A process that finds the lease held logs the skip and tries again every five minutes until that record reads done, so a holder killed mid-pass costs the fill one wait rather than lasting until something next boots.

- The search word counts' walk (lease `search-word-counts-fill`, `api.RunSearchWordCountsFill`) runs in each process whose roles include `worker`, on a lease caller of its own: it walks whenever a project is on the counts' not-filled list, looking every minute, and takes its lease with no period.
  The walk and the BM25 counts fill can run at the same time, in processes of different roles, and each takes the search items lock for one bounded batch.

- The key fill (lease `key-fill`, `api.RunKeyFill`) is leased and is no loop of a cadence: it starts once at boot and takes its lease with no period, because `key_fills` says when there is nothing left to do.
  A process that finds the lease held logs the skip, and it tries again every five minutes until every table that the fill walks reads done and no operator holds it paused ([Backfills](/legion/dispatch/server/backfills/#filling-the-keys-of-stored-rows)).

- Held duties use a renewable hold, not a lease for each pass or delivery.
  Loops without a lease do work local to their process, run steps that are safe to repeat, or use another way to claim or serialize shared work, such as the search items worker's transaction lease (`duty.TryTransactionLease`), and the file text extractor's claim of its rows of `file_text` for a minute (`api.RunFileTextExtractor`, [Backfills](/legion/dispatch/server/backfills/#backfilling-the-file-text-of-uploaded-files)).
  [Background loops](/legion/dispatch/server/background-loops/) locates the loop classes and their code owners.
  Every caller of the [lease pool](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) that the process's roles declare reserves a connection by name at boot, including callers that renew holds, and a process reserves no caller outside its roles.
  `store.LeaseCallers.Complete` refuses startup unless the reservations match the callers those roles declare.
  `store.LeasePoolSize` in `internal/dispatch/store/pool.go` declares the pool's default size in a process that runs all three roles, and its comment names each caller and why it holds a connection; `leaseCallersOf` in `cmd/dispatch/roles.go` gives the callers each set of roles declares.
  The [`reserveLeases` comment](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/startup_leases.go) describes how those callers reserve their connections by name at boot.

- <a id="parent-status-repair"></a>The parent status repair runs before any process of a release serves, with projects in `DISPATCH_PARENT_STATUS_RULE_PROJECTS`.
  Dispatch refuses to start, and `envoy-dispatch migrate` refuses its run, if a listed key does not name an existing project.
  It is a release pass (`api.RunParentStatusRepairAtBoot`, `parentStatusReleasePass` in `cmd/dispatch/release_passes.go`): `envoy-dispatch migrate` runs it on every run, also where this build's receipt is recorded already, since what it finds was left by a process of an older build or of a build a rollback restored; with `DISPATCH_MIGRATE_STEP` off, the boot runs it after building the API dependencies.
  Either way it runs before granting fallback project owners, and a step-off process runs it before starting the events outbox or serving HTTP.
  It then records its end for the release build in `release_pass_receipts`, and a step-on process's `/readyz` names `pass parent-status-repair` until that receipt is recorded.
  A step-on process listens before it opens the database: its readiness gate serves only `/livez`, `/readyz` and `/metrics` until the receipt is recorded and the registry of live servers admits the process, and it starts the events outbox and its background loops only once both hold, some (the boot repairs, the decisions step, the search index build, the meaning vector partitions and index build, the display tree fill, the event store's ClickHouse migrations and the `server.started` announcer below) only after the gate opens.
  A step-on process whose roles include `worker` runs the repair again once its readiness gate has opened, as a one-shot boot repair under the lease `parent-status-repair-once-ready` (`bootRepairJobs` in `cmd/dispatch/boot_repairs.go`).
  A restart of a step-on process without `worker`, such as an `api` pod, repairs nothing.
  During a roll that adds a project, a process of the earlier list can still close a newly listed issue over an open one until it stops; the next start or migrate run repairs it.
  With the step off, the optional profiler, the NATS stream presence loop and receipt-stream checkpoint work can already be running during repair.
  Dispatch reopens each closed issue in a listed project with an open descendant, regardless of that descendant's project.
  Each reopen and its comment commit together, and it also reopens any closed ancestor in a listed project.
  The repair changes no links and leaves open issues, including held issues, alone.
  The repair itself takes no lease: the same issue owner locks as for an HTTP reopen prevent two processes reopening an issue twice; the boot repair's lease only keeps two step-on processes from running it at once.
  The repair logs its `reopened` and `failed` counts.
  A failed read or reopen ends the migrate run or the step-off boot with exit 1 and writes no new receipt: a failed migrate run stops the rollout (on Kubernetes, the migrate Job's failure stops the Deployment's update), and a failed step-off boot keeps that process from serving.
>>>>>>> source
  Fix the failure and run it again.
<<<<<<< base
  To restore serving with the rule disabled for the affected project, remove its key from `DISPATCH_PARENT_STATUS_RULE_PROJECTS` and run it again.
  If the open descendant of an issue that the repair could not reopen should be closed, or no longer belongs below that issue, close it or change its parent before retrying the repair.

- Use `server_build_announcements` rather than a retained bus message to establish an announced build's event support, because the bus message can expire.
  No step or plan record names the build that wrote it; a build's `announced_at`, and its latest start in `text_tree_builds`, place its window.
  Neither time identifies every writer: a process with an expired heartbeat can still serve, and a build can write during a roll before the registry agrees on its announcement.
  An announcement does not show that the roll finished, and a build that is never announced can have written too: look for it in `text_tree_builds`; a build from before that table can have no row.
  With `DISPATCH_MIGRATE_STEP=on`, start the announcer only after readiness opens, because its agreeing pass can change `project_rank_orders`.

- If NATS confirms at the start's own read that `ENVOY_NOTIFICATIONS` is missing, Dispatch logs the stream's name and exits `1` before binding a port.
||||||| f6f9f244
  To restore serving with the rule disabled for the affected project, remove its key from the setting and run it again.
  If the open descendant should be closed or no longer belongs under the parent, close it or change its parent before retrying the repair.
  A stop during the repair exits a step-off boot cleanly; `envoy-dispatch migrate` sets no signal handler, so the signal ends it at once with its run unfinished, and the next run repairs again.
  A step-on process's repair after its gate opens logs a failed reopen and tries again on the boot repairs' backoff, without leaving the process unready.
  With no projects listed, the repair reads and writes nothing, records no receipt, and readiness does not wait for one.

- The delivery live hub and the event-stream relay run in each process whose roles include `api`, and the events outbox in each whose roles include `worker`, each on a `LISTEN` connection of its own (`api/delivery_live_hub.go`, `api/event_stream_relay.go`, `outbox/lease.go`), and the [document rooms' room sync](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/room_sync.go), which runs in every role, shares the process's listener hub with the [woken loops](/legion/dispatch/server/background-loops/).
  Each process serves its own browser sockets - a process whose roles include `api` each page's `GET /ws/live` socket and every SSE stream, and one whose roles include `rooms` every live document - so each needs the notifications and the recomputed views for the sockets it serves, and sharing them would need a cache across the processes.
  The [Postgres listener connection limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) bounds the connections one process can hold at once outside the shared pool in production (`store.ListenerConnections`): the ones of those three its roles open, the shared listener hub and the room sync's NOTIFY sender, the hub's and the relay's held only while something subscribes to them.

- A warning of a deploy run that counts as no deploy is logged once across the processes.
  Each reconcile pass judges the deploy runs on `main` of the last 28 days that completed at least five minutes before it, and a successful run holding none of `production_job_names`, or whose production job lists no step named `production_apply_step_name`, is named in the log;
  the process whose insert into `delivery_run_warnings` (migration `0161`) writes the run's row logs it, and every other process finds the row and stays quiet.
  A database that cannot record the row leaves the process to log it anyway.

- A test hook acts on every process (test processes only, so never in a real deployment).
  A browser suite against two processes holds its page's live socket (`GET /ws/live`, which carries its event feed, delivery views and conversation viewer) and its document on whichever process the page reached, and calls a hook on whichever its request reaches.
  So each process with the hooks on listens on `dispatch_test_hooks` on a connection of its own, holding on it a session-level advisory lock keyed by that connection's backend pid, which dies with the connection;
  a hook call notifies every process, each acts on itself and acknowledges, and the call answers once every process that held a lock when it was sent has acknowledged or died, or `504 TEST_HOOK_TIMEOUT` after ten seconds naming the lock keys that never answered (`api/test_hooks_fanout.go`).
  `quiesce` therefore answers only once no process has a document open.
  A published frame larger than one notification's 8000 bytes travels in several, sent in one transaction.
  That connection is one more per process outside the shared pool, under the test hooks alone.

- The registry of live server processes is shared.
  Each process stamps its `server_processes` row at the [registry heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), on a [registry pool](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) of its own, and counts as live while that heartbeat is within the [live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) of the database's `now()`;
  it deletes its row once its HTTP drain has ended, so a draining process counts as live until its last request is answered.
  A row a process left behind (killed, its node lost) counts as live for the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) after its last heartbeat, so a process refused beside it at boot waits up to the [registry's admission limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) for it to lapse before it exits 1 (the signing key precondition, above);
  the prune loop deletes such a row 10 minutes after its last heartbeat, under the lease `server-processes`.
  A process whose heartbeat lapsed (frozen, cut from the database) or whose row was pruned checks its keys again, under the registry's lock, before it counts as live once more:
  it writes its row again, logging that it rejoined at WARN, when every live process shares its key set, and otherwise stops, after draining, and exits 1 (the signing key precondition, above).
  Operator subcommands never register.

- A sign-in started on one process completes on the other:
  its state travels in the browser's [signed `dispatch_oauth_state` cookie](/legion/dispatch/server/identity/), not in a process, given the same `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` on every process.

- `server.started` names the build every live process serves, once each time that build changes.
  A process that finds every live process serving one stamped, non-empty commit that is its own and that the latest row of `server_build_announcements` does not name inserts a row, with `tuple_kinds` the relation kinds its build writes as tuples of the node and tuple store (`refs.TupleKinds`, the kinds `graph_edges`' tuple arm renders), `emits` the event kinds its build publishes for the Legion daemon's step and plan writes (`model.RecordEventTypes`: `step.recorded` and `plan.recorded`), and `emits_fields` the fields its build adds to events that existed before it, each `<event type>:<field>` (`model.RecordEventFields`, empty for this build);
  a process whose heartbeat lapsed is no live process, so the fleet it reads can agree on another build's commit, and it inserts nothing for that commit, which it would otherwise name with its own build's kinds;
  any process whose bus is connected publishes each row not yet published, with the event id `dispatch-server-started-<commit>-<seq>`, `started_at` the database's time of the announcement, and `emits` and `emits_fields` the row's lists, each left out where the row holds none and written as `[]` where the row holds an empty one.
  The row is the record a reader holds a build to, since a bus message can expire: a build whose row lists no `emits`, one of an earlier release or a later build without the events such as a revert, publishes neither event, and one whose row lists no `emits_fields` adds no field, so a reader that copies step and plan records reads from the table which announced builds publish the events, and with which fields, and opens and closes each window at the build's `announced_at`.
  No record names the build that wrote it, and a build is announced only once every process serves it: a roll to a build without the events writes without them before its announcement, and such a roll stopped before every process serves it is never announced, so the writes its processes made have no event and no row shows them.
  Each process looks when a process joins or leaves the registry and when an announcement is inserted, and at the earliest heartbeat lapse of a live process, a read of the registry alone; after a pass that could not decide or announce (a failed read, a held lock, a bus that is down, a failed publish) it looks again 5 seconds later.
  An advisory lock keeps two from inserting or publishing at once.
  So a roll announces nothing until its last old process is gone, a restart of every process on one commit announces nothing, and a rollback to an earlier commit announces it again.
  A process whose NATS is down announces into the table and leaves the publish to one whose bus answers.
  A step-on process starts its announcer only once its readiness gate has opened, since an agreeing pass of it can make the delivery rank cutover, which alters `project_rank_orders`.
  Builds before this registry do not register:
  the first release that carries it announces as soon as its own processes agree, and a process of an earlier release that starts during that release still publishes its own start, so that release is deployed with no process of the earlier one serving beside it (production ran one pod with `Recreate` for it).

- A definite answer that the notification stream is missing stops the boot.
  Dispatch's publisher connects in the background with `bus.Connect` and runs no stream keeper.
  [`checkStreamAtStart`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/stream_presence.go) bounds the wait for a connection and the stream read.
  If NATS confirms `ENVOY_NOTIFICATIONS` is missing, Dispatch logs the stream's name and exits `1` before binding a port.
=======
  To restore serving with the rule disabled for the affected project, remove its key from the setting and run it again.
  If the open descendant should be closed or no longer belongs under the parent, close it or change its parent before retrying the repair.
  A stop during the repair exits a step-off boot cleanly; `envoy-dispatch migrate` sets no signal handler, so the signal ends it at once with its run unfinished, and the next run repairs again.
  A step-on process's repair after its gate opens logs a failed reopen and tries again on the boot repairs' backoff, without leaving the process unready.
  With no projects listed, the repair reads and writes nothing, records no receipt, and readiness does not wait for one.

- The delivery live hub and the event-stream relay run in each process whose roles include `api`, and the events outbox in each whose roles include `worker`, each on a `LISTEN` connection of its own (`api/delivery_live_hub.go`, `api/event_stream_relay.go`, `outbox/lease.go`), and the [document rooms' room sync](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/room_sync.go), which runs in every role, shares the process's listener hub with the [woken loops](/legion/dispatch/server/background-loops/).
  Each process serves its own browser sockets - a process whose roles include `api` each page's `GET /ws/live` socket and every SSE stream, and one whose roles include `rooms` every live document - so each needs the notifications and the recomputed views for the sockets it serves, and sharing them would need a cache across the processes.
  The [Postgres listener connection limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) bounds the connections one process can hold at once outside the shared pool in production (`store.ListenerConnections`): the ones of those three its roles open, the shared listener hub and the room sync's NOTIFY sender, the hub's and the relay's held only while something subscribes to them.

- A warning of a deploy run that counts as no deploy is logged once across the processes.
  Each reconcile pass judges the deploy runs on `main` of the last 28 days that completed at least five minutes before it, and a successful run holding none of `production_job_names`, or whose production job lists no step named `production_apply_step_name`, is named in the log;
  the process whose insert into `delivery_run_warnings` (migration `0161`) writes the run's row logs it, and every other process finds the row and stays quiet.
  A database that cannot record the row leaves the process to log it anyway.

- A test hook acts on every process (test processes only, so never in a real deployment).
  A browser suite against two processes holds its page's live socket (`GET /ws/live`, which carries its event feed, delivery views and conversation viewer) and its document on whichever process the page reached, and calls a hook on whichever its request reaches.
  So each process with the hooks on listens on `dispatch_test_hooks` on a connection of its own, holding on it a session-level advisory lock keyed by that connection's backend pid, which dies with the connection;
  a hook call notifies every process, each acts on itself and acknowledges, and the call answers once every process that held a lock when it was sent has acknowledged or died, or `504 TEST_HOOK_TIMEOUT` after ten seconds naming the lock keys that never answered (`api/test_hooks_fanout.go`).
  `quiesce` therefore answers only once no process has a document open.
  A published frame larger than one notification's 8000 bytes travels in several, sent in one transaction.
  That connection is one more per process outside its pools, under the test hooks alone.

- The registry of live server processes is shared.
  Each process stamps its `server_processes` row at the [registry heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), on a [registry pool](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) of its own, and counts as live while that heartbeat is within the [live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) of the database's `now()`;
  it deletes its row once its HTTP drain has ended, so a draining process counts as live until its last request is answered.
  A row a process left behind (killed, its node lost) counts as live for the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) after its last heartbeat, so a process refused beside it at boot waits up to the [registry's admission limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) for it to lapse before it exits 1 (the signing key precondition, above);
  the prune loop deletes such a row 10 minutes after its last heartbeat, under the lease `server-processes`.
  A process whose heartbeat lapsed (frozen, cut from the database) or whose row was pruned checks its keys again, under the registry's lock, before it counts as live once more:
  it writes its row again, logging that it rejoined at WARN, when every live process shares its key set, and otherwise stops, after draining, and exits 1 (the signing key precondition, above).
  Operator subcommands never register.

- A sign-in started on one process completes on the other:
  its state travels in the browser's [signed `dispatch_oauth_state` cookie](/legion/dispatch/server/identity/), not in a process, given the same `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` on every process.

- `server.started` names the build every live process serves, once each time that build changes.
  A process that finds every live process serving one stamped, non-empty commit that is its own and that the latest row of `server_build_announcements` does not name inserts a row, with `tuple_kinds` the relation kinds its build writes as tuples of the node and tuple store (`refs.TupleKinds`, the kinds `graph_edges`' tuple arm renders), `emits` the event kinds its build publishes for the Legion daemon's step and plan writes (`model.RecordEventTypes`: `step.recorded` and `plan.recorded`), and `emits_fields` the fields its build adds to events that existed before it, each `<event type>:<field>` (`model.RecordEventFields`, empty for this build);
  a process whose heartbeat lapsed is no live process, so the fleet it reads can agree on another build's commit, and it inserts nothing for that commit, which it would otherwise name with its own build's kinds;
  any process whose bus is connected publishes each row not yet published, with the event id `dispatch-server-started-<commit>-<seq>`, `started_at` the database's time of the announcement, and `emits` and `emits_fields` the row's lists, each left out where the row holds none and written as `[]` where the row holds an empty one.
  The row is the record a reader holds a build to, since a bus message can expire: a build whose row lists no `emits`, one of an earlier release or a later build without the events such as a revert, publishes neither event, and one whose row lists no `emits_fields` adds no field, so a reader that copies step and plan records reads from the table which announced builds publish the events, and with which fields, and opens and closes each window at the build's `announced_at`.
  No record names the build that wrote it, and a build is announced only once every process serves it: a roll to a build without the events writes without them before its announcement, and such a roll stopped before every process serves it is never announced, so the writes its processes made have no event and no row shows them.
  Each process looks when a process joins or leaves the registry and when an announcement is inserted, and at the earliest heartbeat lapse of a live process, a read of the registry alone; after a pass that could not decide or announce (a failed read, a held lock, a bus that is down, a failed publish) it looks again 5 seconds later.
  An advisory lock keeps two from inserting or publishing at once.
  So a roll announces nothing until its last old process is gone, a restart of every process on one commit announces nothing, and a rollback to an earlier commit announces it again.
  A process whose NATS is down announces into the table and leaves the publish to one whose bus answers.
  A step-on process starts its announcer only once its readiness gate has opened, since an agreeing pass of it can make the delivery rank cutover, which alters `project_rank_orders`.
  Builds before this registry do not register:
  the first release that carries it announces as soon as its own processes agree, and a process of an earlier release that starts during that release still publishes its own start, so that release is deployed with no process of the earlier one serving beside it (production ran one pod with `Recreate` for it).

- A definite answer that the notification stream is missing stops the boot.
  Dispatch's publisher connects in the background with `bus.Connect` and runs no stream keeper.
  [`checkStreamAtStart`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/stream_presence.go) bounds the wait for a connection and the stream read.
  If NATS confirms `ENVOY_NOTIFICATIONS` is missing, Dispatch logs the stream's name and exits `1` before binding a port.
>>>>>>> source
  Provision the stream before starting Dispatch, normally by starting a shared listener on that bus.
  The metric `envoy_dispatch_nats_stream_missing` is `1` when it is missing and `0` when present, keeps its last value while NATS is down, and has no sample before the first read that could tell or while the last read that reached NATS could not, and no metric family when NATS is disabled.

- A [sign-in issuer](/legion/dispatch/server/identity/) or [service-account issuer](/legion/dispatch/server/credentials-and-scopes/#bearer-credentials) that cannot be reached is discovered in the background.
  Until then only what needs it answers `503`.
  `/healthz` reports `nats`, `missing_streams`, `signin` and `service_tokens`, and none of these fields fails the probe.
  `missing_streams` is `[]` when the last accepted stream read found `ENVOY_NOTIFICATIONS`, `["ENVOY_NOTIFICATIONS"]` when it found no stream, and `null` when presence is unknown or NATS is disabled.

Document rooms use Postgres, not NATS, so a bus outage alone does not stop room sync.
Yjs updates commute, so admitted appends from different processes can converge through stored history without a message-bus relay.
A browser's edit from a room behind a compaction is usually still accepted, because the fold keeps every item the edit builds on.
Room sync takes membership from the named listener connections, not `server_processes`: a registered process can be draining or reconnecting and unable to hear, which would make queries wait out `roomQueryWait`.

- **Edits.**
  Every durable change notifies `dispatch_doc_head` (`{"r": artifact id, "v": head, "p": process id}`) and `dispatch_doc_changed` (the bare artifact id, which the earlier build reads) from inside the transaction that wrote it.
  Every other process that holds a room of the document reads the stored rows its room does not hold from `doc_updates` and applies them as one batch.

The awareness relay observes each room directly because ygo's outbound lane keeps only its latest awareness blob, which can replace another client's change before it crosses processes.
Each `api` process needs its own live-view notifications and recomputation because it serves its own browser connections; sharing that work would require a cross-process cache.
Store each build's dashboard assets in Postgres so a process of another build can serve the content-hashed chunks an open tab requests during a roll or rollback.
Some test-hook calls fan out across processes because the request can reach a different process from the sockets or documents they must affect.
Split large test-hook calls across notifications because PostgreSQL's `NOTIFY` payload must be shorter than 8000 bytes.
Use a document socket upgrade's `X-Dispatch-Process` header to check which host a load-balanced connection reached.

`maxAwarenessClientsPerSocket` leaves room for echoes because Hocuspocus sends every client touched by an awareness update, including other readers whose presence the tab just received.
Discarding an echo loses no new presence state, while bounding the clients that a socket holds at once bounds the cursors that it shows, but not how often it can notify.
A room's limits on awareness clients and bytes are a last resort: at the default `DISPATCH_MAX_DOC_CONNECTIONS` they stand above what real readers put in a room, so that they refuse none of them.
A room asks the other processes for their readers' states when a reader joins it, so that a reader who opens second sees the first reader's cursor at once.
`awarenessExpiry` removes a cursor relayed from a process that stopped without a word.
Free a departed client's entry at once (`reclaimAwarenessSlots`): ygo keeps it for two expiries, and until then it counts against the room's limit on clients.
Relay a client's removal at the last clock recorded for that client, because a process drops an entry whose clock is lower than the one it holds and would keep showing the cursor.

Settlement resumption can share one lease because each settlement reads the current document under its lock, whichever process runs it.
Persist each settlement try so the next lease holder keeps the same order instead of starting again with the first documents.
A leased fill with an end takes its lease with no period, because its progress row says when the job is complete, except the display-tree fill, which runs hourly.
A standby of a fill with an end retries so a dead holder does not leave the job unfinished until another boot; it stops until a restart if the progress row is missing.
Keep display-tree fill concurrency within the work its pool can serve: the next batch waits for the preceding store, and at most two text readings run together.
That fill picks its batches by primary key, because no time index covers the rows that it reads.
A batch of findings can build the full set of findings again even when its cursor is past most of them, because the limit bounds the rows returned and not that work.
The maintenance sweep needs a timer because neither a deadline passing nor a process dying commits a notification; its sweeps share a lease connection because each independent leased loop would need another reservation.

**Each process holds its own database connections.**
A process opens only the pools and listeners of its roles, at the default sizes or those its `DISPATCH_POOL_SIZE_*` settings give; [Roles](/legion/dispatch/running-dispatch/#roles) gives each pool's roles, default size and floor, and each role set's connections at the default sizes.
The [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) give the default pool sizes and the maximum connections of a process that runs all three roles.

Before scaling or rolling, size `max_connections` for every process that can hold connections at the same time.
Include surge pods, terminating pods, PostgreSQL's reserved slots and other database clients.
The [deployment component](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md#gcpdispatch) defines the rollout and shutdown controls.
Increase database capacity before starting processes whose combined connection demand would exceed it.

Use direct PostgreSQL connections rather than a transaction-mode pooler.
A lease that a loop holds for a pass (`duty.Exclusive`) is a session-level advisory lock tied to one backend, while [transaction pooling](https://www.pgbouncer.org/features.html) can assign the next transaction to another backend and does not support session advisory locks or `LISTEN`.

A test process given `DISPATCH_TEST_POOL_BUDGET`, which a real deployment's start refuses, opens no more connections than that budget, each pool scaled toward the smallest size that still serves its callers (`store.ScaledPoolSizes`), so that the processes a test suite starts fit a test server smaller than production's sizes need (`cmd/dispatch/connection_ceiling_test.go`).

**A connection is closed after its next response once it is 60 seconds old** (`maxConnAge`, `cmd/dispatch/conn_age.go`):
that retires reused HTTP connections, so new processes receive traffic.
`maxConnAge` redistributes load rather than draining shutdown: Go's HTTP server disables keepalive reuse when `Shutdown` begins.
It does not retire a hijacked WebSocket or close an idle connection.
A client can race an idle connection's close; a proxied `POST` can then receive `502`, so a failed answer does not establish whether a write ran.

Keep `idleTimeout` above Google's [fixed 600-second backend keepalive](https://cloud.google.com/load-balancing/docs/l7-internal#timeout-keepalive-backends) for an internal Application Load Balancer.
Closing the backend connection first can race the balancer's next request and produce `502`.

Set `preStopSeconds` long enough for endpoint removal to reach the proxies and load balancers before SIGTERM stops new connections.
The kubelet runs the hook before sending SIGTERM, but spends both the hook and the server's `stopGrace` inside `terminationGracePeriodSeconds`, so raise that grace period when raising the wait.
The [deployment inputs](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/gcp-dispatch-inputs.md) define these controls.

### Two builds at once

- **Request bodies.**
  By default Dispatch ignores a JSON body member that the route does not declare, because a newer build's page or command can reach an older build during a roll.
  Some routes refuse one instead, such as a delegated token's write and `POST /projects/{key}/results`.
  A member whose loss changes the requested action needs a new route unless an exception below makes ignoring it safe: an older build can ignore an undeclared member and act without its guard.
  A task attestation naming a pull request uses `PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}` on either API version, so a build without that route refuses it instead of storing it under no pull request.
  Once a writer uses the named route, do not roll Dispatch back to a build without it: that build cannot read named evidence or keep the runs that revoke earlier passes.
  A Dispatch that serves numeric task sizes requires every consuming daemon to include `43928698342277ea5c06069c2241f43becdad700` or a later compatible build: the earlier decoder accepts only JSON strings, so a number fails its plan read.
  Roll Dispatch back no earlier than `legion-envoy-v40.3.0` while stored tasks have sizes: that release reads the plain minute count, whereas `legion-envoy-v37.0.0` requires an `h` or `m` suffix.

- An existing route may take such a member when the caller requests no other change and a server that ignores the member changes nothing.
  The caller must require an explicit acknowledgement of that member before reporting success, even when the requested change is a no-op.
  Deploy Dispatch before the daemon when introducing attestation block identities, and enable the verification check only after both sides and the gated plans use them ([attestation rollback procedure](https://github.com/cybermonklabs/legion/blob/main/docs/rollbacks/20261222161400_attestation_block_identity.md)).
  Keep a retired request member declared and refuse it by name, so an older caller is not silently served without it.
  The status change's `include_parent` is one exception: it stays declared, and no route moves a parent for it.
  A Rewrite must refuse undeclared instructions rather than apply the person's request without them; extending either Rewrite request therefore needs a new route.

- **Routes.**
  Remove a route only in the release after the one that stops calling it, so callers still serving during a roll can use the previous build.

- **Query values and opaque tokens** (a cursor, a `kind`, an enum value in a query): reader-first.
  The release that reads a new value or token shape ships before the release that sends or mints it, so an older server does not have to guess what the new value means.
  On a route whose query Dispatch decodes against its declaration, a new query key is reader-first too, because an older build refuses a key that the route does not declare (`400 QUERY_KEY_UNKNOWN`), unless the client answers that refusal with a read that the older build serves, as the `dispatch` command does for `reference` on a project's documents (`listProjectDocuments`).
  An older build ignores a request header that it does not know, so the agent history probe opts in with one.

- **Socket frames.**
  A subscribe frame's `resume` must refuse members it does not understand rather than ignore them, because dropping part of a resume token can restart a view at another point.
  Only its top-level members are checked: an older build drops a new member of `revs` and resumes from the rest.
  An older build answers a new frame type or view kind `INVALID_FRAME`, and the page then reconnects only if the frame names a subscription that it holds: make the page keep that subscription and send it again after the reconnect.

- **Response members.**
  A new response member must be optional to older readers, and a newer reader must tolerate its absence from an older server, so either server can answer during a roll.
  An acknowledged-only request above is an exception: an answer without the acknowledgement is its explicit refusal.
  Remove a response member only once no serving page or command needs it.

- **Stored documents.**

  - Stage a new element for reading before creation, so a build still serving beside its writer can preserve it.
    The manifest's `since`, `creatable_since` and, for issue-tree needs, `issue_tree_creatable_since` define that boundary.
    Keep `attests`, `workspace` and issue-tree needs staged until the consuming daemon reads each; defer still-staged creation past an unrelated schema raise so that raise alone cannot enable the writer.
    In particular, creating `workspace` before every consuming daemon uses it would let an older daemon put the task in a working copy it chose itself.

  - If the newest block-schema migration is `20261222142100`, its down file and deletion of its `schema_migrations` row run in one transaction to restore schema 21 without deleting nodes or tuples.
    Do not use that procedure after `20261224021908`: its `component` and `conclusion` remain at version 23, which the schema reader takes as the maximum.
    Rolling the image back does not require that down file: an older manifest filters out elements it cannot read, but a document holding one still needs a compatible build.

  - Keep an element readable while stored documents may hold it.
    A replacement or rebuild of a document refused as `DOC_NEWER_CONTENT` is refused too, because this build cannot read all of it: serve it with a compatible build.
    A document socket admitted read-only does not become writable on that connection; reload to obtain a new admission after the incompatible build leaves.

- **Stored documents: renderings.**
  A renderer change and a reference-grammar change are reader-first too, so an unchanged document is not versioned merely for a different rendering and a rewrite preserves references to unknown node kinds.

- **Stored documents: the document socket.**
  The document socket's creation bound makes a newer page read-only soon after a rollback where the page can create an element with a higher `since` than any that a live process creates.
  In production, a revoked socket attempts a `4412` (`DOC_ADMISSION_REVOKED`) close, waiting at most one second for the frame in flight; if the close frame cannot be written in that time, the peer receives none and reports `1006`.
  The provider reconnects on either code and syncs again, so that second bounds the close-frame attempt, not how long a slow peer takes to receive queued bytes or finish syncing.

- **Stored documents: the test of a revoked slow page.**
  Measure the revoke on the server, not by the time a stalled peer finishes draining its TCP receive window: the latter depends on the host's TCP pacing, a few kilobytes for each zero-window probe and about 200 ms between probes on a loaded runner.
  Do the test's database work before waiting for a stalled write, and hold that write from returning until the page reads (`serverSocket.holdReturn`): a stalled write can return while the page's kernel still takes bytes, and the revoke would then find no frame in flight.
  Judge which frames came after the revoke by the connection's own frame count, not by write times, so that the order of the revoke and the frames decides.

- **Stored documents: ygo's encoding.**
  Deploy an encoding-changing ygo upgrade with no incompatible server running: once the new writer starts, a server that cannot decode its updates is already too old for reader-first staging to protect it.
  A two-build test of already deployed encodings does not prove that upgrade safe.

- **Stored versions.**
  Once any build has written a version as a delta row, the lowest build a rollback can go to is the first release that carries migration `20261222010750_server_processes_version_forms`: a build before it reads a delta row as a file version, since a row with no `markdown` is a file version to it.
  Read version text only through `internal/dispatch/versions`: a delta row holds no `markdown`.
  Put each new compatibility registration in a table of its own without a foreign key to `server_processes`, as version forms and rank lock order are, because a new column or such a key would lock the registry and wait for heartbeats.
  Keep version-form metadata separate from `artifact_versions` to avoid an `ALTER TABLE` lock that queues behind older readers; a foreign key would also lock that existing table.

- **NATS.**
  Retire a stream subject only after no deployed build needs it; reconciliation cannot decide when callers are gone, so it keeps a deployed subject that its own list lacks, unless the subject captures role lanes or overlaps one of its own.
  A configuration change of the delivery or job durable needs a new `consumerConfigGeneration`, so an older intake that finds the durable at a takeover preserves the newer configuration instead of reverting it.
  The Legion state intake's durable carries no generation, so there an older intake does revert it; the CI intake's three durables carry none either, and no takeover changes them.
  A takeover of a push durable must use a fresh deliver subject, even when keeping the durable, because the old NATS client's reconnect can resubscribe to its former subject.
  An intake's nominal takeover window is not a bound on a PostgreSQL stall, because takeover must execute database statements.
  Keep `IntakeWriteDeadline`: nats.go writes while holding the connection mutex that `Client.Close` needs, so a write to a frozen link can hang shutdown.
  Reset a connection that carries an unconfirmed hand-back whenever it closes, at a shutdown and at a reconnect as well as when its hold is lost: an ordinary close can still send kernel-buffered bytes to the next holder's durable, which would hand the message out twice.

- **Messages.**
  An unknown member may be ignored, so data whose loss changes a message's meaning must ship as a new type or kind.
  A durable consumer must acknowledge a type or kind it does not know; otherwise a newer writer causes redelivery throughout the roll.
  Remove a member or kind only after no running build needs it.
  New envelope `source`, `urgency` and `expects_reply` values are reader-first, because an older listener can refuse the whole envelope rather than ignore the value.

- **Settings.**
  Key periodic passes by both lease and period, so builds using different intervals do not make each other's ticks look unserved.

- **SQL.**
  The previous build must keep reading and writing the migrated schema: spread a change over releases by the [store rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases).
  While a release that takes a right from `dispatch_app` or puts a policy on a table rolls out, the servers of the release before work as the tables' owner, and so they do after a rollback to it.
  Where a project is private or being made private, or a person's access is limited, they keep `dispatch_app` instead, and their writes to the tables that the newer release closed fail.

- Before a rollback to a build that predates migration `20261202072449_search_text_versions_spec`, first start a process of the target build, whose registration at 0 holds the keyword fill's narrowing pass, or stop every process.
  Then run `envoy-dispatch keyword-versions-restore`, which writes every narrowed version whole again and deletes every mark, and roll back only once it reports none left: exit 0 and `failed=0`.
  Starting the target process or stopping the fleet first prevents a serving newer fill from narrowing the restored rows again.
  Keep the target process up until the last newer process has stopped.

- **Owner locks.**
  Both builds must take the same owner lock before reading an issue, document or project for a write, so each decides from the other's committed changes.
  A browser edit's append takes the document's room lock alone.
  A build that changes how it serialises an owner's writers registers a new protocol and keeps taking what the protocols still live take.

- **Board moves between equal neighbours.**
  Try a project's rank key without waiting while holding issue owner locks; on contention, roll back before waiting for that key, so a rank-first writer cannot complete a lock cycle.
  Lock the unnamed far-side neighbour too, because a concurrent move can rewrite the issue where the move will land.
  Write the rewritten ranks in the final write phase, so rank allocation alone does not assign a transaction id during document work or external reads.

- **Retiring the owner lock gate.**
  Registration refusal cannot stop a protocol-0 process already serving with a failed heartbeat, so the rollback floor remains required.
  Stop the processes that migration `20261221082654_owner_lock_gate_retired` names, and those of each build that it names, and boot again after the latest time its refusal gives; with the migrate step on, run `envoy-dispatch migrate` again instead.
  A stop can start a new window, so a second refusal can give a later time.
  The guard includes a window after a publish with no recorded departure because an older build can begin owner writes before registering.
  Once the migration has applied, a protocol-0 server that publishes its web files is refused at that publish, before such writes; one that does not (no web files, or a build before `0136`) can still write before its registration is refused.
  The guard's registry window is the time before a silent process can be pruned plus the hour in which a departed build still counts.
  A passing guard is not proof that an old process ended: it can miss a process cut off for more than about 70 minutes, a slow boot after its publish window, a process with no retained dashboard row, or a build whose dashboard row a protocol-1 build stored first.
  Keep `owner_lock_fleet`, `owner_lock_fleet_read` and `owner_lock_legacy_mark` until a release after the gate-retirement release, because an earlier `owner_lock` call already in flight can resume after the migration and still need them.


- **Operator commands.**
  Run subcommands from an image at or above the rollback floor: they do not register, so fleet admission cannot exclude an unsafe operator binary.
  A deployment step also needs an image that implements the subcommand; an older image exits 2 rather than serving.
  Run `census` with `--store` for the [graph-store census](/legion/dispatch/server/store-census/); its no-flag form exits 2 and is not a migration check.
  Run a file move only after the server rollout completes; `replaceUnderHold` lets an apply finish before that, so it cannot establish this ordering.
  A restore that turns the bucket off instead runs with every server stopped ([Moving uploaded files to the bucket](/legion/dispatch/server/moving-uploaded-files/)).
  Do not infer a file-backfill Job's completion from an apply returning when that Job carries `pulumi.com/skipAwait=true`.

Use the commit pin rather than a movable release tag for the first-rollout compatibility build.
In a same-source comparison, keep the control server unstamped: if both servers register the same commit, neither exercises paths that distinguish builds.
For native two-build evidence, join each ordinary current consumption record to its build receipt by run, component, path and SHA-256, compare the receipt's commit with the commit checked out for the run, and reject a receipt with nonempty tree status.
A receipt with `declared` set carries no tree status: trust it only from a Bazel target, whose key holds the sources that the build was made from.
Matching hashes bind the consumed bytes but do not prove their source commit or which sources the compiler read.
Bazel's fixed test stamp preserves build caching; reading the checkout's real commit into that stamp would give each commit a different cache key.
The stamp is a commit that no release has, so every row still tells this tree from each release.
[Testing Dispatch across builds](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/compatibility-testing.md) gives the commands.

The cacheable targets (`dispatch_twobuild_previous_test` and `dispatch_twobuild_same_test`) declare this tree's side instead, so their key holds what it runs and no fact of the checkout or of git: `ENVOY_TEST_BINARIES` hands `cmdtest.BuildStamped` and `cmdtest.Build` their Bazel builds of `envoy-dispatch`, and of `envoy-dispatch-rank-cutover`, the delivery-rank cutover row's stamped build; `DISPATCH_CURRENT_CLI` names the `dispatch.js` of `//packages/envoy-client:dispatch_cli_bundle`, `DISPATCH_CURRENT_BROKER` names `//packages/envoy/cmd/cipherd:cipherd_twobuild` for the forward-repair broker, and `DISPATCH_CURRENT_COMMIT` is the commit the stamped server carries and the rows read as this tree's (`twoBuildCurrentSource` in `twobuild_consumption_test.go`).
That commit is a constant of the BUILD file, `1111111111111111111111111111111111111111`, which names no release, so every row still tells this tree from each release; a commit read from git would give each commit a key of its own.

A protection in the server's code, such as a generation, a hold or a lock, works fully only after builds that lack it have left, so avoid changing the guarded shape during the release that introduces it.
  For example, a build from before migration `20261225072844` does not check the lease generation that three loops check before they write ([Dispatch's architecture record](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/ARCHITECTURE.md)), so while a roll from it runs, a late write of its processes, or of a process that one of them took a lease from, still commits.

Generation 9's retention durable covers every notification subject, including the GitHub continuous integration references and receipts that sessions read on their usual consumer.
An owning build leaves a stream stamped with a higher generation than its own as it is (`keepStream`).

## Native GitHub cost receipts

Keep opening-through-closing coverage of Dispatch's `github-native-cost-receipt/v1` receipts for the approved interval, including boundary-spanning attempts and their later prices.
Run the [native-cost reader's binary](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/githubrate/native-cost.md) directly, not through `go run`, which replaces its nonzero statuses with exit 1.
Do not treat sampled installation usage as a caller's charge or reading-only historical inputs as prospective evidence.
