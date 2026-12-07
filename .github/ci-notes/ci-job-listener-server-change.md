# Notes for the listener-server-change targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from listener-server-change.
A value's own arithmetic stays beside the value.

## The server-change soak

The server-change soak (packages/envoy/cmd/listener/server_change_test.go, INFRA-547): it
drives two real envoy-listener binaries over a three-server NATS cluster, with a session
stand-in moved between the servers by lame-duck shutdowns and forced kills and three senders
publishing through the listener, and holds every message to reaching its session or failing
its sender. It builds only under the `serverchange` tag, so no untagged run of the package
builds it, and it is a job of its own because it is slow and serial: it sends for at least a
minute and waits out each server's restart and the JetStream catch-up after it, which, beside
the listener's other tests, would hold up the job that runs them - envoy-go-race, which runs
cmd/listener under the race detector, where it would be slower still. It runs only the tests
the serverchange tag adds, since `envoy-go-race` runs the package's untagged tests already
(`envoy-go/legs` subtracts `cmd/listener` so the race lane runs it under the detector): its
configuration's `tag` (arm64-serverchange) makes `bazel-shards plan` give it a --test_filter of
the names the tag adds, read off the source when the plan runs (taggedFilter), so a second
serverchange test added later runs here instead of being left out of a hand-written list. The
plan fails where the tag adds no test, so no run takes an empty filter, which would run every
test. The cluster runs in the test process (internal/testnats), so the job needs
no container runtime and no database.
