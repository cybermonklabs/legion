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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestSourceRuleRoutesDeliverAgentAndRefusePublisherImpersonation(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			t.Parallel()
			rig := sourceRuleRig(t, on)
			rig.deps.confirmed = newConfirmedRecord(t)
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			const sid, role, team, slack = "ses_source_route_live", "PP.route-live", "notifications.team.source-route-live", "notifications.slack.source-route-live.message"
			standIn := startSessionStandIn(t, rig.url, sid, answerDone)
			rig.register(t, sid, map[string]any{"topics": []string{team, slack}})
			sourceRuleClaim(t, rig.harness, sid, role)
			type routeSender struct{ source, session string }
			session := routeSender{"agent", "ses_route_sender"}
			senders := []routeSender{
				session, {"envoy", ""}, {"slack", ""}, {"human", ""},
				{"whatsapp", ""}, {"ghostwispr", ""}, {"dispatch-repair", ""},
				{"agent", "Slack"}, {"agent", "slack"}, {"agent", "Dispatch "},
				{"dispatch", ""}, {"dispatch", "slack"},
			}
			if on {
				senders = append(senders, routeSender{"SLACK", ""})
			}
			for _, route := range []struct{ name, target string }{{"send", sid}, {"publish", "notifications.role." + role}, {"publish", team}} {
				for _, sender := range senders {
					body := map[string]any{"source": sender.source, "source_session": sender.session, "message": "a route message", "idempotency_key": id.New()}
					if route.name == "send" {
						body["target_session"] = route.target
					} else {
						body["topic"] = route.target
					}
					credential := callerKeyCredential{}
					if sender.source == "dispatch" {
						credential.principal, body["controller_delivery"] = rigDispatchPrincipal, contracts.ControllerDeliveryDeliberate
						if route.name == "publish" && route.target != team {
							body["keep_for"] = "1h"
						}
					}
					before := inventoryStoredCount(t, rig.harness.client, ">")
					response := callerKeyPost(t, rig.deps, route.name, body, credential)
					if !on && sender.source == "dispatch" && route.target == team {
						requireRouteSourceRefusal(t, response, "source", "dispatch")
						continue
					}
					if on && sender != session {
						field, value := "source", sender.source
						if sourceSessionNamesPublisher(sender.session) {
							field, value = "source_session", sender.session
						}
						requireRouteSourceRefusal(t, response, field, value)
						if after := inventoryStoredCount(t, rig.harness.client, ">"); after != before {
							t.Fatalf("%s as %+v stored %d messages, want none", route.name, sender, after-before)
						}
						continue
					}
					answer := callerKeyAccepted(t, response, http.StatusOK, false)
					frame := standIn.collect(t, 1, 10*time.Second)[0]
					if frame.item.EventID != answer.EventID {
						t.Fatalf("%s as %+v answered %s, host received %+v", route.name, sender, response.Body.String(), frame.item)
					}
				}
			}
			for _, project := range []string{"", "PP", "_"} {
				body := callerKeySendBody(sid, id.New(), "dispatch")
				body["project"] = project
				response := callerKeyPost(t, rig.deps, "send", body, callerKeyCredential{principal: rigDispatchPrincipal})
				if on && project == "" {
					requireRouteSourceRefusal(t, response, "source", "dispatch")
					continue
				}
				answer := callerKeyAccepted(t, response, http.StatusOK, false)
				if frame := standIn.collect(t, 1, 10*time.Second)[0]; frame.item.EventID != answer.EventID {
					t.Fatalf("Dispatch's send under project %q reached the host as %+v, want %s", project, frame.item, answer.EventID)
				}
			}
			response := callerKeyPost(t, rig.deps, "publish", map[string]any{"topic": slack, "source": "slack", "message": "a genuine Slack message"}, callerKeyCredential{})
			answer := callerKeyAccepted(t, response, http.StatusOK, false)
			if frame := standIn.collect(t, 1, 10*time.Second)[0]; frame.item.EventID != answer.EventID || frame.item.Source != "slack" {
				t.Fatalf("genuine Slack publish reached the host as %+v", frame.item)
			}
			for _, row := range []struct {
				source, topic string
				off, on       int
			}{
				{"slack", "notifications.legion.source-route.state", http.StatusOK, http.StatusOK},
				{"envoy", "notifications.legion.source-route.state", http.StatusOK, http.StatusBadRequest},
				{"slack", contracts.RoleTopicPrefix + "PP.route-unheld", http.StatusNotFound, http.StatusBadRequest},
			} {
				want := row.off
				if on {
					want = row.on
				}
				before := inventoryStoredCount(t, rig.harness.client, ">")
				response := callerKeyPost(t, rig.deps, "publish", map[string]any{"topic": row.topic, "source": row.source, "message": "a route message"}, callerKeyCredential{})
				if response.Code != want {
					t.Errorf("a publish under %s on %s answered %d %s, want %d", row.source, row.topic, response.Code, response.Body.String(), want)
				}
				if want == http.StatusBadRequest {
					requireRouteSourceRefusal(t, response, "source", row.source)
					if after := inventoryStoredCount(t, rig.harness.client, ">"); after != before {
						t.Errorf("a refused publish under %s on %s stored %d messages", row.source, row.topic, after-before)
					}
				}
			}
			for _, lane := range append(bus.ListenerOwnLanes(), contracts.GithubRateTopicPrefix, listenerLanePrefix) {
				forged := callerKeyPost(t, rig.deps, "publish", map[string]any{"topic": lane + "source-route", "source": "agent", "source_session": "slack", "message": "a route message"}, callerKeyCredential{})
				if on {
					requireRouteSourceRefusal(t, forged, "source_session", "slack")
				} else if strings.HasPrefix(lane, listenerLanePrefix) {
					requireRouteSourceRefusal(t, forged, "topic", listenerLanePrefix)
				} else {
					requireRouteSourceRefusal(t, forged, "topic", "topic must begin with "+bus.NotificationTopicPrefix)
				}
			}
			for _, source := range []string{"agent", "slack", "envoy"} {
				refused := callerKeyPost(t, rig.deps, "publish", map[string]any{"topic": native.ProgramTopicPrefix + "source-route", "source": source, "message": "a route message"}, callerKeyCredential{})
				requireRouteSourceRefusal(t, refused, "topic", native.ProgramTopicPrefix)
			}
			for _, source := range []string{"agent", "envoy", "slack", "dispatch", "other", "human", "whatsapp", "ghostwispr", "dispatch-repair"} {
				requireSourceRuleCount(t, rig.harness, "forged_source", source, 0)
			}
			direct := listenerTestEnvelope(team, "direct-slack-"+id.New())
			direct.Source = "slack"
			sourceRuleStore(t, rig.harness.client, team, direct, "")
			if !on {
				requireFrames(t, standIn.collect(t, 1, 10*time.Second), direct)
			}
			sourceRuleMarker(t, rig, standIn, sid)
			want := int64(0)
			if on {
				want = 1
			}
			requireSourceRuleCount(t, rig.harness, "forged_source", "slack", want)
			body := callerKeySendBody(sid, id.New(), "dispatch")
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			request := postJSON("/v1/messages/send", string(data))
			request.Header.Set(native.HeaderOriginSubject, "envoy.roles.v1.send.dispatch.caller")
			response = httptest.NewRecorder()
			rig.mux.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden {
				t.Fatalf("forged route header: %d %s, want 403", response.Code, response.Body.String())
			}
		})
	}
}

