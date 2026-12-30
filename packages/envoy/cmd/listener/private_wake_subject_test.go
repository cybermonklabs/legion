package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	vaultedKey   = "VAULTED"
	vaultedToken = "vaulted"
	vaultedEvent = "notifications.dispatch.issue.VAULTED.VAULTED-7.comment.created"
	vaultedWake  = "private.VAULTED.notifications.legion.wake"
	sealedKey    = "SEALED"
	sealedWake   = "private.SEALED.notifications.legion.wake"
	openEvent    = "notifications.team.open-event"
)

type privateWakeRig struct {
	*wakeCopiesRig
	list *privateProjects
}

func newPrivateWakeRig(t *testing.T, projects ...string) *privateWakeRig {
	t.Helper()
	rig := &privateWakeRig{wakeCopiesRig: newWakeCopiesRig(t), list: listedCopy(projects...)}
	rig.list.stale = time.Hour
	held := rig.deps.delivery.wakeStore
	held.private, held.sessions, held.known = rig.list, rig.harness.sessions, rig.known
	rig.deps.delivery.wakeStore, rig.deps.wakes.store = held, held
	return rig
}

func newUnlistedWakeRig(t *testing.T) *privateWakeRig {
	t.Helper()
	rig := newPrivateWakeRig(t)
	rig.list.view.Store(nil)
	return rig
}

func (rig *privateWakeRig) handStored(t *testing.T, topic string) uint64 {
	t.Helper()
	stored := rig.store(t, listenerTestEnvelope(topic, "event-on-"+topic))
	handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), stored)
	return stored
}

func everyWakeOf(t *testing.T, client *bus.Client, kind, name string) map[string][]wakeCopy {
	t.Helper()
	copies := storedWakeCopies(t, client, kind, name)
	messages, err := readStored(testwait.Context(t), client, contracts.PrivatePrefix+">")
	if err != nil {
		t.Fatalf("read what the stream holds under %s>: %v", contracts.PrivatePrefix, err)
	}
	for _, message := range messages {
		if !bus.IsLegionWakeSubject(message.Subject) {
			continue
		}
		wake := wakeCopy{seq: message.Sequence, subject: message.Subject, msgID: message.MsgID, data: message.Data}
		if err := json.Unmarshal(message.Data, &wake.item); err != nil {
			t.Fatalf("decode the wake at %d on %s: %v", message.Sequence, message.Subject, err)
		}
		if err := json.Unmarshal([]byte(wake.item.Payload), &wake.report); err != nil {
			t.Fatalf("decode the payload of the wake at %d on %s: %v", message.Sequence, message.Subject, err)
		}
		if wakeNamed(wake.report, kind, name) {
			copies[wake.subject] = append(copies[wake.subject], wake)
		}
	}
	return copies
}

func requireWakesOn(t *testing.T, what string, copies map[string][]wakeCopy, subjects ...string) {
	t.Helper()
	got, want := map[string]int{}, map[string]int{}
	for subject, held := range copies {
		got[subject] = len(held)
	}
	for _, subject := range subjects {
		want[subject] = 1
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s: the stream holds the wakes %v, want one on each of %v and no other", what, copies, subjects)
	}
}

func unsentWakesOf(t *testing.T, harness listenerDeliveryHarness, reason string) int64 {
	t.Helper()
	return counterValue(t, metricsBody(t, harness), privateWakesUnsentMetric+`{reason="`+reason+`"}`)
}

func requireUnsentWakes(t *testing.T, harness listenerDeliveryHarness, want map[string]int64) {
	t.Helper()
	for _, reason := range []string{unsentListUnread, unsentSessionUnread, unsentProjectsDiffer, unsentHostListener, unsentGivenUp} {
		if got := unsentWakesOf(t, harness, reason); got != want[reason] {
			t.Errorf("%s{reason=%q} = %d, want %d", privateWakesUnsentMetric, reason, got, want[reason])
		}
	}
}

