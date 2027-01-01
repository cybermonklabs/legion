//go:build testhooks

package testserver

import (
	"context"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func AuthCounts(t *testing.T, registry *metrics.Registry) map[core.AuthCredentialForTest]int64 {
	t.Helper()
	counts := map[core.AuthCredentialForTest]int64{}
	prefix := requestkit.AuthSecondsMetricForTest + `_count{credential="`
	for line := range strings.Lines(apitest.Scrape(t, registry)) {
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		label, count, ok := strings.Cut(strings.TrimSpace(rest), `"} `)
		if !ok {
			t.Fatalf("read the series' count line %q: it is not %s<label>\"} <count>", line, prefix)
		}
		value, err := strconv.ParseInt(count, 10, 64)
		if err != nil {
			t.Fatalf("read the series' count line %q: %v", line, err)
		}
		counts[core.AuthCredentialForTest(label)] = value
	}
	return counts
}

func AuthSum(t *testing.T, registry *metrics.Registry, label core.AuthCredentialForTest) float64 {
	t.Helper()
	prefix := requestkit.AuthSecondsMetricForTest + `_sum{credential="` + string(label) + `"} `
	for line := range strings.Lines(apitest.Scrape(t, registry)) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			sum, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("read the series' sum line %q: %v", line, err)
			}
			return sum
		}
	}
	return 0
}

func RequireAuthMoved(t *testing.T, what string, before, after, want map[core.AuthCredentialForTest]int64) {
	t.Helper()
	if moved := AuthMoved(before, after); !maps.Equal(moved, want) {
		t.Errorf("%s moved the series' counts by %v, want %v", what, moved, want)
	}
}

func AuthMoved(before, after map[core.AuthCredentialForTest]int64) map[core.AuthCredentialForTest]int64 {
	moved := map[core.AuthCredentialForTest]int64{}
	for label, count := range after {
		if by := count - before[label]; by != 0 {
			moved[label] = by
		}
	}
	return moved
}

func AuthSpent(timed *core.AuthTimeForTest) (time.Duration, int, core.AuthCredentialForTest) {
	core.AuthTimeMuForTest(timed).Lock()
	defer core.AuthTimeMuForTest(timed).Unlock()
	return core.AuthTimeSpentForTest(timed), core.AuthTimeOpenForTest(timed), core.AuthTimeCredentialForTest(timed)
}

func InARequest(ctx context.Context, _ *pgx.Conn) bool {
	_, taken := ctx.Value(core.AuthTimeKeyForTest{}).(*core.AuthTimeForTest)
	return taken
}
