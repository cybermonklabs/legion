package api

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type afterTheRankPlan struct {
	tries atomic.Int64
	act   func()
}

func (h *afterTheRankPlan) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == `select project_key from issues where key = $1` && h.tries.Add(1) == 1 {
		h.act()
	}
	return ctx
}

func (h *afterTheRankPlan) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestABlockerNamedTwiceCountsOnceWhenItsRankMoveIsTriedAgain(t *testing.T) {
	t.Parallel()
	for _, member := range []string{"blocked_by", "needs_add"} {
		t.Run(member, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			for key, rank := range map[string]string{"PUB-1": "z", "PUB-2": "G", "PUB-3": "M", "PUB-4": "T"} {
				seedIssueWriteRow(t, database, key, "", "triage", rank, nil)
			}
			hook := &afterTheRankPlan{act: func() {
				seedExec(t, database, "move another issue behind the neighbour", `update issues set rank = 'H' where key = 'PUB-4'`)
			}}
			mounted := newRLSServer(t, database, true, testServerOptions{tracer: hook})
			response := issueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/PUB-1", map[string]any{
				member: []string{"PUB-3", "PUB-3"}, "rank": map[string]string{"after": "PUB-2"},
			})
			requireTaken(t, "a rank move whose first plan changed", response, http.StatusOK)
			if tries := hook.tries.Load(); tries != 2 {
				t.Errorf("the write was tried %d times, want 2", tries)
			}
			if got := decodeBody[model.Issue](t, response).BlockedBy; !slices.Equal(got, []string{"PUB-3"}) {
				t.Errorf("blocked_by = %v, want PUB-3 once", got)
			}
		})
	}
}
