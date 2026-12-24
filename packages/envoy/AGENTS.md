# Envoy

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
`ARCHITECTURE.md` holds the module's design: its parts, among them the Dispatch server and `infra/`, their boundaries, the invariants and decisions with their reasons, how it is built and deployed, and links to its component notes; `README.md` has the commands.
Read `cmd/dispatch/README.md` and `cmd/dispatch/AGENTS.md` before you change the Dispatch server, and `infra/AGENTS.md` before you change `infra/`.

## Rules

- Never edit a generated Go file (`*generated.go`): change its source in `packages/contracts` and regenerate it there.

- Check a change to a package that `infra/` imports in `infra/` too, since `infra/` builds apart from this module (`ARCHITECTURE.md`, "The infrastructure module").

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
- No listener creates a bucket it copies (`bus.CopiedBuckets`): a bucket deleted under a running writer and created again loses every write its stream acknowledged, so a listener that finds one missing answers each write that needs it 503 and names it on `/healthz`, and creates nothing.
  `envoy-infra buckets create` makes a copied bucket, also on a hub whose storage is replaced and for each bucket a clustered hub's restore did not bring; a delete of one waits for the held `recreate`, since `envoy-infra buckets recreate` refuses outside the writer hold, `envoy-infra hold` (`infra/README.md`, "envoy-infra buckets").
  The known-session bucket is the one a listener serves without; code opens a copied bucket with `bus.EnsureKeyValue` and creates it only on a test fixture's connection (`internal/bus/bustest`).
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
- No listener creates a bucket it copies (`bus.CopiedBuckets`): a bucket deleted under a running writer and created again loses every write its stream acknowledged, so a listener that finds one missing answers each write that needs it 503 and names it on `/healthz`, and creates nothing.
  `envoy-infra buckets` makes a copied bucket, and a bucket delete, a hub whose storage is replaced and a clustered hub's restore each go through it (`infra/README.md`, "envoy-infra buckets").
  The known-session bucket is the one a listener serves without; code opens a copied bucket with `bus.EnsureKeyValue` and creates it only on a test fixture's connection (`internal/bus/bustest`).
=======
- No serving program makes, changes or deletes a stream, a bucket or an object store: the provisioning step does (`envoy-infra topology apply`, `internal/topology`'s `Apply`), and `internal/topology`'s `TestNoServingPackageChangesAStreamOrBucketConfiguration` fails on any such call or `$JS.API.STREAM.CREATE`-style subject in `cmd/listener`, `cmd/dispatch` or `internal/...`.
  A serving program connects with `bus.Connect`, checks the stream at its start with `bus.StreamPresent`, and opens a bucket it needs at its start with `bus.OpenKeyValueAtStart`, which answers `bus.ErrBucketMissing` for one the server lacks.
  A bucket deleted under a running writer and created again loses every write its stream acknowledged, so a listener that finds a copied bucket (`bus.CopiedBuckets`) missing answers each write that needs it 503 and names it on `/healthz`; a bucket delete, a hub whose storage is replaced and a clustered hub's restore each go through `envoy-infra buckets` (`infra/README.md`, "envoy-infra buckets").
  The known-session bucket is the one a listener serves without.
  A test provisions its own server first (`internal/bus/bustest`, `testnats.Provisioned`).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

- In Dispatch, call the listener before a transaction opens, never inside one (`internal/dispatch/api/envoy_resolve.go`).

- A transaction that appends events for more than one owner calls `events.Broker.LockOwners` on all of them before its first `Append`, or two writers can deadlock.

- A Dispatch route whose answer holds a credential goes in `answerHoldsSecret` (`internal/dispatch/api/request_keys.go`), or the keyed-write layer stores that answer for 24 hours.

- Above one replica, Dispatch and the broker can migrate at boot while the previous release still serves the same database:
  a migration that drops, renames or narrows waits a release (`internal/dispatch/store/README.md`, "Rolling releases").
