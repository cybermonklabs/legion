package driver

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestManualCompactionKeepsItsRequestUntilItsOwnTerminal(t *testing.T) {
	t.Parallel()
	s := &session{}
	requested := mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: "manual", Method: event.MethodSoft})
	requested.Seq = 5
	if err := s.observeManualCompaction(requested, true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind event.Kind
		body any
	}{
		{event.KindCheckpoint, event.Checkpoint{RequestSeq: 0}},
		{event.KindCompactionFailed, event.CompactionFailed{RequestSeq: 0, Reason: event.ReasonStopping}},
		{event.KindCompactionFailed, event.CompactionFailed{RequestSeq: 4, Reason: event.ReasonStopping}},
	} {
		ev := mustEvent(t, tc.kind, event.AuthorDriver, tc.body)
		ev.Seq = 6
		if err := s.observeManualCompaction(ev, true); err != nil {
			t.Fatal(err)
		}
		if s.manual.seq != requested.Seq {
			t.Fatalf("%s for another request cleared manual request %d", tc.kind, requested.Seq)
		}
	}
	terminal := mustEvent(t, event.KindCompactionFailed, event.AuthorDriver, event.CompactionFailed{RequestSeq: 5, Reason: event.ReasonStopping})
	terminal.Seq = 7
	if err := s.observeManualCompaction(terminal, true); err != nil || s.manual.seq != 0 {
		t.Fatalf("matching terminal leaves manual %+v, %v", s.manual, err)
	}
}
