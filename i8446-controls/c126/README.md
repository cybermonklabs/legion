# C-126, form B (INFRA-8446 decisions 14939bff and f789dcd7; INFRA-7852 005c8417), work in progress

Not run yet: the first runs were stopped by a pod replacement round before the base compiled.

- `forcing.patch`: one diff of `packages/envoy/cmd/listener/stream_replicas_test.go`, applied with the same bytes to `cd97440ff9a2` (base) and `cca23618b302` (head). It adds no test file. For the drift `no duplicate window` only, it creates the stream with two members' first vote requests held (`testnats.VoteRequest`) in place of `cluster.CreateStream` and the settle read, so the stream's first leader election waits 45 s while the start runs; it logs the start's return time after the hold began.
- `base/` and `head/`: the file as each arm runs it.
- The run, from each arm's `packages/envoy`: `bash scripts/forced-order.sh -norace -tests TestAListenerStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream/no_duplicate_window ./cmd/listener` (`-tags odatrace -trimpath`, no `-race`, on the hooked nats-server, as `hooked_binaries.bzl` builds `forced_order_linked_test`'s binaries).
- Wanted: base fails in `no_duplicate_window` at `stream_replicas_test.go:37` with `the start's hang guard passed after 36s: context deadline exceeded`; head passes, its start returning once the held election ends.
