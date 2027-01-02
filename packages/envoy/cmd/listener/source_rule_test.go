package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func sourceRuleClient(t *testing.T, url string, on bool, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	values := map[string]string{"ENVOY_MACHINE_ID": "source-rule", "NATS_URLS": url}
	if on {
		values[config.SourceCheckEnvVar] = "true"
	}
	cfg, err := config.LoadFrom(9020, func(key string) (string, bool) { value, ok := values[key]; return value, ok })
	if err != nil {
		t.Fatal(err)
	}
	return relayRigClient(t, url, append(listenerStreamOptions(cfg), options...)...)
}

func sourceRuleRig(t *testing.T, on bool, options ...bus.ConnectOption) *relayRig {
	t.Helper()
	url := testnats.URL(t)
	rig := newRelayRigUnownedOn(t, sourceRuleClient(t, url, on, options...), url, relayPauseFirst, relayPauseMax)
	rig.relays.setOwned(endlessTerm())
	return rig
}

func sourceRuleContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func judgeRelayedFrame(t *testing.T, relays *sessionRelays, session string, msg bus.SessionMessage) (frameVerdict, roleFrameResult) {
	t.Helper()
	checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
	checked, rules := relays.sourceVerdict(msg, checked, refusal)
	if refusal != "" {
		return rules, roleFrameResult{}
	}
	return relays.judgeCheckedFrame(sourceRuleContext(t), session, bus.Stream, msg, checked, rules, nil, nil)
}

func sourceRuleStore(t *testing.T, client *bus.Client, subject string, item contracts.Envelope, origin string) uint64 {
	t.Helper()
	msg := &natsgo.Msg{Subject: subject, Data: marshalListenerEnvelope(t, item), Header: natsgo.Header{natsgo.MsgIdHdr: {"source-rule-" + item.EventID}}}
	if origin != "" {
		msg.Header.Set(native.HeaderOriginSubject, origin)
	}
	ack, err := client.JS().PublishMsg(msg, natsgo.Context(sourceRuleContext(t)))
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func sourceRuleKeep(t *testing.T, client *bus.Client, role string, item contracts.Envelope, origin string) {
	t.Helper()
	identity := &bus.KeptCopyIdentity{Key: bus.MsgIDKey(item).String(), Role: role, Attempt: 1}
	subject := bus.KeptRoleSubject(role)
	if _, err := client.PublishStoredAckKeptFor(sourceRuleContext(t), subject, item, identity.LogicalID(), bus.Keep{Origin: origin, WriterCopy: identity}); err != nil {
		t.Fatal(err)
	}
	stored := rawCopy(t, client, subject, item.EventID)
	if got := stored.Header.Get("Envoy-Kept-Copy") != ""; got != client.UsesKeyedMessageIDs() || stored.Header.Get(native.HeaderOriginSubject) != origin {
		t.Fatalf("UNKNOWN: the kept copy has the headers %v, want origin %q and a copy's coordinates only with a key", stored.Header, origin)
	}
}

func sourceRuleMarker(t *testing.T, rig *relayRig, standIn *sessionStandIn, sid string) {
	t.Helper()
	marker := listenerTestEnvelope(contracts.LegacyAgentSubject(sid), "marker-"+id.New())
	sourceRuleStore(t, rig.harness.client, marker.Topic, marker, "")
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), marker)
}

func requireSourceRuleCount(t *testing.T, harness listenerDeliveryHarness, reason, source string, want int64) {
	t.Helper()
	got := int64(0)
	for _, path := range []string{"relay", "durable", "lane", "drain", "takeover", "handover"} {
		got += sourceRuleCountOn(t, harness, reason, source, path)
	}
	if got != want {
		t.Errorf("refusals for %s under source %s = %d on every path, want %d", reason, source, got, want)
	}
}

func sourceRuleCountOn(t *testing.T, harness listenerDeliveryHarness, reason, source, path string) int64 {
	t.Helper()
	return counterValue(t, metricsBody(t, harness), `envoy_source_messages_refused_total{reason="`+reason+`",source="`+source+`",path="`+path+`"}`)
}

