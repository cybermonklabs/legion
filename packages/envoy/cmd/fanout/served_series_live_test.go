//go:build natslive && testhooks

package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/metrics/metricstest"
)

var update = flag.Bool("update", false, "write testdata/served-series.txt from what the program serves now")

// requireListedSeries holds an answer of /metrics, taken while each slice reports its ages, equal to the list
// by which the alert rules are checked.
func requireListedSeries(t *testing.T, answer string) {
	t.Helper()
	served, err := metricstest.ServedSeries(answer)
	if err != nil {
		t.Fatalf("read /metrics: %v, its answer:\n%s", err, answer)
	}
	file := filepath.Join("testdata", "served-series.txt")
	now := strings.Join(served, "\n") + "\n"
	if *update {
		if err := os.WriteFile(file, []byte(now), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(listed) != now {
		t.Errorf("%s holds\n%s\nand the program serves\n%s\ngo test -tags natslive,testhooks -run '^%s$' ./cmd/fanout/ -update writes the list again", file, listed, now, t.Name())
	}
}
