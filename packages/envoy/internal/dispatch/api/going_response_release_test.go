package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func commandWriterCanEnter(t *testing.T, db *store.Store, project string) bool {
	t.Helper()
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	locked, err := store.TryLockOwners(t.Context(), tx, store.ProjectOwner(project))
	if err != nil {
		t.Fatal(err)
	}
	return len(locked) == 1
}

type commandWire struct {
	*httptest.ResponseRecorder
	check        func()
	stream       bool
	flushed      int
	frameBatches int
}

func (out *commandWire) WriteHeader(status int) {
	if !out.stream && (status == http.StatusOK || status == http.StatusNotModified) {
		out.check()
	}
	out.ResponseRecorder.WriteHeader(status)
}

func (out *commandWire) Flush() {
	pending := out.Body.Bytes()[out.flushed:]
	if out.stream && strings.Contains(string(pending), "id: ") {
		out.frameBatches++
		out.check()
	}
	out.flushed = out.Body.Len()
	out.ResponseRecorder.Flush()
}

func TestCommandWireRelease(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"history", "status", "plan", "events", "state", "plan-review", "reversal"} {
		t.Run(route, func(t *testing.T) {
			w := newCommandWitness(t)
			source := createTestIssue(t, w.bob, "CHART", "withdraw this source")
			issue := createTestIssue(t, w.alice, "FERRY", "before rename")
			path, client := w.propose(t, "private chart note", e4Rename(t, issue, "after rename"))
			plan := w.readPlan(t, path)
			if err := recordGoingSources(t.Context(), w.db.Pool, plan.Run, "dispatch_read", []string{"/api/v2/issues/" + source}, nil); err != nil {
				t.Fatal(err)
			}
			method, target := http.MethodGet, path+"/"+route
			var body any
			switch route {
			case "history":
				target = commandBarRuns
			case "status":
				target = path
			case "events":
				requireCommandStatus(t, "end the stream", dispatchRequest(t, w.alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
			case "state":
				method, body = http.MethodPut, map[string]string{"state": "stopped"}
			case "plan-review":
				method, body = http.MethodPut, map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{{Row: 0, Tick: true}}}
			case "reversal":
				method = http.MethodPut
				requireCommandStatus(t, "approve", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
				applyCommandRows(t, client, plan.Run, []int{0})
			}
			const key = "wire-release"
			send := func(tag string, expectLock bool) *httptest.ResponseRecorder {
				t.Helper()
				r := newDispatchRequest(t, method, target, body, "")
				if route == "reversal" {
					r = httptest.NewRequest(method, target, nil)
				}
				if method == http.MethodPut {
					r.Header.Set(contracts.IdempotencyKeyHeader, key)
				}
				if tag != "" {
					r.Header.Set("If-None-Match", tag)
				}
				checked := false
				out := &commandWire{ResponseRecorder: httptest.NewRecorder(), stream: route == "events", check: func() {
					checked = true
					if commandWriterCanEnter(t, w.db, "CHART") {
						t.Errorf("%s: source writer crossed actual send, conditional=%t", route, tag != "")
					}
				}}
				w.alice.ServeHTTP(out, r)
				if out.stream {
					t.Logf("numbered frame batches=%d flushed=%d bytes=%d", out.frameBatches, out.flushed, out.Body.Len())
					if out.frameBatches == 0 || out.flushed != out.Body.Len() {
						t.Fatal("no complete numbered frame flush")
					}
				}
				t.Logf("%s HTTP=%d conditional=%t replay=%t checked=%t", route, out.Code, tag != "", replayed(out.ResponseRecorder), checked)
				if checked != expectLock || !commandWriterCanEnter(t, w.db, "CHART") {
					t.Errorf("wrong wire coverage or lock survived send: checked=%t expected=%t", checked, expectLock)
				}
				return out.ResponseRecorder
			}
			first := send("", true)
			requireCommandStatus(t, "live", first, http.StatusOK)
			if route == "events" {
				return
			}
			tag := first.Header().Get("ETag")
			if method == http.MethodPut {
				if first.Header().Get(contracts.IdempotencyKeyHeader) != key || replayed(first) {
					t.Fatal("first request bypassed the key")
				}
				live := send("", true)
				if live.Code != http.StatusOK || !replayed(live) || live.Body.String() != first.Body.String() {
					t.Fatalf("live replay changed the receipt: %d %s", live.Code, live.Body)
				}
			} else {
				if tag == "" {
					t.Fatal("read lacked a conditional tag")
				}
				requireCommandStatus(t, "conditional", send(tag, true), http.StatusNotModified)
			}
			before := commandStored(t, w.db, plan.Run)
			s7Exec(t, w.db, `update projects set visibility='private',owner=$1 where key='CHART'`, commandWitnessBob)
			denied := send(tag, route == "history")
			if commandStored(t, w.db, plan.Run) != before || strings.Contains(denied.Body.String(), plan.Run) || strings.Contains(denied.Body.String(), "private chart note") {
				t.Errorf("withdrawal disclosed or changed the saved run: %d %s", denied.Code, denied.Body)
			}
			if route == "history" {
				requireCommandStatus(t, "filtered history", denied, http.StatusOK)
			} else {
				requireCommandStatus(t, "withdrawn", denied, http.StatusNotFound)
			}
		})
	}
	t.Run("resume-after-send", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, "FERRY", "Before approval")
		path, _ := w.propose(t, "Rename the issue", e4Rename(t, issue, "After approval"))
		plan := w.readPlan(t, path)
		woken, done := w.server.goingRunEvents.wait("")
		defer done()

		claim := func() *goingrun.Claimed {
			t.Helper()
			run, err := goingrun.Claim(t.Context(), w.db.Pool, "approval-witness", 1)
			if err != nil {
				t.Fatal(err)
			}
			return run
		}
		flushed := false
		out := &commandOpening{ResponseRecorder: httptest.NewRecorder(), opened: func() {
			flushed = true
			if run := claim(); run != nil {
				t.Fatalf("the flush did not hold the queued row: %s", run.ID)
			}
			select {
			case <-woken:
				t.Error("the worker was woken while its claim still skipped the locked run")
			default:
			}
		}}
		r := newDispatchRequest(t, http.MethodPut, path+"/plan-review", map[string]any{
			"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{{Row: 0, Tick: true}},
		}, "")
		w.alice.ServeHTTP(out, r)
		requireCommandStatus(t, "approve", out.ResponseRecorder, http.StatusOK)
		if !flushed {
			t.Fatal("the approval did not reach the protected wire flush")
		}
		select {
		case <-woken:
		default:
			t.Fatal("the worker was not woken after the response released its lock")
		}
		if run := claim(); run == nil || run.ID != plan.Run {
			t.Fatalf("the worker could not claim the approved run after flush: %+v", run)
		}
	})
}

