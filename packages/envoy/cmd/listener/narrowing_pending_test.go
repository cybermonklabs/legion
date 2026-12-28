package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestANarrowingFilterNamesTheMessagesItPassesOver(t *testing.T) {
	t.Parallel()
	const (
		newer    = "notifications.envoy.exceptions.*.*"
		pairFoo  = "notifications.envoy.exceptions.foo.*"
		pairBar  = "notifications.envoy.exceptions.*.bar"
		stored   = "notifications.envoy.exceptions.foo.waiting"
		leftLine = "listener left a topic out of the session's consumer filter"
	)
	url := testnats.URL(t)
	deployNewerBuildsStream(t, url, newer)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), bus.WithPromptReconnect())
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	readDeployedCaptureAfterReconnect(t, client, true, pairFoo, pairBar, stored)
	rig := newSessionConsumerRigOn(t, client, url)
	raw := testnats.Connect(t, url)
	t.Cleanup(raw.Close)
	js, err := raw.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	store := func(t *testing.T, subject string, keys ...string) {
		t.Helper()
		for _, key := range keys {
			if _, err := js.Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, key))); err != nil {
				t.Fatalf("store a message on %s: %v", subject, err)
			}
		}
	}
	filteringOn := func(t *testing.T, sessionID string, topics ...string) {
		t.Helper()
		rig.post(t, "/v1/interests/subscribe", consumerRegistration(sessionID, "e", topics...))
		if filters := rig.filters(t, sessionID); !slices.Contains(filters, pairFoo) {
			t.Fatalf("the consumer of %s filters on %v, without %s: there is nothing to narrow", sessionID, filters, pairFoo)
		}
	}
	narrowed := func(t *testing.T, logs, sessionID string, want float64) {
		t.Helper()
		lines := linesIn(logs, leftLine, map[string]any{"session_id": sessionID, "from": "narrowing"})
		if len(lines) != 1 {
			t.Fatalf("the log holds %d narrowing lines for %s, want one:\n%s", len(lines), sessionID, logs)
		}
		line := lines[0]
		dropped, _ := line["topics"].([]any)
		byTopic, _ := line["pending_by_topic"].(map[string]any)
		if line["level"] != "WARN" || !slices.Contains(dropped, any(pairFoo)) || byTopic[pairFoo] != want || line["pending_passed_over"] != want {
			t.Errorf("the narrowing line is %v, want a WARN naming %s among the dropped subjects with %v messages on it, and %v in all", line, pairFoo, want, want)
		}
	}
	deliverUnacked := func(t *testing.T, sessionID string, n int) {
		t.Helper()
		name, ok := bus.SessionConsumerName(sessionID)
		if !ok {
			t.Fatalf("no consumer name for %s", sessionID)
		}
		inbox := raw.NewInbox()
		sub, err := raw.SubscribeSync(inbox)
		if err != nil {
			t.Fatalf("subscribe the pull's inbox: %v", err)
		}
		defer func() { _ = sub.Unsubscribe() }()
		request := fmt.Sprintf(`{"batch":%d}`, n)
		if err := raw.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+name, inbox, []byte(request)); err != nil {
			t.Fatalf("send the pull request of %s: %v", sessionID, err)
		}
		ctx := testwait.Context(t)
		for range n {
			msg, err := sub.NextMsgWithContext(ctx)
			if err != nil || msg.Header.Get("Status") != "" {
				t.Fatalf("the pull of %s answered %v (%v), want a message", sessionID, msg, err)
			}
		}
	}

	t.Run("a registration that drops a topic", func(t *testing.T) {
		const (
			session = "ses_narrowing"
			kept    = "notifications.team.narrowing-kept"
		)
		filteringOn(t, session, pairFoo, kept)
		store(t, stored, "narrowing-1", "narrowing-2")
		before := rig.harness.logs.Len()
		rig.post(t, "/v1/interests/subscribe", consumerRegistration(session, "e", pairFoo, pairBar, kept))
		if filters := rig.filters(t, session); slices.Contains(filters, pairFoo) {
			t.Fatalf("the consumer of %s still filters on %v: the registration narrowed nothing", session, filters)
		}
		narrowed(t, rig.harness.logs.String()[before:], session, 2)
	})

	t.Run("a registration that drops a topic and adds one with as many messages waiting", func(t *testing.T) {
		const (
			session = "ses_narrowing_added"
			kept    = "notifications.team.narrowing-kept-added"
			added   = "notifications.team.narrowing-added"
		)
		filteringOn(t, session, pairFoo, kept)
		store(t, stored, "narrowing-added-1", "narrowing-added-2")
		store(t, added, "narrowing-added-3", "narrowing-added-4")
		before := rig.harness.logs.Len()
		rig.post(t, "/v1/interests/subscribe", consumerRegistration(session, "e", pairFoo, pairBar, kept, added))
		if filters := rig.filters(t, session); slices.Contains(filters, pairFoo) || !slices.Contains(filters, added) {
			t.Fatalf("the consumer of %s filters on %v, want %s and not %s", session, filters, added, pairFoo)
		}
		narrowed(t, rig.harness.logs.String()[before:], session, 2)
	})

	t.Run("a restart at the ack floor of a consumer whose messages await an ack", func(t *testing.T) {
		const (
			session = "ses_narrowing_restart"
			kept    = "notifications.team.narrowing-kept-restart"
		)
		filteringOn(t, session, pairFoo, kept)
		store(t, stored, "narrowing-restart-1", "narrowing-restart-2")
		deliverUnacked(t, session, 1)
		ctx := testwait.Context(t)
		if info, err := rig.consumers.Info(ctx, session); err != nil || info.NumAckPending != 1 {
			t.Fatalf("the consumer of %s awaits %v acks (%v), want one: the restart would keep it", session, info, err)
		}
		before := rig.harness.logs.Len()
		if _, err := rig.deps.consumers.consumers.RestartAtFloor(ctx, session, sessionConsumerFilter(session, []string{pairFoo, pairBar, kept})); err != nil {
			t.Fatalf("restart the consumer of %s: %v", session, err)
		}
		if filters := rig.filters(t, session); slices.Contains(filters, pairFoo) {
			t.Fatalf("the consumer of %s still filters on %v: the restart narrowed nothing", session, filters)
		}
		narrowed(t, rig.harness.logs.String()[before:], session, 2)
	})

	leavePastTheEnd := func(t *testing.T, session, kept string) (first uint64, waiting float64) {
		t.Helper()
		filteringOn(t, session, pairFoo, kept)
		store(t, stored, session+"-1", session+"-2")
		stream, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: stored})
		if err != nil {
			t.Fatalf("count the messages on %s: %v", stored, err)
		}
		name, _ := bus.SessionConsumerName(session)
		info, err := js.ConsumerInfo(bus.Stream, name)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", session, err)
		}
		past := info.Config
		past.DeliverPolicy, past.OptStartSeq = natsgo.DeliverByStartSequencePolicy, stream.State.LastSeq+5
		maps.DeleteFunc(past.Metadata, func(key, _ string) bool { return strings.HasPrefix(key, "_nats.") })
		if err := js.DeleteConsumer(bus.Stream, name); err != nil {
			t.Fatalf("delete the consumer of %s: %v", session, err)
		}
		if _, err := js.AddConsumer(bus.Stream, &past); err != nil {
			t.Fatalf("create the consumer of %s past the stream's end: %v", session, err)
		}
		return stream.State.FirstSeq, float64(stream.State.Subjects[stored])
	}

	t.Run("a restart of a consumer past the stream's end", func(t *testing.T) {
		const (
			session = "ses_narrowing_past_end"
			kept    = "notifications.team.narrowing-kept-past-end"
		)
		first, waiting := leavePastTheEnd(t, session, kept)
		before := rig.harness.logs.Len()
		if _, err := rig.deps.consumers.consumers.RestartAtFloor(testwait.Context(t), session, sessionConsumerFilter(session, []string{pairFoo, pairBar, kept})); err != nil {
			t.Fatalf("restart the consumer of %s: %v", session, err)
		}
		if start := rig.startSeq(t, session); start != first {
			t.Fatalf("the restart made the consumer of %s at %d, want the stream's first sequence %d", session, start, first)
		}
		narrowed(t, rig.harness.logs.String()[before:], session, waiting)
	})

	t.Run("a restart of a consumer past the stream's end that a pull request waits on", func(t *testing.T) {
		const (
			session = "ses_narrowing_past_end_waiting"
			kept    = "notifications.team.narrowing-kept-past-end-waiting"
		)
		first, waiting := leavePastTheEnd(t, session, kept)
		name, _ := bus.SessionConsumerName(session)
		inbox := raw.NewInbox()
		sub, err := raw.SubscribeSync(inbox)
		if err != nil {
			t.Fatalf("subscribe the pull's inbox: %v", err)
		}
		defer func() { _ = sub.Unsubscribe() }()
		if err := raw.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+name, inbox, []byte(`{"batch":1}`)); err != nil {
			t.Fatalf("send the pull request of %s: %v", session, err)
		}
		testwait.Until(t, "the pull request to wait on the consumer", func() (int, bool) {
			info, err := js.ConsumerInfo(bus.Stream, name)
			if err != nil {
				return 0, false
			}
			return info.NumWaiting, info.NumWaiting == 1
		})
		before := rig.harness.logs.Len()
		if _, err := rig.deps.consumers.consumers.RestartAtFloorDroppingRequests(testwait.Context(t), session, sessionConsumerFilter(session, []string{pairFoo, pairBar, kept})); err != nil {
			t.Fatalf("restart the consumer of %s: %v", session, err)
		}
		if start := rig.startSeq(t, session); start != first {
			t.Fatalf("the restart made the consumer of %s at %d, want the stream's first sequence %d", session, start, first)
		}
		narrowed(t, rig.harness.logs.String()[before:], session, waiting)
	})

	t.Run("a restart whose delete lands and whose create fails", func(t *testing.T) {
		const (
			session = "ses_narrowing_restart_faulted"
			kept    = "notifications.team.narrowing-kept-faulted"
		)
		filteringOn(t, session, pairFoo, kept)
		store(t, stored, "narrowing-faulted-1", "narrowing-faulted-2")
		deliverUnacked(t, session, 1)
		ctx := testwait.Context(t)
		if info, err := rig.consumers.Info(ctx, session); err != nil || info.NumAckPending != 1 {
			t.Fatalf("the consumer of %s awaits %v acks (%v), want one: the restart would keep it", session, info, err)
		}
		name, _ := bus.SessionConsumerName(session)
		consumers := rig.deps.consumers.consumers
		consumers.SetCreateFault(func(consumer string) error {
			if consumer == name {
				return errors.New("the create faulted")
			}
			return nil
		})
		t.Cleanup(func() { consumers.SetCreateFault(nil) })
		filter := sessionConsumerFilter(session, []string{pairFoo, pairBar, kept})
		before := rig.harness.logs.Len()
		if _, err := consumers.RestartAtFloor(ctx, session, filter); err == nil {
			t.Fatalf("the restart of %s whose create faulted reported no error", session)
		}
		if _, err := rig.consumers.Info(ctx, session); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Fatalf("the consumer of %s reads %v after the faulted create, want it deleted", session, err)
		}
		narrowed(t, rig.harness.logs.String()[before:], session, 2)

		consumers.SetCreateFault(nil)
		before = rig.harness.logs.Len()
		if _, err := consumers.RestartAtFloor(ctx, session, filter); err != nil {
			t.Fatalf("the retry of the restart of %s: %v", session, err)
		}
		if filters := rig.filters(t, session); slices.Contains(filters, pairFoo) {
			t.Fatalf("the consumer of %s filters on %v after the retry, %s among them", session, filters, pairFoo)
		}
		if lines := linesIn(rig.harness.logs.String()[before:], leftLine, map[string]any{"session_id": session, "from": "narrowing"}); len(lines) != 0 {
			t.Errorf("the retry logged %v, want no second narrowing line: the restart's own named the loss", lines)
		}
	})

	for _, tc := range []struct {
		name, session string
		readBackFails bool
		ctxEnds       bool
		infoRequests  int
	}{
		{name: "a restart whose delete answer is lost after the server applied it", session: "ses_narrowing_lost_answer", infoRequests: 2},
		{name: "a restart whose delete answer is lost and whose read back fails", session: "ses_narrowing_lost_unread", readBackFails: true, infoRequests: 1},
		{name: "a restart whose ctx ends as its delete answer is lost", session: "ses_narrowing_lost_ended", ctxEnds: true, infoRequests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kept := "notifications.team.narrowing-kept-" + tc.session
			filteringOn(t, tc.session, pairFoo, kept)
			store(t, stored, tc.session+"-1", tc.session+"-2")
			deliverUnacked(t, tc.session, 1)
			ctx := testwait.Context(t)
			if info, err := rig.consumers.Info(ctx, tc.session); err != nil || info.NumAckPending != 1 {
				t.Fatalf("the consumer of %s awaits %v acks (%v), want one: the restart would keep it", tc.session, info, err)
			}
			name, _ := bus.SessionConsumerName(tc.session)
			consumers := rig.deps.consumers.consumers
			restartCtx, endRestart := context.WithCancel(ctx)
			defer endRestart()
			var lost atomic.Bool
			consumers.SetDeleteAnswerFault(func(consumer string) error {
				if consumer == name {
					lost.Store(true)
					if tc.ctxEnds {
						endRestart()
					}
					return context.DeadlineExceeded
				}
				return nil
			})
			consumers.SetInfoFault(func(consumer string) error {
				if tc.readBackFails && consumer == name && lost.Load() {
					return errors.New("the read back faulted")
				}
				return nil
			})
			t.Cleanup(func() { consumers.SetDeleteAnswerFault(nil); consumers.SetInfoFault(nil) })
			infos, err := raw.SubscribeSync("$JS.API.CONSUMER.INFO." + bus.Stream + "." + name)
			if err != nil {
				t.Fatalf("subscribe the info requests of %s: %v", name, err)
			}
			defer func() { _ = infos.Unsubscribe() }()
			if err := raw.Flush(); err != nil {
				t.Fatalf("flush the subscription of the info requests: %v", err)
			}
			before := rig.harness.logs.Len()
			if _, err := consumers.RestartAtFloor(restartCtx, tc.session, sessionConsumerFilter(tc.session, []string{pairFoo, pairBar, kept})); err == nil {
				t.Fatalf("the restart of %s whose delete answer was lost reported no error", tc.session)
			}
			if err := raw.Flush(); err != nil {
				t.Fatalf("flush after the restart: %v", err)
			}
			if taken, _, err := infos.Pending(); err != nil || taken != tc.infoRequests {
				t.Errorf("the server took %d info requests of the consumer of %s during the restart (%v), want %d", taken, tc.session, err, tc.infoRequests)
			}
			_ = infos.Unsubscribe()
			consumers.SetDeleteAnswerFault(nil)
			consumers.SetInfoFault(nil)
			if _, err := rig.consumers.Info(ctx, tc.session); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Fatalf("the consumer of %s reads %v after the delete whose answer was lost, want it deleted", tc.session, err)
			}
			logs := rig.harness.logs.String()[before:]
			narrowed(t, logs, tc.session, 2)
			line := linesIn(logs, leftLine, map[string]any{"session_id": tc.session, "from": "narrowing"})[0]
			want := any(nil)
			if tc.readBackFails {
				want = false
			}
			if line["delete_confirmed"] != want {
				t.Errorf("the narrowing line has delete_confirmed %v, want %v", line["delete_confirmed"], want)
			}
		})
	}

	t.Run("a restart whose delete answer is lost and the server never applied it", func(t *testing.T) {
		const (
			session = "ses_narrowing_lost_unapplied"
			kept    = "notifications.team.narrowing-kept-unapplied"
		)
		filteringOn(t, session, pairFoo, kept)
		store(t, stored, "narrowing-unapplied-1", "narrowing-unapplied-2")
		deliverUnacked(t, session, 1)
		ctx := testwait.Context(t)
		if info, err := rig.consumers.Info(ctx, session); err != nil || info.NumAckPending != 1 {
			t.Fatalf("the consumer of %s awaits %v acks (%v), want one: the restart would keep it", session, info, err)
		}
		name, _ := bus.SessionConsumerName(session)
		consumers := rig.deps.consumers.consumers
		consumers.SetDeleteSendFault(func(consumer string) error {
			if consumer == name {
				return context.DeadlineExceeded
			}
			return nil
		})
		t.Cleanup(func() { consumers.SetDeleteSendFault(nil) })
		filter := sessionConsumerFilter(session, []string{pairFoo, pairBar, kept})
		before := rig.harness.logs.Len()
		if _, err := consumers.RestartAtFloor(ctx, session, filter); err == nil {
			t.Fatalf("the restart of %s whose delete brought no answer reported no error", session)
		}
		consumers.SetDeleteSendFault(nil)
		if filters := rig.filters(t, session); !slices.Contains(filters, pairFoo) {
			t.Fatalf("the consumer of %s filters on %v, without %s: the delete landed, so the case shows nothing", session, filters, pairFoo)
		}
		if lines := linesIn(rig.harness.logs.String()[before:], leftLine, map[string]any{"session_id": session, "from": "narrowing"}); len(lines) != 0 {
			t.Errorf("a delete the server never applied logged %v, want no narrowing line: the consumer still carries %s", lines, pairFoo)
		}
		before = rig.harness.logs.Len()
		if _, err := consumers.RestartAtFloor(ctx, session, filter); err != nil {
			t.Fatalf("the next restart of %s: %v", session, err)
		}
		narrowed(t, rig.harness.logs.String()[before:], session, 2)
	})

	t.Run("an update of a consumer that awaits acks for messages it delivered", func(t *testing.T) {
		const (
			session = "ses_narrowing_update_unacked"
			kept    = "notifications.team.narrowing-kept-unacked"
		)
		filteringOn(t, session, pairFoo, kept)
		store(t, stored, "narrowing-unacked-1", "narrowing-unacked-2", "narrowing-unacked-3")
		deliverUnacked(t, session, 2)
		ctx := testwait.Context(t)
		if info, err := rig.consumers.Info(ctx, session); err != nil || info.NumAckPending != 2 {
			t.Fatalf("the consumer of %s awaits %v acks (%v), want two", session, info, err)
		}
		before := rig.harness.logs.Len()
		rig.post(t, "/v1/interests/subscribe", consumerRegistration(session, "e", pairFoo, pairBar, kept))
		if filters := rig.filters(t, session); slices.Contains(filters, pairFoo) {
			t.Fatalf("the consumer of %s still filters on %v: the registration narrowed nothing", session, filters)
		}
		narrowed(t, rig.harness.logs.String()[before:], session, 1)
	})

	t.Run("a widening that replaces a subject with one that contains it", func(t *testing.T) {
		const (
			session = "ses_narrowing_widened"
			narrow  = "notifications.team.widened-foo"
			wide    = "notifications.team.>"
		)
		rig.post(t, "/v1/interests/subscribe", consumerRegistration(session, "e", narrow))
		if filters := rig.filters(t, session); !slices.Contains(filters, narrow) {
			t.Fatalf("the consumer of %s filters on %v, without %s", session, filters, narrow)
		}
		store(t, narrow, "widened-1", "widened-2")
		before := rig.harness.logs.Len()
		rig.post(t, "/v1/interests/subscribe", consumerRegistration(session, "e", narrow, wide))
		if filters := rig.filters(t, session); slices.Contains(filters, narrow) || !slices.Contains(filters, wide) {
			t.Fatalf("the consumer of %s filters on %v, want %s in place of %s", session, filters, wide, narrow)
		}
		logs := rig.harness.logs.String()[before:]
		if lines := linesIn(logs, leftLine, map[string]any{"session_id": session, "from": "narrowing"}); len(lines) != 0 {
			t.Errorf("a widening logged %v, want no narrowing line: it passes nothing over", lines)
		}
	})
}

func readDeployedCaptureAfterReconnect(t *testing.T, client *bus.Client, captures bool, topics ...string) {
	t.Helper()
	before := client.HookedConnectionEvents()
	if err := client.Connection().ForceReconnect(); err != nil {
		t.Fatalf("reconnect the listener to read the deployed subjects: %v", err)
	}
	testwait.Eventually(t, "the listener's reconnect hooks to read the deployed subjects", func() bool {
		return client.HookedConnectionEvents() > before
	})
	for _, topic := range topics {
		if got := client.DeployedStreamCaptures(topic); got != captures {
			t.Fatalf("the listener read deployed capture of %s as %t, want %t", topic, got, captures)
		}
	}
}
