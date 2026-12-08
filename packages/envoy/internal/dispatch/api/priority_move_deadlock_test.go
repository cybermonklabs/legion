package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/rankorder"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Both PATCHes move the same priority to different gaps. The edit and move pauses once it holds
// its first lock, and the rank-only move starts and waits behind it: were that first lock the
// priority's row, the move would hold the rank lock while it waits for the row, and the edit's
// rank lock would close the cycle. Both must commit with no 40P01 and leave a state one of the two
// serial orders leaves.
func TestARankOnlyMoveAndARenameAndMoveOfOnePriorityBothCommit(t *testing.T) {
	// Not parallel: captureLog swaps the process's default logger.
	for _, field := range []struct{ name, value string }{
		{"title", "Renamed priority"},
		{"description", "Edited description"},
		{"owner", "bob"},
	} {
		t.Run(field.name, func(t *testing.T) {
			trace := &storetest.StatementTrace{}
			pause := storetest.NewStatementPause(func(s storetest.TracedStatement) bool {
				if s.Request != "edit and move" {
					return false
				}
				effect := storetest.ClassifyStatement(s)
				// Pause at whichever of the edit's locks comes first, the rank lock or
				// SetAttributes' row write, so the move waits behind the lock the edit holds.
				return effect.Class == storetest.RankLock || slices.Contains(effect.Tables, "priority_nodes")
			})
			h, database, _ := newTestServer(t, testServerOptions{tracer: storetest.CombineTracers(trace, pause)})
			edit, move := seedPriorityRankRace(t, h, field.name, field.value)
			logged := captureLog(t) // The default logger swap requires a non-parallel test.
			first, second := runRankRace(t, h, database, trace, pause, edit, move)
			assertRankRaceResults(t, trace, edit, move, first, second, logged.Lines("40P01"))
			got := priorityRankRaceStateOf(t, database)

			var serial []priorityRankRaceState
			for _, editFirst := range []bool{true, false} {
				h, database, _ := newTestServer(t, testServerOptions{})
				edit, move := seedPriorityRankRace(t, h, field.name, field.value)
				if !editFirst {
					edit, move = move, edit
				}
				commitSerialRankCalls(t, h, edit, move)
				serial = append(serial, priorityRankRaceStateOf(t, database))
			}
			if !reflect.DeepEqual(got, serial[0]) && !reflect.DeepEqual(got, serial[1]) {
				t.Errorf("final priority state = %+v, want one of the serial states %+v", got, serial)
			}
		})
	}
}

func seedPriorityRankRace(t *testing.T, h http.Handler, field, value string) (rankRaceCall, rankRaceCall) {
	t.Helper()
	for _, id := range []string{"left", "moved", "right"} {
		createTestPriority(t, h, map[string]any{"id": id, "title": "Priority " + id}, "alice")
	}
	const target = "/api/v1/priorities/moved"
	return rankRaceCall{"edit and move", http.MethodPatch, target, map[string]any{
		field: value, "rank": map[string]string{"before": "left"},
	}, http.StatusOK}, rankRaceCall{"rank-only move", http.MethodPatch, target, map[string]any{
		"rank": map[string]string{"after": "right"},
	}, http.StatusOK}
}

type priorityRankRaceEntry struct{ ID, Rank, Title, Description, Owner string }
type priorityRankRaceState struct {
	Priorities []priorityRankRaceEntry
	Moves      int
}

func priorityRankRaceStateOf(t *testing.T, database *store.Store) priorityRankRaceState {
	t.Helper()
	ctx := testwait.Context(t)
	rows, err := database.Pool.Query(ctx, `
		select id, attributes->>'rank', attributes->>'title', attributes->>'description', attributes->>'owner'
		from priority_nodes where kind = 'priority' and state = 'live'
		order by `+rankorder.PriorityRankKey+`, id
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var state priorityRankRaceState
	for rows.Next() {
		var p priorityRankRaceEntry
		if err := rows.Scan(&p.ID, &p.Rank, &p.Title, &p.Description, &p.Owner); err != nil {
			t.Fatal(err)
		}
		state.Priorities = append(state.Priorities, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	checkStrictRanks(state.Priorities, func(p priorityRankRaceEntry) string { return p.Rank }, func(previous, next priorityRankRaceEntry) {
		t.Errorf("priority ranks are not strictly increasing: %s then %s", previous.Rank, next.Rank)
	})
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from events
		where type = 'priority.updated' and payload->>'change' = 'updated' and payload->>'id' = 'moved'
	`).Scan(&state.Moves); err != nil {
		t.Fatal(err)
	}
	return state
}

