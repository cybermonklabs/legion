# Notes for the listener-server-change job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `listener-server-change` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## listener_server_change: The server-change soak (listener-server-change): `go

The server-change soak (listener-server-change): `go test -tags serverchange
./cmd/listener`. The listener's own packages, and what its test binary compiles
beyond them - the in-process NATS and Postgres helpers, the builder of the binary it
starts, and the Dispatch packages cmd/listener's tests drive. A dependency's own
testdata is no input of this job: the tests that read it are that package's, and
this job runs cmd/listener's alone.

## listener_server_change: What cmd/listener's test binary compiles that `go list

What cmd/listener's test binary compiles that `go list -deps ./cmd/listener` does
not, so listener_command, which is that build closure, leaves them to the jobs
that run the tests: the chat client and the router.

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
the serverchange tag adds, since envoy-go-race runs the package's untagged tests already
(envoy-go's unit legs leave cmd/listener out, `.github/ci-gates/envoy-go-race.py#LEG_ENTRIES` putting it in race legs 1 and
2 for the lane to run under the detector): the
-run comes from .github/scripts/go-tagged-tests.sh, which reads the names off the source at
run time, so a second serverchange test added later runs here instead of being left out of a
hand-written list. The assignment is a line of its own: under bash -e it carries the script's
exit status, so an empty or refused list fails the step instead of running -run "", which
matches every test. The cluster runs in the test process (internal/testnats), so the job needs
no container runtime and no database.

