//go:build testhooks

package apitest

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/metrics"
)

func CommittedCounts(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	prefix := events.CommittedMetric + `{type="`
	for line := range strings.SplitSeq(Scrape(t, registry), "\n") {
		rest, found := strings.CutPrefix(line, prefix)
		if !found {
			continue
		}
		eventType, value, found := strings.Cut(rest, `"} `)
		if !found {
			t.Fatalf("the sample %q", line)
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the sample %q: %v", line, err)
		}
		counts[eventType] = count
	}
	return counts
}
