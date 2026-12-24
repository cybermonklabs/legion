package handle

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

type stored map[string]engineevent.EngineRuntimeHandle

func (s stored) RuntimeHandle(_ context.Context, handle string) (engineevent.EngineRuntimeHandle, error) {
	work, ok := s[handle]
	if !ok {
		return engineevent.EngineRuntimeHandle{}, errors.New("no such handle")
	}
	return work, nil
}

func TestAHandleResolvesOnlyToTheWorkItsRequestNames(t *testing.T) {
	t.Parallel()
	request := Request{Issue: "LEGION-208", Role: "implementer", RequestID: "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e", RuntimeHandle: "rh-1",
		RunEpoch: 1, ModeEpoch: 2}
	work := engineevent.EngineRuntimeHandle{RuntimeHandle: "rh-1", IssueKey: "LEGION-208", Role: "implementer",
		RequestID: "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e", RunEpoch: 1, ModeEpoch: 2, TaskID: "t1", Brief: "Change the widget."}
	got, err := Resolve(context.Background(), stored{"rh-1": work}, request)
	if err != nil || got.Brief != work.Brief {
		t.Fatalf("Resolve = %+v, %v; want the handle's work", got, err)
	}
	for name, change := range map[string]func(*engineevent.EngineRuntimeHandle){
		"another run epoch":  func(w *engineevent.EngineRuntimeHandle) { w.RunEpoch = 2 },
		"another mode epoch": func(w *engineevent.EngineRuntimeHandle) { w.ModeEpoch = 3 },
		"another request":    func(w *engineevent.EngineRuntimeHandle) { w.RequestID = "11111111-7c8f-4b2a-9d3e-1f2a3b4c5d6e" },
		"another role":       func(w *engineevent.EngineRuntimeHandle) { w.Role = "tester" },
		"another issue":      func(w *engineevent.EngineRuntimeHandle) { w.IssueKey = "LEGION-209" },
	} {
		other := work
		change(&other)
		if _, err := Resolve(context.Background(), stored{"rh-1": other}, request); !errors.Is(err, ErrStale) {
			t.Errorf("a handle naming %s resolved with %v, want ErrStale", name, err)
		}
	}
	if _, err := Resolve(context.Background(), stored{}, request); err == nil || errors.Is(err, ErrStale) {
		t.Fatalf("an unreadable handle resolved with %v, want the read's error", err)
	}
}

func TestTheFirstTurnHoldsTheBriefCheckoutAndInputs(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	text := FirstTurn(engineevent.EngineRuntimeHandle{IssueKey: "LEGION-208", RequestID: "req-1", TaskID: "t1", WorkLabel: "the change",
		Brief: "Change the widget.", Checkout: engineevent.EngineCheckout{Repo: "acme/widgets", Ref: "legion-208-t1", Commit: &commit},
		Inputs: []engineevent.EngineWorkReport{{HandoffID: "h1", RequestID: "req-0", Author: "ses-0", Outcome: "pass"}}})
	for _, want := range []string{"Issue LEGION-208, session request req-1, task t1 (the change).",
		"repository acme/widgets, ref legion-208-t1, commit " + commit, "Change the widget.", "Report h1 of request req-0 by session ses-0: pass"} {
		if !strings.Contains(text, want) {
			t.Errorf("the first turn %q holds no %q", text, want)
		}
	}
}
