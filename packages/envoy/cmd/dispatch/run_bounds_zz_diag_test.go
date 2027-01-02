//go:build memory && testhooks && soakdiag

package main

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/pprof/profile"

	"github.com/sjawhar/envoy/internal/testwait"
)

var diagPoolSample = regexp.MustCompile(`(?m)^dispatch_db_pool_open_conns\{pool="([^"]+)"\} (\S+)$`)

func diagPools(t *testing.T, s *runServer) string {
	t.Helper()
	answer, err := http.Get(s.base + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(answer.Body)
	_ = answer.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var words []string
	total := 0.0
	for _, match := range diagPoolSample.FindAllStringSubmatch(string(body), -1) {
		value, _ := strconv.ParseFloat(match[2], 64)
		total += value
		words = append(words, match[1]+" "+match[2])
	}
	slices.Sort(words)
	return fmt.Sprintf("%.0f open: %s", total, strings.Join(words, ", "))
}

func diagSave(t *testing.T, s *runServer, dir, name string) {
	t.Helper()
	answer, err := http.Get("http://" + s.profiler + "/debug/pprof/heap?gc=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answer.Body.Close() }()
	file, err := os.Create(filepath.Join(dir, name+".pb.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(file, answer.Body); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

var diagSites = []string{
	"github.com/sjawhar/envoy/internal/dispatch/store.(*classedTx).Query",
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc.renderWithBlockOffsets",
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc.(*blockPathWalker).record",
	"github.com/sjawhar/envoy/internal/dispatch/docs.assembleRenderedBlocks",
	"github.com/sjawhar/envoy/internal/dispatch/docs.tokenOf",
}

func diagBatch(t *testing.T, name string, before, after soakReading) {
	t.Helper()
	plans := max(1, after.plans-before.plans)
	var named []string
	for _, site := range diagSites {
		named = append(named, fmt.Sprintf("%s %+d KiB", strings.TrimPrefix(site, "github.com/sjawhar/envoy/internal/dispatch/"), (after.sites[site]-before.sites[site])>>10))
	}
	agent := "agent not read before"
	if before.agent.live > 0 {
		agent = fmt.Sprintf("agent live %d -> %d KiB, %+.0f bytes a plan", before.agent.live>>10, after.agent.live>>10, float64(after.agent.live-before.agent.live)/float64(plans))
	}
	t.Logf("diag %s: %d runs, %d plans: server outside the rooms and caches %d -> %d KiB, %+.0f bytes a plan; %s; caches %s -> %s; sites: %s; grew most at %s",
		name, after.runs-before.runs, plans, before.outside>>10, after.outside>>10, float64(after.outside-before.outside)/float64(plans), agent,
		before.cached.words, after.cached.words, strings.Join(named, ", "), heapGrowth(before.sites, after.sites, 14))
}

func TestZZSoakDiag(t *testing.T) { //nolint:paralleltest // it measures one server's heap
	dir := os.Getenv("SOAK_DIAG_PROFILES")
	if dir == "" {
		t.Skip("SOAK_DIAG_PROFILES is unset")
	}
	began := time.Now()
	env := append([]string{runBoundsLeaksEnv + "=1", "GODEBUG=memprofilerate=" + strconv.Itoa(soakProfileRate),
		runBoundsAgentPanicEnv + "=" + soakPanicWords}, soakControls(t)...)
	s := startRunServer(t, runSeed{issues: 300, targets: 8, spec: 8 << 10, comments: 60, roster: 15}, env...)
	driver := newSoakDriver(t, s)
	ctx := testwait.Context(t)
	if err := driver.drive(ctx, soakAhead, soakWarm); err != nil {
		t.Fatalf("warming: %v\n%s", err, s.outputTail())
	}
	t.Logf("diag pools after the warming, before the rest: %s", diagPools(t, s))
	warm := soakReading{runs: driver.total(), plans: driver.waiting(), rest: s.rest(t)}
	warm.cached = s.cacheBytes(t)
	warm.outside = warm.rest.outside - warm.cached.total
	warm.sites = s.heapSites(t)
	diagSave(t, s, dir, "1-warm")
	t.Logf("diag pools after the warm rest: %s; at %.1f s", diagPools(t, s), time.Since(began).Seconds())
	warmed := driver.tally()
	driver.schedule = soakMeasured
	if err := driver.drive(ctx, soakAhead, soakSettle); err != nil {
		t.Fatalf("settling: %v\n%s", err, s.outputTail())
	}
	settled := s.soakReading(t, driver)
	diagSave(t, s, dir, "2-settled")
	t.Logf("diag pools after the settling batch: %s; at %.1f s", diagPools(t, s), time.Since(began).Seconds())
	diagBatch(t, "settling batch (warm rest to settled reading)", warm, settled)
	settledTally := driver.tally()
	if err := driver.drive(ctx, soakAhead, soakRuns); err != nil {
		t.Fatalf("measured: %v\n%s", err, s.outputTail())
	}
	last := s.soakReading(t, driver)
	diagSave(t, s, dir, "3-last")
	t.Logf("diag pools after the measured batch: %s; at %.1f s", diagPools(t, s), time.Since(began).Seconds())
	diagBatch(t, "measured batch", settled, last)
	lastTally := driver.tally()
	if err := driver.drive(ctx, soakAhead, soakRuns); err != nil {
		t.Fatalf("second: %v\n%s", err, s.outputTail())
	}
	second := s.soakReading(t, driver)
	diagSave(t, s, dir, "4-second")
	t.Logf("diag pools after the second measured batch: %s; at %.1f s", diagPools(t, s), time.Since(began).Seconds())
	diagBatch(t, "second measured batch", last, second)
	t.Logf("diag runs by case: warming %s | settling %s | measured %s | second %s", warmed.words(soakTally{}), settledTally.words(warmed),
		lastTally.words(settledTally), driver.tally().words(lastTally))
	t.Logf("diag goroutines: server %d, %d, %d (goleak %.300s | %.300s); agent %d, %d, %d (goleak %.300s | %.300s)",
		settled.server.goroutines, last.server.goroutines, second.server.goroutines, last.server.verdict, second.server.verdict,
		settled.agent.goroutines, last.agent.goroutines, second.agent.goroutines, last.agent.verdict, second.agent.verdict)
	t.Logf("diag readings took: settled %s | last %s | second %s", settled.tookWords, last.tookWords, second.tookWords)
}

func heapRoomsUncached(read *profile.Profile, index int) heapProfile {
	var heap heapProfile
	byRoom := map[string]int64{}
	for _, sample := range read.Sample {
		value := sample.Value[index]
		heap.total += value
		for _, location := range sample.Location {
			matched := ""
			for _, line := range location.Line {
				if line.Function != nil && runBoundsRooms.MatchString(line.Function.Name) {
					matched = line.Function.Name
					break
				}
			}
			if matched != "" {
				heap.rooms += value
				byRoom[matched] += value
				break
			}
		}
	}
	names := slices.SortedFunc(maps.Keys(byRoom), func(a, b string) int { return int(byRoom[b] - byRoom[a]) })
	var top []string
	for _, name := range names[:min(3, len(names))] {
		top = append(top, fmt.Sprintf("%s %d MiB", name, byRoom[name]>>20))
	}
	heap.roomsTop = strings.Join(top, ", ")
	return heap
}

func TestZZHeapRoomsMemo(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(os.Getenv("SOAK_DIAG_PROFILES"), "*.pb.gz"))
	if len(files) == 0 {
		t.Fatal("no saved heap profiles")
	}
	for _, name := range files {
		file, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		read, err := profile.Parse(file)
		_ = file.Close()
		if err != nil {
			t.Fatal(err)
		}
		index := slices.IndexFunc(read.SampleType, func(v *profile.ValueType) bool { return v.Type == "inuse_space" })
		at := time.Now()
		before := heapRoomsUncached(read, index)
		old := time.Since(at)
		at = time.Now()
		after := heapRooms(read, index)
		now := time.Since(at)
		t.Logf("proof %s: %d samples, %d locations, %d functions; before: total %d, rooms %d, top %q, in %v; after: total %d, rooms %d, top %q, in %v; equal %v",
			filepath.Base(name), len(read.Sample), len(read.Location), len(read.Function), before.total, before.rooms, before.roomsTop, old.Round(time.Millisecond),
			after.total, after.rooms, after.roomsTop, now.Round(time.Millisecond), before == after)
		if before != after {
			t.Errorf("%s: the cached rooms %+v differ from the uncached %+v", name, after, before)
		}
	}
}