// rankRaceCall is a request that can run beside another or in the serial control.
type rankRaceCall struct {
	name, method, target string
	body                 map[string]any
	status               int
}

func (call rankRaceCall) start(t *testing.T, ctx context.Context, h http.Handler) <-chan *httptest.ResponseRecorder {
	t.Helper()
	r := newDispatchRequest(t, call.method, call.target, call.body, "alice").WithContext(storetest.MarkStatements(ctx, call.name))
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		h.ServeHTTP(answer, r)
		answers <- answer
	}()
	return answers
}

func runRankRace(t *testing.T, h http.Handler, database *store.Store, trace *storetest.StatementTrace, pause *storetest.StatementPause, holder, waiter rankRaceCall) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), testwait.Bounded(t, 30*time.Second, time.Second))
	defer cancel()
	defer pause.Release()
	first := holder.start(t, ctx, h)
	held := awaitRankRacePause(t, ctx, holder, first, pause.Arrived())
	second := waiter.start(t, ctx, h)
	awaitRankRaceWait(t, ctx, database, trace, waiter, second, held.PID)
	pause.Release()
	return testwait.Receive(t, holder.name+" to answer", first), testwait.Receive(t, waiter.name+" to answer", second)
}

func awaitRankRacePause(t *testing.T, ctx context.Context, call rankRaceCall, answer <-chan *httptest.ResponseRecorder, arrived <-chan storetest.TracedStatement) storetest.TracedStatement {
	t.Helper()
	select {
	case held := <-arrived:
		return held
	case early := <-answer:
		t.Fatalf("%s answered before its lock pause: %d %s", call.name, early.Code, early.Body)
	case <-ctx.Done():
		t.Fatalf("%s did not reach its lock pause: %v", call.name, ctx.Err())
	}
	return storetest.TracedStatement{}
}

func awaitRankRaceWait(t *testing.T, ctx context.Context, database *store.Store, trace *storetest.StatementTrace, call rankRaceCall, answer <-chan *httptest.ResponseRecorder, holders ...uint32) uint32 {
	t.Helper()
	var pid uint32
	testwait.Eventually(t, call.name+" to wait behind its scheduled lock holder", func() bool {
		select {
		case early := <-answer:
			t.Fatalf("%s answered before waiting: %d %s", call.name, early.Code, early.Body)
		default:
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("%s did not wait behind backends %v: %v", call.name, holders, err)
		}
		for _, tx := range trace.Transactions(call.name) {
			for _, holder := range holders {
				waiting, err := storetest.BackendWaitsFor(ctx, database.Pool, tx[0].PID, holder)
				if err != nil {
					t.Fatal(err)
				}
				if waiting {
					pid = tx[0].PID
					return true
				}
			}
		}
		return false
	})
	return pid
}

func assertRankRaceResults(t *testing.T, trace *storetest.StatementTrace, first, second rankRaceCall, a, b *httptest.ResponseRecorder, deadlockLogs string) {
	t.Helper()
	for _, result := range []struct {
		call     rankRaceCall
		response *httptest.ResponseRecorder
	}{{first, a}, {second, b}} {
		if result.response.Code != result.call.status {
			t.Errorf("%s: status=%d want %d: %s", result.call.name, result.response.Code, result.call.status, result.response.Body)
		}
		for _, statement := range trace.Statements(result.call.name) {
			var pgErr *pgconn.PgError
			if errors.As(statement.Err, &pgErr) && pgErr.Code == "40P01" {
				// The API does not send the SQLSTATE to the client; the tracer does.
				t.Errorf("%s: %v at %s", result.call.name, pgErr, statement)
			}
		}
	}
	if strings.TrimSpace(deadlockLogs) != "" {
		t.Errorf("handler logged a deadlock: %s", deadlockLogs)
	}
}

func commitSerialRankCalls(t *testing.T, h http.Handler, calls ...rankRaceCall) {
	t.Helper()
	for _, call := range calls {
		r := newDispatchRequest(t, call.method, call.target, call.body, "alice").WithContext(testwait.Context(t))
		answer := httptest.NewRecorder()
		h.ServeHTTP(answer, r)
		if answer.Code != call.status {
			t.Fatalf("serial %s: status=%d want %d: %s", call.name, answer.Code, call.status, answer.Body)
		}
	}
}
