# envoy-infra

The Go module `github.com/sjawhar/envoy/infra`, whose Pulumi components deploy Envoy.
Read [ARCHITECTURE.md](ARCHITECTURE.md) for the module's boundaries, dependency rules and component contracts.
Operators read [README.md](README.md), and [docs/nats-hub.md](docs/nats-hub.md) for how the NATS hubs run.

## Rules

- Always plan a change for both clouds, Google and Amazon.

- Work from the repository root or `packages/envoy/infra` using the root `go.work`.

- Change dependencies in this module's `go.mod` and `go.sum`, then run `go work sync` at the repository root and commit what it writes.
  Check changes to shared versions in the other workspace modules too.

- If a change affects a file `aws-provider/build.sh identity` reads or the Pulumi AWS SDK version in `go.mod`, give it a new version in `aws-provider/pins.json`.

- Change the watchdog's create and delete texts, the hub's cloud-config text and the permission sets in `core/permissions.go` only with their goldens in `testdata/`:
  a change reruns create on every host, or replaces every VM hub and rewrites every clustered hub's `auth.conf`.

## Writing a component

- Add a Construct test for a new input that takes another resource's output.

- Add a new plain string input of `gcp:NatsHub` or `gcp:Dispatch` to `seededInput` or `dispatchSeededInput` in `gcp/`, with a test row.

- An object input type needs an `Annotate` that sets its token, or consumers see `WatchdogArgsArgs`.

- Set a component's output fields after `RegisterComponentResource`, which replaces them.

- When changing the calls a `seed` store mode makes, update [The calls each mode makes](docs/nats-seeds.md#the-calls-each-mode-makes) in the same commit.
