package main

import (
	"strconv"
	"strings"
	"testing"
)

func metricSample(t *testing.T, body, series string) float64 {
	t.Helper()
	for line := range strings.Lines(body) {
		name, value, found := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !found || name != series {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatalf("the sample %q: %v", line, err)
		}
		return parsed
	}
	return 0
}
