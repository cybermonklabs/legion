package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var noticeWriterID = regexp.MustCompile(`^notice\.kept\.[0-9a-f]{32}$`)
var noticeMintedKey = regexp.MustCompile(`^publish\.[0-9a-f]{32}$`)

func requireNoticeIdentity(t *testing.T, stored bus.StoredMessage) contracts.Envelope {
	t.Helper()
	var letter contracts.Envelope
	if err := json.Unmarshal(stored.Data, &letter); err != nil {
		t.Fatal(err)
	}
	if !noticeWriterID.MatchString(stored.MsgID) || !noticeMintedKey.MatchString(letter.DedupeKey) || len(letter.EventID) != 32 {
		t.Fatalf("notice has message id %q, event id %q, key %q; want independent random writer ids", stored.MsgID, letter.EventID, letter.DedupeKey)
	}
	if reason := copyrules.LaneMessageRefusal(stored.Subject, stored.HeaderBlock); reason != "" {
		t.Fatalf("notice fails the lane reader's rule: %s", reason)
	}
	return letter
}

func storedKeptCopy(t *testing.T, client *bus.Client, role string, seq uint64) bus.StoredMessage {
	t.Helper()
	kept, err := client.KeptCopyAt(t.Context(), role, seq)
	if err := errors.Join(err, kept.Refused); err != nil {
		t.Fatal(err)
	}
	return kept.Stored
}

func walkNoticeRole(t *testing.T, cfg listenerDeliveryHandlerConfig, role string, now func() time.Time) error {
	t.Helper()
	return walkNoticeRoleFor(t, cfg, role, "", now)
}

func walkNoticeRoleFor(t *testing.T, cfg listenerDeliveryHandlerConfig, role, holder string, now func() time.Time) error {
	t.Helper()
	var entry session.SessionEntry
	if holder != "" {
		entry = liveRoleActEntry
	}
	lane := keptLane{role: role}
	head, err := readKeptLaneHead(t.Context(), cfg.client, lane)
	if err != nil {
		return err
	}
	_, err = walkKeptRole(t.Context(), cfg, lane, holder, entry, head, now, reportsInline)
	return err
}

