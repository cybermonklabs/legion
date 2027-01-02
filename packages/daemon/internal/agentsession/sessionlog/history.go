package sessionlog

import (
	"context"
	"math"
	"sort"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// HistoryLog reads an already-authorized session and its inherited history. Authorization belongs
// to the caller: the requested session's history includes the fixed prefixes of its sources.
type HistoryLog interface {
	Head(context.Context, uuid.UUID) (Head, error)
	Range(context.Context, uuid.UUID, int64, int64) ([]event.Event, error)
	Line(context.Context, uuid.UUID, int64) ([]SeqRange, error)
	Checkpoints(context.Context, uuid.UUID) ([]CheckpointRef, error)
}

// HistoryReads are the bounded durable reads a compaction may need beyond its in-memory window.
type HistoryReads interface {
	Range(context.Context, uuid.UUID, int64, int64) ([]event.Event, error)
	Newest(context.Context, uuid.UUID, event.Kind, int64) (event.Event, bool, error)
}

type retainedLog struct {
	log   HistoryReads
	sid   uuid.UUID
	spans []retainedSpan
}

type retainedSpan struct {
	SeqRange
	owner uuid.UUID
}

// ReadRetainedLine fixes the active event ranges at headSeq. Future appends or historical
// requests below the most recent rewind cannot widen those ranges.
func ReadRetainedLine(ctx context.Context, log Log, head Head, headSeq int64) (HistoryReads, error) {
	line, err := log.Line(ctx, head.ID, headSeq)
	if err != nil {
		return nil, err
	}
	reader := &retainedLog{log: log, sid: head.ID}
	err = historyRange(ctx, log, head, 1, headSeq, func(owner uuid.UUID, from, to int64) error {
		for len(line) != 0 && line[0].From <= to {
			segment := line[0]
			start, end := max(from, segment.From), min(to, segment.To)
			if start <= end {
				reader.spans = append(reader.spans, retainedSpan{SeqRange{From: start, To: end}, owner})
			}
			if segment.To > to {
				break
			}
			line = line[1:]
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return reader, nil
}

func (r *retainedLog) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	if sid != r.sid {
		return nil, ErrNoSession
	}
	var out []event.Event
	first := sort.Search(len(r.spans), func(i int) bool { return r.spans[i].To >= from })
	for _, span := range r.spans[first:] {
		start, end := max(span.From, from), min(span.To, to)
		if start > end {
			break
		}
		part, err := r.log.Range(ctx, span.owner, start, end)
		if err != nil {
			return nil, err
		}
		if len(out) == 0 {
			out = part
		} else {
			out = append(out, part...)
		}
	}
	return out, nil
}

func (r *retainedLog) Newest(ctx context.Context, sid uuid.UUID, kind event.Kind, before int64) (event.Event, bool, error) {
	if sid != r.sid {
		return event.Event{}, false, ErrNoSession
	}
	end := sort.Search(len(r.spans), func(i int) bool { return r.spans[i].From > before })
	for i := end - 1; i >= 0; i-- {
		span := r.spans[i]
		ev, found, err := r.log.Newest(ctx, span.owner, kind, min(span.To, before))
		if err != nil {
			return event.Event{}, false, err
		}
		if found && ev.Seq >= span.From {
			return ev, true, nil
		}
	}
	return event.Event{}, false, nil
}

// HistoryRange reads the requested session's stored events and the inherited prefixes, including
// abandoned events. Each event retains the ID of the session that stored it.
func HistoryRange(ctx context.Context, log HistoryLog, head Head, from, to int64) ([]event.Event, error) {
	var events []event.Event
	err := historyRange(ctx, log, head, from, min(to, head.HeadSeq), func(sid uuid.UUID, from, to int64) error {
		part, err := log.Range(ctx, sid, from, to)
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

// HistoryAbandoned marks events off the line at head, without rereading checkpoint windows.
func HistoryAbandoned(ctx context.Context, log HistoryLog, head Head, from, to int64) ([]int64, error) {
	from, to = max(1, from), min(to, head.HeadSeq)
	if from > to {
		return nil, nil
	}
	line, err := log.Line(ctx, head.ID, head.HeadSeq)
	if err != nil {
		return nil, err
	}
	var abandoned []int64
	err = historyRange(ctx, log, head, from, to, func(sid uuid.UUID, from, to int64) error {
		var checkpoints []CheckpointRef
		loaded := false
		for offset := range to - from + 1 {
			seq := from + offset
			if OnLine(line, seq) {
				continue
			}
			// The line omits checkpoints as well as abandoned events.
			if !loaded {
				var err error
				checkpoints, err = log.Checkpoints(ctx, sid)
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

type callHistoryLog interface {
	Head(context.Context, uuid.UUID) (Head, error)
	CallPlanned(context.Context, uuid.UUID, string, int64) (bool, error)
	Chunks(context.Context, uuid.UUID, string, int, int) ([]byte, error)
}

// HistoryChunks reads chunks of the nearest log that planned callID within the inherited prefix.
// found distinguishes an existing call without chunks from an ID no visible log planned.
func HistoryChunks(ctx context.Context, log callHistoryLog, sid uuid.UUID, fork *ForkPoint, callID string, from, to int) (data []byte, found bool, err error) {
	at := int64(math.MaxInt64)
	for {
		// Call IDs are local to a log. A nearer call still owns its ID when it has no chunks.
		planned, err := log.CallPlanned(ctx, sid, callID, at)
		if err != nil {
			return nil, false, err
		}
		if planned {
			data, err := log.Chunks(ctx, sid, callID, from, to)
			return data, true, err
		}
		if fork == nil {
			return nil, false, nil
		}
		source, err := log.Head(ctx, fork.Session)
		if err != nil {
			return nil, false, err
		}
		sid, fork, at = fork.Session, source.Spec.Fork, min(at, fork.Seq)
	}
}

// historyRange visits the owning logs in sequence order. A fork's cut does not move when its
// source rewinds.
func historyRange(ctx context.Context, log HistoryLog, head Head, from, to int64, visit func(uuid.UUID, int64, int64) error) error {
	if from > to {
		return nil
	}
	fork := head.Spec.Fork
	if fork != nil && from <= fork.Seq {
		source, err := log.Head(ctx, fork.Session)
		if err != nil {
			return err
		}
		if err := historyRange(ctx, log, source, from, min(to, fork.Seq), visit); err != nil {
			return err
		}
		if to <= fork.Seq {
			return nil
		}
		from = fork.Seq + 1
	}
	return visit(head.ID, from, to)
}