func requireSourceRuleLog(t *testing.T, harness listenerDeliveryHarness, level, sid, event, subject string) {
	t.Helper()
	stored := !strings.HasPrefix(subject, contracts.RoleTopicPrefix)
	for _, line := range strings.Split(harness.logs.String(), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["level"] == level && (record["session_id"] == sid || record["role"] == sid) && record["event_id"] == event && record["subject"] == subject && (record["publication_id"] != "") == stored {
			if level != "ERROR" || strings.Contains(line, "missing") {
				return
			}
		}
	}
	t.Errorf("no %s line naming session %s, event %s, subject %s and its publication %t", level, sid, event, subject, stored)
}

func sourceRuleClaim(t *testing.T, harness listenerDeliveryHarness, sid, role string) {
	t.Helper()
	if _, _, err := harness.registry.SetRoleWithPrevious(sourceRuleContext(t), store.RoleClaimRequest{SessionID: sid, MachineID: "test-machine", Role: role}); err != nil {
		t.Fatal(err)
	}
}

func sourceRuleDispatchMail(subject string, item contracts.Envelope) contracts.Envelope {
	if _, direct := bus.HistoricalDirectMailboxSession(subject); item.Source != "dispatch" || !direct && !bus.RequiresControllerDeliveryClass(subject, item) {
		return item
	}
	item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	return item.ForBroker()
}

func TestSourceRuleRefusesForgedSourcesBeforeTheHost(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			t.Parallel()
			rig := sourceRuleRig(t, on)
			const sid = "ses_source_rule"
			standIn := startSessionStandIn(t, rig.url, sid, answerDone)
			rig.register(t, sid, map[string]any{"topics": []string{"notifications.team.source-rule", native.ProgramTopicPrefix + "source-rule"}})
			for _, row := range []struct{ subject, source, origin, topic string }{
				{"notifications.agent.PP." + sid, "dispatch", "", ""},
				{"notifications.agent.PP." + sid, "dispatch", "notifications.dispatch.agent.PP." + sid, ""},
				{contracts.LegacyAgentSubject(sid), "dispatch", "", ""},
				{"notifications.team.source-rule", "slack", "notifications.slack.genuine", ""},
				{"notifications.agent._." + sid, "not-a-source", "", ""},
				{contracts.LegacyAgentSubject(sid), "github", "envoy.roles.v1.send.dispatch.caller", ""},
				{native.ProgramTopicPrefix + "source-rule", "agent", "", ""},
				{"notifications.agent.PP." + sid, "program", "", ""},
				{"notifications.agent.PP." + sid, "dispatch", "", "notifications.dispatch.issue.PP.PP-1.changed"},
			} {
				item := listenerTestEnvelope(row.subject, "source-rule-"+id.New())
				item.Source = row.source
				if row.topic != "" {
					item.Topic = row.topic
				}
				sourceRuleStore(t, rig.harness.client, row.subject, sourceRuleDispatchMail(row.subject, item), row.origin)
				if !on && row.topic == "" {
					requireFrames(t, standIn.collect(t, 1, 10*time.Second), item)
				}
				if on && row.subject == contracts.LegacyAgentSubject(sid) && row.origin == "" {
					sourceRuleMarker(t, rig, standIn, sid)
					requireSourceRuleLog(t, rig.harness, "ERROR", sid, item.EventID, row.subject)
				}
			}
			sourceRuleMarker(t, rig, standIn, sid)
			withheld := linesIn(rig.harness.logs.String(), "listener withheld a frame from a session", map[string]any{"session_id": sid, "reason": copyrules.ForgedTopic})
			if want := map[bool]int{false: 1}[on]; len(withheld) != want {
				t.Errorf("the relay withheld %d messages for their topic alone, want %d", len(withheld), want)
			}
			if on {
				requireSourceRuleCount(t, rig.harness, "forged_source", "dispatch", 4)
				requireSourceRuleCount(t, rig.harness, "forged_source", "github", 1)
				requireSourceRuleCount(t, rig.harness, "forged_source", "slack", 1)
				requireSourceRuleCount(t, rig.harness, "forged_source", "other", 1)
				requireSourceRuleCount(t, rig.harness, "forged_source", "agent", 1)
				requireSourceRuleCount(t, rig.harness, "forged_source", "program", 1)
				if got := sourceRuleCountOn(t, rig.harness, "forged_source", "dispatch", "relay"); got != 4 {
					t.Errorf("the relay counted %d of its 4 refusals under its own path", got)
				}
			}
		})
	}
}

