package main

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The `rank:` line names the last decision read and, while a fresh read is due, why: that decision
// still orders the line and starts the issues it ranks, so its setting and read time stay on the
// line beside the unread reason. A decision never read says so.
func TestTheRankLineKeepsTheLastDecisionBesideItsUnreadReason(t *testing.T) {
	t.Parallel()
	readAt := time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)
	fenced := &record.RankUnread{Reason: "A newer Dispatch rank input changed LEGION-20.", Since: readAt}
	for _, tc := range []struct {
		name string
		rank api.AdmissionRankView
		want string
	}{
		{"current", api.AdmissionRankView{Setting: record.PriorityFirst, ReadAt: &readAt},
			"rank: priority first, read 2026-12-14T13:00:00Z"},
		{"a fresh read due", api.AdmissionRankView{Setting: record.PriorityFirst, ReadAt: &readAt, Unread: fenced},
			"rank: priority first, read 2026-12-14T13:00:00Z; unread: A newer Dispatch rank input changed LEGION-20."},
		{"never read", api.AdmissionRankView{Unread: &record.RankUnread{Reason: record.RankReasonBoot}},
			"rank: not read yet: " + record.RankReasonBoot},
	} {
		if got := admissionRankLine(tc.rank); got != tc.want {
			t.Errorf("%s: rank line = %q, want %q", tc.name, got, tc.want)
		}
	}
}
