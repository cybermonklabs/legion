package main

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheRankLineNamesTheRevisionOfDispatchsCommittedOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rank api.AdmissionRankView
		want string
	}{
		{"an order taken", api.AdmissionRankView{Setting: record.BoardRankAlone, Order: []string{"LEGION-2"}, Revision: 7},
			"rank: Dispatch's committed order, revision 7"},
		{"no order taken yet", api.AdmissionRankView{Setting: record.BoardRankAlone},
			"rank: Dispatch's committed order: none yet"},
	} {
		if got := admissionRankLine(tc.rank); got != tc.want {
			t.Errorf("%s: rank line = %q, want %q", tc.name, got, tc.want)
		}
	}
}