func requireRouteSourceRefusal(t *testing.T, response *httptest.ResponseRecorder, field, value string) {
	t.Helper()
	var answer listenerwire.APIError
	if response.Code != http.StatusBadRequest || json.Unmarshal(response.Body.Bytes(), &answer) != nil ||
		!slices.Equal(answer.Expected, []string{field}) || !strings.Contains(answer.Error, value) {
		t.Fatalf("route answered %d %s, want 400 naming %s %q", response.Code, response.Body.String(), field, value)
	}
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
			type sender struct {
				source, session string
				nameless        bool
			}
			forged := []sender{{source: "slack"}, {source: "human"}, {source: "whatsapp"}, {source: "ghostwispr"}, {source: "dispatch-repair"},
				{source: "slack", nameless: true}, {source: "agent", session: "Slack"}, {source: "agent", session: "slack"},
				{source: "agent", session: "Dispatch "}, {source: "dispatch", session: "slack"}}
			refusals := map[string]int64{}
			for _, sent := range append(slices.Clone(forged), sender{source: "agent"}, sender{source: "dispatch", nameless: true}) {
				refused := on && (slices.Contains(forged, sent) || sent.source == "dispatch")
				session := sent.session
				if !sent.nameless {
					session = cmp.Or(session, callerKeyName())
				}
				body := func(target string) map[string]any {
					body := callerKeySendBody(target, id.New(), sent.source)
					if session != "" {
						body["source_session"] = session
					}
					return body
				}
				for _, route := range []struct{ name, target string }{{"send", unrecorded}, {"send", agent}, {"marked", agent}, {"publish", agent}} {
					request := body(route.target)
					name := route.name
					if name == "marked" {
						request["target_session"], request["role"], name = callerKeyName(), role, "send"
					}
					if name == "publish" {
						request = callerKeyIdempotentBody(role, session, id.New())
						request["source"] = sent.source
						if sent.source == "dispatch" {
							request["keep_for"], request["controller_delivery"] = "1h", contracts.ControllerDeliveryDeliberate
						}
					}
					credential := callerKeyCredential{}
					if route.name == "marked" || sent.source == "dispatch" {
						credential = dispatch
					}
					before := inventoryStoredCount(t, client, ">")
					response := callerKeyPost(t, rig.deps, name, request, credential)
					if refused {
						field, value := "source", sent.source
						if sourceSessionNamesPublisher(session) {
							field, value = "source_session", session
						}
						requireRouteSourceRefusal(t, response, field, value)
						if after := inventoryStoredCount(t, client, ">"); after != before {
							t.Fatalf("%s as %+v stored %d messages, want none", route.name, sent, after-before)
						}
					} else {
						callerKeyAccepted(t, response, http.StatusOK, false)
						handed[route.target]++
					}
				}
				requireHanded(sent)
				callerKeyWakes(t, rig, agent, 0, true)
				callerKeyWakes(t, rig, unrecorded, 0, true)
			}
			durable, lane := uncancelled(jetStreamDeliveryHandler(*rig.deps.delivery)), coreTestHandler(t, *rig.deps.delivery)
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
					refusals["agent"]++
				} else {
					handed[agent]++
					var got listenerwire.LegionHandoff
					if _, data := handoffs(t, client, agent); json.Unmarshal(data, &got) != nil || got.Envelope.EventID != item.EventID || got.Envelope.SourceSession != raw.read {
						t.Errorf("the daemon got %s, want event %s from the session %q", data, item.EventID, raw.read)
					}
				}
				requireHanded(raw)
				item = listenerTestEnvelope(contracts.RoleTopicPrefix+role, "raw-role-"+id.New())
				lane(&natsgo.Msg{Subject: item.Topic, Data: sourceRuleSenderBody(t, item, raw.sender, raw.add)})
				if on && raw.read == "slack" {
					refusals["agent"]++
				} else if raw.add == "" {
					forwards++
				}
				rig.deps.delivery.roleForwards.settled(t)
			}
			direct := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "direct-role-slack-"+id.New())
			direct.Source = "slack"
			before := inventoryStoredCount(t, client, bus.KeptRoleSubject(role))
			lane(&natsgo.Msg{Subject: direct.Topic, Data: marshalListenerEnvelope(t, direct)})
			rig.deps.delivery.roleForwards.settled(t)
			if on {
				refusals["slack"]++
			} else {
				before++
			}
			if after := inventoryStoredCount(t, client, bus.KeptRoleSubject(role)); after != before {
				t.Errorf("the role lane kept %d copies, want %d", after, before)
			}
			requireHanded("a direct role publish under slack")
			if !on {
				return
			}
			for source, want := range refusals {
				requireSourceRuleCount(t, rig.harness, "forged_source", source, want)
			}
			callerKeyDrain(t, rig.deps, role, holder)
			awaitKeptHandoversIdle(t, rig.deps.delivery, role)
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
			rig.relays.setOwned(endlessTerm())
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
				if err := conn.PublishMsg(&natsgo.Msg{Subject: row.subject, Data: marshalListenerEnvelope(t, sourceRuleDispatchMail(row.subject, item)), Header: natsgo.Header{native.HeaderOriginSubject: {row.origin}}}); err != nil {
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
