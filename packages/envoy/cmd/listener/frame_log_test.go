package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

type mpMessage struct {
	event     string
	session   string
	published time.Time
	took      time.Duration
}

type mpFrame struct {
	event string
	seq   uint64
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
	return l.notOnceUnlessResentOrCut(messages, nil, outputs...)
}

type mpCutPosition struct {
	floor, delivered uint64
	open             int
	err              error
}

type mpCut struct {
	began, restored time.Time
	positions       map[string]mpCutPosition
}

const mpCutAnswerWindow = time.Second

const (
	relayLostPrefix = "session relay lost its NATS connection to "
	relayLostSuffix = "; it restarts at the ack floor once the connection is back"
)

func (l *mpFrameLog) notOnceUnlessResentOrCut(messages []mpMessage, cut *mpCut, outputs ...string) (wrong, resent []string) {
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
			if cut != nil {
				if why, announced := l.repeatAcross(*cut, m, outputs); announced {
					resent = append(resent, fmt.Sprintf("%s to %s delivered 2 times, %s", m.event, m.session, why))
				} else {
					wrong = append(wrong, fmt.Sprintf("%s to %s delivered 2 times, which the cut does not explain: %s", m.event, m.session, why))
				}
				continue
			}
		}
		if took != 1 {
			wrong = append(wrong, fmt.Sprintf("%s to %s delivered %d times", m.event, m.session, took))
		}
	}
	return wrong, resent
}

func (l *mpFrameLog) repeatAcross(cut mpCut, m mpMessage, outputs []string) (string, bool) {
	l.mu.Lock()
	frames := slices.Clone(l.frames[m.session])
	l.mu.Unlock()
	var copies []mpFrame
	for _, frame := range frames {
		if frame.event == m.event {
			copies = append(copies, frame)
		}
	}
	if len(copies) != 2 {
		return fmt.Sprintf("%d of its copies reached %s", len(copies), m.session), false
	}
	first, second := copies[0], copies[1]
	if first.seq != second.seq {
		return fmt.Sprintf("its copies name stream sequences %d and %d", first.seq, second.seq), false
	}
	if !first.at.Before(cut.restored) || !second.at.After(cut.restored) {
		return fmt.Sprintf("its copies were answered %+.3f s and %+.3f s from the grant's return, want the first before it and the second after",
			first.at.Sub(cut.restored).Seconds(), second.at.Sub(cut.restored).Seconds()), false
	}
	var lost time.Time
	for _, output := range outputs {
		for _, at := range relayLostTimes(output, m.session) {
			if !at.Before(cut.began) && at.Before(cut.restored) && at.Sub(first.at) <= mpCutAnswerWindow {
				lost = at
			}
		}
	}
	if lost.IsZero() {
		return fmt.Sprintf("its relay logged no lost connection during the cut within %s after its first copy", mpCutAnswerWindow), false
	}
	position, read := cut.positions[m.session]
	switch {
	case !read:
		return "the server's position of its consumer was not read during the cut", false
	case position.err != nil:
		return fmt.Sprintf("the server's position of its consumer was not read during the cut: %v", position.err), false
	case first.seq <= position.floor:
		return fmt.Sprintf("the server had confirmed it: its stream sequence %d is at or below the ack floor %d", first.seq, position.floor), false
	case first.seq > position.delivered:
		return fmt.Sprintf("the server had not delivered it by the cut: its stream sequence %d is past the last delivered, %d", first.seq, position.delivered), false
	}
	above := map[uint64]bool{}
	for _, frame := range frames {
		if frame.seq > position.floor && frame.seq <= position.delivered {
			above[frame.seq] = true
		}
	}
	if len(above) != position.open {
		return fmt.Sprintf("the server held %d messages open, and %s took %d above the ack floor %d through %d, so stream sequence %d may be confirmed",
			position.open, m.session, len(above), position.floor, position.delivered, first.seq), false
	}
	return fmt.Sprintf("answered %+.3f s from its relay's lost connection and open at the cut: stream sequence %d, ack floor %d, delivered through %d, %d open",
		first.at.Sub(lost).Seconds(), first.seq, position.floor, position.delivered, position.open), true
}

