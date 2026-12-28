package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it swaps the clock and the memory of fanoutLeftOutLogs, the one limiter every handler of the process shares (leftOutLogLimiter.isolate), and asserts on the lines it lets through.
func TestAFanOutThatMatchesAnEarlierBuildsRowThroughALeftOutTopicLogsIt(t *testing.T) {
	const leftLine = "listener left a topic out of the session's consumer filter"
	fake := clocktest.New(time.Unix(1, 0))
	t.Cleanup(fanoutLeftOutLogs.isolate(fake.Now))
	rig := newRecipientRig(t)
	registry := rig.harness.registry
	consumer := "listener-left-out-" + id.New()
	subscription, err := startListenerSubscription(t.Context(), rig.harness.client, consumer, rig.harness.handler, nil)
	if err != nil {
		t.Fatalf("start the durable: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })

	readAll := func(t *testing.T) {
		t.Helper()
		ctx := natsgo.Context(testwait.Context(t))
		stream, err := rig.harness.client.JS().StreamInfo(bus.Stream, ctx)
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		testwait.Until(t, fmt.Sprintf("the durable %s to have acked through %d", consumer, stream.State.LastSeq), func() (string, bool) {
			info, err := rig.harness.client.JS().ConsumerInfo(bus.Stream, consumer, ctx)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("ack floor %d", info.AckFloor.Stream), info.AckFloor.Stream >= stream.State.LastSeq
		})
	}
	oldRow := func(t *testing.T, sessionID, kept, leftOut string) {
		t.Helper()
		if kept != "" {
			rig.register(t, sessionID, []string{kept})
		}
		if _, err := registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{leftOut}); err != nil {
			t.Fatalf("store %s on %s's row as an earlier build did: %v", leftOut, sessionID, err)
		}
		if row, _ := registry.CachedInterest(sessionID); !slices.Contains(row.Topics, leftOut) {
			t.Fatalf("the row of %s holds %v, without %s: the earlier build's window is not there to test", sessionID, row.Topics, leftOut)
		}
	}
	fanoutLines := func(t *testing.T, subject, key, sessionID, leftOut string) int {
		t.Helper()
		before := rig.harness.logs.Len()
		assertCounts(t, rig.publish(t, subject, key), 0, 0)
		readAll(t)
		return len(linesIn(rig.harness.logs.String()[before:], leftLine, map[string]any{"session_id": sessionID, "topic": leftOut, "from": "fanout"}))
	}

	for _, tc := range []struct {
		name, sessionID, kept, leftOut, subject string
		gone                                    string
		wantRecipients                          int
	}{
		{
			name:      "a session whose own consumer the durable path trusts to hold the message",
			sessionID: "ses_fanout_trusted", kept: "notifications.team.fanout-kept-a",
			leftOut: "*.team.fanout-a", subject: "notifications.team.fanout-a",
		},
		{
			name:      "a session the fan-out judges beside a gone session it must deliver to",
			sessionID: "ses_fanout_judged", kept: "notifications.team.fanout-kept-b",
			leftOut: "*.team.fanout-b", subject: "notifications.team.fanout-b",
			gone: "ses_fanout_gone", wantRecipients: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !bus.SubjectContains(tc.leftOut, tc.subject) || !bus.StreamCaptures(tc.subject) {
				t.Fatalf("%s must match %s, which the stream must store", tc.leftOut, tc.subject)
			}
			oldRow(t, tc.sessionID, tc.kept, tc.leftOut)
			if tc.gone != "" {
				if _, err := registry.Upsert(store.Interest{SessionID: tc.gone, MachineID: "test-machine"}, []string{tc.subject}); err != nil {
					t.Fatalf("store %s's row: %v", tc.gone, err)
				}
			}
			before := rig.harness.logs.Len()
			for index := range 3 {
				assertCounts(t, rig.publish(t, tc.subject, tc.name+"-"+string(rune('a'+index))), tc.wantRecipients, 0)
			}
			readAll(t)
			logs := rig.harness.logs.String()[before:]
			lines := linesIn(logs, leftLine, map[string]any{"session_id": tc.sessionID, "topic": tc.leftOut, "from": "fanout"})
			if len(lines) != 1 {
				t.Fatalf("the log holds %d lines %q from fanout for %s and %s after three publishes, want one:\n%s", len(lines), leftLine, tc.sessionID, tc.leftOut, logs)
			}
			line := lines[0]
			if line["level"] != "WARN" || line["kind"] != "no_notifications_prefix" || line["subject"] != tc.subject || line["merged"] != nil {
				t.Errorf("the line is %v, want a WARN of kind no_notifications_prefix, subject %s and no merged filter", line, tc.subject)
			}
		})
	}

	t.Run("the window keys on session and topic, and opens again once it has passed", func(t *testing.T) {
		const (
			first, firstTopic, firstSubject = "ses_fanout_trusted", "*.team.fanout-a", "notifications.team.fanout-a"
			secondTopic, secondSubject      = "*.team.fanout-a2", "notifications.team.fanout-a2"
			second                          = "ses_fanout_second"
		)
		oldRow(t, first, "", secondTopic)
		if got := fanoutLines(t, secondSubject, "window-second-topic", first, secondTopic); got != 1 {
			t.Errorf("a second topic of %s inside the window logged %d lines, want its own one", first, got)
		}
		oldRow(t, second, "notifications.team.fanout-kept-second", firstTopic)
		before := rig.harness.logs.Len()
		if got := fanoutLines(t, firstSubject, "window-second-session", second, firstTopic); got != 1 {
			t.Errorf("a second session on %s inside the window logged %d lines, want its own one", firstTopic, got)
		}
		if got := len(linesIn(rig.harness.logs.String()[before:], leftLine, map[string]any{"session_id": first, "topic": firstTopic, "from": "fanout"})); got != 0 {
			t.Errorf("%s's %s, logged inside the window already, logged %d lines more, want none", first, firstTopic, got)
		}
		fake.Advance(fanoutLeftOutLogWindow + time.Second)
		before = rig.harness.logs.Len()
		fanoutLines(t, firstSubject, "window-passed", first, firstTopic)
		logs := rig.harness.logs.String()[before:]
		for _, sessionID := range []string{first, second} {
			if got := len(linesIn(logs, leftLine, map[string]any{"session_id": sessionID, "topic": firstTopic, "from": "fanout"})); got != 1 {
				t.Errorf("past the window, %s's %s logged %d lines, want one again:\n%s", sessionID, firstTopic, got, logs)
			}
		}
	})
}
