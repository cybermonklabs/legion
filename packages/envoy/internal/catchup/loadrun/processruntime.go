//go:build catchupload

package loadrun

import (
	"math"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

// ProcessRuntime is what the Go runtime reports of the load program's own process, which offers
// the load and runs every catch-up replica, between Started and Ended. The NATS members are other
// processes, and none of their collections or waits is here. Collections holds each completed
// garbage collection that the runtime still remembered at the next measured second, and
// LostCollections counts those it had already forgotten.
type ProcessRuntime struct {
	Started         time.Time       `json:"started"`
	Ended           time.Time       `json:"ended"`
	Collections     []Collection    `json:"collections"`
	LostCollections int64           `json:"lost_collections"`
	RunnableWaits   RunnableWaits   `json:"runnable_waits"`
	Seconds         []RuntimeSecond `json:"seconds"`
}

// Collection is one completed garbage collection. PauseSeconds is the sum of its stop-the-world
// pauses, and PausesEnded is when the last of them ended. The runtime publishes no start of a
// collection, so the time its concurrent phase took is not known here.
type Collection struct {
	Cycle        int64     `json:"cycle"`
	PausesEnded  time.Time `json:"pauses_ended"`
	PauseSeconds float64   `json:"pause_seconds"`
}

// RunnableWaits bounds the longest time a goroutine was ready to run and had no CPU. The runtime
// times about one in eight of a goroutine's waits and keeps them only as histogram buckets, so
// Timed counts the timed waits alone. The longest of those lasted at least LongestAtLeastSeconds
// and less than LongestBelowSeconds, which is absent where the bucket has no upper limit. A wait
// that the runtime did not time may have been longer.
type RunnableWaits struct {
	Timed                 uint64   `json:"timed"`
	LongestAtLeastSeconds float64  `json:"longest_at_least_seconds"`
	LongestBelowSeconds   *float64 `json:"longest_below_seconds,omitempty"`
}

// RuntimeSecond is the runtime's change over one measured second, read at At. CollectorCPUSeconds
// is the runtime's own estimate of the CPU time that garbage collection used, which the runtime
// states is an overestimate and adds as a collection ends.
type RuntimeSecond struct {
	Index               int           `json:"second"`
	At                  time.Time     `json:"at"`
	Collections         int64         `json:"collections"`
	LostCollections     int64         `json:"lost_collections"`
	CollectorCPUSeconds float64       `json:"collector_cpu_seconds"`
	RunnableWaits       RunnableWaits `json:"runnable_waits"`
}

type runtimeReading struct {
	at                  time.Time
	collections         debug.GCStats
	collectorCPUSeconds float64
	runnableWaits       *metrics.Float64Histogram
}

func readRuntime() runtimeReading {
	reading := runtimeReading{at: time.Now()}
	debug.ReadGCStats(&reading.collections)
	samples := []metrics.Sample{{Name: "/cpu/classes/gc/total:cpu-seconds"}, {Name: "/sched/latencies:seconds"}}
	metrics.Read(samples)
	reading.collectorCPUSeconds = samples[0].Value.Float64()
	reading.runnableWaits = samples[1].Value.Float64Histogram()
	return reading
}

func (p *ProcessRuntime) observe(index int, previous, next runtimeReading) {
	p.Ended = next.at
	completed := next.collections.NumGC - previous.collections.NumGC
	remembered := min(completed, int64(len(next.collections.Pause)))
	for age := remembered - 1; age >= 0; age-- {
		p.Collections = append(p.Collections, Collection{
			Cycle:        next.collections.NumGC - age,
			PausesEnded:  next.collections.PauseEnd[age],
			PauseSeconds: next.collections.Pause[age].Seconds(),
		})
	}
	p.LostCollections += completed - remembered
	waits := runnableWaits(previous.runnableWaits, next.runnableWaits)
	if waits.Timed > 0 && waits.LongestAtLeastSeconds >= p.RunnableWaits.LongestAtLeastSeconds {
		p.RunnableWaits.LongestAtLeastSeconds = waits.LongestAtLeastSeconds
		p.RunnableWaits.LongestBelowSeconds = waits.LongestBelowSeconds
	}
	p.RunnableWaits.Timed += waits.Timed
	p.Seconds = append(p.Seconds, RuntimeSecond{
		Index:               index,
		At:                  next.at,
		Collections:         completed,
		LostCollections:     completed - remembered,
		CollectorCPUSeconds: next.collectorCPUSeconds - previous.collectorCPUSeconds,
		RunnableWaits:       waits,
	})
}

func runnableWaits(previous, next *metrics.Float64Histogram) RunnableWaits {
	var waits RunnableWaits
	for bucket, count := range next.Counts {
		timed := count - previous.Counts[bucket]
		if timed == 0 {
			continue
		}
		waits.Timed += timed
		waits.LongestAtLeastSeconds = max(0, next.Buckets[bucket])
		waits.LongestBelowSeconds = nil
		if below := next.Buckets[bucket+1]; !math.IsInf(below, 1) {
			waits.LongestBelowSeconds = &below
		}
	}
	return waits
}
