# envoy-infra

The Go module `github.com/sjawhar/envoy/infra`, whose Pulumi components deploy Envoy.
`packages/envoy/ARCHITECTURE.md`, "The infrastructure module", holds what the module holds and the packages it may import.
Operators read `README.md`, which also has the commands and the tests; `docs/nats-hub.md` says how the NATS hubs run.

## Rules

- The module is in the root `go.work` with `packages/daemon`, `packages/envoy` and `tools`, which resolves one version of each dependency for every module, the versions Bazel builds and tests at.
  Work on it from the repository root, or from `packages/envoy/infra`, which reads the same `go.work`; a `go.work` of the module's own would give go a version selection that Bazel cannot follow.

- `frontdoor-tailscale/servetest` is a Go module of its own, outside `go.work`, on Tailscale's newer Go, and only the front-door image's build runs it (`frontdoor-tailscale/frontdoor-tailscale.Dockerfile`).
  Do not add it to `go.work`: its `tailscale.com` requirement would move the versions every workspace module builds with.

- Change dependencies in this module's `go.mod` and `go.sum`, then run `go work sync` at the repository root and commit what it writes: CI refuses a `go.mod` that does not hold the workspace's versions (`.github/scripts/check-go-work-sum.sh`).
  Pulumi shares those versions with the Legion daemon, the Envoy binaries and `tools`: a Pulumi upgrade that needs a newer version of a shared dependency moves theirs too, and a newer version one of them needs moves Pulumi's.

- Each Envoy package `core` imports makes every edit to that package cut a plugin release, so `core` copies small listener rules rather than import them.
  `core` imports `natslayout` and its verifier all the same, since a layout ships at the envoy-infra pin that applies it: the verifier brings `nats-server/v2/server` (`SubjectMatchesFilter`, `NewSubjectTransformStrict`) into the plugin and `envoy-infra` alone, and `natslayout` brings `listenerwire/native` into the plugin's build.
  `core` also imports nats-server's `conf`, to parse the one input of the deny digest, which holds each static user's name and nonempty deny set alone.
  `natsgrant` imports no `nats-server/v2/server`: its `SubjectsOverlap` delegates to `bus.SubjectsOverlap`, and the layout's check of catch-up's rows uses `bus.SubjectContains`, both of the module's one token rule and each held equal to the server's relation by a test, so no production client links the server.

- `downloadURL` in `provider/provider.go` and the archive names `release-envoy-infra.yaml` publishes must agree: changing either breaks every install.

- Change the watchdog's create and delete texts, the hub's cloud-config text and the permission sets in `core/permissions.go` only with their goldens in `testdata/`:
  a change reruns create on every host, or replaces every VM hub and rewrites every clustered hub's `auth.conf`.

## Writing a component

- Resolve the inputs in a pure function first (`host.resolveListener`, `gcp.newSettings`), then call `providers.Require` for each provider package the component creates resources with, and only then register anything.
  No child falls back to a default provider.

- A field of a plain Go type takes only a value the consumer's program knows when it runs.
  A value from another resource needs a `pulumi.*Input` field and a Construct test.

- Every refusal is a `core.InputError` naming the input.
  A value holding an nkey seed is refused where it enters (`bus.HoldsSeed`, `core.SeedRefusal`), naming its path, never its value;
  a new plain string input of `gcp:NatsHub` or `gcp:Dispatch` joins `seededInput` or `dispatchSeededInput` in `gcp/`, with a test row.

- Every input holding a secret carries `provider:"secret"`.

- An object input type needs an `Annotate` that sets its token, or consumers see `WatchdogArgsArgs`.

- Set a component's output fields after `RegisterComponentResource`, which replaces them.

- The calls a `seed` store mode makes are the grant an operator gives: a change to them changes "The calls each mode makes" in `README.md` in the same commit.