func requireSessionNotice(t *testing.T, client *bus.Client, session string, stored ...bus.StoredMessage) {
	t.Helper()
	consumers, err := bus.ConnectSessionConsumers([]string{client.Conn.ConnectedUrl()}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	start, err := consumers.Ensure(t.Context(), session, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	subscription, err := client.JS().PullSubscribe("", start.Name, nats.Bind(bus.Stream, start.Name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	messages, err := subscription.Fetch(len(stored), nats.MaxWait(listenerWaitBound(t)))
	if err != nil || len(messages) != len(stored) {
		t.Fatalf("session %s received %d notices (%v), want %d", session, len(messages), err, len(stored))
	}
	for i, message := range messages {
		if string(message.Data) != string(stored[i].Data) {
			t.Fatalf("session %s received %s, want the notice at %d", session, message.Data, stored[i].Sequence)
		}
		if err := message.AckSync(); err != nil {
			t.Fatal(err)
		}
	}
	info, err := subscription.ConsumerInfo()
	if err != nil || info == nil || info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("session has another pending copy: %+v %v", info, err)
	}
}

func TestNoticesFollowTheStreamsCurrentCapture(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testNoticesFollowTheStreamsCurrentCapture)
}

func testNoticesFollowTheStreamsCurrentCapture(t *testing.T, options ...bus.ConnectOption) {
	rig := newHourRigOn(t, testnats.URL(t), options...)
	listener := rig.listeners[0]
	const sender = "ses_notice_capture"
	lane := "notifications.envoy.notice._." + sender
	for _, phase := range []string{"absent", "added", "removed"} {
		if phase == "added" {
			addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
		}
		if phase == "removed" {
			retireStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
		}
		role := "notice-" + phase
		item := listenerCopy(role, sender, "a message that expires")
		kept, err := keepRoleMessage(listener.cfg, role, item, bus.Keep{})
		if err != nil {
			t.Fatal(err)
		}
		stored := storedKeptCopy(t, rig.client(), role, kept.sequence)
		rig.holdClock(stored.Time.Add(2 * time.Hour))
		if err := walkNoticeRole(t, listener.cfg, role, rig.now); err != nil {
			t.Fatal(err)
		}
		subject := contracts.LegacyAgentSubject(sender)
		if phase == "added" {
			subject = lane
		}
		letter, err := rig.client().LastStoredMessage(t.Context(), subject)
		if err != nil {
			t.Fatalf("%s: notice did not reach %s: %v", phase, subject, err)
		}
		requireNoticeIdentity(t, letter)
		var envelope contracts.Envelope
		if err := json.Unmarshal(letter.Data, &envelope); err != nil || envelope.SourceEventID != item.EventID {
			t.Fatalf("%s: stored notice %+v (%v), want source event %s", phase, envelope, err, item.EventID)
		}
		if phase != "added" && len(linesIn(listener.harness.logs.String(), agentSubjectNoticeLine, map[string]any{"event_id": envelope.EventID, "session_id": sender})) != 1 {
			t.Fatalf("%s: missing countable fallback line:\n%s", phase, listener.harness.logs.String())
		}
		requireSessionNotice(t, rig.client(), sender, letter)
		pendingSender := sender + "_pending"
		at := rig.now()
		if err := tellHandoverPending(t.Context(), listener.cfg, role, "ses_previous_"+phase, pendingSender, at, at.Add(handoverRecordLife)); err != nil {
			t.Fatal(err)
		}
		pendingSubject := contracts.LegacyAgentSubject(pendingSender)
		if phase == "added" {
			pendingSubject = "notifications.envoy.notice._." + pendingSender
		}
		pending, err := rig.client().LastStoredMessage(t.Context(), pendingSubject)
		if err != nil {
			t.Fatalf("%s: pending notice did not reach %s: %v", phase, pendingSubject, err)
		}
		notice := requireNoticeIdentity(t, pending)
		if phase != "added" && len(linesIn(listener.harness.logs.String(), agentSubjectNoticeLine, map[string]any{"event_id": notice.EventID, "session_id": pendingSender})) != 1 {
			t.Fatalf("%s: missing pending notice fallback line:\n%s", phase, listener.harness.logs.String())
		}
		requireSessionNotice(t, rig.client(), pendingSender, pending)
	}
}

// TestTwoRecordsOfTheSameMessageMintDifferentNoticeIDs keeps one publication for two roles. Each kept
// message names the role it is kept for, as every writer of a role's lane names it.
func TestTwoRecordsOfTheSameMessageMintDifferentNoticeIDs(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
	const sender = "ses_notice_distinct"
	item := listenerCopy("notice-distinct-a", sender, "same publication")
	var first bus.StoredMessage
	var previous contracts.Envelope
	for _, role := range []string{"notice-distinct-a", "notice-distinct-b"} {
		item.Topic = contracts.RoleTopicPrefix + role
		kept, err := keepRoleMessage(rig.listeners[0].cfg, role, item, bus.Keep{})
		if err != nil {
			t.Fatal(err)
		}
		stored := storedKeptCopy(t, rig.client(), role, kept.sequence)
		rig.holdClock(stored.Time.Add(2 * time.Hour))
		if err := drainKeptRole(t.Context(), rig.listeners[0].cfg, role, rig.now); err != nil {
			t.Fatal(err)
		}
		letter, err := rig.client().LastStoredMessage(t.Context(), "notifications.envoy.notice._."+sender)
		if err != nil {
			t.Fatal(err)
		}
		envelope := requireNoticeIdentity(t, letter)
		if first.Sequence != 0 && (first.MsgID == letter.MsgID || previous.EventID == envelope.EventID || previous.DedupeKey == envelope.DedupeKey) {
			t.Fatalf("two records reused notice ids: %+v and %+v", previous, envelope)
		}
		first, previous = letter, envelope
	}
}

func TestTwoListenersShareThePendingNoticeOfEachRole(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
	const previous, successor = "ses_notice_previous", "ses_notice_successor"
	t.Run("a held first attempt reads the other listeners winning identity", func(t *testing.T) {
		const role = "notice-held-first-write"
		relay := testnats.StartUnansweredRelayOn(t, rig.uri, bus.HandoverNoticeSubject(role, previous, successor))
		client := setupPublishTestClientOn(t, relay.URL())
		release := make(chan struct{})
		defer close(release)
		relay.HoldNext(release)
		type answer struct {
			identity bus.NoticeIdentity
			err      error
		}
		done := make(chan answer, 1)
		fresh := newNoticeIdentity()
		go func() {
			identity, err := client.HandoverNoticeIdentity(testwait.Context(t), role, previous, successor, fresh)
			done <- answer{identity, err}
		}()
		testwait.Eventually(t, "the first identity write to reach the relay", func() bool { return relay.Sent() == 1 })
		winner, err := rig.listeners[1].harness.client.HandoverNoticeIdentity(testwait.Context(t), role, previous, successor, newNoticeIdentity())
		if err != nil {
			t.Fatal(err)
		}
		release <- struct{}{}
		held := testwait.Receive(t, "the held identity write to read its winner", done)
		if held.err != nil {
			t.Fatal(held.err)
		}
		if held.identity != winner || held.identity == fresh {
			t.Fatalf("the losing write returned %+v, want the winning identity %+v rather than its fresh ids %+v", held.identity, winner, fresh)
		}
	})
	roles := []string{"notice-role-a", "notice-role-b"}
	for _, listener := range rig.listeners {
		listener.cfg.known = openKnownSessionsOn(t, listener.harness.client.Conn, time.Now)
		publish := listener.cfg.publishDeadLetter
		listener.cfg.publishDeadLetter = func(ctx context.Context, subject string, notice contracts.Envelope, msgID string) error {
			recorded := slices.ContainsFunc(roles, func(role string) bool {
				record, err := listener.harness.client.LastStoredMessage(ctx, bus.HandoverNoticeSubject(role, previous, successor))
				var identity bus.NoticeIdentity
				return err == nil && json.Unmarshal(record.Data, &identity) == nil &&
					identity.EventID == notice.EventID && identity.DedupeKey == notice.DedupeKey && msgID == "notice.kept."+identity.Nonce
			})
			if !recorded {
				t.Errorf("no role's record holds the ids of a pending notice before its publish: %+v %s", notice, msgID)
			}
			return publish(ctx, subject, notice, msgID)
		}
	}
	start := make(chan struct{})
	results := make(chan error, 4)
	for _, role := range roles {
		if err := publishHandover(t.Context(), rig.listeners[0].cfg, role, previous, successor); err != nil {
			t.Fatal(err)
		}
		records, err := rig.client().TakeoverRecords(t.Context(), role)
		if err != nil || len(records) != 1 {
			t.Fatalf("read pending handover: %+v %v", records, err)
		}
		for _, listener := range rig.listeners {
			go func() {
				<-start
				_, err := runTakeoverPass(t.Context(), listener.cfg, records[0])
				results <- err
			}()
		}
	}
	close(start)
	for range 4 {
		if err := testwait.Receive(t, "a concurrent handover notice publish", results); err != nil {
			t.Fatal(err)
		}
	}
	lane := "notifications.envoy.notice._." + successor
	var last bus.StoredMessage
	var notices []bus.StoredMessage
	for range roles {
		stored, err := rig.client().NextStoredMessage(testwait.Context(t), lane, last.Sequence+1)
		if err != nil {
			t.Fatalf("read the pending notice of each role: %v", err)
		}
		letter := requireNoticeIdentity(t, stored)
		if !strings.Contains(letter.Payload, previous) || strings.Contains(letter.Payload, "notice-role-") {
			t.Fatalf("pending notice names the wrong facts: %s", letter.Payload)
		}
		last, notices = stored, append(notices, stored)
	}
	if _, err := rig.client().NextStoredMessage(t.Context(), lane, last.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("two listeners stored another pending notice of a role: %v", err)
	}
	if copies := storedEnvelopes(t, rig.client(), contracts.LegacyAgentSubject(successor)); len(copies) != 0 {
		t.Fatalf("pending notice also stored on the agent subject: %+v", copies)
	}
	requireSessionNotice(t, rig.client(), successor, notices...)
}

func TestTwoPendingHandoverRecordsMintDifferentNoticeIDs(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
	const previous, successor = "ses_notice_pair_previous", "ses_notice_pair_successor"
	at := time.Now()
	var first bus.StoredMessage
	var before contracts.Envelope
	for i, listener := range rig.listeners {
		if err := tellHandoverPending(t.Context(), listener.cfg, "notice-pair-role", previous, successor, at, at.Add(handoverRecordLife)); err != nil {
			t.Fatal(err)
		}
		stored, err := rig.client().LastStoredMessage(t.Context(), "notifications.envoy.notice._."+successor)
		if err != nil {
			t.Fatal(err)
		}
		notice := requireNoticeIdentity(t, stored)
		if i == 0 {
			first, before = stored, notice
			record, err := rig.client().LastStoredMessage(t.Context(), bus.HandoverNoticeSubject("notice-pair-role", previous, successor))
			if err != nil {
				t.Fatal(err)
			}
			if err := rig.client().JS().DeleteMsg(bus.Stream, record.Sequence); err != nil {
				t.Fatal(err)
			}
		} else if stored.Sequence == first.Sequence || stored.MsgID == first.MsgID || notice.EventID == before.EventID || notice.DedupeKey == before.DedupeKey {
			t.Fatalf("new record of the same pair reused notice ids: %+v %s; first %+v %s", notice, stored.MsgID, before, first.MsgID)
		}
	}
}

func TestRecordedNoticesKeepTheirIdentityWhenTheLaneStartsStoring(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testRecordedNoticesKeepTheirIdentityWhenTheLaneStartsStoring)
}

func testRecordedNoticesKeepTheirIdentityWhenTheLaneStartsStoring(t *testing.T, options ...bus.ConnectOption) {
	for _, kind := range []string{"kept letter", "pending handover"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newHourRigOn(t, testnats.URL(t), options...)
			const role, sender = "notice-capture-repeat", "ses_notice_capture_repeat"
			firstPublish := rig.listeners[0].cfg.publishDeadLetter
			rig.listeners[0].cfg.publishDeadLetter = func(ctx context.Context, subject string, notice contracts.Envelope, msgID string) error {
				if err := firstPublish(ctx, subject, notice, msgID); err != nil {
					return err
				}
				return bus.ErrUnacknowledged
			}
			var send func(*hourListener) error
			if kind == "kept letter" {
				item := listenerCopy(role, sender, "the kept message")
				kept, err := keepRoleMessage(rig.listeners[0].cfg, role, item, bus.Keep{})
				if err != nil {
					t.Fatal(err)
				}
				stored := storedKeptCopy(t, rig.client(), role, kept.sequence)
				rig.holdClock(stored.Time.Add(2 * time.Hour))
				send = func(listener *hourListener) error { return walkNoticeRole(t, listener.cfg, role, rig.now) }
			} else {
				at := time.Now()
				send = func(listener *hourListener) error {
					return tellHandoverPending(t.Context(), listener.cfg, role, "ses_notice_repeat_previous", sender, at, at.Add(handoverRecordLife))
				}
			}
			if err := send(rig.listeners[0]); err == nil {
				t.Fatal("lost acknowledgement unexpectedly succeeded")
			}
			first, err := rig.client().LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(sender))
			if err != nil {
				t.Fatal(err)
			}
			before := requireNoticeIdentity(t, first)
			lines := linesIn(rig.listeners[0].harness.logs.String(), agentSubjectNoticeLine, map[string]any{"event_id": before.EventID, "session_id": sender})
			if len(lines) != 1 || lines[0]["error"] == nil {
				t.Fatalf("a notice on the agent subject whose acknowledgement was lost is named by %v, want one line with the error", lines)
			}
			notStored := rig.listeners[0].cfg
			notStored.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
				return bus.ErrSubjectNotDeployed
			}
			path := sessionNoticePath{subject: first.Subject, session: sender}
			if err := path.publish(t.Context(), notStored, before, first.MsgID); !notSent(err) {
				t.Fatalf("the unsent notice returned %v, want a not-sent error", err)
			}
			if lines := linesIn(rig.listeners[0].harness.logs.String(), agentSubjectNoticeLine, map[string]any{"event_id": before.EventID, "session_id": sender}); len(lines) != 1 {
				t.Fatalf("an unsent notice added a sent line: %v", lines)
			}
			addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
			rig.holdClock(rig.now().Add(bus.KeptRoleClaimWindow + time.Second))
			publish := rig.listeners[1].cfg.publishDeadLetter
			rig.listeners[1].cfg.publishDeadLetter = func(ctx context.Context, subject string, notice contracts.Envelope, msgID string) error {
				if subject != "notifications.envoy.notice._."+sender || notice.EventID != before.EventID || notice.DedupeKey != before.DedupeKey || msgID != first.MsgID {
					t.Errorf("repeat changed its recorded identity or missed the new lane: %s %+v %s; first %+v %s", subject, notice, msgID, before, first.MsgID)
				}
				return publish(ctx, subject, notice, msgID)
			}
			if err := send(rig.listeners[1]); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.client().LastStoredMessage(t.Context(), "notifications.envoy.notice._."+sender); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("capture change stored the repeat again: %v", err)
			}
			requireSessionNotice(t, rig.client(), sender, first)
		})
	}
}

