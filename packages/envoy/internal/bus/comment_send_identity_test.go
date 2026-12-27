package bus_test

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type markedCommentSend struct {
	comment, target string
	attempt         int
	mode            string
	event           int64
	retry           bool
	number          *int
	version         *time.Time
}

func (s markedCommentSend) delivery(t *testing.T) contracts.DispatchCommentDelivery {
	t.Helper()
	made, err := model.CommentDeliveryMembers(s.comment, s.target, s.attempt, s.mode,
		&model.Event{ID: s.event}, s.retry, s.number, s.version)
	if err != nil {
		t.Fatalf("the members of %+v: %v", s, err)
	}
	return made
}

func commentTupleUnder(prefix, tuple string) string {
	return prefix + base64.RawURLEncoding.EncodeToString([]byte(tuple))
}

func TestCommentSendMsgIDLeavesTheKeyOfAnUnmarkedSend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, key string
		delivery  contracts.DispatchCommentDelivery
	}{
		{"the copy of a comment's event", "dispatch-4711", contracts.DispatchCommentDelivery{}},
		{"a send with main's four members", "agent.s.c-1:session:s:btw",
			contracts.DispatchCommentDelivery{Attempt: 2, Mode: "btw", CommentID: "c-1", Target: "session:s"}},
		{"no key", "", contracts.DispatchCommentDelivery{}},
	} {
		if got, err := bus.CommentSendMsgID(row.key, row.delivery); err != nil || got != row.key {
			t.Errorf("%s: CommentSendMsgID(%q) = %q, %v; want the key itself", row.name, row.key, got, err)
		}
	}
}

func TestCommentSendMsgIDKeepsThePathInFrontOfAMarkedSend(t *testing.T) {
	t.Parallel()
	const send = "dispatch-send:v1:WyJjLTEiLCJzZXNzaW9uOnMiLCJidHciXQ"
	delivery := markedCommentSend{comment: "c-1", target: "session:s", attempt: 1, mode: "btw", event: 4711}.delivery(t)
	for _, row := range []struct{ name, key, want string }{
		{"a comment's own key", "c-1:session:s:btw", send},
		{"a message's own key", "c-1:btw", send},
		{"a send to a session", "agent.s.c-1:session:s:btw", "agent.s." + send},
		{"a send to a session under its mention's mode", "agent.s.c-1:session:s:steer", "agent.s." + send},
		{"a forward to a role's holder", "envoy.role.forward.c-1:session:s:btw", "envoy.role.forward." + send},
		{"a key that names the comment twice", "agent.s.c-1:c-1:btw", "agent.s." + send},
		{"a key that ends with the comment", "agent.s.c-1", "agent.s." + send},
		{"a key that names no comment", "envoy.role.forward.dispatch-4711", "envoy.role.forward.dispatch-4711." + send},
	} {
		if got, err := bus.CommentSendMsgID(row.key, delivery); err != nil || got != row.want {
			t.Errorf("%s: CommentSendMsgID(%q) = %q, %v; want %q", row.name, row.key, got, err, row.want)
		}
	}
}

func TestCommentSendMsgIDIsOneForEachTryOfASendWithNoNumber(t *testing.T) {
	t.Parallel()
	const key = "agent.s.c-1:session:s:btw"
	want := "agent.s." + commentTupleUnder("dispatch-send:v1:", `["c-1","session:s","btw"]`)
	for _, row := range []struct {
		name   string
		change func(*markedCommentSend)
	}{
		{"the first try", func(*markedCommentSend) {}},
		{"a try of an edited text", func(s *markedCommentSend) { s.version = new(time.UnixMicro(1798344962697697)) }},
		{"a later attempt", func(s *markedCommentSend) { s.attempt = 3 }},
		{"a later attempt of an edited text", func(s *markedCommentSend) {
			s.attempt, s.version = 3, new(time.UnixMicro(1798344962697697))
		}},
		{"a person's Retry", func(s *markedCommentSend) { s.attempt, s.retry = 2, true }},
		{"a person's Retry of an edited text", func(s *markedCommentSend) {
			s.attempt, s.retry, s.version = 2, true, new(time.UnixMicro(1798344962697697))
		}},
		{"a send that names another event", func(s *markedCommentSend) { s.event = 4712 }},
	} {
		send := markedCommentSend{comment: "c-1", target: "session:s", attempt: 1, mode: "btw", event: 4711}
		row.change(&send)
		if got, err := bus.CommentSendMsgID(key, send.delivery(t)); err != nil || got != want {
			t.Errorf("%s: CommentSendMsgID(%q) = %q, %v; want %q", row.name, key, got, err, want)
		}
	}
}

