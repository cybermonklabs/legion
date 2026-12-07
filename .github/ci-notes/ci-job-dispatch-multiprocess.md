# Notes for the dispatch-multiprocess targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from dispatch-multiprocess.
A value's own arithmetic stays beside the value.

## The Dispatch server's two-process tests

The two-process tests (packages/envoy/cmd/dispatch/multiprocess_test.go, INFRA-66): each row
starts two real envoy-dispatch processes against one Postgres and one NATS - which is what
production runs - and drives them over HTTP, their own logs and NATS's own consumer and
stream reads. They build only under the `multiprocess` tag, so envoy-go's unit run leaves
them out, and they are a job of their own for the reason dispatch-memory is: envoy-go's unit
step runs under go test's default ten-minute package deadline, which the memory tests
already took red at 600 s (run 37116639565), and one row here waits out a durable hand-over
or a maintenance loop's tick, tens of seconds each. Each row's NATS runs in its own test
process (internal/testnats), so the job needs no container runtime of its own. It runs only
the tests the tag adds: `-tags multiprocess ./cmd/dispatch` would run the package's untagged
tests a second time, envoy-go's unit step having run them already, so the configuration's `tag`
(arm64-multiprocess-dispatch) makes `bazel-shards plan` give it a --test_filter of the names the
tag adds, read off the source when the plan runs (taggedFilter). The plan fails where the tag
adds no test, so no run takes an empty filter, which would run every test.
The rows run beside each other, up to the package's eight process slots at once
(cmd/dispatch/process_slots_test.go): run one after another they took 13 minutes, nearly all
of it waiting, with the runner's four cores 91% idle.
