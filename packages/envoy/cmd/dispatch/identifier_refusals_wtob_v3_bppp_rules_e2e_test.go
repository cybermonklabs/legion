//go:build e2e

package main

import (
	"maps"
	"strings"
	"testing"
)

// TestIdentifierWToBListV3EntriesBToH holds the B-to-H bindings list v3 entries state where the
// outputs cases' configuration makes them (r4OutputsMetricsConfig).
func TestIdentifierWToBListV3EntriesBToH(t *testing.T) {
	t.Parallel()
	t.Run("WB-86", wtobV3TestWB86BToH)
}

// wtobV3TestWB86BToH holds each side's github_rate publication counts, in a B-to-H comparison of
// two metrics scrapes, to a whole number of 0 or more on its own side, never to the other's: two
// sides whose counts differ compare equal, the three label sets stay compared, and each near miss
// fails at its series.
func wtobV3TestWB86BToH(t *testing.T) {
	series := func(result string) string { return wtobWB86Family + `{result="` + result + `"}` }
	const common = `envoy_dispatch_outbox_published_total{topic="notifications"}`
	side := func(role string, win identifierTimeWindow, samples map[string]string) r4Observation {
		attrs := map[string]any{}
		for name, value := range samples {
			attrs[name] = value
		}
		return r4Observation{Role: role, Window: win, Logs: map[string][]r4LogEntry{r4OutputsMetricsStream: {{Attrs: attrs, Window: win}}}}
	}
	b := map[string]string{common: "3", series("stored"): "4", series("duplicate"): "0", series("failed"): "0"}
	h := map[string]string{common: "3", series("stored"): "9", series("duplicate"): "1", series("failed"): "2"}
	compare := func(h map[string]string, bind bool) identifierComparisonResult {
		left, right := side("B", wtobFxLWin, b), side("H", wtobFxRWin, h)
		var cfg r4ComparisonConfig
		if bind {
			r4OutputsMetricsConfig(&cfg, left, right)
		}
		return compareR4BToH(left, right, cfg)
	}
	if res := compare(h, true); !res.Equal {
		t.Fatalf("counts each side holds as whole numbers of 0 or more must compare equal: %v", res.Differences)
	}
	with := func(name, value string) map[string]string {
		out := maps.Clone(h)
		if value == "" {
			delete(out, name)
		} else {
			out[name] = value
		}
		return out
	}
	for _, tc := range []struct {
		name, series string
		h            map[string]string
		bind         bool
		want         string
	}{
		{"a value compared across in B-to-H", series("stored"), h, false, ""},
		{"a value that is no whole number", series("stored"), with(series("stored"), "1.5"), true, `WB-86: right's count "1.5"`},
		{"a value below 0", series("failed"), with(series("failed"), "-1"), true, `WB-86: right's count "-1"`},
		{"a missing result", series("duplicate"), with(series("duplicate"), ""), true, "presence mismatch"},
		{"another result", series("dropped"), with(series("dropped"), "0"), true, "presence mismatch"},
		{"another series differing", common, with(common, "4"), true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := compare(tc.h, tc.bind)
			at := "log:" + r4OutputsMetricsStream + "[0]." + tc.series + " "
			if res.Equal || !wtobV3DiffersNaming(res.Differences, at, tc.want) {
				t.Fatalf("must fail at %s naming %q: %v", at, tc.want, res.Differences)
			}
		})
	}
}

// wtobV3DiffersNaming reports whether one of differences names both at and want.
func wtobV3DiffersNaming(differences []string, at, want string) bool {
	for _, d := range differences {
		if strings.Contains(d, at) && strings.Contains(d, want) {
			return true
		}
	}
	return false
}
