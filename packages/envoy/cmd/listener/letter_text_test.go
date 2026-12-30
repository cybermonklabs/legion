package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type letterText struct {
	hides    []string
	role     bool
	received bool
	shorter  bool
}

func requireLetterText(t *testing.T, letter contracts.Envelope, want letterText) {
	t.Helper()
	body, err := json.Marshal(letter)
	if err != nil {
		t.Fatalf("marshal the letter: %v", err)
	}
	for _, session := range want.hides {
		if strings.Contains(string(body), session) {
			t.Errorf("the letter gives the id of %s, which its reader did not address:\n%s", session, body)
		}
	}
	said := strings.ToLower(letter.PayloadSummary + "\n" + letter.Payload)
	if named := strings.Contains(said, "envoy_role_get"); named != want.role {
		t.Errorf("the letter names envoy_role_get: %t, want %t:\n%s", named, want.role, letter.Payload)
	}
	if strings.Contains(said, "look there") {
		t.Errorf("the letter sends its reader to look in another session:\n%s", letter.Payload)
	}
	if !strings.Contains(said, "new key") {
		t.Errorf("the letter does not ask for a new key:\n%s", letter.Payload)
	}
	if shorter := strings.Contains(said, "shorter message"); shorter != want.shorter {
		t.Errorf("the letter asks for a shorter message: %t, want %t:\n%s", shorter, want.shorter, letter.Payload)
	}
	for _, phrase := range []string{"may have re", "may repeat an earlier one"} {
		if says := strings.Contains(said, phrase); says != want.received {
			t.Errorf("the letter says %q: %t, want %t:\n%s\n%s", phrase, says, want.received, letter.PayloadSummary, letter.Payload)
		}
	}
}

