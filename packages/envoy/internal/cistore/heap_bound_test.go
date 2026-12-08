//go:build memory

package cistore

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The bounds the listener's CI store keeps its memory to as its bucket grows, set from a
// deployment's bucket of 53,232 records and 828,634,651 stored bytes.
const (
	// heapRecords is that bucket's count; the test reads at it and at twice it.
	heapRecords = 53_232
	// todaysMeanBytes is that bucket's stored bytes over its records, rounded up: a fill whose
	// records store less is smaller than today's records, and reads nothing the bound is about.
	todaysMeanBytes = 15_567
	// heapLine is the most live heap the store may hold at either count: a quarter of the
	// listener's GOMEMLIMIT of 2,560 MiB, so the heap Go's default pacing lets it reach, twice the
	// live heap, stays half of that limit.
	heapLine = 640 << 20
	// heapGrowthLine is the most the live heap may grow from one count to the other: 1.2 KiB for
	// each record added, against 15.6 KB stored, so a store that keeps each record's body in the
	// heap crosses it.
	heapGrowthLine = 64 << 20
	// residentLine is the most resident memory the process may hold at either count: the heap line
	// and 384 MiB, the memory outside Go's count the listener's limit allows.
	residentLine = 1024 << 20
	// residentGrowthLine is the most the resident memory may grow between the counts: 2.5 KiB for
	// each record added, so a store that keeps a sixth of the records' bytes anywhere in the
	// process, in the heap or outside it, crosses it.
	residentGrowthLine = 128 << 20
)

// The shape of each record: a pull request head of a deployment's repository with 116 check runs,
// whose names hold 18.5 characters on average and whose job links hold 85, and 6 suites.
const (
	heapChecks = 116
	heapSuites = 6
	// heapOwner and each of heapRepos are 11 and 13 characters, so a job link is 85.
	heapOwner = "example-org"
	// heapLegacyHeldGauge is the gauge the summary loop sets, at the end of each pass, to the count
	// of a head-gated listener's records it holds back (StartSummaryLoop). The first record of
	// each fill is one, so the gauge reading the number of fills is a pass over both fills.
	heapLegacyHeldGauge = "cistore_heap_legacy_records_held"
)

var heapRepos = [...]string{"service-alpha", "service-delta", "service-gamma"}

// heapServerEnv tells the binary run again as a child to be the test's NATS server
// (TestTheCIStoreHeapServer): the server, and the records it fills its bucket with, run in a
// process of their own, so the parent's resident memory is the listener's code alone.
const heapServerEnv = "CISTORE_HEAP_SERVER"

const heapServerLine = "cistore-heap-server "

// heapFillWindow is how many records the child publishes before it waits for every one of them to
// be acknowledged, and the most async publishes its JetStream context lets be in flight
// (PublishAsyncMaxPending). nats.go makes a publish past that limit wait 200 ms for an
// acknowledgement and then fails it ("stalled with too many outstanding async published messages",
// nats.go v1.55.0 js.go:1095-1100), which a server busy storing gigabytes can take that long to
// send. Draining each window keeps the pending count at the limit or under it, so no publish of the
// fill ever reaches that wait. heapFillWait bounds the whole fill, every window's drain included.
const (
	heapFillWindow = 256
	heapFillWait   = 20 * time.Minute
)

// The listener's CI store holds its live heap and its resident memory under their lines at a
// bucket of today's 53,232 records of today's shape and at twice that, and neither grows with the
// records by more than its growth line. At each count the store is opened as the listener opens
// it (Open with its replicas and its seven-day TTL), its cache read whole, and the summary
// loop run over it until a pass has looked at every record; then two collections and
// debug.FreeOSMemory, and only then the reads: runtime.MemStats.HeapAlloc and VmRSS of
// /proc/self/status. The bucket is on a NATS server in another process, which also fills it, so
// nothing but the store and the loop is in this process's memory. A bucket short of the count, or
// of today's bytes per record, reads nothing the bound is about, and the test fails it as UNKNOWN.
func TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles(t *testing.T) {
	server := startHeapServer(t)
	first := measureHeapStore(t, server, heapRecords)
	second := measureHeapStore(t, server, 2*heapRecords)
	t.Logf("records %d -> %d: live heap %s -> %s (growth %s), resident %s -> %s (growth %s)",
		first.records, second.records, mib(first.heap), mib(second.heap), mib(second.heap-first.heap),
		mib(first.resident), mib(second.resident), mib(second.resident-first.resident))
	for _, read := range []heapRead{first, second} {
		if read.heap > heapLine {
			t.Errorf("at %d records the live heap is %s, over the line of %s", read.records, mib(read.heap), mib(heapLine))
		}
		if read.resident > residentLine {
			t.Errorf("at %d records the resident memory is %s, over the line of %s", read.records, mib(read.resident), mib(residentLine))
		}
	}
	if growth := second.heap - first.heap; growth > heapGrowthLine {
		t.Errorf("the live heap grew %s from %d to %d records, over the line of %s", mib(growth), first.records, second.records, mib(heapGrowthLine))
	}
	if growth := second.resident - first.resident; growth > residentGrowthLine {
		t.Errorf("the resident memory grew %s from %d to %d records, over the line of %s", mib(growth), first.records, second.records, mib(residentGrowthLine))
	}
}

