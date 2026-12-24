package reqctx

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestHistoryRefusalChangesTheNextRequestAfterResume(t *testing.T) {
	head := WindowHead(head(), tools)
	s := &script{t: t, digest: head.Digest}
	s.input("original question")
	s.reply(model, "visible prior answer")
	w, err := Resume(nil, s.events)
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(kind event.HistoryRefusal) {
		s.add(event.KindModelReply, event.AuthorDriver, event.ModelReply{Model: model, API: string(target.API), ReplayScope: target.ReplayScope,
			RequestSeq: s.events[len(s.events)-1].Seq, Fault: &event.Fault{Status: 400, HistoryRefusal: kind}})
		w.Append(s.events[len(s.events)-1])
	}
	dump := func(window *Window, dest Target) string {
		t.Helper()
		r, err := window.Build(head, dest)
		if err != nil {
			t.Fatal(err)
		}
		return render(append(append([]agentloop.Message{}, r.History...), r.Input...))
	}
	if got := dump(&w, target); !strings.Contains(got, "thinking about") {
		t.Fatalf("control has no opaque history: %s", got)
	}
	refuse(event.HistoryRefusedOpaque)
	if got := dump(&w, target); strings.Contains(got, "thinking about") || !strings.Contains(got, "visible prior answer") {
		t.Fatalf("opaque refusal lost visible history or kept thinking: %s", got)
	}
	refuse(event.HistoryRefusedPlain)
	s.input("new question")
	w.Append(s.events[len(s.events)-1])
	resumed, err := Resume(nil, s.events)
	if err != nil {
		t.Fatal(err)
	}
	for _, window := range []*Window{&w, &resumed} {
		if got := dump(window, target); strings.Contains(got, "prior answer") || !strings.Contains(got, "new question") {
			t.Fatalf("plain refusal resent rejected history or lost new input: %s", got)
		}
		other := target
		other.ReplayScope = "other-account"
		if got := dump(window, other); !strings.Contains(got, "prior answer") {
			t.Fatalf("one destination's refusal affected another: %s", got)
		}
	}
}
