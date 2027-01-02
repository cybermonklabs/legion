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
	refused := &record.RankUnread{Reason: "Dispatch did not answer.", Since: readAt}
	for _, tc := range []struct {
		name string
		rank api.AdmissionRankView
		want string
	}{
		{"current", api.AdmissionRankView{Setting: record.PriorityFirst, ReadAt: &readAt},
			"rank: priority first, read 2026-12-14T13:00:00Z"},
		{"no answer since", api.AdmissionRankView{Setting: record.PriorityFirst, ReadAt: &readAt, Unread: refused},
			"rank: priority first, read 2026-12-14T13:00:00Z; no newer order: Dispatch did not answer."},
		{"Dispatch can read no order", api.AdmissionRankView{Setting: record.BoardRankAlone, ReadAt: &readAt, NoOrder: "RANK_BOUND: A cycle."},
			"rank: board rank alone, read 2026-12-14T13:00:00Z; Dispatch can read no order: RANK_BOUND: A cycle."},
		{"Dispatch can read no order, and no answer since", api.AdmissionRankView{Setting: record.BoardRankAlone, ReadAt: &readAt, NoOrder: "RANK_BOUND: A cycle.", Unread: refused},
			"rank: board rank alone, read 2026-12-14T13:00:00Z; Dispatch can read no order: RANK_BOUND: A cycle.; no newer order: Dispatch did not answer."},
		{"a committed order", api.AdmissionRankView{Setting: record.BoardRankAlone, Revision: 7, Order: []string{"LEGION-2", "LEGION-1"}},
			"rank: board rank alone, committed revision 7"},
		{"a committed order, and no answer since", api.AdmissionRankView{Setting: record.BoardRankAlone, Revision: 7, Unread: refused},
			"rank: board rank alone, committed revision 7; no newer order: Dispatch did not answer."},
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