func requireNoPublicTrace(t *testing.T, client *bus.Client, after uint64, words ...string) {
	t.Helper()
	messages, err := readStoredFrom(testwait.Context(t), client, ">", after+1)
	if err != nil {
		t.Fatalf("read what the stream holds after %d: %v", after, err)
	}
	for _, message := range messages {
		if strings.HasPrefix(message.Subject, contracts.PrivatePrefix) {
			continue
		}
		text := strings.ToLower(strings.Join([]string{message.Subject, message.MsgID, string(message.HeaderBlock), string(message.Data)}, "\n"))
		for _, word := range words {
			if strings.Contains(text, strings.ToLower(word)) {
				t.Errorf("the public message at %d on %s names %s: %s", message.Sequence, message.Subject, word, text)
			}
		}
	}
}

func TestTheRuleOfPrivateProjectsNamesTheSubjectsOfAWake(t *testing.T) {
	t.Parallel()
	listed := privateAnswer{projects: []string{vaultedKey, sealedKey}, readable: true}
	none := privateAnswer{readable: true}
	inVaulted := wakeEvent{projects: []string{vaultedKey}}
	lane := wakeEvent{projects: []string{vaultedKey}, lane: true}
	of := func(owner string, projects ...string) wakeSession {
		read := wakeSession{owner: owner}
		if len(projects) > 0 {
			read.scopes = []sessionScope{{projects: projects, known: true}}
		}
		return read
	}
	shared := []string{bus.LegionWakeTopic}
	withProject := []string{bus.LegionWakeTopic, wakeRowProjectSubject}
	for _, row := range []struct {
		name     string
		project  wakeProject
		list     privateAnswer
		host     bool
		subjects []string
		reason   string
		waits    bool
	}{
		{name: "the list is unread", project: wakeProject{token: "acme", session: of("ACME")}, reason: unsentListUnread, waits: true},
		{name: "the list is unread, on a private lane", project: wakeProject{event: lane}, reason: unsentListUnread, waits: true},
		{name: "a private lane, a session that nothing names", project: wakeProject{event: lane}, list: listed, subjects: []string{vaultedWake}},
		{name: "a private lane before the list names the project", project: wakeProject{event: lane}, list: none, subjects: []string{vaultedWake}},
		{name: "a private lane, another project's agent", project: wakeProject{token: "acme", event: lane, session: of("ACME")}, list: listed, subjects: []string{vaultedWake}},
		{name: "a private lane, two records that differ", project: wakeProject{token: "acme", event: lane, session: of("ACME", vaultedKey)}, list: listed, reason: unsentProjectsDiffer},
		{name: "a public subject that names a private project", project: wakeProject{token: "acme", event: inVaulted, session: of("ACME")}, list: listed, subjects: []string{vaultedWake}},
		{name: "a public subject that names a public project", project: wakeProject{token: "acme", event: wakeEvent{projects: []string{"INFRA"}}, session: of("ACME")}, list: listed, subjects: withProject},
		{name: "a public event, a private project's agent", project: wakeProject{token: vaultedToken, session: of(vaultedKey)}, list: listed, subjects: []string{vaultedWake}},
		{name: "a public event, a record alone", project: wakeProject{session: of("", vaultedKey)}, list: listed, subjects: []string{vaultedWake}},
		{name: "a public event, a record of two private projects", project: wakeProject{session: of("", vaultedKey, "INFRA", sealedKey)}, list: listed, subjects: []string{vaultedWake, sealedWake}},
		{name: "a public event, a public entry and a private record", project: wakeProject{token: "acme", session: of("ACME", vaultedKey)}, list: listed, subjects: []string{vaultedWake}},
		{name: "a public event, a public entry that the record names too", project: wakeProject{token: "acme", session: of("ACME", "ACME", vaultedKey)}, list: listed, subjects: withProject},
		{name: "a public event, a session that nothing names", project: wakeProject{}, list: listed, subjects: shared},
		{name: "a public event, an unread entry", project: wakeProject{session: wakeSession{unread: true}}, list: listed, reason: unsentSessionUnread, waits: true},
		{name: "a public event, an unread entry, no private project", project: wakeProject{session: wakeSession{unread: true}}, list: none, subjects: shared},
		{name: "a host's listener, a private project's wake", project: wakeProject{event: inVaulted}, list: listed, host: true, reason: unsentHostListener},
		{name: "a host's listener, a public wake", project: wakeProject{token: "acme", session: of("ACME")}, list: listed, host: true, subjects: shared},
	} {
		subjects, unsent := wakeSubjects(row.project, row.list, row.host)
		reason, waits := "", false
		if unsent != nil {
			reason, waits = unsent.reason, unsent.waits
		}
		if !slices.Equal(subjects, row.subjects) || reason != row.reason || waits != row.waits {
			t.Errorf("%s: subjects %v, reason %q, held %t; want %v, %q, %t", row.name, subjects, reason, waits, row.subjects, row.reason, row.waits)
		}
	}
}

