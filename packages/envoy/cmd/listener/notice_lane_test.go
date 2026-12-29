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
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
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
	if reason := bus.LaneMessageRefusal(stored); reason != "" {
		t.Fatalf("notice fails the lane reader's rule: %s", reason)
	}
	return letter
}
func walkNoticeRole(t *testing.T, cfg listenerDeliveryHandlerConfig, role string, now func() time.Time) error {
	t.Helper()
	lane := keptLane{role: role}
	head, err := readKeptLaneHead(t.Context(), cfg.client, lane)
	if err != nil {
		return err
	}
	_, err = walkKeptRole(t.Context(), cfg, lane, "", session.SessionEntry{}, head, now, reportsInline)
	return err
}

func requireSessionNotice(t *testing.T, client *bus.Client, session string, stored bus.StoredMessage) {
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
	messages, err := subscription.Fetch(1, nats.MaxWait(listenerWaitBound(t)))
	if err != nil || len(messages) != 1 || string(messages[0].Data) != string(stored.Data) {
		t.Fatalf("session %s received %v (%v), want the notice at %d", session, messages, err, stored.Sequence)
	}
	if err := messages[0].AckSync(); err != nil {
		t.Fatal(err)
	}
	info, err := subscription.ConsumerInfo()
	if err != nil || info == nil || info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("session has another pending copy: %+v %v", info, err)
	}
}

