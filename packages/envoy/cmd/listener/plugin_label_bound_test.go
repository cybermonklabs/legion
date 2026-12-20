package main

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestPluginFormsAndSharedCombinationLimit(t *testing.T) {
	// Not parallel: logtest.SetDefault captures the process logger.
	for _, scenario := range []string{"forms", "combinations"} {
		t.Run(scenario, func(t *testing.T) {
			var logs logtest.Recorder
			logtest.SetDefault(t, &logs)
			met := metrics.New()
			census := newCensusSeries(met)
			pair := func(plugin, version string, count int64) metrics.GaugeSample {
				return metrics.GaugeSample{Labels: [][2]string{{"plugin", plugin}, {"plugin_version", version}}, Value: count}
			}
			var live []metrics.GaugeSample
			registerBindingContributions(met, func() []metrics.GaugeSample { return live }, func() (int64, bool) { return 0, true })
			register := func(plugin, version string) {
				census.registered(&listenerwire.SubscribeRequest{Plugin: plugin, PluginVersion: version}, 1)
			}
			remaining, overflow := 1024, float64(1)
			register("other", "other")
			if scenario == "forms" {
				register("bad\x01plugin", "valid")
				register("valid", strings.Repeat("v", 65))
				register("bad\x01plugin", strings.Repeat("v", 65))
				remaining, overflow = 1022, 2
				for series, want := range map[string]float64{
					registrationSeries("other", "valid", "no"): 1,
					registrationSeries("valid", "other", "no"): 1,
					registrationSeries("other", "other", "no"): 2,
				} {
					if got := seriesValue(t, met, series); got != want {
						t.Errorf("%s = %v, want %v", series, got, want)
					}
				}
			}
			for i := range remaining {
				register("plugin", fmt.Sprint(i))
			}
			refusedVersion := fmt.Sprint(remaining)
			register("plugin", refusedVersion)
			register("second", "refused")
			register("plugin", refusedVersion)
			register("plugin", "0")
			live = []metrics.GaugeSample{pair("plugin", "0", 2), pair("plugin", refusedVersion, 3), pair("another", "build", 4)}
			body := string(met.Text("envoy_registrations_total", "envoy_live_sessions"))
			served := map[string]float64{
				registrationSeries("other", "other", "no"): overflow + 3,
				liveSeries("plugin", "0"):                  2,
				liveSeries("other", "other"):               7,
			}
			for i := range remaining {
				served[registrationSeries("plugin", fmt.Sprint(i), "no")] = 1
			}
			served[registrationSeries("plugin", "0", "no")] = 2
			for series, want := range served {
				if got, ok := bodySeriesValue(body, series); !ok || got != want {
					t.Errorf("%s = %v served %t, want %v", series, got, ok, want)
				}
			}
			for _, series := range []string{registrationSeries("plugin", refusedVersion, "no"), registrationSeries("second", "refused", "no"), liveSeries("plugin", refusedVersion), liveSeries("another", "build")} {
				if _, ok := bodySeriesValue(body, series); ok {
					t.Errorf("refused pair kept its names in %s", series)
				}
			}
			var warned []map[string]string
			for _, record := range logs.Records() {
				if record.Message != "envoy metric label values counted as other" {
					continue
				}
				fields := map[string]string{}
				record.Attrs(func(attr slog.Attr) bool {
					if attr.Value.Kind() == slog.KindGroup {
						for _, label := range attr.Value.Group() {
							fields[attr.Key+"."+label.Key] = label.Value.String()
						}
					} else {
						fields[attr.Key] = attr.Value.String()
					}
					return true
				})
				warned = append(warned, fields)
				if record.Level != slog.LevelWarn {
					t.Errorf("warning level %s", record.Level)
				}
			}
			if len(warned) != 1 {
				t.Fatalf("shared plugin table warnings = %v, want exactly one across registration and live-session metrics", warned)
			}
			wantCause, wantPlugin, wantVersion := "limit", "plugin", "1024"
			if scenario == "forms" {
				wantCause, wantPlugin, wantVersion = "form", "bad\x01plugin", "valid"
			}
			if fields := warned[0]; fields["metric"] != "envoy_registrations_total" || fields["cause"] != wantCause || fields["refused.plugin"] != wantPlugin || fields["refused.plugin_version"] != wantVersion {
				t.Errorf("first plugin table refusal = %v, want registrations metric, %s, and pair (%q,%q)", fields, wantCause, wantPlugin, wantVersion)
			}
		})
	}
}
