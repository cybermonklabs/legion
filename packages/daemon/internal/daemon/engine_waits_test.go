package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineWakeUsesEnvoyForTheDeclaredSession(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	wait := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000012", "architect-session", true)
	assertEngineWake(t, ctx, w, wait)
}

func seedEngineWait(t *testing.T, ctx context.Context, w *workflowRuntime, attemptID, session string, ready bool) record.EngineWait {
	t.Helper()
	at := w.clockNow()
	wait := record.EngineWait{ID: "after-report", AttemptID: attemptID,
		Issue: "TEST-215", RunEpoch: 2, ModeEpoch: 1, SessionID: session,
		WaitingOn: "a report", DeclaredAt: at.Add(-time.Hour), Deadline: at}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		a := record.SessionAttempt{ID: wait.AttemptID, Issue: wait.Issue, Revision: 10, RunEpoch: 2, ModeEpoch: 1,
			Role: "architect", Claim: "legion-test-test-215-" + session, IntentAt: wait.DeclaredAt}
		if _, _, err := record.WantSessionAttempt(ctx, tx, a); err != nil {
			return err
		}
		if _, _, err := record.StartSessionAttempt(ctx, tx, a.ID, 1, session); err != nil {
			return err
		}
		if _, _, err := record.RunSessionAttempt(ctx, tx, a.ID, 1, session, wait.DeclaredAt); err != nil {
			return err
		}
		if _, accepted, err := record.RegisterEngineWait(ctx, tx, w.dispatchProject, wait); err != nil || !accepted {
			t.Fatalf("declare wait: accepted %v, error %v", accepted, err)
		}
		if !ready {
			return nil
		}
		if err := record.MarkEngineWaitFact(ctx, tx, w.dispatchProject, record.EngineWaitKey{AttemptID: a.ID, WaitID: wait.ID}, at); err != nil {
			return err
		}
		if woken, err := record.ResolveEngineWait(ctx, tx, w.dispatchProject, a.ID, wait.ID, at); err != nil || !woken {
			t.Fatalf("resolve deadline: woken %v, error %v", woken, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return wait
}

func assertEngineWake(t *testing.T, ctx context.Context, w *workflowRuntime, wait record.EngineWait) {
	t.Helper()
	type sentWake struct {
		Target        string `json:"target_session"`
		Source        string `json:"source"`
		SourceSession string `json:"source_session"`
		Text          string `json:"message"`
		ID            string `json:"idempotency_key"`
		Attempt       string `json:"recipient_attempt"`
		ConnectedOnly bool   `json:"connected_only"`
	}
	requests := make(chan sentWake, 2)
	listener := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var sent sentWake
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" || json.NewDecoder(req.Body).Decode(&sent) != nil {
			http.Error(rw, "wrong Envoy send", http.StatusBadRequest)
			return
		}
		if err := store.Transact(pg.Worker(req.Context(), pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
			a, found, err := record.ReadSessionAttempt(ctx, tx, wait.AttemptID)
			if err != nil || !found || a.State != record.SessionRunning {
				return fmt.Errorf("wake recipient sees attempt state %q, want running (error %v)", a.State, err)
			}
			return nil
		}); err != nil {
			t.Error(err)
			http.Error(rw, err.Error(), http.StatusConflict)
			return
		}
		requests <- sent
		_, _ = rw.Write([]byte(`{"event_id":"wake-event"}`))
	}))
	defer listener.Close()
	w.outbox.notices = notify.New(listener.URL, "")
	facts := make(chan engineevent.EngineSessionFactRequest, 2)
	now := w.clockNow()
	w.now = func() time.Time { return now }
	writer := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var fact engineevent.EngineSessionFactRequest
		if req.Method != http.MethodPost || req.URL.Path != "/api/v2/issues/"+wait.Issue+"/session-facts" ||
			json.NewDecoder(req.Body).Decode(&fact) != nil {
			http.Error(rw, "wrong Dispatch request", http.StatusBadRequest)
			return
		}
		facts <- fact
		if len(facts) == 1 {
			http.Error(rw, "the answer was lost", http.StatusServiceUnavailable)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":12,"result":null}`, fact.RequestID)
	}))
	defer writer.Close()
	w.engineFacts = dispatch.New(writer.URL, 1, nil)
	if err := w.deliverEngineWake(ctx, wait); err != nil {
		t.Fatal(err)
	}
	retries := make(engineDeliveryRetries)
	if err := w.recordEngineWakeFacts(ctx, retries); err == nil {
		t.Fatal("the lost wake fact was not reported")
	}
	now = now.Add(time.Second)
	if err := w.deliverEngineWake(ctx, wait); err != nil {
		t.Fatal(err)
	}
	if err := w.recordEngineWakeFacts(ctx, retries); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 {
		t.Fatalf("sent %d wakes, want one", len(requests))
	}
	sent := <-requests
	if sent.Target != wait.SessionID || sent.Source != "agent" || sent.SourceSession != "legion-daemon:TEST" || !sent.ConnectedOnly ||
		sent.Attempt != wait.AttemptID || sent.ID != "engine-wait:"+wait.AttemptID+":"+wait.ID ||
		sent.Text != "Your wait ended. Read your work record in Dispatch." {
		t.Fatalf("wrong exact-session wake: %d requests, %+v", len(requests), sent)
	}
	if len(facts) != 2 {
		t.Fatalf("posted %d running facts for the wake, want a post and its retry", len(facts))
	}
	first, fact := <-facts, <-facts
	if first.RequestID != fact.RequestID {
		t.Fatalf("wake fact changed request identity: %s, %s", first.RequestID, fact.RequestID)
	}
	if fact.State != "running" || fact.Cause != "running" || fact.SessionAttempt != wait.AttemptID ||
		fact.SessionID == nil || *fact.SessionID != wait.SessionID {
		t.Fatalf("wrong Dispatch wake fact: %+v", fact)
	}
}

