# Notes for the dispatch-memory job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `dispatch-memory` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## dispatch_memory: `go test -tags memory ./cmd/dispatch`. memory_profile_test.go

`go test -tags memory ./cmd/dispatch`.
`packages/envoy/cmd/dispatch/memory_profile_test.go#TestProfileTheColdEditOfTheHeaviestDocuments` reads three guides only
when DISPATCH_EDIT_PROFILE_OUT is set, which CI never sets, so they are
not here. `packages/envoy/cmd/dispatch/nats_unreachable_test.go#testnats.Start`, which carries no tag, starts the
in-process NATS.

## The real-process memory tests, and why they are a job of their own

The real-process memory tests (packages/envoy/cmd/dispatch/memory_test.go, LEGION-481): each
row starts a Dispatch server, drives it over HTTP and the document websocket and reads its
resident memory from /proc, and together they run past go test's default ten-minute deadline,
which took envoy-go red at 600 s (run 37116639565). They build only under the `memory` tag, so
envoy-go's unit run leaves them out and this job runs them with a deadline of its own. It runs
only the tests the tag adds: `-tags memory ./cmd/dispatch` would run the package's untagged
tests a second time, envoy-go's unit step having run them already, so the -run comes from
.github/scripts/go-tagged-tests.sh, which reads the names off the source at run time. The
assignment is a line of its own: under bash -e it carries the script's exit status, so an
empty or refused list fails the step instead of running -run "", which matches every test.

The job's second step runs the CI store's memory test the same way, under the same tag and with
its -run from the same script. The test, in packages/envoy/internal/cistore/heap_bound_test.go,
fills a CI bucket of 53,232 and then 106,464 records of 116 check runs each, 3.3 GB on disk, on a
NATS server it runs in a process of its own, and reads the store's live heap and the test
process's resident memory at each count. Its bucket would hold up envoy-go's unit leg, which runs
the package's untagged tests in about 25 s, for minutes; its fill fits this job's runner,
ubuntu-24.04-arm, with 4 CPUs, 16 GB of memory and 14 GB of disk for a public repository, whose
Dispatch tests have ended by then.

