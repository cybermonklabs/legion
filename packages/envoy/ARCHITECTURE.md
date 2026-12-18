# Envoy architecture

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
`AGENTS.md` says how to work in it, and `docs/architecture.md` describes the transport, the listener's API and each session's state.

## Principles

- Envoy holds no Legion workflow policy: the daemon decides what to do, and Envoy moves events to the right session.
  Envoy carries events and messages between agent sessions through the listener's delivery and role routing.

- Deliver to a session of a cohort that has not moved to the native path only through its own durable consumer on `ENVOY_NOTIFICATIONS`: add no plain NATS subscription and no fallback path.
  The session reads its inbox and followed topics through that consumer, regardless of the sender.
  Deliver to a session of a moved cohort only through the native path: fan-out's mailbox copies in `ENVOY_MAILBOXES`, and the catch-up service's reads and frames (`cmd/catchup` with `internal/catchup`).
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

- `cmd/intake-receiver` and `internal/intake/{receiver,delivery,bodies,stores}`:
  the standalone public webhook receiver, its stored-receipt contract and provisioned-store checks.
  `cmd/intake-receiver/README.md` documents its closed settings table, metrics and lifecycle.
  The public receiver verifies raw GitHub and Slack requests and stores a receipt before it answers.
  `delivery` owns the validated receipt identity, route-aware token grammar and receipt codec; `bodies` owns whole-body puts and two-purge deletes.
  Supplied sender IDs retain their hex tokens; Slack objects without a supplied ID keep an empty ID and use a fixed-width body-digest token.
  Signed Slack non-objects and malformed JSON are refused with 400 before storage.
  `stores` declares the two stores and two provisioned route durables and checks them without topology writes.
  `intaketest` runs receiver-only tests; `importtest` guards the executable's dependency boundary.
  The receiver imports Envoy's NATS dial and credential packages, shared `listenerwire.Health`, signature verification, metrics and redaction.
  Its test support uses Envoy's command, NATS, port, log and wait fixtures.
  The clock component supplies wall and test clocks; the bus uses the contracts component's envelope types.
  The broker's pure `oauthwire` contract is linked through NATS credential acquisition, but no broker implementation, CI store, Dispatch package or GitHub client is linked.
  The image contains only `envoy-intake-receiver` and its runtime and license files.
  It exposes webhook ingress and a separate metrics/health port, with no administrative API.

- `cmd/catchup` with `internal/catchup`: the catch-up service of native delivery, a NATS Services program in two or more replicas that admits catch-up from `ENVOY_CATCHUP_REQUESTS`, reads mailboxes to a captured tail, keeps contexts and serves the stored reads; its requests, answers and records are in `listenerwire/catchup_generated.go`, generated from `packages/contracts`.

- `nativeclient`: the public native Go session library.
  Its `Machine` takes inputs and emits effects without I/O; `Session` runs those effects on each context's NATS connection and calls the host for durable handling.
  `modelreplay/nativeclient` drives the same machine with the delivery-promise model's traces.

- `natsdial` bounds connection attempts across DNS, addresses and the NATS handshake on the caller's clock.
  `publish` stores the daemon's state and agent-input publications under stable publication ids; `nativeclient` uses its `SessionSender` after reserving a session's sender budget.

- `internal/senderbudget`: the sender budget every path that sends for an agent session draws on, today's rate, scope and refunds with a burst of at most 2,000, kept in one record per sender in `envoy_sender_budget`, changed only by a write conditional on its key's last sequence, so every replica counts one budget and a restart never refills it; a reservation lends a message to an open entry, which counts toward the burst until it is settled or one refill time old, when it is settled as charged; each entry holds its reservation key's digest and the instance a settle names, and lives one refill time, within which a duplicate reuses it; each write gives the record a TTL of two refill times, so a sender's record leaves once it would read as a full budget; catch-up's reserve and settle endpoints serve it.