func TestEngineWaitPassIsolatesFailedFactsAndStoppedRecipients(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	now := w.clockNow()
	w.now = func() time.Time { return now }
	failed := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000010", "fact-failed", false)
	stopped := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000011", "stopped-session", true)
	running := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000012", "running-session", false)
	sent := make(chan string, 6)
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/messages/send":
			var msg struct {
				Target        string `json:"target_session"`
				ConnectedOnly bool   `json:"connected_only"`
			}
			if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
				http.Error(rw, err.Error(), http.StatusBadRequest)
				return
			}
			sent <- msg.Target
			if msg.Target == stopped.SessionID && msg.ConnectedOnly {
				http.Error(rw, "the session is stopped", http.StatusConflict)
			}
		case "/api/v2/issues/TEST-215/session-facts":
			var fact engineevent.EngineSessionFactRequest
			if err := json.NewDecoder(req.Body).Decode(&fact); err != nil {
				http.Error(rw, err.Error(), http.StatusBadRequest)
				return
			}
			if fact.SessionAttempt == failed.AttemptID {
				http.Error(rw, "the answer was lost", http.StatusServiceUnavailable)
				return
			}
			rw.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":12,"result":null}`, fact.RequestID)
		default:
			http.NotFound(rw, req)
		}
	}))
	defer server.Close()
	w.outbox.notices = notify.New(server.URL, "")
	w.engineFacts = dispatch.New(server.URL, 1, nil)
	retries := make(engineDeliveryRetries)
	if deadline, err := w.engineWaitPass(ctx, retries); !errors.Is(err, notify.ErrSessionNotConnected) ||
		deadline == nil || deadline.Before(now.Add(500*time.Millisecond)) || deadline.After(now.Add(time.Second)) {
		t.Fatalf("settle with a stopped session: retry at %v, error %v", deadline, err)
	}
	if got := len(sent); got != 2 {
		t.Fatalf("addressed %d sessions, want the stopped recipient and the unrelated live recipient", got)
	}
	if _, err := w.engineWaitPass(ctx, retries); err != nil || len(sent) != 2 {
		t.Fatalf("an unrelated alert retried a backed-off action: %d sends, %v", len(sent), err)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, check := range []struct{ id, state string }{
			{failed.AttemptID, record.SessionWaiting}, {stopped.AttemptID, record.SessionWanted},
			{running.AttemptID, record.SessionRunning},
		} {
			a, found, err := record.ReadSessionAttempt(ctx, tx, check.id)
			if err != nil || !found || a.State != check.state {
				t.Fatalf("attempt %s state %s, error %v; want %s", check.id, a.State, err, check.state)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEngineWakeRetriesOnlyWhileItsExactAttemptCanReceive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		replies          [3]int
		state            string
		restart, replace bool
	}{
		{name: "stopped then reconnects", replies: [3]int{409, 409, 409}, state: record.SessionWanted},
		{name: "missing then reconnects", replies: [3]int{404, 404, 404}, state: record.SessionWanted},
		{name: "transient failure then daemon restarts", replies: [3]int{503, 503, 503}, state: record.SessionRunning, restart: true},
		{name: "lost reply then disconnected", replies: [3]int{503, 409, 409}, state: record.SessionRunning, restart: true},
		{name: "stopped then replaced", replies: [3]int{409, 409, 409}, state: record.SessionWanted, replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _, _ := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			now := w.clockNow()
			w.now = func() time.Time { return now }
			wait := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000012", "architect-session", true)
			type message struct {
				Target        string `json:"target_session"`
				Key           string `json:"idempotency_key"`
				Attempt       string `json:"recipient_attempt"`
				ConnectedOnly bool   `json:"connected_only"`
			}
			sent := make(chan message, 5)
			facts := make(chan engineevent.EngineSessionFactRequest, 2)
			server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/v1/messages/send":
					var msg message
					if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
						t.Error(err)
						http.Error(rw, "invalid wake", http.StatusBadRequest)
						return
					}
					sent <- msg
					if n := len(sent); n <= len(tc.replies) {
						http.Error(rw, "wake not confirmed", tc.replies[n-1])
						return
					}
					_, _ = rw.Write([]byte(`{"event_id":"wake-event"}`))
				case "/api/v2/issues/TEST-215/session-facts":
					var fact engineevent.EngineSessionFactRequest
					if err := json.NewDecoder(req.Body).Decode(&fact); err != nil {
						t.Error(err)
						http.Error(rw, "invalid fact", http.StatusBadRequest)
						return
					}
					facts <- fact
					rw.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":12,"result":null}`, fact.RequestID)
				default:
					http.NotFound(rw, req)
				}
			}))
			defer server.Close()
			w.outbox.notices = notify.New(server.URL, "")
			w.engineFacts = dispatch.New(server.URL, 1, nil)
			retries := make(engineDeliveryRetries)
			var deadline *time.Time
			for n := 1; n <= 3; n++ {
				var err error
				deadline, err = w.engineWaitPass(ctx, retries)
				disconnected := tc.replies[n-1] != http.StatusServiceUnavailable
				if deadline == nil || err == nil || errors.Is(err, notify.ErrSessionNotConnected) != disconnected {
					t.Fatalf("wake failure %d: deadline %v, error %v", n, deadline, err)
				}
				if len(sent) != n || len(facts) != 0 {
					t.Fatalf("on failure %d sent %d wakes and %d running facts", n, len(sent), len(facts))
				}
				if n < 3 {
					now = *deadline
				}
			}
			if delay := deadline.Sub(now); delay < 2*time.Second || delay > 4*time.Second {
				t.Errorf("third failed wake retries after %s, want 2s to 4s", delay)
			}
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				attempt, found, err := record.ReadSessionAttempt(ctx, tx, wait.AttemptID)
				if err != nil || !found || attempt.State != tc.state {
					t.Fatalf("after Envoy refused or lost the reply, attempt state %q, found %t, error %v; want %s", attempt.State, found, err, tc.state)
				}
				if !tc.replace {
					return nil
				}
				return record.ReplaceSessionAttempt(ctx, tx, attempt, "00000000-0000-4000-8000-000000000013", 11, now)
			}); err != nil {
				t.Fatal(err)
			}
			now = now.Add(100 * time.Millisecond)
			next, err := w.engineWaitPass(ctx, retries)
			if err != nil || len(sent) != 3 || len(facts) != 0 {
				t.Fatalf("unscheduled pass sent %d wakes and %d running facts, error %v", len(sent), len(facts), err)
			}
			if tc.replace {
				if next != nil {
					t.Fatalf("a replaced attempt still scheduled a wake retry at %v", next)
				}
				now = *deadline
				if next, err := w.engineWaitPass(ctx, retries); next != nil || err != nil || len(sent) != 3 || len(facts) != 0 {
					t.Fatalf("after the old deadline, sent %d wakes and %d running facts; retry %v, error %v", len(sent), len(facts), next, err)
				}
				return
			}
			if next == nil || !next.Equal(*deadline) {
				t.Fatalf("unrelated pass changed wake retry from %v to %v", deadline, next)
			}
			if tc.restart {
				retries = make(engineDeliveryRetries)
			} else {
				now = *deadline
			}
			if next, err := w.engineWaitPass(ctx, retries); next != nil || err != nil {
				t.Fatalf("retry with a connected recipient: next %v, error %v", next, err)
			}
			if next, err := w.engineWaitPass(ctx, retries); next != nil || err != nil {
				t.Fatalf("pass after sending the wake: next %v, error %v", next, err)
			}
			if len(sent) != 4 || len(facts) != 1 {
				t.Fatalf("after reconnect sent %d wakes and %d running facts, want four tries and one fact", len(sent), len(facts))
			}
			want := message{Target: wait.SessionID, Key: "engine-wait:" + wait.AttemptID + ":" + wait.ID, Attempt: wait.AttemptID, ConnectedOnly: true}
			for range 4 {
				if got := <-sent; got != want {
					t.Fatalf("wake changed across retry: %+v, want %+v", got, want)
				}
			}
			if fact := <-facts; fact.SessionAttempt != wait.AttemptID || fact.State != "running" ||
				fact.SessionID == nil || *fact.SessionID != wait.SessionID {
				t.Fatalf("wrong committed wake fact: %+v", fact)
			}
		})
	}
}

