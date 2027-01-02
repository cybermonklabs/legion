package record

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	endedIssue  = "LEGION-207"
	otherIssue  = "LEGION-208"
	endedWorker = claim.Token("legion-legion-legion-207-implementer")
)

func endOf(t *testing.T, issue string, payload OutboxPayload) OutboxRow {
	t.Helper()
	row, err := NewOutboxRow(issue, payload, time.Now().UTC())
	must(t, err)
	return row
}

func stepStop(issue string) SuperviseRequest {
	return SuperviseRequest{Op: "step_stop", Tree: issue, Role: claim.RoleImplementer, Generation: 1}
}

type numbered struct {
	number int64
	owed   store.OwedStop
	err    error
}

func numberStart(ctx context.Context, st *store.Store, issue string, token claim.Token, last int64) <-chan numbered {
	answer := make(chan numbered, 1)
	go func() {
		number, owed, err := st.NumberTaskStart(ctx, issue, token, last)
		answer <- numbered{number, owed, err}
	}()
	return answer
}

// startsWaiting reads over a connection of its own, because the writers and the starts of a test can hold the whole pool.
func startsWaiting(t *testing.T, watch *pgx.Conn) int {
	t.Helper()
	var waiting int
	must(t, watch.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting))
	return waiting
}

func watcher(t *testing.T, st *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), st.Pool().Config().ConnConfig)
	must(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// openEnds writes ends of the issues, one after another, in a transaction that it holds open. Each receive from wrote
// answers the number of one end; the next end is written, and after the last the transaction commits, once step is called.
func openEnds(t *testing.T, st *store.Store, rows ...OutboxRow) (wrote <-chan int64, step func(), ended <-chan error) {
	t.Helper()
	numbers, next, done := make(chan int64, len(rows)), make(chan struct{}), make(chan error, 1)
	stop := sync.OnceFunc(func() { close(next) })
	t.Cleanup(stop)
	go func() {
		done <- store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			for _, row := range rows {
				id, err := NewStore().EnqueueID(ctx, tx, row)
				if err != nil {
					return err
				}
				numbers <- id
				<-next
			}
			return nil
		})
	}()
	return numbers, func() { next <- struct{}{} }, done
}

// TestAStartWaitsForAnEndOfItsIssueThatHasItsNumber holds a transaction open that has written an end of a worker. A start
// of the same issue must wait for it: without the wait, the start would take the later number without having read what the
// end says. A start of another issue does not wait.
func TestAStartWaitsForAnEndOfItsIssueThatHasItsNumber(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		payload OutboxPayload
		stands  bool
	}{
		{"a stop of its step", stepStop(endedIssue), true},
		{"an end of its session", SuperviseRequest{Op: "end_session", Tree: endedIssue, Role: claim.RoleImplementer, Generation: 1}, true},
		{"a close of its issue", SuperviseRequest{Op: "issue_close", Tree: endedIssue, Role: claim.RoleImplementer, Generation: 1}, false},
		{"a suspension of its pod", IssueSuspend{Tree: endedIssue, Generation: 1, TreeGeneration: 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			watch := watcher(t, st)
			wrote, step, ended := openEnds(t, st, endOf(t, endedIssue, tc.payload))
			var end int64
			select {
			case end = <-wrote:
			case err := <-ended:
				t.Fatalf("the end was not written: %v", err)
			}

			start := numberStart(t.Context(), st, endedIssue, endedWorker, 0)
			if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return len(start) > 0 || startsWaiting(t, watch) > 0 }) {
				t.Fatal("the start neither took its number nor waited for the end")
			}
			if len(start) > 0 {
				t.Fatalf("the start took its number (%+v) while the end %d was open; want it to wait", <-start, end)
			}
			other := testwait.Receive(t, "the number of a start of another issue", numberStart(t.Context(), st, otherIssue, "legion-legion-legion-208-implementer", 0))
			if other.err != nil || other.number <= end || other.owed.Row != 0 {
				t.Fatalf("a start of another issue beside the open end = %+v, want its number at once", other)
			}

			step()
			must(t, testwait.Receive(t, "the commit of the end", ended))
			got := testwait.Receive(t, "the number of the start", start)
			if got.err != nil || got.number <= end || (got.owed.Row == end) != tc.stands || !tc.stands && got.owed.Row != 0 {
				t.Fatalf("the start after the end %d = %+v, want a later number and a standing stop %t", end, got, tc.stands)
			}
			wrote, step, ended = openEnds(t, st, endOf(t, endedIssue, tc.payload))
			later := testwait.Receive(t, "the number of a later end", wrote)
			step()
			must(t, testwait.Receive(t, "the commit of the later end", ended))
			if later <= got.number {
				t.Fatalf("an end written after the start took the number %d, want one later than the start's %d", later, got.number)
			}
		})
	}
}

