// The frames a row's sessions answered, and the exactly-once check the rows of the two-pod suite
// end on. They are outside the multiprocess tag, so the package's untagged test targets
// (listener_test and its parts) exercise the check on every change that reaches them: the
// multiprocess target (listener_multiprocess_test) runs the two-pod rows alone, off pull requests,
// and a guard no pull request runs guards less. The session stand-in that fills the log in, and
// the row helpers that read it, are the tagged harness's (multiprocess_harness_test.go); the
// stand-in's reading of which message a frame carries (identify) is here, for the same reason.

package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// mpMessage is one message a row published to a session.
type mpMessage struct {
	event     string
	session   string
	published time.Time
}

// mpFrame is one frame a session took: the event id it carried, and when the session answered
// it.
type mpFrame struct {
	event string
	at    time.Time
}

// mpEventMark carries, in the text of the frame a session receives, the mark of the message a row
// published: the message's event id where the row published it on NATS itself (mpPublisher), the
// row's own name for it where the row published it through a pod's publish route (route).
var mpEventMark = regexp.MustCompile(`mp-event=([A-Za-z0-9_-]+)`)

// mpFrameLog is the frames the row's sessions answered, by session id, in the order they
// answered them: the part of the harness's session stand-in (mpNATSSession, which embeds it)
// that the row checks read. A frame held or naked is no entry here: the session never took it.
// routed holds the mark of each message the row published through a pod's publish route (route),
// with the event id its first frame carried, "" until one came (identify).
type mpFrameLog struct {
	mu     sync.Mutex
	frames map[string][]mpFrame
	routed map[string]string
}

// route says that the row publishes the message marked mark through a pod's publish route, which
// gives the message an event id of its own, where the row's NATS publisher gives it mark itself. A
// row calls it before the publish, so the message's first frame takes that event id (identify).
func (l *mpFrameLog) route(mark string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.routed == nil {
		l.routed = map[string]string{}
	}
	l.routed[mark] = ""
}

// identify returns the event id of data, a frame a session was sent: its envelope's EventID, the
// id the client's dedupe writes once and the one the log keeps the frame under, which every check
// counts. It refuses a frame whose event id is not its message's, the message its mark names
// (mpEventMark): a message the row published on NATS carries its mark as its event id, and one
// published through a pod's publish route (route) the event id its first frame carried. Such a
// frame is the message sent again under a new id, which the client's dedupe writes a second time,
// and which checks that count event ids would read as another message. It refuses a frame that is
// no envelope, or carries no event id or no mark, too.
func (l *mpFrameLog) identify(data []byte) (string, error) {
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		return "", fmt.Errorf("the frame is no envelope: %w", err)
	}
	found := mpEventMark.FindStringSubmatch(item.PayloadSummary)
	if found == nil || item.EventID == "" {
		return "", fmt.Errorf("the frame carries event id %q and the mark %v, want both", item.EventID, found)
	}
	mark := found[1]
	l.mu.Lock()
	defer l.mu.Unlock()
	want := mark
	if first, routed := l.routed[mark]; routed {
		if first == "" {
			l.routed[mark] = item.EventID
			return item.EventID, nil
		}
		want = first
	}
	if item.EventID != want {
		return "", fmt.Errorf("the message marked %s came as event %s, want its own event id %s", mark, item.EventID, want)
	}
	return item.EventID, nil
}

// counts is how many frames were answered for each event id.
func (l *mpFrameLog) counts() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	counts := map[string]int{}
	for _, frames := range l.frames {
		for _, frame := range frames {
			counts[frame.event]++
		}
	}
	return counts
}

// notOnce reports, one line each, the messages a session did not take exactly once: what
// requireOnce fails on. A row puts it on the frames whose stream sequences are at or below the
// ack floor every restart of the session's consumer reads: a repeat of one of those is a fault,
// however the links behaved around it. A frame above that floor is another matter, since every
// restart sends again every frame above it (bus.SessionConsumers.RestartAtFloor), so a row
// bounds those with requireAtMostTwice instead.
func (l *mpFrameLog) notOnce(messages []mpMessage) []string {
	counts := l.counts()
	var wrong []string
	for _, m := range messages {
		if counts[m.event] != 1 {
			wrong = append(wrong, fmt.Sprintf("%s to %s delivered %d times", m.event, m.session, counts[m.event]))
		}
	}
	return wrong
}

// unknown reports, one line each, the event ids a session took that no message of messages
// carried: what requireKnown fails on. A repeat is only ever of a message, under its own event id.
func (l *mpFrameLog) unknown(messages []mpMessage) []string {
	known := map[string]bool{}
	for _, m := range messages {
		known[m.event] = true
	}
	var wrong []string
	for event, took := range l.counts() {
		if !known[event] {
			wrong = append(wrong, fmt.Sprintf("%s, which no message carried, taken %d times", event, took))
		}
	}
	return wrong
}

