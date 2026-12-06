# Notes for the dispatch-multiprocess job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `dispatch-multiprocess` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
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
tests a second time, envoy-go's unit step having run them already, so the -run comes from
.github/scripts/go-tagged-tests.sh, which reads the names off the source at run time. The
assignment is a line of its own: under bash -e it carries the script's exit status, so an
empty or refused list fails the step instead of running -run "", which matches every test.
The rows run beside each other, up to the package's eight process slots at once
(cmd/dispatch/process_slots_test.go): run one after another they took 13 minutes, nearly all
of it waiting, with the runner's four cores 91% idle.

