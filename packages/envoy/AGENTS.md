# Envoy

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
It holds no Legion workflow policy: the daemon decides what to do, and Envoy moves events to the right session.
Start with `docs/architecture.md`; `.dispatch/architecture/` at the repository root holds a note per component, and `README.md` has the commands.

## Components

- `cmd/listener` with `internal/{webhook,bus,store,session,kvwatch,routing}`:
  the per-machine listener, its webhooks, its `/v1` API and each session's delivery; `deploy/README.md` has its settings and operations.

- `cmd/dispatch` with `internal/dispatch`: the Dispatch server, on Postgres with pgvector; read `cmd/dispatch/README.md` and `cmd/dispatch/AGENTS.md` first.

- `cmd/cipherd` and `internal/cipher`: the secrets broker, with its clients `cmd/cipher` and `cmd/cipher-helper`;
  `cmd/cipherd/README.md`, `cmd/cipher/README.md` and `docs/site/src/content/docs/broker/` at the repository root describe them.

- `cmd/intake-receiver` and `internal/intake/{receiver,delivery,bodies,stores}`:
  the standalone public webhook receiver, its stored-receipt contract and provisioned-store checks.
  `cmd/intake-receiver/README.md` documents its closed settings table, metrics and lifecycle.

- `internal/contracts`: envelopes and NATS subject names, whose topics and payloads for subscribers are in `docs/site/src/content/docs/dispatch/envoy.md` at the repository root;
  `listenerwire` holds the bodies of the listener's `/v1` API, which every Go client of the listener uses.

- `internal/cistore`: each pull-request head's CI record, whose settlement publishes the pull request's `checks` event.

- `cmd/intake-processor` with `internal/intake/{processor,cilane,pending,held,handover,github,reads,reconcile,sweep,admin,hooks,lease}`:
  webhook intake's processor, which processes each delivery the receiver stored, hosts the CI fold, publishes the CI lane and, once Dispatch hands its CI loops over, runs the CI reconcile, the verify and read answers and the App-hook sweep;
  `cmd/intake-processor/README.md` has its settings, metrics, log lines and admin requests, and `cmd/intake-hooks` lists the GitHub hooks that deliver to intake.

- `cmd/natstail` prints the envelopes on a NATS subject;
  `cmd/mcp` is the MCP bridge; `cmd/spec-check` and `cmd/architecture-check` judge a checkout's `.dispatch/` as Dispatch's importer does;
  `cmd/cipher-refgen` writes the broker's reference pages from doc comments.

- `deploy/`, `loadtest/` and `scripts/` each have a README; `docker/Dockerfile` builds the Envoy image and `docker/merge-window.Dockerfile` the merge window's conflict worker; `infra/` is a Go module of its own, with its own guide.
`ARCHITECTURE.md` holds its components, the Dispatch server's and `infra/`'s parts, the dependency rules, the principles that apply to it alone and links to its component notes; `README.md` has the commands.
Read `cmd/dispatch/README.md` and `cmd/dispatch/AGENTS.md` before you change the Dispatch server, and `infra/AGENTS.md` before you change `infra/`.

## Rules

- Never edit a generated Go file (`*generated.go`): change its source in `packages/contracts` and regenerate it there.

- Check a change to a package that `infra/` imports in `infra/` too, since `infra/` builds apart from this module (`ARCHITECTURE.md`, "The infrastructure module").

- In Dispatch, call the listener before a transaction opens, never inside one (`internal/dispatch/api/envoy_resolve.go`).

- A transaction that appends events for more than one owner calls `events.Broker.LockOwners` on all of them before its first `Append`, or two writers can deadlock.

- A Dispatch route whose answer holds a credential goes in `answerHoldsSecret` (`internal/dispatch/api/request_keys.go`), or the keyed-write layer stores that answer for 24 hours.

- Above one replica, Dispatch and the broker can migrate at boot while the previous release still serves the same database:
  a migration that drops, renames or narrows waits a release (`cmd/dispatch/README.md`, "Database migrations").

- A new service uses `internal/serviceboot` for its settings row type, decimal listen-port rule, early signal context and bounded drain.
  The service owns its settings reader and drain order.
  Use `listenerwire.Health` for health and readiness bodies; a starting answer may include an `Error` naming what the service waits for.

- Deliver to a session only through its own durable consumer on `ENVOY_NOTIFICATIONS`: add no plain NATS subscription and no fallback path.