func TestEverySenderPutsAPrivateProjectsWakeOnItsSubjectAlone(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey)
	for _, producer := range wakeProducers() {
		t.Run(producer.site, func(t *testing.T) {
			raised := producer.raise(t, rig.wakeCopiesRig, vaultedToken)
			copies := everyWakeOf(t, rig.harness.client, raised.kind, raised.name)
			requireWakesOn(t, producer.site, copies, vaultedWake)
			for _, wake := range copies[vaultedWake] {
				if wake.item.Topic != vaultedWake || wake.msgID != bus.ForwardMsgID(wake.item.DedupeKey, vaultedWake) {
					t.Errorf("the wake %v carries another topic or message id than its subject's", wake)
				}
			}
		})
	}
	published := rig.harness.logs.Lines("legion wake report published")
	if !strings.Contains(published, vaultedWake) {
		t.Errorf("no line names the private subject of a stored wake:\n%s", published)
	}
	for line := range strings.Lines(published) {
		if strings.Contains(line, `"role"`) || strings.Contains(line, `"topic"`) || strings.Contains(line, `"dedupe_key"`) {
			t.Errorf("the line of a private wake names its role, topic or dedupe key: %s", line)
		}
	}
	requireUnsentWakes(t, rig.harness, nil)
}

func TestAPublicEventWakesAPrivateProjectsSessionOnThatProjectsSubjectAlone(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey, sealedKey)
	const agent, recorded, ofTwo = "ses_inner_agent", "ses_inner_recorded", "ses_inner_of_two"
	want := map[string][]string{
		agent:               {vaultedWake},
		recorded:            {vaultedWake},
		ofTwo:               {vaultedWake, sealedWake},
		"ses_outside_agent": {bus.LegionWakeTopic, wakeRowProjectSubject},
		"ses_unknown":       {bus.LegionWakeTopic},
	}
	rig.agentOf(t, agent, vaultedToken)
	rig.agentOf(t, "ses_outside_agent", wakeRowProject)
	registerScoped(t, rig.known, "one-project", []string{vaultedKey}, recorded)
	registerScoped(t, rig.known, "two-projects", []string{sealedKey, vaultedKey}, ofTwo)
	for follower := range want {
		putWakeFollower(t, rig.harness, follower, openEvent, true)
	}
	stored := rig.handStored(t, openEvent)
	for follower, subjects := range want {
		requireWakesOn(t, follower, everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), subjects...)
	}
	requireNoPublicTrace(t, rig.harness.client, stored, vaultedKey, sealedKey, agent, recorded, ofTwo)
	requireUnsentWakes(t, rig.harness, nil)
}

func TestAnEventThatNamesAPrivateProjectWakesAnySessionOnThatProjectsSubjectAlone(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey)
	const outside, unknown, differs, addressed = "ses_outside_agent", "ses_unknown", "ses_differs", "ses_addressed"
	for _, sessionID := range []string{outside, differs, addressed} {
		rig.agentOf(t, sessionID, wakeRowProject)
	}
	registerScoped(t, rig.known, "one-project", []string{vaultedKey}, differs)
	for _, follower := range []string{outside, unknown, differs} {
		putWakeFollower(t, rig.harness, follower, vaultedEvent, true)
	}
	stored := rig.handStored(t, vaultedEvent)
	requireWakesOn(t, outside, everyWakeOf(t, rig.harness.client, wakeKindFollowed, outside), vaultedWake)
	requireWakesOn(t, unknown, everyWakeOf(t, rig.harness.client, wakeKindFollowed, unknown), vaultedWake)
	requireWakesOn(t, differs, everyWakeOf(t, rig.harness.client, wakeKindFollowed, differs))
	requireNoPublicTrace(t, rig.harness.client, stored, vaultedKey, outside, unknown, differs)

	item := listenerTestEnvelope(contracts.AgentSubject(vaultedKey, addressed), "to-"+addressed)
	item.Source = "dispatch"
	ack, err := rig.harness.client.JS().Publish(formSubject(t, vaultedKey, addressed), marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a message to %s: %v", addressed, err)
	}
	handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), ack.Sequence)
	requireWakesOn(t, addressed, everyWakeOf(t, rig.harness.client, wakeKindAgent, addressed), vaultedWake)
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentProjectsDiffer: 1})
}