type commandCommitProbe struct {
	armed atomic.Bool
	after func()
}

func (p *commandCommitProbe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if d.SQL == "commit" && p.armed.Load() {
		return context.WithValue(ctx, p, true)
	}
	return ctx
}

func (p *commandCommitProbe) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if ctx.Value(p) != nil && d.Err == nil && p.armed.Load() {
		p.after()
	}
}

func TestCommandStopAfterCommit(t *testing.T) {
	t.Parallel()
	probe := &commandCommitProbe{}
	db := storetest.Open(t)
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{store: db, tracer: probe})
	source := createTestIssue(t, w.bob, "CHART", "remove after commit")
	id := startCommandBarRun(t, w.alice, "")
	if err := recordGoingSources(t.Context(), db.Pool, id, "dispatch_read", []string{"/api/v2/issues/" + source}, nil); err != nil {
		t.Fatal(err)
	}
	probe.after = func() {
		if commandStored(t, db, id).state == "stopped" && probe.armed.CompareAndSwap(true, false) {
			s7Exec(t, db, `update projects set visibility='private',owner=$1 where key='CHART'`, commandWitnessBob)
		}
	}
	probe.armed.Store(true)
	stop := func() *httptest.ResponseRecorder {
		return keyedRequest(t, w.alice, http.MethodPut, commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "", "post-commit-stop")
	}
	first := stop()
	stored := commandStored(t, db, id)
	t.Logf("committed=%s HTTP=%d body=%q", stored.state, first.Code, first.Body)
	if probe.armed.Load() || stored.state != "stopped" || stored.lease != "" || !strings.Contains(stored.frames, "stopped") || first.Code != http.StatusNoContent || first.Body.Len() != 0 {
		t.Fatal("Stop did not acknowledge the completed change without the withdrawn content")
	}
	retry := stop()
	if retry.Code != http.StatusNotFound || retry.Body.Len() == 0 || commandStored(t, db, id) != stored {
		t.Fatalf("withdrawn retry: %d %s", retry.Code, retry.Body)
	}
}