// A completed CI-store read leaves one retained barrier, not one more application record.
// Compare bytes with another child that receives the same fills but never opens a store.
func TestTheCIHeapFillCountsApplicationRecordsAcrossACompletedRead(t *testing.T) {
	reference := startHeapServer(t)
	reference.fill(t, 3)
	referenceFill := reference.fill(t, 6)
	_, referenceJS := heapTestConnection(t, reference)
	referenceInfo := heapBucketInfo(t, referenceJS)
	if referenceInfo.State.Msgs != 6 || referenceFill.values != 6 || uint64(referenceFill.bytes) != referenceInfo.State.Bytes {
		t.Fatalf("the watcher-free reference reports %+v for native state %+v, want six application records", referenceFill, referenceInfo.State)
	}
	if _, err := referenceJS.GetLastMsg("KV_"+bus.CIStateBucket, "$KV."+bus.CIStateBucket+"."+bus.BarrierKey); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the watcher-free reference's reserved subject: %v, want no marker", err)
	}

	server := startHeapServer(t)
	server.fill(t, 3)
	conn, js := heapTestConnection(t, server)
	barrier := completeHeapRead(t, conn, js)
	fill := server.fill(t, 6)
	info := heapBucketInfo(t, js)
	retained, err := js.GetLastMsg("KV_"+bus.CIStateBucket, barrier.Subject)
	if err != nil || retained == nil || retained.Sequence != barrier.Sequence {
		t.Fatalf("the completed read's barrier was not retained: %+v, %v; want sequence %d", retained, err, barrier.Sequence)
	}
	if info.State.Msgs != 7 {
		t.Fatalf("the marker-bearing bucket holds %d native messages, want six application records and one retained marker", info.State.Msgs)
	}
	t.Logf("native marker-bearing messages=%d bytes=%d; watcher-free reference messages=%d bytes=%d; report=%+v",
		info.State.Msgs, info.State.Bytes, referenceInfo.State.Msgs, referenceInfo.State.Bytes, fill)
	if fill.values != 6 {
		t.Errorf("the completed-read fill reports %d application records, want 6 (native messages %d)", fill.values, info.State.Msgs)
	}
	if uint64(fill.bytes) != referenceInfo.State.Bytes {
		t.Errorf("the completed-read fill reports %d application bytes, want the independent watcher-free child's %d (native bytes %d)",
			fill.bytes, referenceInfo.State.Bytes, info.State.Bytes)
	}

	for _, row := range []struct {
		name      string
		operation string
		reserved  bool
	}{
		{name: "extra ordinary PUT"},
		{name: "extra ordinary DEL", operation: "DEL"},
		{name: "extra ordinary PURGE", operation: "PURGE"},
		{name: "malformed reserved marker", operation: "DEL", reserved: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := startHeapServer(t)
			server.fill(t, 3)
			conn, js := heapTestConnection(t, server)
			barrier := completeHeapRead(t, conn, js)
			key := "extra-application-record"
			if row.reserved {
				key = bus.BarrierKey
			}
			msg := natsgo.NewMsg("$KV." + bus.CIStateBucket + "." + key)
			if row.operation != "" {
				msg.Header.Set("KV-Operation", row.operation)
			}
			if row.operation == "" || row.reserved {
				msg.Data = []byte("not a read barrier")
			}
			ack, err := js.PublishMsg(msg, natsgo.ExpectStream("KV_"+bus.CIStateBucket))
			if err != nil {
				t.Fatalf("store %s: %v", row.name, err)
			}
			stored, err := js.GetLastMsg("KV_"+bus.CIStateBucket, msg.Subject)
			if err != nil || stored == nil || stored.Sequence != ack.Sequence || stored.Header.Get("KV-Operation") != row.operation || string(stored.Data) != string(msg.Data) {
				t.Fatalf("the planted record was not stored: %+v, %v; publish acknowledgment %+v", stored, err, ack)
			}
			fill, reportErr := server.tryFill(t, 6)
			info := heapBucketInfo(t, js)
			wantRaw := uint64(8)
			if row.reserved {
				// History 1 replaces the valid barrier; there are not two reserved records.
				wantRaw = 7
			} else {
				retained, err := js.GetLastMsg("KV_"+bus.CIStateBucket, barrier.Subject)
				if err != nil || retained == nil || retained.Sequence != barrier.Sequence {
					t.Fatalf("the ordinary record replaced the read's barrier: %+v, %v", retained, err)
				}
			}
			if info.Config.MaxMsgsPerSubject != 1 || info.State.Msgs != wantRaw {
				t.Fatalf("the plant's native state is %+v with history %d, want %d messages under History 1", info.State, info.Config.MaxMsgsPerSubject, wantRaw)
			}
			if reportErr != nil {
				if !strings.HasPrefix(reportErr.Error(), "error invalid fixture: ") {
					t.Fatalf("unexpected child error: %v", reportErr)
				}
				t.Logf("native messages=%d bytes=%d; rejected: %v", info.State.Msgs, info.State.Bytes, reportErr)
				return
			}
			if row.reserved {
				t.Errorf("%s was not refused as an invalid fixture: report %+v, native state %+v", row.name, fill, info.State)
			} else if fill.values == 6 {
				t.Errorf("%s was accepted as six application records: report %+v, native state %+v", row.name, fill, info.State)
			}
			t.Logf("native messages=%d bytes=%d; report=%+v", info.State.Msgs, info.State.Bytes, fill)
		})
	}
}

