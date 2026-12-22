package driver

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (s *session) Range(ctx context.Context, from, to int64) ([]event.Event, error) {
	log := s.log()
	head, err := log.Head(ctx, s.id)
	if err != nil {
		return nil, err
	}
	return sessionlog.HistoryRange(ctx, log, head, from, to)
}

func (s *session) Abandoned(ctx context.Context, from, to int64) ([]int64, error) {
	log := s.log()
	head, err := log.Head(ctx, s.id)
	if err != nil {
		return nil, err
	}
	return sessionlog.HistoryAbandoned(ctx, log, head, from, to)
}

func (s *session) Chunks(ctx context.Context, callID string, from, to int) ([]byte, error) {
	data, found, err := sessionlog.HistoryChunks(ctx, s.log(), s.id, s.head.Spec.Fork, callID, from, to)
	if err != nil || len(data) != 0 {
		return data, err
	}
	if found {
		return nil, &refusal{fmt.Errorf("call %q has no output in the requested chunk range", callID)}
	}
	return nil, &refusal{fmt.Errorf("no call %q in this session's history", callID)}
}
