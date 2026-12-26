package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const lazyTemplatesEnv = "DISPATCH_TEST_LAZY_TEMPLATES"

var startWatch = flag.Duration("startwatch", 0, "watch the durable-refusal and JetStream-unavailable listeners stay live and unready for this duration after their first refusal or answer (0 disables)")

func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	lazyTemplates, lazy := os.LookupEnv(lazyTemplatesEnv)
	if lazy && lazyTemplates != "1" {
		fmt.Fprintf(os.Stderr, "%s=%q is invalid; set 1 or leave it unset\n", lazyTemplatesEnv, lazyTemplates)
		os.Exit(1)
	}
	if err := flag.Set("test.parallel", strconv.Itoa(listenerTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(cmdtest.Run(func() int {
		return dispatchstoretest.RunProcesses(0, 0, func(int) int { return testnats.Main(m) }, !lazy)
	}))
}
