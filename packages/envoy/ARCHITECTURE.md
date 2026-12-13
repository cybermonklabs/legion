# Envoy architecture

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
`AGENTS.md` says how to work in it, and `docs/architecture.md` describes the transport, the listener's API and each session's state.

## Principles

- Envoy holds no Legion workflow policy: the daemon decides what to do, and Envoy moves events to the right session.
  Envoy carries events and messages between agent sessions through the listener's delivery and role routing.

- Deliver to a session only through its own durable consumer on `ENVOY_NOTIFICATIONS`: add no plain NATS subscription and no fallback path.
  The session reads its inbox and followed topics through that consumer, regardless of the sender.
  JetStream delivery is at-least-once, and events can arrive out of order across topics.

- A role claim belongs to a session, not its process.
  The listener forwards a role message only to the role's current holder, never to role-topic subscribers, and drops an echo whose source session is that holder (`cmd/listener/api.go`, `cmd/listener/confirmed.go`).

## Components

- `cmd/listener` with `internal/{webhook,bus,store,session,kvwatch,routing}`:
  the per-machine listener, its webhooks, its `/v1` API and each session's delivery; `deploy/README.md` has its settings and operations.

- `cmd/dispatch` with `internal/dispatch`: the Dispatch server, on Postgres with pgvector; `cmd/dispatch/README.md` and `cmd/dispatch/AGENTS.md` describe it.

- `cmd/cipherd` and `internal/cipher`: the secrets broker, with its clients `cmd/cipher` and `cmd/cipher-helper`;
  `cmd/cipherd/README.md`, `cmd/cipher/README.md` and `docs/site/src/content/docs/broker/` at the repository root describe them.
  `cmd/cipher` builds `agent-secrets`, which requests a broker grant and execs one command with the secrets in that command's environment, never in the calling shell's environment.
  For a secret behind the broker's airlock, the command gets a placeholder instead of the real credential.
  The default placeholder prefix is `agent-secrets-placeholder-` (`internal/cipher/placeholder`).
  `cmd/cipher/airlock.go` sets the command's `HTTPS_PROXY` and proxy trust.
  `internal/cipher/proxy` inserts the real credential only into requests its rules allow.

- `internal/contracts`: envelopes and NATS subject names, whose topics and payloads for subscribers are in `docs/site/src/content/docs/dispatch/envoy.md` at the repository root;
  `listenerwire` holds the bodies of the listener's `/v1` API, which every Go client of the listener uses.

- `internal/cistore`: each pull-request head's CI record, whose settlement publishes the pull request's `checks` event.
  Dispatch's `internal/dispatch/cireconcile` records commit statuses from GitHub; the listener drops GitHub's `status` event, which names no pull request.
  A commit status is a separate entry from a check run with the same name, so a check run cannot retire that status (`internal/cistore/cistore.go`).

- `cmd/natstail` prints the envelopes on a NATS subject;
  `cmd/mcp` is the MCP bridge; `cmd/spec-check` and `cmd/architecture-check` judge a checkout's `.dispatch/` as Dispatch's importer does;
  `cmd/cipher-refgen` writes the broker's reference pages from doc comments.

- `deploy/`, `loadtest/` and `scripts/` each have a README; `docker/Dockerfile` builds the Envoy image and `docker/merge-window.Dockerfile` the merge window's conflict worker; `infra/` is a Go module of its own, with its own guide.

- `cmd/mcp` and `internal/mcpbridge` turn a configured MCP server's resource notifications into Envoy envelopes.
  WhatsApp delivery needs a configured `whatsapp` MCP server as that source, rather than a WhatsApp-specific listener webhook.

## The Dispatch server

- `cmd/dispatch` builds `envoy-dispatch`: the Dispatch API, document rooms, sign-in and the GitHub read proxy.
  It also serves the web app's build, `packages/dispatch/web/dist`, whose own architecture is `packages/dispatch/ARCHITECTURE.md`.

- Dispatch produces the `merge-window` check through `internal/dispatch/mergewindow`, not through the Legion daemon.
  `cmd/dispatch` starts `delivery.WindowReconcile.Run` and `mergewindow.Run` for configured `DISPATCH_MERGE_WINDOW_REPOS` with the GitHub App's private key.