func TestSourceRuleRefusesASessionNamedAsAPublisher(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			t.Parallel()
			rig := sourceRuleRig(t, on)
			const sid, slackTopic = "ses_source_named", "notifications.slack.channel.source-named"
			standIn := startSessionStandIn(t, rig.url, sid, answerDone)
			agent := contracts.LegacyAgentSubject(sid)
			rig.subscribe(t, consumerRegistration(sid, "epoch-1", agent, slackTopic))
			for _, row := range []struct {
				name, subject, source, sender, add string
				refused                            bool
			}{
				{"an agent's, in another letter case", agent, "agent", "GitHub", "", true},
				{"an agent's, with white space at its ends", agent, "agent", " slack\t", "", true},
				{"an agent's, beside a session under another spelling of the key", agent, "agent", "slack", `,"Source_Session":"ses_source_peer"`, true},
				{"an agent's, as the last of two values", agent, "agent", "ses_source_peer", `,"source_session":"slack"`, true},
				{"with no source", agent, "", "dispatch", "", true},
				{"a publisher's on its own subject", slackTopic, "slack", "dispatch", "", true},
				{"control: a session as the last of two values", agent, "agent", "slack", `,"source_session":"ses_source_peer"`, false},
				{"control: a publisher under another spelling of the key", agent, "agent", "ses_source_peer", `,"Source_Session":"slack"`, false},
				{"control: a project's daemon", agent, "agent", "legion-daemon:infra", "", false},
				{"control: a session, with no source", agent, "", "ses_source_peer", "", false},
				{"control: a publisher's that names no session", slackTopic, "slack", "", "", false},
			} {
				item := listenerTestEnvelope(row.subject, "source-named-"+id.New())
				item.Source, item.SourceSession = "agent", row.sender
				source := `"source":"` + row.source + `",`
				if row.source == "" {
					source = ""
				}
				body := strings.Replace(string(marshalListenerEnvelope(t, item)), `"source":"agent",`, source, 1)
				body = strings.TrimSuffix(body, "}") + row.add + "}"
				if _, err := rig.harness.client.JS().Publish(row.subject, []byte(body), natsgo.Context(sourceRuleContext(t))); err != nil {
					t.Fatal(err)
				}
				if !on || !row.refused {
					if got := standIn.collect(t, 1, 10*time.Second)[0].item.EventID; got != item.EventID {
						t.Errorf("%s: received %s, want %s", row.name, got, item.EventID)
					}
				}
			}
			sourceRuleMarker(t, rig, standIn, sid)
			for source, want := range map[string]int64{"agent": 4, "": 1, "slack": 1} {
				if !on {
					want = 0
				}
				requireSourceRuleCount(t, rig.harness, "forged_source", cmp.Or(source, "other"), want)
			}
		})
	}
}

func TestSourceRuleLeavesTheListenersOwnWakeReportsUnjudged(t *testing.T) {
	t.Parallel()
	cfg := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), true)).config
	project := contracts.LegionWakeSubject("infra")
	for _, row := range []struct {
		subject, source string
		refused         bool
	}{
		{bus.LegionWakeTopic, "envoy", false},
		{project, "envoy", false},
		{project, "github", true},
		{"notifications.legion.infra.reports", "envoy", true},
	} {
		item := listenerTestEnvelope(row.subject, "source-report")
		item.Source = row.source
		if judged := judgeSource(cfg, row.subject, row.subject, marshalListenerEnvelope(t, item)); (judged.reason != "") != row.refused {
			t.Errorf("a message of %s on %s was judged %+v, want it refused %t", row.source, row.subject, judged, row.refused)
		}
	}
}

func TestSourceRuleOffLeavesEnvoyToTheRoutes(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), false))
	d := harness.publishDeps(t)
	for _, row := range []struct {
		route string
		body  map[string]any
	}{
		{"send", callerKeySendBody("ses_source_route", id.New(), "envoy")},
		{"publish", map[string]any{"topic": "notifications.role.source-route", "source": "envoy", "source_session": "ses_sender", "message": "a route message"}},
		{"publish", map[string]any{"topic": "notifications.team.source-route", "source": "envoy", "message": "a route message"}},
	} {
		if response := callerKeyPost(t, d, row.route, row.body, callerKeyCredential{}); response.Code == http.StatusBadRequest {
			t.Errorf("%s = %d %s", row.route, response.Code, response.Body.String())
		}
	}
}

