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
// for TestAnOlderBuildServesOverANewerStoreSchema, then the stamped builds for
// TestAProcessStartedWhileNATSIsDownServesAndConnectsLater and
// TestMergeGroupCancelInTwoDispatchProcesses, so the builds can run beside the serial tests but
// not beside each other. Each test takes its binary from cmdtest's memo, waits there for a build
// still in flight, or builds it itself if it asks first. It also starts the shared App-key fixture
// when one of the merge-group cancel's three process tests is selected.
// The returned function waits for every started build and the key generation to finish.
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
			// Each test that takes the keys reads the memo's error too, and fails on it.
			_, _ = groupCancelKeyPair()
		}()
		waitKeys = func() { <-made }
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
	var stamped []cmdtest.Command
	if selectedTopLevel("TestAProcessStartedWhileNATSIsDownServesAndConnectsLater") {
		stamped = append(stamped, cmdtest.StampedCommand("envoy-dispatch-nats-down", natsDownCommit))
	}
	if selectedTopLevel("TestMergeGroupCancelInTwoDispatchProcesses") {
		stamped = append(stamped, cmdtest.StampedCommand("envoy-dispatch-merge-group-cancel", groupCancelCommit))
	}
	if len(stamped) == 0 {
		return func() {
			waitNewer()
			waitKeys()
		}
	}
	// A queued build can start while a serial test has changed the process's environment.
	// Capture the environment before any test, so parallel callers name the same memoised build
	// after the serial tests restore it.
	env := os.Environ()
	for i := range stamped {
		stamped[i].Env = env
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		waitNewer()
		for _, command := range stamped {
			cmdtest.StartBuild(command)()
		}
	}()
	return func() {
		<-done
		waitKeys()
	}
}

// eagerDispatchBuiltTemplates names the templates to prepare before their selected tests run.
func eagerDispatchBuiltTemplates() []storetest.Built {
	if selectedTopLevel("TestDispatchBootFillsIssueSessionsBeforeItStartsAReader") {
		return []storetest.Built{issueSessionsBootTemplate}
	}
	return nil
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
