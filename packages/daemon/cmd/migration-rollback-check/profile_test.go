//go:build cgo

package main

import (
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
	"strconv"
	"time"
)

func init() {
	dir := os.Getenv("SURVEY_PROFILE")
	if dir == "" {
		return
	}
	secs, _ := strconv.Atoi(os.Getenv("SURVEY_PROFILE_SECONDS"))
	f, err := os.Create(dir + "/cpu.out")
	if err != nil {
		panic(err)
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		panic(err)
	}
	go func() {
		time.Sleep(time.Duration(secs) * time.Second)
		pprof.StopCPUProfile()
		f.Close()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		h, _ := os.Create(dir + "/heap.out")
		pprof.Lookup("allocs").WriteTo(h, 0)
		h.Close()
		fmt.Printf("PROFILE written after %ds heap=%dMiB total=%dMiB\n", secs, m.HeapAlloc>>20, m.TotalAlloc>>20)
		os.Exit(3)
	}()
}