func TestSourceRuleRoleLaneRefusesBeforeKeeping(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%t", held), func(t *testing.T) {
			t.Parallel()
			const holder, role = "ses_source_lane", "PP.source-lane"
			harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), true))
			if held {
				claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
			}
			item := listenerTestEnvelope("notifications.role."+role, "source-role-"+id.New())
			item.Source = "github"
			harness.coreHandler(&natsgo.Msg{Subject: item.Topic, Header: natsgo.Header{native.HeaderOriginSubject: {"notifications.github.owner.repo.pr.1"}}, Data: marshalListenerEnvelope(t, item)})
			harness.config.roleForwards.settled(t)
			if got := len(callerKeyStored(t, harness.client, contracts.LegacyAgentSubject(holder))); got != 0 {
				t.Errorf("stored %d forwards of a refused message", got)
			}
			assertNothingKept(t, harness.client, role)
			requireSourceRuleCount(t, harness, "forged_source", "github", 1)
		})
	}
}

func TestSourceRuleGenuinePublisherCopiesReachTheHost(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			t.Parallel()
			rig := sourceRuleRig(t, on)
			const sid, role = "ses_source_genuine", "PP.legacy-forward"
			rows := []struct{ source, subject, topic string }{
				{"dispatch", "notifications.dispatch.agent.PP." + sid, "notifications.agent.PP." + sid},
				{"github", "notifications.github._._.merge_state." + sid + ".owner.repo.1", contracts.LegacyAgentSubject(sid)},
				{"github", "notifications.github.owner.repo.pr.1.opened", "notifications.github.owner.repo.pr.1.opened"},
				{"github", "notifications.github.owner.repo.ci.workflow", "notifications.github.owner.repo.ci.workflow"},
				{"dispatch-repair", "notifications.github.owner.repo.repair", "notifications.github.owner.repo.repair"},
				{"envoy", "notifications.github.owner.repo.ci.receipt", "notifications.github.owner.repo.ci.receipt"},
				{"legion-daemon", "notifications.envoy.github_rate._none.legion-daemon", "notifications.envoy.github_rate._none.legion-daemon"},
				{"dispatch", "notifications.envoy.github_rate._none.dispatch", "notifications.envoy.github_rate._none.dispatch"},
				{"slack", "notifications.slack.channel.message", "notifications.slack.channel.message"},
				{"whatsapp", "notifications.whatsapp.chat.message", "notifications.whatsapp.chat.message"},
				{"ghostwispr", "notifications.ghostwispr.meeting.message", "notifications.ghostwispr.meeting.message"},
				{"program", native.ProgramTopicPrefix + "deploys.started", native.ProgramTopicPrefix + "deploys.started"},
				{"dispatch", contracts.LegacyAgentSubject(sid), contracts.RoleTopicPrefix + role},
			}
			standIn := startSessionStandIn(t, rig.url, sid, answerDone)
			var topics []string
			for _, row := range rows {
				if !strings.HasPrefix(row.subject, contracts.AgentTopicPrefix) {
					topics = append(topics, row.subject)
				}
			}
			rig.register(t, sid, map[string]any{"topics": topics})
			sourceRuleClaim(t, rig.harness, sid, role)
			for _, row := range rows {
				item := listenerTestEnvelope(row.topic, "genuine-"+id.New())
				item.Source = row.source
				origin := ""
				if strings.HasPrefix(row.subject, contracts.AgentTopicPrefix) {
					origin = "envoy.roles.v1.send.dispatch.caller"
				}
				sourceRuleStore(t, rig.harness.client, row.subject, sourceRuleDispatchMail(row.subject, item), origin)
				requireFrames(t, standIn.collect(t, 1, 10*time.Second), item)
			}
			sourceRuleMarker(t, rig, standIn, sid)
			for _, source := range []string{"dispatch", "github", "dispatch-repair", "envoy", "slack", "whatsapp", "ghostwispr", "legion-daemon", "program"} {
				requireSourceRuleCount(t, rig.harness, "forged_source", source, 0)
			}
		})
	}
}
