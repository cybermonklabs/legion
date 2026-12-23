package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestA2CreditedReportReusesKeyAfterTurn(t *testing.T) {
	for _, tc := range []struct {
		name          string
		publish, late bool
		wrongAttempt  bool
		needsReview   bool
		checkTurnEnd  bool
	}{
		{name: "credited", publish: true},
		{name: "credited_in_needs_review", publish: true, needsReview: true},
		{name: "credited_completes_at_turn_end", publish: true, checkTurnEnd: true},
		{name: "no_report"},
		{name: "late", publish: true, late: true},
		{name: "wrong_attempt", publish: true, wrongAttempt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, rt, request := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			facts, turns := attachEngineFactSink(t, w, request.IssueKey)

			request.Payload.AgentKey = new("builder")
			applyEngineRequestAndStart(t, ctx, w, request)
			testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the first worker launch", func() bool {
				return len(rt.CallsOf("Spawn")) > 0
			})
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
			session := spawns[0].Spec.Session.SessionID
			if session == "" {
				t.Fatal("the runtime did not receive a reserved session ID")
			}
			const transcript = "/sessions/original-builder-session.jsonl"
			retries := make(engineDeliveryRetries)
			beginTurn := func(requestID string) (*fake.Conn, string, engineTurnMessage) {
				t.Helper()
				m.Wait()
				generation := m.Claim().Generation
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
						t.Fatalf("current attempt: found %t, error %v", found, err)
					}
					attemptID = a.ID
					if a.RequestID != requestID || a.State != record.SessionRunning || a.ReceiptAt == nil {
						t.Fatalf("the worker did not take its exact request: %+v", a)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				for _, state := range []string{"starting", "running"} {
					select {
					case fact := <-facts:
						if fact.State != state || fact.RequestIDOfSession == nil || *fact.RequestIDOfSession != requestID {
							t.Fatalf("worker start fact = %+v, want %s for %s", fact, state, requestID)
						}
					default:
						t.Fatalf("missing %s fact for %s", state, requestID)
					}
				}
				for range 2 {
					if err := w.deliverEngineFirstTurns(ctx, retries); err != nil {
						t.Fatal(err)
					}
				}
				if len(turns) != 1 {
					t.Fatalf("received %d first turns, want one", len(turns))
				}
				return conn, attemptID, <-turns
			}
			conn, attemptID, firstTurn := beginTurn(request.Payload.RequestID)
			conn.SetStreaming(true)
			if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatal(err)
			}
			next := *request
			next.Payload.RequestID = "00000000-0000-4000-8000-000000000004"
			if tc.needsReview {
				moveEngineFixtureToReview(t, ctx, w, request.IssueKey)
			}
			applyEngineRequestAndStart(t, ctx, w, &next)
			report := func(seq int, requestID, attempt string, late bool) {
				t.Helper()
				wire := fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":"work.report_recorded","issue_key":%q,"project":"TEST","revision":10,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":%q,"payload":{"request_id":%q,"session_attempt":%q,"outcome":"pass","work_round":0,"late":%t,"obligation_id":null}}`,
					seq, seq, request.IssueKey, w.clockNow().UTC().Format(time.RFC3339Nano), requestID, attempt, late)
				if _, err := applyEngineFeedEvent(ctx, w.pool, "TEST", wire); err != nil {
					t.Fatal(err)
				}
			}
			if tc.publish {
				reportedAttempt := attemptID
				if tc.wrongAttempt {
					reportedAttempt = "00000000-0000-4000-8000-000000000005"
				}
				report(11, request.Payload.RequestID, reportedAttempt, tc.late)
			}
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
			if tc.checkTurnEnd && len(rt.CallsOf("Release")) != 1 {
				t.Fatal("ending the turn did not release the reported worker before another daemon pass")
			}
			if _, err := w.engineWaitPass(ctx, retries); err != nil {
				t.Fatal(err)
			}
			if !tc.publish || tc.late || tc.wrongAttempt {
				resumes, releases := rt.CallsOf("Resume"), rt.CallsOf("Release")
				if len(resumes) != 0 || len(releases) != 0 || len(rt.CallsOf("Spawn")) != 1 || len(facts) != 0 {
					t.Fatal("ending an uncredited turn changed its attempt or started different work")
				}
				return
			}
			testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the keyed resume", func() bool {
				return len(rt.CallsOf("Resume")) != 0
			})
			resumes, releases := rt.CallsOf("Resume"), rt.CallsOf("Release")
			if len(resumes) != 1 || len(releases) != 1 || len(rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("credited work ended its turn: releases %d, resumes %d, fresh spawns %d", len(releases), len(resumes), len(rt.CallsOf("Spawn")))
			}
			if spec := resumes[0].Spec; spec.ResumeSessionID != session || spec.ResumeSessionFile != transcript {
				t.Fatalf("resumed another conversation: %q from %q", spec.ResumeSessionID, spec.ResumeSessionFile)
			}
			if len(facts) == 0 {
				t.Fatal("missing terminal fact for the completed attempt")
			}
			if fact := <-facts; fact.SessionAttempt != attemptID || fact.State != "ended" || fact.Cause != "voluntary" {
				t.Fatalf("wrong terminal fact: %+v", fact)
			}
			conn, secondAttempt, secondTurn := beginTurn(next.Payload.RequestID)
			if firstTurn.Session != session || secondTurn.Session != session ||
				firstTurn.Key != "engine-first-turn:"+attemptID || secondTurn.Key != "engine-first-turn:"+secondAttempt {
				t.Fatalf("first-turn routing changed: first %+v, second %+v", firstTurn, secondTurn)
			}
			if !strings.Contains(firstTurn.Text, request.Payload.RequestID) ||
				!strings.Contains(secondTurn.Text, next.Payload.RequestID) ||
				strings.Contains(secondTurn.Text, request.Payload.RequestID) {
				t.Fatalf("the two turns must identify separate work: first %q, second %q", firstTurn.Text, secondTurn.Text)
			}
			conn.SetStreaming(true)
			if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatal(err)
			}
			report(12, next.Payload.RequestID, secondAttempt, false)
			conn.SetStreaming(false)
			if err := m.Handle(ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.engineWaitPass(ctx, retries); err != nil {
				t.Fatal(err)
			}
			if len(facts) != 1 {
				t.Fatalf("expected one terminal fact for the second report, got %d", len(facts))
			}
			if fact := <-facts; fact.RequestIDOfSession == nil || *fact.RequestIDOfSession != next.Payload.RequestID ||
				fact.SessionAttempt != secondAttempt || fact.State != "ended" || fact.Cause != "voluntary" {
				t.Fatalf("the second report did not complete its own request: %+v", fact)
			}
		})
	}
}

func TestA2CreditedReportReleasesKeyAfterClaimAgesOut(t *testing.T) {
	w, rt, next := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	facts, _ := attachEngineFactSink(t, w, next.IssueKey)
	next.Payload.AgentKey = new("builder")
	at := w.clockNow()
	prior := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000043", Issue: next.IssueKey, Revision: 10,
		RunEpoch: 2, ModeEpoch: 1, Role: next.Payload.Role, AgentKey: *next.Payload.AgentKey,
		RequestID: "00000000-0000-4000-8000-000000000044", Claim: "legion-test-test-215-previous", IntentAt: at.Add(-time.Minute)}
	const session = "aged-out-session"
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.WantSessionAttempt(ctx, tx, prior); err != nil {
			return err
		}
		if _, _, err := record.StartSessionAttempt(ctx, tx, prior.ID, 1, session); err != nil {
			return err
		}
		if _, _, err := record.RunSessionAttempt(ctx, tx, prior.ID, 1, session, prior.IntentAt); err != nil {
			return err
		}
		return record.MarkEngineReportCompleted(ctx, tx, prior.Issue, prior.RequestID, prior.ID, prior.RunEpoch, prior.ModeEpoch, at)
	}); err != nil {
		t.Fatal(err)
	}
	applyEngineRequestAndStart(t, ctx, w, next)
	if len(rt.CallsOf("Spawn")) != 0 || len(facts) != 0 {
		t.Fatal("the successor did not wait behind the credited attempt")
	}
	for range 2 {
		if err := w.settleEngineCompletions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(facts) != 1 {
		t.Fatalf("the aged-out claim posted %d terminal facts, want one", len(facts))
	}
	if fact := <-facts; fact.State != "ended" || fact.Cause != "voluntary" || fact.SessionAttempt != prior.ID ||
		fact.RequestIDOfSession == nil || *fact.RequestIDOfSession != prior.RequestID {
		t.Fatalf("wrong credited terminal fact: %+v", fact)
	}
	if err := w.settleEngineStarts(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the next keyed request's launch", func() bool {
		return len(rt.CallsOf("Spawn")) != 0
	})
	if calls := rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.Session.RequestID != next.Payload.RequestID {
		t.Fatalf("the aged-out claim did not release the key for the next request: %+v", calls)
	}
}
