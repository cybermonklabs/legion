//go:build memory && testhooks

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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	heapRecords     = 13_308
	fullRecords     = 8 * heapRecords
	todaysMeanBytes = 15_567
)

const (
	largestHeapGrowth      = 11_194_072
	smallestHeapGrowth     = 10_686_928
	largestResidentGrowth  = 15_810_560
	smallestResidentGrowth = 9_510_912
	largestHeapAtTwice     = 23_473_064
	largestResidentAtTwice = 50_728_960
	heapGrowthLine         = largestHeapGrowth + (largestHeapGrowth - smallestHeapGrowth)
	residentGrowthLine     = largestResidentGrowth + (largestResidentGrowth - smallestResidentGrowth)
	growthStepsToFull      = (fullRecords - 2*heapRecords) / heapRecords
	heapLine               = largestHeapAtTwice + growthStepsToFull*heapGrowthLine
	residentLine           = largestResidentAtTwice + growthStepsToFull*residentGrowthLine
)

const (
	heapChecks = 116
	heapSuites = 6
	heapOwner  = "example-org"
)

var heapRepos = [...]string{"service-alpha", "service-delta", "service-gamma"}

const heapServerEnv = "CISTORE_HEAP_SERVER"

const heapServerLine = "cistore-heap-server "

const heapSampleLine = "cistore-heap-sample "

const (
	heapFillWindow = 256
	heapFillWait   = 20 * time.Minute
)

//nolint:paralleltest // it reads the heap (runtime.ReadMemStats) and the resident memory of the whole process.
func TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles(t *testing.T) {
	switch role := os.Getenv(heapServerEnv); role {
	case "sample":
		first := measureHeapStore(t, startHeapServer(t), heapRecords)
		fmt.Printf("%s%d %d %d\n", heapSampleLine, first.records, first.heap, first.resident)
		return
	case "broker":
		runHeapBroker(t)
		return
	case "":
	default:
		t.Fatalf("unknown memory test process role %q", role)
	}

	readSmall := startSmallHeapSample(t)
	second := measureHeapStore(t, startHeapServer(t), 2*heapRecords)
	first := readSmall()
	full := projectedRead(first, second)
	t.Logf("records %d -> %d: live heap %s -> %s (growth %s), resident %s -> %s (growth %s); %s: live heap %s, resident %s",
		first.records, second.records, mib(first.heap), mib(second.heap), mib(second.heap-first.heap),
		mib(first.resident), mib(second.resident), mib(second.resident-first.resident), full.where(), mib(full.heap), mib(full.resident))
	crossed := false
	over := func(format string, args ...any) {
		t.Helper()
		crossed = true
		t.Errorf(format, args...)
	}
	for _, read := range []heapRead{first, second, full} {
		if read.heap > heapLine {
			over("%s the live heap is %s, over the line of %s", read.where(), mib(read.heap), mib(heapLine))
		}
		if read.resident > residentLine {
			over("%s the resident memory is %s, over the line of %s", read.where(), mib(read.resident), mib(residentLine))
		}
	}
	if growth := second.heap - first.heap; growth > heapGrowthLine {
		over("the live heap grew %s from %d to %d records, over the line of %s", mib(growth), first.records, second.records, mib(heapGrowthLine))
	}
	if growth := second.resident - first.resident; growth > residentGrowthLine {
		over("the resident memory grew %s from %d to %d records, over the line of %s", mib(growth), first.records, second.records, mib(residentGrowthLine))
	}
	if crossed {
		added := second.records - first.records
		t.Errorf("each added record now takes %d B of live heap and %d B of resident memory; in the readings behind the lines it took at most %d B and %d B. "+
			"The usual cause is a larger cachedRecord, which the store keeps for each record. If that growth is wanted, renew the six constants from new readings. "+
			"Run this test 20 times, each in a process of its own (go test -tags memory,testhooks -count=1 -v -run '^%s$' ./internal/cistore/ from packages/envoy), "+
			"10 of them with GOMAXPROCS=4, and 3 more times with heapRecords set to %d, which fail but log their readings. "+
			"Set largestHeapAtTwice and largestResidentAtTwice to the largest readings at %d records in the 20 runs. "+
			"Set largestHeapGrowth, smallestHeapGrowth, largestResidentGrowth and smallestResidentGrowth to the largest and smallest growth "+
			"from %d to %d records in the 20 runs and from %d to %d records, divided by %d, in the 3 runs",
			(second.heap-first.heap)/added, (second.resident-first.resident)/added, largestHeapGrowth/heapRecords, largestResidentGrowth/heapRecords,
			t.Name(), fullRecords/2, 2*heapRecords, heapRecords, 2*heapRecords, fullRecords/2, fullRecords, fullRecords/2/heapRecords)
	}
}

func startSmallHeapSample(t *testing.T) func() heapRead {
	t.Helper()
	timeout := "0"
	if deadline, bounded := t.Deadline(); bounded {
		timeout = time.Until(deadline).String()
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0],
		"-test.run=^TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles$", "-test.count=1", "-test.v", "-test.timeout="+timeout)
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
	projected        bool
}

func projectedRead(first, second heapRead) heapRead {
	added, more := second.records-first.records, fullRecords-second.records
	return heapRead{
		records:   fullRecords,
		heap:      second.heap + (second.heap-first.heap)*more/added,
		resident:  second.resident + (second.resident-first.resident)*more/added,
		projected: true,
	}
}

func (r heapRead) where() string {
	if r.projected {
		return fmt.Sprintf("projected to %d records", r.records)
	}
	return fmt.Sprintf("at %d records", r.records)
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
	if p.completed != nil {
		p.completed <- p.counts
		p.completed = nil
	}
}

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
	child := exec.Command(os.Args[0], "-test.run=^TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles$", "-test.count=1", "-test.timeout="+timeout)
	child.Env = append(os.Environ(), heapServerEnv+"=broker")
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
	exited := make(chan error, 1)
	go func() {
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			line := lines.Text()
			if reply, ours := strings.CutPrefix(line, heapServerLine); ours {
				select {
				case replies <- reply:
				case <-t.Context().Done():
				}
				continue
			}
			output.Write([]byte(line + "\n"))
		}
		close(replies)
		exited <- child.Wait()
	}()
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

func runHeapBroker(t *testing.T) {
	t.Helper()
	debug.SetGCPercent(25)
	if err := serveHeapBucket(t, os.Stdin, os.Stdout, t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

func serveHeapBucket(t testing.TB, in io.Reader, out io.Writer, storeDir string) error {
	srv, _ := testnats.StartOptions(t, &natsserver.Options{
		Host:               testport.LoopbackIP().String(),
		Port:               -1,
		JetStream:          true,
		JetStreamMaxMemory: 4 << 30,
		StoreDir:           storeDir,
		NoSigs:             true,
		NoLog:              true,
	})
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

func (s *heapShape) checks() int        { return s.fewestChecks }
func (s *heapShape) suites() int        { return s.fewestSuites }
func (s *heapShape) nameChars() float64 { return float64(s.nameBytes) / float64(max(s.checkRuns, 1)) }
func (s *heapShape) linkChars() float64 { return float64(s.linkBytes) / float64(max(s.checkRuns, 1)) }

const (
	heapRunBase   = 45_500_000_000
	heapJobBase   = 13_890_000_000
	heapSuiteBase = 12_319_000_000
)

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
		suite := Suite{ID: id, AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-24T12:34:56Z"}
		if legacy {
			suite.LatestRuns = countedNoRuns
		}
		st.Suites[id] = suite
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
