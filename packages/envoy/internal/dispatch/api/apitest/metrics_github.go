//go:build testhooks

package apitest

import (
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func GitHubSnippetWaitValue(t *testing.T, registry *metrics.Registry, suffix, labels string) float64 {
	t.Helper()
	text := Scrape(t, registry)
	prefix := "envoy_dispatch_github_snippet_wait_seconds" + suffix + "{" + labels + "} "
	for line := range strings.Lines(text) {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), prefix); found {
			got, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("read %s: %v", line, err)
			}
			return got
		}
	}
	t.Fatalf("/metrics has no sample %s:\n%s", prefix, text)
	return 0
}
