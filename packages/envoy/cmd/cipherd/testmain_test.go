package main

import (
	"context"
	"flag"
	"net/http"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cipherdTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Each parallel test has a database of its own on the broker's test server
// (storetest.URL) and starts broker processes with pools of their own on it, so go test's default
// of GOMAXPROCS, four on CI's runner and hundreds on a dev box, would there open more connections
// than the server allows. Four is the runner's own count, the one the package's times were measured
// at (docs/testing/a-test-in-the-brokers-requests-api-or-cmdcipherd-package-runs-beside-the-others.md, "A test in the broker's requests, api or cmd/cipherd package runs beside the
// others").
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const cipherdTestParallelism = 4

// Test requests share an owned pool, so closing an unrelated httptest server cannot retire its
// idle connections. Keep DefaultTransport concrete and unchanged for production client setup.
var (
	brokerTransport = http.DefaultTransport.(*http.Transport).Clone()
	brokerHTTP      = &http.Client{Transport: brokerTransport}
)

// TestMain sets the package's default parallelism, then removes built binaries and closes the
// process-owned HTTP pool after all tests return.
func TestMain(m *testing.M) {
	if code, target := migrationDisposalRole(); target {
		os.Exit(code)
	}
	if err := flag.Set("test.parallel", strconv.Itoa(cipherdTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	code := cmdtest.Run(func() int { return pgcluster.Main(m) })
	brokerTransport.CloseIdleConnections()
	os.Exit(code)
}

// callContext is the context one call of a test runs on: it ends where every wait gives up
// (testwait.GiveUpAt) or when t ends, and its caller cancels it on return so a helper polled
// inside a wait leaves no timer armed and registers no cleanup per tick, as testwait.Context
// would.
func callContext(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return context.WithDeadline(t.Context(), end)
	}
	return t.Context(), func() {}
}