func TestEngineWaitPassSkipsOtherProjectsAndClosedOrStaleRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, status, mode string
		runEpoch, modeEpoch         int64
	}{
		{"another project", "OTHER", "in_progress", "a2", 2, 1},
		{"closed issue", "TEST", "done", "a2", 2, 1},
		{"unknown status", "TEST", "", "a2", 2, 1},
		{"old run", "TEST", "in_progress", "a2", 3, 1},
		{"old mode epoch", "TEST", "in_progress", "a2", 2, 2},
		{"legacy mode", "TEST", "in_progress", "a1", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _, _ := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			waiting := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000012", "waiting-fact", false)
			due := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000013", "due-wait", false)
			notSent := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000014", "waiting-wake", true)
			sent := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000015", "wake-fact", true)
			at := w.clockNow()
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := record.MarkEngineWaitFact(ctx, tx, w.dispatchProject, record.EngineWaitKey{AttemptID: due.AttemptID, WaitID: due.ID}, at); err != nil {
					return err
				}
				if began, _, err := record.BeginEngineWake(ctx, tx, w.dispatchProject, sent); err != nil || !began {
					return fmt.Errorf("prepare delivered wake: %t, %w", began, err)
				}
				if err := record.DeliverEngineWake(ctx, tx, w.dispatchProject, sent, at); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `update engine_issues set project = $2, status = $3, mode = $4,
					run_epoch = $5, mode_epoch = $6 where issue_key = $1`, waiting.Issue, tc.project, tc.status, tc.mode, tc.runEpoch, tc.modeEpoch)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var facts []engineevent.EngineSessionFactRequest
			w.engineFacts = sessionFactWriter(func(_ context.Context, _ string, req engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
				facts = append(facts, req)
				return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
			})
			wakes := make(chan struct{}, 4)
			listener := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" {
					http.NotFound(rw, req)
					return
				}
				wakes <- struct{}{}
				_, _ = rw.Write([]byte(`{"event_id":"wake-event"}`))
			}))
			t.Cleanup(listener.Close)
			w.outbox.notices = notify.New(listener.URL, "")
			if deadline, err := w.settleEngineWaits(ctx, make(engineDeliveryRetries)); err != nil || deadline != nil {
				t.Errorf("ineligible waits scheduled a deadline/retry at %v: %v", deadline, err)
			}
			if err := w.deliverEngineWake(ctx, notSent); err != nil {
				t.Errorf("recheck previously listed wake: %v", err)
			}
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				if resolved, err := record.ResolveEngineWait(ctx, tx, w.dispatchProject, due.AttemptID, due.ID, at); err != nil || resolved {
					t.Errorf("recheck previously listed deadline: resolved=%t, error=%v", resolved, err)
				}
				if err := record.MarkEngineWaitFact(ctx, tx, w.dispatchProject, record.EngineWaitKey{AttemptID: waiting.AttemptID, WaitID: waiting.ID}, at); err != nil {
					return err
				}
				return record.MarkEngineWakeFact(ctx, tx, w.dispatchProject, record.EngineWaitKey{AttemptID: sent.AttemptID, WaitID: sent.ID}, at)
			}); err != nil {
				t.Errorf("recheck previously listed fact receipts: %v", err)
			}
			if len(facts) != 0 || len(wakes) != 0 {
				t.Errorf("ineligible waits posted %d session facts and sent %d turns, want neither", len(facts), len(wakes))
			}
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				for _, want := range []struct {
					wait                 record.EngineWait
					state                string
					waitFact, wake, fact bool
				}{
					{waiting, "open", false, false, false},
					{due, "open", true, false, false},
					{notSent, "woken", true, false, false},
					{sent, "woken", true, true, false},
				} {
					var state string
					var waitFact, wake, fact bool
					if err := tx.QueryRow(ctx, `select state, fact_recorded_at is not null,
						delivered_at is not null, wake_fact_recorded_at is not null from declared_waits where attempt_id = $1 and wait_id = $2`,
						want.wait.AttemptID, want.wait.ID).Scan(&state, &waitFact, &wake, &fact); err != nil {
						return err
					}
					if state != want.state || waitFact != want.waitFact || wake != want.wake || fact != want.fact {
						t.Errorf("ineligible %s changed: state=%s wait fact=%t delivered=%t wake fact=%t; want %s/%t/%t/%t",
							want.wait.SessionID, state, waitFact, wake, fact, want.state, want.waitFact, want.wake, want.fact)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSupersededEngineWaitDoesNotPostItsWaitingFact(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	old := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000012", "architect-session", false)
	next := old
	next.ID = "new-wait"
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, accepted, err := record.RegisterEngineWait(ctx, tx, w.dispatchProject, next); err != nil || !accepted {
			t.Fatalf("replace the wait: accepted=%t, %v", accepted, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var facts []engineevent.EngineSessionFactRequest
	w.engineFacts = sessionFactWriter(func(_ context.Context, _ string, req engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
		facts = append(facts, req)
		return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
	})
	if err := w.recordEngineWaitFact(ctx, record.EngineWaitKey{AttemptID: old.AttemptID, WaitID: old.ID}); err != nil || len(facts) != 0 {
		t.Errorf("overtaken declaration posted %d waiting facts, want none: %v", len(facts), err)
	}
	if err := w.recordEngineWaitFact(ctx, record.EngineWaitKey{AttemptID: next.AttemptID, WaitID: next.ID}); err != nil || len(facts) != 1 {
		t.Errorf("the replacement declaration did not post exactly one fact: sent %d, error %v", len(facts), err)
	}
}

func TestEngineWakeFactsRecheckIssueAfterListing(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	now := w.clockNow()
	w.now = func() time.Time { return now }
	first := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000012", "first-session", true)
	second := seedEngineWait(t, ctx, w, "00000000-0000-4000-8000-000000000013", "second-session", true)
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, wait := range []record.EngineWait{first, second} {
			if began, _, err := record.BeginEngineWake(ctx, tx, w.dispatchProject, wait); err != nil || !began {
				return fmt.Errorf("prepare delivered wake: %t, %w", began, err)
			}
			if err := record.DeliverEngineWake(ctx, tx, w.dispatchProject, wait, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var facts []string
	w.engineFacts = sessionFactWriter(func(ctx context.Context, issue string, req engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
		facts = append(facts, req.SessionAttempt)
		if req.SessionAttempt == first.AttemptID {
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update engine_issues set status = 'done' where issue_key = $1`, issue)
				return err
			}); err != nil {
				return engineevent.EngineHTTPAnswer{}, err
			}
		}
		return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
	})
	if err := w.recordEngineWakeFacts(ctx, make(engineDeliveryRetries)); err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || facts[0] != first.AttemptID {
		t.Fatalf("posted wake facts %v, want only %s from before closure", facts, first.AttemptID)
	}
}
