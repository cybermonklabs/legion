package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Held reports consume ids from the decision's event sequence. Compare referenced event content
// and first-occurrence identities so allocator offsets cannot hide changed counts, order or sharing.
func withoutHeldPresentation(t *testing.T, database *store.Store, response *httptest.ResponseRecorder) []byte {
	t.Helper()
	var answer any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %d %s: %v", response.Code, response.Body.String(), err)
	}
	if body, ok := answer.(map[string]any); ok {
		if recipients, ok := body["write_recipients"].(map[string]any); ok {
			ids, ok := recipients["event_ids"].([]any)
			if !ok {
				t.Fatalf("write_recipients.event_ids is not a list: %s", response.Body.String())
			}
			events := make([]any, len(ids))
			references := make(map[int64]int, len(ids))
			for index, id := range ids {
				number, ok := id.(float64)
				if !ok || number < 1 || number != float64(int64(number)) {
					t.Fatalf("invalid recipient event id %v", id)
				}
				eventID := int64(number)
				reference, exists := references[eventID]
				if !exists {
					reference = len(references)
					references[eventID] = reference
				}
				var event []byte
				if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(e) - 'id'
					from events e where id = $1`, eventID).Scan(&event); err != nil {
					t.Fatalf("read write recipient event %v: %v", id, err)
				}
				if err := json.Unmarshal(event, &events[index]); err != nil {
					t.Fatal(err)
				}
				events[index] = map[string]any{"reference": reference, "event": events[index]}
			}
			recipients["event_ids"] = events
		}
	}
	var strip func(any)
	strip = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			delete(value, "held_reason")
			delete(value, "held_at")
			delete(value, "held_count")
			for _, child := range value {
				strip(child)
			}
		case []any:
			for _, child := range value {
				strip(child)
			}
		}
	}
	strip(answer)
	encoded, err := json.Marshal(struct {
		Status int `json:"status"`
		Answer any `json:"answer"`
	}{response.Code, answer})
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestAnUnprovenHeldReportChangesNoDeliveryOrResume(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"accept", "recover", "recover without acceptance", "written", "reply landing", "follow_up chooses retry", "follow_up after reply", "Stop names attempt", "agent state for resume", "delivery list", "conversation list", "wrong session"} {
		t.Run(decision, func(t *testing.T) {
			world := newWriteReceiptWorld(t)
			var stream *agentstream.Memory
			if decision == "Stop names attempt" {
				stream = agentstream.NewMemory()
				world = &writeReceiptWorld{}
				world.handler, world.database, _, world.server = newRegisteredTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t)})
				world.message = sendWithdrawalMessage(t, world.handler, "", interruptTestSession)
			}
			session := world.message.Deliveries[0].SessionID
			actor := map[string]any{"kind": "session", "id": session}
			if decision == "recover" || decision == "written" {
				world.accept(t, "required")
			}
			if decision == "follow_up after reply" {
				response := replyTo(t, world.handler, world.message.ID, "The first reply.")
				if response.Code != http.StatusCreated {
					t.Fatalf("seed first reply: %d %s", response.Code, response.Body.String())
				}
			}
			if decision == "follow_up chooses retry" || decision == "Stop names attempt" {
				seedExec(t, world.database, "a later accepted retry beside attempt 1", `
					insert into message_deliveries (message_id, attempt, delivery, session_id, state, accepted_at, accepted_as)
					values ($1, 2, 'steer', $2, 'sent', now(), 'user_turn')`, world.message.ID, session)
				if decision == "follow_up chooses retry" {
					seedExec(t, world.database, "attempt 1 withdrawn before the retry", `update message_deliveries set withdrawn_at = now() where message_id = $1 and attempt = 1`, world.message.ID)
				}
			}
			// Fixed database identity and time let the complete HTTP answers compare without
			// discarding generated fields that could conceal a different landing decision.
			seedExec(t, world.database, "a private clock and reply identity for identical trials", `
				create schema held_fixture;
				create table held_fixture.clock as select clock_timestamp() as at;
				create function held_fixture.now() returns timestamptz language sql stable as 'select at from held_fixture.clock';
				create function held_fixture.gen_random_uuid() returns uuid language sql immutable as
				$$ select '00000000-0000-4000-8000-000000000047'::uuid $$;
				alter table events alter column created_at set default held_fixture.now();`)
			world.database = storetest.Reopened(t, world.database, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["search_path"] = "held_fixture, public, pg_catalog"
			})
			world.server.deps.Store = world.database
			var attempts []byte
			if err := world.database.Pool.QueryRow(t.Context(), `select jsonb_agg(to_jsonb(d) order by attempt) from message_deliveries d where message_id = $1`, world.message.ID).Scan(&attempts); err != nil {
				t.Fatal(err)
			}
			run := func() *httptest.ResponseRecorder {
				path := fmt.Sprintf("/api/v1/messages/%s/deliveries/1/", world.message.ID)
				switch decision {
				case "accept":
					return bearerRequest(t, world.handler, http.MethodPost, path+"accept?write_receipt=required", map[string]any{"actor": actor})
				case "recover", "recover without acceptance":
					return bearerRequest(t, world.handler, http.MethodPost, fmt.Sprintf("/api/v2/messages/%s/deliveries/1/recover", world.message.ID), map[string]any{"actor": actor})
				case "written":
					return bearerRequest(t, world.handler, http.MethodPost, fmt.Sprintf("/api/v2/messages/%s/deliveries/1/write-receipts", world.message.ID), map[string]any{"actor": actor})
				case "reply landing", "follow_up chooses retry", "follow_up after reply":
					query := ""
					if decision != "reply landing" {
						query = "?follow_up=true"
					}
					return bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+world.message.ID+"/reply"+query,
						map[string]any{"actor": actor, "attempt": 1, "body": "The new reply."})
				case "Stop names attempt":
					frame := fmt.Sprintf(`{"v":1,"outcome":"stopped","withdrawn":[%q],"withdrawn_attempts":[1]}`, world.message.ID)
					stream.SetInterrupt(session, agentstream.Frame(frame))
					return postInterrupt(t, world.handler, "held-comparison")
				case "agent state for resume":
					return bearerRequest(t, world.handler, http.MethodGet, "/api/v1/agents/states?id="+session, nil)
				case "delivery list":
					return bearerRequest(t, world.handler, http.MethodGet, "/api/v1/messages/"+world.message.ID+"?session="+session, nil)
				case "conversation list":
					return dispatchRequest(t, world.handler, http.MethodGet, "/api/v1/agents/"+session+"/messages", nil, "alice")
				default:
					return bearerRequest(t, world.handler, http.MethodPost, path+"accept", map[string]any{"actor": map[string]any{"kind": "session", "id": "another-session"}})
				}
			}
			var baseline []byte
			hold := func(t *testing.T, attempt int, reasons ...string) {
				t.Helper()
				for _, reason := range reasons {
					reportAttemptHeld(t, world, attempt, reason)
				}
			}
			count := func(t *testing.T, count int, reason string) {
				t.Helper()
				body := map[string]any{"actor": actor, "count": count}
				if reason != "" {
					body["reason"] = reason
				}
				if response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/agents/"+session+"/held-reports", body); response.Code != http.StatusOK {
					t.Fatalf("unproven session count %d %q: %d %s", count, reason, response.Code, response.Body.String())
				}
			}
			heldAt := func(t *testing.T, attempt int, at string) {
				t.Helper()
				seedExec(t, world.database, "the attempt's held_at "+at, `update message_deliveries set held_at = `+at+` where message_id = $1 and attempt = $2`, world.message.ID, attempt)
			}
			type heldTrial struct {
				name   string
				report func(t *testing.T, attempt int)
			}
			trials := []heldTrial{
				{"record_unsaved", func(t *testing.T, a int) { hold(t, a, "record_unsaved"); count(t, 9, "record_unsaved") }},
				{"behind_undecided", func(t *testing.T, a int) { hold(t, a, "behind_undecided"); count(t, 9, "behind_undecided") }},
				{"undecided_input", func(t *testing.T, a int) { hold(t, a, "undecided_input"); count(t, 1, "undecided_input") }},
				{"awaiting_take", func(t *testing.T, a int) { hold(t, a, "awaiting_take"); count(t, 0, "") }},
				{"cleared", func(t *testing.T, a int) {
					hold(t, a, "record_unsaved")
					count(t, 9, "record_unsaved")
					hold(t, a, "")
					count(t, 0, "")
				}},
				{"output_unsaved", func(t *testing.T, a int) { hold(t, a, "record_unsaved"); count(t, 9, "output_unsaved") }},
				{"output_and_messages", func(t *testing.T, a int) { hold(t, a, "record_unsaved"); count(t, 2, "output_and_messages") }},
				{"output cleared", func(t *testing.T, a int) {
					hold(t, a, "record_unsaved")
					count(t, 9, "output_unsaved")
					count(t, 0, "")
				}},
				{"held_at absent", func(t *testing.T, a int) { hold(t, a, "record_unsaved"); heldAt(t, a, "null") }},
				{"held_at past", func(t *testing.T, a int) {
					hold(t, a, "record_unsaved")
					count(t, 1, "record_unsaved")
					heldAt(t, a, "now() - interval '2 days'")
				}},
				{"held_at future", func(t *testing.T, a int) {
					hold(t, a, "record_unsaved")
					count(t, 1, "record_unsaved")
					heldAt(t, a, "now() + interval '2 days'")
				}},
				{"count 0 beside a hold", func(t *testing.T, a int) { hold(t, a, "record_unsaved"); count(t, 0, "") }},
				{"count 1", func(t *testing.T, a int) { hold(t, a, "record_unsaved"); count(t, 1, "record_unsaved") }},
				{"count large", func(t *testing.T, a int) { hold(t, a, "record_unsaved"); count(t, 2147483647, "record_unsaved") }},
				{"count with no attempt held", func(t *testing.T, _ int) { count(t, 5, "behind_undecided") }},
				{"reasons reordered", func(t *testing.T, a int) {
					hold(t, a, "undecided_input", "behind_undecided", "record_unsaved")
					count(t, 3, "record_unsaved")
					count(t, 3, "undecided_input")
				}},
				{"reasons repeated", func(t *testing.T, a int) {
					hold(t, a, "record_unsaved", "record_unsaved", "record_unsaved")
					count(t, 1, "record_unsaved")
					count(t, 1, "record_unsaved")
				}},
				{"missing clear", func(t *testing.T, a int) {
					hold(t, a, "behind_undecided")
					count(t, 2, "behind_undecided")
					count(t, 0, "")
				}},
				{"foreign output", func(t *testing.T, a int) {
					hold(t, a, "record_unsaved")
					response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/agents/"+session+"/held-reports",
						map[string]any{"actor": map[string]any{"kind": "session", "id": "another-session"}, "count": 9, "reason": "output_unsaved"})
					if response.Code != http.StatusForbidden || decodeBody[map[string]any](t, response)["code"] != "HELD_FORBIDDEN" {
						t.Fatalf("foreign output report: %d %s", response.Code, response.Body.String())
					}
				}},
			}
			type heldRun struct {
				name    string
				attempt int
				report  func(t *testing.T, attempt int)
			}
			runs := []heldRun{{name: "absent", attempt: 1}}
			numbers := []int{1}
			if decision == "follow_up chooses retry" || decision == "Stop names attempt" {
				numbers = append(numbers, 2)
			}
			for _, attempt := range numbers {
				for _, trial := range trials {
					name := trial.name
					if attempt != 1 {
						name = fmt.Sprintf("attempt_%d/%s", attempt, trial.name)
					}
					runs = append(runs, heldRun{name, attempt, trial.report})
				}
			}
			for index, variant := range runs {
				t.Run(variant.name, func(t *testing.T) {
					seedExec(t, world.database, "restore exactly the same attempt state", `delete from message_deliveries where message_id = $1`, world.message.ID)
					seedExec(t, world.database, "remove only this trial's generated reply", `delete from messages where id = '00000000-0000-4000-8000-000000000047'`)
					seedExec(t, world.database, "restore the attempt snapshot", `insert into message_deliveries select * from jsonb_populate_recordset(null::message_deliveries, $1::jsonb)`, attempts)
					seedExec(t, world.database, "reset the bridge's count", `delete from session_holds where session_id = $1`, session)
					if variant.report != nil {
						variant.report(t, variant.attempt)
					}
					response := run()
					wantStatus := http.StatusOK
					switch decision {
					case "reply landing", "follow_up chooses retry", "follow_up after reply":
						wantStatus = http.StatusCreated
					case "recover without acceptance":
						wantStatus = http.StatusConflict
					case "wrong session":
						wantStatus = http.StatusForbidden
					}
					if response.Code != wantStatus {
						t.Fatalf("%s: %d %s, want %d", decision, response.Code, response.Body.String(), wantStatus)
					}
					got := withoutHeldPresentation(t, world.database, response)
					var stored []byte
					if err := world.database.Pool.QueryRow(t.Context(), `select jsonb_agg(to_jsonb(d) - 'held_reason' - 'held_at' order by attempt) from message_deliveries d where message_id = $1`, world.message.ID).Scan(&stored); err != nil {
						t.Fatal(err)
					}
					got = append(append(got, '\n'), stored...)
					if index == 0 {
						baseline = got
					} else if !bytes.Equal(baseline, got) {
						t.Errorf("unproven %s changed %s beyond held presentation:\nwithout: %s\nwith:    %s", variant.name, decision, baseline, got)
					}
				})
			}
		})
	}
}
