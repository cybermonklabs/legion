# Notes for the broker-multiprocess targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from broker-multiprocess.
A value's own arithmetic stays beside the value.

## The secrets broker's two-process tests

The two-process tests of the secrets broker (packages/envoy/cmd/cipherd/multiprocess_test.go,
INFRA-236): each row starts real cmd/cipherd binaries against one Postgres - which is what the
broker's Deployment runs once it carries more than one replica - and drives them over real
HTTP and their own logs. They race one refresh token and one device code against both
processes, migrate one empty database with both at once, prove a retag read by one process is
enforced by the other through the reread fan-out, and signal a process to watch it fail
readiness while it serves a request out past the old shutdown budget.

They build only under the `multiprocess` tag, so envoy-go's unit run leaves them out, and
they could not run there in any case: that step runs under go test's default ten-minute
package deadline, which the memory tests already took red at 600 s (run 37116639565), and the
rows here wait out a migration race, a ten-second fan-out window and a twelve-second drain,
tens of seconds each. A job of their own rather than a step in dispatch-multiprocess, whose
Postgres service and shape this copies, so that each runs only on what it reads: the broker's
closure (broker_multiprocess) shares little with the Dispatch server's
(dispatch_multiprocess). They need no NATS and no test-container pull - the broker starts
nothing in a container - so neither step is here. The step runs only the tests the tag adds:
`-tags multiprocess ./cmd/cipherd` would run the package's untagged tests a second time,
envoy-go's unit step having run them already, so the configuration's `tag`
(arm64-multiprocess-cipherd) makes `bazel-shards plan` give it a --test_filter of the names the
tag adds, read off the source when the plan runs (taggedFilter). The plan fails where the tag
adds no test, so no run takes an empty filter, which would run every test.
