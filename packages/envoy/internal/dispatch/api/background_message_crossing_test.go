package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type backgroundMessageTrace struct {
	*crossRankTrace
	mu        sync.Mutex
	deadlocks []error
}

func (p *backgroundMessageTrace) recordError(err error) {
	if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deadlocks = append(p.deadlocks, err)
}

func (p *backgroundMessageTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	p.recordError(data.Err)
	p.crossRankTrace.TraceQueryEnd(ctx, conn, data)
}

func (p *backgroundMessageTrace) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	p.recordError(data.Err)
	p.crossRankTrace.TraceBatchQuery(ctx, conn, data)
}

func (p *backgroundMessageTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	p.recordError(data.Err)
	p.crossRankTrace.TraceBatchEnd(ctx, conn, data)
}

func (p *backgroundMessageTrace) requireNoDeadlocks(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.deadlocks) != 0 {
		t.Fatalf("the crossing returned SQLSTATE 40P01, including errors caught inside the drain: %v", p.deadlocks)
	}
}

type backgroundMessageResult struct {
	taken, repaired int
	id              string
	err             error
}

func TestDrainUndeliveredMarksCrossesAReplyRequest(t *testing.T) {
	t.Parallel()
	runBackgroundMessageCrossing(t, true, false)
}

func TestDrainUndeliveredMarksCrossesAMessageTupleRequest(t *testing.T) {
	t.Parallel()
	runBackgroundMessageCrossing(t, true, true)
}

func TestSystemMessageRetryCrossesAReplyRequest(t *testing.T) {
	t.Parallel()
	runBackgroundMessageCrossing(t, false, false)
}

func TestSystemMessageRetryCrossesAMessageTupleRequest(t *testing.T) {
	t.Parallel()
	runBackgroundMessageCrossing(t, false, true)
}

