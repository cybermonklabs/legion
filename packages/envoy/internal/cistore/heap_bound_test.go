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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heapRecords        = 53_232
	todaysMeanBytes    = 15_567
	heapLine           = 640 << 20
	heapGrowthLine     = 64 << 20
	residentLine       = 1024 << 20
	residentGrowthLine = 128 << 20
)

const (
	heapChecks          = 116
	heapSuites          = 6
	heapOwner           = "example-org"
	heapLegacyHeldGauge = "cistore_heap_legacy_records_held"
)

var heapRepos = [...]string{"service-alpha", "service-delta", "service-gamma"}

const heapServerEnv = "CISTORE_HEAP_SERVER"

const heapServerLine = "cistore-heap-server "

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
		WithReplicas(1), WithTTL(7*24*time.Hour), WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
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

func (s *heapServer) reply(t *testing.T, what string) string {
	t.Helper()
	line := testwait.Receive(t, what, s.replies)
	if line == "" || strings.HasPrefix(line, "error ") {
		t.Fatalf("%s: the child answered %q; its output:\n%s", what, line, s.output.String())
	}
	return line
}

func TestTheCIStoreHeapServer(t *testing.T) {
	if os.Getenv(heapServerEnv) == "" {
		t.Skip(heapServerEnv + " is not set: this test is the child of TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles")
	}
	if err := serveHeapBucket(os.Stdin, os.Stdout, t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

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
	create, cancel := context.WithTimeout(context.Background(), time.Minute)
	_, err = bus.CreateCopiedBucket(create, conn, js, bus.CIStateBucket, 1)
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

func (s *heapShape) checks() int        { return s.fewestChecks }
func (s *heapShape) suites() int        { return s.fewestSuites }
func (s *heapShape) nameChars() float64 { return float64(s.nameBytes) / float64(max(s.checkRuns, 1)) }
func (s *heapShape) linkChars() float64 { return float64(s.linkBytes) / float64(max(s.checkRuns, 1)) }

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
