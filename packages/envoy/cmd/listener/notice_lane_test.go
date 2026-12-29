package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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
		if err := drainKeptRole(t.Context(), listener.cfg, role, rig.now); err != nil {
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
	}
}

func TestAKeptNoticeRecordsItsIDsBeforePublishingAndReusesThem(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
	const role, sender = "notice-record", "ses_notice_record"
	item := listenerCopy(role, sender, "the kept message")
	item.DedupeKey = strings.Repeat("k", 100000)
	kept, err := keepRoleMessage(rig.listeners[0].cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := readKeptRoleAt(t.Context(), rig.client(), role, kept.sequence)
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
		err := drainKeptRole(t.Context(), listener.cfg, role, rig.now)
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

func TestPendingHandoverNoticeIsSharedByTwoRolesAndTwoListeners(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
	const previous, successor = "ses_notice_previous", "ses_notice_successor"
	at := time.Now()
	for _, role := range []string{"notice-role-a", "notice-role-b"} {
		for _, listener := range rig.listeners {
			if err := publishHandover(t.Context(), listener.cfg, role, previous, successor); err != nil {
				t.Fatal(err)
			}
			if err := tellHandoverPending(t.Context(), listener.cfg, role, previous, successor, at, at.Add(handoverRecordLife)); err != nil {
				t.Fatal(err)
			}
		}
	}
	lane := "notifications.envoy.notice._." + successor
	stored, err := rig.client().NextStoredMessage(testwait.Context(t), lane, 0)
	if err != nil {
		t.Fatal(err)
	}
	letter := requireNoticeIdentity(t, stored)
	if !strings.Contains(letter.Payload, previous) || strings.Contains(letter.Payload, "notice-role-") {
		t.Fatalf("pending notice names the wrong facts: %s", letter.Payload)
	}
	if _, err := rig.client().NextStoredMessage(t.Context(), lane, stored.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("two roles and listeners stored another pending notice: %v", err)
	}
	if copies := storedEnvelopes(t, rig.client(), contracts.LegacyAgentSubject(successor)); len(copies) != 0 {
		t.Fatalf("pending notice also stored on the agent subject: %+v", copies)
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