func runBackgroundMessageCrossing(t *testing.T, drain, citation bool) {
	t.Helper()
	for _, first := range []string{"background", "request"} {
		t.Run(first+" first", func(t *testing.T) {
			f := newBackgroundMessageFixture(t)
			f.addLateSourceProtection(t)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			trace := &backgroundMessageTrace{crossRankTrace: newCrossRankTrace(func(statement crossRankStatement) bool {
				if statement.Request != first {
					return false
				}
				sql := strings.Join(strings.Fields(statement.SQL), " ")
				if first == "background" {
					return strings.Contains(sql, "coalesce(author ->> 'kind', '')") && strings.Contains(sql, "undelivered_event_ids")
				}
				if citation {
					return strings.Contains(sql, "from messages m") && strings.Contains(sql, "m.id::text = any($1)")
				}
				return strings.Contains(sql, "select body, target, in_reply_to::text, deleted_at is not null from messages")
			})}
			defer trace.Release()
			backgroundConfig := f.database.Pool.Config()
			backgroundConfig.ConnConfig.Tracer = trace
			backgroundStore, backgroundPID := oneConnectionStoreOn(t, backgroundConfig)
			requestConfig := f.database.Pool.Config()
			requestConfig.ConnConfig.Tracer = trace
			requestSystem, _ := oneConnectionStoreOn(t, requestConfig)
			callDeps := f.deps
			callDeps.Store = storetest.Request(t, requestSystem)
			callDeps.Notices = nil
			mux := http.NewServeMux()
			t.Cleanup(Register(mux, t.Context(), callDeps).Wait)
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mux.ServeHTTP(w, r.WithContext(crossRankMark(ctx, "request")))
			})
			backgroundDeps := f.deps
			backgroundDeps.Store = backgroundStore
			caller := directServer(backgroundDeps)
			background := make(chan backgroundMessageResult, 1)
			requested := make(chan *httptest.ResponseRecorder, 1)
			backgroundDone, requestDone := make(chan struct{}), make(chan struct{})
			startedBackground, startedRequest := false, false
			t.Cleanup(func() {
				trace.Release()
				cancel()
				if startedBackground {
					testwait.ReceiveInCleanup(t, "the background propagation participant to stop", backgroundDone)
				}
				if startedRequest {
					testwait.ReceiveInCleanup(t, "the mounted request participant to stop", requestDone)
				}
			})
			startBackground := func() {
				startedBackground = true
				go func() {
					defer close(backgroundDone)
					var result backgroundMessageResult
					if drain {
						result.taken, result.repaired, result.err = backgroundStore.DrainUndeliveredMarks(crossRankMark(ctx, "background"))
					} else {
						result.id, result.err = caller.postSystemMessage(crossRankMark(ctx, "background"), model.Actor{Kind: "system", ID: "dispatch-outbox"}, f.message)
					}
					background <- result
				}()
			}
			startRequest := func() {
				startedRequest = true
				go func() {
					defer close(requestDone)
					requested <- f.crossingRequest(t, handler, citation)
				}()
			}
			var backgroundResult backgroundMessageResult
			deferred := false
			if first == "background" {
				startBackground()
				held := testwait.UntilBeforeAnswer(t, "the producer's completed locked-message read", "background propagation", background, func() (crossRankStatement, bool) {
					select {
					case statement := <-trace.arrived:
						return statement, true
					default:
						return crossRankStatement{}, false
					}
				})
				if held.PID != backgroundPID {
					t.Fatalf("the held producer ran on backend %d, want %d", held.PID, backgroundPID)
				}
				startRequest()
				requestPID := testwait.UntilBeforeAnswer(t, "the mounted request's backend", "the mounted request", requested, func() (uint32, bool) {
					pid := trace.txBackend("request")
					return pid, pid != 0
				})
				if answer, early := storetest.WaitForQueuedBehindBackend(t, f.database, held.PID, requestPID, requested); early {
					t.Fatalf("the mounted request passed the producer before commit: status=%d body=%s", answer.Code, answer.Body.String())
				}
				f.requireMessageOwnerWait(t, ctx, requestPID)
				trace.Release()
				backgroundResult = testwait.Receive(t, "the producer's commit", background)
			} else {
				startRequest()
				held := testwait.UntilBeforeAnswer(t, "the request's completed read of the summary", "the mounted request", requested, func() (crossRankStatement, bool) {
					select {
					case statement := <-trace.arrived:
						return statement, true
					default:
						return crossRankStatement{}, false
					}
				})
				startBackground()
				result, early := storetest.WaitForQueuedBehindBackend(t, f.database, held.PID, backgroundPID, background)
				if early {
					if !drain || result.err != nil || result.taken != 1 || result.repaired != 0 {
						t.Fatalf("the producer ended before the request committed: %+v", result)
					}
					deferred = true
					backgroundResult = result
					var owed int
					if err := f.database.Pool.QueryRow(ctx, `select count(*) from live_undelivered_marks_owed
						where message_id = $1::uuid and next_attempt_at > now()`, f.message.ID).Scan(&owed); err != nil || owed != 1 {
						t.Fatalf("the contended drain retained %d deferred marks: %v", owed, err)
					}
					f.requireTargets(t, "the summary while its request owns it", `select target_project_keys from messages where id = $1::uuid`, []string{"LOCK"}, f.message.ID)
				}
				if !early && !drain {
					f.requireMessageOwnerWait(t, ctx, backgroundPID)
				}
				trace.Release()
				if !early {
					backgroundResult = testwait.Receive(t, "the producer after the request commits", background)
				}
			}
			answer := testwait.Receive(t, "the mounted request's committed answer", requested)
			if answer.Code != http.StatusCreated {
				t.Fatalf("the mounted request did not commit: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if backgroundResult.err != nil || drain && (backgroundResult.taken != 1 || backgroundResult.repaired != 0) || !drain && backgroundResult.id != f.message.ID {
				t.Fatalf("the background participant failed: %+v", backgroundResult)
			}
			if deferred {
				seedExec(t, f.database, "the deferred mark's next eligible pass", `update live_undelivered_marks_owed
					set next_attempt_at = '-infinity' where message_id = $1::uuid`, f.message.ID)
				if taken, repaired, err := backgroundStore.DrainUndeliveredMarks(crossRankMark(ctx, "background")); err != nil || taken != 1 || repaired != 0 {
					t.Fatalf("finish the deferred message: taken=%d repaired=%d err=%v", taken, repaired, err)
				}
			}
			trace.requireNoDeadlocks(t)
			f.requireClosure(t, []string{"LATE", "LOCK"})
			if citation {
				comment := decodeBody[model.Comment](t, answer)
				var tuples int
				if err := f.database.Pool.QueryRow(ctx, `select count(*) from graph_tuples
					where kind = 'mentions' and to_kind = 'message' and to_id = $1 and asserted
					and from_id in (select node_id from comment_blocks where comment_id = $2::uuid)`, f.message.ID, comment.ID).Scan(&tuples); err != nil || tuples != 1 {
					t.Fatalf("the mounted citation committed %d tuples naming the summary: %v", tuples, err)
				}
			} else {
				reply := decodeBody[model.Message](t, answer)
				f.requireTargets(t, "the concurrently committed reply", `select target_project_keys from messages where id = $1::uuid`, []string{"LATE", "LOCK"}, reply.ID)
				f.requireComplete(t, "messages", "id = $1::uuid", reply.ID)
				f.requireTargets(t, "the concurrently committed reply's event", `select target_project_keys from events
					where type like 'message.%' and coalesce(payload ->> 'message_id', payload ->> 'id') = $1`, []string{"LATE", "LOCK"}, reply.ID)
			}
			f.requirePublicControl(t)
			f.requireReferenceVisibility(t, false)
			if drain {
				var owed int
				if err := f.database.Pool.QueryRow(ctx, `select count(*) from live_undelivered_marks_owed where message_id = $1::uuid`, f.message.ID).Scan(&owed); err != nil || owed != 0 {
					t.Fatalf("the completed propagation left %d marks: %v", owed, err)
				}
			}
			t.Logf("%s first: drain=%t citation=%t deferred=%t; both participants committed without 40P01", first, drain, citation, deferred)
		})
	}
}

var _ pgx.QueryTracer = (*backgroundMessageTrace)(nil)
var _ pgx.BatchTracer = (*backgroundMessageTrace)(nil)

func (f backgroundMessageFixture) requireMessageOwnerWait(t *testing.T, ctx context.Context, pid uint32) {
	t.Helper()
	var waiting bool
	if err := f.database.Pool.QueryRow(ctx, `select exists (select from pg_locks
		where pid = $1 and locktype = 'advisory' and classid = $2::oid and not granted)`,
		pid, store.OwnerLockNamespace).Scan(&waiting); err != nil || !waiting {
		t.Fatalf("backend %d did not wait at the common item-owner lock: %v", pid, err)
	}
	holding, err := storetest.HoldsTransactionID(ctx, f.database, pid)
	if err != nil || holding {
		t.Fatalf("backend %d wrote or locked a row before its owner wait: holds transaction id=%t err=%v", pid, holding, err)
	}
}