func relayLostTimes(output, sessionID string) []time.Time {
	var times []time.Time
	for line := range strings.SplitSeq(output, "\n") {
		var record struct {
			Msg       string    `json:"msg"`
			SessionID string    `json:"session_id"`
			Time      time.Time `json:"ts"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.SessionID != sessionID || record.Time.IsZero() ||
			!strings.HasPrefix(record.Msg, relayLostPrefix) || !strings.HasSuffix(record.Msg, relayLostSuffix) {
			continue
		}
		times = append(times, record.Time)
	}
	return times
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

type mpCutCase struct {
	m      mpMessage
	lost   time.Time
	frames []mpFrame
	cut    mpCut
	output string
}

func mpLostLine(t *testing.T, msg, sessionID string, at time.Time) string {
	t.Helper()
	line, err := json.Marshal(map[string]string{"level": "INFO", "msg": msg, "session_id": sessionID, "ts": at.Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
	return string(line)
}

func mpCutRepeat(t *testing.T) *mpCutCase {
	t.Helper()
	lost := time.Now()
	m := mpMessage{event: "evt-mp-0010", session: "ses_mp_cut", published: lost.Add(-30 * time.Millisecond)}
	return &mpCutCase{
		m:    m,
		lost: lost,
		frames: []mpFrame{
			{event: "evt-mp-0008", seq: 10, at: lost.Add(-480 * time.Millisecond)},
			{event: m.event, seq: 12, at: lost.Add(-20 * time.Millisecond)},
			{event: m.event, seq: 12, at: lost.Add(550 * time.Millisecond)},
			{event: "evt-mp-0013", seq: 15, at: lost.Add(551 * time.Millisecond)},
		},
		cut: mpCut{began: lost.Add(-150 * time.Millisecond), restored: lost.Add(200 * time.Millisecond),
			positions: map[string]mpCutPosition{m.session: {floor: 10, delivered: 12, open: 1}}},
		output: mpLostLine(t, relayPullLost, m.session, lost),
	}
}

func (c *mpCutCase) check() (wrong, resent []string) {
	log := &mpFrameLog{frames: map[string][]mpFrame{c.m.session: c.frames}}
	return log.notOnceUnlessResentOrCut([]mpMessage{c.m}, &c.cut, c.output)
}

// notOnceUnlessResentOrCut, the check the replaced-connection rows end on, passes a second copy that
// the cut of the listener's links explains. The session answered the first copy no more than
// mpCutAnswerWindow before its relay logged that it lost its NATS connection, or after that line
// while the grant was still withdrawn, since no frame reaches a session while the links are down. The
// relay's acknowledgement of that answer did not reach the server: the consumer's position, read
// on the test's own connection during the cut, puts the message above the ack floor and at or below
// the last delivered message, and holds every message the session took in that range open. The
// relay restarts at the ack floor once the connection is back, so the second copy comes after the
// grant returns. The rows: the answer of the row "the interest cache cannot watch again"
// (20261230T063504Z-767970a4aa49-4a0e), 20 ms before the line; an answer just after the line; and a
// line of another step that ends the same way.
func TestTheOnceCheckPassesARepeatTheCutOfItsRelaysConnectionExplains(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*mpCutCase)
	}{
		{"answered just before the lost connection", func(*mpCutCase) {}},
		{"answered just after the lost connection", func(c *mpCutCase) { c.frames[1].at = c.lost.Add(5 * time.Millisecond) }},
		{"after a lost connection to restart the consumer", func(c *mpCutCase) { c.output = mpLostLine(t, relayRestartLost, c.m.session, c.lost) }},
	} {
		row := mpCutRepeat(t)
		c.change(row)
		if wrong, resent := row.check(); len(wrong) > 0 || len(resent) != 1 {
			t.Errorf("%s: refused %v, passed %v; want it passed once", c.name, wrong, resent)
		}
	}
}

// The control: notOnceUnlessResentOrCut refuses a second copy that the cut does not explain, though
// the relay logged its lost connection for the session, as it does for every session the cut
// reaches. The first row is a repeat of a message the server had confirmed: its acknowledgement
// reached the server, so the restart at the ack floor starts past it. The other rows break one
// condition each: the time of the first answer, the line, the copies, or the server's position.
func TestTheOnceCheckRefusesARepeatTheCutDoesNotExplain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*mpCutCase)
	}{
		{"a message the server had confirmed", func(c *mpCutCase) { c.cut.positions[c.m.session] = mpCutPosition{floor: 12, delivered: 12} }},
		{"answered more than the window before the lost connection", func(c *mpCutCase) {
			c.frames[1].at = c.lost.Add(-mpCutAnswerWindow - 100*time.Millisecond)
		}},
		{"a lost connection of another session", func(c *mpCutCase) { c.output = mpLostLine(t, relayPullLost, "ses_mp_other", c.lost) }},
		{"a relay line that announces no restart", func(c *mpCutCase) {
			c.output = mpLostLine(t, "session relay restarted the session's consumer", c.m.session, c.lost)
		}},
		{"a lost connection logged before the cut", func(c *mpCutCase) {
			c.output = mpLostLine(t, relayPullLost, c.m.session, c.cut.began.Add(-time.Millisecond))
		}},
		{"both copies before the grant came back", func(c *mpCutCase) { c.frames[2].at = c.cut.restored.Add(-time.Millisecond) }},
		{"the first copy after the grant came back", func(c *mpCutCase) { c.frames[1].at = c.cut.restored.Add(time.Millisecond) }},
		{"copies at two stream sequences", func(c *mpCutCase) { c.frames[2].seq = 13 }},
		{"three copies", func(c *mpCutCase) {
			c.frames = append(c.frames, mpFrame{event: c.m.event, seq: 12, at: c.lost.Add(600 * time.Millisecond)})
		}},
		{"no position read during the cut", func(c *mpCutCase) { delete(c.cut.positions, c.m.session) }},
		{"a position read that failed", func(c *mpCutCase) {
			c.cut.positions[c.m.session] = mpCutPosition{err: fmt.Errorf("nats: timeout")}
		}},
		{"a message the server had not delivered", func(c *mpCutCase) {
			c.cut.positions[c.m.session] = mpCutPosition{floor: 10, delivered: 11, open: 1}
		}},
		{"a later message above the floor confirmed", func(c *mpCutCase) {
			c.cut.positions[c.m.session] = mpCutPosition{floor: 10, delivered: 15, open: 1}
		}},
	} {
		row := mpCutRepeat(t)
		c.change(row)
		if wrong, resent := row.check(); len(wrong) != 1 || len(resent) > 0 {
			t.Errorf("%s: refused %v, passed %v; want it refused", c.name, wrong, resent)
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