func newNoticeGateRig(t *testing.T, gateOn bool) (*hourRig, listenerDeliveryHandlerConfig) {
	t.Helper()
	if !gateOn {
		rig := newHourRig(t)
		return rig, rig.listeners[0].cfg
	}
	url := testnats.URL(t)
	provisionOriginSizeNoticeStream(t, url)
	rig := newHourRigOn(t, url, originSizeGateOnOptions()...)
	cfg := rig.listeners[0].cfg
	enableOriginSizeNoticeAdmission(t, &cfg, rig.client())
	return rig, cfg
}

func noticeGateName(gateOn bool) string {
	if gateOn {
		return "gate on"
	}
	return "gate off"
}

func requirePermittedNotice(t *testing.T, stored bus.StoredMessage) {
	t.Helper()
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil || header.Get(bus.ControllerDeliveryEpochHeader) == "" {
		t.Fatalf("the notice at %d on %s carries no delivery epoch, so no permit admitted it: %v", stored.Sequence, stored.Subject, err)
	}
}

func requireGateOffNoticeRefused(t *testing.T, client *bus.Client, logs string, item contracts.Envelope, subjects ...string) {
	t.Helper()
	for _, subject := range subjects {
		if _, err := client.LastStoredMessage(t.Context(), subject); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("with the gate off, %s holds a notice or could not be read: %v", subject, err)
		}
	}
	lines := linesIn(logs, originCopyTooLargeLine, map[string]any{"event_id": item.EventID, "source_session": item.SourceSession})
	if len(lines) != 1 {
		t.Fatalf("with the gate off, the ending logged %d lines, want 1:\n%s", len(lines), logs)
	}
	refusal, _ := lines[0]["dead_letter_refused"].(string)
	messageID, _ := lines[0]["dead_letter_message_id"].(string)
	if lines[0]["level"] != "ERROR" || !strings.Contains(refusal, "requires controller delivery admission") || messageID == "" {
		t.Fatalf("with the gate off, the ending is %v, want ERROR with the admission refusal and the notice's message id", lines[0])
	}
}

