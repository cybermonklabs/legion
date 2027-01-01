package main

import (
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
)

func TestAnOriginIsSlacksByItsSubjectAlone(t *testing.T) {
	t.Parallel()
	own := contracts.LegacyAgentSubject("ses_reader")
	frame := checkedStoredFrame(t, own, []byte(`{"source":"agent","topic":"`+own+`","payload":"a text"}`))
	for _, row := range []struct{ origin, family string }{
		{"notifications.slack.T1.C1.message", "slack"},
		{"notifications.slack.dm", "slack"},
		{"notifications.slack.", "other"},
		{"notifications.slackish.T1", "other"},
		{"notifications.github.acme.private.push", "other"},
		{"", "other"},
	} {
		if family := string(visible.CopyOf(frame, row.origin).OriginFamily()); family != row.family {
			t.Errorf("Slack origin rule: the origin %q is of the family %q, want %q", row.origin, family, row.family)
		}
	}
}

func TestSlackWaitsForAReadablePrivateList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		known bool
		age   time.Duration
		want  frameAction
	}{
		{"unreadable", false, 0, frameGiveBack},
		{"older_than_60_seconds", true, 61 * time.Second, frameGiveBack},
		{"current", true, 0, framePass},
	} {
		t.Run(row.name, func(t *testing.T) {
			list := newPrivateProjects(nil, nil)
			now := time.Unix(1_800_000_000, 0)
			list.now = func() time.Time { return now }
			list.view.Store(&privateProjectsView{known: row.known, readAt: now.Add(-row.age), projects: []string{"PRIV"}})
			const subject = "notifications.slack.G01234567.message"
			data := []byte(`{"source":"slack","topic":"notifications.slack.G01234567.message","payload":"private channel text"}`)
			scope := messageScope("ses_reader", bus.SessionMessage{Subject: subject, Data: data})
			if projects, err := scope.copied.ProjectFacts(visible.Reader{Session: "ses_reader"}); err != nil || len(projects) != 0 {
				t.Fatalf("Slack fixture names projects %v, %v; want no independently permitted project", projects, err)
			}
			got := privateFrameVerdict(sessionScope{known: true, projects: []string{"INFRA"}}.mail(), list.visibilityList(), scope)
			if got.action != row.want || got.reason != "" {
				t.Fatalf("Slack with %s private list: action %d, reason %q; want action %d without a refusal", row.name, got.action, got.reason, row.want)
			}
		})
	}
}

func TestSlackWaitsForASyncedListWhileThePrivateProjectsBucketIsMissingOrUnsynced(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{noBucket: true})
	const sessionID, channel = "ses_slack_absent_reader", "notifications.slack.T01234567.C01234567.message"
	own := contracts.LegacyAgentSubject(sessionID)
	relays := &sessionRelays{sessions: rig.deps.sessions, private: rig.private}
	slack := bus.SessionMessage{Subject: channel, Data: []byte(`{"source":"slack","topic":"` + channel + `","payload":"private channel text"}`)}
	event := bus.SessionMessage{Subject: own, Data: dispatchComment(t, "PRIV", "PRIV's comment", own, "")}
	judge := func(over string, slackWant frameAction) {
		t.Helper()
		if absent := rig.private.absent(); absent != map[frameAction]int64{frameGiveBack: 1}[slackWant] {
			t.Fatalf("UNKNOWN: envoy_private_projects_absent reads %d over %s, so the row is not the state it names", absent, over)
		}
		if got := relays.privateWithholds(sessionID, slack); got.action != slackWant {
			t.Fatalf("Slack over %s: action %d, want %d", over, got.action, slackWant)
		}
		if got := relays.privateWithholds(sessionID, event); got.action != framePass {
			t.Errorf("a comment of PRIV, which no list names private, over %s: action %d, want it passed", over, got.action)
		}
	}
	rig.private.refresh(t.Context())
	requireStatus(t, rig.subscribe(t, rig.namedToken(sessionID, "INFRA"), sessionID, infraEvent), http.StatusOK, "the registration of "+sessionID)
	judge("a missing bucket", frameGiveBack)
	bucket := createUnsyncedBucket(t, rig.harness.client.JS())
	rig.private.refresh(t.Context())
	judge("a bucket with no synced key", frameGiveBack)
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-29T00:00:00Z")); err != nil {
		t.Fatalf("put %s's completion marker: %v", bus.PrivateProjectsBucket, err)
	}
	rig.read(t)
	judge("a synced list (control)", framePass)
}