func heapTestConnection(t *testing.T, server *heapServer) (*natsgo.Conn, natsgo.JetStreamContext) {
	t.Helper()
	conn, err := natsgo.Connect(server.url, natsgo.Name(t.Name()), natsgo.Timeout(10*time.Second))
	if err != nil {
		t.Fatalf("connect to the server child: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("the server child's JetStream: %v", err)
	}
	return conn, js
}

func heapBucketInfo(t *testing.T, js natsgo.JetStreamContext) *natsgo.StreamInfo {
	t.Helper()
	info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		t.Fatalf("read the CI bucket's native state: %v", err)
	}
	return info
}

func completeHeapRead(t *testing.T, conn *natsgo.Conn, js natsgo.JetStreamContext) *natsgo.RawStreamMsg {
	t.Helper()
	logs := &logtest.Buffer{}
	ctx := testwait.Context(t)
	store, err := Open(ctx, conn, logging.NewWithWriter("cistore-heap-count", logs),
		WithReplicas(1), WithTTL(7*24*time.Hour))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(store.StopWatch)
	if err := store.watcher.WaitFollowing(ctx); err != nil {
		t.Fatalf("the real CI-store read did not reach Following: %v; its log:\n%s", err, logs.String())
	}
	if !store.watcher.Following() || warmUpEntries(t, logs) != 3 || logs.Lines("evicted malformed value") != "" {
		t.Fatalf("the real CI-store read did not complete with three valid application records; its log:\n%s", logs.String())
	}
	subject := "$KV." + bus.CIStateBucket + "." + bus.BarrierKey
	marker, err := js.GetLastMsg("KV_"+bus.CIStateBucket, subject)
	if err != nil || marker == nil {
		t.Fatalf("read the completed read's stored barrier: %v", err)
	}
	info := heapBucketInfo(t, js)
	if marker.Subject != subject || marker.Header.Get("KV-Operation") != "DEL" || len(marker.Data) != 0 ||
		marker.Header.Get(natsgo.ExpectedStreamHdr) != info.Config.Name || marker.Sequence != info.State.LastSeq || info.State.Msgs != 4 {
		t.Fatalf("the completed read's last message is not its canonical retained barrier: %+v; native state %+v", marker, info.State)
	}
	t.Logf("completed real read: Following=true, application records=3, native messages=%d bytes=%d, barrier sequence=%d subject=%s headers=%v payload bytes=%d",
		info.State.Msgs, info.State.Bytes, marker.Sequence, marker.Subject, marker.Header, len(marker.Data))
	store.EndWatch(ctx)
	if logs.Lines("cistore watcher ended") == "" {
		t.Fatalf("EndWatch did not finish; its log:\n%s", logs.String())
	}
	return marker
}

type heapRead struct {
	records, stored  int64
	heap, resident   int64
	collectionsAfter uint32
}

