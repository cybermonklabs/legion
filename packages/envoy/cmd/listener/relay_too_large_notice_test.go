package main

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	natsgo "github.com/nats-io/nats.go"
)

const relayNoticeTestIssuedAt int64 = 1_800_000_000_000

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
	item.EventID, item.SourceSession, item.PayloadSummary, item.Payload = long, long, long, ""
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
		name   string
		stored string
		item   contracts.Envelope
		repo   string
		unread bool
		bare   bool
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
			first, _, err := newTooLargeMessage(msg, "stream", 1<<20+1, 1<<20, relayNoticeTestIssuedAt).fitting(room)
			if err != nil {
				t.Fatalf("%s: the first build: %v", row.name, err)
			}
			room = int64(len(first)) - 1
		}
		data, returned, err := newTooLargeMessage(msg, "stream", 1<<20+1, 1<<20, relayNoticeTestIssuedAt).fitting(room)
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

func TestATooLargeNoticePastItsRoomIsBuiltBareAndABareOnePastItIsRefused(t *testing.T) {
	t.Parallel()
	agent := contracts.LegacyAgentSubject("ses_notice_bare")
	item := listenerTestEnvelope("notifications.team.bare", "notice-bare")
	epoch := int64(1_794_992_400_000_000)
	item.SourceSession, item.Role, item.Payload, item.HolderEpoch = "ses_bare_sender", "bare-role", `{"repo":"acme/widgets"}`, &epoch
	msg := bus.SessionMessage{StreamSeq: 9, Subject: agent, Data: marshalListenerEnvelope(t, item)}
	build := func(room int64) ([]byte, error) {
		data, _, err := newTooLargeMessage(msg, "stream", 1<<20+1, 1<<20, relayNoticeTestIssuedAt).fitting(room)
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

func jsonFieldNames(v any) map[string]bool {
	names := map[string]bool{}
	typ := reflect.TypeOf(v)
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		names[name] = true
	}
	return names
}

func TestAPendingNoticeRestartedManyTimesKeepsABoundedSliceAndOneRefusal(t *testing.T) {
	t.Parallel()
	const restarts = 10
	copies := make([]orderCopy, restarts)
	for i := range copies {
		copies[i] = orderCopy{frame: i, notice: true}
	}
	r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: copies})
	defer close(r.abandoned)
	pending := func() int {
		r.relays.framesMu.Lock()
		defer r.relays.framesMu.Unlock()
		most := 0
		for record := range r.relays.records {
			for _, identity := range record.identities {
				most = max(most, len(identity.notices))
			}
		}
		return most
	}
	for i := range copies {
		for _, e := range []orderEvent{
			{kind: orderFramed, copy: i, delivered: 1}, {kind: orderTooLarge, copy: i}, {kind: orderPublished, copy: i},
			{kind: orderRestartAtFloor, priorDelivered: true},
		} {
			r.step(e)
		}
		if held := pending(); held > relayForgottenTokensKept+2 {
			t.Fatalf("after %d restarts the message holds %d pending notices, want at most %d", i+1, held, relayForgottenTokensKept+2)
		}
	}
	r.step(orderEvent{kind: orderRelayEnd})
	if got := r.counts(); got.refused != 1 || got.refusal != refusalTooLarge {
		t.Fatalf("the relay's end counted %d refusals (%q), want one too_large", got.refused, got.refusal)
	}
}

