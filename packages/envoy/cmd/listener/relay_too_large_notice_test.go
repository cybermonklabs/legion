package main

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// relayNoticeTestIssuedAt is the issue time the rows that build a notice straight give the builder
// (tooLargeMessage), which reads no clock, so each build of one message is the same bytes.
const relayNoticeTestIssuedAt int64 = 1_800_000_000_000

// The notice of a frame too large to publish fits its own frame whatever the message it stands for
// holds. The row's message is the worst case: it takes the server's max payload to the byte, its
// topic is as long as NATS takes a subject (contracts.SubjectMaxBytes), its payload names a repo of
// nearly a megabyte, and its event id, its sender's session id and its summary are each kilobytes
// long. A notice that copied that repo whole would itself be too large to publish, and the relay
// would restart at the ack floor on the same message. The row asks that the notice still reaches
// the session within the max payload, still names the message by its stream sequence, its size
// and its topic whole, says which fields it cut, and that the later message arrives behind it. A
// role mark is no part of it: a frame with one is read against the role's claim before the relay
// publishes it (takeOverFrame), and the next row holds the notice's cut of one.
// The later message is the fence that reads the notice's settlement: the session answers it done
// after the notice, on the same connection (requireSettledBefore).
func TestTheNoticeOfAFrameTooLargeToPublishFitsWhateverTheMessageHolds(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	const sessionID = "ses_too_large_worst"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	maxPayload := int(rig.harness.client.Conn.MaxPayload())

	long := strings.Repeat("x", 4000)
	item := listenerTestEnvelope("notifications.team."+strings.Repeat("t", contracts.SubjectMaxBytes-len("notifications.team.")), "relay-too-large-worst")
	item.EventID, item.SourceSession, item.PayloadSummary = long, long, long
	fixed := len(marshalListenerEnvelope(t, item))
	item.Payload = `{"repo":"owner/` + strings.Repeat("r", maxPayload-fixed-len(`,"payload":"{\"repo\":\"owner/\"}"`)) + `"}`
	data := marshalListenerEnvelope(t, item)
	if len(data) != maxPayload || len(item.Topic) != contracts.SubjectMaxBytes {
		t.Fatalf("UNKNOWN: the message takes %d bytes on a topic of %d, want the max payload of %d on a topic of %d", len(data), len(item.Topic), maxPayload, contracts.SubjectMaxBytes)
	}
	ack, err := rig.harness.client.JS().Publish(agent, data)
	if err != nil {
		t.Fatalf("store the worst-case message: %v", err)
	}
	after, afterSeq := rig.storeEvent(t, agent)

	notice := requireEventuallyDelivered(t, standIn, noticeEventOf(t, rig, ack.Sequence), listenerWaitBound(t))
	if size := bus.MessageBytes(notice.msg); size > maxPayload {
		t.Fatalf("the notice's frame takes %d bytes against the max payload of %d", size, maxPayload)
	}
	var payload relayTooLargePayload
	if err := json.Unmarshal([]byte(notice.item.Payload), &payload); err != nil {
		t.Fatalf("decode the notice's payload: %v", err)
	}
	if payload.StreamSeq != ack.Sequence || payload.Size != maxPayload || payload.OriginalTopic != item.Topic || notice.item.Topic != item.Topic {
		t.Errorf("the notice names sequence %d, %d bytes, topic of %d bytes (envelope topic of %d); want sequence %d, %d bytes and the message's own topic of %d bytes",
			payload.StreamSeq, payload.Size, len(payload.OriginalTopic), len(notice.item.Topic), ack.Sequence, maxPayload, len(item.Topic))
	}
	if want := []string{"event_id", "source_session", "payload_summary", "repo"}; !slices.Equal(payload.Cut, want) {
		t.Errorf("the notice says it cut %v, want %v", payload.Cut, want)
	}
	if payload.Repo != "" || utf8.RuneCountInString(payload.EventID) != relayNoticeFieldRunes || !strings.HasSuffix(payload.EventID, "…") {
		t.Errorf("the notice carries repo %d bytes and an event id of %d runes, want no repo and the event id cut to %d runes with an ellipsis",
			len(payload.Repo), utf8.RuneCountInString(payload.EventID), relayNoticeFieldRunes)
	}
	requireEventuallyDelivered(t, standIn, after, listenerWaitBound(t))
	requireSettledBefore(t, rig.consumers, sessionID, ack.Sequence, afterSeq)
}

