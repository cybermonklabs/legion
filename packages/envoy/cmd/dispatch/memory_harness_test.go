//go:build memory

package main

import (
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"syscall"
)

const memoryTestCollectEnv = "DISPATCH_MEMORY_TEST_COLLECT_ON_SIGNAL"
const memoryTestMeasureGCEnv = "DISPATCH_MEMORY_TEST_MEASURE_GOGC"

func init() {
	if os.Getenv(memoryTestServeEnv) == "1" && os.Getenv(memoryTestCollectEnv) == "1" {
		collectOnSignal()
	}
}

func collectOnSignal() {
	measureGC, _ := strconv.Atoi(os.Getenv(memoryTestMeasureGCEnv))
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR1)
	go func() {
		samples := []metrics.Sample{
			{Name: "/gc/cycles/total:gc-cycles"},
			{Name: "/gc/heap/live:bytes"},
			{Name: "/gc/gogc:percent"},
		}
		for range signals {
			if measureGC > 0 {
				debug.SetGCPercent(measureGC)
				measureGC = 0
			}
			debug.FreeOSMemory()
			for {
				metrics.Read(samples)
				number, live := samples[0].Value.Uint64(), samples[1].Value.Uint64()
				gcPercent := int(samples[2].Value.Uint64())
				metrics.Read(samples[:1])
				if samples[0].Value.Uint64() == number {
					fmt.Fprintf(os.Stderr, "memory test: collection %d found %d bytes live at GOGC=%d\n", number, live, gcPercent)
					break
				}
			}
		}
	}()
}