func measureHeapStore(t *testing.T, server *heapServer, records int64) heapRead {
	t.Helper()
	fill := server.fill(t, records)
	if fill.values != records {
		t.Fatalf("UNKNOWN: the bucket holds %d records, not the %d this count reads", fill.values, records)
	}
	if fill.bytes < records*todaysMeanBytes {
		t.Fatalf("UNKNOWN: the bucket's %d records store %d bytes, under today's %d bytes a record", fill.values, fill.bytes, todaysMeanBytes)
	}
	if fill.checks != heapChecks || fill.suites != heapSuites {
		t.Fatalf("UNKNOWN: the records hold %d check runs and %d suites, not today's %d and %d", fill.checks, fill.suites, heapChecks, heapSuites)
	}
	t.Logf("filled %d records, %d stored bytes (%s); each record %d check runs, names of %.2f characters, job links of %.2f, %d suites",
		fill.values, fill.bytes, mib(fill.bytes), fill.checks, fill.nameChars, fill.linkChars, fill.suites)

	conn, err := natsgo.Connect(server.url, natsgo.Timeout(10*time.Second), natsgo.MaxReconnects(-1))
	if err != nil {
		t.Fatalf("connect to the test NATS server: %v", err)
	}
	defer conn.Close()
	logs := &logtest.Buffer{}
	opened := time.Now()
	store, err := Open(context.Background(), conn, logging.NewWithWriter("cistore-heap", logs),
		WithReplicas(1), WithTTL(7*24*time.Hour))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	defer store.StopWatch()
	ready, cancelReady := context.WithTimeout(context.Background(), 20*time.Minute)
	err = store.WaitForCacheReady(ready)
	cancelReady()
	if err != nil {
		t.Fatalf("the CI store's cache did not read the bucket: %v; its log:\n%s", err, logs.String())
	}
	if malformed := logs.Lines("evicted malformed value"); malformed != "" {
		t.Fatalf("UNKNOWN: the store could not decode records of the fill:\n%s", malformed)
	}
	warmed := warmUpEntries(t, logs)
	if warmed != records {
		t.Fatalf("UNKNOWN: the store's read of the bucket delivered %d records, not %d", warmed, records)
	}

	loop, stopLoop := context.WithCancel(context.Background())
	defer stopLoop()
	registry := metrics.New()
	held := registry.NewGauge(heapLegacyHeldGauge, "the records of a head-gated listener the summary loop's last pass held back")
	publisher := &countingPublisher{}
	StartSummaryLoop(loop, store, publisher, 5*time.Second, time.Second, held, logging.NewWithWriter("cistore-heap", logs))
	fills := records / heapRecords
	testwait.Until(t, "a summary pass that held back the head-gated record of each fill", func() (int64, bool) {
		value := gaugeValue(t, registry)
		return value, value == fills
	})
	t.Logf("store ready and one summary pass ended %s after the open; the loop published %d settlements", time.Since(opened).Round(time.Millisecond), publisher.count.Load())

	before := collections()
	runtime.GC()
	runtime.GC()
	debug.FreeOSMemory()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	resident, residentAfter := residentRead(t)
	runtime.KeepAlive(store)
	// Each read carries the collections that came before it: the heap read its own NumGC, the
	// resident read the count taken with it. Two collections and FreeOSMemory's own come first; a
	// heap read that skipped them would count the open's garbage, and a resident read before
	// FreeOSMemory the pages Go has not given back.
	if stats.NumGC < before+3 {
		t.Fatalf("the heap read at %d records followed %d collections, not the three of two collections and debug.FreeOSMemory", records, stats.NumGC-before)
	}
	if residentAfter < before+3 {
		t.Fatalf("the resident read at %d records followed %d collections, not the three of two collections and debug.FreeOSMemory", records, residentAfter-before)
	}
	read := heapRead{records: fill.values, stored: fill.bytes, heap: int64(stats.HeapAlloc), resident: resident, collectionsAfter: stats.NumGC - before}
	t.Logf("at %d records (%d stored bytes): HeapAlloc %s (%d B), VmRSS %s (%d B), after %d collections; HeapInuse %s, HeapReleased %s, Sys %s",
		read.records, read.stored, mib(read.heap), read.heap, mib(read.resident), read.resident, read.collectionsAfter,
		mib(int64(stats.HeapInuse)), mib(int64(stats.HeapReleased)), mib(int64(stats.Sys)))

	stopLoop()
	ended, cancelEnd := context.WithTimeout(context.Background(), time.Minute)
	store.EndWatch(ended)
	cancelEnd()
	return read
}

func warmUpEntries(t *testing.T, logs *logtest.Buffer) int64 {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(logs.Lines("cistore cache warm-up")), "\n")
	for _, line := range lines {
		var warmUp struct {
			Entries int64  `json:"entries"`
			Outcome string `json:"outcome"`
		}
		if json.Unmarshal([]byte(line), &warmUp) == nil && warmUp.Outcome == "completed" {
			return warmUp.Entries
		}
	}
	t.Fatalf("UNKNOWN: the store logged no completed warm-up; its log:\n%s", logs.String())
	return 0
}

// countingPublisher counts the settlements the summary loop publishes: the fill's records are
// settled, so none is expected, and a publish changes no read.
type countingPublisher struct{ count atomic.Int64 }

func (p *countingPublisher) Publish(contracts.Envelope) error {
	p.count.Add(1)
	return nil
}

func gaugeValue(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	for _, line := range strings.Split(string(registry.Text(heapLegacyHeldGauge)), "\n") {
		if value, found := strings.CutPrefix(line, heapLegacyHeldGauge+" "); found {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read the held gauge %q: %v", line, err)
			}
			return n
		}
	}
	return -1
}

func collections() uint32 {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.NumGC
}

// residentRead is this process's VmRSS, read from /proc/self/status, and the collections Go had
// run when it was read, so a read moved before a collection says so.
func residentRead(t *testing.T) (int64, uint32) {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	gcs := collections()
	if err != nil {
		t.Fatalf("UNKNOWN: read this process's resident memory: %v", err)
	}
	for _, line := range strings.Split(string(status), "\n") {
		if value, found := strings.CutPrefix(line, "VmRSS:"); found {
			kib, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), "kB")), 10, 64)
			if err != nil {
				t.Fatalf("UNKNOWN: read VmRSS %q: %v", line, err)
			}
			return kib << 10, gcs
		}
	}
	t.Fatalf("UNKNOWN: /proc/self/status holds no VmRSS line:\n%s", status)
	return 0, 0
}

