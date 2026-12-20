package redeliver_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel).
//
// It gives the package both harnesses: testnats.Main runs the tests and shuts down the one
// NATS server they share, each test in a JetStream account of its own (openState), and
// storetest.Run then drops the databases they cloned.
//
// The shared fake's App key (githubtest.Key) is made here too, before any test runs, so no test's
// own time carries it. An error making it stays with the key, and fails each test whose harness
// asks for it (newHarnessWithoutClient).
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	githubtest.WarmKey()
	os.Exit(storetest.Run(func() int { return testnats.Main(m) }))
}
