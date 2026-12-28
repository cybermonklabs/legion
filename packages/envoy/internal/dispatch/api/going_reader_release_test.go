package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type commandImage struct {
	run, lease, frames, state string
}

func commandStored(t *testing.T, db *store.Store, id string) commandImage {
	t.Helper()
	var got commandImage
	err := db.Pool.QueryRow(t.Context(), `select to_jsonb(r)::text,
		coalesce(r.lease_token::text,''), coalesce((select jsonb_agg(e order by e.sequence)::text
		from going_run_events e where e.run_id = r.id),'[]'), r.state from going_runs r where r.id=$1`, id).
		Scan(&got.run, &got.lease, &got.frames, &got.state)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCommandBrokerCannotTouchRun(t *testing.T) {
	t.Parallel()
	w := newDriveRig(t)
	created := w.rig.serve(brokerRequest(t, http.MethodPost, commandBarRuns, goingRunInput{Words: "Private command"}, "Bearer "+w.personalWriter, ""))
	requireCommandStatus(t, "personal create", created, http.StatusCreated)
	id := idOf(t, "personal run", created)
	path := commandBarRuns + "/" + id
	claim, err := goingrun.Claim(t.Context(), w.raw.Pool, "private-worker", 1)
	if err != nil || claim == nil || claim.ID != id {
		t.Fatalf("claim: %v %v", claim, err)
	}
	if seq, err := goingrun.Append(t.Context(), w.raw.Pool, id, claim.LeaseToken, []goingrun.Frame{{Name: "text", Data: []byte(`{"text":"private frame"}`)}}, nil); err != nil || seq != 1 {
		t.Fatalf("publish frame: %d %v", seq, err)
	}
	before := commandStored(t, w.raw, id)
	if before.state != "working" || before.lease == "" || before.lease != claim.LeaseToken || !strings.Contains(before.frames, "private frame") {
		t.Fatal("missing live lease or initial frame")
	}
	handlerSQL := statementOf(`\bgoing_(runs|run_\w+|plans|plan_\w+)\b`)
	observe := func(req *http.Request) (*httptest.ResponseRecorder, []drivenStatement) {
		t.Helper()
		var response *httptest.ResponseRecorder
		w.tracer.settle(t, "before command")
		queries := w.tracer.window(t, req.URL.Path, 0, func() { response = w.rig.serve(req) })
		return response, queries
	}
	live, statements := observe(brokerRequest(t, http.MethodGet, path, nil, "Bearer "+w.personalReadOnly, ""))
	if live.Code != http.StatusOK || !holdsStatement(statements, handlerSQL) || !strings.Contains(live.Body.String(), "Private command") {
		t.Fatalf("live read did not see its run: %d %s\n%s", live.Code, live.Body, statementList(statements))
	}
	stop := map[string]string{"state": "stopped"}
	for _, suffix := range []string{"", "/plan", "/events", "/state"} {
		method := http.MethodGet
		var body any
		if suffix == "/state" {
			method, body = http.MethodPut, stop
		}
		res, queries := observe(w.caller.presenting(t, method, path+suffix, w.writer, body))
		after := commandStored(t, w.raw, id)
		t.Logf("%s %s status=%d commandSQL=%t run=%s sameLease=%t sameFrames=%t\n%s", method, suffix, res.Code, holdsStatement(queries, handlerSQL), after.state, before.lease == after.lease, before.frames == after.frames, statementList(queries))
		if !holdsStatement(queries, proofInsert) || holdsStatement(queries, handlerSQL) || res.Code != http.StatusNotFound || gateRefusalOf(res).Code != "GOING_RUN_NOT_FOUND" || strings.Contains(res.Body.String(), "private frame") || after != before {
			t.Errorf("broker %s %s reached the run or did not receive a concealed refusal: %d %s", method, suffix, res.Code, res.Body)
		}
	}
	allowed, queries := observe(brokerRequest(t, http.MethodPut, path+"/state", stop, "Bearer "+w.personalWriter, ""))
	after := commandStored(t, w.raw, id)
	if allowed.Code != http.StatusOK || !holdsStatement(queries, handlerSQL) || after.state != "stopped" || after.lease != "" || after.frames == before.frames {
		t.Fatalf("owner Stop failed: %d %s", allowed.Code, allowed.Body)
	}
}

type commandOpening struct {
	*httptest.ResponseRecorder
	opened func()
}

func (out *commandOpening) Flush() {
	out.ResponseRecorder.Flush()
	if out.opened != nil {
		invoke := out.opened
		out.opened = nil
		invoke()
	}
}

func TestCommandOpeningAssertionExpires(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	clock := clocktest.New(time.Now())
	iap := newIAPSocketKeys(t, db, clock)
	handler, _, _ := newTestServer(t, testServerOptions{store: db, identity: iap.identity})
	short := iap.expiring(t, 2*time.Second)
	past := iap.pastExpiry(t, short)
	long := iap.assertion(t, clock.Now().Add(9*time.Minute))
	person := http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		for name, values := range long {
			r.Header[name] = values
		}
		handler.ServeHTTP(out, r)
	})
	id := startCommandBarRun(t, person, "")
	path := commandBarRuns + "/" + id
	claim, err := goingrun.Claim(t.Context(), db.Pool, "iap-reader", 1)
	if err != nil || claim == nil || claim.ID != id {
		t.Fatalf("claim: %v %v", claim, err)
	}
	out := &commandOpening{ResponseRecorder: httptest.NewRecorder(), opened: func() {
		clock.Set(past)
		if _, err := goingrun.Append(t.Context(), db.Pool, id, claim.LeaseToken, []goingrun.Frame{{Name: "text", Data: []byte(`{"text":"after expiry"}`)}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := goingrun.Stop(t.Context(), db.Pool, id, "a.person@example.com", "done"); err != nil {
			t.Fatal(err)
		}
	}}
	r := httptest.NewRequest(http.MethodGet, path+"/events", nil)
	r.Header = short.Clone()
	handler.ServeHTTP(out, r)
	if out.Code != http.StatusOK || out.opened != nil || strings.Contains(out.Body.String(), "id:") || strings.Contains(out.Body.String(), "after expiry") || !strings.Contains(out.Body.String(), "CALL_REFUSED") {
		t.Errorf("expired assertion delivered a frame or did not refuse: %d %s", out.Code, out.Body)
	}
	control := dispatchRequest(t, person, http.MethodGet, path+"/events", nil, "")
	if control.Code != http.StatusOK || !strings.Contains(control.Body.String(), "after expiry") {
		t.Fatalf("live assertion lost its frame: %d %s", control.Code, control.Body)
	}
}

type commandSnapshotClose struct {
	watch, saw atomic.Bool
	events     bool
	withdraw   func()
}

func (p *commandSnapshotClose) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if p.events {
		if strings.Contains(data.SQL, "select r.state, e.sequence, e.name, e.data") && p.watch.CompareAndSwap(true, false) {
			return context.WithValue(ctx, p, true)
		}
		return ctx
	}
	if p.watch.Load() && (strings.Contains(data.SQL, "from going_run_sources") || strings.Contains(data.SQL, "select r.id::text from going_runs r where r.author_login")) {
		p.saw.Store(true)
	}
	if p.saw.Load() && data.SQL == "rollback" && p.watch.CompareAndSwap(true, false) {
		return context.WithValue(ctx, p, true)
	}
	return ctx
}

