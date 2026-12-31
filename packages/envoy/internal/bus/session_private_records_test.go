package bus

import (
	"slices"
	"testing"
)

func TestCanonicalRecordFiltersIncludePrivateFormsWithoutVisibility(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		topic   string
		private string
	}{
		{"notifications.dispatch.record.>", "private.*.notifications.dispatch.record.>"},
		{"notifications.dispatch.record.PRIV.>", "private.PRIV.notifications.dispatch.record.PRIV.>"},
		{"notifications.dispatch.record.*.*.step.recorded", "private.*.notifications.dispatch.record.*.*.step.recorded"},
	} {
		filters := SessionConsumerFilters(nil, []string{row.topic})
		if !slices.Contains(filters, row.topic) || !slices.Contains(filters, row.private) {
			t.Errorf("SessionConsumerFilters(%q) = %q, want the canonical and physical private forms", row.topic, filters)
		}
		reduction := SessionConsumerReduction(nil, []string{row.topic})
		if len(reduction) != 2 {
			t.Fatalf("reduction = %+v, want two disjoint routes", reduction)
		}
		for _, filter := range reduction {
			if !slices.Equal(filter.Fed, []string{row.topic}) {
				t.Errorf("physical coverage lost its canonical source: %+v", filter)
			}
		}
	}
}
