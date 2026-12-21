# Envoy architecture

The Go module `github.com/sjawhar/envoy` holds three of Legion's servers: the listener (Envoy, the event bus agents coordinate over), the Dispatch server and the secrets broker.
Agent sessions reach the first two through `@legion/envoy-client`; the daemon calls both and reads Envoy's stream.
`AGENTS.md` says how to work here, `docs/architecture.md` describes the transport and the listener's API, and `docs/site/src/content/docs/dispatch/envoy.md` at the repository root lists the topics and payloads a subscriber receives.

## Parts

The three share one module, which pins their dependency versions, and one image; the module is no component boundary, and a lint refuses Dispatch a new import of Envoy's internals (Invariants).

- The listener (`cmd/listener`) takes webhooks in, routes events over NATS JetStream and delivers them to sessions.
  Its durable state lives in NATS JetStream, in key-value buckets and the notification stream; the process keeps copies and short-lived records that a restart may lose.
  WhatsApp comes in through the MCP bridge (`cmd/mcp`) from an MCP server, not through a listener webhook.

- The secrets broker (`cmd/cipherd`) is a product of its own; `agent-secrets` (`cmd/cipher`) is its client.

### The Dispatch server

- `cmd/dispatch` builds `envoy-dispatch`: the API, document rooms, sign-in, the GitHub read proxy and the web app's build (`packages/dispatch/ARCHITECTURE.md`).

- Two processes, of two builds while a release rolls, serve one database (`docs/site/src/content/docs/dispatch/server/processes.md`, "Two builds at once"), so state a later request needs lives in Postgres or a signed cookie.
  The trees and lists a process keeps in memory are caches, each held to a share of its memory limit (`internal/dispatch/memorybudget`) and rebuilt from Postgres.
  A kept comment list is built on only while the history of marked writes since it was read is unbroken: a restore, a truncation, a rewrite or a restarted database server gets every list built again, and no list is kept while a marking or guard trigger is not enabled for every session.

- A setting is a row in its `cmd/dispatch/settings_<feature>.go`, never an `os.Getenv`: the configuration reference is generated from that table.

- A route is a file of its own, named by `internal/dispatch/routefile`: changes that add different routes share no file, and two that add one route conflict in git.
  A new route is a `/api/v2` row file; only a test hook is a new `/api/v1` file.

- Dispatch, not the daemon, posts the `merge-window` check; its conflict questions go to `cmd/merge-window`, which has no authentication of its own, so its deployment admits Dispatch's pods alone.

- Dispatch's hourly leased pass (`internal/dispatch/hnswfreeze`) freezes each HNSW heap before wraparound autovacuum is due, on one counted direct PostgreSQL connection, with `INDEX_CLEANUP OFF`, so ordinary autovacuum keeps index cleanup.
  Its live proofs (`internal/dispatch/hnswfreeze/freezetest`, `cmd/dispatch-freeze-test`) are app-owned proof support, not server maintenance.

- Only the triggers that fill them write `artifacts.ref_key` and the `search` columns.

- Dispatch reads the result of a check carrying `ci_check` from CI, and refuses an agent's (`CHECK_PROVED_BY_CI`); it refuses a `ci_check` naming `merge-bot` or `merge-window`, which prove no check (`INVALID_CI_CHECK`).
  A ci-ok run that started at or after 2026-12-19T02:00:00Z proves no check, since a pull request's run tests nothing from then, and the newest ci-ok run from before then still decides a check whatever later ci-ok runs its head holds (`CIOKEvidenceEnd`, `internal/contracts/ci_ok.go`; the CI record keeps that run for the check states settler, `cistore.Check.BeforeCIOKEnd`).
  A document write that introduces a `ci_check` naming ci-ok is refused, and settlement deletes one a browser introduces; a check the document held with it in its newest version from before 2026-12-19T02:00:00Z keeps it.
  Dispatch records GitHub's commit statuses, which the listener drops since they name no pull request; a commit status and a check run of the same name stay separate entries, so one cannot retire the other.

