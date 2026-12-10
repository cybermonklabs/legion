package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Empty in untagged binaries; only the disposable tagged initializer sets these.
var controlMutantRun string
var controlMutantTimeout string

// TestMain sets the package's default -parallel (listenerTestParallelism), and removes the NATS
// server the package's tests share (testnats.Main, started with listenerTestAccounts accounts),
// inside Dispatch's storetest.Run, which drops the databases the dispatch_resolution rows open
// (migratedDispatchDatabase), inside cmdtest.Run, which removes the binaries they built in every
// build.
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(listenerTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	flag.Parse()
	if controlMutantRun != "" {
		incoming := flag.Lookup("test.run").Value.String()
		if err := flag.Set("test.run", controlMutantRun); err != nil {
			panic(err)
		}
		fmt.Fprintf(os.Stderr, "CONTROL binary-filter incoming=%q effective=%q at=%s\n", incoming, flag.Lookup("test.run").Value.String(), time.Now().UTC().Format(time.RFC3339Nano))
	}
	if controlMutantTimeout != "" {
		if err := flag.Set("test.timeout", controlMutantTimeout); err != nil {
			panic(err)
		}
		fmt.Fprintf(os.Stderr, "CONTROL binary-timeout setting=%s at=%s\n", flag.Lookup("test.timeout").Value.String(), time.Now().UTC().Format(time.RFC3339Nano))
	}
	if controlMutantRun != "" {
		fmt.Fprintf(os.Stderr, "CONTROL binary-before-harness run=%q skip=%q timeout=%s at=%s\n", flag.Lookup("test.run").Value.String(), flag.Lookup("test.skip").Value.String(), flag.Lookup("test.timeout").Value.String(), time.Now().UTC().Format(time.RFC3339Nano))
	}
	os.Exit(cmdtest.Run(func() int {
		return dispatchstoretest.Run(func() int { return testnats.Main(m, testnats.Accounts(listenerTestAccounts)) })
	}))
}
