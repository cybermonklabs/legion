package sessionlog

import (
	"context"
	"hash/fnv"
	"slices"
	"sort"
	"strconv"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// CheckpointRef is the index entry for a checkpoint, without its context window.
type CheckpointRef struct {
	Seq, CoversTo  int64
	Method         event.Method
	ForkSeq        int64
	RewindTo       int64
	RewindRequest  int64
	ClosedChildren []uuid.UUID
}

// SeqRange contains both endpoints.
type SeqRange struct{ From, To int64 }

// LineSegments returns the session's own events on the line at at, from oldest to newest.
// Checkpoints describe the line but do not themselves appear on it. Refs are in seq order.
func LineSegments(refs []CheckpointRef, at int64) []SeqRange {
	var segments []SeqRange
	add := func(from, to int64) {
		if from > to {
			return
		}
		if i := len(segments) - 1; i >= 0 && to == segments[i].From-1 {
			segments[i].From = from
			return
		}
		segments = append(segments, SeqRange{From: from, To: to})
	}
	for at > 0 {
		n := sort.Search(len(refs), func(i int) bool { return refs[i].Seq > at })
		if len(refs) == 0 {
			add(1, at)
			break
		}
		c := refs[max(n-1, 0)]
		to := at
		for i := n - 1; i >= 0 && refs[i].Seq > c.CoversTo; i-- {
			add(refs[i].Seq+1, to)
			to = refs[i].Seq - 1
		}
		add(c.CoversTo+1, to)
		switch c.Method {
		case event.MethodFork:
			at = 0 // The caller follows the source for this prefix.
		case event.MethodRewind:
			at = min(at-1, c.RewindTo)
		default:
			at = min(at-1, c.CoversTo)
		}
		refs = refs[:n]
	}
	slices.Reverse(segments)
	return segments
}

// OnLine reports whether seq is in one of the ordered line segments.
func OnLine(segs []SeqRange, seq int64) bool {
	i := sort.Search(len(segs), func(i int) bool { return segs[i].To >= seq })
	return i < len(segs) && segs[i].From <= seq
}

// PrevOnLine returns the latest seq on the line strictly before seq.
func PrevOnLine(segs []SeqRange, seq int64) (int64, bool) {
	i := sort.Search(len(segs), func(i int) bool { return segs[i].From >= seq })
	if i == 0 {
		return 0, false
	}
	return min(segs[i-1].To, seq-1), true
}

// InRewindGap reports whether seq is strictly between a rewind checkpoint's coverage and its seq.
func InRewindGap(refs []CheckpointRef, seq int64) bool {
	return slices.ContainsFunc(refs, func(ref CheckpointRef) bool {
		return ref.Method == event.MethodRewind && ref.CoversTo < seq && seq < ref.Seq
	})
}

// The inherited prefix has the same seqs as its source, and only the owner of an event can put it in a gap.
func pointInRewindGap(ctx context.Context, tx pg.Tx, sid uuid.UUID, seq int64) (bool, error) {
	var gap bool
	err := tx.QueryRow(ctx, pg.Read(`with recursive lineage as (
			select id, fork_session, fork_seq from sessions where id = $1
			union all
			select s.id, s.fork_session, s.fork_seq from lineage l join sessions s on s.id = l.fork_session
			where $2 <= l.fork_seq
		)
		select exists (select 1 from lineage l join checkpoint_index c on c.session_id = l.id
			where (l.fork_seq is null or l.fork_seq < $2) and c.method = 'rewind' and c.covers_to_seq < $2 and $2 < c.seq)`, sid, seq)).Scan(&gap)
	return gap, err
}

// RewindAnswerKey is the advisory lock key shared by confirmations of this request.
func RewindAnswerKey(sid uuid.UUID, requestSeq int64) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("legion-rewind-answer:"))
	_, _ = h.Write([]byte(sid.String()))
	var suffix [21]byte
	suffix[0] = ':'
	_, _ = h.Write(strconv.AppendInt(suffix[:1], requestSeq, 10))
	return int64(h.Sum64())
}

// Line reads the checkpoint index, not the checkpoint bodies.
func (l *PG) Line(ctx context.Context, sid uuid.UUID, at int64) ([]SeqRange, error) {
	refs, err := l.Checkpoints(ctx, sid)
	if err != nil {
		return nil, err
	}
	return LineSegments(refs, at), nil
}
