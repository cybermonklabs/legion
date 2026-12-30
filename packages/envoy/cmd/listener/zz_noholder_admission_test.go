package main

import (
 "testing"
 "strings"
 "net/http"
 "github.com/sjawhar/envoy/internal/contracts"
 "github.com/sjawhar/envoy/internal/bus"
 "github.com/sjawhar/envoy/internal/testnats"
 "github.com/sjawhar/envoy/internal/testwait"
)

func TestNoHolderAcceptanceReservesKeyedTakeoverRoom(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		for _, route := range []string{"publish", "send"} {
			name := "clear/" + route
			if keyed {
				name = "keyed/" + route
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				uri := testnats.URL(t)
				env := func(string) (string, bool) { return "", false }
				if keyed {
					env = keyedProofEnvironment(t)
				}
				client := setupPublishTestClientOn(t, uri, bus.WithEnvironment(env), bus.WithMaxPayloadCap(4096))
				harness := newListenerDeliveryHarnessOn(t, client)
				d := withPublishRoute(t, harness.publishDeps(t))
				useDispatchPrincipal(d, rigDispatchPrincipal)
				const role, target = "unheld-admission", "ses_unheld_target"
				body := map[string]any{
					"source": "agent", "source_session": "ses_unheld_sender", "message": "wait for a holder", "payload": "p",
				}
				if route == "publish" {
					body["topic"], body["dedupe_key"] = contracts.RoleTopicPrefix+role, strings.Repeat("c", 1_000)
				} else {
					body["target_session"], body["role"], body["idempotency_key"] = target, role, strings.Repeat("c", 1_000)
				}
				first := callerKeyAccepted(t, callerKeyPost(t, d, route, body, callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusAccepted, false)
				if !first.Kept {
					t.Fatal("no-holder calibration was not kept")
				}
				lane := bus.KeptRoleSubject(role)
				stored, err := client.LastStoredMessage(testwait.Context(t), lane)
				if err != nil {
					t.Fatal(err)
				}
				room := 4096 - len(stored.Data) - len(stored.HeaderBlock) + 1
				if room <= 0 {
					t.Fatal("the calibration keep leaves no payload room")
				}
				body["payload"] = strings.Repeat("p", room)
				if route == "publish" {
					body["dedupe_key"] = strings.Repeat("d", 1_000)
				} else {
					body["idempotency_key"] = strings.Repeat("d", 1_000)
				}
				answer := callerKeyPost(t, d, route, body, callerKeyCredential{principal: rigDispatchPrincipal})
				if keyed {
					if answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(answer.Body.String(), "too large") {
						t.Fatalf("no-holder %s accepted a predictably uncopyable keep: %d %s", route, answer.Code, answer.Body)
					}
					callerKeyCount(t, client, lane, 1)
				} else {
					callerKeyAccepted(t, answer, http.StatusAccepted, false)
					callerKeyCount(t, client, lane, 2)
				}
			})
		}
	}
}
