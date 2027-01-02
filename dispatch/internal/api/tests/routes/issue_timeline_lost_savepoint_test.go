//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

// timelineLostSavepoint cancels the rollback to the savepoint that follows the estimate window's
// read, so that the optional read's savepoint cannot be restored.
type timelineLostSavepoint struct{ armed, next, fired atomic.Bool }

func (p *timelineLostSavepoint) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if p.armed.Load() && strings.Contains(data.SQL, "select issue, task, finished_at from selected") {
		p.next.Store(true)
	}
	if strings.Contains(data.SQL, "rollback to savepoint") && p.next.Swap(false) {
		p.armed.Store(false)
		p.fired.Store(true)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return cancelled
	}
	return ctx
}

func (*timelineLostSavepoint) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestIssueTimelineFoldedSpansAreNullWhereALostSavepointEndsTheOptionalReads(t *testing.T) {
	t.Parallel()
	fault := new(timelineLostSavepoint)
	tour := testserver.NewRouteTourTracing(t, fault)
	root := tour.Issue(t)
	_, finished := writeTimelineChildren(t, tour, root)
	writeTimelineReportedRun(t, tour, finished, "known-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), uuid.NewString())
	read := func() timelineChildRunsAnswer {
		t.Helper()
		return timelineOf[timelineChildRunsAnswer](t, apitest.WantStatus(t, "read the timeline", tour.Serve(timelineRequest(t, root.Key, "alice")), http.StatusOK))
	}
	control := read()
	if !strings.Contains(string(control.FoldedAgentSpans), "implement") || control.SignsIncomplete {
		t.Fatalf("control: folded spans %s, signs_incomplete %t; want the finished child's span and a complete answer", control.FoldedAgentSpans, control.SignsIncomplete)
	}
	fault.armed.Store(true)
	lost := read()
	if !fault.fired.Load() || !lost.SignsIncomplete {
		t.Fatalf("the savepoint was not lost (%t) or the answer is not marked incomplete: %+v", fault.fired.Load(), lost)
	}
	if got := string(lost.FoldedAgentSpans); got != "null" {
		t.Errorf("folded_agent_spans = %s where the children's runs were not read, want null", got)
	}
	if again := read(); string(again.FoldedAgentSpans) != string(control.FoldedAgentSpans) || again.SignsIncomplete {
		t.Errorf("the next read did not recover: %+v", again)
	}
}
