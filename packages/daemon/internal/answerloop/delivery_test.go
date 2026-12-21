package answerloop

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

// answerHandoff is the loop's own answer handed back to this daemon: the message the answer one
// stopped agent gave was sent to the asker as, carrying the marker every reply the loop posts
// ends with, and handed off because the asker is stopped too.
func answerHandoff(target, sender, eventID, dedupeKey, text string) intake.Handoff {
	topic := "notifications.agent." + target
	return intake.Handoff{
		OriginalTopic: topic, TargetSession: target, RoleToken: string(testerToken), Project: project,
		Envelope: intake.HandoffEnvelope{EventID: eventID, Source: "agent", SourceEventID: "s", SourceSession: sender,
			Topic: topic, DedupeKey: dedupeKey, PayloadSummary: text, InReplyTo: "evt-asked", TraceID: "t"},
	}
}

// keptSend is the listener send that gives the loop's own answer, text, back to the stopped
// ses_asker for the listener to keep: from the answering ses_tester, in reply to the envelope the
// asker asked in, under the hand-off's dedupe key, and with `"handoff": false`, which the listener
// never hands to a daemon (optedOutOfHandoff).
func keptSend(text, dedupeKey string) request {
	return request{"POST", "/v1/messages/send", map[string]any{"target_session": "ses_asker", "source": "agent",
		"source_session": "ses_tester", "message": text, "in_reply_to": "evt-asked", "idempotency_key": dedupeKey, "handoff": false}}
}

// The loop's own answer, sent in one stopped agent's name to an asker that is stopped too and not
// released, is handed back to this daemon by the listener. It is never answered — no model call,
// no question recorded, nothing posted — and nothing is written into the asker's conversation: it
// is sent to the asker's session again, its text, its sender and its reply-to as they were, with
// `"handoff": false`, so the listener keeps it for that stopped session, which reads it when it
// next runs, rather than handing it back again. Its idempotency key is the hand-off's dedupe key,
// not the key the first send used (the question's id, which the listener answered as a hand-off):
// the same hand-off delivered again, and one the daemon is handed after a restart, are sent under
// that one key, which the listener stores once.
func TestTheLoopsOwnAnswerIsKeptForAStoppedAsker(t *testing.T) {
	const firstKey = "0123456789abcdef0123456789abcdef"
	const dedupeKey = "agent.ses_asker." + firstKey
	r := newRig(t)
	path := r.conversation("ses_asker", testerToken, 0)
	before := fileContent(t, path)
	answer := "Plum, from Which?\n\n" + intake.AnswerMarker + firstKey + " -->"
	handoff := answerHandoff("ses_asker", "ses_tester", "evt-9", dedupeKey, answer)
	r.receive(handoff)
	r.receive(handoff)
	r.restart()
	r.receive(handoff)

	sends := r.listener.posts()
	want := keptSend(answer, dedupeKey)
	if len(sends) != 3 {
		t.Fatalf("listener posts = %s; want the answer sent again at each of its three hand-offs", describe(sends))
	}
	for _, send := range sends {
		if !reflect.DeepEqual(send, want) {
			t.Fatalf("listener post = %s; want %s", describe([]request{send}), describe([]request{want}))
		}
		if send.Body["idempotency_key"] == firstKey {
			t.Fatalf("the answer is sent again under the first send's key %s", firstKey)
		}
	}
	if got := r.answerCount(); got != 0 {
		t.Errorf("model calls = %d; want none for the loop's own answer", got)
	}
	if got := r.questions(); len(got) != 0 {
		t.Errorf("questions recorded = %v; want none", got)
	}
	if posts := r.dispatch.posts(); len(posts) != 0 || len(r.rec.wakes) != 0 {
		t.Errorf("Dispatch posts = %s, wakes %+v; want none", describe(posts), r.rec.wakes)
	}
	if after := fileContent(t, path); after != before {
		t.Errorf("the asker's conversation was written to:\n%s", strings.TrimPrefix(after, before))
	}
}

