package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestA2CreditedReportReusesKeyAfterTurn(t *testing.T) {
	for _, tc := range []struct {
		name          string
		publish, late bool
		wrongAttempt  bool
	}{
		{name: "credited", publish: true},
		{name: "no_report"},
		{name: "late", publish: true, late: true},
		{name: "wrong_attempt", publish: true, wrongAttempt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, rt, request := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			facts := make(chan engineevent.EngineSessionFactRequest, 4)
			listener := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				rw.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					fmt.Fprintf(rw, `{"key":%q,"project":"TEST","status":"in_progress","last_seq":10}`, request.IssueKey)
					return
				}
				var fact engineevent.EngineSessionFactRequest
				if err := json.NewDecoder(r.Body).Decode(&fact); err != nil {
					http.Error(rw, err.Error(), http.StatusBadRequest)
					return
				}
				facts <- fact
				fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":10,"result":null}`, fact.RequestID)
			}))
			defer listener.Close()
			client := dispatch.New(listener.URL, 1, nil)
			w.dispatch, w.engineFacts = client, client

			request.Payload.AgentKey = new("builder")
			applyEngineRequestAndStart(t, ctx, w, request)
			spawns := rt.CallsOf("Spawn")
			if len(spawns) != 1 {
				t.Fatalf("the first request spawned %d workers", len(spawns))
			}
			token := spawns[0].Spec.Claim
			m, release, found, err := w.outbox.supervisor.MachineOf(ctx, token)
			if err != nil || !found {
				t.Fatalf("worker claim: found %t, error %v", found, err)
			}
			defer release()
			generation := m.Claim().Generation
			const session = "original-builder-session"
			const transcript = "/sessions/original-builder-session.jsonl"
			conn := fake.NewConn()
			w.outbox.supervisor.deps.Conns.(*fake.Conns).Register(token, conn)
			for _, event := range []supervise.Event{
				supervise.StreamHello{Claim: token, Generation: generation},
				supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: transcript},
				supervise.RequestReady{Claim: token, Generation: generation, Session: session},
			} {
				if err := m.Handle(ctx, event); err != nil {
					t.Fatalf("handle %T: %v", event, err)
				}
			}
			var attemptID string
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				a, found, err := record.LiveSessionAttemptForClaim(ctx, tx, string(token))
				if err != nil || !found {
					t.Fatalf("first attempt: found %t, error %v", found, err)
				}
				attemptID = a.ID
				if _, _, err := record.StartSessionAttempt(ctx, tx, a.ID, generation, session); err != nil {
					return err
				}
				at := w.clockNow()
				if _, _, err := record.RunSessionAttempt(ctx, tx, a.ID, generation, session, at); err != nil {
					return err
				}
				return record.MarkEngineFirstTurn(ctx, tx, record.EngineFirstTurn{AttemptID: a.ID, SessionID: session}, at)
			}); err != nil {
				t.Fatal(err)
			}
			conn.SetStreaming(true)
			if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatal(err)
			}
			next := *request
			next.Payload.RequestID = "00000000-0000-4000-8000-000000000004"
			applyEngineRequestAndStart(t, ctx, w, &next)
			if tc.publish {
				if tc.wrongAttempt {
					attemptID = "00000000-0000-4000-8000-000000000005"
				}
				wire := fmt.Appendf(nil, `{"event_id":"dispatch-11","event_seq":11,"type":"work.report_recorded","issue_key":%q,"project":"TEST","revision":10,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":%q,"payload":{"request_id":%q,"session_attempt":%q,"outcome":"pass","work_round":0,"late":%t,"obligation_id":null}}`,
					request.IssueKey, w.clockNow().UTC().Format(time.RFC3339Nano), request.Payload.RequestID, attemptID, tc.late)
				if _, err := applyEngineFeedEvent(ctx, w.pool, "TEST", wire); err != nil {
					t.Fatal(err)
				}
			}
			retries := make(engineDeliveryRetries)
			if _, err := w.engineWaitPass(ctx, retries); err != nil {
				t.Fatal(err)
			}
			if len(rt.CallsOf("Release")) != 0 || len(rt.CallsOf("Resume")) != 0 || len(rt.CallsOf("Spawn")) != 1 {
				t.Fatal("a report stopped or replaced the worker within its turn")
			}
			conn.SetStreaming(false)
			if err := m.Handle(ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.engineWaitPass(ctx, retries); err != nil {
				t.Fatal(err)
			}
			resumes, releases := rt.CallsOf("Resume"), rt.CallsOf("Release")
			if !tc.publish || tc.late || tc.wrongAttempt {
				if len(resumes) != 0 || len(releases) != 0 || len(rt.CallsOf("Spawn")) != 1 || len(facts) != 0 {
					t.Fatal("ending an uncredited turn changed its attempt or started different work")
				}
				return
			}
			if len(resumes) != 1 || len(releases) != 1 || len(rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("credited work ended its turn: releases %d, resumes %d, fresh spawns %d", len(releases), len(resumes), len(rt.CallsOf("Spawn")))
			}
			if spec := resumes[0].Spec; spec.ResumeSessionID != session || spec.ResumeSessionFile != transcript {
				t.Fatalf("resumed another conversation: %q from %q", spec.ResumeSessionID, spec.ResumeSessionFile)
			}
			if len(facts) != 1 {
				t.Fatalf("wrote %d session facts for the completed attempt", len(facts))
			}
			if fact := <-facts; fact.SessionAttempt != attemptID || fact.State != "ended" || fact.Cause != "voluntary" {
				t.Fatalf("wrong terminal fact: %+v", fact)
			}
		})
	}
}
