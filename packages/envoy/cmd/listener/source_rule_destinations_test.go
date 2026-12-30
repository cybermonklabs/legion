package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestSourceRuleGrantedDestinationsReachOnlyTheirStoredReader(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{"notifications.role.>", "notifications.agent.PP.*", "notifications.agent._.*", "notifications.team.>"}},
		Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>"}},
	}})
	rig := newRelayRigUnownedOn(t, sourceRuleClient(t, server.AdminURL, true), server.AdminURL, relayPauseFirst, relayPauseMax)
	rig.relays.setOwned(true)
	const sid, other, follower = "ses_source_destination", "ses_source_other_holder", "ses_source_other_follower"
	const team, followed = "notifications.team.source-destination", "notifications.team.source-other"
	reader := startSessionStandIn(t, rig.url, sid, answerDone)
	holder := startSessionStandIn(t, rig.url, other, answerDone)
	fanout := startSessionStandIn(t, rig.url, follower, answerDone)
	rig.register(t, sid, map[string]any{"topics": []string{team}})
	rig.register(t, other, nil)
	rig.register(t, follower, map[string]any{"topics": []string{followed}})
	for _, role := range []string{"PP.other", "reviewer", "legion-qq-qq-1-implementer"} {
		sourceRuleClaim(t, rig.harness, other, role)
	}
	for _, role := range []string{"PP.writer", "PP.reviewer", "legion-pp-pp-1-implementer"} {
		sourceRuleClaim(t, rig.harness, sid, role)
	}
	conn, err := natsgo.Connect(server.URL(), testnats.SeedOption(t, seed), natsgo.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	handled := make(chan struct{}, 32)
	lane, err := rig.harness.client.Conn.Subscribe("notifications.role.>", func(msg *natsgo.Msg) {
		rig.harness.coreHandler(msg)
		handled <- struct{}{}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lane.Unsubscribe() })
	if err := rig.harness.client.Conn.FlushWithContext(sourceRuleContext(t)); err != nil {
		t.Fatal(err)
	}
	publish := func(subject, topic, mark string) contracts.Envelope {
		t.Helper()
		item := listenerTestEnvelope(topic, "destination-"+id.New())
		item.Role = mark
		if err := conn.Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
			t.Fatal(err)
		}
		if err := conn.FlushWithContext(sourceRuleContext(t)); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
			select {
			case <-handled:
			case <-sourceRuleContext(t).Done():
				t.Fatal("role publication was not handled")
			}
			rig.harness.config.roleForwards.settled(t)
		}
		return item
	}
	for _, subject := range []string{"notifications.role.PP.writer", "notifications.agent.PP." + sid, "notifications.agent._." + sid, team} {
		for _, topic := range []string{"notifications.role.PP.other", "notifications.agent.PP." + other, followed} {
			publish(subject, topic, "")
		}
	}
	publish("notifications.role.PP.legion-qq-qq-1-implementer", "notifications.role.legion-qq-qq-1-implementer", "")
	publish("notifications.role.PP.reviewer", "notifications.role.reviewer", "")
	publish("notifications.agent.PP."+sid, "notifications.agent._."+sid, "")
	for _, subject := range []string{team, "notifications.agent.PP." + sid, "notifications.agent._." + sid} {
		item := publish(subject, subject, "PP.other")
		requireFrames(t, reader.collect(t, 1, 10*time.Second), item)
	}
	for _, row := range []struct{ subject, old string }{
		{"notifications.role.PP.legion-pp-pp-1-implementer", "notifications.role.legion-pp-pp-1-implementer"},
		{"notifications.agent.PP." + sid, contracts.LegacyAgentSubject(sid)},
		{"notifications.agent._." + sid, contracts.LegacyAgentSubject(sid)},
	} {
		for _, topic := range []string{row.subject, row.old} {
			item := publish(row.subject, topic, "")
			if got := reader.collect(t, 1, 10*time.Second)[0].item; got.EventID != item.EventID {
				t.Fatalf("received %s, want %s", got.EventID, item.EventID)
			}
		}
	}
	sourceRuleMarker(t, rig, reader, sid)
	sourceRuleMarker(t, rig, holder, other)
	sourceRuleMarker(t, rig, fanout, follower)
	requireSourceRuleCount(t, rig.harness, "topic_mismatch", "agent", 15)
	for _, target := range []string{sid, other, follower} {
		if count, _ := handoffs(t, rig.harness.client, target); count != 0 {
			t.Errorf("%s has %d daemon handoffs", target, count)
		}
	}
}