func mib(b int64) string { return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20)) }

type heapServer struct {
	url     string
	stdin   io.WriteCloser
	replies <-chan string
	output  *logtest.Buffer
}

// startHeapServer runs this test binary again as TestTheCIStoreHeapServer, in a process of its
// own, and returns once it reports its server's address. The child ends when its standard input
// closes, which the test's cleanup does, as does this process's end.
func startHeapServer(t *testing.T) *heapServer {
	t.Helper()
	timeout := "0"
	if deadline, bounded := t.Deadline(); bounded {
		timeout = time.Until(deadline).String()
	}
	child := exec.Command(os.Args[0], "-test.run=^TestTheCIStoreHeapServer$", "-test.count=1", "-test.timeout="+timeout)
	child.Env = append(os.Environ(), heapServerEnv+"=1")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatalf("the server child's input: %v", err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatalf("the server child's output: %v", err)
	}
	output := &logtest.Buffer{}
	child.Stderr = output
	if err := child.Start(); err != nil {
		t.Fatalf("start the server child: %v", err)
	}
	replies := make(chan string, 1)
	go func() {
		defer close(replies)
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			line := lines.Text()
			if reply, ours := strings.CutPrefix(line, heapServerLine); ours {
				replies <- reply
				continue
			}
			output.Write([]byte(line + "\n"))
		}
	}()
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()
	t.Cleanup(func() {
		stdin.Close()
		if err := testwait.Receive(t, "the server child to end once its input closed", exited); err != nil {
			t.Logf("the server child ended: %v; its output:\n%s", err, output.String())
		}
	})
	server := &heapServer{stdin: stdin, replies: replies, output: output}
	ready := server.reply(t, "the server child to report its address")
	var pid int
	if _, err := fmt.Sscanf(ready, "url=%s pid=%d", &server.url, &pid); err != nil {
		t.Fatalf("the server child's first line %q: %v", ready, err)
	}
	if pid == os.Getpid() || pid != child.Process.Pid {
		t.Fatalf("UNKNOWN: the NATS server runs in process %d, not in the child %d apart from this process %d", pid, child.Process.Pid, os.Getpid())
	}
	t.Logf("the NATS server runs in process %d at %s; the store runs in process %d", pid, server.url, os.Getpid())
	return server
}

type heapFill struct {
	values, bytes                         int64
	checks, suites                        int
	nameChars, linkChars                  float64
	rawValues, rawBytes, markers          int64
	markerBytes                           int64
	markerSubjectBytes, markerHeaderBytes int
}

func (s *heapServer) fill(t *testing.T, records int64) heapFill {
	t.Helper()
	fill, err := s.tryFill(t, records)
	if err != nil {
		t.Fatalf("the server child could not fill %d records: %v; its output:\n%s", records, err, s.output.String())
	}
	return fill
}

// tryFill lets the small regression inspect an expected invalid-fixture refusal.
// fill keeps every error fatal for the full memory measurement.
func (s *heapServer) tryFill(t *testing.T, records int64) (heapFill, error) {
	t.Helper()
	if _, err := fmt.Fprintf(s.stdin, "fill %d\n", records); err != nil {
		t.Fatalf("ask the server child to fill %d records: %v; its output:\n%s", records, err, s.output.String())
	}
	reply, err := s.replyResult(t, fmt.Sprintf("the server child to fill %d records", records))
	if err != nil {
		return heapFill{}, err
	}
	t.Logf("the server child's fill reply: %s", reply)
	var fill heapFill
	if _, err := fmt.Sscanf(reply, "filled values=%d bytes=%d checks=%d suites=%d name_chars=%f link_chars=%f raw_values=%d raw_bytes=%d markers=%d marker_bytes=%d marker_subject_bytes=%d marker_header_bytes=%d",
		&fill.values, &fill.bytes, &fill.checks, &fill.suites, &fill.nameChars, &fill.linkChars,
		&fill.rawValues, &fill.rawBytes, &fill.markers, &fill.markerBytes, &fill.markerSubjectBytes, &fill.markerHeaderBytes); err != nil {
		t.Fatalf("the server child's fill reply %q: %v; its output:\n%s", reply, err, s.output.String())
	}
	return fill, nil
}

// reply waits for the child's next line for the parent, and fails the test with the child's output
// when the child ends first: a reply is never empty, so an empty one is the channel's close.
func (s *heapServer) reply(t *testing.T, what string) string {
	t.Helper()
	line, err := s.replyResult(t, what)
	if err != nil {
		t.Fatalf("%s: %v; its output:\n%s", what, err, s.output.String())
	}
	return line
}

func (s *heapServer) replyResult(t *testing.T, what string) (string, error) {
	t.Helper()
	line := testwait.Receive(t, what, s.replies)
	if line == "" || strings.HasPrefix(line, "error ") {
		return "", errors.New(line)
	}
	return line, nil
}