- `cmd/dispatch` is the server's composition root: it reads its boot configuration from the environment and assembles the server.

- `internal/dispatch/evals` owns project eval definitions, readings and stored day aggregates.
  The server starts its leased refresher, project creation seeds its catalogue, and the API reads its item rows.
  It reads the Legion stores directly and uses server-supplied ports for document and delivery operations; it serves no HTTP route.

- `internal/dispatch/routes` is the router: it mounts the API (`api.Register`, `internal/dispatch/api`), the `/auth/` routes, the GitHub proxy and the web app's files.

- A setting is a row declared through `declareSettingGroup` in its `cmd/dispatch/settings_<feature>.go` file, never an `os.Getenv`.

- A route is a file of its own in `internal/dispatch/api`, named by `internal/dispatch/routefile`.
  A `/api/v1` file holds one `declareRoute(routeDecl{...})`; a `/api/v2` file holds one `declareRow` of a `routeRow` (`internal/dispatch/api/routes_table.go`).
  New routes use `/api/v2` row files, `route_api_v2_<path>+<method>.go`, except test hooks.

- Two processes serve one database, and while a release rolls they are of two builds (`cmd/dispatch/README.md`, "Running more than one process" and "Two builds at once").
  So state that a later request needs lives in Postgres or in a signed cookie, never in one process's memory.

- Only the triggers that fill them write `artifacts.ref_key` and the `search` columns.

- `internal/dispatch/text` is a leaf: it imports no other package of the server.

- `dispatchwire.ActorRecord` holds the canonical recorded actor data.
  `internal/dispatch/model.Actor` adds the request's credential and viewer, which never enter the recorded JSON.

- `internal/dispatch/dayparts` holds the generic day-part algebra shared by delivery, Legion metrics and evals.
  Delivery-specific builders, folds and targets remain in `internal/dispatch/delivery/measures`.

- An ask waits on its explicit recipient, else its issue's assignee, else the project's default assignee, until somebody hands it to another person (`internal/dispatch/api/ask_asked_of.go`).

- Dispatch delivers a comment's role mention to its holder and retries undelivered mentions (`internal/dispatch/api/comment_delivery.go`).
  Senders need no separate liveness check or relay through the controller.

- A check carrying `ci_check` is proved by CI, not by an agent's result; Dispatch refuses such a result with `CHECK_PROVED_BY_CI` (`internal/dispatch/api/results.go`).

### Eval registry

`internal/dispatch/evals` belongs to the checks module, whose note is `.dispatch/architecture/dispatch-checks.md`.
Source file names below are relative to `internal/dispatch/evals` unless another package is named.

The eval registry: an eval is a number of a project, with its definition, its series and its readings (`evals.go`, migration `20261117100005_eval_registry`).
`cmd/dispatch` starts its day-row refresher, and a project's create through the API seeds the project's evals.
The items handler in `api/evals_items.go` reads the rows behind an eval's numbers for both `GET /api/v1/projects/{key}/evals/{slug}/items` and `GET /api/v2/projects/{key}/evals/{slug}/items`.
A definition is append-only: each change, a target's among them, writes the next version, and a reader reads the newest, so every version a reader once saw stays readable (`Register`, `Current`).
A reading is append-only too: a correction is a new reading naming the one it replaces (`WriteReadings`).
A logged eval's day rows are kept by its readings write.
A computed eval's day rows are the refresher's, built by the day builders: the delivery and CI evals' from one day's delivery population (`delivery_days.go`), the Legion evals' from one day's stored Legion facts and filings (`legion_days.go`) and `unowned-p0`'s from the count of open P0 issues with no owner (`WriteUnownedP0Day`).
A reading logged under a computed eval's slug is stored and answered by its items alone (`evals.go`).
A read folds each listed series of a computed eval through the one fold its source names (`computed:<function>`), and each series of a logged eval through its own `agg` (`statistics.go`, `computedSources`).
The seeded catalogue is every computed eval: the delivery and CI evals, the six Legion evals and `unowned-p0` (`catalogue.go`), each with its method in `methods/<slug>.md`.
A project's `evals-md` document holds one section per eval, a `##` heading of its slug and the method block its version's `doc_block` names (`document.go`).
The package serves no request and makes none: the items route is `api`'s, and its own files import no HTTP client (`imports_test.go`).