// A notice names in its cut each text of the message it does not carry as the message holds it,
// and no other (noticeTexts.cut). Each row builds the notice of a message straight
// (relayTooLargeNotice) and judges its cut against the notice it returned, read back from the
// notice's own encoding (wantNoticeCut): each text the message holds against the notice's value of
// it, the payload's for the six the payload carries and the envelope's for the holder epoch, the
// role mark and the trace id. The cut must name exactly the texts that differ, in that order, each
// by the JSON name of a field the payload or the envelope carries, so a cut that misses a change,
// names a text the notice carries whole or one the message never held, or names a field neither
// carries, fails it.
//
// The messages reach every way a notice changes a text: a message held whole, which cuts nothing;
// one whose summary spans two lines, whose event id and role mark are past the field bound and
// whose repo names an owner past GitHub's own limit; one whose topic is past what NATS takes as a
// subject, which gives way to the stored subject; one whose texts carry spaces around them, which
// the notice trims; one whose trace id is past the field bound, a text the notice's envelope
// carries; one whose payload names its repo under two keys, which no notice carries; one whose
// holder_epoch is 0, which no notice carries, since its envelope refuses an epoch below 1; and,
// under a room one byte smaller than the first build, the bare notices of three messages, one
// stored on its own topic, one stored away from it and one that carries a holder epoch, which must
// name exactly the texts each message held and the bare notice left out - the topic only where the
// stored subject is not the message's own. Each row also names the texts it stands on, the ones
// its message makes a bounded notice carry otherwise, so a notice that stops bounding a text, or a
// row whose message no longer reaches its case, fails rather than passing on an empty difference.
func TestATooLargeNoticeNamesEachFieldItCutAndNoOther(t *testing.T) {
	t.Parallel()
	const github = "notifications.github.acme.widgets.push.branch.main"
	agent := contracts.LegacyAgentSubject("ses_notice_cut")
	message := func(topic string, change func(*contracts.Envelope)) contracts.Envelope {
		item := listenerTestEnvelope(topic, "notice-cut")
		change(&item)
		return item
	}
	longOwner := strings.Repeat("o", githubOwnerRunes+1)
	payloadNames, envelopeNames := jsonFieldNames(relayTooLargePayload{}), jsonFieldNames(contracts.Envelope{})
	for _, row := range []struct {
		name string
		// stored is the subject the stream stored the message on.
		stored string
		item   contracts.Envelope
		// repo is the repository the message names, owner/name, and unread a message that names
		// one in a way readers disagree on.
		repo   string
		unread bool
		// bare builds the notice under a room one byte smaller than its first build.
		bare bool
		// stands is the cut the row's message makes the notice carry differently.
		stands []string
	}{
		{"a message held whole", github, message(github, func(item *contracts.Envelope) {
			item.Payload = `{"repo":"acme/widgets"}`
		}), "acme/widgets", false, false, nil},
		{"a message with four texts past the bounds", github, message(github, func(item *contracts.Envelope) {
			item.EventID = strings.Repeat("e", relayNoticeFieldRunes+1)
			item.PayloadSummary = "the first line\nthe second line"
			item.Payload = `{"repo":"` + longOwner + `/widgets"}`
			item.Role = strings.Repeat("r", relayNoticeFieldRunes+1)
		}), longOwner + "/widgets", false, false, []string{"event_id", "payload_summary", "repo", "role"}},
		{"a message whose topic is past what NATS takes as a subject", agent, message("notifications.team."+strings.Repeat("t", contracts.SubjectMaxBytes), func(*contracts.Envelope) {}),
			"", false, false, []string{"original_topic"}},
		{"a message whose texts carry spaces around them", github, message(github, func(item *contracts.Envelope) {
			item.Source, item.SourceSession = " agent", "ses_spaced\n"
		}), "", false, false, []string{"source", "source_session"}},
		{"a message whose trace id is past the field bound", github, message(github, func(item *contracts.Envelope) {
			item.TraceID = strings.Repeat("x", relayNoticeFieldRunes+1)
		}), "", false, false, []string{"trace_id"}},
		{"a message that names its repo under two keys", github, message(github, func(item *contracts.Envelope) {
			item.Payload = `{"repo":"acme/widgets","repo":"acme/other"}`
		}), "", true, false, []string{"repo"}},
		{"a message whose holder_epoch is no positive integer", github, message(github, func(item *contracts.Envelope) {
			zero := int64(0)
			item.HolderEpoch = &zero
		}), "", false, false, []string{"holder_epoch"}},
		{"the bare notice of a message stored on its own topic", agent, message(agent, func(item *contracts.Envelope) {
			item.PayloadSummary = strings.Repeat("s", 150)
		}), "", false, true, []string{"event_id", "source", "payload_summary", "trace_id"}},
		{"the bare notice of a message stored away from its topic", agent, message(github, func(item *contracts.Envelope) {
			item.Payload = `{"repo":"acme/widgets"}`
		}), "acme/widgets", false, true, []string{"event_id", "original_topic", "source", "payload_summary", "repo", "trace_id"}},
		{"the bare notice of a message that carries a holder epoch", agent, message(agent, func(item *contracts.Envelope) {
			epoch := int64(1_794_992_400_000_000)
			item.PayloadSummary, item.HolderEpoch = strings.Repeat("s", 150), &epoch
		}), "", false, true, []string{"event_id", "source", "payload_summary", "holder_epoch", "trace_id"}},
	} {
		msg := bus.SessionMessage{StreamSeq: 7, Subject: row.stored, Data: marshalListenerEnvelope(t, row.item)}
		room := int64(1 << 20)
		if row.bare {
			first, _, err := relayTooLargeNotice(msg, "stream", 1<<20+1, 1<<20, room, relayNoticeTestIssuedAt)
			if err != nil {
				t.Fatalf("%s: the first build: %v", row.name, err)
			}
			room = int64(len(first)) - 1
		}
		data, returned, err := relayTooLargeNotice(msg, "stream", 1<<20+1, 1<<20, room, relayNoticeTestIssuedAt)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		notice, payload := decodeNotice(t, data)
		if row.bare && (payload.EventID != "" || payload.OriginalTopic != row.stored) {
			t.Errorf("%s: the notice built under a room of %d bytes, one byte smaller than its first build, carries event id %q on %q: it is not the bare notice", row.name, room, payload.EventID, payload.OriginalTopic)
		}
		want := wantNoticeCut(row.item, row.repo, row.unread, notice, payload)
		if !slices.Equal(payload.Cut, want) || !slices.Equal(returned.Cut, payload.Cut) {
			t.Errorf("%s: the notice says it cut %v (returned %v), want %v: the texts the notice's own fields carry otherwise than the message", row.name, payload.Cut, returned.Cut, want)
		}
		for _, name := range payload.Cut {
			if !payloadNames[name] && !envelopeNames[name] {
				t.Errorf("%s: the notice's cut names %q, a field neither its payload nor its envelope carries", row.name, name)
			}
		}
		if !slices.Equal(want, row.stands) {
			t.Errorf("%s: the notice carries %v otherwise than the message, want %v: it no longer bounds those texts, or the row's message no longer reaches its case", row.name, want, row.stands)
		}
	}
}