func TestTheCIStoreHeapServer(t *testing.T) {
	if os.Getenv(heapServerEnv) == "" {
		t.Skip(heapServerEnv + " is not set: this test is the child of TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles")
	}
	if err := serveHeapBucket(os.Stdin, os.Stdout, t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

// serveHeapBucket runs a NATS server with its store in storeDir and creates the CI bucket as the
// listener's store does. Before exposing its address, it calibrates and purges one real FileStorage
// barrier. Each `fill <records>` command reports observed application totals, excluding only a
// witnessed canonical marker of that calibrated shape. It returns when in ends, with the server
// shut down.
func serveHeapBucket(in io.Reader, out io.Writer, storeDir string) error {
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host:      testport.LoopbackIP().String(),
		Port:      -1,
		JetStream: true,
		StoreDir:  storeDir,
		NoSigs:    true,
		NoLog:     true,
	})
	if err != nil {
		return fmt.Errorf("make the NATS server: %w", err)
	}
	go srv.Start()
	defer func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}()
	if !srv.ReadyForConnections(time.Minute) {
		return errors.New("the NATS server did not accept connections within a minute")
	}
	var failed atomic.Int64
	conn, err := natsgo.Connect(srv.ClientURL())
	if err != nil {
		return fmt.Errorf("connect to the NATS server: %w", err)
	}
	defer conn.Close()
	js, err := conn.JetStream(natsgo.PublishAsyncMaxPending(heapFillWindow), natsgo.PublishAsyncErrHandler(func(natsgo.JetStream, *natsgo.Msg, error) {
		failed.Add(1)
	}))
	if err != nil {
		return fmt.Errorf("the NATS server's JetStream: %w", err)
	}
	// The bucket as the listener's store makes it (Open, WithReplicas(1), WithTTL of seven
	// days), so the store's open finds it as it is.
	create, cancel := context.WithTimeout(context.Background(), time.Minute)
	kv, err := bus.EnsureKeyValue(create, conn, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: 7 * 24 * time.Hour})
	cancel()
	if err != nil {
		return fmt.Errorf("make the CI bucket: %w", err)
	}
	calibration, err := calibrateHeapMarker(conn, js, kv)
	if err != nil {
		return fmt.Errorf("invalid fixture: calibrate the FileStorage read marker: %w", err)
	}
	fmt.Fprintf(out, "%surl=%s pid=%d\n", heapServerLine, srv.ClientURL(), os.Getpid())

	filled := 0
	commands := bufio.NewScanner(in)
	for commands.Scan() {
		var target int
		if _, err := fmt.Sscanf(commands.Text(), "fill %d", &target); err != nil || target < filled {
			fmt.Fprintf(out, "%serror the command %q is no fill past %d records\n", heapServerLine, commands.Text(), filled)
			continue
		}
		var shape heapShape
		fill, cancelFill := context.WithTimeout(context.Background(), heapFillWait)
		for i := filled; i < target; i++ {
			key, value := heapRecord(i, i == filled, &shape)
			if _, err := js.PublishAsync("$KV."+bus.CIStateBucket+"."+key, value); err != nil {
				cancelFill()
				return fmt.Errorf("publish record %d: %w", i, err)
			}
			if (i-filled+1)%heapFillWindow != 0 && i != target-1 {
				continue
			}
			select {
			case <-js.PublishAsyncComplete():
			case <-fill.Done():
				cancelFill()
				return fmt.Errorf("the fill to %d records was not acknowledged in %s: %d of its publishes were still pending at record %d", target, heapFillWait, js.PublishAsyncPending(), i)
			}
		}
		cancelFill()
		if n := failed.Load(); n > 0 {
			fmt.Fprintf(out, "%serror %d records of the fill were refused\n", heapServerLine, n)
			continue
		}
		filled = target
		totals, err := calibration.applicationTotals(conn, js, target)
		if err != nil {
			fmt.Fprintf(out, "%serror invalid fixture: raw_values=%d raw_bytes=%d: %v\n", heapServerLine,
				totals.rawValues, totals.rawBytes, err)
			continue
		}
		fmt.Fprintf(out, "%sfilled values=%d bytes=%d checks=%d suites=%d name_chars=%.2f link_chars=%.2f raw_values=%d raw_bytes=%d markers=%d marker_bytes=%d marker_subject_bytes=%d marker_header_bytes=%d\n", heapServerLine,
			totals.values, totals.bytes, shape.checks(), shape.suites(), shape.nameChars(), shape.linkChars(),
			totals.rawValues, totals.rawBytes, totals.markers, totals.markerBytes, totals.markerSubjectBytes, totals.markerHeaderBytes)
	}
	if err := commands.Err(); err != nil {
		return fmt.Errorf("read the parent's commands: %w", err)
	}
	return nil
}

const (
	heapStream        = "KV_" + bus.CIStateBucket
	heapMarkerSubject = "$KV." + bus.CIStateBucket + "." + bus.BarrierKey
)

type heapMarkerCalibration struct {
	bytes                     uint64
	subjectBytes, headerBytes int
}