func TestAPrivateEventWakesEachStoppedFollowerOnceAndShowsNothingInPublic(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey)
	followers := []string{"ses_inner_agent", "ses_unknown"}
	rig.agentOf(t, followers[0], vaultedToken)
	for _, follower := range followers {
		putWakeFollower(t, rig.harness, follower, vaultedEvent, true)
	}
	event := marshalListenerEnvelope(t, listenerTestEnvelope(vaultedEvent, "private-event"))
	ack, err := rig.harness.client.JS().Publish(contracts.PrivateSubject(vaultedKey, vaultedEvent), event)
	if err != nil {
		t.Fatalf("store a private event: %v", err)
	}
	at := time.Now()
	requireNothingInPublic(t, rig.harness, func() {
		for range 2 {
			cfg := rig.cfg()
			cfg.now = func() time.Time { return at }
			cfg.followedWakes = &followedWakeMemo{}
			handFollowedMessage(t, rig.harness.client, durableTestHandler(t, cfg), ack.Sequence)
		}
	})
	for _, follower := range followers {
		requireWakesOn(t, follower, everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), vaultedWake)
	}
	requireUnsentWakes(t, rig.harness, nil)
}

func TestAWakeHeldForTheUnreadListGoesOnceByItself(t *testing.T) {
	t.Parallel()
	const inside, outside = "ses_inner_agent", "ses_outside_agent"
	for _, row := range []struct {
		name, subject, topic, kind string
		want                       map[string][]string
	}{
		{
			name: "a public event", subject: openEvent, topic: openEvent, kind: wakeKindFollowed,
			want: map[string][]string{inside: {vaultedWake}, outside: {bus.LegionWakeTopic, wakeRowProjectSubject}},
		},
		{
			name: "a private event", subject: "private.VAULTED." + vaultedEvent, topic: vaultedEvent, kind: wakeKindFollowed,
			want: map[string][]string{inside: {vaultedWake}, outside: {vaultedWake}},
		},
		{
			name: "an agent message", subject: contracts.LegacyAgentSubject(inside), topic: contracts.LegacyAgentSubject(inside), kind: wakeKindAgent,
			want: map[string][]string{inside: {vaultedWake}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnlistedWakeRig(t)
			rig.agentOf(t, inside, vaultedToken)
			rig.agentOf(t, outside, wakeRowProject)
			if row.kind == wakeKindFollowed {
				for follower := range row.want {
					putWakeFollower(t, rig.harness, follower, row.topic, true)
				}
			}
			ack, err := rig.harness.client.JS().Publish(row.subject, marshalListenerEnvelope(t, listenerTestEnvelope(row.topic, "held-event")))
			if err != nil {
				t.Fatalf("store the event on %s: %v", row.subject, err)
			}
			const durable = "listener-held-wakes"
			startDurable(t, rig.harness, jetStreamDeliveryHandler(rig.cfg()), durable, row.subject)
			testwait.Until(t, "the listener to hold every wake of the event", func() (int64, bool) {
				held := unsentWakesOf(t, rig.harness, unsentListUnread)
				return held, held == int64(len(row.want))
			})
			info, err := rig.harness.client.JS().ConsumerInfo(bus.Stream, durable)
			if err != nil {
				t.Fatalf("read the durable %s: %v", durable, err)
			}
			if info.NumAckPending != 1 || info.AckFloor.Stream >= ack.Sequence {
				t.Errorf("the durable holds %d messages with everything through %d acknowledged, want the event at %d still there", info.NumAckPending, info.AckFloor.Stream, ack.Sequence)
			}
			for sessionID := range row.want {
				requireWakesOn(t, sessionID+" while the list is unread", everyWakeOf(t, rig.harness.client, row.kind, sessionID))
			}

			rig.list.recordRead([]string{vaultedKey}, "")
			awaitDurableState(t, rig.harness.client, durable, 0, ack.Sequence)
			for sessionID, subjects := range row.want {
				requireWakesOn(t, sessionID+" once the list reads", everyWakeOf(t, rig.harness.client, row.kind, sessionID), subjects...)
			}
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: int64(len(row.want))})
		})
	}
}

