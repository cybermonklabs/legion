package intake

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go/jetstream"
)

// DispatchSource names what a Dispatch target or position was read through: every Dispatch
// consumer by its name, creation and filters, and the daemon's selection of rank projects. Two of
// them are equal or not comparable, since NATS takes a creation from the clock of the server that
// led at that moment.
type DispatchSource string

func dispatchSource(selection uint64, consumers ...*jetstream.ConsumerInfo) DispatchSource {
	if len(consumers) == 0 {
		return ""
	}
	parts := make([]string, len(consumers))
	for i, info := range consumers {
		parts[i] = fmt.Sprintf("%s@%d%q", info.Name, info.Created.UnixNano(), slices.Sorted(slices.Values(consumerFilters(info.Config))))
	}
	slices.Sort(parts)
	return DispatchSource(strconv.FormatUint(selection, 10) + " " + strings.Join(parts, " "))
}

type dispatchFence struct {
	attempt, selection uint64
}

func (c *Consumers) fenceDispatch() dispatchFence {
	attempt := c.dispatchGen.Load()
	return dispatchFence{attempt: attempt, selection: c.selections.Load()}
}

func (c *Consumers) dispatchFenceHolds(fence dispatchFence) bool {
	return fence.attempt%2 == 0 && fence.attempt == c.dispatchGen.Load()
}

type barrierState uint8

const (
	barrierUnknown barrierState = iota
	barrierNone
	barrierKnown
)

// RecoveryBarrier is what the Dispatch consumers have to reach before work that was held behind
// them is released: nothing, a stream sequence read through one DispatchSource, or an unknown
// position, which is the zero value and which nothing reaches.
type RecoveryBarrier struct {
	state     barrierState
	streamCut bool
	source    DispatchSource
	sequence  int64
}

// NoBarrier is the barrier of work that waits for no position of the Dispatch consumers.
func NoBarrier() RecoveryBarrier { return RecoveryBarrier{state: barrierNone} }

// BarrierAt is the barrier at a stream sequence read through source. Without a source it is unknown.
func BarrierAt(source DispatchSource, sequence int64) RecoveryBarrier {
	if source == "" {
		return RecoveryBarrier{}
	}
	return RecoveryBarrier{state: barrierKnown, source: source, sequence: sequence}
}

// Join is the barrier of all the work that waits for b or for other. Sequences of two sources give
// an unknown one, since nothing orders them.
func (b RecoveryBarrier) Join(other RecoveryBarrier) RecoveryBarrier {
	switch {
	case b.state == barrierNone:
		return other
	case other.state == barrierNone:
		return b
	case b.state == barrierUnknown || !other.ReadThrough(b.source):
		return RecoveryBarrier{}
	}
	return RecoveryBarrier{
		state: barrierKnown, streamCut: b.streamCut || other.streamCut, source: b.source,
		sequence: max(b.sequence, other.sequence),
	}
}

// ReadThrough reports whether b is a sequence that was read through source.
func (b RecoveryBarrier) ReadThrough(source DispatchSource) bool {
	return b.state == barrierKnown && b.source == source
}

// String describes the barrier without exposing a shared stream's committed sequence.
func (b RecoveryBarrier) String() string {
	switch b.state {
	case barrierNone:
		return "none"
	case barrierKnown:
		if b.streamCut {
			return "stream cut"
		}
		return strconv.FormatInt(b.sequence, 10)
	}
	return "unknown"
}

// LogValue keeps a filtered target numeric and a shared stream cut private.
func (b RecoveryBarrier) LogValue() slog.Value {
	if b.state == barrierKnown && !b.streamCut {
		return slog.Int64Value(b.sequence)
	}
	return slog.StringValue(b.String())
}