// Calibrate the actual retained-message delta on this fresh FileStorage bucket. Its sequence
// and timestamp occupy fixed-width fields, so later canonical markers of the same stored shape
// cost the same bytes. No MemoryStorage size formula describes a FileStorage message.
func calibrateHeapMarker(conn *natsgo.Conn, js natsgo.JetStreamContext, kv bus.KeyValue) (heapMarkerCalibration, error) {
	var calibration heapMarkerCalibration
	baseline, err := heapFixtureInfo(js)
	if err != nil {
		return calibration, err
	}
	if baseline.State.Msgs != 0 || baseline.State.Bytes != 0 {
		return calibration, fmt.Errorf("the initial bucket is not empty: messages=%d bytes=%d", baseline.State.Msgs, baseline.State.Bytes)
	}
	sequence, err := kv.WriteBarrier(context.Background())
	if err != nil {
		return calibration, fmt.Errorf("write and await the calibration marker: %w", err)
	}
	info, err := heapFixtureInfo(js)
	if err != nil {
		return calibration, err
	}
	marker, err := readHeapMarker(conn)
	if err != nil {
		return calibration, err
	}
	if marker == nil || marker.Sequence != sequence || info.State.LastSeq != sequence ||
		info.State.Msgs != baseline.State.Msgs+1 || info.State.Subjects[heapMarkerSubject] != 1 || info.State.Bytes <= baseline.State.Bytes {
		return calibration, fmt.Errorf("the acknowledged marker at %d is not the bucket's one stored message: marker=%+v state=%+v", sequence, marker, info.State)
	}
	calibration = heapMarkerCalibration{
		bytes:        info.State.Bytes - baseline.State.Bytes,
		subjectBytes: len(marker.Subject),
		headerBytes:  len(marker.Header),
	}
	if err := js.PurgeStream(heapStream, &natsgo.StreamPurgeRequest{Subject: heapMarkerSubject}); err != nil {
		return calibration, fmt.Errorf("purge only the calibration marker's subject: %w", err)
	}
	purged, err := heapFixtureInfo(js)
	if err != nil {
		return calibration, err
	}
	if purged.State.Msgs != baseline.State.Msgs || purged.State.Bytes != baseline.State.Bytes {
		return calibration, fmt.Errorf("the marker-only purge did not restore the baseline: messages=%d bytes=%d, want %d and %d",
			purged.State.Msgs, purged.State.Bytes, baseline.State.Msgs, baseline.State.Bytes)
	}
	return calibration, nil
}

func heapFixtureInfo(js natsgo.JetStreamContext) (*natsgo.StreamInfo, error) {
	info, err := js.StreamInfo(heapStream, &natsgo.StreamInfoRequest{SubjectsFilter: heapMarkerSubject})
	if err != nil {
		return nil, fmt.Errorf("read the CI bucket's stream: %w", err)
	}
	if info.Config.Storage != natsgo.FileStorage || info.Config.MaxMsgsPerSubject != 1 {
		return nil, fmt.Errorf("the bucket uses storage %v and history %d, want FileStorage and History 1", info.Config.Storage, info.Config.MaxMsgsPerSubject)
	}
	return info, nil
}

// Read the raw native message-get response: GetLastMsg decodes the header and loses its exact
// stored byte length. Only the reserved subject's canonical DEL may receive marker credit.
func readHeapMarker(conn *natsgo.Conn) (*natsserver.StoredMsg, error) {
	request, err := json.Marshal(natsserver.JSApiMsgGetRequest{LastFor: heapMarkerSubject})
	if err != nil {
		return nil, err
	}
	answer, err := conn.Request("$JS.API.STREAM.MSG.GET."+heapStream, request, bus.RequestTimeout)
	if err != nil {
		return nil, fmt.Errorf("read the retained marker: %w", err)
	}
	var response natsserver.JSApiMsgGetResponse
	if err := json.Unmarshal(answer.Data, &response); err != nil {
		return nil, fmt.Errorf("decode the retained marker's native response: %w", err)
	}
	if response.Error != nil {
		if response.Error.ErrCode == uint16(natsserver.JSNoMessageFoundErr) {
			return nil, nil
		}
		return nil, fmt.Errorf("the retained marker's native read: %w", response.Error)
	}
	marker := response.Message
	if marker == nil {
		return nil, errors.New("the retained marker's native read supplied no message")
	}
	header, err := natsgo.DecodeHeadersMsg(marker.Header)
	if err != nil || marker.Subject != heapMarkerSubject || len(marker.Data) != 0 ||
		len(header) != 2 || len(header.Values("KV-Operation")) != 1 || header.Get("KV-Operation") != "DEL" ||
		len(header.Values(natsgo.ExpectedStreamHdr)) != 1 || header.Get(natsgo.ExpectedStreamHdr) != heapStream {
		return nil, fmt.Errorf("malformed reserved marker: subject=%q headers=%q payload_bytes=%d header_error=%v",
			marker.Subject, marker.Header, len(marker.Data), err)
	}
	return marker, nil
}

