package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestHistoricalHeldNoticeSummaryParsesForRehold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		summary string
		kind    record.NoticeKind
		issue   string
		ok      bool
	}{
		{"earlier hold on LEGION-1 (historical)", "held", "LEGION-1", true},
		{"held on LEGION-1", "held", "LEGION-1", true},
		{"worker-died on LEGION-2", "worker-died", "LEGION-2", true},
		{"earlier hold on  (historical)", "", "", false},
	} {
		kind, issue, ok := parseNoticeSummary(tc.summary)
		if ok != tc.ok || ok && (kind != tc.kind || issue != tc.issue) {
			t.Errorf("parseNoticeSummary(%q) = %q, %q, %t; want %q, %q, %t", tc.summary, kind, issue, ok, tc.kind, tc.issue, tc.ok)
		}
	}
}
