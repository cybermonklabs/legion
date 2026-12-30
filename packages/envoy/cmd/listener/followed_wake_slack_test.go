package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

func TestStoppedSlackFollowersUseTheSameChannelRuleAsTheRelay(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	private := unreadPrivateList(harness)
	private.slackChannels = map[string][]string{"PRIV": {"C123"}}
	private.recordRead([]string{"PRIV"}, "", private.now())
	wakes := startFollowedWakeRig(t, harness, stoppedMemberAndOutsider(t, harness), private)
	wakes.handEvent(t, "notifications.slack.T123.C123.message", wakeMember)
	wakes.handEvent(t, "notifications.slack.T123.C123.thread.1700000000_000100.message", wakeMember)
	wakes.handEvent(t, "notifications.slack.T123.C999.message", wakeMember, wakeOutsider)
}

func TestStoppedSlackFollowersWaitForUnknownChannels(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		channels []string
		woken    []string
	}{
		{"the channel belongs to the private project", []string{"C123"}, nil},
		{"the project has no channels", []string{}, []string{wakeOutsider}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			private := unreadPrivateList(harness)
			private.recordRead([]string{"PRIV"}, "", private.now())
			wakes := startFollowedWakeRig(t, harness, stoppedMemberAndOutsider(t, harness), private)
			acks := watchHarnessAcks(t)
			const subject = "notifications.slack.T123.C123.message"
			run := startEnvelopeDeliveryThrough(t, harness, wakes.handler, wakeOutsider, listenerTestEnvelope(subject, "unknown-slack-channels"))
			held := acks.answer(t, run.consumer, run.seq, 1)
			if !held.waited(durableRetryDelay) {
				t.Fatalf("unknown channels sent %s, want a NAK for %s", held, durableRetryDelay)
			}
			wakes.requireWoken(t, subject, wakeMember)
			private.slackChannels = map[string][]string{"PRIV": row.channels}
			private.recordRead([]string{"PRIV"}, "", private.now())
			acks.redeliverNow(t, held)
			if answer := acks.answer(t, run.consumer, run.seq, 2); !answer.acknowledged() {
				t.Errorf("known channels sent %s, want an acknowledgement", answer)
			}
			wakes.requireWoken(t, subject, row.woken...)
		})
	}
}

func TestStoppedSlackFollowersUseTheirLastScopeWithoutItsAge(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	checked := harness.sessionClock.Now().UnixMilli()
	for id, project := range map[string]string{wakeMember: "PRIV", wakeOutsider: "OPEN"} {
		if err := harness.sessions.Put(id, session.SessionEntry{MachineID: harness.config.machineID, Projects: []string{project}, BrokerToken: true, ProjectsCheckedAt: checked}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
		putWakeFollower(t, harness, id, "notifications.slack.>", false)
	}
	_, gone := harness.sessions.Windows()
	harness.sessionClock.Advance(gone + time.Second)
	entry, state := harness.sessions.Lookup(wakeMember)
	if state != session.Gone || mailScope(entry, harness.sessionClock.Now()).known {
		t.Fatalf("member state %s, projects checked at %d; want gone and too old for a relayed message", state, entry.ProjectsCheckedAt)
	}
	private := unreadPrivateList(harness)
	private.slackChannels = map[string][]string{"PRIV": {"C123"}}
	private.recordRead([]string{"PRIV"}, "", private.now())
	wakes := startFollowedWakeRig(t, harness, openKnownSessionsOn(t, harness.client.Conn, time.Now), private)
	wakes.handEvent(t, "notifications.slack.T123.C123.message", wakeMember)
	wakes.handEvent(t, "notifications.slack.T123.C999.message", wakeMember, wakeOutsider)
}
