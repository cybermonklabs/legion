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

// relayResendCauses are the listener's lines after which a session's relay sends that session again
// a frame whose answer it has not read, under the frame's own event id: the lines of
// relayCopyCauses, and the hand-back of a run that lost the session, which gives the server back
// every frame it holds (sessionRelays.handOver, relayHandOverLines). A relay stopped past its
// receipt wait or its lease's validity with the session's answers unread writes one of them when it
// runs again, and sends such a frame again whenever that line's step runs before its reply handler
// reads the answer.
var relayResendCauses = append([]string{
	"session relay stopped; it gave the server back the messages it held",
	"session relay stopped; it could not give the server back every message it held",
}, relayCopyCauses...)

// notOnceUnlessResent is notOnce with one allowance: a message its session took twice, where one of
// outputs, a listener's log, has that session's relay write one of relayResendCauses. The second
// copy carries the message's own event id, which the client's dedupe writes once, and the frames it
// can repeat are those whose acknowledgement never reached the server, above the floor notOnce
// guards. A copy with no such line is a duplicate, and a third copy, or none, is a fault. It answers
// the messages it refuses, and the repeats it passed, each with the line that let it.
//
// The allowance is the session's, not the copy's: one such line of the session's relay, anywhere in
// outputs and at any time, passes a second copy of every message of that session, whatever sent it.
// So a fault that sends a session's message once more is refused here only as a third copy, or as a
// second copy to a session whose relay wrote no such line. A copy sent by the naks of a stopped run
// that reach the consumer a restart created again is one such fault: the stopped run's hand-back
// writes a line of relayResendCauses for its session once it has sent those naks
// (TestATermThatComesBackRestartsASessionOnlyOnceItsStoppedRunHandedBack refuses that copy every
// time). Passing only copies taken after the line would not tell that copy from the ones the line
// explains: each follows the hand-back's naks by a round trip to the server, before or after the
// line is written, so such a key would refuse either by chance.
func (l *mpFrameLog) notOnceUnlessResent(messages []mpMessage, outputs ...string) (wrong, resent []string) {
	counts := l.counts()
	causes := map[string]string{}
	for _, m := range messages {
		took := counts[m.event]
		if took == 2 {
			cause, read := causes[m.session]
			if !read {
				for _, output := range outputs {
					if cause = relayLineAmong(output, m.session, relayResendCauses); cause != "" {
						break
					}
				}
				causes[m.session] = cause
			}
			if cause != "" {
				resent = append(resent, fmt.Sprintf("%s to %s delivered 2 times, after %q", m.event, m.session, cause))
				continue
			}
		}
		if took != 1 {
			wrong = append(wrong, fmt.Sprintf("%s to %s delivered %d times", m.event, m.session, took))
		}
	}
	return wrong, resent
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

// mpRelayLine is a listener's JSON log line with msg, naming sessionID.
func mpRelayLine(t *testing.T, msg, sessionID string) string {
	t.Helper()
	line, err := json.Marshal(map[string]string{"level": "INFO", "msg": msg, "session_id": sessionID})
	if err != nil {
		t.Fatal(err)
	}
	return string(line)
}

// mpTakenTimes is a frame log in which m's session took m n times.
func mpTakenTimes(m mpMessage, n int) *mpFrameLog {
	frames := make([]mpFrame, n)
	for index := range frames {
		frames[index] = mpFrame{event: m.event, at: m.published.Add(time.Duration(index) * time.Second)}
	}
	return &mpFrameLog{frames: map[string][]mpFrame{m.session: frames}}
}

// notOnceUnlessResent, the check the SIGKILL rows end on, passes a second copy of a message whose
// session's relay logged a line after which it sends that session's frames again: its pause after
// the receipt wait, and the hand-back of a run whose term ended. A successor stopped past its
// receipt wait and its lease's validity, with the session's answers to its frames unread, writes
// one of them when it is continued, and sends an answered frame again under its own event id
// whenever that runs before its reply handler reads the answer.
func TestTheOnceCheckPassesASecondCopyAfterItsRelayLoggedAResend(t *testing.T) {
	t.Parallel()
	m := mpMessage{event: "evt-mp-resent", session: "ses_mp_resent", published: time.Now()}
	handBack, _ := relayHandOverLines(relayCancelTermEnded)
	for _, msg := range []string{relayCopyCauses[0] + "; it sends again after the pause backoff", handBack} {
		wrong, resent := mpTakenTimes(m, 2).notOnceUnlessResent([]mpMessage{m}, "", mpRelayLine(t, msg, m.session))
		if len(wrong) > 0 || len(resent) != 1 {
			t.Errorf("a message taken twice after its relay logged %q: refused %v, passed %v; want it passed once", msg, wrong, resent)
		}
	}
}

// The control: notOnceUnlessResent refuses a second copy where no listener logged a resend for the
// message's session, which is a duplicate, and a third copy or none even where one did.
func TestTheOnceCheckRefusesACopyNoResendOfItsSessionExplains(t *testing.T) {
	t.Parallel()
	m := mpMessage{event: "evt-mp-repeat", session: "ses_mp_repeat", published: time.Now()}
	paused := relayCopyCauses[0] + "; it sends again after the pause backoff"
	for _, c := range []struct {
		name   string
		took   int
		output string
	}{
		{"twice, no resend logged", 2, mpRelayLine(t, "session relay restarted the session's consumer", m.session)},
		{"twice, a resend logged for another session", 2, mpRelayLine(t, paused, "ses_mp_other")},
		{"three times after a resend", 3, mpRelayLine(t, paused, m.session)},
		{"never, after a resend", 0, mpRelayLine(t, paused, m.session)},
	} {
		if wrong, resent := mpTakenTimes(m, c.took).notOnceUnlessResent([]mpMessage{m}, c.output); len(wrong) != 1 || len(resent) > 0 {
			t.Errorf("%s: refused %v, passed %v; want it refused", c.name, wrong, resent)
		}
	}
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