func (calibration heapMarkerCalibration) applicationTotals(conn *natsgo.Conn, js natsgo.JetStreamContext, requested int) (heapFill, error) {
	info, err := heapFixtureInfo(js)
	if err != nil {
		return heapFill{}, err
	}
	totals := heapFill{
		rawValues: int64(info.State.Msgs), rawBytes: int64(info.State.Bytes),
		markerBytes:        int64(calibration.bytes),
		markerSubjectBytes: calibration.subjectBytes, markerHeaderBytes: calibration.headerBytes,
	}
	marker, err := readHeapMarker(conn)
	if err != nil {
		return totals, err
	}
	if marker != nil {
		if len(marker.Subject) != calibration.subjectBytes || len(marker.Header) != calibration.headerBytes || info.State.Bytes < calibration.bytes {
			return totals, fmt.Errorf("the retained marker does not match its FileStorage byte calibration: subject_bytes=%d header_bytes=%d, calibration=%+v",
				len(marker.Subject), len(marker.Header), calibration)
		}
		totals.markers = 1
	}
	if info.State.Subjects[heapMarkerSubject] != uint64(totals.markers) {
		return totals, fmt.Errorf("the native reserved-subject count %d does not match the %d witnessed markers", info.State.Subjects[heapMarkerSubject], totals.markers)
	}
	totals.values = totals.rawValues - totals.markers
	totals.bytes = totals.rawBytes - totals.markers*totals.markerBytes
	if totals.rawValues != int64(requested)+totals.markers {
		return totals, fmt.Errorf("the bucket holds %d application records, not the requested %d (%d witnessed markers)", totals.values, requested, totals.markers)
	}
	return totals, nil
}

type heapShape struct {
	records, checkRuns, nameBytes, linkBytes int64
	fewestChecks, fewestSuites               int
}

func (s *heapShape) add(st State) {
	if s.records == 0 || len(st.Checks) < s.fewestChecks {
		s.fewestChecks = len(st.Checks)
	}
	if s.records == 0 || len(st.Suites) < s.fewestSuites {
		s.fewestSuites = len(st.Suites)
	}
	s.records++
	for _, check := range st.Checks {
		s.checkRuns++
		s.nameBytes += int64(len(check.Name))
		s.linkBytes += int64(len(check.URL))
	}
}

// checks and suites are the fewest a record of the fill held, so a reply of today's counts says
// every record holds them; nameChars and linkChars are the mean over the fill's check runs.
func (s *heapShape) checks() int        { return s.fewestChecks }
func (s *heapShape) suites() int        { return s.fewestSuites }
func (s *heapShape) nameChars() float64 { return float64(s.nameBytes) / float64(max(s.checkRuns, 1)) }
func (s *heapShape) linkChars() float64 { return float64(s.linkBytes) / float64(max(s.checkRuns, 1)) }

// heapRecord is the i-th record of the bucket, a State as this listener writes it (encodeRecord),
// under the key the store files it by: a settled head of today's shape, or, where legacy is set,
// the same head as a head-gated listener left it: no schema, unsettled and an hour quiet, which the
// summary loop holds back. The fill counts its shape from the State it encodes, so the bytes stored
// are the type the store decodes, whatever its JSON tags say.
func heapRecord(i int, legacy bool, shape *heapShape) (string, []byte) {
	sum := sha1.Sum([]byte(strconv.Itoa(i)))
	st := State{
		Owner:          heapOwner,
		Repo:           heapRepos[i%len(heapRepos)],
		Number:         strconv.Itoa(1000 + i%6000),
		SHA:            hex.EncodeToString(sum[:]),
		Checks:         make(map[string]Check, heapChecks),
		Suites:         make(map[string]Suite, heapSuites),
		LastEventAt:    time.Now().Add(-time.Hour).UnixMilli(),
		Generation:     1,
		EmittedCount:   1,
		SettledEmitted: true,
	}
	run := 45_500_000_000 + uint64(i)
	for c := range heapChecks {
		stage, platform := "build", "linux64"
		if c%2 == 1 {
			stage, platform = "tests", "darwin"
		}
		name := fmt.Sprintf("%s-%03d (%s)", stage, c, platform)
		job := 13_890_000_000 + uint64(i*heapChecks+c)
		st.Checks[name] = Check{
			Name:       name,
			CheckRunID: checkRunID(job),
			URL:        fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/job/%d", st.Owner, st.Repo, run, job),
			Status:     "completed",
			Conclusion: [...]string{"success", "success", "success", "skipped", "failure"}[c%5],
			ObservedAt: "2026-11-24T12:34:56Z",
		}
	}
	for s := range heapSuites {
		id := strconv.FormatUint(12_319_000_000+uint64(i*heapSuites+s), 10)
		st.Suites[id] = Suite{ID: id, AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-24T12:34:56Z"}
	}
	shape.add(st)
	var value []byte
	var err error
	if legacy {
		st.EmittedCount, st.SettledEmitted = 0, false
		value, err = json.Marshal(st)
	} else {
		value, err = encodeRecord(&st)
	}
	if err != nil {
		panic("cistore heap test: encode a record: " + err.Error())
	}
	return Key(st.Owner, st.Repo, st.Number, st.SHA), value
}