func TestAWakeStillHeldAtItsMessagesLastTryIsCountedAsGivenUp(t *testing.T) {
	t.Parallel()
	rig := newUnlistedWakeRig(t)
	const follower = "ses_outside_agent"
	rig.agentOf(t, follower, wakeRowProject)
	putWakeFollower(t, rig.harness, follower, openEvent, true)
	rig.handStored(t, openEvent)
	requireWakesOn(t, follower, everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower))
	requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1, unsentGivenUp: 1})
	if lines := rig.harness.logs.Lines(heldWakesGivenUpLine); strings.Count(lines, "\n") != 1 {
		t.Errorf("the listener logged these lines of the wake it gave up, want one:\n%s", lines)
	}
}

func TestARoleWakeHeldForTheUnreadListGoesOnceOrIsGivenUpAtItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		reads bool
	}{
		{"the list reads again", true},
		{"the list stays unread", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnlistedWakeRig(t)
			start := time.Unix(1_800_000_000, 0)
			reportClock := clocktest.New(start)
			reporter := newWakeReporter(newTestReportKeeper(t, reportClock), rig.harness.client)
			reporter.store = rig.deps.wakes.store
			rig.deps.wakes = reporter
			role := rig.role(vaultedToken)
			if status, body := rig.publishToRole(t, role); status != http.StatusNotFound {
				t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
			}
			reportClock.AwaitArmedAt(t, "the held wake's next try", start.Add(reportRetry))
			requireWakesOn(t, "while the list is unread", everyWakeOf(t, rig.harness.client, wakeKindRole, role))
			if kept := testwait.Until(t, "the listener's line of the held wake", func() (string, bool) {
				lines := rig.harness.logs.Lines(reportKeptLine)
				return lines, lines != ""
			}); strings.Contains(kept, vaultedToken) {
				t.Errorf("the line of the held wake names its role: %s", kept)
			}
			if row.reads {
				rig.list.recordRead([]string{vaultedKey}, "")
				reportClock.Set(start.Add(reportRetry))
				awaitNoWakeInFlight(t, reporter)
				requireWakesOn(t, "once the list reads", everyWakeOf(t, rig.harness.client, wakeKindRole, role), vaultedWake)
				requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1})
				return
			}
			last := start.Add(heldWakeMax - reportRetry)
			reportClock.Set(last)
			past := last.Add(2 * reportRetry)
			reportClock.AwaitArmedAt(t, "the last try before the bound to end", past)
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1})
			reportClock.Set(past)
			awaitNoWakeInFlight(t, reporter)
			requireWakesOn(t, "at the first try past the bound", everyWakeOf(t, rig.harness.client, wakeKindRole, role))
			requireUnsentWakes(t, rig.harness, map[string]int64{unsentListUnread: 1, unsentGivenUp: 1})
		})
	}
}

func TestAWakeWaitsUntilTheListenerReadsWhoseSessionItNames(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t, vaultedKey)
	const follower = "ses_inner_agent"
	rig.agentOf(t, follower, vaultedToken)
	putWakeFollower(t, rig.harness, follower, openEvent, true)
	cfg := rig.cfg()
	agents := cfg.handoff.agents
	opened := agents.state.Load()
	agents.state.Store(&legionAgentState{unavailable: "not open"})
	stored := rig.store(t, listenerTestEnvelope(openEvent, "held-event"))
	const durable = "listener-unread-session"
	startDurable(t, rig.harness, jetStreamDeliveryHandler(cfg), durable, openEvent)
	testwait.Until(t, "the listener to hold the wake", func() (int64, bool) {
		held := unsentWakesOf(t, rig.harness, unsentSessionUnread)
		return held, held == 1
	})
	requireWakesOn(t, "while the entry is unread", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower))
	agents.state.Store(opened)
	awaitDurableState(t, rig.harness.client, durable, 0, stored)
	requireWakesOn(t, "once the entry reads", everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower), vaultedWake)
}