func TestSourceRuleHandoverLeavesOutTheMarkOfADirectMessage(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			t.Parallel()
			rig := sourceRuleRig(t, on)
			const previous, successor, other = "ses_source_mark_previous", "ses_source_mark_successor", "ses_source_mark_other"
			const role, marked = "PP.source-mark", "PP.source-mark-other"
			cfg := rig.harness.config
			cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
			reader := startSessionStandIn(t, rig.url, successor, answerDone)
			holder := startSessionStandIn(t, rig.url, other, answerDone)
			rig.register(t, successor, nil)
			rig.register(t, other, nil)
			sourceRuleClaim(t, rig.harness, other, marked)
			item := listenerTestEnvelope("notifications.agent.PP."+previous, "marked-mail-"+id.New())
			item.Role = marked
			sourceRuleStore(t, rig.harness.client, item.Topic, item, "")
			handOverMail(t, rig.harness.client, cfg, role, previous, successor)
			if !on {
				requireFrames(t, holder.collect(t, 1, 10*time.Second), item)
				return
			}
			frames := reader.collect(t, 1, 10*time.Second)
			requireFrames(t, frames, item)
			if mark := frames[0].item.Role; mark != "" {
				t.Errorf("the handed message carries the mark %q, want none", mark)
			}
			sourceRuleMarker(t, rig, holder, other)
			if kept := storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(marked)); len(kept) != 0 {
				t.Errorf("the marked role's lane holds %+v, want nothing", kept)
			}
		})
	}
}

func TestSourceRuleUnsetRetainsTopicAndRoleMarkRouting(t *testing.T) {
	t.Parallel()
	rig := sourceRuleRig(t, false)
	const sid, holder, role = "ses_source_unset_reader", "ses_source_unset_holder", "PP.source-unset-other"
	reader := startSessionStandIn(t, rig.url, sid, answerDone)
	recipient := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.register(t, sid, nil)
	rig.register(t, holder, nil)
	sourceRuleClaim(t, rig.harness, holder, role)
	item := listenerTestEnvelope("notifications.role."+role, "unset-core-topic-"+id.New())
	item.Source = "dispatch"
	rig.harness.coreHandler(&natsgo.Msg{Subject: "notifications.role.PP.source-unset-writer", Data: marshalListenerEnvelope(t, item)})
	rig.harness.config.roleForwards.settled(t)
	requireFrames(t, recipient.collect(t, 1, 10*time.Second), item)
	for _, marked := range []bool{false, true} {
		item := listenerTestEnvelope("notifications.agent.PP."+sid, "unset-relay-role-"+id.New())
		if marked {
			item.Role = role
		} else {
			item.Topic = "notifications.role." + role
		}
		sourceRuleStore(t, rig.harness.client, "notifications.agent.PP."+sid, item, "")
		sourceRuleMarker(t, rig, reader, sid)
		if err := drainKeptRole(sourceRuleContext(t), rig.harness.config, role, time.Now); err != nil {
			t.Fatal(err)
		}
		if got := recipient.collect(t, 1, 10*time.Second)[0].item; got.EventID != item.EventID {
			t.Fatalf("received %s, want %s", got.EventID, item.EventID)
		}
	}
	requireSourceRuleCount(t, rig.harness, "forged_source", "dispatch", 0)
	requireSourceRuleCount(t, rig.harness, "topic_mismatch", "agent", 0)
}

func TestSourceRulePrivateRecordsComeFromDispatchAlone(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client := sourceRuleClient(t, url, true)
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond, relay: newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)})
	owner := startSessionStandIn(t, rig.url, privOwner, answerDone)
	other := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	for sid, project := range map[string]string{privOwner: "PRIV", privIntruder: "INFRA"} {
		requireStatus(t, rig.subscribe(t, rig.namedToken(sid, project), sid, contracts.DispatchRecordTopicPrefix+">"), http.StatusOK, "the record interest of "+sid)
	}
	rig.makePrivate(t, "PRIV")
	bustest.CarryPrivateRecords(t, client.JS())
	public := contracts.DispatchRecordSubject("PRIV", "PRIV-1", "plan.recorded")
	private := contracts.PrivateSubject("PRIV", public)
	record := func(source, topic string) contracts.Envelope {
		item := listenerTestEnvelope(topic, "private-record-"+id.New())
		item.Source = source
		item.Payload = payloadJSON(t, issueEvent("PRIV", "plan.recorded", map[string]string{"body": "private"}))
		return item
	}
	var genuine []contracts.Envelope
	for _, topic := range []string{public, private} {
		for _, source := range []string{"github", "dispatch"} {
			stored, copied := record(source, topic), record(source, topic)
			sourceRuleStore(t, client, private, stored, "")
			sourceRuleStore(t, client, contracts.LegacyAgentSubject(privOwner), copied, private)
			if source == "dispatch" {
				genuine = append(genuine, stored, copied)
			}
		}
	}
	update := contracts.PrivateSubject("PRIV", "notifications.dispatch.issue.PRIV.PRIV-1.updated")
	sourceRuleStore(t, client, contracts.LegacyAgentSubject(privOwner), record("dispatch", update), update)
	requireFrames(t, owner.receive(t, len(genuine)), genuine...)
	rig.noneThroughMarker(t, owner, privOwner)
	rig.noneThroughMarker(t, other, privIntruder)
	for source, refused := range map[string]int64{"github": 6, "dispatch": 1} {
		requireSourceRuleCount(t, rig.harness, "forged_source", source, refused)
		if got := sourceRuleCountOn(t, rig.harness, "forged_source", source, "relay"); got != refused {
			t.Errorf("the relays of both sessions refused %d messages under %s, want %d", got, source, refused)
		}
	}
	requireSourceRuleCount(t, rig.harness, "topic_mismatch", "dispatch", 0)
}