func (p *commandSnapshotClose) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(p) != nil && data.Err == nil {
		p.withdraw()
	}
}

func TestCommandWithdrawalAtRelease(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"history", "status", "events"} {
		t.Run(route, func(t *testing.T) {
			probe := &commandSnapshotClose{events: route == "events"}
			w := newHeaderCommandWitnessWithOptions(t, testServerOptions{tracer: probe})
			source := createTestIssue(t, w.bob, "CHART", "Revoke me")
			id := startCommandBarRun(t, w.alice, "")
			path := commandBarRuns + "/" + id
			requireCommandStatus(t, "stop before replay", dispatchRequest(t, w.alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
			if err := recordGoingSources(t.Context(), w.db.Pool, id, "dispatch_read", []string{"/api/v2/issues/" + source}, nil); err != nil {
				t.Fatal(err)
			}
			if route == "history" {
				path = commandBarRuns
			} else if route == "events" {
				path += "/events"
			}
			get := func() *httptest.ResponseRecorder { return dispatchRequest(t, w.alice, http.MethodGet, path, nil, "") }
			live := get()
			if live.Code != http.StatusOK || !strings.Contains(live.Body.String(), "stopped") {
				t.Fatalf("missing visible control: %d %s", live.Code, live.Body)
			}
			var withdrew atomic.Bool
			probe.withdraw = func() {
				s7Exec(t, w.db, `update projects set visibility='private', owner=$1 where key='CHART'`, commandWitnessBob)
				withdrew.Store(true)
			}
			probe.watch.Store(true)
			got := get()
			if !withdrew.Load() {
				t.Fatal("source withdrawal before release was not observed")
			}
			if strings.Contains(got.Body.String(), "stopped") || strings.Contains(got.Body.String(), id) || strings.Contains(got.Body.String(), "What changed?") {
				t.Fatalf("withdrawal before release still disclosed run: %d %s", got.Code, got.Body)
			}
			switch route {
			case "history":
				if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"total":0`) {
					t.Fatalf("withdrawn History: %d %s", got.Code, got.Body)
				}
			case "status":
				requireCommandStatus(t, "withdrawn status", got, http.StatusNotFound)
			case "events":
				if !strings.Contains(got.Body.String(), "CALL_REFUSED") || strings.Contains(got.Body.String(), "id:") {
					t.Fatalf("withdrawn events: %d %s", got.Code, got.Body)
				}
			}
		})
	}
}

func TestCommandSevenDayBoundary(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	id := startCommandBarRun(t, handler, "alice")
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var login string
	for _, us := range []int{1, 0, -1} {
		if err := tx.QueryRow(ctx, `update going_runs set created_at=now()-interval '168 hours'+$2::int*interval '1 microsecond' where id=$1 returning author_login`, id, us).Scan(&login); err != nil {
			t.Fatal(err)
		}
		items, total, err := goingrun.History(ctx, tx, login, 10, 0, func(string) (bool, error) { return true, nil })
		if err != nil {
			t.Fatal(err)
		}
		_, err = goingrun.Read(ctx, tx, id, login)
		t.Logf("microseconds inside seven days=%d history=%d read=%v", us, total, err)
		if us > 0 && (total != 1 || len(items) != 1 || items[0].ID != id || err != nil) || us <= 0 && (total != 0 || len(items) != 0 || !errors.Is(err, pgx.ErrNoRows)) {
			t.Fatalf("retention mismatch at %d microseconds", us)
		}
	}
}

func TestCommandStopRequiresAuthorityAtCommit(t *testing.T) {
	t.Parallel()
	for _, loss := range []string{"signout", "token", "source"} {
		t.Run(loss, func(t *testing.T) {
			ctx := t.Context()
			w := newCommandWitness(t)
			source := createTestIssue(t, w.bob, "CHART", "withdrawn reference")
			id := startCommandBarRun(t, w.alice, "")
			claim, err := goingrun.Claim(ctx, w.db.Pool, "stop-witness", 1)
			if err != nil || claim == nil || claim.ID != id {
				t.Fatalf("claim: %v %v", claim, err)
			}
			if seq, err := goingrun.Append(ctx, w.db.Pool, id, claim.LeaseToken, []goingrun.Frame{{Name: "text", Data: []byte(`{"text":"before"}`)}}, nil); err != nil || seq != 1 {
				t.Fatalf("seed frame: %d %v", seq, err)
			}
			if err := recordGoingSources(ctx, w.db.Pool, id, "dispatch_read", []string{"/api/v2/issues/" + source}, nil); err != nil {
				t.Fatal(err)
			}
			before := commandStored(t, w.db, id)
			if before.state != "working" || before.lease != claim.LeaseToken || before.frames == "[]" {
				t.Fatal("no live lease or frame")
			}
			path := commandBarRuns + "/" + id
			req := newDispatchRequest(t, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, "")
			var tokenID string
			if loss == "token" {
				token := mintPersonalToken(t, w.alice, "", "stop my run", []string{"person"})
				tokenID = token.ID
				req.Header.Set("Authorization", "Bearer "+token.Token)
			} else {
				req.AddCookie(w.aliceCookie)
			}
			gate, err := w.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(ctx)
			if _, err := gate.Exec(ctx, `lock table going_run_events in share mode`); err != nil {
				t.Fatal(err)
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { out := httptest.NewRecorder(); w.handler.ServeHTTP(out, req); done <- out }()
			storetest.WaitForLockWaiters(t, gate, 1)
			switch loss {
			case "signout":
				_, err = gate.Exec(ctx, `update user_sessions set generation=generation+1 where login=$1`, commandWitnessAlice)
			case "token":
				_, err = gate.Exec(ctx, `update agent_tokens set revoked_at=clock_timestamp() where id=$1`, tokenID)
			case "source":
				_, err = gate.Exec(ctx, `update projects set visibility='private',owner=$1 where key='CHART'`, commandWitnessBob)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := gate.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			res := awaitResponse(t, done)
			after := commandStored(t, w.db, id)
			t.Logf("loss=%s HTTP=%d state=%s sameRun=%t sameLease=%t sameFrames=%t", loss, res.Code, after.state, before.run == after.run, before.lease == after.lease, before.frames == after.frames)
			if res.Code != http.StatusNotFound || before != after || gateRefusalOf(res).Code != "GOING_RUN_NOT_FOUND" {
				t.Fatalf("refused Stop changed a working run or revealed its existence: %d %s", res.Code, res.Body)
			}
		})
	}
}