func TestNoticesFollowTheStreamsCurrentCapture(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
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
		stored, _, err := readKeptRoleAt(t.Context(), rig.client(), role, kept.sequence)
		if err != nil {
			t.Fatal(err)
		}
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
		if phase == "added" {
			requireNoticeIdentity(t, letter)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(letter.Data, &envelope); err != nil || envelope.SourceEventID != item.EventID {
			t.Fatalf("%s: stored notice %+v (%v), want source event %s", phase, envelope, err, item.EventID)
		}
		if phase != "added" && len(linesIn(listener.harness.logs.String(), "listener stored a notice on an agent subject", map[string]any{"event_id": envelope.EventID, "session_id": sender})) != 1 {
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
		if phase != "added" && len(linesIn(listener.harness.logs.String(), "listener stored a notice on an agent subject", map[string]any{"event_id": notice.EventID, "session_id": pendingSender})) != 1 {
			t.Fatalf("%s: missing pending notice fallback line:\n%s", phase, listener.harness.logs.String())
		}
		requireSessionNotice(t, rig.client(), pendingSender, pending)
	}
}

func TestAKeptNoticeRecordsItsIDsBeforePublishingAndReusesThem(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
	const role, sender = "notice-record", "ses_notice_record"
	item := listenerCopy(role, sender, "the kept message")
	item.DedupeKey = strings.Repeat("k", 100000)
	ack, err := rig.client().PublishStoredAck(t.Context(), (keptLane{role: role}).subject(), item, bus.KeptMsgID("long-key-fixture", role))
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := readKeptRoleAt(t.Context(), rig.client(), role, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	rig.holdClock(stored.Time.Add(2 * time.Hour))
	var first contracts.Envelope
	var firstID string
	for i, listener := range rig.listeners {
		publish := listener.cfg.publishDeadLetter
		listener.cfg.publishDeadLetter = func(ctx context.Context, subject string, letter contracts.Envelope, msgID string) error {
			cursor, err := listener.harness.client.ReadKeptRoleCursor(ctx, role)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(cursor.Cursor)
			for _, value := range []string{strings.TrimPrefix(msgID, "notice.kept."), letter.EventID, letter.DedupeKey} {
				if !strings.Contains(string(body), value) {
					t.Fatalf("notice id %q is absent from the record before publish: %s", value, body)
				}
			}
			if i == 0 {
				first, firstID = letter, msgID
			} else if letter.EventID != first.EventID || letter.DedupeKey != first.DedupeKey || msgID != firstID {
				t.Fatalf("second listener minted new notice ids: %+v %s; first %+v %s", letter, msgID, first, firstID)
			}
			if err := publish(ctx, subject, letter, msgID); err != nil {
				return err
			}
			if i == 0 {
				return errors.New("the acknowledgement was lost")
			}
			return nil
		}
		err := walkNoticeRole(t, listener.cfg, role, rig.now)
		if i == 0 && err == nil || i == 1 && err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
		rig.holdClock(rig.now().Add(bus.KeptRoleClaimWindow + time.Second))
	}
	lane := "notifications.envoy.notice._." + sender
	letter, err := rig.client().LastStoredMessage(t.Context(), lane)
	if err != nil {
		t.Fatal(err)
	}
	envelope := requireNoticeIdentity(t, letter)
	if !strings.Contains(envelope.Payload, "The key of the message is "+strings.Repeat("k", 1024)+".") || len(letter.Data) >= 16<<10 {
		t.Fatalf("notice does not keep exactly the first 1024 key bytes within 16 KiB: %d bytes\n%s", len(letter.Data), envelope.Payload)
	}
	if _, err := rig.client().NextStoredMessage(t.Context(), lane, letter.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("repeat stored another notice: %v", err)
	}
	requireSessionNotice(t, rig.client(), sender, letter)
}

func TestTwoRecordsOfTheSameMessageMintDifferentNoticeIDs(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
	const sender = "ses_notice_distinct"
	item := listenerCopy("notice-distinct", sender, "same publication")
	var first bus.StoredMessage
	var previous contracts.Envelope
	for _, role := range []string{"notice-distinct-a", "notice-distinct-b"} {
		kept, err := keepRoleMessage(rig.listeners[0].cfg, role, item, bus.Keep{})
		if err != nil {
			t.Fatal(err)
		}
		stored, _, err := readKeptRoleAt(t.Context(), rig.client(), role, kept.sequence)
		if err != nil {
			t.Fatal(err)
		}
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
	roles := []string{"notice-role-a", "notice-role-b"}
	for _, listener := range rig.listeners {
		listener.cfg.known = openKnownSessionsOn(t, listener.harness.client.Conn, time.Now)
		publish := listener.cfg.publishDeadLetter
		listener.cfg.publishDeadLetter = func(ctx context.Context, subject string, notice contracts.Envelope, msgID string) error {
			recorded := slices.ContainsFunc(roles, func(role string) bool {
				record, err := listener.harness.client.LastStoredMessage(ctx, "notifications.envoy.takeover.notice."+role+"."+previous+"."+successor)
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
	for range roles {
		stored, err := rig.client().NextStoredMessage(testwait.Context(t), lane, last.Sequence+1)
		if err != nil {
			t.Fatalf("read the pending notice of each role: %v", err)
		}
		letter := requireNoticeIdentity(t, stored)
		if !strings.Contains(letter.Payload, previous) || strings.Contains(letter.Payload, "notice-role-") {
			t.Fatalf("pending notice names the wrong facts: %s", letter.Payload)
		}
		last = stored
	}
	if _, err := rig.client().NextStoredMessage(t.Context(), lane, last.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("two listeners stored another pending notice of a role: %v", err)
	}
	if copies := storedEnvelopes(t, rig.client(), contracts.LegacyAgentSubject(successor)); len(copies) != 0 {
		t.Fatalf("pending notice also stored on the agent subject: %+v", copies)
	}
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
			record, err := rig.client().LastStoredMessage(t.Context(), "notifications.envoy.takeover.notice.notice-pair-role."+previous+"."+successor)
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
	for _, kind := range []string{"kept letter", "pending handover"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newHourRig(t)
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
				stored, _, err := readKeptRoleAt(t.Context(), rig.client(), role, kept.sequence)
				if err != nil {
					t.Fatal(err)
				}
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

func TestAnUnkeptOriginLetterUsesAFreshWriterID(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
	item := listenerCopy("notice-origin", "ses_notice_origin", "not quoted")
	ended := endedOriginCopy{path: originCopyLane, role: "notice-origin", origin: item.Topic, item: item, refusal: errors.New("too large")}
	for range 2 {
		if err := ended.end(t.Context(), rig.listeners[0].cfg); err != nil {
			t.Fatal(err)
		}
	}
	lane := "notifications.envoy.notice._." + item.SourceSession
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
			rig := newHourRig(t)
			if row.storesLane {
				addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
			}
			item := listenerCopy("notice-origin", row.sender, "not quoted")
			ended := endedOriginCopy{path: originCopyLane, role: "notice-origin", origin: item.Topic, item: item, refusal: errors.New("too large")}
			for range 2 {
				if err := ended.end(t.Context(), rig.listeners[0].cfg); err != nil {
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
			lines := linesIn(rig.listeners[0].harness.logs.String(), "listener stored a notice on an agent subject", map[string]any{"event_id": letter.EventID, "session_id": row.sender})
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
}
