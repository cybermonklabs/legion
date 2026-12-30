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

func answerHandoff(target, sender, eventID, dedupeKey, text string) intake.Handoff {
	topic := "notifications.agent." + target
	return intake.Handoff{
		OriginalTopic: topic, TargetSession: target, RoleToken: string(testerToken), Project: project,
		Envelope: intake.HandoffEnvelope{EventID: eventID, Source: "agent", SourceEventID: "s", SourceSession: sender,
			Topic: topic, DedupeKey: dedupeKey, PayloadSummary: text, InReplyTo: "evt-asked", TraceID: "t"},
	}
}

func keptSend(text, dedupeKey string) request {
	return request{"POST", "/v1/messages/send", map[string]any{"target_session": "ses_asker", "source": "agent",
		"source_session": "ses_tester", "message": text, "in_reply_to": "evt-asked", "idempotency_key": dedupeKey, "handoff": false}}
}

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

func TestARefusedSenderLeavesTheAskersHandoffUnacknowledged(t *testing.T) {
	for _, failure := range []error{ErrDelegationRefused, errors.New("broker unavailable")} {
		r := newRig(t)
		r.conversation("ses_asker", testerToken, 0)
		const key = "agent.ses_asker.k9"
		answer := "Plum.\n\n" + intake.AnswerMarker + "k9 -->"
		h := answerHandoff("ses_asker", "ses_tester", "evt-9", key, answer)
		r.loop.cfg.ReplyEnvoy = func(session string) Envoy {
			if session != "ses_tester" {
				t.Fatalf("tried to delegate a different session %s", session)
			}
			return rejectedAnswerSender{err: failure}
		}
		for attempt := 1; attempt <= 2; attempt++ {
			if dropped, err := r.loop.Receive(r.ctx, h, nil); dropped || !errors.Is(err, failure) || len(r.listener.posts()) != 0 || r.answerCount() != 0 {
				t.Fatalf("sender refusal was acknowledged or retried as the daemon on attempt %d: dropped=%t, error=%v", attempt, dropped, err)
			}
		}
	}
}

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
