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

- Two processes, of two builds while a release rolls, serve one database (`cmd/dispatch/README.md`, "Two builds at once"), so state a later request needs lives in Postgres or a signed cookie.
  The trees and lists a process keeps in memory are caches, each held to a share of its memory limit (`internal/dispatch/memorybudget`) and rebuilt from Postgres.
  A kept comment list is built on only while the history of marked writes since it was read is unbroken: a restore, a truncation, a rewrite or a restarted database server gets every list built again, and no list is kept while a marking or guard trigger is not enabled for every session.

- The editor carries text a page typed into an element another writer replaced by finding the new element by block ID (`packages/proof-editor/ARCHITECTURE.md`), so a write keeps what that search needs.
  A Markdown replace that changes only a list's type keeps the block IDs of its items, and an API move after which a list item still stands, under its block ID, as a list item is written as a cut of its element and a paste in the edit's one transaction, where a final-tree diff would hand the moved item's live text to a sibling's block ID.
  The server never writes a page's carried text itself: only the page that typed it writes it back.

- A document room sends its browsers an update after the updates it was made over, which that carry needs (`internal/dispatch/docs`).
  Updates the other process stored reach a room through its catch-up, in version order, one batch at a time, each batch before the guarded part it lands.
  An API write's publish waits for a room still loading, then catches the room up to the version before the write behind any catch-up still sending, all within one bound; no catch-up sends a row stored after the write until the write is sent.
  Two gaps remain: an update made from the room's own state (a browser's keystroke, a block-ID backfill, a mark's removal) can reach the browsers before a batch the room has applied and not yet sent, and ygo sends two writers' updates in the order they reach each browser's queue, not always the order the room committed them.

- A document room heads each answer to a page's SyncStep1 with one Hocuspocus Stateless message carrying `contracts.DocumentAnswerStartMessage`, in the same write as the answer's Updates and SyncStep2 (ygo's `Server.StateAnswerStateless`, set in `internal/dispatch/docs/service.go`), so a page reads its answer from that message to the SyncStep2 and takes no frame queued for it before the answer as part of it.
  The room sends that payload only there and relays no page's message carrying it; the refusal message (`contracts.DocumentUpdateRefusedMessagePrefix`) is the other Stateless message it sends.
  Every reader of a room's frames (the editor's transport, docspeer and the tests' and the browser suite's peers) ignores a Stateless payload it does not know, and one that counts Stateless messages counts them by payload.

- A setting is a row in its `cmd/dispatch/settings_<feature>.go`, never an `os.Getenv`: the configuration reference is generated from that table.

- A route is a file of its own, named by `internal/dispatch/routefile`: changes that add different routes share no file, and two that add one route conflict in git.
  A new route is a `/api/v2` row file; only a test hook is a new `/api/v1` file.

- Dispatch, not the daemon, posts the `merge-window` check; its conflict questions go to `cmd/merge-window`, which has no authentication of its own, so its deployment admits Dispatch's pods alone.

- Dispatch's hourly leased pass (`internal/dispatch/hnswfreeze`) freezes each HNSW heap before wraparound autovacuum is due, on one counted direct PostgreSQL connection, with `INDEX_CLEANUP OFF`, so ordinary autovacuum keeps index cleanup.
  Its live proofs (`internal/dispatch/hnswfreeze/freezetest`, `cmd/dispatch-freeze-test`) are app-owned proof support, not server maintenance.

- Only the triggers that fill them write `artifacts.ref_key` and the `search` columns.

- Dispatch reads the result of a check carrying `ci_check` from CI, and refuses an agent's (`CHECK_PROVED_BY_CI`).
  Dispatch records GitHub's commit statuses, which the listener drops since they name no pull request; a commit status and a check run of the same name stay separate entries, so one cannot retire the other.

- Dispatch delivers and retries a comment's mentions, role mentions included, so a sender adds no liveness check or relay.

- An ask waits on its explicit recipient, else its issue's assignee, else the project's default assignee, until someone hands it to another person.

### The infrastructure module

- `infra/` is the Go module `github.com/sjawhar/envoy/infra`, released on its own: the Pulumi plugin whose components deploy Envoy, and the `envoy-infra` command.

- Its import path lies under this module's, so it may import `internal/` packages such as `internal/bus`, but it builds apart.

- Each package `infra/core` imports becomes a release input of the plugin, so `core` copies small listener rules rather than import them.

## Invariants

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
