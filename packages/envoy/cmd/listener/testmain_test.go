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

// withNatsliveServers, which the natslive build's init sets (broker_server_live_test.go), runs the
// tests with the servers that build's tests need beside the package's own. It is nil in every
// other build, which runs them as they are.
var withNatsliveServers func(run func() int) int

// TestMain sets the package's default -parallel (listenerTestParallelism), and removes the NATS
// server the package's tests share (testnats.Main), inside Dispatch's storetest.Run, which drops
// the databases the dispatch_resolution rows open (migratedDispatchDatabase), inside the natslive
// build's servers where it has them (withNatsliveServers), inside cmdtest.Run, which removes the
// binaries they built in every build.
func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	if err := flag.Set("test.parallel", strconv.Itoa(listenerTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(cmdtest.Run(func() int {
		run := func() int { return dispatchstoretest.Run(func() int { return testnats.Main(m) }) }
		if withNatsliveServers != nil {
			return withNatsliveServers(run)
		}
		return run()
	}))
}
