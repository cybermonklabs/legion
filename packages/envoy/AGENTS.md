# Envoy

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
`ARCHITECTURE.md` holds its components, the Dispatch server's and `infra/`'s parts, the dependency rules, the principles that apply to it alone and links to its component notes; `README.md` has the commands.
Read `cmd/dispatch/README.md` and `cmd/dispatch/AGENTS.md` before you change the Dispatch server, and `infra/AGENTS.md` before you change `infra/`.

## Rules

- Never edit a generated Go file (`*generated.go`): change its source in `packages/contracts` and regenerate it there.

- Check a change to a package that `infra/` imports in `infra/` too, since `infra/` builds apart from this module (`ARCHITECTURE.md`, "The infrastructure module").

- In Dispatch, call the listener before a transaction opens, never inside one (`internal/dispatch/api/envoy_resolve.go`).

- A transaction that appends events for more than one owner calls `events.Broker.LockOwners` on all of them before its first `Append`, or two writers can deadlock.

- A Dispatch route whose answer holds a credential goes in `answerHoldsSecret` (`internal/dispatch/api/request_keys.go`), or the keyed-write layer stores that answer for 24 hours.

- A rolling Dispatch update runs `envoy-dispatch migrate` or step-off boot migrations while the previous release still serves the same database.
  The broker can also migrate at boot beside the previous release.
  A migration that drops, renames or narrows waits a release (`cmd/dispatch/README.md`, "Database migrations").
