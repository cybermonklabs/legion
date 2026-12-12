# Envoy

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
`ARCHITECTURE.md` holds its components, the Dispatch server's and `infra/`'s parts, the dependency rules, the principles that apply to it alone and links to its component notes; `README.md` has the commands.
Read `cmd/dispatch/README.md` and `cmd/dispatch/AGENTS.md` before you change the Dispatch server, and `infra/AGENTS.md` before you change `infra/`.

## Rules

- Never edit a generated Go file (`*generated.go`): change its source in `packages/contracts` and regenerate it there.

- Check a change to a package that `infra/` imports in `infra/` too, since `infra/` builds apart from this module (`ARCHITECTURE.md`, "The infrastructure module").

- No serving program makes, changes or deletes a stream, a bucket or an object store: the provisioning step does (`envoy-infra topology apply`, `internal/topology`'s `Apply`), and `internal/topology`'s `TestNoServingPackageChangesAStreamOrBucketConfiguration` fails on any such call or `$JS.API.STREAM.CREATE`-style subject in `cmd/listener`, `cmd/dispatch` or `internal/...`.
  A serving program connects with `bus.Connect`, checks the stream at its start with `bus.StreamPresent`, and opens a bucket it needs at its start with `bus.OpenKeyValueAtStart`, which answers `bus.ErrBucketMissing` for one the server lacks.
  A bucket deleted under a running writer and created again loses every write its stream acknowledged, so a listener that finds a copied bucket (`bus.CopiedBuckets`) missing answers each write that needs it 503 and names it on `/healthz`; a bucket delete, a hub whose storage is replaced and a clustered hub's restore each go through `envoy-infra buckets` (`infra/README.md`, "envoy-infra buckets").
  The known-session bucket is the one a listener serves without.
  A test provisions its own server first (`internal/bus/bustest`, `testnats.Provisioned`).

- In Dispatch, call the listener before a transaction opens, never inside one (`internal/dispatch/api/envoy_resolve.go`).

- A transaction that appends events for more than one owner calls `events.Broker.LockOwners` on all of them before its first `Append`, or two writers can deadlock.

- A Dispatch route whose answer holds a credential goes in `answerHoldsSecret` (`internal/dispatch/api/request_keys.go`), or the keyed-write layer stores that answer for 24 hours.

- Above one replica, Dispatch and the broker can migrate at boot while the previous release still serves the same database:
  a migration that drops, renames or narrows waits a release (`cmd/dispatch/README.md`, "Database migrations").
