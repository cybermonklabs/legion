//go:build memory

package cistore

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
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
)

var heapRepos = [...]string{"service-alpha", "service-delta", "service-gamma"}

// heapServerEnv selects a child role in TestTheCIStoreHeapServer: run a broker
// and fill it, or measure the small listener. A broker never shares the
// listener's heap or resident memory count.
const heapServerEnv = "CISTORE_HEAP_SERVER"

const heapServerLine = "cistore-heap-server "

const heapSampleLine = "cistore-heap-sample "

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
	// Each sample has its own listener process and broker, so the replays can
	// overlap without sharing a Go heap or contributing to each other's RSS.
	readSmall := startSmallHeapSample(t)
	second := measureHeapStore(t, startHeapServer(t), 2*heapRecords)
	first := readSmall()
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

func startSmallHeapSample(t *testing.T) func() heapRead {
	t.Helper()
	timeout := "0"
	if deadline, bounded := t.Deadline(); bounded {
		timeout = time.Until(deadline).String()
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0],
		"-test.run=^TestTheCIStoreHeapServer$", "-test.count=1", "-test.v", "-test.timeout="+timeout)
	cmd.Env = append(os.Environ(), heapServerEnv+"=sample")
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the small listener sample: %v", err)
	}
	done := make(chan struct{})
	var runErr error
	go func() {
		runErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() { testwait.Receive(t, "the small listener sample to exit", done) })
	return func() heapRead {
		testwait.Receive(t, "the small listener sample to finish", done)
		if runErr != nil {
			t.Fatalf("the small listener sample failed: %v\n%s", runErr, output.String())
		}
		t.Logf("small listener sample:\n%s", output.String())
		for line := range strings.SplitSeq(output.String(), "\n") {
			if found, ok := strings.CutPrefix(line, heapSampleLine); ok {
				var read heapRead
				if _, err := fmt.Sscanf(found, "%d %d %d", &read.records, &read.heap, &read.resident); err == nil &&
					read.records == heapRecords && read.heap > 0 && read.resident > 0 {
					return read
				}
				break
			}
		}
		t.Fatal("UNKNOWN: the small listener sample reported no complete memory reading")
		return heapRead{}
	}
}

type heapRead struct {
	records, stored  int64
	heap, resident   int64
	collectionsAfter uint32
}

func measureHeapStore(t *testing.T, server *heapServer, records int64) heapRead {
	t.Helper()
	filling := time.Now()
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
	t.Logf("filled %d records in %s, %d stored bytes (%s); each record %d check runs, names of %.2f characters, job links of %.2f, %d suites",
		fill.values, time.Since(filling).Round(time.Millisecond), fill.bytes, mib(fill.bytes), fill.checks, fill.nameChars, fill.linkChars, fill.suites)

	conn, err := natsgo.Connect(server.url, natsgo.Timeout(10*time.Second), natsgo.MaxReconnects(-1))
	if err != nil {
		t.Fatalf("connect to the test NATS server: %v", err)
	}
	defer conn.Close()
	logs := &logtest.Buffer{}
	passCompleted := make(chan heapPassCounts, 1)
	pass := &heapPassObserver{completed: passCompleted}
	opened := time.Now()
	store, err := Open(context.Background(), conn, logging.NewWithWriter("cistore-heap", logs),
		WithReplicas(1), WithTTL(7*24*time.Hour), WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())), WithSummaryObserver(pass))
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
	if err := store.watcher.Servable(); err != nil {
		t.Fatalf("UNKNOWN: the CI store's warm-up did not complete: %v; its log:\n%s", err, logs.String())
	}
	store.mu.RLock()
	warmed := int64(store.cache.Len())
	store.mu.RUnlock()
	if warmed != records {
		t.Fatalf("UNKNOWN: the CI store kept %d of %d records after warm-up; its log:\n%s", warmed, records, logs.String())
	}
	replay := time.Since(opened)

	loop, stopLoop := context.WithCancel(context.Background())
	defer stopLoop()
	publisher := &countingPublisher{}
	loopDone := StartSummaryLoop(loop, store, publisher, 5*time.Second, time.Second, nil, logging.NewWithWriter("cistore-heap", logs))
	counts := testwait.Receive(t, "the CI store's first summary pass to end", passCompleted)
	if held := records / heapRecords; counts.scheduled != records || counts.held != held {
		t.Fatalf("UNKNOWN: the first summary pass scheduled %d records and held %d; want %d scheduled and %d held",
			counts.scheduled, counts.held, records, held)
	}
	t.Logf("replayed %d records in %s; summary pass ended %s after open and published %d settlements",
		warmed, replay.Round(time.Millisecond), time.Since(opened).Round(time.Millisecond), publisher.count.Load())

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
	testwait.Receive(t, "the CI store's summary loop to end", loopDone)
	ended, cancelEnd := context.WithTimeout(context.Background(), time.Minute)
	store.EndWatch(ended)
	cancelEnd()
	return read
}

