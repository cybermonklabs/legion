//go:build memory

package cistore_test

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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The bounds the listener's CI store keeps its memory to as its bucket grows. A deployment's
// bucket held 53,232 records and 828,634,651 stored bytes on 2026-11-25, and its listener's live
// heap then followed the bucket: about 1.2 bytes of heap for each stored byte.
const (
	// heapRecords is the deployment's count of 2026-11-25; the test reads at it and at twice it.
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

// heapServerLine begins each line the child writes for the parent to read.
const heapServerLine = "cistore-heap-server "

// The listener's CI store holds its live heap and its resident memory under their lines at a
// bucket of today's 53,232 records of today's shape and at twice that, and neither grows with the
// records by more than its growth line. At each count the store is opened as the listener opens
// it (cistore.Open with its replicas and its seven-day TTL), its cache read whole, and the summary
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

// heapRead is what one count's reads found.
type heapRead struct {
	records, stored  int64
	heap, resident   int64
	collectionsAfter uint32
}

// measureHeapStore has the server fill its bucket to records, then opens the CI store over it as
// the listener does, runs the summary loop until a pass has looked at every record, and reads the
// live heap and the resident memory after two collections and debug.FreeOSMemory. It closes the
// store before it returns.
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
	store, err := cistore.Open(context.Background(), conn, logging.NewWithWriter("cistore-heap", logs),
		cistore.WithReplicas(1), cistore.WithTTL(7*24*time.Hour))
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
	cistore.StartSummaryLoop(loop, store, publisher, 5*time.Second, time.Second, held, logging.NewWithWriter("cistore-heap", logs))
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

// warmUpEntries is the count of records the store's first read of the bucket delivered, from its
// completed warm-up line.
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

// gaugeValue reads the held gauge from the registry's exposition text.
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

// heapServer is the child process that runs the test's NATS server and fills its bucket.
type heapServer struct {
	url     string
	stdin   io.WriteCloser
	replies <-chan string
	output  *lockedText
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
	output := &lockedText{}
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

// heapFill is what the child reports after a fill.
type heapFill struct {
	values, bytes        int64
	checks, suites       int
	nameChars, linkChars float64
}

// fill has the child fill its bucket to records and returns what the bucket holds then.
func (s *heapServer) fill(t *testing.T, records int64) heapFill {
	t.Helper()
	if _, err := fmt.Fprintf(s.stdin, "fill %d\n", records); err != nil {
		t.Fatalf("ask the server child to fill %d records: %v; its output:\n%s", records, err, s.output.String())
	}
	reply := s.reply(t, fmt.Sprintf("the server child to fill %d records", records))
	var fill heapFill
	if _, err := fmt.Sscanf(reply, "filled values=%d bytes=%d checks=%d suites=%d name_chars=%f link_chars=%f",
		&fill.values, &fill.bytes, &fill.checks, &fill.suites, &fill.nameChars, &fill.linkChars); err != nil {
		t.Fatalf("the server child's fill reply %q: %v; its output:\n%s", reply, err, s.output.String())
	}
	return fill
}

// reply waits for the child's next line for the parent, and fails the test with the child's output
// when the child ends first: a reply is never empty, so an empty one is the channel's close.
func (s *heapServer) reply(t *testing.T, what string) string {
	t.Helper()
	line := testwait.Receive(t, what, s.replies)
	if line == "" || strings.HasPrefix(line, "error ") {
		t.Fatalf("%s: the child answered %q; its output:\n%s", what, line, s.output.String())
	}
	return line
}

// lockedText is the child's output that is not a reply, kept for a failure to print.
type lockedText struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lockedText) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *lockedText) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// TestTheCIStoreHeapServer is the child of TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles:
// it runs the NATS server in a process apart from the store it measures (serveHeapBucket). It runs
// only when the parent runs this binary again.
func TestTheCIStoreHeapServer(t *testing.T) {
	if os.Getenv(heapServerEnv) == "" {
		t.Skip(heapServerEnv + " is not set: this test is the child of TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles")
	}
	if err := serveHeapBucket(os.Stdin, os.Stdout, t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

// serveHeapBucket runs a NATS server with its store in storeDir, creates the CI bucket on it as the
// listener's store does, writes the server's address and this process's id to out, and then fills
// the bucket at each `fill <records>` line in, answering each with what the bucket holds. It
// returns when in ends, with the server shut down.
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
	js, err := conn.JetStream(natsgo.PublishAsyncMaxPending(256), natsgo.PublishAsyncErrHandler(func(natsgo.JetStream, *natsgo.Msg, error) {
		failed.Add(1)
	}))
	if err != nil {
		return fmt.Errorf("the NATS server's JetStream: %w", err)
	}
	// The bucket as the listener's store makes it (cistore.Open, WithReplicas(1), WithTTL of seven
	// days), so the store's open finds it as it is.
	create, cancel := context.WithTimeout(context.Background(), time.Minute)
	_, err = bus.EnsureKeyValue(create, conn, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: 7 * 24 * time.Hour})
	cancel()
	if err != nil {
		return fmt.Errorf("make the CI bucket: %w", err)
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
		for i := filled; i < target; i++ {
			key, value := heapRecord(i, i == filled, &shape)
			if _, err := js.PublishAsync("$KV."+bus.CIStateBucket+"."+key, value); err != nil {
				return fmt.Errorf("publish record %d: %w", i, err)
			}
		}
		select {
		case <-js.PublishAsyncComplete():
		case <-time.After(20 * time.Minute):
			return fmt.Errorf("the fill to %d records was not acknowledged in 20 minutes", target)
		}
		if n := failed.Load(); n > 0 {
			fmt.Fprintf(out, "%serror %d records of the fill were refused\n", heapServerLine, n)
			continue
		}
		filled = target
		info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
		if err != nil {
			return fmt.Errorf("read the CI bucket's stream: %w", err)
		}
		fmt.Fprintf(out, "%sfilled values=%d bytes=%d checks=%d suites=%d name_chars=%.2f link_chars=%.2f\n", heapServerLine,
			info.State.Msgs, info.State.Bytes, shape.checks(), shape.suites(), shape.nameChars(), shape.linkChars())
	}
	if err := commands.Err(); err != nil {
		return fmt.Errorf("read the parent's commands: %w", err)
	}
	return nil
}

