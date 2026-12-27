package catchup

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

func SendingClientForTest(s *Service) *bus.Client {
	if c := s.sending(); c != nil {
		return c.client
	}
	return nil
}

func FlushSendingForTest(ctx context.Context, s *Service) error { return s.flushSending(ctx) }

func SendOnForTest(ctx context.Context, s *Service, client *bus.Client, msg bus.SubjectWrite) error {
	s.senders.mu.Lock()
	var found *sendingConn
	for c := range s.senders.connections {
		if c.client == client {
			found = c
			break
		}
	}
	s.senders.mu.Unlock()
	if found == nil {
		return bus.ErrConnectionEnded
	}
	_, err := found.sendSelected(ctx, msg, nil, nil)
	return err
}

func SendDecidedForTest(ctx context.Context, s *Service, msg bus.SubjectWrite, decide func() (bus.SubjectWrite, bool, error)) (bool, error) {
	return s.sendSelected(ctx, msg, decide, nil)
}

func SendCheckedAnswerForTest(ctx context.Context, s *Service, msg bus.SubjectWrite, unchanged func() bool) (bool, error) {
	return s.sendSelected(ctx, msg, nil, unchanged)
}

func SendingStartPassedForTest(s *Service) bool { return s.causeHolds(servingStartWait) }