- Dispatch delivers and retries a comment's mentions, role mentions included, so a sender adds no liveness check or relay.

- An ask waits on its explicit recipient, else its issue's assignee, else the project's default assignee, until someone hands it to another person.

- Where `DISPATCH_CLICKHOUSE_URL` is set, Dispatch applies Legion's event store schema to that ClickHouse at boot (`internal/dispatch/telemetry`, whose `REFERENCE.md` lists each table), in the background and under a Postgres advisory key of its own, so a ClickHouse that is down holds neither the boot nor the Postgres migrations.
  Dispatch writes two kinds of row there: the version row of each migration it applies, and at each boot each project's visibility, which the views every tailnet member reads keep private projects' rows out by.
  Every other row is the reader's: Redpanda Connect, on the configuration the schema ships, reads the owners' subjects of the bus through a JetStream durable for each stream, and the typed tables keep one row for each event under its owner's id, because the bus delivers at least once.
  The schema is the repository's, forward only, applied once per version, and records each version in `events.legion_schema_versions`.

### The NATS account layout

- `natslayout` declares each step of the hub's move out of NATS's global account: the step's accounts, where each identity sits, the imports and exports between them, and the server tag that names the step.
  It is the one source of the layout: Cipher's callout places a client by the step its server's tags name, `infra/core` renders a step's accounts from it, and the writer hold's command reads the same declaration.

- `natslayout/reviewed` holds the reviewed data that judges a declaration: the placements, the family table and its classification, the closed lists and the fixture writer grants.
  It is written apart from the code it judges and imports nothing of `natslayout`, so a change to that code cannot move the expectation with it.

- `natslayout/verify` derives each refusal of a declaration, naming its rule, from the declaration, its occupants' grants and its streams' captures.
  It decides nothing at run time: `infra/core` runs it before it writes a step, and the layout's tests run it on the declaration.
  At the containment step it judges `reviewed`'s cut writer sets, not the rendered listener grants, until the cut itself lands, which switches it to the rendered grants.

- `natscensus` reads what every declared server holds, its connections and its accounts' graphs, through the system account, for the writer hold's census, and judges none of it.

- The hub's authorization assembly in `infra/gcp` owns the refusal of a static user whose rules admit a protected subject, a stream barrier or a flow-control form; `core`'s generic validation of an authorization, which `aws:NatsService` also takes, refuses no such user, and the ECS NATS service renders only the rules its deployment writes.

### The infrastructure module

- `infra/` is the Go module `github.com/sjawhar/envoy/infra`, released on its own: the Pulumi plugin whose components deploy Envoy, and the `envoy-infra` command.

- Its import path lies under this module's, so it may import `internal/` packages such as `internal/bus`, but it builds apart.

- Each package `infra/core` imports becomes a release input of the plugin, so `core` copies small listener rules rather than import them.

- `core` imports `natslayout` and its verifier, since a layout ships at the envoy-infra pin that applies it.
  The verifier brings `nats-server/v2/server` (`SubjectMatchesFilter` and `NewSubjectTransformStrict`) into the plugin and `envoy-infra` alone, and `natslayout` brings `listenerwire/native` into the plugin's build.

- `core` also imports nats-server's `conf` to parse the one input of the deny digest, a hub's `auth.conf`, of which the digest takes only the deny entries, the step and the held render's marker.
  Custom static grants stay supported: a user passes with denies that cover what its allow admits.
  The proof of effective flow-control protection after an apply is the writer hold's, never the pre-apply reads' or their digest's.

- `natsgrant` imports no `nats-server/v2/server`: its `SubjectsOverlap` is a one-line delegate to `bus.SubjectsOverlap`, the module's one token-rule implementation, which every overlap use calls, so no production client links the server, and a test holds it equal to the server's `SubjectsCollide`.

## Invariants