Its tables are created by these migrations, whose headers say what each column holds (`dispatch-store`).
`20261117100005_eval_registry`: `eval_versions`, one row per version of one definition, never updated, whose newest per eval the view `evals_current` reads; `eval_series`, one row per version of one series of one eval, the newest in `eval_series_current`; and `eval_readings`, one row per value logged under an eval, where a correction names the reading it corrects in `replaces` and its write sets `superseded_at` on that reading.
`20261117100006_eval_days`: `eval_days`, the stored per-day aggregates every window read folds, one row per owner, eval, writer, deploy repository, series, repository and day; `eval_day_members`, where each item a family of day rows counted was last counted; `eval_days_owed`, each day whose rows count an item a write of another day took from them, which the refresher writes again; `eval_day_owners`, one row per owner key (`owners.go`, `OwnerKey`); and `eval_days_defaults`, the default repository each project's reads stand under, published (`defaults.go`), by which the views `eval_project_repos` and `eval_project_owners` and the function `eval_owner_readers` choose the owner keys a read of a project folds.
`20261117100012_eval_readings_changes`, `20261117100013_eval_versions_changes` and `20261117100014_eval_days_changes`: the triggers that log each write of an eval's readings, versions and day rows in the change log's outbox (`delivery_changes_pending`, `20261117100001_delivery_changes_pending`) as the kinds `eval_readings`, `eval_versions` and `eval_days`.
`20261117100021_eval_days_refresher`: the refresher's own state, `eval_days_cursor` (where it stands in each feed it reads), `eval_days_walks` (how far each walk has come), `eval_days_serving` (which build's rules built each served family of day rows, and the first day they are not whole through) and `eval_days_settings` (the delivery settings the delivery and CI rows stand built under, and the deploy repository a read takes); and the rebuilds, `eval_rebuilds`, `eval_rebuild_walks`, `eval_rebuild_firsts` and `eval_rebuild_reverify`, with what a rebuild stages in `eval_rebuild_days` and `eval_rebuild_members`.
The same migration creates `eval_rebuild_range_figures` and `eval_rebuild_day_figures`, which no code of this build writes.
The window reads read two of the refresher's tables: `eval_days_serving` (`BuiltIn`) and `eval_days_settings` (`DeployRepoIn`, `BuiltSettingsIn`).

