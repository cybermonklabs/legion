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

type mpMessage struct {
	event     string
	session   string
	published time.Time
}

type mpFrame struct {
	event string
	at    time.Time
}

var mpEventMark = regexp.MustCompile(`mp-event=([A-Za-z0-9_-]+)`)

type mpFrameLog struct {
	mu     sync.Mutex
	frames map[string][]mpFrame
	routed map[string]string
}

func (l *mpFrameLog) route(mark string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.routed == nil {
		l.routed = map[string]string{}
	}
	l.routed[mark] = ""
}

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

var relayResendCauses = append([]string{
	"session relay stopped; it gave the server back the messages it held",
	"session relay stopped; it could not give the server back every message it held",
}, relayCopyCauses...)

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

const mpConsumerReadAge = time.Second

type mpConsumerRead struct {
	at, created      time.Time
	floor, delivered uint64
	open             int
}

// permittedRepeat says whether m's second copy is the repeat that a cut connection permits, with the
// reason. The first copy came before the cut: before admitted, when the server took the pods back,
// and none was connected between the two. And the last read before the second copy, of the consumer
// that sent the first, shows that the server had not confirmed m: the confirmed position is below m,
// and each of the session's messages above that position is open. The position moves only over an
// unbroken run, so alone it can stand below a message that the server has confirmed. A read older
// than mpConsumerReadAge shows nothing, since a confirmation can have come after it. sent holds
// every message to the session, and stored the stream sequence of each.
func (l *mpFrameLog) permittedRepeat(m mpMessage, sent []mpMessage, stored map[string]uint64, admitted time.Time, reads []mpConsumerRead) (reason string, permitted bool) {
	l.mu.Lock()
	var came []time.Time
	for _, frame := range l.frames[m.session] {
		if frame.event == m.event {
			came = append(came, frame.at)
		}
	}
	l.mu.Unlock()
	if len(came) != 2 {
		return fmt.Sprintf("it came %d times", len(came)), false
	}
	if !came[0].Before(admitted) || came[1].Before(admitted) {
		return "its copies did not come one before the cut and one after it", false
	}
	var last mpConsumerRead
	for _, read := range reads {
		if read.at.Before(came[1]) && read.created.Equal(reads[0].created) {
			last = read
		}
	}
	if last.at.IsZero() {
		return "its consumer was not read before its second copy", false
	}
	if age := came[1].Sub(last.at); age > mpConsumerReadAge {
		return fmt.Sprintf("the last read of its consumer was %s old at its second copy, want at most %s", age.Round(time.Millisecond), mpConsumerReadAge), false
	}
	above := 0
	for _, other := range sent {
		sequence, known := stored[other.event]
		if !known {
			return fmt.Sprintf("the stream sequence of %s is not known", other.event), false
		}
		if sequence > last.floor && sequence <= last.delivered {
			above++
		}
	}
	reason = fmt.Sprintf("it is at stream sequence %d; %s before its second copy the server had delivered up to %d and confirmed up to %d, with %d of the session's %d messages between open",
		stored[m.event], came[1].Sub(last.at).Round(time.Millisecond), last.delivered, last.floor, last.open, above)
	return reason, stored[m.event] > last.floor && stored[m.event] <= last.delivered && last.open == above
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

func mpRelayLine(t *testing.T, msg, sessionID string) string {
	t.Helper()
	line, err := json.Marshal(map[string]string{"level": "INFO", "msg": msg, "session_id": sessionID})
	if err != nil {
		t.Fatal(err)
	}
	return string(line)
}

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

// A cut connection permits one repeat: of a message answered just before the cut whose
// confirmation never reached the server. Each other row takes one part of that away, and the check
// must refuse it.
func TestARepeatIsPermittedOnlyForAMessageTheServerNeverConfirmed(t *testing.T) {
	t.Parallel()
	const session = "ses_mp_cut"
	admitted := time.Now()
	at := func(seconds float64) time.Time { return admitted.Add(time.Duration(seconds * float64(time.Second))) }
	earlier, m := mpMessage{event: "evt-mp-earlier", session: session}, mpMessage{event: "evt-mp-cut", session: session}
	made, madeAgain := at(-10), at(1)
	open := mpConsumerRead{at: at(1.9), created: made, floor: 10, delivered: 13, open: 1}
	confirmed := mpConsumerRead{at: at(1.9), created: made, floor: 13, delivered: 13}
	twice := []float64{-2, 2}
	for _, row := range []struct {
		name      string
		came      []float64
		earlier   uint64
		reads     []mpConsumerRead
		unstored  bool
		permitted bool
	}{
		{name: "never confirmed", came: twice, earlier: 10, reads: []mpConsumerRead{open}, permitted: true},
		{name: "never confirmed, nor the message before it", came: twice, earlier: 11, reads: []mpConsumerRead{{at: at(1.9), created: made, floor: 10, delivered: 13, open: 2}}, permitted: true},
		{name: "confirmed only after the second copy", came: twice, earlier: 10, reads: []mpConsumerRead{open, {at: at(2.1), created: made, floor: 13, delivered: 13}}, permitted: true},
		{name: "confirmed", came: twice, earlier: 10, reads: []mpConsumerRead{open, confirmed}},
		{name: "confirmed above a message that is open", came: twice, earlier: 11, reads: []mpConsumerRead{open}},
		{name: "confirmed on the consumer that a new one replaced", came: twice, earlier: 10, reads: []mpConsumerRead{confirmed, {at: at(1.95), created: madeAgain, floor: 10, delivered: 13, open: 1}}},
		{name: "not delivered by the last read", came: twice, earlier: 10, reads: []mpConsumerRead{{at: at(1.9), created: made, floor: 10, delivered: 12}}},
		{name: "last read too long before the second copy", came: twice, earlier: 10, reads: []mpConsumerRead{{at: at(0.9), created: made, floor: 10, delivered: 13, open: 1}}},
		{name: "never read before the second copy", came: twice, earlier: 10, reads: []mpConsumerRead{{at: at(2.1), created: made, floor: 10, delivered: 13, open: 1}}},
		{name: "first copy after the cut", came: []float64{1, 2}, earlier: 10, reads: []mpConsumerRead{open}},
		{name: "both copies before the cut", came: []float64{-2, -1}, earlier: 10, reads: []mpConsumerRead{{at: at(-1.5), created: made, floor: 10, delivered: 13, open: 1}}},
		{name: "a third copy", came: []float64{-2, 2, 3}, earlier: 10, reads: []mpConsumerRead{open}},
		{name: "no known stream sequence", came: twice, earlier: 10, reads: []mpConsumerRead{open}, unstored: true},
	} {
		log := &mpFrameLog{frames: map[string][]mpFrame{}}
		for _, seconds := range row.came {
			log.frames[session] = append(log.frames[session], mpFrame{event: m.event, at: at(seconds)})
		}
		stored := map[string]uint64{earlier.event: row.earlier, m.event: 13}
		if row.unstored {
			delete(stored, m.event)
		}
		if reason, permitted := log.permittedRepeat(m, []mpMessage{earlier, m}, stored, admitted, row.reads); permitted != row.permitted {
			t.Errorf("%s: permitted %t, want %t: %s", row.name, permitted, row.permitted, reason)
		}
	}
}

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
		want                string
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
