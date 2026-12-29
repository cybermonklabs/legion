package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestSourceRuleRoutesDeliverAgentAndRefusePublisherImpersonation(t *testing.T) {
	t.Parallel()
	rig := sourceRuleRig(t, true)
	rig.deps.confirmed = newConfirmedRecord(t)
	const sid, role, team = "ses_source_route_live", "PP.route-live", "notifications.team.source-route-live"
	standIn := startSessionStandIn(t, rig.url, sid, answerDone)
	rig.register(t, sid, map[string]any{"topics": []string{team}})
	sourceRuleClaim(t, rig.harness, sid, role)
	for _, row := range []struct{ route, target string }{{"send", sid}, {"publish", "notifications.role." + role}, {"publish", team}} {
		for _, source := range []string{"envoy", "agent"} {
			body := map[string]any{"source": source, "source_session": "ses_route_sender", "message": "a real route message", "idempotency_key": id.New()}
			if row.route == "send" {
				body["target_session"] = row.target
			} else {
				body["topic"] = row.target
			}
			response := callerKeyPost(t, rig.deps, row.route, body, callerKeyCredential{})
			if source == "envoy" {
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "envoy") {
					t.Fatalf("%s: %d %s, want 400 naming envoy", row.route, response.Code, response.Body.String())
				}
				continue
			}
			if response.Code != http.StatusOK {
				t.Fatalf("agent %s: %d %s", row.route, response.Code, response.Body.String())
			}
			var answer struct {
				EventID string `json:"event_id"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			frame := standIn.collect(t, 1, 10*time.Second)[0]
			if frame.item.EventID != answer.EventID || frame.item.Source != "agent" {
				t.Fatalf("route answered %s, host received %+v", response.Body.String(), frame.item)
			}
		}
	}
	for _, forged := range []struct {
		route string
		body  map[string]any
	}{
		{"publish", map[string]any{"topic": team, "source": "slack", "message": "a forged Slack message"}},
		{"send", map[string]any{"target_session": sid, "source": "slack", "message": "a forged Slack message"}},
		{"send", map[string]any{"target_session": sid, "source": "agent", "source_session": "slack", "message": "a message of a session called slack"}},
	} {
		if response := callerKeyPost(t, rig.deps, forged.route, forged.body, callerKeyCredential{}); response.Code != http.StatusOK {
			t.Fatalf("%s of %v: %d %s", forged.route, forged.body, response.Code, response.Body.String())
		}
	}
	sourceRuleMarker(t, rig, standIn, sid)
	requireSourceRuleCount(t, rig.harness, "forged_source", "slack", 2)
	requireSourceRuleCount(t, rig.harness, "forged_source", "agent", 1)
	body := callerKeySendBody(sid, id.New(), "dispatch")
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := postJSON("/v1/messages/send", string(data))
	request.Header.Set(native.HeaderOriginSubject, "envoy.roles.v1.send.dispatch.caller")
	response := httptest.NewRecorder()
	rig.mux.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "source") {
		t.Fatalf("forged route header: %d %s", response.Code, response.Body.String())
	}
	sourceRuleMarker(t, rig, standIn, sid)
}

func TestSourceRuleRequestsHandADaemonOnlyASourceTheirSubjectAllows(t *testing.T) {
	t.Parallel()
	dispatch := callerKeyCredential{principal: rigDispatchPrincipal}
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			rig := holdWakeKeyRig(t, newSenderLimitRigOn(t, sourceRuleClient(t, url, on), url))
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			client, agent, unrecorded, holder := rig.harness.client, callerKeyName(), callerKeyName(), callerKeyName()
			withLegionAgent(t, rig.deps, legionAgentEntry(unrecorded, "INFRA-"+strconv.FormatInt(time.Now().UnixNano(), 10), "reviewer"))
			role := callerKeyStoppedAgent(t, rig, agent, []string{"aside", "btw", "steer"})
			handed := map[string]uint64{}
			requireHanded := func(after any) {
				t.Helper()
				for _, target := range []string{agent, unrecorded} {
					if count, _ := handoffs(t, client, target); count != handed[target] {
						t.Fatalf("after %+v the daemon has %d hand-offs for %s, want %d", after, count, target, handed[target])
					}
				}
			}
			type sender struct{ source, session string }
			forged := []sender{{source: "slack"}, {source: "human"}, {source: "whatsapp"}, {source: "ghostwispr"}, {source: "dispatch-repair"},
				{"agent", "Slack"}, {"agent", "slack"}, {"agent", "Dispatch "}, {"dispatch", "slack"}}
			unstored, refusals := map[string]int64{}, map[string]int64{}
			for _, sent := range append(slices.Clone(forged), sender{source: "agent"}, sender{source: "dispatch"}) {
				refused := on && slices.Contains(forged, sent)
				credential, session := callerKeyCredential{}, cmp.Or(sent.session, callerKeyName())
				if sent.source == "dispatch" {
					credential, session = dispatch, sent.session
				}
				body := func(target string) map[string]any {
					body := callerKeySendBody(target, id.New(), sent.source)
					if session != "" {
						body["source_session"] = session
					}
					return body
				}
				marked := body(callerKeyName())
				marked["role"] = role
				kept := http.StatusOK
				if refused {
					kept = http.StatusAccepted
					unstored[sent.source]++
					refusals[sent.source] += 4
					callerKeySendUnknown(t, rig.deps, body(unrecorded), credential)
					if got := sourceRuleCountOn(t, rig.harness, "forged_source", sent.source, "send"); got != unstored[sent.source] {
						t.Errorf("after a 404 to %+v the send route counts %d refusals under its source, want %d", sent, got, unstored[sent.source])
					}
					lines := linesIn(rig.harness.logs.String(), sourceRefusedLine, map[string]any{"level": "INFO", "path": "send", "session_id": unrecorded,
						"subject": contracts.LegacyAgentSubject(unrecorded), "source": sent.source, "source_session": strings.TrimSpace(session)})
					if len(lines) != 1 || lines[0]["publication_id"] == "" || lines[0]["event_id"] == "" {
						t.Errorf("after a 404 to %+v the refusal lines are %v, want one that names its publication and its event", sent, lines)
					}
				} else {
					callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", body(unrecorded), credential), http.StatusOK, false)
					handed[unrecorded]++
					handed[agent] += 3
				}
				callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", body(agent), credential), http.StatusOK, false)
				callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", marked, dispatch), kept, false)
				if sent == (sender{source: "dispatch"}) {
					callerKeyDispatchPublish(t, rig.deps, role, id.New(), kept)
				} else {
					published := callerKeyIdempotentBody(role, session, id.New())
					published["source"] = sent.source
					if sent.source == "dispatch" {
						published["keep_for"] = "1h"
					}
					callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", published, credential), kept, false)
				}
				requireHanded(sent)
				callerKeyWakes(t, rig, agent, 0, true)
				callerKeyWakes(t, rig, unrecorded, 0, true)
			}
			durable, lane := jetStreamDeliveryHandler(*rig.deps.delivery), coreTestHandler(t, *rig.deps.delivery)
			own, forwards := callerKeyName(), 0
			for _, raw := range []struct{ sender, add, read string }{
				{own, "", own},
				{own, `,"Source_Session":"slack"`, own},
				{"slack", "", "slack"},
				{"slack", `,"source_session":null`, ""},
			} {
				item := contracts.AgentSendEnvelope(agent, id.New(), contracts.Message{Source: "agent", Text: "delivery message"})
				durable(&natsgo.Msg{Subject: item.Topic, Data: sourceRuleSenderBody(t, item, raw.sender, raw.add)})
				if on && raw.read == "slack" {
					refusals["agent"] += 2
				} else {
					handed[agent]++
					forwards++
					var got listenerwire.LegionHandoff
					if _, data := handoffs(t, client, agent); json.Unmarshal(data, &got) != nil || got.Envelope.EventID != item.EventID || got.Envelope.SourceSession != raw.read {
						t.Errorf("the daemon got %s, want event %s from the session %q", data, item.EventID, raw.read)
					}
				}
				requireHanded(raw)
				item = listenerTestEnvelope(contracts.RoleTopicPrefix+role, "raw-role-"+id.New())
				lane(&natsgo.Msg{Subject: item.Topic, Data: sourceRuleSenderBody(t, item, raw.sender, raw.add)})
				rig.deps.delivery.roleForwards.settled(t)
				requireHanded(raw)
			}
			if !on {
				return
			}
			for _, source := range []string{"dispatch", "github", "envoy", "legion-daemon"} {
				direct := callerKeySendBody(agent, id.New(), source)
				published := callerKeyIdempotentBody(role, callerKeyName(), id.New())
				direct["source_session"], published["source"] = callerKeyName(), source
				for route, body := range map[string]map[string]any{"send": direct, "publish": published} {
					answer := callerKeyPost(t, rig.deps, route, body, callerKeyCredential{})
					if answer.Code != http.StatusBadRequest && answer.Code != http.StatusForbidden {
						t.Errorf("%s as %s answered %d %s, want 400 or 403", route, source, answer.Code, answer.Body.String())
					}
				}
			}
			stored := callerKeyStored(t, client, contracts.LegacyAgentSubject(agent))
			if len(stored) != len(forged) {
				t.Fatalf("the agent's subject holds %d copies, want the %d forged sends", len(stored), len(forged))
			}
			for _, copied := range stored {
				durable(&natsgo.Msg{Subject: copied.Subject, Data: copied.Data})
			}
			callerKeyDrain(t, rig.deps, role, holder)
			awaitKeptHandoversIdle(t, rig.deps.delivery, role)
			for source, want := range refusals {
				requireSourceRuleCount(t, rig.harness, "forged_source", source, want)
			}
			if got := len(callerKeyStored(t, client, contracts.LegacyAgentSubject(holder))); got != forwards {
				t.Errorf("the role's next holder has %d forwards, want the %d of ordinary sessions", got, forwards)
			}
			requireHanded("the readers")
		})
	}
}

func TestSourceRuleChecksCopiesFromASessionWithPublicationGrants(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			grant, err := natsgrant.Session("ses_source_writer")
			if err != nil {
				t.Fatal(err)
			}
			grant.Publish = append(grant.Publish, "notifications.agent.PP.*", "notifications.agent._.*", "notifications.role.PP.*", "notifications.team.>")
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
			}})
			rig := newRelayRigUnownedOn(t, sourceRuleClient(t, server.AdminURL, on), server.AdminURL, relayPauseFirst, relayPauseMax)
			rig.relays.setOwned(true)
			const sid, role = "ses_source_granted", "PP.source-granted"
			standIn := startSessionStandIn(t, rig.url, sid, answerDone)
			rig.register(t, sid, nil)
			sourceRuleClaim(t, rig.harness, sid, role)
			conn, err := natsgo.Connect(server.URL(), testnats.SeedOption(t, seed), natsgo.NoReconnect())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			handled := make(chan struct{}, 1)
			lane, err := rig.harness.client.Conn.Subscribe("notifications.role."+role, func(msg *natsgo.Msg) {
				rig.harness.coreHandler(msg)
				rig.harness.config.roleForwards.settled(t)
				handled <- struct{}{}
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lane.Unsubscribe() })
			if err := rig.harness.client.Conn.FlushWithContext(sourceRuleContext(t)); err != nil {
				t.Fatal(err)
			}
			for _, row := range []struct{ source, subject, origin string }{{"dispatch", "notifications.agent.PP." + sid, "notifications.dispatch.agent.PP." + sid}, {"github", "notifications.role." + role, "notifications.github.owner.repo.pr.1"}} {
				item := listenerTestEnvelope(row.subject, "granted-source-"+id.New())
				item.Source = row.source
				if err := conn.PublishMsg(&natsgo.Msg{Subject: row.subject, Data: marshalListenerEnvelope(t, item), Header: natsgo.Header{native.HeaderOriginSubject: {row.origin}}}); err != nil {
					t.Fatal(err)
				}
				if err := conn.FlushWithContext(sourceRuleContext(t)); err != nil {
					t.Fatal(err)
				}
				if err := conn.LastError(); err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(row.subject, contracts.RoleTopicPrefix) {
					select {
					case <-handled:
					case <-sourceRuleContext(t).Done():
						t.Fatal("role lane did not process the session's publish")
					}
				}
				if !on {
					frame := standIn.collect(t, 1, 10*time.Second)[0]
					if frame.item.EventID != item.EventID {
						t.Fatalf("received %s, want %s", frame.item.EventID, item.EventID)
					}
				}
				if on {
					if strings.HasPrefix(row.subject, contracts.RoleTopicPrefix) {
						requireSourceRuleLog(t, rig.harness, "INFO", role, item.EventID, row.subject)
					} else {
						sourceRuleMarker(t, rig, standIn, sid)
						requireSourceRuleLog(t, rig.harness, "INFO", sid, item.EventID, row.subject)
					}
				}
			}
			sourceRuleMarker(t, rig, standIn, sid)
			if on {
				requireSourceRuleCount(t, rig.harness, "forged_source", "dispatch", 1)
				requireSourceRuleCount(t, rig.harness, "forged_source", "github", 1)
				if got := len(storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(sid))); got != 2 {
					t.Errorf("holder has %d stored forwards including the two markers, want the markers alone", got)
				}
			}
		})
	}
}