func TestAnUnkeptOriginLetterUsesAFreshWriterID(t *testing.T) {
	t.Parallel()
	for _, gateOn := range []bool{true, false} {
		t.Run(noticeGateName(gateOn), func(t *testing.T) {
			t.Parallel()
			rig, cfg := newNoticeGateRig(t, gateOn)
			addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
			item := listenerCopy("notice-origin", "ses_notice_origin", "not quoted")
			ended := endedOriginCopy{path: originCopyLane, role: "notice-origin", origin: item.Topic, item: item, refusal: errors.New("too large")}
			lane := "notifications.envoy.notice._." + item.SourceSession
			if !gateOn {
				if err := ended.end(t.Context(), cfg); err != nil {
					t.Fatal(err)
				}
				requireGateOffNoticeRefused(t, rig.client(), rig.listeners[0].harness.logs.String(), item, lane, contracts.LegacyAgentSubject(item.SourceSession))
				return
			}
			for range 2 {
				if err := ended.end(t.Context(), cfg); err != nil {
					t.Fatal(err)
				}
			}
			first, err := rig.client().NextStoredMessage(t.Context(), lane, 0)
			if err != nil {
				t.Fatal(err)
			}
			a := requireNoticeIdentity(t, first)
			second, err := rig.client().NextStoredMessage(t.Context(), lane, first.Sequence+1)
			if err != nil {
				t.Fatal(err)
			}
			b := requireNoticeIdentity(t, second)
			if a.EventID == b.EventID || a.DedupeKey == b.DedupeKey || first.MsgID == second.MsgID {
				t.Fatal("two unkept letters reused ids")
			}
			requirePermittedNotice(t, first)
			requirePermittedNotice(t, second)
			if extra, err := rig.client().NextStoredMessage(t.Context(), lane, second.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("two endings stored more than two notices: %+v, %v", extra, err)
			}
		})
	}
}

