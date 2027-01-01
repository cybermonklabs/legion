package bus

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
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

func TestRecordFollowsThatOverlapInPartTakeNoPrivateWake(t *testing.T) {
	t.Parallel()
	for _, follows := range [][]string{
		{"notifications.dispatch.>"},
		{"notifications.dispatch.record.*.INFRA-12.>", "notifications.dispatch.record.INFRA.>"},
		{"notifications.dispatch.record.*.*.step.recorded", "notifications.dispatch.record.INFRA.INFRA-12.>"},
	} {
		filters := SessionConsumerFilters(SessionOwnSubjects("ses_a"), follows)
		for _, filter := range filters {
			if subjectsOverlap(filter, PrivateLegionWakeSubjects()) {
				t.Errorf("a session that follows %q filters %s, which takes a private project's wake", follows, filter)
			}
		}
		for _, follow := range follows {
			private, _ := contracts.PrivateRecordFilter(follow)
			if !slices.ContainsFunc(filters, func(filter string) bool { return SubjectContains(filter, private) }) {
				t.Errorf("the filters %q of %q hold no filter over %s", filters, follows, private)
			}
		}
	}
}
