# Envoy

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
`ARCHITECTURE.md` holds the module's design: its parts, among them the Dispatch server and `infra/`, their boundaries, the invariants and decisions with their reasons, how it is built and deployed, and links to its component notes.
Read `cmd/dispatch/AGENTS.md` before you change the Dispatch server, and `infra/AGENTS.md` before you change `infra/`.
Each package's doc comment holds the rules of that package.

## Local checks

Run each command from `packages/envoy`, unless it names another directory.

- A changed Go package: `go test -tags testhooks -count=1 -run '^TestName$' ./<package>/` for each test the change touches, and `gofmt -l` of each changed Go file.
  Run it again without `-tags testhooks` when the change touches a `//go:build !testhooks` file, the `testhooks` file it stands in for, or a test whose checks differ by build: the tagged run leaves the production side out and still prints `ok`.

- An added, moved, deleted or edited Go file: `bazel run //:gazelle` from the repository root, then commit the `BUILD.bazel` files it writes.

- A changed contract source in `packages/contracts`: `bun run gen:go` in `packages/contracts`, then commit the `*generated.go` files it writes.

- A changed note in `.dispatch/architecture`, or a component whose layout or dependencies changed: `go run ./cmd/architecture-check ../../.dispatch/architecture`.

- A changed `AGENTS.md` or `ARCHITECTURE.md`: `bun scripts/semantic-line-breaks.ts <file>` from the repository root.

## Traps

- Never edit a generated Go file (`*generated.go`): change its source in `packages/contracts` and regenerate it there.

- `infra/` is a Go module of its own in the root `go.work`, so `./...` here does not build, vet or test it.
  Check a change to a package that `infra/` imports in `infra/` too ([infrastructure dependencies](infra/ARCHITECTURE.md#layers-and-dependencies)).

- Without `DISPATCH_TEST_DATABASE_URL` for Dispatch or `BROKER_TEST_DATABASE_URL` for the broker, most Postgres-backed tests skip, and `go test` still prints `ok`.
  `scripts/database-skips.sh` fails a run on any skip.

- Open a copied bucket in tests with `bus.EnsureKeyValue` on a connection from `internal/bus/bustest`.
  See [Envoy's copied-bucket rules](ARCHITECTURE.md#invariants) and the [bucket command guide](infra/docs/buckets.md) for creation and recovery.

- See [The Dispatch server](ARCHITECTURE.md#the-dispatch-server) for listener reads, event locks and credential-bearing responses.