// TestEndsOfSeveralIssuesNeverBlockEachOther writes the ends of two issues in two transactions in opposite orders, while a
// start of each issue waits. PostgreSQL must refuse none of the four.
func TestEndsOfSeveralIssuesNeverBlockEachOther(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	watch := watcher(t, st)
	ends := map[string]OutboxRow{}
	for _, issue := range []string{endedIssue, otherIssue} {
		ends[issue] = endOf(t, issue, stepStop(issue))
	}
	firstWrote, firstStep, firstEnded := openEnds(t, st, ends[endedIssue], ends[otherIssue])
	secondWrote, secondStep, secondEnded := openEnds(t, st, ends[otherIssue], ends[endedIssue])
	testwait.Receive(t, "the first end of the first transaction", firstWrote)
	testwait.Receive(t, "the first end of the second transaction", secondWrote)
	starts := map[string]<-chan numbered{
		endedIssue: numberStart(t.Context(), st, endedIssue, endedWorker, 0),
		otherIssue: numberStart(t.Context(), st, otherIssue, "legion-legion-legion-208-implementer", 0),
	}
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return startsWaiting(t, watch) == len(starts) }) {
		t.Fatalf("%d starts wait, want %d", startsWaiting(t, watch), len(starts))
	}

	firstStep()
	secondStep()
	testwait.Receive(t, "the second end of the first transaction", firstWrote)
	testwait.Receive(t, "the second end of the second transaction", secondWrote)
	firstStep()
	secondStep()

	must(t, testwait.Receive(t, "the commit of the first transaction", firstEnded))
	must(t, testwait.Receive(t, "the commit of the second transaction", secondEnded))
	for issue, start := range starts {
		if got := testwait.Receive(t, "the number of the start of "+issue, start); got.err != nil || got.owed.Row == 0 {
			t.Errorf("the start of %s = %+v, want a number and the standing stop", issue, got)
		}
	}
}

// TestAStandingStopIsOneThatStillEndsTheWorker reads which ends, committed and not carried out, hold a start back.
func TestAStandingStopIsOneThatStillEndsTheWorker(t *testing.T) {
	t.Parallel()
	turn := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	with := func(change func(*SuperviseRequest)) SuperviseRequest {
		request := stepStop(endedIssue)
		change(&request)
		return request
	}
	for _, tc := range []struct {
		name    string
		payload SuperviseRequest
		last    func(end int64) int64
		want    bool
	}{
		{"a stop of this worker", stepStop(endedIssue), func(int64) int64 { return 0 }, true},
		{"a stop of this worker by its name", with(func(r *SuperviseRequest) { r.Claim = endedWorker }), func(int64) int64 { return 0 }, true},
		{"a stop that an earlier start has passed", stepStop(endedIssue), func(end int64) int64 { return end }, false},
		{"a stop of another role", with(func(r *SuperviseRequest) { r.Role = claim.RoleReviewer }), func(int64) int64 { return 0 }, false},
		{"a stop of another worker by its name", with(func(r *SuperviseRequest) { r.Claim = endedWorker + "-2" }), func(int64) int64 { return 0 }, false},
		{"a close of the issue", with(func(r *SuperviseRequest) { r.Op = "issue_close" }), func(int64) int64 { return 0 }, false},
		{"the end of an idle turn", with(func(r *SuperviseRequest) { r.Op, r.TurnStart = "end_session", &turn }), func(int64) int64 { return 0 }, false},
		{"the end of an idle pod", with(func(r *SuperviseRequest) { r.Op, r.PodUID = "end_session", "pod-1" }), func(int64) int64 { return 0 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			payload, err := json.Marshal(tc.payload)
			must(t, err)
			row := OutboxRow{Kind: OutboxKindSupervise, Issue: endedIssue, Payload: payload, NextAt: time.Now().UTC()}
			wrote, step, ended := openEnds(t, st, row)
			end := testwait.Receive(t, "the number of the end", wrote)
			step()
			must(t, testwait.Receive(t, "the commit of the end", ended))
			if got := testwait.Receive(t, "the start", numberStart(t.Context(), st, endedIssue, endedWorker, tc.last(end))); got.err != nil || (got.owed.Row == end) != tc.want || !tc.want && got.owed.Row != 0 {
				t.Fatalf("the start after the end %d = %+v, want a standing stop: %t", end, got, tc.want)
			}
		})
	}
}