func TestCommentSendMsgIDTellsSendsApart(t *testing.T) {
	t.Parallel()
	numbered := func(number int, version *time.Time) func(*markedCommentSend) {
		return func(s *markedCommentSend) { s.attempt, s.retry, s.number, s.version = 2, true, new(number), version }
	}
	edit := time.UnixMicro(1798344962697697)
	for _, row := range []struct {
		name   string
		change func(*markedCommentSend)
		tuple  string
	}{
		{"in btw", func(*markedCommentSend) {}, `["c-1","session:s","btw"]`},
		{"in aside", func(s *markedCommentSend) { s.mode = "aside" }, `["c-1","session:s","aside"]`},
		{"in steer", func(s *markedCommentSend) { s.mode = "steer" }, `["c-1","session:s","steer"]`},
		{"to a role", func(s *markedCommentSend) { s.target = "role:r" }, `["c-1","role:r","btw"]`},
		{"of another comment", func(s *markedCommentSend) { s.comment = "c-2" }, `["c-2","session:s","btw"]`},
		{"a numbered Retry of a text never edited", numbered(7304, nil), `["c-1","session:s","btw",7304,""]`},
		{"a numbered Retry of a text edited at the epoch", numbered(7304, new(time.Unix(0, 0))), `["c-1","session:s","btw",7304,"0"]`},
		{"a numbered Retry of an edited text", numbered(7304, new(edit.UTC())), `["c-1","session:s","btw",7304,"1798344962697697"]`},
		{"the same Retry with its edit in another zone", numbered(7304, new(edit.In(time.FixedZone("", 19800)))), `["c-1","session:s","btw",7304,"1798344962697697"]`},
		{"a numbered Retry of a text edited before the epoch", numbered(7304, new(time.UnixMicro(-3))), `["c-1","session:s","btw",7304,"-3"]`},
		{"a Retry with another number", numbered(2, nil), `["c-1","session:s","btw",2,""]`},
	} {
		send := markedCommentSend{comment: "c-1", target: "session:s", attempt: 1, mode: "btw", event: 4711}
		row.change(&send)
		want := commentTupleUnder("agent.s.dispatch-send:v1:", row.tuple)
		if got, err := bus.CommentSendMsgID("agent.s."+send.comment+":btw", send.delivery(t)); err != nil || got != want {
			t.Errorf("%s: CommentSendMsgID() = %q, %v; want %q, which holds %s", row.name, got, err, want, row.tuple)
		}
	}
}

func TestCommentSendMsgIDRefusesAPartialMark(t *testing.T) {
	t.Parallel()
	made := markedCommentSend{comment: "c-1", target: "session:s", attempt: 2, mode: "btw", event: 4711, retry: true, number: new(7304)}.delivery(t)
	for _, row := range []struct {
		name string
		mark func(*contracts.DispatchCommentDelivery)
	}{
		{"an event id", func(d *contracts.DispatchCommentDelivery) { d.EventID = made.EventID }},
		{"a Retry", func(d *contracts.DispatchCommentDelivery) { d.Retry = true }},
		{"a retry key", func(d *contracts.DispatchCommentDelivery) { d.RetryKey = made.RetryKey }},
		{"a retry number", func(d *contracts.DispatchCommentDelivery) { d.RetryNumber = made.RetryNumber }},
		{"all but the event key", func(d *contracts.DispatchCommentDelivery) { *d = made; d.EventKey = "" }},
	} {
		delivery := contracts.DispatchCommentDelivery{Attempt: 2, Mode: "btw", CommentID: "c-1", Target: "session:s"}
		row.mark(&delivery)
		if got, err := bus.CommentSendMsgID("c-1:btw", delivery); err == nil || got != "" {
			t.Errorf("%s with no event key: CommentSendMsgID() = %q, %v; want a refusal", row.name, got, err)
		}
	}
}

