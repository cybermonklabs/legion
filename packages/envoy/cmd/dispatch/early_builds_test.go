package main

import (
	"flag"
	"fmt"
	"os"
	"regexp"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// startDispatchEarlyBuilds starts the builds likely to be needed (selectedTopLevel): the overlay
// for TestAnOlderBuildServesOverANewerStoreSchema, then the stamped build shared by
// TestAProcessStartedWhileNATSIsDownServesAndConnectsLater and
// TestNativeReceiptServerEmissionAndReaderSmoke, then the stamped build for
// TestMergeGroupCancelInTwoDispatchProcesses, then the native-receipt reader when that smoke is
// selected, so the builds can run beside the serial tests but not beside each other. Each test
// takes its binary from cmdtest's memo, waits there for a build still in flight, or builds it
// itself if it asks first. When one of the merge-group cancel's three process tests is selected,
// it warms both shared App keys before returning, so their generation precedes every timed test.
// The returned function waits for every started build to finish.
func startDispatchEarlyBuilds() func() {
	// Without a database URL, these tests skip at storetest.Open before they ask for a binary.
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		return func() {}
	}
	waitKeys := func() {}
	if selectedTopLevel("TestMergeGroupCancelInTwoDispatchProcesses") ||
		selectedTopLevel("TestMergeGroupCancelDisabledMakesNoCalls") ||
		selectedTopLevel("TestMergeGroupCancelOffWithoutThePrimaryAppKey") {
		made := make(chan struct{})
		go func() {
			defer close(made)
			// Each test that takes the keys reads the cached error and fails on it.
			githubtest.WarmKey()
			githubtest.WarmOtherKey()
		}()
		waitKeys = func() { <-made }
	}
	defer waitKeys()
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
	var builds []cmdtest.Command
	if selectedTopLevel("TestAProcessStartedWhileNATSIsDownServesAndConnectsLater") || receiptSmoke {
		builds = append(builds, cmdtest.StampedCommand("dispatchd-test-nats-down", natsDownCommit, "-tags=testhooks"))
	}
	if selectedTopLevel("TestMergeGroupCancelInTwoDispatchProcesses") {
		builds = append(builds, cmdtest.StampedCommand("dispatchd-test-merge-group-cancel", groupCancelCommit, "-tags=testhooks"))
	}
	if receiptSmoke {
		builds = append(builds, nativeReceiptReaderCommand())
	}
	if len(builds) == 0 {
		return waitNewer
	}
	// A queued build can start while a serial test has changed the process's environment.
	// Capture the environment before any test, so parallel callers name the same memoised build
	// after the serial tests restore it.
	env := os.Environ()
	for i := range builds {
		builds[i].Env = env
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		waitNewer()
		for _, command := range builds {
			cmdtest.StartBuild(command)()
		}
	}()
	return func() {
		<-done
	}
}

// selectedTopLevel selects early builds and fixtures by matching the whole run and skip regexps
// against the top-level test name, without applying testing's subtest matching rules.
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