// A refusal counted at the relay's end names the oldest delivery whose notice has no answer: the
// first delivery's where a later one's notice got a nak or never went out, or where so many later
// notices followed that the relay keeps the first one's token no more; the second's where the first
// one's got a nak.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestARefusalAtTheRelaysEndNamesTheOldestUnansweredDelivery(t *testing.T) {
	const evicting = relayForgottenTokensKept + 3
	notice := func(copies int) (events []orderEvent) {
		for i := range copies {
			events = append(events, orderEvent{kind: orderFramed, copy: i, delivered: uint64(i + 1)},
				orderEvent{kind: orderTooLarge, copy: i}, orderEvent{kind: orderPublished, copy: i})
			if copies > 2 {
				events = append(events, orderEvent{kind: orderRestartAtFloor, priorDelivered: true})
			}
		}
		return events
	}
	nak := func(i int) orderEvent {
		return orderEvent{kind: orderAnswered, answer: orderAnswer{token: orderToken{frame: i, notice: true}, reply: bus.RelayReplyNak}}
	}
	for _, row := range []struct {
		name   string
		copies int
		events []orderEvent
		want   float64
	}{
		{"neither notice is answered", 2, notice(2), 1},
		{"the later notice gets a nak", 2, append(notice(2), nak(1)), 1},
		{"the earlier notice gets a nak", 2, append(notice(2), nak(0)), 2},
		{"the later notice's publish fails", 2, append(notice(1), orderEvent{kind: orderFramed, copy: 1, delivered: 2},
			orderEvent{kind: orderTooLarge, copy: 1}, orderEvent{kind: orderPublishFailed, copy: 1}), 1},
		{"the first notice's token is kept no more", evicting, append(notice(evicting), nak(evicting-1)), 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "refusal-at-the-end", time.Hour)
			copies := make([]orderCopy, row.copies)
			for i := range copies {
				copies[i] = orderCopy{frame: i, notice: true}
			}
			r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: copies})
			defer close(r.abandoned)
			for _, e := range append(row.events, orderEvent{kind: orderRelayEnd}) {
				r.step(e)
			}
			if got := r.counts(); got.refused != 1 || got.refusal != refusalTooLarge {
				t.Errorf("the relay's end counted %d refusals (%q), want one too_large", got.refused, got.refusal)
			}
			var named []any
			for _, entry := range lines.Entries(t) {
				if entry["event"] == "envoy.delivery" && entry["outcome"] == "refused" {
					named = append(named, entry["delivery_count"])
				}
			}
			if !slices.Equal(named, []any{row.want}) {
				t.Errorf("the refused lines name the deliveries %v, want %v alone", named, row.want)
			}
		})
	}
}

func TestANoticeWhosePublishFailsAfterItsFrameRetiredLeavesNothingPending(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0, notice: true}}}, events: []orderEvent{
		{kind: orderFramed, copy: 0, delivered: 1}, {kind: orderPublished, copy: 0},
		{kind: orderFramed, copy: 1}, {kind: orderTooLarge, copy: 1},
		{kind: orderAnswered, answer: orderAnswer{token: orderToken{frame: 0}, reply: bus.RelayReplyNak}},
		{kind: orderPublishFailed, copy: 1},
		{kind: orderRelayEnd},
	}}
	if failure := checkOrder(s, 0); failure != nil {
		t.Fatal(failure)
	}
}

func TestATooLargeResultAfterItsMessageLeftTheRecordMarksNoNotice(t *testing.T) {
	t.Parallel()
	answer := func(token orderToken, reply string) orderEvent {
		return orderEvent{kind: orderAnswered, answer: orderAnswer{token: token, reply: reply}}
	}
	for _, row := range []struct {
		name   string
		copies []orderCopy
		before []orderEvent
		leave  func(r *orderRelay)
	}{
		{
			name:   "a new stream",
			copies: []orderCopy{{frame: 0, notice: true}},
			leave: func(r *orderRelay) {
				r.relays.relayStarted(r.run, bus.SessionConsumerStart{StreamID: "stream-replacing", CreatedAt: r.created})
				r.relays.presenceSweep("stream-replacing", 1, r.relays.presenceReadStarts())
			},
		},
		{
			name:   "a floor past the message",
			copies: []orderCopy{{frame: 0}, {frame: 1, notice: true}},
			before: []orderEvent{
				{kind: orderFramed, copy: 0, delivered: 1}, {kind: orderPublished, copy: 0},
				answer(orderToken{frame: 0}, bus.RelayReplyReceived), answer(orderToken{frame: 0}, bus.RelayReplyDone),
			},
			leave: func(r *orderRelay) { r.step(orderEvent{kind: orderPendingFloor}) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, published := range []bool{true, false} {
				name := "a failed notice publish"
				if published {
					name = "a successful notice publish"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					r := newOrderRelay(orderMessage{age: time.Hour, copies: row.copies})
					defer close(r.abandoned)
					held := func() int {
						r.relays.framesMu.Lock()
						defer r.relays.framesMu.Unlock()
						n := 0
						for record := range r.relays.records {
							n += len(record.identities)
						}
						return n
					}
					for _, e := range row.before {
						r.step(e)
					}
					last := len(row.copies) - 1
					r.step(orderEvent{kind: orderFramed, copy: last, delivered: uint64(last) + 1})
					row.leave(r)
					if n := held(); n != 0 {
						t.Fatalf("the record holds %d identities once the message left it during the publish, want none", n)
					}
					r.step(orderEvent{kind: orderTooLarge, copy: last})
					if published {
						r.step(orderEvent{kind: orderPublished, copy: last})
						r.step(answer(row.copies[last].token(), bus.RelayReplyDone))
					} else {
						r.step(orderEvent{kind: orderPublishFailed, copy: last})
					}
					if n := held(); n != 0 {
						t.Errorf("the record holds %d identities after the notice's publish result, want none", n)
					}
					r.step(orderEvent{kind: orderRelayEnd})
					if got := r.counts(); got.refused != 0 {
						t.Fatalf("the relay's end counted %d refusals (%q), want none", got.refused, got.refusal)
					}
				})
			}
		})
	}
}

