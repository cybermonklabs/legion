package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const cipherdTestParallelism = 4

var (
	brokerTransport = http.DefaultTransport.(*http.Transport).Clone()
	brokerHTTP      = &http.Client{Transport: brokerTransport}
)

var runCases = testwait.Run

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(cipherdTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	code := cmdtest.Run(func() int { return runCases(m) })
	brokerTransport.CloseIdleConnections()
	os.Exit(code)
}

// listed runs the tests of a binary only if CIPHERD_RUN_TESTS, where it is set, names each test of file. No other
// binary has the file, so a test that is not named there runs nowhere.
func listed(name, file string) func(*testing.M) int {
	return func(m *testing.M) int {
		if run := strings.Fields(os.Getenv("CIPHERD_RUN_TESTS")); len(run) > 0 {
			for _, test := range regexp.MustCompile(`(?m)^func ((?:Test|Fuzz|Example)\w*)\(`).FindAllStringSubmatch(file, -1) {
				if !slices.Contains(run, test[1]) {
					fmt.Fprintf(os.Stderr, "%s runs nowhere: no list of BUILD.bazel for %s names it\n", test[1], name)
					return 1
				}
			}
		}
		return testwait.Run(m)
	}
}

func callContext(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return context.WithDeadline(t.Context(), end)
	}
	return t.Context(), func() {}
}