- The Envoy image (`docker/Dockerfile`) also builds `envoy-infra`, so a Kubernetes Job runs `envoy-infra buckets create` from the image a deployment already pins.
  Its build stage holds no copy of the root `go.work`, so it makes a workspace of this module and the Envoy module in `infra` alone, and the image's other binaries build from `packages/envoy/go.mod`.

- A session reads every message through its own durable consumer on `ENVOY_NOTIFICATIONS`, which keeps its place while it is away and acks only what it took: add no plain NATS subscription and no fallback.
  Delivery is at least once, and topics are not ordered against each other.

- A role's holder is a session, and its claim names the holding process: a relaunch takes the role back once the old process stops renewing it.
  A role message goes only to the holder, never to the role topic's followers, and the holder's own echo is dropped.

- A session's state comes from its last registration alone.
  An `unresponsive` session keeps its claims, and messages wait for it.

- The listener's copy of the role claims serves lists; every act on a role reads the claim from the bucket, since the copy can lag it.

- A NATS subject Envoy sends has one exported name in its owning package, and `natsgrant` builds every grant from those names, so a client and its grant agree.

- A topic is compared only through `contracts.TopicForms`: issue, agent and role subjects have an old and a project form.

- The envelope, the shared constants, the Dispatch tool specs and the block schema are generated from `packages/contracts`.

- The daemon, another Go module, cannot import `internal/`, so a package it needs sits at this module's root, as `listenerwire` does, which every Go client of the listener's `/v1` API uses.

- Dispatch's server reaches Envoy only through public packages, the contracts and published bus operations, and each of its packages imports only what its module note allows, except where `.golangci-boundaries.yml` lists an exclusion: those files still import Envoy's internals, use the bus client's raw NATS handles or break the module order.
  CI's lint refuses a new break, in an excluded file as in any other; to change the order, change a note and run `go run ./cmd/dispatch-modules write`.
  `internal/dispatch/text` is a leaf: it imports no other package of the server.

- With no layout step, the hub's render and Cipher's placement are the single-account ones: the render declares no account and carries no step tag, and every client but the hold census's user sits in the account `BROKER_NATS_ACCOUNT` names.

- Only the hold census's grant names a `$SYS` subject, and only its user, `hold-census`, sits in `$SYS`, admitted only while the writer hold is held.

- Every grant `natsgrant` builds refuses each of the three role-lease keys its publish allow overlaps, but the held operator's own held rows on a key under a hold.
  The hub's render refuses no static user over them; `envoy-infra barrier-read --role-lease-keys` refuses one that admits a key.

- No message reaches two service imports of one account, but those of a listed disjoint pair.
  A JetStream API request that a JetStream-enabled account imports from another account, other than a direct get or a pull's next, crosses under a `$JS.<alias>.API.` alias whose token no JetStream domain in reach uses, so adding a JetStream domain or a leaf node re-judges every alias.

## Decisions

- Envoy holds no Legion workflow policy: the daemon decides what to do, and Envoy moves events to the right session.

- `agent-secrets` runs one command with the secrets in its environment, never the shell's.
  For a secret behind the broker's airlock, the command gets a placeholder and a proxy that puts the real credential only into requests its rules allow, so the session never holds the value.

## Build and deploy

- `docker/Dockerfile` builds the Envoy image (the servers, `agent-secrets`, the web app) and `docker/merge-window.Dockerfile` the conflict worker; `.github/workflows/release-envoy-listener.yaml` publishes both from main.

- `deploy/README.md` runs the image under Docker Compose and holds the listener's settings and operations; `infra/README.md` deploys it with Pulumi.

## Where to start

- `docs/architecture.md`, then `cmd/listener/main.go`.

- `cmd/dispatch/main.go` and `internal/dispatch/api/routes_table.go`.

- `infra/README.md`.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this module:

- `envoy.md`: Envoy, with the packages no child note claims; `envoy-listener.md`, `mcp-bridge.md` and `contracts.md` describe the listener, the MCP bridge and the contracts.

- `dispatch-server.md`: the Dispatch server; each note whose `parent` chain leads to it describes one part of the server.