func TestAProjectsSwitchMovesTheNextWakeOfTheSameSession(t *testing.T) {
	t.Parallel()
	rig := newPrivateWakeRig(t)
	const follower = "ses_inner_agent"
	rig.agentOf(t, follower, vaultedToken)
	putWakeFollower(t, rig.harness, follower, "notifications.team.>", true)
	public := []string{bus.LegionWakeTopic, contracts.LegionWakeSubject(vaultedToken)}
	for _, step := range []struct {
		topic    string
		private  []string
		subjects []string
	}{
		{"notifications.team.before-the-switch", nil, public},
		{"notifications.team.after-the-switch", []string{vaultedKey}, []string{vaultedWake}},
		{"notifications.team.public-again", nil, public},
	} {
		rig.list.recordRead(step.private, "")
		rig.handStored(t, step.topic)
		copies := everyWakeOf(t, rig.harness.client, wakeKindFollowed, follower)
		for subject, held := range copies {
			copies[subject] = slices.DeleteFunc(held, func(wake wakeCopy) bool { return wake.report.Topic != step.topic })
			if len(copies[subject]) == 0 {
				delete(copies, subject)
			}
		}
		requireWakesOn(t, step.topic, copies, step.subjects...)
	}
}

func TestAPrivateWakeGoesWhereTheProjectsDaemonReadsIt(t *testing.T) {
	t.Parallel()
	consumers, err := natsgrant.DaemonConsumers(vaultedKey)
	if err != nil {
		t.Fatalf("name the consumers of %s's daemon: %v", vaultedKey, err)
	}
	name := consumernames.DaemonConsumerName(vaultedKey, consumernames.DaemonPrivateWake)
	at := slices.IndexFunc(consumers, func(consumer natsgrant.DaemonConsumer) bool { return consumer.Name == name })
	if at < 0 {
		t.Fatalf("the daemon of %s opens no consumer %s: %+v", vaultedKey, name, consumers)
	}
	if subject := privateWakeSubject(vaultedKey); subject != consumers[at].Filter {
		t.Fatalf("the listener sends %s's private wakes on %s, and its daemon reads %s", vaultedKey, subject, consumers[at].Filter)
	}
}

func TestAPrivateWakePublishesUnderTheListenersAndDispatchsGrants(t *testing.T) {
	t.Parallel()
	const machine = "test-machine"
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: listener, password: listener, permissions: %s },\n    { user: dispatch, password: dispatch, permissions: %s }\n  ]\n}\n",
		grantPermissions(natsgrant.Listener(machine)), grantPermissions(natsgrant.Dispatch(machine)))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	for _, user := range []string{"listener", "dispatch"} {
		t.Run(user, func(t *testing.T) {
			client, err := bus.ConnectOwningStream([]string{asUser(t, uri, user)}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
				bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
			if err != nil {
				t.Fatalf("connect as the %s user: %v", user, err)
			}
			t.Cleanup(client.Close)
			role := "legion-vaulted-vaulted-1-" + user
			report := wakeReport{Kind: wakeKindRole, Role: role, At: time.Now().UnixMilli()}
			if err := (wakeStore{private: listedCopy(vaultedKey)}).storeKeyedWake(context.Background(), heldToTheGiveUp(t), client, logging.New("test"),
				report, sweptRoleWakeID(role, time.Now()), roleWakeProject(role)); err != nil {
				t.Fatalf("store the private wake as the %s user: %v", user, err)
			}
			requireWakesOn(t, "the wake of the "+user+" user", everyWakeOf(t, client, wakeKindRole, role), vaultedWake)
		})
	}
}
