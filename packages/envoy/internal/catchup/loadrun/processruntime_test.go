//go:build catchupload

package loadrun

import (
	"encoding/json"
	"math"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"testing"
	"time"
)

func readingAfter(at time.Time, collections int64, waits ...uint64) runtimeReading {
	reading := runtimeReading{
		at:            at,
		collections:   debug.GCStats{NumGC: collections},
		runnableWaits: &metrics.Float64Histogram{Counts: waits, Buckets: []float64{math.Inf(-1), 0, .001, .25, math.Inf(1)}},
	}
	for age := range min(collections, 256) {
		cycle := collections - age
		reading.collections.Pause = append(reading.collections.Pause, time.Duration(cycle)*time.Millisecond)
		reading.collections.PauseEnd = append(reading.collections.PauseEnd, at.Add(-time.Duration(age)*time.Millisecond))
	}
	return reading
}

func TestCollectionsAreRecordedOnceAndForgottenOnesAreCounted(t *testing.T) {
	at := time.Date(2026, time.December, 27, 9, 33, 54, 0, time.UTC)
	began := readingAfter(at, 10, 0, 0, 0, 0)
	second := readingAfter(at.Add(time.Second), 13, 0, 0, 0, 0)
	quiet := readingAfter(at.Add(2*time.Second), 13, 0, 0, 0, 0)
	flood := readingAfter(at.Add(3*time.Second), 300, 0, 0, 0, 0)
	var process ProcessRuntime
	process.observe(0, began, second)
	want := []Collection{
		{Cycle: 11, PausesEnded: at.Add(998 * time.Millisecond), PauseSeconds: .011},
		{Cycle: 12, PausesEnded: at.Add(999 * time.Millisecond), PauseSeconds: .012},
		{Cycle: 13, PausesEnded: at.Add(time.Second), PauseSeconds: .013},
	}
	if !slices.Equal(process.Collections, want) || process.LostCollections != 0 {
		t.Fatalf("recorded collections %+v and %d lost, want %+v and none", process.Collections, process.LostCollections, want)
	}
	process.observe(1, second, quiet)
	process.observe(2, quiet, flood)
	if len(process.Collections) != 3+256 || process.Collections[3].Cycle != 45 || process.Collections[258].Cycle != 300 || process.LostCollections != 31 {
		t.Fatalf("287 collections in one second recorded %d in all and %d lost, want 259 and 31", len(process.Collections), process.LostCollections)
	}
	var counts, lost []int64
	for _, observed := range process.Seconds {
		counts, lost = append(counts, observed.Collections), append(lost, observed.LostCollections)
	}
	if !slices.Equal(counts, []int64{3, 0, 287}) || !slices.Equal(lost, []int64{0, 0, 31}) {
		t.Fatalf("collections by second are %v with %v lost, want [3 0 287] with [0 0 31]", counts, lost)
	}
	if !process.Ended.Equal(flood.at) {
		t.Fatalf("the observation ended at %s, want %s", process.Ended, flood.at)
	}
}

func TestTheLongestTimedWaitIsReportedAsTheBucketThatHoldsIt(t *testing.T) {
	at := time.Now()
	readings := []runtimeReading{
		readingAfter(at, 0, 1, 8, 2, 0),
		readingAfter(at, 0, 1, 9, 5, 0),
		readingAfter(at, 0, 1, 12, 5, 0),
		readingAfter(at, 0, 1, 12, 5, 0),
		readingAfter(at, 0, 1, 13, 5, 1),
		readingAfter(at, 0, 1, 14, 5, 1),
	}
	var process ProcessRuntime
	for i := range readings[1:] {
		process.observe(i, readings[i], readings[i+1])
	}
	want := []string{
		`{"timed":4,"longest_at_least_seconds":0.001,"longest_below_seconds":0.25}`,
		`{"timed":3,"longest_at_least_seconds":0,"longest_below_seconds":0.001}`,
		`{"timed":0,"longest_at_least_seconds":0}`,
		`{"timed":2,"longest_at_least_seconds":0.25}`,
		`{"timed":1,"longest_at_least_seconds":0,"longest_below_seconds":0.001}`,
	}
	for i, second := range process.Seconds {
		if got := string(must(json.Marshal(second.RunnableWaits))); got != want[i] {
			t.Errorf("second %d reports waits %s, want %s", i, got, want[i])
		}
	}
	if got := string(must(json.Marshal(process.RunnableWaits))); got != `{"timed":10,"longest_at_least_seconds":0.25}` {
		t.Errorf("the run reports waits %s, want the unbounded bucket of its fourth second", got)
	}
}

func TestTheProcessRuntimeObservesARealCollection(t *testing.T) {
	before := time.Now().Add(-time.Second)
	began := readRuntime()
	runtime.GC()
	var process ProcessRuntime
	process.observe(0, began, readRuntime())
	if len(process.Collections) == 0 || process.LostCollections != 0 {
		t.Fatalf("a forced collection left %d recorded and %d lost", len(process.Collections), process.LostCollections)
	}
	for _, collection := range process.Collections {
		if collection.Cycle <= began.collections.NumGC || collection.PauseSeconds <= 0 || collection.PausesEnded.Before(before) || collection.PausesEnded.After(time.Now().Add(time.Second)) {
			t.Errorf("a forced collection is recorded as %+v", collection)
		}
	}
	if process.Seconds[0].CollectorCPUSeconds <= 0 {
		t.Errorf("a forced collection used %f estimated CPU seconds", process.Seconds[0].CollectorCPUSeconds)
	}
	text := string(must(json.Marshal(Report{ProcessRuntime: process})))
	if !strings.Contains(text, `"process_runtime":{`) || strings.Contains(string(must(json.Marshal(Report{}))), "process_runtime") {
		t.Errorf("the report does not carry its process observations only where it has them: %s", text)
	}
}
