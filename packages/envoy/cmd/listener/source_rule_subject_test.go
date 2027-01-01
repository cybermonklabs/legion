package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	natsgo "github.com/nats-io/nats.go"
)

func TestSourceRuleUsesExactLastJSONFields(t *testing.T) {
	t.Parallel()
	rig := sourceRuleRig(t, true)
	const sid = "ses_source_exact"
	standIn := startSessionStandIn(t, rig.url, sid, answerDone)
	rig.register(t, sid, nil)
	subject := "notifications.agent.PP." + sid
	for _, tail := range []string{`,"Source":"agent"}`, `,"source":"agent","source":"dispatch"}`, `,"sour\u0063e":"dispatch"}`} {
		item := listenerTestEnvelope(subject, "exact-source-"+id.New())
		item.Source = "dispatch"
		data := strings.TrimSuffix(string(marshalListenerEnvelope(t, item)), "}") + tail
		if _, err := rig.harness.client.JS().Publish(subject, []byte(data), natsgo.Context(sourceRuleContext(t))); err != nil {
			t.Fatal(err)
		}
	}
	sourceRuleMarker(t, rig, standIn, sid)
	requireSourceRuleCount(t, rig.harness, "forged_source", "dispatch", 3)
	for _, tail := range []string{
		`,"Source":"dispatch"}`,
		`,"Topic":"notifications.role.PP.other"}`,
		`,"topic":"notifications.role.PP.other"}`,
		`,"top\u0069c":"notifications.role.PP.other"}`,
	} {
		item := listenerTestEnvelope(subject, "exact-destination-"+id.New())
		data := strings.TrimSuffix(string(marshalListenerEnvelope(t, item)), "}") + tail
		if _, err := rig.harness.client.JS().Publish(subject, []byte(data), natsgo.Context(sourceRuleContext(t))); err != nil {
			t.Fatal(err)
		}
	}
	for _, change := range [][2]string{
		{`"source":"agent"`, `"sourc\u0065":"dispatch"`},
		{`"topic":"` + subject + `"`, `"top\u0069c":"notifications.role.PP.other"`},
	} {
		plain := string(marshalListenerEnvelope(t, listenerTestEnvelope(subject, "escaped-only-"+id.New())))
		data := strings.Replace(plain, change[0], change[1], 1)
		if data == plain {
			t.Fatalf("the envelope holds no %s", change[0])
		}
		if _, err := rig.harness.client.JS().Publish(subject, []byte(data), natsgo.Context(sourceRuleContext(t))); err != nil {
			t.Fatal(err)
		}
	}
	sourceRuleMarker(t, rig, standIn, sid)
	requireSourceRuleCount(t, rig.harness, "forged_source", "dispatch", 4)
	requireSourceRuleCount(t, rig.harness, "forged_source", "agent", 1)
	requireSourceRuleCount(t, rig.harness, "topic_mismatch", "agent", 4)
}