func TestAnUnkeptLetterKeepsItsIdentityOffTheNoticeLane(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sender string
		storesLane   bool
		warn         bool
	}{
		{"no lane", "ses_notice_without_lane", false, false},
		{"session outside the lane's alphabet", "legacy:notice", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, gateOn := range []bool{true, false} {
				t.Run(noticeGateName(gateOn), func(t *testing.T) {
					t.Parallel()
					rig, cfg := newNoticeGateRig(t, gateOn)
					if row.storesLane {
						addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
					}
					item := listenerCopy("notice-origin", row.sender, "not quoted")
					ended := endedOriginCopy{path: originCopyLane, role: "notice-origin", origin: item.Topic, item: item, refusal: errors.New("too large")}
					if !gateOn {
						if err := ended.end(t.Context(), cfg); err != nil {
							t.Fatal(err)
						}
						requireGateOffNoticeRefused(t, rig.client(), rig.listeners[0].harness.logs.String(), item, contracts.LegacyAgentSubject(row.sender))
						return
					}
					for range 2 {
						if err := ended.end(t.Context(), cfg); err != nil {
							t.Fatal(err)
						}
					}
					stored, err := rig.client().LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(row.sender))
					if err != nil {
						t.Fatal(err)
					}
					var letter contracts.Envelope
					if err := json.Unmarshal(stored.Data, &letter); err != nil {
						t.Fatal(err)
					}
					want := "envoy.dead-letter.origin." + id.Keyed("role notice-origin\x00"+item.EventID)
					if stored.MsgID != want || letter.DedupeKey != want || letter.EventID != id.Keyed(want) {
						t.Fatalf("agent fallback changed the old identity: %q %+v, want %s", stored.MsgID, letter, want)
					}
					if _, err := rig.client().NextStoredMessage(t.Context(), stored.Subject, stored.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
						t.Fatalf("unkept fallback repeat stored another letter: %v", err)
					}
					requirePermittedNotice(t, stored)
					lines := linesIn(rig.listeners[0].harness.logs.String(), agentSubjectNoticeLine, map[string]any{"event_id": letter.EventID, "session_id": row.sender})
					if len(lines) != 2 {
						t.Fatalf("two fallback sends logged %d lines, want 2", len(lines))
					}
					for _, line := range lines {
						if row.warn && (line["level"] != "WARN" || line["reason"] == nil) || !row.warn && line["level"] != "INFO" {
							t.Fatalf("fallback log omits its level or reason: %+v", line)
						}
					}
				})
			}
		})
	}
}

func retireStreamSubject(t *testing.T, js nats.JetStreamContext, subject string) {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	config := info.Config
	config.Subjects = slices.DeleteFunc(slices.Clone(config.Subjects), func(kept string) bool { return kept == subject })
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatalf("retire %s: %v", subject, err)
	}
}
