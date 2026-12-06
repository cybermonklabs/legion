// Package metricstest reads the broker's metrics without depending on exposition label order.
package metricstest

import (
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

// Text gathers r's families, or just names when given, as Prometheus text. Each call collects the
// registry anew, so collect-time gauges are read rather than cached by the test.
func Text(t testing.TB, r prometheus.Gatherer, names ...string) string {
	t.Helper()
	families, err := r.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	var text strings.Builder
	for _, family := range families {
		if len(names) != 0 && !slices.Contains(names, family.GetName()) {
			continue
		}
		if _, err := expfmt.MetricFamilyToText(&text, family); err != nil {
			t.Fatalf("write metric family %s: %v", family.GetName(), err)
		}
	}
	return text.String()
}

// Value reads the scalar sample of family with labels, in Prometheus label syntax without
// braces, or zero when absent. Label order and empty label values do not affect the match, as on
// a Prometheus scrape. It fails when more than one sample matches.
func Value(t testing.TB, r prometheus.Gatherer, family, labels string) float64 {
	t.Helper()
	return ValueOf(t, Text(t, r, family), family, labels)
}

// ValueOf is Value for an HTTP scrape's text rather than a registry in the test's process.
func ValueOf(t testing.TB, text, family, labels string) float64 {
	t.Helper()
	wanted := Samples(t, family+"{"+labels+"} 0\n")[0].Metric
	var value float64
	found := false
	for _, sample := range Samples(t, text) {
		if !sample.Metric.Equal(wanted) {
			continue
		}
		if found {
			t.Fatalf("more than one sample of %s{%s}", family, labels)
		}
		value, found = float64(sample.Value), true
	}
	return value
}

// Contains reports whether text holds every sample in want, parsed independently of label
// order. HELP and TYPE lines do not participate; tests of those contracts read the families.
func Contains(t testing.TB, text, want string) bool {
	t.Helper()
	return contains(Samples(t, text), Samples(t, want))
}

func contains(got, want model.Vector) bool {
	for _, expected := range want {
		if !slices.ContainsFunc(got, func(actual *model.Sample) bool {
			return actual.Metric.Equal(expected.Metric) && actual.Value == expected.Value
		}) {
			return false
		}
	}
	return true
}

// Equal reports whether text and want contain the same samples, regardless of their order or
// their labels' order. An empty label value is equivalent to an absent label on a scrape.
func Equal(t testing.TB, text, want string) bool {
	t.Helper()
	got, expected := Samples(t, text), Samples(t, want)
	return len(got) == len(expected) && contains(got, expected)
}

// Samples parses scalar samples from text, normalizing empty label values as a scrape does.
func Samples(t testing.TB, text string) model.Vector {
	t.Helper()
	parser := expfmt.NewTextParser(model.UTF8Validation)
	parsed, err := parser.TextToMetricFamilies(strings.NewReader(text))
	if err != nil {
		t.Fatalf("parse metric text: %v\n%s", err, text)
	}
	families := make([]*dto.MetricFamily, 0, len(parsed))
	for _, family := range parsed {
		families = append(families, family)
	}
	values, err := expfmt.ExtractSamples(&expfmt.DecodeOptions{}, families...)
	if err != nil {
		t.Fatalf("read metric samples: %v", err)
	}
	for _, sample := range values {
		for label, value := range sample.Metric {
			if value == "" {
				delete(sample.Metric, label)
			}
		}
	}
	return values
}
