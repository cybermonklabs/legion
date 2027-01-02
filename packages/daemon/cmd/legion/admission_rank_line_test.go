package main

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
		{"Dispatch can read no order", api.AdmissionRankView{Setting: record.BoardRankAlone, ReadAt: &readAt, NoOrder: "RANK_BOUND: A cycle."},
			"rank: board rank alone, read 2026-12-14T13:00:00Z; Dispatch can read no order: RANK_BOUND: A cycle."},
		{"Dispatch can read no order, and a fresh read due", api.AdmissionRankView{Setting: record.BoardRankAlone, ReadAt: &readAt, NoOrder: "RANK_BOUND: A cycle.", Unread: fenced},
			"rank: board rank alone, read 2026-12-14T13:00:00Z; Dispatch can read no order: RANK_BOUND: A cycle.; unread: A newer Dispatch rank input changed LEGION-20."},
		{"a committed order", api.AdmissionRankView{Setting: record.BoardRankAlone, Revision: 7, Order: []string{"LEGION-2", "LEGION-1"}},
			"rank: board rank alone, committed revision 7"},
		{"a committed order Dispatch has not revised", api.AdmissionRankView{Setting: record.BoardRankAlone, Order: []string{"LEGION-2", "LEGION-1"}},
			"rank: board rank alone, committed revision 0"},
		{"a committed order the daemon cannot use since its start",
			api.AdmissionRankView{Setting: record.BoardRankAlone, Unread: &record.RankUnread{Reason: record.RankReasonBoot}},
			"rank: not read yet: " + record.RankReasonBoot},
		{"never read", api.AdmissionRankView{Unread: &record.RankUnread{Reason: record.RankReasonBoot}},
			"rank: not read yet: " + record.RankReasonBoot},
		{"a daemon that gives no decision and no reason", api.AdmissionRankView{}, "rank: not read yet"},
	} {
		if got := admissionRankLine(tc.rank); got != tc.want {
			t.Errorf("%s: rank line = %q, want %q", tc.name, got, tc.want)
		}
	}
}
