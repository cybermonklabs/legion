# Notes for the dispatch-memory targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from dispatch-memory.
A value's own arithmetic stays beside the value.

## The real-process memory tests, and why they are a job of their own

The real-process memory tests (packages/envoy/cmd/dispatch/memory_test.go, LEGION-481): each
row starts a Dispatch server, drives it over HTTP and the document websocket and reads its
resident memory from /proc, and together they run past go test's default ten-minute deadline,
which took envoy-go red at 600 s (run 37116639565). They build only under the `memory` tag,
which the configuration sets with `--config=memory`, so envoy-go's unit run leaves them out and
this job runs them with a deadline of its own (`--test_timeout`). It runs only the tests the tag
adds: the tagged build of the package's test target holds its untagged tests too, which
envoy-go's unit has run already, so the configuration's `tag` (arm64-memory in
.github/ci/configurations.json) makes `bazel-shards plan` give it a --test_filter of the names
the tag adds, read off the source when the plan runs (taggedFilter,
tools/bazelci/cmd/bazel-shards/tagged.go). The plan fails where the tag adds no test, so no run
takes an empty filter, which would run every test.

The same configuration runs the CI store's memory test the same way, under the same tag and with
its names in the same filter. The test, in packages/envoy/internal/cistore/heap_bound_test.go,
fills a CI bucket of 53,232 and then 106,464 records of 116 check runs each, 3.3 GB on disk, on a
NATS server it runs in a child process, and reads the store's live heap and the test process's
resident memory at each count. Its bucket would hold up envoy-go's unit leg, which runs the
package's untagged tests in about 25 s, for minutes; its fill fits this job's runner,
ubuntu-24.04-arm, with 4 CPUs, 16 GB of memory and 14 GB of disk for a public repository, whose
Dispatch tests have ended by then.