- `internal/contracts`: envelopes and NATS subject names, whose topics and payloads for subscribers are in `docs/site/src/content/docs/dispatch/envoy.md` at the repository root;
  `listenerwire` holds the bodies of the listener's `/v1` API, which every Go client of the listener uses.
  `listenerwire/native` holds the wire contracts of native delivery (subjects, the context id, records, digests, frames, receipt answers, the role receipt request, the role lease read and the token answer's fields), which import the standard library alone;
  `presence` writes and reads presence records, and `positions` writes session positions, on NATS: each write publishes to its key's subject on a NATS connection and reads the publish acknowledgement (`internal/kvpublish`), so a native session's account, which has no JetStream, writes through the same call.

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

- `internal/dispatch/routes` is the router: it mounts the API (`api.Register`, `internal/dispatch/api`), the `/auth/` routes, the GitHub proxy and the web app's files.

- A setting is a row declared through `declareSettingGroup` in its `cmd/dispatch/settings_<feature>.go` file, never an `os.Getenv`.

- A route is a file of its own in `internal/dispatch/api`, named by `internal/dispatch/routefile`.
  A `/api/v1` file holds one `declareRoute(routeDecl{...})`; a `/api/v2` file holds one `declareRow` of a `routeRow` (`internal/dispatch/api/routes_table.go`).
  New routes use `/api/v2` row files, `route_api_v2_<path>+<method>.go`, except test hooks.

- Two processes serve one database, and while a release rolls they are of two builds (`cmd/dispatch/README.md`, "Running more than one process" and "Two builds at once").
  So state that a later request needs lives in Postgres or in a signed cookie, never in one process's memory.

- Only the triggers that fill them write `artifacts.ref_key` and the `search` columns.

- `internal/dispatch/text` is a leaf: it imports no other package of the server.

- An ask waits on its explicit recipient, else its issue's assignee, else the project's default assignee, until somebody hands it to another person (`internal/dispatch/api/ask_asked_of.go`).

- Dispatch delivers a comment's role mention to its holder and retries undelivered mentions (`internal/dispatch/api/comment_delivery.go`).
  Senders need no separate liveness check or relay through the controller.

- A check carrying `ci_check` is proved by CI, not by an agent's result; Dispatch refuses such a result with `CHECK_PROVED_BY_CI` (`internal/dispatch/api/results.go`).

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
  Reload hints use `contracts.IssueReloadHints`; it reads old-form follows through `CanonicalTopic` and old-only issue filters through `LegacyIssueFilter` before classifying their issue-subject matches.

- The Legion daemon (`packages/daemon`) is a Go module of its own, and Go's internal rule bars it from `internal/`.
  A package it needs sits at this module's root instead, as `listenerwire`, `steprecord`, `subjectforms` and `cipherclient` do; `cipherclient` re-exports, for that reason alone, the token client of `internal/cipherclient` and its readers of the broker's secret-request refusals (`LifetimeBound`, `GrantNeverEnds` and `SuccessorNotLater`, with their error types and codes).

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this module's packages:

- `.dispatch/architecture/envoy.md`: Envoy, with the packages no child note claims.

- `.dispatch/architecture/envoy-listener.md`: the Envoy listener.

- `.dispatch/architecture/envoy-intake.md`: the webhook intake receiver.

- `.dispatch/architecture/mcp-bridge.md`: the generic MCP ingestion bridge.

- `.dispatch/architecture/contracts.md`: the contracts, whose Go package is `internal/contracts`.

- `.dispatch/architecture/dispatch-server.md`: the Dispatch server, the parent of the notes below.

- `.dispatch/architecture/dispatch-api.md`: the API handlers.

- `.dispatch/architecture/dispatch-architecture.md`: the architecture importer.

- `.dispatch/architecture/dispatch-auth.md`: Dispatch sign-in.

- `.dispatch/architecture/dispatch-broadcast.md`: the multi-agent broadcast.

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
