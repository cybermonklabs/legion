package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io/fs"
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

// listed runs the tests of a binary only if CIPHERD_RUN_TESTS, where it is set, names each test of files. No other
// binary has these files, so a test that is not named there runs nowhere.
func listed(files embed.FS) func(*testing.M) int {
	return func(m *testing.M) int {
		if run := strings.Fields(os.Getenv("CIPHERD_RUN_TESTS")); len(run) > 0 {
			if err := fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				text, err := files.ReadFile(name)
				for _, test := range regexp.MustCompile(`(?m)^func ((?:Test|Fuzz|Example)\w*)\(`).FindAllSubmatch(text, -1) {
					if !slices.Contains(run, string(test[1])) {
						return fmt.Errorf("%s runs nowhere: no list of BUILD.bazel for %s names it", test[1], name)
					}
				}
				return err
			}); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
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