// heapShape totals the shape of the records one fill wrote, for its reply.
type heapShape struct {
	records, checkRuns, nameBytes, linkBytes int64
	fewestChecks, fewestSuites               int
}

func (s *heapShape) add(checks map[string]heapCheck, suites int) {
	if s.records == 0 || len(checks) < s.fewestChecks {
		s.fewestChecks = len(checks)
	}
	if s.records == 0 || suites < s.fewestSuites {
		s.fewestSuites = suites
	}
	s.records++
	for _, check := range checks {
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

// heapCheck, heapSuite and heapState are a CI record as the listener writes it (cistore.State).
type heapCheck struct {
	Name       string `json:"name"`
	CheckRunID uint64 `json:"check_run_id"`
	URL        string `json:"url"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	ObservedAt string `json:"observed_at"`
}

type heapSuite struct {
	ID         string `json:"id"`
	AppID      string `json:"app_id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	ObservedAt string `json:"observed_at"`
}

type heapState struct {
	Owner          string               `json:"owner"`
	Repo           string               `json:"repo"`
	Number         string               `json:"number"`
	SHA            string               `json:"sha"`
	Checks         map[string]heapCheck `json:"checks"`
	Suites         map[string]heapSuite `json:"suites"`
	LastEventAt    int64                `json:"last_event_at"`
	Generation     uint64               `json:"generation"`
	EmittedCount   uint64               `json:"emitted_count"`
	SettledEmitted bool                 `json:"settled_emitted"`
	Schema         int                  `json:"schema,omitempty"`
}

// heapRecord is the i-th record of the bucket, under the key the listener's store files it by. A
// settled head of today's shape, or, where legacy is set, the same head as a head-gated listener
// left it: no schema, unsettled and an hour quiet, which the summary loop holds back.
func heapRecord(i int, legacy bool, shape *heapShape) (string, []byte) {
	sum := sha1.Sum([]byte(strconv.Itoa(i)))
	st := heapState{
		Owner:          heapOwner,
		Repo:           heapRepos[i%len(heapRepos)],
		Number:         strconv.Itoa(1000 + i%6000),
		SHA:            hex.EncodeToString(sum[:]),
		Checks:         make(map[string]heapCheck, heapChecks),
		Suites:         make(map[string]heapSuite, heapSuites),
		LastEventAt:    time.Now().Add(-time.Hour).UnixMilli(),
		Generation:     1,
		EmittedCount:   1,
		SettledEmitted: true,
		Schema:         1,
	}
	if legacy {
		st.EmittedCount, st.SettledEmitted, st.Schema = 0, false, 0
	}
	run := 45_500_000_000 + uint64(i)
	for c := range heapChecks {
		// 19 characters for an even c and 18 for an odd one: 18.5 on average.
		stage, platform := "build", "linux64"
		if c%2 == 1 {
			stage, platform = "tests", "darwin"
		}
		name := fmt.Sprintf("%s-%03d (%s)", stage, c, platform)
		job := 13_890_000_000 + uint64(i*heapChecks+c)
		st.Checks[name] = heapCheck{
			Name:       name,
			CheckRunID: job,
			URL:        fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/job/%d", st.Owner, st.Repo, run, job),
			Status:     "completed",
			Conclusion: [...]string{"success", "success", "success", "skipped", "failure"}[c%5],
			ObservedAt: "2026-11-24T12:34:56Z",
		}
	}
	for s := range heapSuites {
		id := strconv.FormatUint(12_319_000_000+uint64(i*heapSuites+s), 10)
		st.Suites[id] = heapSuite{ID: id, AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-24T12:34:56Z"}
	}
	shape.add(st.Checks, len(st.Suites))
	value, err := json.Marshal(st)
	if err != nil {
		panic("cistore heap test: encode a record: " + err.Error())
	}
	return cistore.Key(st.Owner, st.Repo, st.Number, st.SHA), value
}
