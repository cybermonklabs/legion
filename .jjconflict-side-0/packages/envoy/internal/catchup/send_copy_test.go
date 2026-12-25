package catchup

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// withSender gives s a current sending connection with no client: a decision that sends would
// panic on it, so each test here also proves its decisions sent nothing.
func withSender(s *Service) {
	s.senders.current = &sendingConn{s: s, serial: make(chan struct{}, 1)}
}

func TestASendDecidesAfterItsHoldAndAgainAfterAnAppliedChange(t *testing.T) {
	s := &Service{}
	withSender(s)
	s.passes.state = passState{identity: "control", seq: 1}
	s.hooks.sendHeld = func(context.Context, bus.SubjectWrite) { s.passes.state.seq = 2 }
	calls := 0
	verdict, err := s.sendCopy(context.Background(), bus.SubjectWrite{Subject: "test"}, func(view passView) (bus.SubjectWrite, copyVerdict, error) {
		calls++
		if calls == 1 {
			if view.Seq != 2 {
				t.Fatalf("decision ran before hold: %d", view.Seq)
			}
			s.passes.state.seq = 3
			return bus.SubjectWrite{Subject: "test"}, copySend, nil
		}
		if view.Seq != 3 {
			t.Fatalf("decision kept stale applied position %d", view.Seq)
		}
		return bus.SubjectWrite{}, copyWithhold, nil
	})
	if err != nil || verdict != copyWithhold || calls != 2 {
		t.Fatalf("send outcome %v %v, decisions %d", verdict, err, calls)
	}
}

func TestAWaitingSendHandsNothingToItsSender(t *testing.T) {
	s := &Service{}
	withSender(s)
	verdict, err := s.sendCopy(context.Background(), bus.SubjectWrite{Subject: "test"}, func(passView) (bus.SubjectWrite, copyVerdict, error) {
		return bus.SubjectWrite{}, copyWait, &copyWaitError{cause: causeNoLine, project: "PROJW"}
	})
	if verdict != copyWait || !errors.Is(err, errVisibilityWait) {
		t.Fatalf("waiting send verdict %v, error %v", verdict, err)
	}
}

func TestACopyWithNoSendingConnectionDecidesNothing(t *testing.T) {
	s := &Service{}
	verdict, err := s.sendCopy(context.Background(), bus.SubjectWrite{Subject: "test"}, func(passView) (bus.SubjectWrite, copyVerdict, error) {
		t.Fatal("a copy decided with no sending connection")
		return bus.SubjectWrite{}, copySend, nil
	})
	if verdict != copyWait || !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("send with no sending connection: verdict %v, error %v", verdict, err)
	}
}
