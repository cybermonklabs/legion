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
// A rollout waits for its successor's /readyz, its first leased slot, and full slot coverage.
// It stops the old replica only after every slot transition throughout a full overlap second
// preserves all 72 slots and the extra holder. Up to 24 candidate windows are allowed because
// releases can follow the first acquisition and need another 20-second take round to settle.
// Each report retains that limit, every candidate, and each deficient state with its missing-slot
// count. The twenty-fourth deficient candidate fails without stopping the predecessor.
// Configured seconds bound offered arrivals only; rollout measurements continue until a full
// second after the actual final replacement, recording each second even when it has no arrivals.
//
// TEST_UNDECLARED_OUTPUTS_DIR receives one JSON report per run. Every offered instant contributes
// to its request's latency even if scheduling or the service is slow. Unavailable wire answers
// remain in the p99 and receipt populations. Reasons come from each service's own metrics, not
// from an invented wire field. Per-second service admission counters and exact slot transitions
// stay separate from successful-page counts. Each CPU sample belongs to one member process.
//
// The load program shares its process, its memory limit and its garbage collector with every
// replica, so a load holds no complete run in memory. As soon as a request, page, guard or leader
// read is complete, its row goes to one goroutine, which writes it to a file in the test's
// temporary directory. The checks and the report read those rows back one at a time: requests and
// leader reads in the order in which they ended, pages and guards in the order in which they began.
// Each request's latency and each second's counts stay in memory, so every p95 and p99 is exact. A
// page or a guard is complete once the service cancels the context it ran under. One whose context
// ended at its deadline, or while its replica stopped, may still have a pass or a read on the way,
// so it stays in memory until the measured window ends. A row that cannot be written or read back
// fails the run.
//
// Only that goroutine encodes and writes rows, and it holds no lock that a replica takes while it
// does. A slow disk therefore makes the rows that wait in memory grow, and delays no replica. The
// report's recorder holds the longest that this list was, and the longest time that a replica's
// call spent in the recorder in each measured second (Recorder).
//
// The report's process_runtime holds the garbage collections and the scheduler's delays of that
// shared process for each measured second. It names no exact longest delay, and no time for a
// collection's concurrent phase, because the runtime publishes neither (RunnableWaits, Collection).
//
// The report's answering_stacks counts the reconnects of the replicas' answering connections. When
// the read loop of one still stands 200 ms after the change to RECONNECTING, the load stops its
// process, reads the stack of every goroutine and writes them to a file beside the report, at most
// 10 times in a run. The report names the replica and the time of each file, and counts the ones it
// missed (AnsweringStacks). No check reads it.
//
// Full workloads run with go test -tags catchupload through legion/remote-test/legion-remote-test.sh
// in builds Jobs, never through a wildcard test invocation. The full follows fixture keeps N=10,000
// and 10N; 2 GiB of /dev/shm is a provisional capacity request, not a measured requirement.
// Reports hold per-member store bytes at every measurement edge so a setup sample can size the
// final Job.
// The 32 MiB preflight store-room request is also provisional, not a sampled fit guarantee;
// each artifact states that basis beside the requested bytes.
package loadrun
