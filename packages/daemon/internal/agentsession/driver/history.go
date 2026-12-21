package driver

import (
	"context"
	"fmt"
	"math"
	"sort"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (s *session) Range(ctx context.Context, from, to int64) ([]event.Event, error) {
	var events []event.Event
	err := s.historyRange(ctx, s.id, s.head.Spec.Fork, from, to, func(sid uuid.UUID, from, to int64) error {
		part, err := s.log().Range(ctx, sid, from, to)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			events = part
		} else {
			events = append(events, part...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

func (s *session) Abandoned(ctx context.Context, from, to int64) ([]int64, error) {
	head, err := s.log().Head(ctx, s.id)
	if err != nil {
		return nil, err
	}
	from, to = max(1, from), min(to, head.HeadSeq)
	if from > to {
		return nil, nil
	}
	line, err := s.log().Line(ctx, s.id, head.HeadSeq)
	if err != nil {
		return nil, err
	}
	var abandoned []int64
	err = s.historyRange(ctx, s.id, head.Spec.Fork, from, to, func(sid uuid.UUID, from, to int64) error {
		var checkpoints []sessionlog.CheckpointRef
		loaded := false
		for offset := range to - from + 1 {
			seq := from + offset
			if sessionlog.OnLine(line, seq) {
				continue
			}
			// The line omits checkpoints too. Use the index so a mark never rereads a window body.
			if !loaded {
				var err error
				checkpoints, err = s.log().Checkpoints(ctx, sid)
				if err != nil {
					return err
				}
				loaded = true
			}
			i := sort.Search(len(checkpoints), func(i int) bool { return checkpoints[i].Seq >= seq })
			if i == len(checkpoints) || checkpoints[i].Seq != seq {
				abandoned = append(abandoned, seq)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return abandoned, nil
}

func (s *session) Chunks(ctx context.Context, callID string, from, to int) ([]byte, error) {
	log := s.log()
	sid, fork := s.id, s.head.Spec.Fork
	if fork == nil {
		return log.Chunks(ctx, sid, callID, from, to)
	}
	at := int64(math.MaxInt64)
	for {
		// Call IDs are local to a log. A nearer call still owns its ID when it has no chunks.
		planned, err := log.CallPlanned(ctx, sid, callID, at)
		if err != nil {
			return nil, err
		}
		if planned {
			data, err := log.Chunks(ctx, sid, callID, from, to)
			if err != nil || len(data) != 0 {
				return data, err
			}
			return nil, &refusal{fmt.Errorf("call %q has no output in the requested chunk range", callID)}
		}
		if fork == nil {
			return nil, &refusal{fmt.Errorf("no call %q in this session's history", callID)}
		}
		source, err := log.Head(ctx, fork.Session)
		if err != nil {
			return nil, err
		}
		sid, fork, at = fork.Session, source.Spec.Fork, min(at, fork.Seq)
	}
}

// historyRange visits each owning session in order. A fork's cut is fixed even if the source rewinds later.
func (s *session) historyRange(ctx context.Context, sid uuid.UUID, fork *sessionlog.ForkPoint, from, to int64, visit func(uuid.UUID, int64, int64) error) error {
	if from > to {
		return nil
	}
	if fork != nil && from <= fork.Seq {
		source, err := s.log().Head(ctx, fork.Session)
		if err != nil {
			return err
		}
		if err := s.historyRange(ctx, fork.Session, source.Spec.Fork, from, min(to, fork.Seq), visit); err != nil {
			return err
		}
		if to <= fork.Seq {
			return nil
		}
		from = fork.Seq + 1
	}
	return visit(sid, from, to)
}
