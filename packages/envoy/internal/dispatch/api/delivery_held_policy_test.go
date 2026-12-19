package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func reportAttemptHeld(t *testing.T, world *writeReceiptWorld, attempt int, reason string) {
	t.Helper()
	input := map[string]any{"actor": map[string]any{"kind": "session", "id": world.message.Deliveries[0].SessionID}, "held": reason != ""}
	if reason != "" {
		input["reason"] = reason
	}
	path := fmt.Sprintf("/api/v1/messages/%s/deliveries/%d/held-reports", world.message.ID, attempt)
	response := bearerRequest(t, world.handler, http.MethodPost, path, input)
	if response.Code != http.StatusOK {
		t.Fatalf("held report %q: %d %s", reason, response.Code, response.Body.String())
	}
}

func TestHeldReportsRequireProofWhereTheProjectRecordsProvenSessions(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"message issue", "session history", "listener registration", "published role"} {
		t.Run(source, func(t *testing.T) {
			rig := newBrokerTokenRig(t)
			issue := createInteractionIssue(t, rig.handler, brokerTestProject, "Held report authority", "before")
			createAdviceProject(t, rig.handler, "OTHER")
			seedExec(t, rig.database, "an unrelated project requiring proof", `update projects set proven_sessions = true where key = 'OTHER'`)
			id := uuid.NewString()
			var issueKey *string
			if source == "message issue" {
				issueKey = &issue.Key
			}
			seedExec(t, rig.database, "an attempt owned by the reporting session", `
				insert into messages (id, issue_key, author, body, target)
				values ($1, $2, '{"kind":"user","id":"alice"}', 'A held Send', $3);
			`, id, issueKey, "session:"+brokerTestSession)
			seedExec(t, rig.database, "the recipient's sent attempt", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state)
				values ($1, 1, 'steer', $2, 'sent')`, id, brokerTestSession)
			switch source {
			case "session history":
				seedExec(t, rig.database, "the session's project", `insert into session_projects (session_id, project_key) values ($1, $2)`, brokerTestSession, brokerTestProject)
			case "listener registration":
				seedExec(t, rig.database, "the newly registered session's project", `insert into route_roster (answered, sessions, sent_at, expires_at)
					values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array($2::text))), now(), now() + interval '1 hour')`, brokerTestSession, brokerTestProject)
			case "published role":
				seedExec(t, rig.database, "the daemon's session binding", `insert into issue_role_session_holders (issue_key, role, session) values ($1, 'implementer', $2)`, issue.Key, brokerTestSession)
			}
			caller := newBrokerCaller(t)
			rig.broker.Says("held-proof", liveNamedToken(caller.jkt))
			for _, report := range []struct {
				name, path  string
				held, clear map[string]any
			}{
				{"attempt", fmt.Sprintf("/api/v1/messages/%s/deliveries/1/held-reports", id), map[string]any{"held": true, "reason": "record_unsaved"}, map[string]any{"held": false}},
				{"session", "/api/v1/agents/" + brokerTestSession + "/held-reports", map[string]any{"count": 4, "reason": "behind_undecided"}, map[string]any{"count": 0}},
				{"session output", "/api/v1/agents/" + brokerTestSession + "/held-reports", map[string]any{"count": 4, "reason": "output_unsaved"}, map[string]any{"count": 0}},
			} {
				if source == "message issue" && report.name != "attempt" {
					continue
				}
				t.Run(report.name, func(t *testing.T) {
					for _, on := range []bool{false, true} {
						seedExec(t, rig.database, "the project's proof rule", `update projects set proven_sessions = $2 where key = $1`, brokerTestProject, on)
						for _, body := range []map[string]any{report.held, report.clear} {
							body["actor"] = map[string]any{"kind": "session", "id": brokerTestSession, "proven": true}
							var before []byte
							if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_object('attempt', (select to_jsonb(d) from message_deliveries d where message_id = $1),
								'holds', (select jsonb_agg(h) from session_holds h), 'events', (select count(*) from events))::text`, id).Scan(&before); err != nil {
								t.Fatal(err)
							}
							response := bearerRequest(t, rig.handler, http.MethodPost, report.path, body)
							if on {
								if response.Code != http.StatusForbidden || decodeBody[map[string]any](t, response)["code"] != "HELD_NOT_PROVEN" {
									t.Errorf("unproven report under proof rule: %d %s, want 403 HELD_NOT_PROVEN", response.Code, response.Body.String())
								}
								var after []byte
								if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_object('attempt', (select to_jsonb(d) from message_deliveries d where message_id = $1),
									'holds', (select jsonb_agg(h) from session_holds h), 'events', (select count(*) from events))::text`, id).Scan(&after); err != nil {
									t.Fatal(err)
								}
								if string(before) != string(after) {
									t.Error("a refused held report changed the attempt, session count or events")
								}
							} else if response.Code != http.StatusOK {
								t.Fatalf("unproven tmux report with proof rule off: %d %s", response.Code, response.Body.String())
							}
							proven := rig.serve(caller.presenting(t, http.MethodPost, report.path, "held-proof", body))
							if proven.Code != http.StatusOK {
								t.Fatalf("credential proving the session: %d %s", proven.Code, proven.Body.String())
							}
						}
					}
				})
			}
		})
	}
}

func TestSettlingAnAttemptClearsItsHoldWithoutDerivingTheSessionCount(t *testing.T) {
	t.Parallel()
	for _, trial := range []struct {
		outcome string
		clears  bool
	}{
		{"written", true},
		{"stored reply", true},
		{"host error", true},
		{"receipt expiry", false},
		{"Stop", true},
		{"sender failure", true},
		{"accepted sender failure", false},
		{"sender sent", false},
		{"sender queued", false},
		{"mode superseded", true},
		{"deleted message", true},
	} {
		t.Run(trial.outcome, func(t *testing.T) {
			outcome := trial.outcome
			world := newWriteReceiptWorld(t)
			if outcome == "Stop" {
				stream := agentstream.NewMemory()
				world = &writeReceiptWorld{}
				world.handler, world.database, _, world.server = newRegisteredTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t)})
				world.message = sendWithdrawalMessage(t, world.handler, "", interruptTestSession)
				setStopped(t, stream, interruptTestSession, world.message.ID)
			}
			if outcome == "written" || outcome == "receipt expiry" || outcome == "accepted sender failure" {
				world.accept(t, "required")
			}
			reportAttemptHeld(t, world, 1, "record_unsaved")
			held := world.read(t)
			seedExec(t, world.database, "the bridge's independent backlog count", `insert into session_holds (session_id, held_count, held_reason) values ($1, 7, 'behind_undecided')`, world.message.Deliveries[0].SessionID)
			switch outcome {
			case "written":
				world.accept(t, "written")
			case "stored reply":
				response := replyTo(t, world.handler, world.message.ID, "The stored answer.")
				if response.Code != http.StatusCreated {
					t.Fatalf("reply: %d %s", response.Code, response.Body.String())
				}
			case "host error":
				response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply", map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": "The host refused the Send."})
				if response.Code != http.StatusOK {
					t.Fatalf("host refusal: %d %s", response.Code, response.Body.String())
				}
			case "receipt expiry":
				if err := world.server.reconcileWriteReceipt(t.Context(), world.due(t)); err != nil {
					t.Fatal(err)
				}
			case "Stop":
				expectInterrupt(t, postInterrupt(t, world.handler, "held-stop"), "held-stop", agentstream.Stopped, []string{world.message.ID}, "")
			case "sender failure", "accepted sender failure", "sender sent", "sender queued":
				var pending pendingMessageDelivery
				pending.attempt = 1
				pending.resolved = ResolvedMention{Target: "session:s1", Delivery: "steer", attemptSessionID: "s1"}
				if err := world.database.Pool.QueryRow(t.Context(), `update message_deliveries set state = 'pending', claimed_at = now() where message_id = $1 returning claimed_at`, world.message.ID).Scan(&pending.claimedAt); err != nil {
					t.Fatal(err)
				}
				sent := sendOutcome{queued: outcome == "sender queued"}
				if outcome == "sender failure" || outcome == "accepted sender failure" {
					sent.failure = "The listener refused the Send."
				}
				if _, err := world.server.completeMessageDelivery(t.Context(), world.message, model.Actor{Kind: "user", ID: "alice"}, pending, sent); err != nil {
					t.Fatal(err)
				}
			case "mode superseded":
				strandStoredAttempt(t, world.database, "message_deliveries", "message_id", world.message.ID, "'10 minutes'", "'10 minutes'")
				response := dispatchRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/deliveries", map[string]any{"delivery": "aside"}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("mode change: %d %s", response.Code, response.Body.String())
				}
			case "deleted message":
				issue := createInteractionIssue(t, world.handler, "TEST", "Delete a held Send", "before")
				seedExec(t, world.database, "an issue message pending deletion", `update messages set issue_key = $2 where id = $1`, world.message.ID, issue.Key)
				seedExec(t, world.database, "its unfinished send", `update message_deliveries set state = 'pending' where message_id = $1`, world.message.ID)
				response := dispatchRequest(t, world.handler, http.MethodDelete, "/api/v1/messages/"+world.message.ID, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("delete: %d %s", response.Code, response.Body.String())
				}
			}
			got := world.read(t)
			wantState := "sent"
			switch outcome {
			case "host error", "receipt expiry", "sender failure", "mode superseded", "deleted message":
				wantState = "failed"
			case "sender queued":
				wantState = "queued"
			}
			if got.State != wantState {
				t.Fatalf("%s did not reach its expected outcome: %+v, want %s", outcome, got, wantState)
			}
			switch outcome {
			case "written":
				if deref(got.WriteReceipt) != "written" || got.WrittenAt == nil {
					t.Fatalf("positive native evidence missing: %+v", got)
				}
			case "stored reply":
				if got.ReplyID == nil {
					t.Fatalf("no reply was stored: %+v", got)
				}
			case "receipt expiry":
				if deref(got.WriteReceipt) != "unconfirmed" || got.WriteReceiptExpiredAt == nil {
					t.Fatalf("no receipt expiry was recorded: %+v", got)
				}
			case "Stop":
				if got.WithdrawnAt == nil {
					t.Fatalf("Stop recorded no withdrawal: %+v", got)
				}
			}
			read := bearerRequest(t, world.handler, http.MethodGet, "/api/v1/messages/"+world.message.ID+"?session="+world.message.Deliveries[0].SessionID, nil)
			if read.Code != http.StatusOK {
				t.Fatalf("read settled Send: %d %s", read.Code, read.Body.String())
			}
			shown := decodeBody[messageRead](t, read).Message.Deliveries[0]
			if deref(shown.HeldReason) != deref(got.HeldReason) || (shown.HeldAt == nil) != (got.HeldAt == nil) {
				t.Errorf("the conversation read differs from the stored hold: shown=%+v stored=%+v", shown, got)
			}
			if trial.clears {
				if got.HeldReason != nil || got.HeldAt != nil {
					t.Errorf("%s left the hold on the settled attempt: %+v", outcome, got)
				}
			} else if deref(got.HeldReason) != "record_unsaved" || got.HeldAt == nil || held.HeldAt == nil || !got.HeldAt.Equal(*held.HeldAt) {
				t.Errorf("%s records neither a take nor a terminal refusal and must preserve the hold: before=%+v after=%+v", outcome, held, got)
			}
			var count int
			var reason string
			if err := world.database.Pool.QueryRow(t.Context(), `select held_count, held_reason from session_holds where session_id = $1`, world.message.Deliveries[0].SessionID).Scan(&count, &reason); err != nil || count != 7 || reason != "behind_undecided" {
				t.Errorf("%s changed the bridge's session hold: count=%d reason=%q, %v", outcome, count, reason, err)
			}
		})
	}
}