func TestAKeptMessagesLetterGivesNoOtherSessionsID(t *testing.T) {
	t.Parallel()
	const (
		role, holder, former, sender = "letter-text", "ses_letter_holder", "ses_letter_former", "ses_letter_sender"
		sequence, taken              = 7, 3
	)
	steer, unreadable := `{"delivery":{"mode":"steer"}}`, `{"delivery":{"mode":7}}`
	claimed := func(reason string) bus.KeptRoleCursor {
		return bus.KeptRoleCursor{Kept: sequence - 1, Claiming: sequence, DeadLetter: reason}
	}
	unclaimed, past := bus.KeptRoleCursor{Kept: sequence - 1}, time.Hour+time.Minute
	for _, row := range []struct {
		name     string
		holder   string
		key      func(own string) string
		payload  string
		cursor   bus.KeptRoleCursor
		at       time.Duration
		taken    bool
		again    bool
		keepFor  time.Duration
		attempt  bool
		reason   rolenotice.Reason
		received bool
		daemon   bool
	}{
		{name: "no session holds the role in the hour", cursor: unclaimed, at: past, reason: rolenotice.Expired},
		{name: "no session holds the role in the hour, and a daemon sent it", daemon: true, cursor: unclaimed, at: past, reason: rolenotice.Expired},
		{name: "no session holds the role, and the copy came from a former holder", cursor: unclaimed, at: past, taken: true, reason: rolenotice.Expired, received: true},
		{name: "no session holds the role, and an earlier copy was handed over or has ended", cursor: unclaimed, at: past, again: true, reason: rolenotice.Expired, received: true},
		{name: "an earlier copy ended after a publish attempt", cursor: unclaimed, at: past, again: true, attempt: true, reason: rolenotice.Expired, received: true},
		{name: "no session holds the role, and the sender's own key holds the mark of a repeat", cursor: unclaimed, at: past, key: func(own string) string { return own + ":" + bus.KeptRoleSubject(role) + ":after:5" }, reason: rolenotice.Expired},
		{name: "no session holds the role, and the copy came from a former holder with no key", cursor: unclaimed, at: past, taken: true, key: func(string) string { return "" }, reason: rolenotice.Expired, received: true},
		{name: "the holder does not take it in the hour", holder: holder, cursor: unclaimed, at: past, reason: rolenotice.Expired},
		{name: "the holder does not take it in the hour, and the copy came from a former holder", holder: holder, cursor: unclaimed, at: past, taken: true, reason: rolenotice.Expired, received: true},
		{name: "the holder does not take its delivery mode", holder: holder, payload: steer, cursor: unclaimed, at: time.Minute, reason: rolenotice.DeliveryMode},
		{name: "the holder does not take its delivery mode, and a forward went out", holder: holder, payload: steer, cursor: claimed(""), at: time.Minute, reason: rolenotice.DeliveryMode, received: true},
		{name: "its delivery mode cannot be read", holder: holder, payload: unreadable, cursor: unclaimed, at: time.Minute, reason: rolenotice.DeliveryMode},
		{name: "its forward was not confirmed", cursor: claimed(""), at: past, reason: rolenotice.Expired, received: true},
		{name: "its forward was not confirmed, and a session holds the role", holder: holder, cursor: claimed(""), at: past, reason: rolenotice.Expired, received: true},
		{name: "no session holds the role after three hours, and the copy came from a former holder", cursor: unclaimed, at: 2*time.Hour + past, taken: true, keepFor: 3 * time.Hour, reason: rolenotice.Expired, received: true},
		{name: "the holder does not take it in three hours", holder: holder, cursor: unclaimed, at: 2*time.Hour + past, keepFor: 3 * time.Hour, reason: rolenotice.Expired},
		{name: "its forward was not confirmed in three hours", cursor: claimed(""), at: 2*time.Hour + past, keepFor: 3 * time.Hour, reason: rolenotice.Expired, received: true},
		{name: "its key names another role's withdrawn forward", holder: holder, cursor: claimed("key_conflict"), at: time.Minute, reason: rolenotice.KeyConflict},
		{name: "its key names another role's withdrawn forward, and a forward went out", holder: holder, cursor: claimed("key_conflict_unconfirmed"), at: time.Minute, reason: rolenotice.KeyConflict, received: true},
		{name: "it is too large with its header", holder: holder, cursor: claimed("too_large"), at: time.Minute, reason: rolenotice.TooLarge},
		{name: "it is too large with its header, and the copy came from a former holder", holder: holder, cursor: claimed("too_large"), at: time.Minute, taken: true, reason: rolenotice.TooLarge, received: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := listenerCopy(role, sender, "the message")
			item.Payload = row.payload
			if row.key != nil {
				item.DedupeKey = row.key(item.DedupeKey)
			}
			if row.daemon {
				item.SourceSession = daemonSession
			}
			stored := bus.StoredMessage{Sequence: sequence, Time: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC), MsgID: bus.KeptMsgID(item.DedupeKey, role),
				Keep: bus.Keep{Origin: contracts.RoleTopicPrefix + role, For: row.keepFor, Receipts: row.daemon}}
			if row.taken {
				stored.MsgID, stored.Keep.Origin = takenFrameMsgID(item.DedupeKey, role, taken), formSubject(t, "PRIV", former)
				item.DedupeKey = takenFrameDedupeKey(item.DedupeKey, item.Source, taken)
			}
			if row.attempt {
				stored.MsgID += ":attempt:2"
			}
			if row.again {
				stored.MsgID += ":after:5"
			}
			stored.Data = marshalListenerEnvelope(t, item)
			verdict := judgeKeptRoleCopy(listenerDeliveryHandlerConfig{}, role, row.holder, session.SessionEntry{Capabilities: []string{"btw"}}, stored,
				keptCopyClaimOf(row.cursor, sequence), func() time.Time { return stored.Time.Add(row.at) }, func(bus.MsgKey, string) bool { return false })
			if verdict.step != keptCopyDeadLetter || verdict.drop.Reason != row.reason {
				t.Fatalf("the copy is judged %+v, want a dead letter for %s", verdict, row.reason)
			}
			letter, msgID := keptRoleDeadLetter(role, stored, verdict.item, verdict.at, verdict.drop)
			requireLetterText(t, letter, letterText{hides: []string{holder, former}, role: true, received: row.received, shorter: row.reason == rolenotice.TooLarge})
			if row.keepFor != 0 && (!strings.Contains(letter.PayloadSummary, "its three hours ended") || !strings.Contains(letter.Payload, "he three hours ended")) {
				t.Errorf("the letter of a message kept for three hours does not say that they ended:\n%s\n%s", letter.PayloadSummary, letter.Payload)
			}
			if want := "envoy.dead-letter.letter-text.7"; row.daemon && (letter.Topic != "notifications.legion.EXAMPLE.reports" || msgID != want || letter.DedupeKey != want || letter.EventID != id.Keyed(want)) {
				t.Errorf("the daemon's report goes to %s with message id %q, key %q and event id %q, want its report subject, %q and its keyed id: a listener of another build sends the same report", letter.Topic, msgID, letter.DedupeKey, letter.EventID, want)
			}
		})
	}
}