func TestSourceRuleTakesARoleOnlyFromItsStoredSubject(t *testing.T) {
	t.Parallel()
	rig := sourceRuleRig(t, true)
	const sid, role = "ses_source_role_subject", "PP.source-role-subject"
	const follower, lane = "ses_source_role_follower", "notifications.legion.PP.controller"
	standIn := startSessionStandIn(t, rig.url, sid, answerDone)
	reader := startSessionStandIn(t, rig.url, follower, answerDone)
	rig.register(t, sid, nil)
	sourceRuleClaim(t, rig.harness, follower, contracts.ControllerRoleToken("PP"))
	rig.register(t, follower, map[string]any{"topics": []string{lane}})
	sourceRuleClaim(t, rig.harness, sid, role)
	marked := listenerTestEnvelope(lane, "lane-marked-"+id.New())
	marked.Role = role
	sourceRuleStore(t, rig.harness.client, lane, marked, "")
	requireFrames(t, reader.collect(t, 1, 10*time.Second), marked)
	named := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "wake-named-"+id.New())
	named.Source = "envoy"
	report := bus.SessionMessage{Subject: contracts.LegionWakeSubject("PP"), Data: marshalListenerEnvelope(t, named),
		StreamSeq: 1, StoredAt: time.Now(), Delivered: 1, SessionAcker: &countingAcker{}}
	if verdict, taken := judgeRelayedFrame(t, rig.relays, follower, report); verdict.source != nil || taken.handled {
		t.Errorf("a wake report that names a held role was judged %+v and taken %+v, want it left on its own subject", verdict, taken)
	}
	if kept := storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)); len(kept) != 0 {
		t.Errorf("the lane of the role that a notice marks and a wake report names holds %+v, want nothing", kept)
	}
	item := listenerTestEnvelope("notifications.role."+role, "role-stored-"+id.New())
	refused := item
	refused.EventID, refused.Role = "role-marked-"+id.New(), "PP.some-other-mark"
	rig.harness.coreHandler(&natsgo.Msg{Subject: refused.Topic, Data: marshalListenerEnvelope(t, refused)})
	rig.harness.coreHandler(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
	rig.harness.config.roleForwards.settled(t)
	frames := standIn.collect(t, 1, 10*time.Second)
	if frames[0].item.EventID != item.EventID {
		t.Fatalf("received %s, want %s", frames[0].item.EventID, item.EventID)
	}
	forged := listenerTestEnvelope(item.Topic, "role-forged-"+id.New())
	forged.Source = "github"
	rig.harness.coreHandler(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, forged)})
	rig.harness.config.roleForwards.settled(t)
	sourceRuleMarker(t, rig, standIn, sid)
	if got := sourceRuleCountOn(t, rig.harness, "forged_source", "github", "lane"); got != 1 {
		t.Errorf("the role lane counted %d refusals, want 1", got)
	}
}

func TestSourceRuleSubagentMailStillReachesItsParent(t *testing.T) {
	t.Parallel()
	rig := sourceRuleRig(t, true)
	const sid, alias = "ses_v", "notifications.agent.subagent~c2VzX3Y~child"
	standIn := startSessionStandIn(t, rig.url, sid, answerDone)
	rig.register(t, sid, map[string]any{"topics": []string{alias}})
	item := listenerTestEnvelope(alias, "child-mail-"+id.New())
	sourceRuleStore(t, rig.harness.client, alias, item, "")
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), item)
	sourceRuleMarker(t, rig, standIn, sid)
}

func TestSourceRuleDurableAcknowledgesBeforeAnyStoppedAgentEffect(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			t.Parallel()
			const target = "ses_source_durable"
			harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), on))
			cfg := callerKeyDurableConfig(t, harness, target)
			if _, err := harness.registry.Upsert(store.Interest{SessionID: target, MachineID: cfg.machineID, Dir: "/work/source-durable"}, nil); err != nil {
				t.Fatal(err)
			}
			if err := harness.sessions.Put(target, session.SessionEntry{MachineID: cfg.machineID}); err != nil {
				t.Fatal(err)
			}
			if err := harness.sessions.Delete(sourceRuleContext(t), target); err != nil {
				t.Fatal(err)
			}
			wakes := agentWakeProbe(t, harness)
			item := listenerTestEnvelope("notifications.agent.PP."+target, "durable-source-"+id.New())
			item.Source = "dispatch"
			acks := watchHarnessAcks(t)
			run := startStoredDeliveryThrough(t, harness, jetStreamDeliveryHandler(cfg), target, item.Topic, item, natsgo.Header{})
			delivered := uint64(1)
			if !on {
				callerKeyAwaitHandoffs(t, harness.client, target, 1)
				delivered = 2
			}
			if answer := acks.answer(t, run.consumer, run.seq, delivered); !answer.acknowledged() {
				t.Fatalf("durable answered %s, want ack", answer)
			}
			count, _ := handoffs(t, harness.client, target)
			want := uint64(1)
			if on {
				want = 0
			}
			if count != want {
				t.Errorf("rule %t: %d daemon handoffs, want %d", on, count, want)
			}
			if on {
				requireNoWake(t, newTestWakeReporter(t, harness.client), wakes, wakeKindAgent, target)
				requireSourceRuleCount(t, harness, "forged_source", "dispatch", 1)
				streamID, err := harness.client.StreamID(sourceRuleContext(t))
				if err != nil {
					t.Fatal(err)
				}
				named := map[string]any{"event_id": item.EventID, "path": "durable", "publication_id": native.PositionPublicationID(streamID, run.seq).Text}
				if lines := linesIn(harness.logs.String(), sourceRefusedLine, named); len(lines) != 1 {
					t.Errorf("want one refusal line with %v, got %v", named, lines)
				}
			}
		})
	}
}

