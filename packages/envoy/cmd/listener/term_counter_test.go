package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func termCounter(t *testing.T, met *metrics.Registry, name, labels string) int64 {
	t.Helper()
	value, err := readTermCounter(metricsScrape(t, met.Handler()), name, labels)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func readTermCounter(text, name, labels string) (int64, error) {
	if !strings.Contains(text, "# TYPE "+name+" counter\n") {
		return 0, fmt.Errorf("/metrics has no counter %s", name)
	}
	prefix := name + labels + " "
	var value int64
	found := false
	for line := range strings.Lines(text) {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		if found {
			return 0, fmt.Errorf("/metrics has two samples of %s%s", name, labels)
		}
		found = true
		var err error
		value, err = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, prefix)), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("read %s%s: %w", name, labels, err)
		}
	}
	return value, nil
}