func TestANakdNoticeThenAFailedProbeResendCountsNoRefusal(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0, notice: true}, {frame: 0, notice: true}}}, events: []orderEvent{
		frameCopy(0, 1), tooLargeCopy(0), publishCopy(0),
		frameCopy(1, 0), replyTo(0, true, bus.RelayReplyNak),
		tooLargeCopy(1), failCopy(1),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 7, orderCounts{sent: 1, nak: 1})
}

func TestANakdNoticeThenASuccessfulProbeResendKeepsItsReplyAnswerable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		reply string
		want  orderCounts
	}{
		{"a nak to the new notice", bus.RelayReplyNak, orderCounts{sent: 2, redelivered: 1, nak: 2, acks: 1}},
		{"a done to the new notice", bus.RelayReplyDone, orderCounts{sent: 2, redelivered: 1, nak: 1, refused: 1, refusal: refusalTooLarge, acks: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOrderRelay(orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0, notice: true}, {frame: 0, notice: true}}})
			defer close(r.abandoned)
			for _, e := range []orderEvent{frameCopy(0, 1), tooLargeCopy(0), publishCopy(0), frameCopy(1, 0), replyTo(0, true, bus.RelayReplyNak), tooLargeCopy(1)} {
				r.step(e)
			}
			reply := r.flight.attempt.msg.Reply
			r.step(publishCopy(1))
			r.relays.onReply(&natsgo.Msg{Subject: reply, Data: []byte("invalid")})
			r.quiet()
			if got, want := r.counts(), (orderCounts{sent: 2, redelivered: 1, nak: 1, awaiting: 1, oldestOwed: time.Hour}); got != want {
				t.Fatalf("after an invalid answer to the published notice: %+v, want %+v", got, want)
			}
			r.relays.onReply(&natsgo.Msg{Subject: reply, Data: []byte(bus.RelayReplyReceived)})
			r.quiet()
			r.step(orderEvent{kind: orderAckedOutOfBand})
			if got, want := r.counts(), (orderCounts{sent: 2, redelivered: 1, nak: 1, acks: 1, awaiting: 1, oldestOwed: time.Hour}); got != want {
				t.Fatalf("after the notice's received and the consumer acknowledgement: %+v, want %+v; its reply must keep the client entry open", got, want)
			}
			r.relays.onReply(&natsgo.Msg{Subject: reply, Data: []byte(row.reply)})
			r.quiet()
			if got := r.counts(); got != row.want {
				t.Fatalf("after %s through the published notice reply: %+v, want %+v", row.reply, got, row.want)
			}
			r.relays.onReply(&natsgo.Msg{Subject: reply, Data: []byte(row.reply)})
			r.quiet()
			r.step(orderEvent{kind: orderRelayEnd})
			if got := r.counts(); got != row.want {
				t.Fatalf("after the repeated answer and relay end: %+v, want %+v", got, row.want)
			}
		})
	}
}
