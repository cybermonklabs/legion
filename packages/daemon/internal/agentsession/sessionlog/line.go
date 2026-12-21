package sessionlog

import (
	"context"
	"errors"
	"hash/fnv"
	"slices"
	"sort"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
	segments, _ := appendLineReversed(nil, refs, at)
	slices.Reverse(segments)
	return segments
}

// SourcePoint returns the last inherited seq on the line at at, or zero if none.
func SourcePoint(refs []CheckpointRef, at int64) int64 {
	return walkLine(refs, at, nil)
}

func appendLineReversed(segments []SeqRange, refs []CheckpointRef, at int64) ([]SeqRange, int64) {
	source := walkLine(refs, at, func(from, to int64) {
		if from > to {
			return
		}
		if i := len(segments) - 1; i >= 0 && to == segments[i].From-1 {
			segments[i].From = from
			return
		}
		segments = append(segments, SeqRange{From: from, To: to})
	})
	return segments, source
}

func walkLine(refs []CheckpointRef, at int64, add func(from, to int64)) int64 {
	for at > 0 {
		n := sort.Search(len(refs), func(i int) bool { return refs[i].Seq > at })
		if n == 0 {
			// Before the first checkpoint there is no cut to apply. A fork's prefix belongs to its source.
			if len(refs) != 0 && refs[0].Method == event.MethodFork {
				return min(at, refs[0].CoversTo)
			}
			if add != nil {
				add(1, at)
			}
			break
		}
		c := refs[n-1]
		if add != nil {
			to := at
			for i := n - 1; i >= 0 && refs[i].Seq > c.CoversTo; i-- {
				if refs[i].Seq < to {
					add(refs[i].Seq+1, to)
				}
				to = refs[i].Seq - 1
			}
			add(c.CoversTo+1, to)
		}
		switch c.Method {
		case event.MethodFork:
			return c.CoversTo
		case event.MethodRewind:
			at = min(at-1, c.RewindTo)
		default:
			at = min(at-1, c.CoversTo)
		}
		refs = refs[:n]
	}
	return 0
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
	rows, err := tx.Query(ctx, pg.Read(`with recursive lineage as (
			select id, fork_session, fork_seq from sessions where id = $1
			union all
			select s.id, s.fork_session, s.fork_seq from lineage l join sessions s on s.id = l.fork_session
			where $2 <= l.fork_seq
		)
		select c.seq, c.covers_to_seq, c.method from lineage l join checkpoint_index c on c.session_id = l.id
		where (l.fork_seq is null or l.fork_seq < $2) and c.rewind_request_seq is not null`, sid, seq))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref CheckpointRef
		var method string
		if err := rows.Scan(&ref.Seq, &ref.CoversTo, &method); err != nil {
			return false, err
		}
		ref.Method = event.Method(method)
		if InRewindGap([]CheckpointRef{ref}, seq) {
			return true, nil
		}
	}
	return false, rows.Err()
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

// Line returns the session's current line at at, including the retained prefixes of its sources.
// It reads checkpoint index rows and fork links, never checkpoint bodies.
func (l *PG) Line(ctx context.Context, sid uuid.UUID, at int64) ([]SeqRange, error) {
	var segments []SeqRange
	err := l.pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		segments = segments[:0]
		id, point := sid, at
		for {
			refs, err := readCheckpointRefs(ctx, tx, id)
			if err != nil {
				return err
			}
			if len(refs) == 0 {
				// A nonempty index already proves the row exists through its foreign key.
				var exists bool
				if err := tx.QueryRow(ctx, pg.Read(`select true from sessions where id = $1`, id)).Scan(&exists); err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return ErrNoSession
					}
					return err
				}
			}
			segments, point = appendLineReversed(segments, refs, point)
			if point == 0 {
				slices.Reverse(segments)
				return nil
			}
			if err := tx.QueryRow(ctx, pg.Read(`select fork_session from sessions where id = $1`, id)).Scan(&id); err != nil {
				return err
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return segments, nil
}