func TestCommandFirstSourceDuringHistory(t *testing.T) {
	t.Parallel()
	probe := &commandSnapshotClose{}
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{tracer: probe})
	id := startCommandBarRun(t, w.alice, "")
	source := createTestIssue(t, w.bob, "CHART", "first reference")
	var next string
	probe.withdraw = func() {
		next = startCommandBarRun(t, w.alice, "")
		if err := recordGoingSources(t.Context(), w.db.Pool, id, "dispatch_read", []string{"/api/v2/issues/" + source}, nil); err != nil {
			t.Fatal(err)
		}
		s7Exec(t, w.db, `update projects set visibility='private',owner=$1 where key='CHART'`, commandWitnessBob)
	}
	probe.watch.Store(true)
	out := dispatchRequest(t, w.alice, http.MethodGet, commandBarRuns, nil, "")
	if probe.watch.Load() || out.Code != http.StatusOK || strings.Contains(out.Body.String(), id) || !strings.Contains(out.Body.String(), `"total":0`) {
		t.Fatalf("initially unsourced page was not rechecked: %d %s", out.Code, out.Body)
	}
	fresh := dispatchRequest(t, w.alice, http.MethodGet, commandBarRuns, nil, "")
	if next == "" || !strings.Contains(fresh.Body.String(), next) || !strings.Contains(fresh.Body.String(), `"total":1`) {
		t.Fatalf("next History snapshot missed the new turn: %d %s", fresh.Code, fresh.Body)
	}
}

type commandOrderProbe struct {
	commandCommitProbe
	watch          atomic.Bool
	single, paired atomic.Int32
	both           chan struct{}
}