func requireOriginLetter(t *testing.T, letter contracts.Envelope, sentTo string, want letterText) {
	t.Helper()
	want.shorter = true
	requireLetterText(t, letter, want)
	if dropped := strings.Contains(letter.PayloadSummary+"\n"+letter.Payload, "dropped"); dropped == want.received {
		t.Errorf("the letter says that Envoy dropped the message: %t, want %t:\n%s\n%s", dropped, !want.received, letter.PayloadSummary, letter.Payload)
	}
	if key := rolenotice.KeyPrefix + "origin." + id.Keyed(sentTo+"\x00"+letter.SourceEventID); letter.DedupeKey != key {
		t.Errorf("the letter of %s, sent to %s, has the key %q, want %q: a listener of another build sends the same letter under it", letter.SourceEventID, sentTo, letter.DedupeKey, key)
	}
}

func refuseCopiesOf(cfg *listenerDeliveryHandlerConfig, origin, payload string) {
	publish := cfg.keepPublish
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		if item.Payload == payload {
			return bus.StoredAck{}, &bus.OriginTooLargeError{MessageTooLargeError: bus.MessageTooLargeError{Size: 2, MaxPayload: 1}, Origin: origin}
		}
		return publish(ctx, subject, item, msgID, keep)
	}
}

func TestASecondHandOversLetterNamesTheSessionTheSenderAddressed(t *testing.T) {
	t.Parallel()
	const role, first, second, third, sender = "letter-hops", "ses_letter_first", "ses_letter_second", "ses_letter_third", "ses_letter_hop_sender"
	rig := newSizedRig(t)
	subject := formSubject(t, "INFRA", first)
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(first), "letter-hops-"+id.New())
	item.SourceSession, item.Payload = sender, "the message of two hops"
	rig.store(t, subject, item, item.DedupeKey, "")
	rig.handOver(t, role, first, second)
	if copies := storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(second)); len(copies) != 1 || copies[0].item.EventID != item.EventID {
		t.Fatalf("UNKNOWN: the first successor holds %+v, want the message", copies)
	}
	refuseCopiesOf(&rig.cfg, subject, item.Payload)
	rig.handOver(t, role, second, third)
	letters := sentTo(t, rig.harness.client, sender)
	if len(letters) != 1 || letters[0].SourceEventID != item.EventID {
		t.Fatalf("the sender has the letters %+v, want one of %s", letters, item.EventID)
	}
	requireOriginLetter(t, letters[0], "session "+second, letterText{hides: []string{second, third}, received: true})
	if said := letters[0].PayloadSummary; !strings.Contains(said, "to session "+first+":") {
		t.Errorf("the letter's summary is %q, want it to name %s, which the sender addressed", said, first)
	}
	if !strings.Contains(letters[0].Payload, "Session "+first+", or a session that replaced it, may have received the message.") {
		t.Errorf("the letter does not say that a session that replaced %s may have the message:\n%s", first, letters[0].Payload)
	}
}

