package api

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rankTryTrace counts a create's tries of its project's rank lock (tryXactKey, spelled from
// store.IssueRankKey) on the server's pool and holds each of the first busy of them before it is
// sent, telling the test on reached and waiting on release, so the test takes the rank lock in
// another session first and that try finds it held.
type rankTryTrace struct {
	try     string
	busy    int64
	tries   atomic.Int64
	reached chan struct{}
	release chan struct{}
	ended   <-chan struct{}
}

func (r *rankTryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != r.try {
		return ctx
	}
	if r.tries.Add(1) <= r.busy {
		select {
		case r.reached <- struct{}{}:
		case <-r.ended:
			return ctx
		}
		select {
		case <-r.release:
		case <-r.ended:
		}
	}
	return ctx
}

func (*rankTryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestACreateRunsItsNearCopyGateOnceAcrossBusyRankRounds: a create whose rank try finds the
// project's rank lock held rolls its whole attempt back, waits for the lock outside any transaction
// and begins its attempt again (createIssueFrom's loop). Another session takes the rank lock just
// before each of the create's first two tries, so the create meets two busy rounds before its third
// try takes the lock and it commits. Only the transaction work runs again: the near-copy gate, which
// runs before the loop, reads once (beforeDuplicateRead), the create draws its near_copy_checks row's
// id once (nearCopyRowID), and exactly one near_copy_checks row stands under that id, naming the
// created issue.
func TestACreateRunsItsNearCopyGateOnceAcrossBusyRankRounds(t *testing.T) {
	t.Parallel()
	const project, rounds = "RANKED", 2
	rank := store.IssueRankKey(project)
	call, ok := strings.CutPrefix(rank.Xact, "select pg_advisory_xact_lock(")
	if !ok {
		t.Fatalf("the rank key %s is not taken by pg_advisory_xact_lock: %s", rank.What, rank.Xact)
	}
	trace := &rankTryTrace{
		try: "select pg_try_advisory_xact_lock(" + call, busy: rounds,
		reached: make(chan struct{}), release: make(chan struct{}), ended: t.Context().Done(),
	}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	createDuplicateTestProject(t, handler, project)
	var gateReads, rowIDs atomic.Int64
	served.beforeDuplicateRead = func(context.Context) error {
		gateReads.Add(1)
		return nil
	}
	const id = "8d1c4b2a-5e6f-4a7b-9c8d-0e1f2a3b4c5d"
	served.nearCopyRowID = func() string {
		rowIDs.Add(1)
		return id
	}

	answered := createIssueOnTheSide(t, handler, map[string]any{
		"project": project, "title": "A create that meets its rank lock held twice", "spec": "A spec.\n",
	})
	for round := 1; round <= rounds; round++ {
		testwait.Until(t, fmt.Sprintf("the create's rank try %d to reach the trace", round), func() (struct{}, bool) {
			select {
			case <-trace.reached:
				return struct{}{}, true
			case response := <-answered:
				t.Fatalf("the create answered %d %s before its rank try %d", response.Code, response.Body.String(), round)
			default:
			}
			return struct{}{}, false
		})
		holder, err := database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(context.Background(), rank.Xact, rank.Args...); err != nil {
			t.Fatalf("take %s for round %d: %v", rank.What, round, err)
		}
		trace.release <- struct{}{}
		storetest.WaitForLockWaiters(t, holder, 1)
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	created := requireCreatedIssue(t, testwait.Receive(t, "the create once its rank lock is free", answered))
	if tries := trace.tries.Load(); tries != rounds+1 {
		t.Fatalf("the create tried its rank lock %d times, want %d: %d busy rounds and the try that took it", tries, rounds+1, rounds)
	}
	if reads := gateReads.Load(); reads != 1 {
		t.Fatalf("the near-copy gate read %d times across %d busy rank rounds, want once", reads, rounds)
	}
	if drawn := rowIDs.Load(); drawn != 1 {
		t.Fatalf("the create drew %d near_copy_checks ids across %d busy rank rounds, want one", drawn, rounds)
	}
	var rows int
	var issue *string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), max(issue_key) from near_copy_checks where id = $1::uuid`, id).Scan(&rows, &issue); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || issue == nil || *issue != created.Key {
		t.Fatalf("near_copy_checks under %s = %d rows naming %v, want one naming %s", id, rows, issue, created.Key)
	}
}