// A notice past the room its frame leaves is built again bare, and a bare notice still past that
// room is errRelayNoticeTooLarge. The rows build the notice of one message straight
// (relayTooLargeNotice). Under a room one byte smaller than its first build the notice is the bare
// one, within that room: the reason, the stream sequence, the size, the frame's size and the max
// payload kept, the topic the stored subject, the notice's own event id the full notice's, and no
// text of the message, its trace id and its role mark among them, and no holder epoch. Under a
// room one byte smaller than the bare notice nothing is built, and the error is
// errRelayNoticeTooLarge, which the relay answers as a failed publish. The control is the same
// message under the server's max payload, whose notice carries its texts and its holder epoch, so
// a message with none could not pass the bare row.
func TestATooLargeNoticePastItsRoomIsBuiltBareAndABareOnePastItIsRefused(t *testing.T) {
	t.Parallel()
	agent := contracts.LegacyAgentSubject("ses_notice_bare")
	item := listenerTestEnvelope("notifications.team.bare", "notice-bare")
	epoch := int64(1_794_992_400_000_000)
	item.SourceSession, item.Role, item.Payload, item.HolderEpoch = "ses_bare_sender", "bare-role", `{"repo":"acme/widgets"}`, &epoch
	msg := bus.SessionMessage{StreamSeq: 9, Subject: agent, Data: marshalListenerEnvelope(t, item)}
	build := func(room int64) ([]byte, error) {
		data, _, err := relayTooLargeNotice(msg, "stream", 1<<20+1, 1<<20, room, relayNoticeTestIssuedAt)
		return data, err
	}

	whole, err := build(1 << 20)
	if err != nil {
		t.Fatalf("the notice under the max payload: %v", err)
	}
	fullNotice, full := decodeNotice(t, whole)
	if full.EventID != item.EventID || full.SourceSession != item.SourceSession || full.Repo != "acme/widgets" || fullNotice.Role != item.Role || fullNotice.TraceID != item.TraceID {
		t.Fatalf("control: the notice under the max payload carries event id %q, source session %q, repo %q, role %q and trace id %q, want the message's own",
			full.EventID, full.SourceSession, full.Repo, fullNotice.Role, fullNotice.TraceID)
	}
	requireFrameEpoch(t, "control: the notice under the max payload", whole, uint64(epoch))

	room := int64(len(whole)) - 1
	bare, err := build(room)
	if err != nil {
		t.Fatalf("the notice under a room one byte smaller than its first build (%d bytes): %v", room, err)
	}
	notice, payload := decodeNotice(t, bare)
	if int64(len(bare)) > room {
		t.Errorf("the bare notice takes %d bytes against a room of %d", len(bare), room)
	}
	if payload.Reason != relayTooLargeReason || payload.StreamSeq != 9 || payload.Size != len(msg.Data) || payload.FrameSize != 1<<20+1 || payload.MaxPayload != 1<<20 ||
		payload.OriginalTopic != agent || notice.Topic != agent || notice.Source != "envoy" || notice.EventID != fullNotice.EventID {
		t.Errorf("the bare notice is %s's %s on %s saying %+v, want envoy's %s on the stored subject %s: reason %s, sequence 9, %d bytes, a frame of 1048577 and a max payload of 1048576",
			notice.Source, notice.EventID, notice.Topic, payload, fullNotice.EventID, agent, relayTooLargeReason, len(msg.Data))
	}
	if payload.EventID != "" || payload.Source != "" || payload.SourceSession != "" || payload.PayloadSummary != "" || payload.Repo != "" || notice.Role != "" || notice.TraceID != notice.EventID {
		t.Errorf("the bare notice carries event id %q, source %q, source session %q, summary %q, repo %q, role %q and trace id %q, want no text of the message, its trace id the notice's own %s",
			payload.EventID, payload.Source, payload.SourceSession, payload.PayloadSummary, payload.Repo, notice.Role, notice.TraceID, notice.EventID)
	}
	if _, carried := frameHolderEpoch(t, "the bare notice", bare); carried {
		t.Errorf("the bare notice carries a holder_epoch, want none: %s", bare)
	}

	refused, err := build(int64(len(bare)) - 1)
	if !errors.Is(err, errRelayNoticeTooLarge) || refused != nil {
		t.Errorf("the notice under a room one byte smaller than the bare notice: %d bytes and %v, want nothing and errRelayNoticeTooLarge", len(refused), err)
	}
}

