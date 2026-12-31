# envoy-infra

The Pulumi components that deploy Envoy, and the `envoy-infra` command.
Read [ARCHITECTURE.md](ARCHITECTURE.md) for their boundaries, dependency rules and component contracts.
Operators read [README.md](README.md), and [docs/nats-hub.md](docs/nats-hub.md) for how the NATS hubs run.

## Rules

- Always plan a change for both clouds, Google and Amazon.

- Change dependencies in the root `go.mod`, then run `go mod tidy` at the repository root and commit what it writes.
  The daemon, the Envoy servers and `tools` build with the same versions, so check them too.

- If a change affects a file `aws-provider/build.sh identity` reads or the Pulumi AWS SDK version in the root `go.mod`, give it a new version in `aws-provider/pins.json`.

- Change the watchdog's create and delete texts, the hub's cloud-config text and the permission sets in `core/permissions.go` only with their goldens in `testdata/`:
  a change reruns create on every host, or replaces every VM hub and rewrites every clustered hub's `auth.conf`.

## Writing a component

- Add a Construct test for a new input that takes another resource's output.

- Add a new plain string input of `gcp:NatsHub` or `gcp:Dispatch` to `seededInput` or `dispatchSeededInput` in `gcp/`, with a test row.

- An object input type needs an `Annotate` that sets its token, or consumers see `WatchdogArgsArgs`.

- Set a component's output fields after `RegisterComponentResource`, which replaces them.

- When changing the calls a `seed` store mode makes, update [The calls each mode makes](docs/nats-seeds.md#the-calls-each-mode-makes) in the same commit.