func TestARecordedSlackFrameWaitsForThePrivateListAsItsDeliveryDoes(t *testing.T) {
	t.Parallel()
	const subject = "notifications.slack.T01234567.C01234567.message"
	rules := newRulesBothWays(t, "ses_slack_record")
	const tokenless = "ses_slack_tokenless"
	if err := rules.sessions.Put(tokenless, session.SessionEntry{MachineID: "test-machine", CredentialAt: time.Now().UnixMilli()}); err != nil {
		t.Fatalf("register %s: %v", tokenless, err)
	}
	frame := checkedStoredFrame(t, subject, []byte(`{"source":"slack","topic":"`+subject+`","payload":"private channel text"}`))
	for _, row := range []struct {
		name string
		list *privateProjects
		want frameAction
	}{
		{"unread_list", newPrivateProjects(nil, logging.New("test")), frameGiveBack},
		{"synced_list", listedCopy("PUB"), framePass},
	} {
		t.Run(row.name, func(t *testing.T) {
			relays := &sessionRelays{sessions: rules.sessions, private: row.list}
			if handedOff := row.list.handOffVerdict(checkedCopyScope("", subject, frame)); handedOff.action != row.want {
				t.Errorf("Slack to a Legion daemon with the %s: its hand-off is judged %d, want %d", row.name, handedOff.action, row.want)
			}
			for _, sessionID := range []string{rules.sessionID, tokenless} {
				delivered := relays.privateCheckedWithholds(sessionID, subject, frame)
				recorded := relays.expiryVerdict(sessionID, relays.expiryCheckedAccessFacts(sessionID, subject, frame))
				if delivered.action != row.want || recorded.action != row.want {
					t.Fatalf("Slack to %s with the %s: its delivery is judged %d and its record %d, want both %d", sessionID, row.name, delivered.action, recorded.action, row.want)
				}
			}
		})
	}
}

func TestAFollowedWakeForSlackNeedsNoPrivateList(t *testing.T) {
	t.Parallel()
	const channel = "notifications.slack.T01234567.C01234567.message"
	for _, row := range []struct {
		name  string
		state func(*privateProjects)
	}{
		{"unread_list", func(*privateProjects) {}},
		{"absent_bucket", func(list *privateProjects) { list.recordAbsent(errPrivateProjectsUnsynced, list.now()) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			list := unreadPrivateList(harness)
			row.state(list)
			rig := startFollowedWakeRig(t, harness, stoppedMemberAndOutsider(t, harness), list)
			acks := watchHarnessAcks(t)
			item := listenerTestEnvelope(channel, "slack-wakes-without-a-list")
			run := startEnvelopeDeliveryThrough(t, harness, rig.handler, wakeOutsider, item)
			if answer := acks.answer(t, run.consumer, run.seq, 1); !answer.acknowledged() {
				t.Fatalf("Slack wake with the %s: the handler sent %s at the first delivery, want an acknowledgement", row.name, answer)
			}
			rig.requireWoken(t, channel, wakeMember, wakeOutsider)
			relays := &sessionRelays{sessions: harness.sessions, private: list}
			message := bus.SessionMessage{Subject: channel, Data: marshalListenerEnvelope(t, item)}
			for _, sessionID := range []string{wakeMember, wakeOutsider} {
				if got := relays.privateWithholds(sessionID, message); got.action != frameGiveBack {
					t.Errorf("the relay of %s judged the Slack message with the %s: action %d, want it given back", sessionID, row.name, got.action)
				}
			}
		})
	}
}

func TestRoleForwardUsesTheStoredClaim(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role, holder = "legion-infra-infra-8633-reviewer", "ses_holder"
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	const forged, noHolder = "forged", "no_holder"
	for _, row := range []struct {
		name, subject, topic, refused string
	}{
		{"same", "notifications.role.INFRA." + role, "notifications.role.INFRA." + role, ""},
		{"old_topic", "notifications.role.INFRA." + role, "notifications.role." + role, ""},
		{"old_subject", "notifications.role." + role, "notifications.role.INFRA." + role, ""},
		{"other_role", "notifications.role.INFRA.other", "notifications.role." + role, forged},
		{"free_role_under_a_project", "notifications.role.INFRA.reviewer", "notifications.role.reviewer", forged},
		{"agent_topic", "notifications.role.INFRA." + role, "notifications.agent.ses_holder", forged},
		{"team_subject", "notifications.team.alerts", "notifications.role." + role, forged},
		{"wrong_project", "notifications.role.PRIV." + role, "notifications.role." + role, noHolder},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := listenerTestEnvelope(row.topic, "stored-role-"+row.name)
			item.SourceSession = "ses_sender"
			before, _ := bodySeriesValue(metricsBody(t, harness), `test_messages_delivered{delivery_status="skipped"}`)
			coreNATSDeliveryHandler(harness.config)(&natsgo.Msg{Subject: row.subject, Data: marshalListenerEnvelope(t, item)})
			harness.config.roleForwards.settled(t)
			forwarded := copiesOf(storedEnvelopes(t, harness.client, contracts.LegacyAgentSubject(holder)), item.EventID)
			if want := map[string]int{"": 1}[row.refused]; forwarded != want {
				t.Fatalf("stored claim %s with topic %s: forwarded to %s %d times, want %d", row.subject, row.topic, holder, forwarded, want)
			}
			if row.refused == "" {
				return
			}
			lines := linesIn(harness.logs.String(), forgedTopicRefusedLine, map[string]any{
				"event_id": item.EventID, "subject": row.subject, "reason": copyrules.ForgedTopic,
			})
			after, _ := bodySeriesValue(metricsBody(t, harness), `test_messages_delivered{delivery_status="skipped"}`)
			if want := map[string]int{forged: 1}[row.refused]; len(lines) != want || after-max(before, 0) != 1 {
				t.Fatalf("%s stored claim: logged %d forged refusals, skipped %g; want %d and one", row.refused, len(lines), after-max(before, 0), want)
			}
		})
	}
}