type rejectedAnswerSender struct {
	Envoy
	err error
}

func (s rejectedAnswerSender) Send(context.Context, notify.Message) error { return s.err }

func TestKeepingAnAnswerDropsOnlyPermanentDelegationRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		drop bool
	}{
		{"policy refused the sender", ErrDelegationRefused, true},
		{"broker unavailable", errors.New("broker unavailable"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.conversation("ses_asker", testerToken, 0)
			r.loop.cfg.ReplyEnvoy = func(string) Envoy { return rejectedAnswerSender{err: tc.err} }
			h := answerHandoff("ses_asker", "ses_tester", "evt-9", "agent.ses_asker.k9",
				"Plum.\n\n"+intake.AnswerMarker+"k9 -->")
			dropped, err := r.loop.Receive(r.ctx, h, nil)
			if dropped != tc.drop || (tc.drop && err != nil) || (!tc.drop && !errors.Is(err, tc.err)) {
				t.Errorf("Receive = (%t, %v); want dropped = %t, and only an outage returned for retry", dropped, err, tc.drop)
			}
		})
	}
}

// A hand-off the loop's answer came back on while the asker's claim runs its conversation is sent
// the same way, and the running agent takes it live, through the listener's direct-message route,
// in its sender's own words and for its own session alone (`handoff: false`): the hand-off is done
// with, nothing is left to be delivered again, and nothing is written into the conversation.
func TestTheLoopsOwnAnswerReachesARunningAskerLive(t *testing.T) {
	r := newRig(t)
	path := r.conversation("ses_asker", testerToken, 0)
	before := fileContent(t, path)
	r.gate.set(r.gate.running, "ses_asker", true)
	answer := "Plum.\n\n" + intake.AnswerMarker + "k9 -->"
	if dropped, err := r.loop.Receive(r.ctx, answerHandoff("ses_asker", "ses_tester", "evt-9", "agent.ses_asker.k9", answer), nil); err != nil || dropped {
		t.Fatalf("Receive = dropped %t, %v; want the answer given to the running asker", dropped, err)
	}
	if sends := r.listener.posts(); len(sends) != 1 || !reflect.DeepEqual(sends[0], keptSend(answer, "agent.ses_asker.k9")) {
		t.Fatalf("listener posts = %s; want %s", describe(sends), describe([]request{keptSend(answer, "agent.ses_asker.k9")}))
	}
	if after := fileContent(t, path); after != before {
		t.Errorf("the running asker's conversation was written to:\n%s", strings.TrimPrefix(after, before))
	}
	if got := r.answerCount(); got != 0 {
		t.Errorf("model calls = %d; want none", got)
	}
}

// An asker whose claim the daemon released still gets the loop's own answer through its wake, as
// before: one wake, keyed by the hand-off's identity and telling the answer word for word, however
// often the hand-off comes; no send to its session, no model call, no question recorded.
func TestAReleasedAskerGetsTheLoopsOwnAnswerThroughItsWake(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_asker", testerToken, 0)
	r.gate.set(r.gate.released, "ses_asker", true)
	answer := "Plum.\n\n" + intake.AnswerMarker + "k9 -->"
	handoff := answerHandoff("ses_asker", "ses_tester", "evt-9", "agent.ses_asker.k9", answer)
	r.receive(handoff)
	r.receive(handoff)
	if len(r.rec.wakes) != 1 || r.rec.wakes[0].Session != "ses_asker" || r.rec.wakes[0].Key != QuestionID(project, "agent.ses_asker.k9", string(testerToken)) ||
		!strings.Contains(r.rec.wakes[0].Text, answer) {
		t.Fatalf("wakes = %+v; want one for ses_asker, keyed by the hand-off, telling the answer", r.rec.wakes)
	}
	if sends := r.listener.posts(); len(sends) != 0 || r.answerCount() != 0 || len(r.questions()) != 0 {
		t.Fatalf("listener posts %s, %d model calls, questions %+v; want none", describe(sends), r.answerCount(), r.questions())
	}
}
