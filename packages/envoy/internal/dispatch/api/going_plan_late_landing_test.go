package api

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type landingCommit struct {
	conn      atomic.Pointer[pgx.Conn]
	committed func()
}

type commitSpanKey struct{}

func (l *landingCommit) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "insert into going_plan_landings") {
		l.conn.Store(conn)
	}
	return context.WithValue(ctx, commitSpanKey{}, data.SQL == "commit" && l.conn.Load() == conn)
}

func (l *landingCommit) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if commits, _ := ctx.Value(commitSpanKey{}).(bool); commits && data.Err == nil {
		l.conn.Store(nil)
		l.committed()
	}
}

func TestARowThatLandsAsItsCallsTimeEndsAnswersItsLanding(t *testing.T) {
	t.Parallel()
	callCtx, endCall := context.WithCancel(t.Context())
	defer endCall()
	landing := &landingCommit{committed: endCall}
	w := newCookieCommandWitness(t, storetest.TracedStore(t, storetest.Open(t), landing), false)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
	const revised = "Approved ferry timetable"
	path, client := w.propose(t, "Rename the ferry timetable", e4Rename(t, issue, revised))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the rename", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	listener, err := w.server.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })

	row := run.Rows[0]
	answer, refusal := listener.call(callCtx, agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if callCtx.Err() == nil {
		t.Fatal("the call's time did not end as its write committed")
	}
	if refusal != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Errorf("the call whose write committed as its time ended = %d %s, refusal %v; want the landing's 200", answer.Status, answer.Body, refusal)
	}
	e4IssueTitle(t, w.alice, issue, "", revised)
}
