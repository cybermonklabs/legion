package main

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// withPostgres runs run, the package's tests and their stores' teardown. The natslive build gives
// it the broker's Postgres (testmain_natslive_test.go); every other build runs run alone.
var withPostgres = func(run func() int) int { return run() }

// TestMain sets the package's default -parallel (listenerTestParallelism), and removes the NATS
// server the package's tests share (testnats.Main), inside Dispatch's storetest.Run, which drops
// the databases the dispatch_resolution rows open (migratedDispatchDatabase), inside
// withPostgres, inside cmdtest.Run, which removes the binaries they built in every build.
func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	if err := flag.Set("test.parallel", strconv.Itoa(listenerTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(cmdtest.Run(func() int {
		return withPostgres(func() int {
			return dispatchstoretest.Run(func() int { return testnats.Main(m) })
		})
	}))
}