Its writers are the seed, the day-row refresher and the boot's rename pass.
`Store.WriteReadings` and `Store.Register` have no caller outside tests: no route of this build writes a reading or a registration.
`Store.WriteReadings` (`readings.go`) stores one batch of readings in one transaction, registers a slug no eval holds as a logged eval, and keeps a logged eval's day rows in the same transaction, the zero rows its readings leave owed among them, and deletes a row a correction leaves with no value (`days.go`: `writeDays`, `writeLoggedZeros`, `dropEmptiedRows`).
`Store.Register` (`register.go`) writes the next version of a definition and of the series it names, copying forward every field it leaves out, and refuses a field of a computed eval's computation (`computationField`).
The seed writes the catalogue into a project (`seed.go`): in the transaction that creates the project (`api/projects.go`'s `createProjectFrom`, through `Store.EnsureTx`), and on the refresher's passes, the first pass of each process seeding every project (`Store.Ensure`, `UnseededProjects`).
Later passes seed every project no seed has reached, each project whose seed failed, and each whose seed was refused because its `evals-md` is a file once that artifact is a document again.
The day-row refresher (`refresher.go`, `Store.RunRefresher`, which `cmd/dispatch` starts) is one woken loop under the lease `eval-days` (`RefresherLease`) that keeps every project's computed day rows true to their inputs, and the zero rows of every series from its first input day on, the logged evals' included, in the project's own rows alone: a repository's row stands only where its part of the day counts something (`day_rows.go`'s `repositoryRows`).
It takes its lease with no period: a process that finds it held tries again every 10 s plus up to a tenth again (`duty.WokenLoop.Retry`) until a pass of its own runs, since another process's pass may have read before the change that woke this one.
No gap holds a pass a change woke: at most one pass runs and at most one is owed, so a change that commits while a pass runs earns the one pass after it, which starts as soon as the running one ends.
Any number of changes during a pass earn that one pass.
The background work no change asks for, a batch of the walks, the daily tick and the prune of the change log, runs in a pass that starts at least 10 s after the last one that began a batch (`RefresherGap`).
A pass in between does its changes' work alone and asks for one at the gap's end.
A batch's walks stop between two days whenever a wake is owed, once the pass has built a day, so a change waits behind one day's build rather than a whole batch.
The owed pass builds the days the batch has left after its changes' work, so each walk still builds up to a whole batch per 10 s, whether the wake was a change's or the echo of the refresher's own writes.
Its pages read the delivery change log, woken by `delivery.ChangesChannel`, and the event log up to its safe horizon, woken by `api.EventsChannel`, from their cursors, and write the days each change names (`refresher_work.go` lists what each change touches) and every other day those changes move (`span.go`).
Each pass first moves the outbox's pending changes into the change log (`delivery.DrainPending`).
The boot drains pending changes before it serves, without a lease; two drains take turns on the change log's lock and move each pending change once.
The boot drain moves changes left pending while no process was alive, and its notification wakes every hub already listening.
The refresher reads those changes on its first pass.
A drain that fails is logged and the boot goes on, since the hub, the refresher, the eval writes and the Legion facts passes drain again.
A page reads the PR-checks runs of each pull request a change names through the index `delivery_runs_pull_request` (`20261117100020_delivery_runs_pull_request`).
Its walks (`eval_days_walks`) are the work no change asks for: the delivery and CI rows of every project, each project's Legion rows, each project's logged evals' zero rows (`fillLoggedZeros`), and each project's `unowned-p0` rows of today, one for each repository that holds a counted issue (`WriteUnownedP0Day`); the computed day rows are written through `day_rows.go` (`writeProjectDays`, `writeDays`), and a walk commits one day of every owner key in one transaction (`refresher_work.go`'s `deliveryWalkDay`).
What counts for a project only through a default repository is written under an owner key of its repository, which a read selects by the defaults the refresher publishes (`owners.go`, `defaults.go`), and the evals that read the deploy repository are kept for every repository that holds a delivery run (`deploy_repos.go`), so a move of either rewrites no day row.
A change of the delivery settings rewrites the days of the delivery and CI evals whose rows it moves, in one transaction, and begins no walk (`settings_rewrite.go`: `settingsMoves` says what each setting moves, `rewriteSettings` writes it); settings that move no row are recorded with the page's commit, which logs one change that says so (`recordBuiltUnder`), and a save of the settings that changes no value logs no settings change at all (`20261120111107_delivery_settings_bookkeeping`).
The settings trigger notifies the intakes' per-process `delivery.SettingsCache` through `dispatch_delivery_settings` for changes other than the freshness columns and who saved the settings and when (`updated_by`, `updated_at`).
A release, a lost change cursor, no change cursor recorded, and delivery settings the served rows stand built under that are not recorded rebuild the served families aside, stage only what differs, verify the days written meanwhile a batch a transaction, and make it visible in one short commit, the flip (`rebuild.go`, `flipRebuild`); a family no rows are served of yet is walked in the open.
A process of an older build that starts after a flip rebuilds the rows back, and the newer build takes them back once no live server process serves the older one (`liveBuilds`, read from `server_processes`).
The boot's rename pass rewrites a renamed repository in the owner keys and the published defaults (`store/repo_rename_pass.go`, `dispatch-store`).
The fields it rewrites together are `eval_days.project_key` and `.eval_id`, `eval_day_members.project_key`, `eval_days_owed.project_key`, `eval_day_owners.owner` and `.repo`, and `eval_days_defaults.repo`.
The computed rows also name repositories in `eval_days.repo` and `.deploy_repo`, in `eval_day_members` row keys and `shipped_by`, and in `issue_facts.repo`.
These names come from the stored inputs, never from a name a person gives.
The pass writes `issue_facts.repo` and the owner keys in place, but leaves the computed rows to the refresher, since two of them can fold into one under the new name.
Its writes of the delivery rows, the settings and `issue_facts.repo` are changes their triggers log; `issue_facts_changed` also logs the filing of an issue whose repository moved (`20261117100002`).
The refresher's next pass writes the days and members under the new name and deletes those held under the old one (`TestARenamedRepositorysRowsAreStoredAndReadUnderItsNewName`).
The pass writes the published default in the same transaction as the owner keys, so the refresher sees no move of a default.
It locks the published defaults in the byte order of their keys before writing them, the same order as the refresher's commit of a default move, so the two wait in turn rather than deadlock.

Its window reads (`reads.go`) serve the items handler of both API versions (`api/evals_items.go`), which reads an eval's readings (`ItemsIn`), its day rows (`EvalDaysIn`) and the items they counted (`CountedIn`), under the settings the rows stand built under (`BuiltSettingsIn`), in one read-only snapshot.
A caller can read several of them in one read-only snapshot, which `Store.BeginSnapshot` opens.
`CurrentIn` reads each eval's current definition and series, `EvalIn` and `EvalVersionsIn` one eval's current definition and its versions, and `Store.Method` the method its section holds (`document.go`).
`DayWindowIn` reads the day rows of each listed series over a window and a compare range, never the population, `FirstDaysIn` each series' first day, and `StoredRepos` the spellings the stored rows hold of each repository a read names.
`BuiltIn` reads how far the stored rows of each family are whole through, `Built.Withhold` makes a range that holds a day before today that those rows are not whole through answer no value, and `ItemsIn` reads the rows behind a number.
`delivery_targets.go` judges delivery numbers by the targets of evals: `Store.DeployRepoEvals` reads the delivery evals of the project whose published default repository is the deploy repository, and `VerdictOf` judges a window by an eval's target.
No delivery route reads them yet: each still judges by `measures.DefaultTargets`.

Every writer takes its locks in the eval tables' lock order, which `defaults.go` states once: the eval locks first (`lockEval`, `lockEvals`, in the order of their keys, before any row lock), then `eval_days`, `eval_day_owners`, the members and owed days, and `eval_days_defaults`; a write of a section takes the owner lock of the project's `evals-md` after its eval locks (`lockDocument`).
A computed eval's day rows are written by the refresher, whose lease runs one pass at a time, and by the boot's rename pass and a project's delete beside it; a logged eval's are written under its eval's lock.
No eval write takes the change log's lock: its change rows wait in the outbox, and a batch of the outbox is moved into the log after it commits (`store.go`'s `inWrite` and `drainChanges`).
`lock_order_test.go` runs two writers at once in orders that deadlock where a writer breaks that order, and the rename pass's own tests hold its place in the order (`store/repo_rename_pass_test.go`: it locks the day rows before the owner rows, and the published defaults in the order of their keys).

`independent` is a second reading of the six Legion measures, written from the requirement's words rather than from the code that computes them, and imports neither `legion/metrics`, `legionfacts` nor `evals` (`independent/imports_test.go`), so a check that compares it with the registry's numbers can fail; `independent/cmd` prints it as JSON.

The registry directly uses the store's pool, owner locks and tables (`dispatch-store`), the leased woken loop (`dispatch-duty`), and the Legion builders, facts and filings (`dispatch-legion`).
It shares the generic part algebra (`dayparts`, `dispatch-lib`) and recorded actor data (`dispatchwire.ActorRecord`) rather than importing delivery or request-authentication types.
The leaf contracts in `evals/ports` receive the document service, delivery readers, attribution, measures and change feed through `api/evaladapter`.
The adapters import neither `api` nor core `evals`, so the registry's tests can use the real services without a cycle.
Document writes retain the caller's joined ledger and transaction; their settlement and event effects run after the commit.
The registry also reads the event log's safe horizon (`dispatch-events`), parses method blocks (`dispatch-pmdoc`) and bounds parent walks (`refs.IssueDepthCap`, `dispatch-refs`).

## The infrastructure module

- `infra/` is the Go module `github.com/sjawhar/envoy/infra`: the Pulumi plugin `pulumi-resource-envoy-infra`, whose components deploy Envoy, and the `envoy-infra` command (`seed` writes a NATS user's nkey seed into a secret store, `render` prints what the AWS components register, `routes` records a clustered hub's pods and checks its routes over its route authorization's rollout).

- The root `go.work` binds this module with `packages/daemon`, `packages/envoy` and `tools`.
  Go and Bazel resolve one version of each dependency across those four modules; there is no nested workspace.

- It imports packages of this module, `internal/bus` and `internal/contracts` among them, but builds apart from it.

- Each Envoy package that `infra/core` imports becomes a release input of the plugin, so `core` copies small listener rules rather than import them.

- A NATS subject Envoy sends gets an exported name in its owning package, such as `internal/bus`, `internal/contracts` or `legiontasks`.
  `natsgrant` builds permission sets from those names, and `infra/core` wraps them, so a client and its grant share one spelling.

- `infra/AGENTS.md`, "Writing a component", says how a component resolves its inputs, refuses an input and registers its resources.

## Dependency rules

- The envelope, the shared constants, the Dispatch tool specs and the typed-block schema come from `packages/contracts`: `packages/contracts/scripts/gen-go.ts` writes the `*generated.go` files of `listenerwire`, `internal/contracts` and `internal/dispatch/pmdoc`.

- A topic is compared only through `contracts.TopicForms`, never as one string: issue, agent and role subjects have an old and a project form.

- The Legion daemon (`packages/daemon`) is a Go module of its own, and Go's internal rule bars it from `internal/`.
  A package it needs sits at this module's root instead, as `listenerwire`, `steprecord`, `subjectforms` and `cipherclient` do; `cipherclient` re-exports the token client of `internal/cipherclient` for that reason alone.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this module's packages:

- `.dispatch/architecture/envoy.md`: Envoy, with the packages no child note claims.

- `.dispatch/architecture/envoy-listener.md`: the Envoy listener.

- `.dispatch/architecture/mcp-bridge.md`: the generic MCP ingestion bridge.

- `.dispatch/architecture/contracts.md`: the contracts, whose Go package is `internal/contracts`.

- `.dispatch/architecture/dispatch-server.md`: the Dispatch server, the parent of the notes below.

- `.dispatch/architecture/dispatch-api.md`: the API handlers.

- `.dispatch/architecture/dispatch-architecture.md`: the architecture importer.

- `.dispatch/architecture/dispatch-auth.md`: Dispatch sign-in.

- `.dispatch/architecture/dispatch-broadcast.md`: the multi-agent broadcast.

- `.dispatch/architecture/dispatch-checks.md`: checks and results, including the eval registry and its day-row refresher.

- `.dispatch/architecture/dispatch-delivery.md`: the delivery timeline's intake and reconcile.

- `.dispatch/architecture/dispatch-docs.md`: the Proof document service.

- `.dispatch/architecture/dispatch-duty.md`: the shapes of the background loops, and their leases.

- `.dispatch/architecture/dispatch-embedqueue.md`: the embedding queue of meaning search.

- `.dispatch/architecture/dispatch-events.md`: the event broker and the outbound Envoy client.

- `.dispatch/architecture/dispatch-legion.md`: the Legion daemon state Dispatch records.

- `.dispatch/architecture/dispatch-model.md`: the shared domain model.

- `.dispatch/architecture/dispatch-outbox.md`: the event outbox.

- `.dispatch/architecture/dispatch-pmdoc.md`: the Proof document schema.

- `.dispatch/architecture/dispatch-redeliver.md`: GitHub webhook redelivery.

- `.dispatch/architecture/dispatch-refs.md`: the reference graph.

- `.dispatch/architecture/dispatch-store.md`: the Postgres store and its migrations.

- `.dispatch/architecture/dispatch-text.md`: text extraction and diff.

- `.dispatch/architecture/dispatch-textversions.md`: the keyword fill of past text versions.