func TestCommentSendMsgIDRefusesAMalformedMark(t *testing.T) {
	t.Parallel()
	eventID := func(tuple string) string { return commentTupleUnder(contracts.DispatchCommentEventIDPrefix, tuple) }
	retryKey := func(tuple string) string { return commentTupleUnder(contracts.DispatchCommentRetryKeyPrefix, tuple) }
	const (
		eventTuple = `["c-1","session:s",2,"btw","5"]`
		retryTuple = `["dispatch-4711","session:s","btw","5",7304]`
	)
	marked := func() contracts.DispatchCommentDelivery {
		return contracts.DispatchCommentDelivery{
			Attempt: 2, Mode: "btw", CommentID: "c-1", Target: "session:s", EventKey: "dispatch-4711",
			EventID: eventID(eventTuple), Retry: true, RetryKey: retryKey(retryTuple), RetryNumber: new(7304),
		}
	}
	want := commentTupleUnder("dispatch-send:v1:", `["c-1","session:s","btw",7304,"5"]`)
	if got, err := bus.CommentSendMsgID("c-1:btw", marked()); err != nil || got != want {
		t.Fatalf("control: CommentSendMsgID() = %q, %v; want %q", got, err, want)
	}

	type change = func(*contracts.DispatchCommentDelivery)
	withEventID := func(id string) change { return func(d *contracts.DispatchCommentDelivery) { d.EventID = id } }
	withRetryKey := func(key string) change { return func(d *contracts.DispatchCommentDelivery) { d.RetryKey = key } }
	withEventKey := func(key string) change {
		return func(d *contracts.DispatchCommentDelivery) {
			d.EventKey, d.RetryKey = key, retryKey(`["`+key+`","session:s","btw","5",7304]`)
		}
	}
	withVersion := func(version string) change {
		return func(d *contracts.DispatchCommentDelivery) {
			d.EventID = eventID(`["c-1","session:s",2,"btw",` + version + `]`)
			d.RetryKey = retryKey(`["dispatch-4711","session:s","btw",` + version + `,7304]`)
		}
	}
	for _, row := range []struct {
		name   string
		change change
	}{
		{"attempt zero", func(d *contracts.DispatchCommentDelivery) {
			d.Attempt, d.EventID = 0, eventID(`["c-1","session:s",0,"btw","5"]`)
		}},
		{"a negative attempt", func(d *contracts.DispatchCommentDelivery) {
			d.Attempt, d.EventID = -1, eventID(`["c-1","session:s",-1,"btw","5"]`)
		}},
		{"no comment", func(d *contracts.DispatchCommentDelivery) {
			d.CommentID, d.EventID = "", eventID(`["","session:s",2,"btw","5"]`)
		}},
		{"no target", func(d *contracts.DispatchCommentDelivery) {
			d.Target, d.EventID, d.RetryKey = "", eventID(`["c-1","",2,"btw","5"]`), retryKey(`["dispatch-4711","","btw","5",7304]`)
		}},
		{"a target that is not UTF-8", func(d *contracts.DispatchCommentDelivery) {
			d.Target = "role:\xff"
			d.EventID, d.RetryKey = eventID(`["c-1","role:\ufffd",2,"btw","5"]`), retryKey(`["dispatch-4711","role:\ufffd","btw","5",7304]`)
		}},
		{"no mode", func(d *contracts.DispatchCommentDelivery) {
			d.Mode, d.EventID, d.RetryKey = "", eventID(`["c-1","session:s",2,"","5"]`), retryKey(`["dispatch-4711","session:s","","5",7304]`)
		}},
		{"an unknown mode", func(d *contracts.DispatchCommentDelivery) {
			d.Mode, d.EventID, d.RetryKey = "shout", eventID(`["c-1","session:s",2,"shout","5"]`), retryKey(`["dispatch-4711","session:s","shout","5",7304]`)
		}},

		{"an event key with no event", withEventKey("dispatch-")},
		{"an event key of event zero", withEventKey("dispatch-0")},
		{"an event key of a negative event", withEventKey("dispatch--1")},
		{"an event key with a leading zero", withEventKey("dispatch-04711")},
		{"an event key with a sign", withEventKey("dispatch-+4711")},
		{"an event key with a tail", withEventKey("dispatch-4711.1")},
		{"an event key past an event's range", withEventKey("dispatch-9223372036854775808")},
		{"an event key of another publisher", withEventKey("github.4711")},

		{"no event id", withEventID("")},
		{"an event id under another prefix", withEventID(retryKey(eventTuple))},
		{"an event id that is not base64url", withEventID(contracts.DispatchCommentEventIDPrefix + "!")},
		{"an event id with a line end", withEventID(eventID(eventTuple) + "\n")},
		{"an event id that is not JSON", withEventID(eventID(`c-1`))},
		{"an event id that is no tuple", withEventID(eventID(`{"comment":"c-1"}`))},
		{"an event id that is null", withEventID(eventID(`null`))},
		{"an event id with a space", withEventID(eventID(`["c-1", "session:s",2,"btw","5"]`))},
		{"an event id with a part missing", withEventID(eventID(`["c-1","session:s",2,"btw"]`))},
		{"an event id with a part too many", withEventID(eventID(`["c-1","session:s",2,"btw","5",null]`))},
		{"an event id with its attempt as text", withEventID(eventID(`["c-1","session:s","2","btw","5"]`))},
		{"an event id with its attempt as a fraction", withEventID(eventID(`["c-1","session:s",2.0,"btw","5"]`))},
		{"an event id of another comment", withEventID(eventID(`["c-2","session:s",2,"btw","5"]`))},
		{"an event id of another target", withEventID(eventID(`["c-1","role:r",2,"btw","5"]`))},
		{"an event id of another attempt", withEventID(eventID(`["c-1","session:s",7304,"btw","5"]`))},
		{"an event id of another mode", withEventID(eventID(`["c-1","session:s",2,"steer","5"]`))},

		{"a version as a number", withVersion(`5`)},
		{"a version that is null", withVersion(`null`)},
		{"a version that is no number", withVersion(`"2026-12-27T04:16:02Z"`)},
		{"a version with a leading zero", withVersion(`"05"`)},
		{"a version with a plus", withVersion(`"+5"`)},
		{"a version of minus zero", withVersion(`"-0"`)},
		{"a version past a time's range", withVersion(`"9223372036854775808"`)},

		{"a Retry with no key", withRetryKey("")},
		{"a retry key under another prefix", withRetryKey(eventID(retryTuple))},
		{"a retry key with a line end", withRetryKey(retryKey(retryTuple) + "\n")},
		{"a retry key of another event", withRetryKey(retryKey(`["dispatch-4712","session:s","btw","5",7304]`))},
		{"a retry key of another target", withRetryKey(retryKey(`["dispatch-4711","role:r","btw","5",7304]`))},
		{"a retry key of another mode", withRetryKey(retryKey(`["dispatch-4711","session:s","steer","5",7304]`))},
		{"a retry key of another version", withRetryKey(retryKey(`["dispatch-4711","session:s","btw","6",7304]`))},
		{"a retry key of a text never edited", withRetryKey(retryKey(`["dispatch-4711","session:s","btw","",7304]`))},
		{"a retry key with another number", withRetryKey(retryKey(`["dispatch-4711","session:s","btw","5",2]`))},
		{"a retry key with its number as text", withRetryKey(retryKey(`["dispatch-4711","session:s","btw","5","7304"]`))},
		{"a retry key with no number", withRetryKey(retryKey(`["dispatch-4711","session:s","btw","5",null]`))},
		{"a number only in the retry key", func(d *contracts.DispatchCommentDelivery) { d.RetryNumber = nil }},
		{"a retry number of zero", func(d *contracts.DispatchCommentDelivery) {
			d.RetryNumber, d.RetryKey = new(0), retryKey(`["dispatch-4711","session:s","btw","5",0]`)
		}},
		{"a negative retry number", func(d *contracts.DispatchCommentDelivery) {
			d.RetryNumber, d.RetryKey = new(-1), retryKey(`["dispatch-4711","session:s","btw","5",-1]`)
		}},
		{"a retry key and number with no Retry", func(d *contracts.DispatchCommentDelivery) { d.Retry = false }},
		{"a retry key with no Retry", func(d *contracts.DispatchCommentDelivery) { d.Retry, d.RetryNumber = false, nil }},
		{"a retry number with no Retry", func(d *contracts.DispatchCommentDelivery) { d.Retry, d.RetryKey = false, "" }},
	} {
		delivery := marked()
		row.change(&delivery)
		if got, err := bus.CommentSendMsgID("c-1:btw", delivery); err == nil || got != "" {
			t.Errorf("%s: CommentSendMsgID() = %q, %v; want a refusal", row.name, got, err)
		}
	}
}
