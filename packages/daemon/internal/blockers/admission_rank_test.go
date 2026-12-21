package blockers

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestJudgeLineOrdersTheLineByTheLastRankDecision(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	const first, second = "LEGION-1", "LEGION-2"
	issues := []record.Issue{
		{Key: first, Tree: first, Project: testProject, Status: "todo", Phase: phase.Admitted, HandedOver: true},
		{Key: second, Tree: second, Project: testProject, Status: "todo", Phase: phase.Admitted, HandedOver: true},
	}
	// Both roots wait for a slot alone: nothing holds them back.
	decision := record.RankDecision{Project: testProject, Setting: record.BoardRankAlone, ReadAt: now.Add(-time.Minute),
		Bands: []record.RankBand{{Band: "all", Starting: []string{second, first}}}, First: second, Waiting: []string{first, second},
		ReadSet: record.RankReadSet{Issues: map[string]int64{first: 17, second: 2}, Projects: map[string]int64{testProject: 1}}}
	unread := record.RankUnread{Reason: "Dispatch refused the rank read.", Since: now.Add(-time.Hour)}
	expired := decision
	expired.HiddenInputs, expired.RequestedAt = true, now.Add(-record.HiddenRankTTL-time.Second)
	atExpiry := decision
	atExpiry.HiddenInputs, atExpiry.RequestedAt = true, now.Add(-record.HiddenRankTTL)
	changed := decision
	changed.Bands = []record.RankBand{{Band: "all", Returned: []string{second}, Starting: []string{first}}}
	foreign := decision
	foreign.Project = "OTHER"
	extraHolder := decision
	extraHolder.Holders = []record.RankHolder{{Issue: "LEGION-3", BelowFirst: true}}
	otherWaiting := decision
	otherWaiting.Waiting = []string{first}
	left := decision
	left.Bands = []record.RankBand{{Band: "all", Starting: []string{second, first, "LEGION-3"}}}
	unranked := decision
	unranked.Bands = []record.RankBand{{Band: "all", Starting: []string{second}}}
	// since is the start of the wait a judgement reports where no unread state is stored: taken
	// from the stored decision (its deadline once expired, else its read), and zero with none.
	for _, tc := range []struct {
		name    string
		state   record.RankState
		reason  string
		since   time.Time
		waiting []string
		ranked  int
		refresh bool
		order   []string
	}{
		{name: "no decision", reason: "since the daemon started", waiting: []string{first, second}},
		{name: "current", state: record.RankState{Decision: &decision}, waiting: []string{second, first}, ranked: 2},
		{name: "stored unread", state: record.RankState{Decision: &decision, Unread: &unread}, reason: unread.Reason,
			waiting: []string{second, first}, ranked: 2},
		{name: "changed part", state: record.RankState{Decision: &changed}, reason: "line changed", since: changed.ReadAt,
			waiting: []string{first, second}, ranked: 1},
		{name: "different project", state: record.RankState{Decision: &foreign}, reason: "line changed", since: foreign.ReadAt,
			waiting: []string{first, second}},
		{name: "extra holder", state: record.RankState{Decision: &extraHolder}, waiting: []string{second, first}, ranked: 2, refresh: true},
		{name: "other issues waiting for a slot", state: record.RankState{Decision: &otherWaiting}, waiting: []string{second, first},
			ranked: 2, refresh: true},
		{name: "a decision key that left the line", state: record.RankState{Decision: &left}, waiting: []string{second, first},
			ranked: 2, order: []string{second, first, "LEGION-3"}},
		{name: "a line key the decision does not rank", state: record.RankState{Decision: &unranked}, reason: "line changed",
			since: unranked.ReadAt, waiting: []string{second, first}, ranked: 1, order: []string{second}},
		// A decision is expired at its deadline, the judgement's own moment here.
		{name: "at expiry", state: record.RankState{Decision: &atExpiry}, reason: "hidden inputs", since: now,
			waiting: []string{second, first}, ranked: 2},
		{name: "past expiry", state: record.RankState{Decision: &expired}, reason: "hidden inputs", since: now.Add(-time.Second),
			waiting: []string{second, first}, ranked: 2},
		{name: "new decision clears unread", state: record.RankState{Decision: &decision}, waiting: []string{second, first}, ranked: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.state.Decision != nil {
				inTx(t, pool, func(tx pgx.Tx) {
					ctx := record.WithIssueWrites(context.Background())
					if err := records.PutRankState(ctx, tx, testProject, tc.state); err != nil {
						t.Fatal(err)
					}
					if !record.RecordsWritten(ctx) || len(record.IssuesWritten(ctx)) != 0 {
						t.Fatal("rank write should mark the project records, not any issue")
					}
				})
			}
			inTx(t, pool, func(tx pgx.Tx) {
				rows, facts, line, held, err := JudgeLine(context.Background(), tx, records, testProject, issues, nil, record.LineFacts{}, nil, now)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(facts.RankState, tc.state) {
					t.Fatalf("rank state = %+v, want %+v", facts.RankState, tc.state)
				}
				current := tc.reason == ""
				if facts.RankCurrent != current || (current && facts.RankReason != "") || (!current && !strings.Contains(facts.RankReason, tc.reason)) {
					t.Errorf("current = %t, reason = %q, want current %t, reason containing %q", facts.RankCurrent, facts.RankReason, current, tc.reason)
				}
				if facts.RankRanked != tc.ranked || facts.RankRefresh != tc.refresh {
					t.Errorf("ranked = %d, refresh = %t, want %d ranked, refresh %t", facts.RankRanked, facts.RankRefresh, tc.ranked, tc.refresh)
				}
				block := AdmissionOf(issues, nil, rows, facts, line, held, 1).Block
				if !slices.Equal(block.Waiting, tc.waiting) {
					t.Errorf("waiting = %v, want %v", block.Waiting, tc.waiting)
				}
				order := tc.order
				if order == nil {
					order = []string{second, first}
				}
				if tc.state.Decision == nil {
					if block.Rank.ReadAt != nil || block.Rank.Setting != "" || !reflect.DeepEqual(block.Rank.Order, []string{}) {
						t.Errorf("rank = %+v before any decision, want no setting or time and an empty order", block.Rank)
					}
				} else if d := tc.state.Decision; block.Rank.Setting != d.Setting || block.Rank.ReadAt == nil || !block.Rank.ReadAt.Equal(d.ReadAt) || !slices.Equal(block.Rank.Order, order) {
					t.Errorf("rank = %+v, want the stored decision, whether current or stale", block.Rank)
				}
				wantUnread := tc.state.Unread
				if !current && wantUnread == nil {
					wantUnread = &record.RankUnread{Reason: facts.RankReason, Since: tc.since}
				}
				if !reflect.DeepEqual(block.Rank.Unread, wantUnread) {
					t.Errorf("rank unread = %v, want %v", block.Rank.Unread, wantUnread)
				}
			})
		})
	}
}