func TestSourceRuleDurableCountsNoneOfTheListenersOwnReports(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), true))
	client, logger := harness.client, harness.config.logger
	const target, role, project = "ses_source_reported", "INFRA.source-reported", "infra"
	consumer := "listener-source-reports-" + id.New()
	subscription, err := startListenerSubscription(t.Context(), client, consumer, harness.handler, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	keeper := newTestReportKeeper(t, clock.Real())
	startListenerReadyReports(t.Context(), newWakeReporter(keeper, client), logger, time.Hour)
	testwait.Until(t, "the listener's ready report to be stored", func() (uint64, bool) {
		held := storedForwards(t, client, bus.LegionWakeTopic)
		return held, held == 1
	})
	for _, report := range []wakeReport{{Kind: wakeKindAgent, Session: target}, {Kind: wakeKindRole, Role: role}} {
		publishWakeReport(keeper, client, logger, report, freshWakeID(), wakeProject{token: project})
	}
	callerKeyCount(t, client, bus.LegionWakeTopic, 3)
	callerKeyCount(t, client, contracts.LegionWakeSubject(project), 2)
	for _, topic := range []string{contracts.LegacyAgentSubject(target), "notifications.team.source-reported"} {
		if err := publishTestException(client, listenerTestEnvelope(topic, "source-exception-"+id.New()), "delivery_failed", ""); err != nil {
			t.Fatal(err)
		}
		callerKeyCount(t, client, bus.ExceptionTopicPrefix+topic, 1)
	}
	bustest.CarryPrivateRecords(t, client.JS())
	private := contracts.PrivateSubject("INFRA", contracts.DispatchRecordSubject("INFRA", "INFRA-1", "plan.recorded"))
	for _, lane := range []string{bus.KeptRoleSubject(role), bus.KeptDaemonSubject(project, "source-reported"), bus.SessionResumeSubjectPrefix + target, private} {
		forged := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "source-own-lane-"+id.New())
		forged.Source = "github"
		sourceRuleStore(t, client, lane, forged, "")
	}
	notice := contracts.LegionNoticeTopicPrefix + project + contracts.ControllerNoticeSuffix
	forged := listenerTestEnvelope(notice, "source-controller-"+id.New())
	forged.Source = "github"
	last := sourceRuleStore(t, client, notice, forged, "")
	testwait.Until(t, "the durable to acknowledge every stored message", func() (uint64, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatal(err)
		}
		return info.AckFloor.Stream, info.AckFloor.Stream >= last
	})
	requireSourceRuleCount(t, harness, "forged_source", "envoy", 0)
	requireSourceRuleCount(t, harness, "forged_source", "github", 1)
}

func TestSourceRulePublisherAndOwnedLaneTopicsRemainIntentional(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), true))
	for _, subject := range []string{"notifications.dispatch.issue.PP.PP-1.changed", "notifications.github.owner.repo.pr.1.opened", "notifications.ci.owner.repo.workflow_job", "notifications.slack.channel.message", "notifications.whatsapp.chat.message", "notifications.ghostwispr.meeting.message", "notifications.envoy.kept.role.PP.writer", "notifications.envoy.takeover.role.PP.writer.old.new", "notifications.envoy.resume.old", "notifications.agent.ses_old"} {
		item := listenerTestEnvelope("notifications.role.PP.writer", "intentional-"+id.New())
		if refused := sourceDeliveryRefused(harness.config, deliveryMessage{subject: subject, mode: coreDelivery, msg: &natsgo.Msg{Data: marshalListenerEnvelope(t, item)}}); refused {
			t.Errorf("compared an intentional topic difference on %s", subject)
		}
	}
}