func TestTheDurablePathRefusesAnAgentSubjectMessageThatNamesARole(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const holder, target, role = "ses_named_durable_holder", "ses_named_durable_target", "named-durable"
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	cfg := wireTestRoleForwarder(t, harness.config)
	skipped := func() float64 {
		count, _ := bodySeriesValue(metricsBody(t, harness), `test_messages_delivered{delivery_status="skipped"}`)
		return max(count, 0)
	}
	deliver := func(subject string, item contracts.Envelope) float64 {
		t.Helper()
		before := skipped()
		jetStreamDeliveryHandler(cfg)(t.Context(), &natsgo.Msg{Subject: subject, Data: marshalListenerEnvelope(t, item)})
		cfg.roleForwards.settled(t)
		return skipped() - before
	}
	own := contracts.AgentSubject("INFRA", target)
	byTopic := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "named-durable-topic-"+id.New())
	byMark := listenerTestEnvelope(own, "named-durable-mark-"+id.New())
	byMark.Role = role
	for _, forged := range []contracts.Envelope{byTopic, byMark} {
		counted := deliver(own, forged)
		if lines := linesIn(harness.logs.String(), forgedTopicRefusedLine, map[string]any{"event_id": forged.EventID, "subject": own, "reason": copyrules.ForgedTopic}); len(lines) != 1 || counted != 1 {
			t.Fatalf("the durable path logged %v and counted %g skipped for the message on %s with topic %s and role mark %q, want one refusal, counted once", lines, counted, own, forged.Topic, forged.Role)
		}
	}
	genuine := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "named-durable-genuine-"+id.New())
	deliver(contracts.RoleTopicPrefix+"_."+role, genuine)
	var forwarded []string
	for _, stored := range storedEnvelopes(t, harness.client, contracts.LegacyAgentSubject(holder)) {
		forwarded = append(forwarded, stored.item.EventID)
	}
	if want := []string{genuine.EventID}; !slices.Equal(forwarded, want) {
		t.Errorf("the role's holder %s holds %v, want only the message its role's subject named, %v", holder, forwarded, want)
	}
	assertNothingKept(t, harness.client, role)
}

func TestTheRelayTakesNoRoleFromAnAgentSubjectsEnvelope(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	ctx, cfg := testwait.Context(t), harness.config
	const reader, role = "ses_named_relay_reader", "named-relay"
	relays := &sessionRelays{cfg: cfg, logger: cfg.logger, term: endlessTerm()}
	own := contracts.AgentSubject("INFRA", reader)
	judge := func(subject string, item contracts.Envelope, seq uint64) (frameVerdict, roleFrameResult) {
		t.Helper()
		msg := bus.SessionMessage{Subject: subject, Data: marshalListenerEnvelope(t, item),
			StreamSeq: seq, Delivered: 1, StoredAt: time.Now(), SessionAcker: &failingAcker{}}
		frame, _ := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
		return relays.judgeCheckedFrame(ctx, reader, "stream-1", msg, frame, framePasses(), nil)
	}
	byTopic := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "named-relay-topic-"+id.New())
	byMark := listenerTestEnvelope(own, "named-relay-mark-"+id.New())
	byMark.Role = role
	for i, forged := range []contracts.Envelope{byTopic, byMark} {
		if verdict, taken := judge(own, forged, uint64(i+1)); taken.handled || verdict.action != frameDrop || verdict.reason != copyrules.ForgedTopic {
			t.Fatalf("the relay judged the frame on %s with topic %s and role mark %q {action %d, reason %q} and handled it %t; want it dropped as %s and copied nowhere",
				own, forged.Topic, forged.Role, verdict.action, verdict.reason, taken.handled, copyrules.ForgedTopic)
		}
	}
	direct := listenerTestEnvelope(contracts.LegacyAgentSubject(reader), contracts.AgentSendDedupeKey(reader, id.New()))
	if verdict, taken := judge(own, direct, 3); taken.handled || verdict.action != framePass {
		t.Errorf("the relay judged a message on %s whose topic is the session's three-token subject {action %d, reason %q} and handled it %t; want it passed to the session",
			own, verdict.action, verdict.reason, taken.handled)
	}
	forward := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "named-relay-forward-"+id.New())
	if _, taken := judge(contracts.LegacyAgentSubject(reader), forward, 4); !taken.handled {
		t.Errorf("the relay did not copy a role forward on %s's three-token subject away though %s does not hold %s", reader, reader, role)
	}
	kept := storedEnvelopes(t, harness.client, bus.KeptRoleSubject(role))
	if copiesOf(kept, forward.EventID) != 1 || copiesOf(kept, byTopic.EventID) != 0 || copiesOf(kept, byMark.EventID) != 0 {
		t.Errorf("role %s's kept lane holds %d copies of the forward, %d of the message whose topic names it and %d of the one whose mark does; want 1, 0 and 0",
			role, copiesOf(kept, forward.EventID), copiesOf(kept, byTopic.EventID), copiesOf(kept, byMark.EventID))
	}
}