type heapPassCounts struct {
	scheduled, held int64
}

type heapPassObserver struct {
	counts    heapPassCounts
	completed chan heapPassCounts
}

func (p *heapPassObserver) SummaryScheduled(_ string, _ uint64, reason string) {
	p.counts.scheduled++
	if reason == reasonHeld.String() {
		p.counts.held++
	}
}

func (p *heapPassObserver) SummaryPassEnded() {
	// The observer must not block the summary loop. Only the first pass is measured.
	if p.completed != nil {
		p.completed <- p.counts
		p.completed = nil
	}
}

// countingPublisher counts the settlements the summary loop publishes: the fill's records are
// settled, so none is expected, and a publish changes no read.
type countingPublisher struct{ count atomic.Int64 }

func (p *countingPublisher) Publish(contracts.Envelope) error {
	p.count.Add(1)
	return nil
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
	values, bytes        int64
	checks, suites       int
	nameChars, linkChars float64
}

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

func TestTheCIStoreHeapServer(t *testing.T) {
	switch os.Getenv(heapServerEnv) {
	case "sample":
		first := measureHeapStore(t, startHeapServer(t), heapRecords)
		fmt.Printf("%s%d %d %d\n", heapSampleLine, first.records, first.heap, first.resident)
		return
	case "":
		t.Skip(heapServerEnv + " is not set: this test is the child of TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles")
	}
	// Both brokers hold their buckets in RAM. Limit heap growth here, in the
	// broker child only, so the two live buckets do not also reserve as much
	// room for garbage. The measured listeners keep their normal GC settings.
	debug.SetGCPercent(25)
	if err := serveHeapBucket(t, os.Stdin, os.Stdout, t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

// serveHeapBucket runs a real JetStream bucket in the broker's memory. Only
// the broker's storage medium differs from the deployment: the listener
// watches the same messages over the same protocol, in another process. t is
// the child's test, whose deadline bounds each JetStream request of the
// server's client (testnats.MaxWait).
func serveHeapBucket(t testing.TB, in io.Reader, out io.Writer, storeDir string) error {
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host:               testport.LoopbackIP().String(),
		Port:               -1,
		JetStream:          true,
		JetStreamMaxMemory: 4 << 30,
		StoreDir:           storeDir,
		NoSigs:             true,
		NoLog:              true,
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
	}), testnats.MaxWait(t))
	if err != nil {
		return fmt.Errorf("the NATS server's JetStream: %w", err)
	}
	create, cancel := context.WithTimeout(context.Background(), time.Minute)
	cfg, ok := bus.CopiedBucketStreamConfig(bus.CIStateBucket, 1, natsserver.VERSION)
	if !ok {
		cancel()
		return errors.New("the CI bucket has no configuration")
	}
	cfg.Storage = natsgo.MemoryStorage
	_, err = js.AddStream(&cfg, natsgo.Context(create))
	cancel()
	if err != nil {
		return fmt.Errorf("make the CI bucket: %w", err)
	}
	fmt.Fprintf(out, "%surl=%s pid=%d\n", heapServerLine, srv.ClientURL(), os.Getpid())
	templates := [2][len(heapRepos)]heapTemplate{}
	var shape heapShape
	eventTime := time.Now().Add(-time.Hour).UnixMilli()
	for i := range heapRepos {
		templates[0][i] = newHeapTemplate(i, false, eventTime, &shape)
		templates[1][i] = newHeapTemplate(i, true, eventTime, &shape)
		// Check a late row against normal encoding: all the linked suite IDs,
		// run IDs and head fields must still be the ones for this row.
		sample := 2*heapRecords - len(heapRepos) + i
		for kind, legacy := range []bool{false, true} {
			_, got := templates[kind][i].record(sample)
			if want := heapSeed(sample, legacy, eventTime, &heapShape{}); !bytes.Equal(got, want) {
				return fmt.Errorf("encoded fixture differs from the listener's encoding at row %d (legacy=%t)", sample, legacy)
			}
		}
	}

	filled := 0
	commands := bufio.NewScanner(in)
	for commands.Scan() {
		var target int
		if _, err := fmt.Sscanf(commands.Text(), "fill %d", &target); err != nil || target < filled {
			fmt.Fprintf(out, "%serror the command %q is no fill past %d records\n", heapServerLine, commands.Text(), filled)
			continue
		}
		fill, cancelFill := context.WithTimeout(context.Background(), heapFillWait)
		for i := filled; i < target; i++ {
			kind := 0
			if i%heapRecords == 0 {
				kind = 1
			}
			key, value := templates[kind][i%len(heapRepos)].record(i)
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

// checks and suites are the fewest a template held. Names and URLs have the
// same lengths in every template and in every record seeded from them.
func (s *heapShape) checks() int        { return s.fewestChecks }
func (s *heapShape) suites() int        { return s.fewestSuites }
func (s *heapShape) nameChars() float64 { return float64(s.nameBytes) / float64(max(s.checkRuns, 1)) }
func (s *heapShape) linkChars() float64 { return float64(s.linkBytes) / float64(max(s.checkRuns, 1)) }

const (
	heapRunBase   = 45_500_000_000
	heapJobBase   = 13_890_000_000
	heapSuiteBase = 12_319_000_000
)

// All generated run, job and suite IDs are 11 digits. Reuse each repo's
// encoded records and change only the identity fields instead of constructing
// and sorting 116 checks and 6 suites for each of 106,464 heads.
var heapID = regexp.MustCompile(`\b[0-9]{11}\b`)

type heapIDSlot struct {
	offset, stride int
	base           uint64
}

type heapTemplate struct {
	value       []byte
	ids         []heapIDSlot
	seed        int
	number, sha int
}

func newHeapTemplate(i int, legacy bool, eventTime int64, shape *heapShape) heapTemplate {
	seed := heapSeed(i, legacy, eventTime, shape)
	position := func(field string) int {
		prefix := []byte(`"` + field + `":"`)
		offset := bytes.Index(seed, prefix)
		if offset < 0 {
			panic("cistore heap test: seed has no " + field)
		}
		return offset + len(prefix)
	}
	tmpl := heapTemplate{value: seed, seed: i, number: position("number"), sha: position("sha")}
	for _, match := range heapID.FindAllIndex(seed, -1) {
		id, err := strconv.ParseUint(string(seed[match[0]:match[1]]), 10, 64)
		if err != nil {
			panic(err)
		}
		var stride int
		switch {
		case id == heapRunBase+uint64(i):
			stride = 1
		case id >= heapJobBase+uint64(i*heapChecks) && id < heapJobBase+uint64((i+1)*heapChecks):
			stride = heapChecks
		case id >= heapSuiteBase+uint64(i*heapSuites) && id < heapSuiteBase+uint64((i+1)*heapSuites):
			stride = heapSuites
		default:
			panic(fmt.Sprintf("cistore heap test: unexpected fixture ID %d", id))
		}
		tmpl.ids = append(tmpl.ids, heapIDSlot{offset: match[0], stride: stride, base: id})
	}
	if want := 3*heapChecks + 2*heapSuites; len(tmpl.ids) != want {
		panic(fmt.Sprintf("cistore heap test: fixture has %d identity fields, want %d", len(tmpl.ids), want))
	}
	return tmpl
}

func (s heapTemplate) record(i int) (string, []byte) {
	value := bytes.Clone(s.value)
	sha := heapSHA(i)
	number := strconv.Itoa(1000 + i%6000)
	copy(value[s.number:], number)
	copy(value[s.sha:], sha)
	for _, slot := range s.ids {
		strconv.AppendUint(value[:slot.offset], slot.base+uint64((i-s.seed)*slot.stride), 10)
	}
	return Key(heapOwner, heapRepos[s.seed], number, sha), value
}

func heapSHA(i int) string {
	sum := sha1.Sum(strconv.AppendInt(nil, int64(i), 10))
	return hex.EncodeToString(sum[:])
}

// heapSeed encodes a template as the listener writes it, or as an earlier
// listener left an hour-old unsettled record that the summary loop holds back.
func heapSeed(i int, legacy bool, eventTime int64, shape *heapShape) []byte {
	st := State{
		Owner:          heapOwner,
		Repo:           heapRepos[i%len(heapRepos)],
		Number:         strconv.Itoa(1000 + i%6000),
		SHA:            heapSHA(i),
		Checks:         make(map[string]Check, heapChecks),
		Suites:         make(map[string]Suite, heapSuites),
		LastEventAt:    eventTime,
		Generation:     1,
		EmittedCount:   1,
		SettledEmitted: true,
	}
	run := heapRunBase + uint64(i)
	for c := range heapChecks {
		stage, platform := "build", "linux64"
		if c%2 == 1 {
			stage, platform = "tests", "darwin"
		}
		name := fmt.Sprintf("%s-%03d (%s)", stage, c, platform)
		job := heapJobBase + uint64(i*heapChecks+c)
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
		id := strconv.FormatUint(heapSuiteBase+uint64(i*heapSuites+s), 10)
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
	return value
}
