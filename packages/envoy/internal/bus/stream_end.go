package bus

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const serverClocksApart = 5 * time.Second

// ErrOldStreamEnd says that NATS names an end of the stream before a message that a consumer was
// handed, and that no answer has told yet whether that is an old state of the stream or a stream that
// lost messages.
var ErrOldStreamEnd = errors.New("NATS answers with an old state of the stream")

// StreamPlace is where a consumer stands in a stream: Start is the sequence it goes on at, Handed the
// last sequence it was handed, and Epoch the StreamEpoch of the stream that handed it out, or 0 where
// the caller does not know it.
type StreamPlace struct {
	Start, Handed uint64
	Epoch         int64
}

// OldEnd remembers the first answer that named an end of the stream before a place, so that later
// answers can tell an old answer from a stream that lost messages. Quiet is how long an end that does
// not move is doubted: past it, the end counts as the stream's own. 0 doubts it until a message proves
// one or the other.
type OldEnd struct {
	Quiet time.Duration

	place           StreamPlace
	epoch           int64
	lowest, highest uint64
	answered, moved time.Time
}

// StartAt judges place against stream, the newest answer about the stream, and storedAt, which reads
// when the stream stored the message at a sequence. Where stream names an earlier creation than place,
// its own LastTime counts instead, since storedAt reads the stream that exists now. wentBack says that
// the stream lost messages that were handed out: start is then place.Start where the stream never
// ended before it, and the stream's first message otherwise. The error is ErrOldStreamEnd while
// nothing tells.
func (e *OldEnd) StartAt(ctx context.Context, place StreamPlace, stream NotificationStreamState,
	storedAt func(context.Context, uint64) (time.Time, error),
) (start uint64, wentBack bool, err error) {
	olderStream := stream.Epoch < place.Epoch
	behind := olderStream || place.Handed > stream.LastSeq
	same := e.place == place || olderStream && e.epoch == stream.Epoch && e.place.Epoch == place.Epoch
	first := !e.Unsettled() || !same
	if first {
		e.Forget()
		if !behind {
			return place.Start, false, nil
		}
		e.epoch, e.lowest, e.answered = stream.Epoch, stream.LastSeq, stream.Now
		e.highest, e.moved = stream.LastSeq, stream.Now
		e.place = place
	}
	e.lowest = min(e.lowest, stream.LastSeq)
	if stream.LastSeq > e.highest {
		e.highest, e.moved = stream.LastSeq, stream.Now
	}
	if olderStream || stream.Epoch != e.epoch {
		e.lowest = 0
	}
	cut := behind && (stream.Replicas == 1 || e.Quiet > 0 && stream.Now.Sub(e.moved) >= e.Quiet)
	var stored time.Time
	switch read := min(place.Handed, stream.LastSeq); {
	case cut || first:
	case olderStream:
		stored = stream.LastTime
	case read != 0:
		if stored, err = storedAt(ctx, read); err != nil {
			return 0, false, err
		}
	}
	cut = cut || stored.After(e.answered.Add(serverClocksApart))
	switch {
	case cut && place.Start <= e.lowest+1:
		return place.Start, true, nil
	case cut:
		return min(max(stream.FirstSeq, 1), stream.LastSeq+1), true, nil
	case behind:
		return 0, false, fmt.Errorf("%w: message %d was handed out, and at %s NATS named message %d as the last of the stream created at %s",
			ErrOldStreamEnd, place.Handed, stream.Now.Format(time.RFC3339Nano), stream.LastSeq, time.UnixMicro(stream.Epoch).UTC().Format(time.RFC3339Nano))
	}
	e.Forget()
	return place.Start, false, nil
}

// Unsettled reports whether e remembers an answer: one not told apart yet, or a loss whose new start
// the caller has not taken.
func (e *OldEnd) Unsettled() bool { return !e.answered.IsZero() }

// Forget drops the remembered answer. A caller that moved a consumer after a loss calls it once the
// consumer stands at its new start.
func (e *OldEnd) Forget() { *e = OldEnd{Quiet: e.Quiet} }