func (p *commandOrderProbe) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *commandOrderProbe) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, d pgx.TraceBatchQueryData) {
	if !p.watch.Load() || d.Err != nil || (d.SQL != store.OwnerLockStatement && d.SQL != store.OwnersLockShared) {
		return
	}
	keys := d.Args[1].([]string)
	chart := slices.Contains(keys, store.ProjectOwner("CHART").LockKey())
	ferry := slices.Contains(keys, store.ProjectOwner("FERRY").LockKey())
	if !chart && !ferry {
		return
	}
	if len(keys) == 2 && chart && ferry {
		p.paired.Add(1)
		return
	}
	if p.single.Add(1) == 2 {
		close(p.both)
	}
	select {
	case <-p.both:
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
}

func (p *commandOrderProbe) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestCommandHistoryLockOrder(t *testing.T) {
	t.Parallel()
	probe := &commandOrderProbe{both: make(chan struct{})}
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{tracer: probe})
	a := createTestIssue(t, w.bob, "CHART", "first")
	b := createTestIssue(t, w.bob, "FERRY", "second")
	for _, person := range []http.Handler{w.alice, w.bob} {
		for _, source := range []string{a, b} {
			id := startCommandBarRun(t, person, "")
			if err := recordGoingSources(t.Context(), w.db.Pool, id, "dispatch_read", []string{"/api/v2/issues/" + source}, nil); err != nil {
				t.Fatal(err)
			}
		}
		a, b = b, a
	}
	probe.watch.Store(true)
	done := make(chan *httptest.ResponseRecorder, 2)
	for _, person := range []http.Handler{w.alice, w.bob} {
		go func() {
			out := httptest.NewRecorder()
			person.ServeHTTP(out, httptest.NewRequest(http.MethodGet, commandBarRuns, nil))
			done <- out
		}()
	}
	for range 2 {
		res := awaitResponse(t, done)
		t.Logf("HTTP=%d single=%d paired=%d", res.Code, probe.single.Load(), probe.paired.Load())
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"total":2`) {
			t.Errorf("opposite History order failed: %d %s", res.Code, res.Body)
		}
	}
	if probe.paired.Load() != 2 || probe.single.Load() != 0 {
		t.Error("both History requests must hold the complete project set")
	}
}

func TestCommandMutationAssertionExpires(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"plan-review", "reversal"} {
		t.Run(route, func(t *testing.T) {
			db := storetest.Open(t)
			clock := clocktest.New(time.Now())
			iap := newIAPSocketKeys(t, db, clock)
			short := iap.expiring(t, 2*time.Second)
			past := iap.pastExpiry(t, short)
			long := iap.assertion(t, clock.Now().Add(9*time.Minute))
			mux, _, _, served := newRegisteredTestServer(t, testServerOptions{store: db, identity: iap.identity})
			person := http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				for name, values := range long {
					r.Header[name] = values
				}
				mux.ServeHTTP(out, r)
			})
			w := commandWitness{db: db, alice: person, server: served}
			issue := createTestIssue(t, person, "FERRY", "initial title")
			path, client := w.propose(t, "rename the issue", e4Rename(t, issue, "approved title"))
			plan := w.readPlan(t, path)
			var body any = map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{{Row: 0, Tick: true}}}
			lock := `lock table going_run_events in share mode`
			if route == "reversal" {
				requireCommandStatus(t, "approve", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
				applyCommandRows(t, client, plan.Run, []int{0})
				body = nil
				lock = `lock table going_plan_landings in share mode`
			}
			image := func() string {
				var data string
				err := db.Pool.QueryRow(t.Context(), `select jsonb_build_array((select to_jsonb(p) from going_plans p where run_id=$1),(select to_jsonb(g) from going_run_grants g where run_id=$1),(select jsonb_agg(to_jsonb(l)) from going_plan_landings l where run_id=$1),(select title from issues where key=$2))::text`, plan.Run, issue).Scan(&data)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			before, state := image(), commandStored(t, db, plan.Run)
			gate, err := db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(t.Context())
			if _, err = gate.Exec(t.Context(), lock); err != nil {
				t.Fatal(err)
			}
			r := newDispatchRequest(t, http.MethodPut, path+"/"+route, body, "")
			if route == "reversal" {
				r = httptest.NewRequest(http.MethodPut, path+"/"+route, nil)
			}
			for name, values := range short {
				r.Header[name] = values
			}
			r.Header.Set(contracts.IdempotencyKeyHeader, "expires-mid-write")
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { out := httptest.NewRecorder(); mux.ServeHTTP(out, r); done <- out }()
			storetest.WaitForLockWaiters(t, gate, 1)
			clock.Set(past)
			if err = gate.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			result := awaitResponse(t, done)
			same := image() == before && state == commandStored(t, db, plan.Run)
			t.Logf("%s expired after admission HTTP=%d sameRunPlanGrantTitleAndReversal=%t", route, result.Code, same)
			if result.Code != http.StatusConflict || !same {
				t.Fatalf("expired credential changed data or did not refuse: %d %s", result.Code, result.Body)
			}
			live := httptest.NewRecorder()
			fresh := newDispatchRequest(t, http.MethodPut, path+"/"+route, body, "")
			if route == "reversal" {
				fresh = httptest.NewRequest(http.MethodPut, path+"/"+route, nil)
			}
			fresh.Header.Set(contracts.IdempotencyKeyHeader, "still-live")
			person.ServeHTTP(live, fresh)
			requireCommandStatus(t, "fresh assertion", live, http.StatusOK)
			if image() == before {
				t.Fatal("fresh assertion did not change data")
			}
		})
	}
}
