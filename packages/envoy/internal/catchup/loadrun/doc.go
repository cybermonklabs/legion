//go:build catchupload

// Package loadrun runs catch-up's load workloads against three module-built NATS member
// processes on /dev/shm and real in-process catch-up replicas. Each consuming test binary must
// declare TestCatchupMemberProcess and dispatch it to testnats.ServeCatchupMemberProcess only
// when testnats.IsCatchupMemberProcess reports true. StartProcess selects only that named test.
//
// A small stored-read run is:
//
//	go -C packages/envoy test -tags catchupload -count=1 -timeout 10m -run '^TestCatchupLoadThreeReplicas$' ./internal/catchup/loadrun -args -catchupload.rate=120 -catchupload.seconds=30 -catchupload.contexts=128
//
// Full runs retain 21,450 session contexts, the 800/s admission shares, and their own offered
// rates. The mixed workload publishes 300 sources/s, the rounded ten-times measured peak of
// 29.96 stored publishes/s; it does not derive producer demand from stored-read offers.
// A rollout waits for its successor's /readyz, its first leased slot, and full slot coverage,
// records a full second with the extra holder, then stops the old replica. Configured seconds
// bound offered arrivals only; rollout measurements continue until a full second after the
// actual final replacement, recording each intervening second even when it has no arrivals.
//
// TEST_UNDECLARED_OUTPUTS_DIR receives one JSON report per run. Every offered instant contributes
// to its request's latency even if scheduling or the service is slow. Unavailable wire answers
// remain in the p99 and receipt populations. Reasons come from each service's own metrics, not
// from an invented wire field. Per-second service admission counters and exact slot transitions
// stay separate from successful-page counts. Each CPU sample belongs to one member process.
//
// The named manual Bazel target is //packages/envoy/internal/catchup/loadrun:loadrun_test, tagged
// catchupload. Full workloads run through legion/remote-test/legion-remote-test.sh in builds Jobs,
// never through a wildcard test invocation. The full follows fixture keeps N=10,000 and 10N;
// 2 GiB of /dev/shm is a provisional capacity request, not a measured requirement. Reports hold
// per-member store bytes at every measurement edge so a setup sample can size the final Job.
// The 32 MiB preflight store-room request is also provisional, not a sampled fit guarantee;
// each artifact states that basis beside the requested bytes.
package loadrun
