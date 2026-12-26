package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const checkoutBuildsEnv = "DISPATCH_CHECKOUT_BUILDS"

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

func startDispatchEarlyBuilds() func() {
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
		builds = append(builds, cmdtest.StampedCommand("envoy-dispatch-nats-down", natsDownCommit, serverTag))
	}
	if selectedTopLevel("TestMergeGroupCancelInTwoDispatchProcesses") {
		builds = append(builds, cmdtest.StampedCommand("envoy-dispatch-merge-group-cancel", groupCancelCommit, serverTag))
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

var selectedShardTests = sync.OnceValue(func() map[string]bool {
	path := os.Getenv("GO_TEST_SHARD_TESTS")
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		panic(fmt.Sprintf("read this shard's test names: %v", err))
	}
	names := make(map[string]bool)
	for name := range strings.Lines(string(data)) {
		names[strings.TrimSpace(name)] = true
	}
	return names
})

func selectedTopLevel(name string) bool {
	if flag.Lookup("test.list").Value.String() != "" || flag.Lookup("test.count").Value.String() == "0" {
		return false
	}
	if names := selectedShardTests(); names != nil && !names[name] {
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
