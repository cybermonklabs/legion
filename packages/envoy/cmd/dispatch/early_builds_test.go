package main

import (
	"flag"
	"fmt"
	"os"
	"regexp"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// startDispatchEarlyBuilds starts the builds likely to be needed (selectedTopLevel): the overlay
// for TestAnOlderBuildServesOverANewerStoreSchema, then the stamped build shared by the NATS-down
// and native-receipt smoke tests, then the native-receipt reader when that smoke is selected.
// The builds run beside the serial tests but not beside each other. Each test takes its binary
// from cmdtest's memo, waits there for a build still in flight, or builds it itself if it asks
// first. The returned function waits until every started build has ended.
func startDispatchEarlyBuilds() func() {
	// Without a database URL, these tests skip at storetest.Open before they ask for a binary.
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		return func() {}
	}
	waitNewer := func() {}
	if selectedTopLevel("TestAnOlderBuildServesOverANewerStoreSchema") {
		command, err := newerBuildCommand()
		if err != nil {
			fmt.Fprintf(os.Stderr, "prepare the newer build's overlay: %v\n", err)
		} else {
			waitNewer = cmdtest.StartBuild(command)
		}
	}
	receiptSmoke := selectedTopLevel("TestNativeReceiptServerEmissionAndReaderSmoke")
	if !selectedTopLevel("TestAProcessStartedWhileNATSIsDownServesAndConnectsLater") &&
		!receiptSmoke {
		return waitNewer
	}
	stamped := cmdtest.StampedCommand("envoy-dispatch-nats-down", natsDownCommit)
	// The stamped build starts once the overlay build ends, which can be while a serial test has
	// set a variable of the process's environment; the environment read here, before any test, is
	// the one the parallel tests read again once the serial tests have restored it, so both requests
	// name the same build. The reader follows the same rule.
	env := os.Environ()
	stamped.Env = env
	done := make(chan struct{})
	go func() {
		defer close(done)
		waitNewer()
		cmdtest.StartBuild(stamped)()
		if receiptSmoke {
			reader := nativeReceiptReaderCommand()
			reader.Env = env
			cmdtest.StartBuild(reader)()
		}
	}()
	return func() { <-done }
}

// selectedTopLevel decides whether to start an early build by matching the whole run and skip
// regexps against the top-level test name, without applying testing's subtest matching rules.
func selectedTopLevel(name string) bool {
	if flag.Lookup("test.list").Value.String() != "" || flag.Lookup("test.count").Value.String() == "0" {
		return false
	}
	if run := flag.Lookup("test.run").Value.String(); run != "" {
		matches, err := regexp.MatchString(run, name)
		if err != nil || !matches {
			return false
		}
	}
	if skip := flag.Lookup("test.skip").Value.String(); skip != "" {
		matches, err := regexp.MatchString(skip, name)
		return err == nil && !matches
	}
	return true
}