// TestTheLetterOfACopyThatLostItsAddresseeNamesNoSession holds a direct message that is handed over more
// than once. Its first copy fits only without the header that says where the message was first published, and
// the next copy that fits gives the first copy's own subject there. Where the last copy is too large, the letter
// names no session: the sender may not see one that only received a copy.
func TestTheLetterOfACopyThatLostItsAddresseeNamesNoSession(t *testing.T) {
	t.Parallel()
	const role, sender, addressed = "letter-lost", "ses_lost_sender", "ses_lost_addressed"
	short := func(name string) string { return "ses_lost_" + name }
	long := func(name string, length int) string { return short(name) + "_" + strings.Repeat("x", length) }
	for _, row := range []struct {
		name string
		hops []string
	}{
		{"at the second hand-over", []string{short("second"), long("third", 150)}},
		{"after a copy that names the second session as the one addressed", []string{long("second", 150), short("third"), long("fourth", 400)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSizedRig(t)
			own, first := contracts.LegacyAgentSubject(addressed), contracts.LegacyAgentSubject(row.hops[0])
			item := listenerTestEnvelope(own, "letter-lost-"+id.New())
			item.SourceSession, item.EventID = sender, id.New()
			copied := item
			copied.Topic, copied.DedupeKey, copied.Payload = first, takenFrameDedupeKey(item.DedupeKey, item.Source, 1), sizedPayload(1)
			header := natsgo.Header{natsgo.MsgIdHdr: {handedOverMsgID(row.hops[0], item.EventID)}}
			item.Payload = sizedPayload(1 + sizedCap - len(mustJSON(t, copied)) - bus.MessageBytes(&natsgo.Msg{Header: header}))
			rig.store(t, own, item, item.DedupeKey, "")

			holder := addressed
			for at, successor := range row.hops {
				rig.handOver(t, role, holder, successor)
				holder = successor
				if at == len(row.hops)-1 {
					break
				}
				raw, want := rawCopy(t, rig.harness.client, contracts.LegacyAgentSubject(successor), item.EventID), ""
				if at > 0 {
					want = contracts.LegacyAgentSubject(row.hops[at-1])
				}
				origin, msgID := raw.Header.Get(native.HeaderOriginSubject), raw.Header.Get(natsgo.MsgIdHdr)
				if origin != want || msgID != handedOverMsgID(successor, item.EventID) {
					t.Fatalf("UNKNOWN: the copy to %s has the message id %q and says that the message was first published on %q, want a hand-over's id and %q, so the row tests nothing", successor, msgID, origin, want)
				}
			}

			letters := sentTo(t, rig.harness.client, sender)
			if len(letters) != 1 || letters[0].SourceEventID != item.EventID {
				t.Fatalf("the sender has the letters %+v, want one of %s", letters, item.EventID)
			}
			requireOriginLetter(t, letters[0], "session "+row.hops[len(row.hops)-2], letterText{hides: row.hops, received: true})
			if said := letters[0].PayloadSummary; !strings.Contains(said, "to a session:") {
				t.Errorf("the letter's summary is %q, want it to say that the message was sent to a session", said)
			}
			if !strings.Contains(letters[0].Payload, "The session that the message was sent to, or a session that replaced it, may have received the message.") {
				t.Errorf("the letter does not say that the session it was sent to, or one that replaced it, may have the message:\n%s", letters[0].Payload)
			}
			if lines := linesIn(rig.harness.logs.String(), originCopyTooLargeLine, map[string]any{"level": "WARN", "path": originCopyHandover, "event_id": item.EventID, "origin_subject": first}); len(lines) != 1 {
				t.Errorf("the listener logged the ended copy with its stored origin %q %d times, want once", first, len(lines))
			}
		})
	}
}