// notOnce, the check requireOnce fails on, refuses a frame the session took twice: here one it
// answered a moment before its links dropped and again after. A row puts it on the frames below
// the ack floor, where the restart at that floor starts above every frame the session answered
// and whose acknowledgement reached the server, so a repeat of one is a fault.
func TestTheExactlyOnceCheckRefusesARepeatOfAFrameAnsweredBeforeTheDrop(t *testing.T) {
	t.Parallel()
	dropped := time.Now()
	justBefore := mpMessage{event: "evt-mp-just-before", session: "ses_mp_relay_drop_once", published: dropped.Add(-time.Second)}
	log := &mpFrameLog{frames: map[string][]mpFrame{
		justBefore.session: {
			{event: justBefore.event, at: dropped.Add(-900 * time.Millisecond)},
			{event: justBefore.event, at: dropped.Add(2 * time.Second)},
		},
	}}
	if wrong := log.notOnce([]mpMessage{justBefore}); len(wrong) == 0 {
		t.Fatal("a frame the session answered a moment before the drop was taken twice and the check passed it; only the frame whose reply the drop lost may come again")
	}
}

// mpTakenTimes is a frame log in which m's session took m n times.
func mpTakenTimes(m mpMessage, n int) *mpFrameLog {
	frames := make([]mpFrame, n)
	for index := range frames {
		frames[index] = mpFrame{event: m.event, at: m.published.Add(time.Duration(index) * time.Second)}
	}
	return &mpFrameLog{frames: map[string][]mpFrame{m.session: frames}}
}

// mpFrameData is the frame a session is sent for a message stored as an envelope with eventID,
// whose text carries mark (mpEventMark), or no mark where mark is "".
func mpFrameData(t *testing.T, eventID, mark string) []byte {
	t.Helper()
	summary := "multiprocess message"
	if mark != "" {
		summary += " mp-event=" + mark
	}
	data, err := json.Marshal(contracts.Envelope{EventID: eventID, Source: "agent", Topic: "notifications.agent.ses_mp_identify", PayloadSummary: summary})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The session stand-in keeps each frame under its envelope's event id (identify) and refuses a
// frame whose event id is not its message's. A message the row published on NATS carries its mark
// as its event id, so a frame of that mark under another id is the message sent again under a new
// id, which the client's dedupe writes a second time, and which the once checks, counting event
// ids, would read as another message. A message the row published through a pod's publish route
// (route) takes the event id of its first frame, and a later frame of it under another id is
// refused the same way. The controls: a frame under its message's own event id is taken, and so
// is its resend; a frame with no mark, or with no event id, is refused. The rows run in order on
// one log, as frames reach one stand-in.
func TestTheSessionStandInRefusesAFrameUnderAnotherEventIDThanItsMessages(t *testing.T) {
	t.Parallel()
	log := &mpFrameLog{}
	log.route("evt-tb-routed")
	for _, c := range []struct {
		name, eventID, mark string
		// want is the event id the frame is kept under, "" for a frame refused.
		want string
	}{
		{"a message published on NATS, under its own event id", "evt-mp-0001", "evt-mp-0001", "evt-mp-0001"},
		{"its resend, under its own event id", "evt-mp-0001", "evt-mp-0001", "evt-mp-0001"},
		{"its copy under a changed event id", "evt-changed", "evt-mp-0001", ""},
		{"a routed message's first frame", "evt-of-the-route", "evt-tb-routed", "evt-of-the-route"},
		{"its resend, under that event id", "evt-of-the-route", "evt-tb-routed", "evt-of-the-route"},
		{"its copy under a changed event id", "evt-changed", "evt-tb-routed", ""},
		{"a frame with no mark", "evt-mp-0002", "", ""},
		{"a frame with no event id", "", "evt-mp-0003", ""},
	} {
		got, err := log.identify(mpFrameData(t, c.eventID, c.mark))
		switch {
		case c.want == "" && err == nil:
			t.Errorf("%s: taken as %s, want it refused", c.name, got)
		case c.want != "" && (err != nil || got != c.want):
			t.Errorf("%s: taken as %q, refused with %v; want it taken as %s", c.name, got, err, c.want)
		}
	}
}

// requireKnown's check (unknown) refuses an event id no message carried: a copy of a message under
// a changed event id, which the once checks count apart from the message's own id. The control:
// the message taken twice under its own event id leaves no unknown event id.
func TestTheKnownCheckRefusesACopyUnderAChangedEventID(t *testing.T) {
	t.Parallel()
	m := mpMessage{event: "evt-mp-0001", session: "ses_mp_changed", published: time.Now()}
	changed := &mpFrameLog{frames: map[string][]mpFrame{m.session: {
		{event: m.event, at: m.published},
		{event: "evt-changed", at: m.published.Add(time.Second)},
	}}}
	if wrong := changed.unknown([]mpMessage{m}); len(wrong) != 1 {
		t.Errorf("a copy under a changed event id: refused %v, want it refused once", wrong)
	}
	if wrong := mpTakenTimes(m, 2).unknown([]mpMessage{m}); len(wrong) != 0 {
		t.Errorf("control: a message taken twice under its own event id: refused %v, want none", wrong)
	}
}
