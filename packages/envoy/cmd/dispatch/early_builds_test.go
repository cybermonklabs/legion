package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// checkoutBuildsEnv names, as a runfile, the directory of the builds dispatch_checkout_builds_test
// takes from Bazel rather than building them (checkout_builds.bzl): envoy-dispatch-newer for
// TestAnOlderBuildServesOverANewerStoreSchema, and envoy-dispatch-observations with COMMIT, the
// commit it is stamped with, for TestLegionObservationsProcess. Under go test it is unset, and
// those tests build each in the checkout.
const checkoutBuildsEnv = "DISPATCH_CHECKOUT_BUILDS"

// declaredCheckoutBuild is the path of name in the directory checkoutBuildsEnv names, and false
// where it names none. A directory that is not a runfile, or that holds no name, fails the test
// rather than letting it build.
func declaredCheckoutBuild(t testing.TB, name string) (string, bool) {
	t.Helper()
	dir, declared := os.LookupEnv(checkoutBuildsEnv)
	if !declared {
		return "", false
	}
	root := os.Getenv("TEST_SRCDIR")
	if root == "" || !filepath.IsLocal(filepath.FromSlash(dir)) {
		t.Fatalf("%s=%q must name a runfile under TEST_SRCDIR (%q)", checkoutBuildsEnv, dir, root)
	}
	path := filepath.Join(root, filepath.FromSlash(dir), name)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the declared build %s that %s names: %v", name, checkoutBuildsEnv, err)
	}
	return path, true
}

// startDispatchEarlyBuilds starts the builds likely to be needed (selectedTopLevel): the overlay
// for TestAnOlderBuildServesOverANewerStoreSchema where checkoutBuildsEnv declares none, then the
// stamped build shared by TestAProcessStartedWhileNATSIsDownServesAndConnectsLater and
// TestNativeReceiptServerEmissionAndReaderSmoke, then the stamped build for
// TestMergeGroupCancelInTwoDispatchProcesses, then the native-receipt reader when that smoke is
// selected, so the builds can run beside the serial tests but not beside each other. Each test
// takes its binary from cmdtest's memo, waits there for a build still in flight, or builds it
// itself where it asks first; a test that asks while its build still runs under nice stops that
// build, which runs again without nice from what the stopped build left in the build cache, and
// waits for it (cmdtest's builtBinary.ask). It also starts the shared App-key fixture when one of
// the merge-group cancel's three process tests is selected.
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
	if _, declared := os.LookupEnv(checkoutBuildsEnv); !declared && selectedTopLevel("TestAnOlderBuildServesOverANewerStoreSchema") {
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
		builds = append(builds, cmdtest.StampedCommand("envoy-dispatch-nats-down", natsDownCommit))
	}
	if selectedTopLevel("TestMergeGroupCancelInTwoDispatchProcesses") {
		builds = append(builds, cmdtest.StampedCommand("envoy-dispatch-merge-group-cancel", groupCancelCommit))
	}
	if receiptSmoke {
		builds = append(builds, nativeReceiptReaderCommand())
	}
	if len(builds) == 0 {
		return func() {
			waitNewer()
			waitKeys()
		}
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
		waitKeys()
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