func TestTheLetterOfARepeatedRoleMessageSaysThatAHolderMayHaveTheFirst(t *testing.T) {
	t.Parallel()
	const role, holder, sender, calibration = "letter-repeat", "ses_repeat_holder", "ses_letter_repeat_sender", 300
	rig := newSizedRig(t)
	lane, own := bus.KeptRoleSubject(role), contracts.LegacyAgentSubject(holder)
	message := func(payload int) contracts.Envelope {
		item := listenerCopy(role, sender, "the message")
		item.DedupeKey += strings.Repeat("k", 200)
		item.Payload = sizedPayload(payload)
		return item
	}
	publish := func(item contracts.Envelope) {
		coreNATSDeliveryHandler(rig.cfg)(&natsgo.Msg{Subject: contracts.RoleTopicPrefix + "PRIV." + role, Data: marshalListenerEnvelope(t, item)})
		rig.cfg.roleForwards.settled(t)
	}
	handToHolder := func() {
		claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
		if err := drainKeptRole(testwait.Context(t), rig.cfg, role, time.Now); err != nil {
			t.Fatalf("hand role %s's kept messages to %s: %v", role, holder, err)
		}
		if err := rig.harness.sessions.Delete(testwait.Context(t), holder); err != nil {
			t.Fatalf("end %s: %v", holder, err)
		}
	}
	sizes := func(on, eventID string) (sizes []int) {
		for _, stored := range storedEnvelopes(t, rig.harness.client, on) {
			if stored.item.EventID != eventID {
				continue
			}
			raw, err := rig.harness.client.JS().GetMsg(bus.Stream, stored.seq)
			if err != nil {
				t.Fatalf("read the copy at %d on %s: %v", stored.seq, on, err)
			}
			sizes = append(sizes, storedBytes(raw.Header, raw.Data))
		}
		return sizes
	}
	first := message(calibration)
	publish(first)
	handToHolder()
	publish(first)
	kept, forwarded := sizes(lane, first.EventID), sizes(own, first.EventID)
	if len(kept) != 2 || len(forwarded) != 1 || kept[1] <= max(kept[0], forwarded[0]) {
		t.Fatalf("UNKNOWN: the first message has kept copies of %v bytes and forwards of %v, want one forward and a longer copy for the repeat", kept, forwarded)
	}

	large := message(calibration + sizedCap - max(kept[0], forwarded[0]))
	publish(large)
	handToHolder()
	if got := sizes(own, large.EventID); len(got) != 1 {
		t.Fatalf("UNKNOWN: the holder has copies of %v bytes of the large message, want one", got)
	}
	publish(large)
	letters := sentTo(t, rig.harness.client, sender)
	if len(letters) != 1 || letters[0].SourceEventID != large.EventID {
		t.Fatalf("the sender has the letters %+v, want one of %s", letters, large.EventID)
	}
	requireOriginLetter(t, letters[0], "role "+role, letterText{hides: []string{holder}, role: true, received: true})
}

func TestTheLetterOfAMessageWithALongEventIDIsCutAndKeepsItsKey(t *testing.T) {
	t.Parallel()
	const role = "letter-long-event"
	item := listenerCopy(role, "ses_letter_long_sender", "the message")
	item.EventID = strings.Repeat("e", 1<<20)
	letter, key := endedOriginCopy{path: originCopyLane, role: role, origin: contracts.RoleTopicPrefix + role, item: item}.deadLetter(time.Now())
	if body := marshalListenerEnvelope(t, letter); len(body) > 4096 {
		t.Errorf("the letter is %d bytes, want at most 4096: the bus refuses a letter past its limit", len(body))
	}
	if want := rolenotice.KeyPrefix + "origin." + id.Keyed("role "+role+"\x00"+item.EventID); key != want {
		t.Errorf("the letter has the key %q, want %q, of the whole event id", key, want)
	}
}