// decodeNotice is the notice data encodes (relayTooLargeNotice): its envelope and the payload it
// carries.
func decodeNotice(t *testing.T, data []byte) (contracts.Envelope, relayTooLargePayload) {
	t.Helper()
	var notice contracts.Envelope
	if err := json.Unmarshal(data, &notice); err != nil {
		t.Fatalf("decode the notice %.300s: %v", data, err)
	}
	var payload relayTooLargePayload
	if err := json.Unmarshal([]byte(notice.Payload), &payload); err != nil {
		t.Fatalf("decode the notice's payload %.300s: %v", notice.Payload, err)
	}
	return notice, payload
}

// wantNoticeCut is the cut the notice of message must carry, judged from the notice itself: the
// name of each text message holds whose value in the notice differs, the payload's value for the
// six the payload carries and the envelope's for the holder epoch, the role mark and the trace id,
// in that order. repo is the repository message names, owner/name, and repoUnread a message that
// names one in a way readers disagree on, which no notice carries.
func wantNoticeCut(message contracts.Envelope, repo string, repoUnread bool, notice contracts.Envelope, payload relayTooLargePayload) []string {
	epoch := func(value *int64) string {
		if value == nil {
			return ""
		}
		return strconv.FormatInt(*value, 10)
	}
	var want []string
	for _, text := range []struct {
		name, held, carried string
		unread              bool
	}{
		{"event_id", message.EventID, payload.EventID, false},
		{"original_topic", message.Topic, payload.OriginalTopic, false},
		{"source", message.Source, payload.Source, false},
		{"source_session", message.SourceSession, payload.SourceSession, false},
		{"payload_summary", message.PayloadSummary, payload.PayloadSummary, false},
		{"repo", repo, payload.Repo, repoUnread},
		{"holder_epoch", epoch(message.HolderEpoch), epoch(notice.HolderEpoch), false},
		{"role", message.Role, notice.Role, false},
		{"trace_id", message.TraceID, notice.TraceID, false},
	} {
		if text.unread || (text.held != "" && text.carried != text.held) {
			want = append(want, text.name)
		}
	}
	return want
}

// jsonFieldNames is the JSON name of each field of v's struct type, as its json tag gives it.
func jsonFieldNames(v any) map[string]bool {
	names := map[string]bool{}
	typ := reflect.TypeOf(v)
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		names[name] = true
	}
	return names
}