func TestATakeoverOrHandoverPassTakesNoRoleFromAnAgentSubjectsEnvelope(t *testing.T) {
	t.Parallel()
	for _, handover := range []bool{false, true} {
		t.Run(map[bool]string{false: "takeover", true: "handover"}[handover], func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg := harness.config
			cfg.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
			const previous, next, role = "ses_named_pass_previous", "ses_named_pass_next", "named-pass"
			claimRoleWith(t, harness, next, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
			store := func(subject string, item contracts.Envelope) contracts.Envelope {
				t.Helper()
				if _, err := harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
					t.Fatalf("store a message on %s: %v", subject, err)
				}
				return item
			}
			own := contracts.AgentSubject("INFRA", previous)
			byTopic := store(own, listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.AgentSendDedupeKey(previous, id.New())))
			marked := listenerTestEnvelope(own, contracts.AgentSendDedupeKey(previous, id.New()))
			marked.Role = role
			byMark := store(own, marked)
			unreadable := []byte(`{"topic":"` + own + `","role":7,"event_id":"unreadable-pass","dedupe_key":"unreadable-pass","source":"agent"}`)
			if _, err := harness.client.JS().Publish(own, unreadable); err != nil {
				t.Fatal(err)
			}
			direct := store(own, listenerTestEnvelope(contracts.LegacyAgentSubject(previous), contracts.AgentSendDedupeKey(previous, id.New())))
			forward := store(contracts.LegacyAgentSubject(previous), listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.AgentSendDedupeKey(previous, id.New())))
			if handover {
				handOverMail(t, harness.client, cfg, role, previous, next)
			} else {
				record := bus.TakeoverSubject(role, previous, id.New())
				if err := harness.client.WriteTakeoverRecord(testwait.Context(t), record, bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}); err != nil {
					t.Fatalf("write the takeover record: %v", err)
				}
				runPassOfRecord(t, harness.client, cfg, role, record)
			}
			kept := storedEnvelopes(t, harness.client, bus.KeptRoleSubject(role))
			handed := storedEnvelopes(t, harness.client, contracts.LegacyAgentSubject(next))
			for _, forged := range []contracts.Envelope{byTopic, byMark} {
				if copiesOf(kept, forged.EventID) != 0 || copiesOf(handed, forged.EventID) != 0 {
					t.Fatalf("the pass copied the message on %s with topic %s and role mark %q to the kept lane %d times and to %s %d times, want neither",
						own, forged.Topic, forged.Role, copiesOf(kept, forged.EventID), next, copiesOf(handed, forged.EventID))
				}
				if lines := linesIn(harness.logs.String(), forgedTopicRefusedLine, map[string]any{"event_id": forged.EventID, "subject": own, "reason": copyrules.ForgedTopic}); len(lines) != 1 {
					t.Errorf("the pass logged %v for the message on %s with topic %s and role mark %q, want one refusal", lines, own, forged.Topic, forged.Role)
				}
			}
			if copies := copiesOf(kept, forward.EventID); copies != 1 {
				t.Errorf("the pass kept %d copies of the role forward on %s's three-token subject, want one", copies, previous)
			}
			if copies := copiesOf(handed, direct.EventID); handover && copies != 1 || !handover && copies != 0 {
				t.Errorf("the pass handed %s %d copies of the direct message on %s, want %d", next, copies, own, map[bool]int{true: 1}[handover])
			}
			if lines := linesIn(harness.logs.String(), forgedTopicRefusedLine, map[string]any{"event_id": "unreadable-pass", "subject": own, "reason": copyrules.ForgedTopic}); len(lines) != 1 {
				t.Errorf("the pass logged %v for the unreadable role, want one forged_topic refusal", lines)
			}
		})
	}
}
