package blockers

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestJudgeLineOrdersTheLineByTheOrderThatCounts(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	const first, second = "LEGION-1", "LEGION-2"
	issues := []record.Issue{
		{Key: first, Tree: first, Project: testProject, Status: "todo", Phase: phase.Admitted, HandedOver: true},
		{Key: second, Tree: second, Project: testProject, Status: "todo", Phase: phase.Admitted, HandedOver: true},
	}
	byBoard, byOrder := []string{first, second}, []string{second, first}
	readAt := now.Add(-time.Minute)
	committed := record.RankDecision{Project: testProject, Setting: record.BoardRankAlone, Committed: &record.KeyOrder{Revision: 7, Keys: byOrder}}
	refused := &record.RankUnread{Reason: "Dispatch did not answer.", Since: now.Add(-time.Hour)}
	kept := committed
	kept.NoNewer = refused
	ranks := record.RankDecision{Project: testProject, Setting: record.BoardRankAlone, Ranks: &record.KeyOrder{Revision: 7, Keys: byOrder},
		NoOrder: "RANK_BOUND: A cycle.", ReadAt: readAt}
	olderDaemons := record.RankDecision{Project: testProject, Setting: record.PriorityFirst, ReadAt: readAt,
		Bands: []record.RankBand{{Starting: []string{second}}, {Starting: []string{first}}}}
	boot := &record.RankUnread{Reason: record.RankReasonBoot, Since: now}
	noRoute := &record.RankUnread{Reason: record.RankReasonNoRoute, Since: now}
	for _, tc := range []struct {
		name     string
		state    record.RankState
		waiting  []string
		fallback bool
		want     record.AdmissionRank
	}{
		{name: "no order", waiting: byBoard, want: record.AdmissionRank{Order: []string{}, Unread: &record.RankUnread{Reason: record.RankReasonNoDecision}}},
		{name: "a committed order", state: record.RankState{Decision: &committed}, waiting: byOrder,
			want: record.AdmissionRank{Setting: record.BoardRankAlone, Revision: 7, Order: byOrder}},
		{name: "a committed order, and no newer one", state: record.RankState{Decision: &kept}, waiting: byOrder,
			want: record.AdmissionRank{Setting: record.BoardRankAlone, Revision: 7, Order: byOrder, Unread: refused}},
		{name: "the ranks of the issues", state: record.RankState{Decision: &ranks}, waiting: byOrder,
			want: record.AdmissionRank{Setting: record.BoardRankAlone, Order: byOrder, ReadAt: &readAt, NoOrder: ranks.NoOrder}},
		{name: "an older daemon's decision", state: record.RankState{Decision: &olderDaemons}, waiting: byOrder,
			want: record.AdmissionRank{Setting: record.PriorityFirst, Order: byOrder, ReadAt: &readAt}},
		{name: "a committed order of before the start", state: record.RankState{Decision: &committed, Unread: boot}, waiting: byBoard,
			want: record.AdmissionRank{Setting: record.BoardRankAlone, Order: []string{}, Unread: boot}},
		{name: "a Dispatch without the route", state: record.RankState{Unread: noRoute}, waiting: byBoard, fallback: true,
			want: record.AdmissionRank{Order: []string{}, Unread: noRoute}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, pool, func(tx pgx.Tx) {
				ctx := record.WithIssueWrites(context.Background())
				if err := records.PutRankState(ctx, tx, testProject, tc.state); err != nil {
					t.Fatal(err)
				}
				if !record.RecordsWritten(ctx) || len(record.IssuesWritten(ctx)) != 0 {
					t.Fatal("rank write should mark the project records, not any issue")
				}
			})
			inTx(t, pool, func(tx pgx.Tx) {
				rows, facts, line, held, err := JudgeLine(context.Background(), tx, records, testProject, issues, nil, record.LineFacts{}, nil, now)
				if err != nil {
					t.Fatal(err)
				}
				if counts := tc.state.Unread == nil && tc.state.Decision != nil; facts.RankCurrent != counts || facts.RankFallback != tc.fallback {
					t.Errorf("the order counts %t, the line of before the order %t; want %t, %t", facts.RankCurrent, facts.RankFallback, counts, tc.fallback)
				}
				block := AdmissionOf(issues, nil, rows, facts, line, held, 1).Block
				if !slices.Equal(block.Waiting, tc.waiting) {
					t.Errorf("waiting = %v, want %v", block.Waiting, tc.waiting)
				}
				if !reflect.DeepEqual(block.Rank, tc.want) {
					t.Errorf("rank = %+v, unread %+v; want %+v, unread %+v", block.Rank, block.Rank.Unread, tc.want, tc.want.Unread)
				}
			})
		})
	}
}
