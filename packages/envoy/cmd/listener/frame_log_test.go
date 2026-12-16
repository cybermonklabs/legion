// The frames a row's sessions answered, and the exactly-once check the rows of the two-pod suite
// end on. They are outside the multiprocess tag, so the package's untagged test targets
// (listener_test and its parts) exercise the check on every change that reaches them: the
// multiprocess target (listener_multiprocess_test) runs the two-pod rows alone, off pull requests,
// and a guard no pull request runs guards less. The session stand-in that fills the log in, and
// the row helpers that read it, are the tagged harness's (multiprocess_harness_test.go).

package main

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"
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

// mpFrameLog is the frames the row's sessions answered, by session id, in the order they
// answered them: the part of the harness's session stand-in (mpNATSSession, which embeds it)
// that the row checks read. A frame held or naked is no entry here: the session never took it.
type mpFrameLog struct {
	mu     sync.Mutex
	frames map[string][]mpFrame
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
